// Command cipher-fake serves a cipherfake.Broker to a test suite in another language, or to a
// cluster that has no broker. Beside the Broker's own routes it serves PUT /__fixture/<what> to put
// rows in it, and the sign-in, enrollment and session registration routes that a Legion daemon
// calls, over the accounts that its environment lists. It checks no ServiceAccount token's
// signature: it stands in for a broker and grants nothing.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cipher-fake:", err)
		os.Exit(1)
	}
}

// run serves until ctx ends. The line it prints when it listens is what a harness reads the port
// from.
func run(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	settings, err := readSettings(getenv)
	if err != nil {
		return err
	}
	host := cmp.Or(getenv("FAKE_BROKER_HOSTNAME"), "127.0.0.1")
	port, err := readPort(getenv("FAKE_BROKER_PORT"))
	if err != nil {
		return err
	}
	certificate, key := getenv("FAKE_BROKER_TLS_CERT"), getenv("FAKE_BROKER_TLS_KEY")
	if (certificate == "") != (key == "") {
		return errors.New("FAKE_BROKER_TLS_CERT and FAKE_BROKER_TLS_KEY are set together or not at all")
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return err
	}
	server := &http.Server{Handler: newProgram(settings, stdout)}
	defer context.AfterFunc(ctx, func() { _ = server.Close() })()
	listening := fmt.Sprintf("fake broker listener on %s:%d", host, listener.Addr().(*net.TCPAddr).Port)
	if certificate == "" {
		fmt.Fprintln(stdout, listening)
		err = server.Serve(listener)
	} else {
		fmt.Fprintln(stdout, listening+" (https)")
		err = server.ServeTLS(listener, certificate, key)
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func readPort(given string) (string, error) {
	if given == "" {
		return "0", nil
	}
	if port, err := strconv.ParseUint(given, 10, 16); err != nil || port == 0 || strconv.FormatUint(port, 10) != given {
		return "", fmt.Errorf("FAKE_BROKER_PORT must be a port number, not %q. Leave it unset to have the OS choose one", given)
	}
	return given, nil
}
