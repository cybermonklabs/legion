//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// Each caller kind of a request subject, the token after its verb, has the reply family the
// state table of "Lists" gives it, whatever endpoint NATS chose: the session account's import for
// every verb of the session kind, a session read on read-other-kinds included; Dispatch's reply
// prefix of the subject's own identity; the daemon's reply prefix of the subject's own token; and
// the operator's inbox, whatever identity the subject names. A Dispatch identity or a daemon token
// that its family cannot spell leaves the kind served with no family, so no reply matches it. Any
// other kind is not served.
func TestTheReplyFamilyOfEachCallerKind(t *testing.T) {
	const sid = "ses_catchup_reply"
	ctx := newContext()
	identity := bus.ListenerSpelling("dispatch.example.internal")
	dispatchPrefix, err := listenerwire.CatchupDispatchReplyPrefix(identity)
	if err != nil {
		t.Fatalf("Dispatch's reply prefix: %v", err)
	}
	daemonPrefix, err := native.DaemonReplyPrefix(infraToken)
	if err != nil {
		t.Fatalf("the daemon's reply prefix: %v", err)
	}
	for _, row := range []struct {
		name, subject, family string
		served                bool
	}{
		{"session: unfollow", native.CatchupPrefix + "unfollow.session." + sid + "." + ctx, listenerwire.CatchupImportReplyPrefix, true},
		{"session: tail", native.CatchupPrefix + "tail.session." + sid + "." + ctx, listenerwire.CatchupImportReplyPrefix, true},
		{"session: a read with no context on read-other-kinds", native.CatchupPrefix + "read.session." + sid, listenerwire.CatchupImportReplyPrefix, true},
		{"dispatch: its removal", native.CatchupPrefix + "unfollow.dispatch." + identity, dispatchPrefix + ".", true},
		{"dispatch: a read on read-other-kinds", native.CatchupPrefix + "read.dispatch." + identity, dispatchPrefix + ".", true},
		{"dispatch: an identity of two tokens", native.CatchupPrefix + "read.dispatch.dispatch.example", "", true},
		{"daemon: its read", native.CatchupPrefix + "read.daemon." + infraToken, daemonPrefix + ".", true},
		{"daemon: a token that is no project token", native.CatchupPrefix + "read.daemon.Not-A-Token", "", true},
		{"operator: the replay", native.CatchupPrefix + "replay.operator.catchup-operator", natsgrant.OperatorInbox + ".", true},
		{"operator: a read on read-other-kinds", native.CatchupPrefix + "read.operator.catchup-operator", natsgrant.OperatorInbox + ".", true},
		{"other kinds: role", native.CatchupPrefix + "read.role.ses_catchup_role", "", false},
		{"other kinds: sessions", native.CatchupPrefix + "read.sessions." + sid + "." + ctx, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			family, served := catchup.ReplyFamily(row.subject)
			if family != row.family || served != row.served {
				t.Errorf("the reply family of %s is %q, served %t; want %q, served %t", row.subject, family, served, row.family, row.served)
			}
		})
	}
}
