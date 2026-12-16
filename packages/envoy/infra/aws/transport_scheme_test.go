package aws_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The bus's witness of a lost connection is prompt on plain TCP, which every first-party generated
// deployment uses; under TLS a close can lag a drop by close_notify's write deadline, 5 s
// (internal/bus severableDialer). The row here holds aws:NatsService to that scope, and shows its
// checks failing on what the component emitted turned to TLS, so each is a check that can fail. It
// bounds what envoy-infra writes and bans nothing: a deployment may still supply a tls:// URL
// (gcp's TestASuppliedTLSURLStaysValidForDispatch, core's TestASuppliedTLSURLStaysValid).

// transportPlainURLs is nil when every URL of list, one URL or a comma-separated NATS_URLS value,
// names the nats scheme, plain TCP. A URL naming tls, ws, wss or no scheme at all is refused by
// position and scheme: nats.go dials tls:// and wss:// over TLS (nats.go setupServerPool).
func transportPlainURLs(list string) error {
	if strings.TrimSpace(list) == "" {
		return errors.New("no URL to check")
	}
	for i, raw := range strings.Split(list, ",") {
		scheme, _, found := strings.Cut(strings.TrimSpace(raw), "://")
		if !found {
			return fmt.Errorf("URL %d (%q) names no scheme, where every first-party URL names nats://", i, raw)
		}
		if !strings.EqualFold(scheme, "nats") {
			return fmt.Errorf("URL %d (%q) names %s://, where every first-party URL names nats:// (plain TCP)", i, raw, scheme)
		}
	}
	return nil
}

// transportToTLS is list with each URL's scheme turned to tls://, what a generator that emitted
// TLS would write.
func transportToTLS(list string) string {
	urls := strings.Split(list, ",")
	for i, raw := range urls {
		if _, rest, found := strings.Cut(raw, "://"); found {
			urls[i] = "tls://" + rest
		}
	}
	return strings.Join(urls, ",")
}

// transportNoTLSFlags is nil when no argument of args is a nats-server TLS flag (--tls, --tlscert,
// --tlskey, --tlscacert, --tlsverify, with one dash or two, and with a value after = or not).
func transportNoTLSFlags(args []string) error {
	for i, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if strings.HasPrefix(strings.ToLower(name), "tls") {
			return fmt.Errorf("argument %d (%q) asks nats-server for TLS", i, arg)
		}
	}
	return nil
}

// transportTLSFlags are the arguments a nats-server launched for TLS would carry.
var transportTLSFlags = []string{"--tls", "--tlscert=/etc/nats/tls/cert.pem", "--tlskey=/etc/nats/tls/key.pem"}

// TestTheNatsServiceEmitsPlainNATSAndNoTLSFlags: aws:NatsService's internalUrl (natsservice.go,
// nats://<cloud map name>.<namespace>:4222) names nats://, and the nats container it registers
// with no serverArgs starts nats-server with defaultNatsServerArgs, which ask for no TLS. Each check
// fails on what the component emitted turned to TLS: the URL with its scheme turned to tls://, the
// arguments with TLS flags added. It fails on a component that emits a tls:// URL or starts
// nats-server with a TLS flag.
func TestTheNatsServiceEmitsPlainNATSAndNoTLSFlags(t *testing.T) {
	t.Parallel()
	_, out, err := run(t, minimalNatsArgs(), true)
	require.NoError(t, err)
	url := out["internalUrl"]
	if err := transportPlainURLs(url); err != nil {
		t.Errorf("aws:NatsService's internalUrl %q: %v", url, err)
	}
	if err := transportPlainURLs(transportToTLS(url)); err == nil {
		t.Errorf("aws:NatsService's internalUrl: the check passed %q, the emitted URL turned to tls://", transportToTLS(url))
	} else {
		t.Logf("aws:NatsService's internalUrl: the check fails the emitted URL turned to tls://: %v", err)
	}

	var command []string
	for _, word := range natsContainer(t, minimalNatsArgs())["command"].([]any) {
		command = append(command, word.(string))
	}
	if len(command) < 2 || command[0] != "nats-server" {
		t.Fatalf("aws:NatsService with no serverArgs and no authorization runs %q, want nats-server and its arguments", command)
	}
	args := command[1:]
	if err := transportNoTLSFlags(args); err != nil {
		t.Errorf("aws:NatsService's nats-server arguments %q: %v", args, err)
	}
	if err := transportNoTLSFlags(slices.Concat(args, transportTLSFlags)); err == nil {
		t.Errorf("aws:NatsService's nats-server arguments: the check passed them with %q added", transportTLSFlags)
	} else {
		t.Logf("aws:NatsService's nats-server arguments: the check fails them with TLS flags added: %v", err)
	}
}
