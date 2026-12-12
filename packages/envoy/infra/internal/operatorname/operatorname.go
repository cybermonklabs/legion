// Package operatorname is the client name the writer hold's operator presents on every connection
// it makes to the hub, `envoy-infra hold legion@<commit> selection-ttl`: the name
// writerhold.ConnectOperator sends, the one `envoy-infra store restore|new-epoch --as operator`
// sends, and the one every test that connects as the operator sends too (writerhold/holdtest's
// stack, writerhold/heldroute), so no test passes on a name production does not send. The held
// operator's grant writes the session consumers' selection bucket, so each of those connections
// must name the build and selection-ttl once BROKER_NATS_REQUIRE_SELECTION_TTL is on. It is a
// package of its own because holdtest cannot import writerhold, whose tests import holdtest.
package operatorname

import "github.com/sjawhar/envoy/internal/buildversion"

// client is the name the hold's commands give the operator's connection, before its build and
// selectionTTLWord.
const client = "envoy-infra hold"

// selectionTTLWord is the word a build names in its NATS client name once every record it writes
// to the session consumers' selection bucket carries a Nats-TTL: the auth service's
// selectionTTLWord (internal/cipher/natscallout), which, behind BROKER_NATS_REQUIRE_SELECTION_TTL,
// refuses a connection whose grant writes a key of that bucket and whose name lacks it. The
// operator's held grant writes them (natsgrant.Operator).
const selectionTTLWord = "selection-ttl"

// Name is the client name the operator's connection presents with this binary's build
// (buildversion.ConnectionBuild), as For writes it.
func Name() string { return For(buildversion.ConnectionBuild()) }

// For is the operator's client name with build: `envoy-infra hold`, then a space and build when
// there is one, then selection-ttl, `envoy-infra hold legion@<commit> selection-ttl`. That is the
// order internal/bus's connectionName writes every bus client's name in, so the auth service admits
// the held grant with BROKER_NATS_REQUIRE_SELECTION_TTL on, and the build reads where
// legacy-subjects-gate.sh and selection-ttl-cutoff.sh read it. A build that holds no commit (build
// is "") names the word alone after `envoy-infra hold`.
func For(build string) string {
	name := client
	if build != "" {
		name += " " + build
	}
	return name + " " + selectionTTLWord
}
