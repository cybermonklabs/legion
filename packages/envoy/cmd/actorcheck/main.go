package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "actorcheck:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) != 3 || args[0] != "serve" || args[1] != "--config" || args[2] == "" {
		return errors.New("usage: actorcheck serve --config FILE")
	}
	c, err := readConfig(args[2])
	if err != nil {
		return err
	}
	store, closeStore, err := openReplay(ctx, c.Replay)
	if err != nil {
		return err
	}
	defer closeStore()
	s, err := newService(c, store, &http.Client{Timeout: checkBudget})
	if err != nil {
		return err
	}
	local, err := openListener(c.listenerConfig, s.handler(false))
	if err != nil {
		return fmt.Errorf("local listener: %w", err)
	}
	defer local.listener.Close()
	listeners := []checkListener{local}
	ready := struct {
		Listen       string `json:"listen"`
		RemoteListen string `json:"remote_listen,omitempty"`
	}{Listen: local.listener.Addr().String()}
	if c.Remote != nil {
		remote, err := openListener(c.Remote.listenerConfig, s.handler(true))
		if err != nil {
			return fmt.Errorf("remote listener: %w", err)
		}
		defer remote.listener.Close()
		listeners = append(listeners, remote)
		ready.RemoteListen = remote.listener.Addr().String()
	}
	if err := json.NewEncoder(stdout).Encode(ready); err != nil {
		return errors.New("cannot publish bound listener addresses")
	}
	exited := make(chan error, len(listeners))
	for _, l := range listeners {
		go func() { exited <- l.serve() }()
	}
	select {
	case err = <-exited:
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), checkBudget)
	defer cancel()
	var draining sync.WaitGroup
	for _, l := range listeners {
		draining.Go(func() {
			if l.server.Shutdown(shutdown) != nil {
				_ = l.server.Close()
			}
		})
	}
	draining.Wait()
	return err
}

type checkListener struct {
	listener  net.Listener
	server    *http.Server
	encrypted bool
}

func openListener(c listenerConfig, handler http.Handler) (checkListener, error) {
	cert, err := loadCertificate(c)
	if err != nil {
		return checkListener{}, err
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10,
		ErrorLog: log.New(io.Discard, "", 0)}
	if cert != nil {
		server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: cert.get}
	}
	l, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return checkListener{}, errors.New("cannot bind configured address")
	}
	return checkListener{l, server, cert != nil}, nil
}

func (l checkListener) serve() error {
	var err error
	if l.encrypted {
		err = l.server.ServeTLS(l.listener, "", "")
	} else {
		err = l.server.Serve(l.listener)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return errors.New("HTTP listener stopped unexpectedly")
	}
	return nil
}

type certificateFiles struct {
	cfg               listenerConfig
	mu                sync.Mutex
	certInfo, keyInfo os.FileInfo
	pair              *tls.Certificate
}

func loadCertificate(cfg listenerConfig) (*certificateFiles, error) {
	if cfg.TLSCertFile == "" {
		return nil, nil
	}
	files := &certificateFiles{cfg: cfg}
	if _, err := files.get(nil); err != nil {
		return nil, err
	}
	return files, nil
}

func (f *certificateFiles) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	certInfo, certErr := os.Stat(f.cfg.TLSCertFile)
	keyInfo, keyErr := os.Stat(f.cfg.TLSKeyFile)
	if certErr == nil && keyErr == nil {
		if f.pair != nil && sameFileVersion(f.certInfo, certInfo) && sameFileVersion(f.keyInfo, keyInfo) {
			return f.pair, nil
		}
		pair, err := tls.LoadX509KeyPair(f.cfg.TLSCertFile, f.cfg.TLSKeyFile)
		if err == nil {
			f.pair, f.certInfo, f.keyInfo = &pair, certInfo, keyInfo
			return f.pair, nil
		}
	}
	// A handshake can straddle a mounted Secret's atomic symlink swap. Keep
	// serving the last matching pair and try the new files on the next hello.
	if f.pair != nil {
		return f.pair, nil
	}
	return nil, errors.New("cannot load matching TLS certificate and key files")
}

func sameFileVersion(previous, current os.FileInfo) bool {
	return os.SameFile(previous, current) && previous.ModTime().Equal(current.ModTime()) && previous.Size() == current.Size()
}
