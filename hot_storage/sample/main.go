package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// shutdownGrace is how long in-flight requests get to finish after SIGTERM.
// Docker and Kubernetes kill the process 10s and 30s after the signal by
// default, so this stays under both.
const shutdownGrace = 8 * time.Second

func main() {
	if err := run(); err != nil {
		slog.Error("hot storage stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	if err := validateConfig(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	if err := initEncryptionKey(); err != nil {
		return err
	}
	if err := initDB(); err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}

	// Refuse to boot against a share store this release cannot read. Surfacing
	// the incompatibility at deploy time is recoverable; discovering it as a
	// decrypt failure during wallet recovery is not.
	if err := assertSharesAreBound(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp", net.JoinHostPort(os.Getenv("HOST"), cmp.Or(os.Getenv("PORT"), "8080")))
	if err != nil {
		return err
	}
	return serve(ctx, listener, buildHandler())
}

func serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	srv := &http.Server{
		Handler: handler,
		// http.Server has no timeouts by default, so without these a client can
		// hold a connection open indefinitely by sending or reading one byte at
		// a time.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(listener) }()
	slog.Info("server listening", "addr", listener.Addr().String())

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}

	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Warn("closing with requests still in flight", "error", err)
		return srv.Close()
	}
	return nil
}
