package bus

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// A CI copy is stored on ENVOY_CI_COPIES under a Nats-Msg-Id of 22 characters: the first 128 bits
// of an HMAC-SHA256 over envoy-ci-copy-id, a NUL and the copy's subject, keyed with the private key
// that PublishCICopyWithin is given, in base64url. A client that holds a message id key stores the
// same 22 characters, not the keyed storage form of envoy.storage.v1. and 64 hex digits. A resend
// stores no second copy, and the same key on another subject stores its own.
// Mutants: ForwardMsgID of the key and the subject, the id before (fails on the literal); the id
// passed through the client's storage id (the keyed row fails); the subject left out (the copy on
// the second subject is taken for a duplicate; fails).
func TestACICopyIsStoredUnderA22CharacterIDWithOrWithoutAMessageIDKey(t *testing.T) {
	t.Parallel()
	const privateKey = "ci-webhook.37d0912d8bfabc0c754b50949d9f157321576b3ba678a0eff26de24d03cc5ed0"
	// Python's hmac module made each id, outside this code (openssl dgst -sha256 -hmac gives the same):
	// python3 -c 'import base64,hashlib,hmac,sys; print(base64.urlsafe_b64encode(hmac.new(sys.argv[1].encode(), ("envoy-ci-copy-id\0"+sys.argv[2]).encode(), hashlib.sha256).digest()[:16]).rstrip(b"=").decode())' <key> <subject>
	want := []struct{ subject, id string }{
		{"envoy.ci.copies.acme.widgets.workflow_job.completed", "h2hA2XmYc6c__mNAf_QJDA"},
		{"envoy.ci.copies.acme.widgets.workflow_job.queued", "yz7aVS25uEugBjtLKBPDrA"},
	}
	for _, keyed := range []bool{false, true} {
		t.Run(fmt.Sprintf("message id key=%t", keyed), func(t *testing.T) {
			t.Parallel()
			env := func(string) (string, bool) { return "", false }
			if keyed {
				env = messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))
			}
			client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(env))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			if stored := client.storageID(messageStorageKind, privateKey); keyed != KeyedMessageID(string(stored)) {
				t.Fatalf("the client stores other messages under %q; want a keyed storage id only with the key (%t)", stored, keyed)
			}
			info, err := client.JS().AddStream(&nats.StreamConfig{
				Name: ciCopyStream, Subjects: []string{topology.CICopiesSubjects}, Storage: nats.MemoryStorage, Duplicates: time.Hour,
			})
			if err != nil {
				t.Fatalf("make CI copy stream: %v", err)
			}
			epoch := StreamEpoch(info.Created)
			for _, subject := range []string{want[0].subject, want[0].subject, want[1].subject} {
				item := ciTestEnvelope
				item.Topic = subject
				if _, err := client.PublishCICopyWithin(rowWait(t), item, privateKey, epoch, nil); err != nil {
					t.Fatalf("store the copy on %s: %v", subject, err)
				}
			}
			info, err = client.JS().StreamInfo(ciCopyStream)
			if err != nil {
				t.Fatalf("read CI copy stream: %v", err)
			}
			var held []*nats.RawStreamMsg
			for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
				msg, err := client.JS().GetMsg(ciCopyStream, seq)
				if err != nil {
					t.Fatalf("read message %d of %s: %v", seq, ciCopyStream, err)
				}
				if !strings.HasPrefix(msg.Subject, cievidence.CopiesFenceSubjectPrefix) {
					held = append(held, msg)
				}
			}
			if len(held) != len(want) {
				t.Fatalf("%s holds %d copies; want %d: one for the copy and its resend, one for the other subject", ciCopyStream, len(held), len(want))
			}
			for i, msg := range held {
				if got := msg.Header.Get(nats.MsgIdHdr); msg.Subject != want[i].subject || got != want[i].id {
					t.Errorf("copy %d is on %s under the id %q, %d characters; want %s under the 22-character %q",
						i, msg.Subject, got, len(got), want[i].subject, want[i].id)
				}
			}
		})
	}
}
