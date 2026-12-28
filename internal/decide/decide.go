package decide

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxBody                  = 100 * 1024
	MaxModelBody             = 1800
	OldReportAge             = 48 * time.Hour
	MinDropConfidence        = 0.60
	MinSubjectDropConfidence = 0.65
)

type Action string

const (
	ActionDrop Action = "drop"
	ActionKeep Action = "keep"
	ActionRead Action = "read"
)

type Message struct {
	UID     uint32
	From    string
	Subject string
	Date    time.Time
	Body    string
}

type Rules struct {
	SubjectKeywords []string
	Senders         []string
}

type Outcome struct {
	Action Action
	Reason string
}

// DecideFunc calls a System 1 decision model and returns the chosen action
// along with its calibrated probability in [0, 1].
type DecideFunc func(ctx context.Context, model, state, criterion string, full bool) (choice string, confidence float64, err error)

type Options struct {
	Criterion         string
	Rules             Rules
	SubjectModel      string
	FullModel         string
	Decide            DecideFunc
	MinDropConfidence float64
	FetchBody         func(ctx context.Context) (string, error)
	Now               func() time.Time
}

func Classify(ctx context.Context, msg Message, opt Options) Outcome {
	if reason, ok := MatchRule(msg, opt.Rules); ok {
		return Outcome{Action: ActionDrop, Reason: reason}
	}
	if reason, ok := LooksImportant(msg.From, msg.Subject, ""); ok {
		return Outcome{Action: ActionKeep, Reason: reason}
	}
	if LooksLikeReport(msg.From, msg.Subject, "") {
		return classifyReport(ctx, msg, opt)
	}
	if opt.Decide == nil {
		return Outcome{Action: ActionKeep, Reason: "subject model did not respond: model is not ready"}
	}
	state := formatState(msg.From, msg.Subject, msg.Date, "")
	rawChoice, confidence, err := opt.Decide(ctx, opt.SubjectModel, state, opt.Criterion, false)
	if err != nil {
		return Outcome{Action: ActionKeep, Reason: "subject model did not respond: " + shortErr(err)}
	}
	action, err := parseAction(rawChoice)
	if err != nil {
		return Outcome{Action: ActionKeep, Reason: "subject model did not respond: " + shortErr(err)}
	}
	switch action {
	case ActionDrop:
		if belowConfidence(confidence, subjectThreshold(opt.MinDropConfidence)) {
			return classifyFull(ctx, msg, opt)
		}
		if confidence > 0 {
			return Outcome{Action: ActionDrop, Reason: fmt.Sprintf("subject looks irrelevant (%.0f%%)", confidence*100)}
		}
		return Outcome{Action: ActionDrop, Reason: "subject looks irrelevant"}
	case ActionKeep:
		return Outcome{Action: ActionKeep, Reason: "subject looks important"}
	default:
		return classifyFull(ctx, msg, opt)
	}
}

func classifyReport(ctx context.Context, msg Message, opt Options) Outcome {
	nowFn := opt.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	if IsOldReport(msg.Date, nowFn()) {
		return Outcome{Action: ActionDrop, Reason: "old automated report (>48h)"}
	}
	body := msg.Body
	if opt.FetchBody != nil && body == "" {
		fetched, err := opt.FetchBody(ctx)
		if err != nil {
			return Outcome{Action: ActionKeep, Reason: "message body could not be read"}
		}
		body = fetched
	}
	body = clip(body, MaxBody)
	if strings.TrimSpace(body) == "" || ReportHasProblem(body) {
		return Outcome{Action: ActionKeep, Reason: "recent report describes a problem (<48h)"}
	}
	return Outcome{Action: ActionDrop, Reason: "clean automated report"}
}

func classifyFull(ctx context.Context, msg Message, opt Options) Outcome {
	body := msg.Body
	if opt.FetchBody != nil && body == "" {
		fetched, err := opt.FetchBody(ctx)
		if err != nil {
			return Outcome{Action: ActionKeep, Reason: "message body could not be read"}
		}
		body = fetched
	}
	body = clip(body, MaxBody)
	if reason, ok := LooksImportant(msg.From, msg.Subject, body); ok {
		return Outcome{Action: ActionKeep, Reason: reason}
	}
	nowFn := opt.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	old := IsOldReport(msg.Date, nowFn())
	if LooksLikeReport(msg.From, msg.Subject, body) {
		if old {
			return Outcome{Action: ActionDrop, Reason: "old automated report (>48h)"}
		}
		if strings.TrimSpace(body) == "" || ReportHasProblem(body) {
			return Outcome{Action: ActionKeep, Reason: "recent report describes a problem (<48h)"}
		}
		return Outcome{Action: ActionDrop, Reason: "clean automated report"}
	}
	modelBody := clipHeadTail(body, MaxModelBody)
	if opt.Decide == nil {
		return Outcome{Action: ActionKeep, Reason: "full model did not respond: " + shortErr(errors.New("model is not ready"))}
	}
	state := formatState(msg.From, msg.Subject, msg.Date, modelBody)
	rawChoice, confidence, err := opt.Decide(ctx, opt.FullModel, state, opt.Criterion, true)
	if err != nil {
		return Outcome{Action: ActionKeep, Reason: "full model did not respond: " + shortErr(err)}
	}
	action, err := parseAction(rawChoice)
	if err != nil {
		return Outcome{Action: ActionKeep, Reason: "full model did not respond: " + shortErr(err)}
	}
	if action == ActionRead {
		return Outcome{Action: ActionKeep, Reason: "full model response was not readable"}
	}
	if action == ActionDrop && belowConfidence(confidence, opt.MinDropConfidence) {
		return Outcome{Action: ActionKeep, Reason: fmt.Sprintf("low confidence (%.0f%%)", confidence*100)}
	}
	if action == ActionDrop {
		if confidence > 0 {
			return Outcome{Action: ActionDrop, Reason: fmt.Sprintf("irrelevant (%.0f%%)", confidence*100)}
		}
		return Outcome{Action: ActionDrop, Reason: "irrelevant under the criterion"}
	}
	return Outcome{Action: ActionKeep, Reason: "kept under the criterion"}
}

func MatchRule(msg Message, rules Rules) (string, bool) {
	subject := strings.ToLower(msg.Subject)
	for _, keyword := range rules.SubjectKeywords {
		keyword = strings.TrimSpace(keyword)
		if keyword == "" {
			continue
		}
		if strings.Contains(subject, strings.ToLower(keyword)) {
			return "subject keyword: " + keyword, true
		}
	}
	from := EmailAddr(msg.From)
	for _, sender := range rules.Senders {
		sender = strings.TrimSpace(sender)
		if sender == "" {
			continue
		}
		want := EmailAddr(sender)
		if want == "" {
			want = strings.ToLower(sender)
		}
		if from == want {
			return "sender: " + want, true
		}
	}
	return "", false
}

func EmailAddr(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	addr, err := mail.ParseAddress(value)
	if err != nil {
		return strings.ToLower(value)
	}
	return strings.ToLower(addr.Address)
}

func formatState(from, subject string, date time.Time, body string) string {
	var b strings.Builder
	b.WriteString("From: ")
	b.WriteString(oneLine(from))
	b.WriteString("\nSubject: ")
	b.WriteString(oneLine(subject))
	if !date.IsZero() {
		b.WriteString("\nDate: ")
		b.WriteString(date.UTC().Format(time.RFC3339))
	}
	if body != "" {
		b.WriteString("\nBody:\n")
		b.WriteString(body)
	}
	return b.String()
}

func parseAction(value string) (Action, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case string(ActionDrop):
		return ActionDrop, nil
	case string(ActionKeep):
		return ActionKeep, nil
	case string(ActionRead):
		return ActionRead, nil
	default:
		return "", fmt.Errorf("unknown decision %q", value)
	}
}

func subjectThreshold(min float64) float64 {
	if min > 0 {
		return min
	}
	return MinSubjectDropConfidence
}

func belowConfidence(confidence, min float64) bool {
	if confidence <= 0 {
		return false
	}
	if min <= 0 {
		min = MinDropConfidence
	}
	return confidence < min
}

func IsOldReport(date, now time.Time) bool {
	if date.IsZero() {
		return false
	}
	return now.Sub(date) > OldReportAge
}

func oneLine(value string) string {
	value = strings.ReplaceAll(value, "\n", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	return strings.TrimSpace(value)
}

var (
	invoicePattern      = regexp.MustCompile(`(?i)\b(invoices?|billing|receipts?|proforma|credit note|tax document)\b|\bpayment\s+(confirmation|received|receipt|failed|due)\b|\bra[cčć]un(a|i|u|om|e|ima)?\b|\bpredra[cčć]un\w*|\bprofaktur\w*|\bfaktur\w*|\buplatnic\w*|potvrda o uplati|izvod\s+(po\s+ra[cčć]unu|stanja)|фактур|предрачун|рачун(а|и|у|ом|е|има)?|уплатниц`)
	activationPattern   = regexp.MustCompile(`(?i)\bactivation(\s+(code|key|link))?\b|\bactivate\s+(your\s+)?(account|license|licence|product|key|subscription|card|service)\b|\blicen[cs]e[sd]?\b|\blicensing\b|\b(product|serial)\s+(key|number|code)\b|\b(verification|security|login|confirm(ation)?|auth(entication)?)\s+code\b|\bone[- ]time\s+(password|code|passcode)\b|\b(otp|2fa|passcode)\b|\b(verify|confirm)\s+your\s+(email|account)\b|\bpassword\s+reset\b|\breset\s+your\s+password\b|aktivacij\w*|aktivacion\w*|aktiviraj\w*|kod za aktivacij\w*|verifikacion\w*|kod za potvrdu|sigurnosni kod|jednokratn[ai]\s+(kod|lozink\w*)|licenc\w*|klju[cč] za aktivacij\w*|reset(ovanje)?\s+lozink\w*|активациј|верификацион|лиценц|код за (активациј|потврду)`)
	configPattern       = regexp.MustCompile(`(?i)\b(client\s+config(uration)?|config(uration)?\s+settings?|mail\s+client|email\s+(client|config(uration)?|settings?)|mail\s+settings?|account\s+(information|details|credentials|setup|created)|login\s+(details|credentials|information)|access\s+(details|credentials)|new\s+account|ssh\s+key|api\s+key|credentials?)\b|pode[sš]avanj[ae]\s+(klijent\w*|mejl\w*|mail\w*|nalog\w*|po[sš]t\w*)|pristupn[aei]\s+podac\w*|podaci\s+za\s+(pristup|prijav\w*)|parametri\s+za\s+(mejl|mail|pristup)`)
	orderSubjectPattern = regexp.MustCompile(`(?i)\borders?\b|\bpurchase\s+(confirmation|receipt|order)\b|\bshipment\b|\btracking\s+number\b|porud[zž]bin\w*|narud[zž]bin\w*|narud[zž]b\w*|potvrda\s+kupovin\w*|broj\s+po[sš]iljke|поруџбин|наруџбин`)
	orderBodyPattern    = regexp.MustCompile(`(?i)\b(your\s+order|new\s+order|order\s*(#|no\.?|num(ber)?|id|confirmation|summary|status|receipt|details?|total|date|shipped|delivered|placed|completed|received)|order\s+\d{3,}|purchase\s+(confirmation|receipt|order)|tracking\s+number)\b|porud[zž]bin\w*|narud[zž]bin\w*|narud[zž]b\w*|potvrda\s+kupovin\w*|broj\s+po[sš]iljke|поруџбин|наруџбин`)
)

// LooksImportant deterministically protects invoices/billing, orders/purchases,
// activations/licenses/verification codes, and client/account configuration
// settings so they always stay in the inbox unless an explicit user
// keyword/sender rule overrides them.
func LooksImportant(from, subject, body string) (string, bool) {
	_ = from
	bodySample := clip(body, 4000)
	combined := subject
	if bodySample != "" {
		combined = subject + "\n" + bodySample
	}
	if invoicePattern.MatchString(combined) {
		return "protected: invoice/billing", true
	}
	if activationPattern.MatchString(combined) {
		return "protected: activation/license", true
	}
	if configPattern.MatchString(combined) {
		return "protected: config/credentials", true
	}
	subjFold := strings.ToLower(subject)
	for _, benign := range []string{"in order to", "order now", "pre-order", "preorder"} {
		subjFold = strings.ReplaceAll(subjFold, benign, " ")
	}
	if orderSubjectPattern.MatchString(subjFold) {
		return "protected: order/purchase", true
	}
	if bodySample != "" && orderBodyPattern.MatchString(bodySample) {
		return "protected: order/purchase", true
	}
	return "", false
}

var reportNeedles = []string{
	"cron",
	"anacron",
	"logwatch",
	"wordfence",
	"backup",
	"certbot",
	"letsencrypt",
	"let's encrypt",
	"lets encrypt",
	"fail2ban",
	"rkhunter",
	"unattended-upgrades",
	"unattended upgrade",
	"automatic update",
	"mailer-daemon",
	"mail delivery",
	"undelivered mail",
	"delivery status",
	"lfd on",
	"logrotate",
	"smartd",
	"mdadm",
	"monit",
	"nagios",
	"zabbix",
}

func LooksLikeReport(from, subject, body string) bool {
	blob := strings.ToLower(from + "\n" + subject + "\n" + clip(body, 2000))
	for _, needle := range reportNeedles {
		if strings.Contains(blob, needle) {
			return true
		}
	}
	return false
}

// Serbian stems stay here because automated reports from local hosts are often written in Serbian.
var problemPattern = regexp.MustCompile(`(?i)\b(errors?|failures?|failed|warnings?|critical|fatal|unsuccessful|panic)\b|greška|greska|neuspe[sš]|upozorenj`)

var benignProblemPhrases = []string{
	"0 errors",
	"0 error",
	"no errors",
	"no error",
	"errors: 0",
	"error: 0",
	"without errors",
	"without error",
	"0 warnings",
	"0 warning",
	"no warnings",
	"no warning",
	"warnings: 0",
	"warning: 0",
}

func ReportHasProblem(body string) bool {
	folded := strings.ToLower(body)
	for _, phrase := range benignProblemPhrases {
		folded = strings.ReplaceAll(folded, phrase, " ")
	}
	return problemPattern.MatchString(folded)
}

func clip(value string, max int) string {
	if max <= 0 || len(value) <= max {
		return value
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "\n[truncated]"
}

func clipHeadTail(value string, max int) string {
	if max <= 0 || len(value) <= max {
		return value
	}
	const sep = "\n[...]\n"
	if max <= len(sep)+2 {
		cut := max
		for cut > 0 && !utf8.RuneStart(value[cut]) {
			cut--
		}
		return value[:cut]
	}
	avail := max - len(sep)
	headLen := avail * 5 / 9
	tailLen := avail - headLen
	headEnd := headLen
	for headEnd > 0 && !utf8.RuneStart(value[headEnd]) {
		headEnd--
	}
	tailStart := len(value) - tailLen
	for tailStart < len(value) && !utf8.RuneStart(value[tailStart]) {
		tailStart++
	}
	if headEnd >= tailStart {
		return value
	}
	return value[:headEnd] + sep + value[tailStart:]
}

func shortErr(err error) string {
	msg := oneLine(err.Error())
	if len(msg) <= 120 {
		return msg
	}
	cut := 120
	for cut > 0 && !utf8.RuneStart(msg[cut]) {
		cut--
	}
	return msg[:cut] + "..."
}
