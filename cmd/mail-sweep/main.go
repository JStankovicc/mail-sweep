package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/JStankovicc/mail-sweep/internal/config"
	"github.com/JStankovicc/mail-sweep/internal/web"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8741", "local GUI address")
	open := flag.Bool("open", true, "open a browser")
	flag.Parse()

	host, _, err := net.SplitHostPort(*addr)
	if err != nil || !loopback(host) {
		log.Fatal("the GUI listens only on 127.0.0.1, localhost, or ::1")
	}

	cfg, err := config.Load()
	if err != nil {
		log.Printf("config: %v", err)
		cfg = config.Default()
	}
	app := web.New(cfg)
	if err != nil {
		app.FlashError("config.json could not be loaded: " + err.Error())
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go app.Boot(ctx)

	url := "http://" + *addr + "/"
	log.Printf("mail-sweep: %s", url)
	if *open {
		go openBrowser(url)
	}

	server := &http.Server{
		Addr:              *addr,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		log.Println("mail-sweep: shutting down server and Ollaya container")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		if err := app.Shutdown(shutdownCtx); err != nil {
			log.Printf("ollaya down: %v", err)
		}
	}()

	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-shutdownDone
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func openBrowser(url string) {
	cmd := exec.Command("xdg-open", url)
	if err := cmd.Start(); err != nil {
		return
	}
	_ = cmd.Process.Release()
}
