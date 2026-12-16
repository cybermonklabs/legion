package aws_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/plaintransport"
)

// The bus's witness of a lost connection is prompt on plain TCP, which every first-party generated
// deployment uses; under TLS a close can lag a drop by close_notify's write deadline, 5 s
// (internal/bus severableDialer). The row here holds aws:NatsService to that scope, and shows its
// checks failing on what the component emitted turned to TLS, so each is a check that can fail. It
// bounds what envoy-infra writes and bans nothing: a deployment may still supply a tls:// URL
// (gcp's TestASuppliedTLSURLStaysValidForDispatch, core's TestASuppliedTLSURLStaysValid).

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
	if err := plaintransport.URLs(url); err != nil {
		t.Errorf("aws:NatsService's internalUrl %q: %v", url, err)
	}
	if err := plaintransport.URLs(plaintransport.ToTLS(url)); err == nil {
		t.Errorf("aws:NatsService's internalUrl: the check passed %q, the emitted URL turned to tls://", plaintransport.ToTLS(url))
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
	if err := plaintransport.NoTLSFlags(args); err != nil {
		t.Errorf("aws:NatsService's nats-server arguments %q: %v", args, err)
	}
	tlsFlags := plaintransport.TLSFlags()
	if err := plaintransport.NoTLSFlags(slices.Concat(args, tlsFlags)); err == nil {
		t.Errorf("aws:NatsService's nats-server arguments: the check passed them with %q added", tlsFlags)
	} else {
		t.Logf("aws:NatsService's nats-server arguments: the check fails them with TLS flags added: %v", err)
	}
}
