package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"apitrust/internal/clientip"
	"apitrust/internal/config"
	"apitrust/internal/proxy"
	"apitrust/internal/state"
)

const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
	maxHeaderBytes    = 1 << 20
)

type dependencies struct {
	loadConfig   func(string) (*config.Config, error)
	openState    func(string, time.Duration) (*state.Store, error)
	newResolver  func([]netip.Prefix) (*clientip.Resolver, error)
	newTransport func(time.Duration) transportOwner
	newHandler   func(*config.Config, *clientip.Resolver, *state.Store, *slog.Logger, http.RoundTripper) (*proxy.Handler, error)
	listen       func(string, string) (net.Listener, error)
	serve        func(*http.Server, net.Listener) error
}

type transportOwner interface {
	http.RoundTripper
	CloseIdleConnections()
}

func productionDependencies() dependencies {
	return dependencies{
		loadConfig:  config.Load,
		openState:   state.Open,
		newResolver: clientip.New,
		newTransport: func(responseHeaderTimeout time.Duration) transportOwner {
			transport := http.DefaultTransport.(*http.Transport).Clone()
			transport.ResponseHeaderTimeout = responseHeaderTimeout
			return transport
		},
		newHandler: proxy.NewHandler,
		listen:     net.Listen,
		serve:      func(server *http.Server, listener net.Listener) error { return server.Serve(listener) },
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stderr, productionDependencies()))
}

func run(ctx context.Context, args []string, stderr io.Writer, deps dependencies) int {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	flags := flag.NewFlagSet("apitrust", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configPath := flags.String("config", "config.yaml", "path to YAML configuration")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		logger.Error("invalid command line")
		return 2
	}
	if flags.NArg() != 0 {
		logger.Error("invalid command line")
		return 2
	}

	cfg, err := deps.loadConfig(*configPath)
	if err != nil {
		logger.Error("startup failed", "component", "config")
		return 1
	}
	serverConfig := cfg.Server()
	store, err := deps.openState(serverConfig.StateFile(), serverConfig.LockDuration())
	if err != nil {
		logger.Error("startup failed", "component", "state")
		return 1
	}
	resolver, err := deps.newResolver(serverConfig.TrustedPrefixes())
	if err != nil {
		logger.Error("startup failed", "component", "client_ip")
		return 1
	}

	transport := deps.newTransport(serverConfig.ResponseHeaderTimeout())
	defer transport.CloseIdleConnections()
	handler, err := deps.newHandler(cfg, resolver, store, logger, transport)
	if err != nil {
		logger.Error("startup failed", "component", "proxy")
		return 1
	}

	listener, err := deps.listen("tcp", serverConfig.Listen())
	if err != nil {
		logger.Error("startup failed", "component", "listener")
		return 1
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       serverConfig.UpstreamTimeout(),
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}

	serveResult := make(chan error, 1)
	go func() { serveResult <- deps.serve(server, listener) }()
	select {
	case err := <-serveResult:
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			_ = server.Close()
			return 0
		}
		_ = server.Close()
		logger.Error("server stopped unexpectedly")
		return 1
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), serverConfig.ShutdownTimeout())
	err = server.Shutdown(shutdownCtx)
	cancel()
	if err != nil {
		_ = server.Close()
		<-serveResult
		logger.Error("server shutdown failed")
		return 1
	}
	if err := <-serveResult; err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server stopped unexpectedly")
		return 1
	}
	return 0
}
