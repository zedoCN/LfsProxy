package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/zedoCN/LfsProxy/internal/config"
	"github.com/zedoCN/LfsProxy/internal/lfs"
	"github.com/zedoCN/LfsProxy/internal/s3store"
)

func run(ctx context.Context, c config.Config) error {
	store, err := s3store.New(c.S3, c.Expiry)
	if err != nil {
		return err
	}
	check, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = store.Check(check)
	cancel()
	if err != nil {
		return fmt.Errorf("S3 bucket check: %w", err)
	}
	if err = os.MkdirAll(c.StoragePath, 0700); err != nil {
		return err
	}
	srv := http.Server{Handler: lfs.NewHandler(c, store), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	var listeners []net.Listener
	for _, address := range c.Listeners {
		l, err := net.Listen("tcp", address)
		if err != nil {
			return err
		}
		defer l.Close()
		listeners = append(listeners, l)
	}
	fail := make(chan error, len(listeners))
	for _, l := range listeners {
		log.Printf("listening on http://%s%s", l.Addr(), c.BasePath)
		go func() { fail <- srv.Serve(l) }()
	}
	select {
	case err := <-fail:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}

func main() {
	file := flag.String("config", "appsettings.json", "path to appsettings.json")
	address := flag.String("listen", "", "override HTTP listen address (host:port)")
	flag.Parse()
	c, err := config.Load(*file, *address)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, c); err != nil {
		log.Fatal(err)
	}
}
