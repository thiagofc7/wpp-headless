package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/thiagofc7/wpp-headless/internal/api"
	"github.com/thiagofc7/wpp-headless/internal/cli"
	"github.com/thiagofc7/wpp-headless/internal/media"
	"github.com/thiagofc7/wpp-headless/internal/wa"
)

const (
	defaultListenAddr = "127.0.0.1:18789"
	defaultBaseURL    = "http://127.0.0.1:18789"
)

func resolveDataDir() string {
	if v := os.Getenv("WPP_DATA_DIR"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".config/wpp-headless"
	}
	return filepath.Join(home, ".config", "wpp-headless")
}

func resolveAddr() string {
	if v := os.Getenv("WPP_LISTEN_ADDR"); v != "" {
		return v
	}
	return defaultListenAddr
}

func resolveBaseURL() string {
	if v := os.Getenv("WPP_API_URL"); v != "" {
		return v
	}
	return defaultBaseURL
}

func main() {
	dataDir := resolveDataDir()
	if len(os.Args) >= 2 && os.Args[1] == "daemon" {
		if err := runDaemon(dataDir, resolveAddr()); err != nil {
			log.Fatalf("[wppd] erro fatal: %v", err)
		}
		return
	}
	os.Exit(cli.Run(os.Args[1:], resolveBaseURL(), dataDir))
}

func runDaemon(dataDir, listenAddr string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	token, err := api.LoadOrCreateToken(dataDir)
	if err != nil {
		return err
	}

	daemon, err := wa.NewDaemon(ctx, dataDir)
	if err != nil {
		return err
	}
	defer daemon.Close()

	if err := daemon.Start(ctx); err != nil {
		return err
	}

	mediaCache := media.MediaCacheDir(dataDir)
	srv := api.NewServer(listenAddr, daemon, token)
	errCh := make(chan error, 1)
	go func() {
		log.Printf("[wppd] API local ouvindo em http://%s (dados em %s | cache de mídia em %s)", listenAddr, dataDir, mediaCache)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		return err
	case sig := <-sigCh:
		log.Printf("[wppd] sinal %s recebido, encerrando com segurança...", sig)
	}

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutCancel()
	_ = srv.Shutdown(shutCtx)
	daemon.Close()
	return nil
}
