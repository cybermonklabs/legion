package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache/fakegcs"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "the address to listen on, host:port; port 0 lets the kernel choose one")
	root := flag.String("root", "", "the scratch directory to keep objects in (required)")
	email := flag.String("email", fakegcs.DefaultEmail, "the service account the metadata server answers as and signBlob signs for")
	flag.Parse()
	if err := run(*listen, *root, *email); err != nil {
		fmt.Fprintln(os.Stderr, "fakegcs:", err)
		os.Exit(1)
	}
}

func run(listen, root, email string) error {
	if root == "" {
		return errors.New("-root names no scratch directory to keep objects in")
	}
	if flag.NArg() > 0 {
		return fmt.Errorf("takes no arguments, not %q", flag.Args())
	}
	double, err := fakegcs.New(fakegcs.Options{Root: root, Email: email})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listen, err)
	}
	running := double.Serve(listener)
	fmt.Println(running.Addr())
	signalled, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- running.Wait() }()
	select {
	case <-signalled.Done():
		return running.Close()
	case err := <-served:
		return fmt.Errorf("serve on %s: %w", running.Addr(), err)
	}
}
