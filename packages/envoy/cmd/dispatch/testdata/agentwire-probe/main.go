// The disposable S7a worker collector captures this command's stdout, not its pod logs.
package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
)

var (
	fixtureOwner = regexp.MustCompile(`^infra-1588-boundary-[a-z0-9-]+$`)
	fixtureName  = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)
	fixtureKey   = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
)

func main() {
	key, err := probe(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentwire-probe:", err)
		os.Exit(1)
	}
	if _, err := fmt.Fprintln(os.Stdout, key); err != nil {
		os.Exit(1)
	}
}

func probe(args []string) (string, error) {
	if len(args) != 3 {
		return "", errors.New("expected a Service IPv4:8767, TLS name, and projected token file")
	}
	address, name, tokenFile := args[0], args[1], args[2]
	target, err := netip.ParseAddrPort(address)
	if err != nil || target.Port() != 8767 || !target.Addr().Is4() || target.Addr().IsUnspecified() ||
		target.Addr().String() != os.Getenv("S7A_PRIVATE_IP") {
		return "", errors.New("invalid disposable worker address")
	}
	owner := os.Getenv("S7A_RUN")
	if len(owner) > 63 || !fixtureOwner.MatchString(owner) || !strings.HasPrefix(name, owner+".") || !fixtureName.MatchString(name) {
		return "", errors.New("invalid disposable worker TLS name")
	}
	if !filepath.IsAbs(tokenFile) {
		return "", errors.New("projected token file path must be absolute")
	}

	// Match the native worker's private Dispatch trust, not the chat gateway's CA mount.
	var roots *x509.CertPool
	if path := strings.TrimSpace(os.Getenv("DISPATCH_AGENT_TLS_CA_FILE")); path != "" {
		pem, err := os.ReadFile(path)
		if err != nil {
			return "", errors.New("could not read private worker certificate trust")
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return "", errors.New("invalid private worker certificate trust")
		}
	}
	client, err := agentwire.NewTLSClient(address, name, tokenFile, roots)
	if err != nil {
		return "", errors.New("invalid private worker client settings")
	}

	// Both calls share a deadline shorter than the collector's 15-second process limit.
	// The private client also keeps its own per-call deadline and rereads the token on each call.
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	defer cancel()
	if _, err := client.Hello(ctx, agentwire.HelloRequest{Instance: "s7a-disposable-canary"}); err != nil {
		return "", errors.New("private worker hello failed")
	}
	key, err := client.Chat(ctx, agentwire.Lease{})
	if err != nil || !fixtureKey.MatchString(key) {
		return "", errors.New("private worker chat authorization failed")
	}
	return key, nil
}
