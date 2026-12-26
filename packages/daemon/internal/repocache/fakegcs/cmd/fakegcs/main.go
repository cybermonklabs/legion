package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/repocache/fakegcs"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "the address to listen on, host:port; port 0 lets the kernel choose one")
	root := flag.String("root", "", "the scratch directory to keep objects in (required)")
	email := flag.String("email", fakegcs.DefaultEmail, "the service account the metadata server answers as and signBlob signs for")
	enableSDKMedia := flag.Bool("enable-sdk-media", false, "serve unsigned generation-pinned SDK media reads")
	controlListen := flag.String("control-listen", "", "optional loopback IP:port for private metadata controls")
	flag.Parse()
	if err := run(*listen, *root, *email, *controlListen, *enableSDKMedia); err != nil {
		fmt.Fprintln(os.Stderr, "fakegcs:", err)
		os.Exit(1)
	}
}

func run(listen, root, email, controlListen string, enableSDKMedia bool) error {
	if root == "" {
		return errors.New("-root names no scratch directory to keep objects in")
	}
	if flag.NArg() > 0 {
		return fmt.Errorf("takes no arguments, not %q", flag.Args())
	}
	if controlListen != "" {
		host, _, err := net.SplitHostPort(controlListen)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return errors.New("-control-listen must be a loopback IP:port")
		}
	}
	double, err := fakegcs.New(fakegcs.Options{Root: root, Email: email, EnableSDKMedia: enableSDKMedia})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listen, err)
	}
	defer listener.Close()
	var control *http.Server
	var controls chan error
	if controlListen != "" {
		controlListener, err := net.Listen("tcp", controlListen)
		if err != nil {
			return fmt.Errorf("listen on control address %s: %w", controlListen, err)
		}
		defer controlListener.Close()
		control = &http.Server{
			Handler:           double.ControlHandler(),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       5 * time.Second,
			WriteTimeout:      305 * time.Second,
			IdleTimeout:       30 * time.Second,
		}
		defer control.Close()
		controls = make(chan error, 1)
		go func() { controls <- control.Serve(controlListener) }()
		controlListen = controlListener.Addr().String()
	}
	running := double.Serve(listener)
	fmt.Println(running.Addr())
	defer running.Close()
	signalled, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	if control != nil {
		fmt.Fprintln(os.Stderr, "FAKEGCS_CONTROL_ADDR="+controlListen)
	}
	defer stop()
	served := make(chan error, 1)
	go func() { served <- running.Wait() }()
	select {
	case <-signalled.Done():
		return nil
	case err := <-served:
		return fmt.Errorf("serve on %s: %w", running.Addr(), err)
	case err := <-controls:
		return fmt.Errorf("serve metadata controls: %w", err)
	}
}
