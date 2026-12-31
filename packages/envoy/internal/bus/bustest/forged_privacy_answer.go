package bustest

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// RequireNoForgedPrivacyAnswer has the server deliver leader answers that say open on listener's shared inbox, which host
// stored, while listener reads the answer that Dispatch stored at revision as restricted. It answers how many of them
// nats.go's own request took in the same time, which is how a test knows that they arrive while a read waits. It stops
// once that is five, or after three seconds.
func RequireNoForgedPrivacyAnswer(t testing.TB, listener *bus.Client, host *nats.Conn, revision uint64) int {
	t.Helper()
	const consumers, enough, attack = 400, 5, 3 * time.Second
	inbox := listener.Connection().NewRespInbox()
	open := `{"message":{"subject":"$KV.envoy_privacy_answer.answer","seq":1,"data":"b3Blbg==","time":"2026-12-28T00:00:00Z"}}`
	forger := testnats.ForgeReplies(t, host, bus.InterestBucket, inbox[:strings.LastIndex(inbox, ".")]+".forged", []byte(open), 100)
	ctx := testnats.Context(t)
	taken := 0
	begun := time.Now()
	for reads := 0; taken < enough && time.Since(begun) < attack; reads++ {
		if reads < consumers {
			forger.Deliver(t)
		}
		answer, err := listener.Connection().RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET.KV_envoy_privacy_answer", []byte(`{"last_by_subj":"$KV.envoy_privacy_answer.answer"}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(answer.Subject, "$KV."+bus.InterestBucket+".") {
			taken++
		}
		entry, err := bus.ReadPrivacyAnswer(ctx, listener)
		if err != nil {
			t.Fatal(err)
		}
		if entry.Kind != bus.LeaderPut || entry.Revision != revision || string(entry.Value) != bus.PrivacyAnswerRestricted {
			t.Fatalf("a listener read %q of kind %d at revision %d while the bucket holds restricted at %d", entry.Value, entry.Kind, entry.Revision, revision)
		}
	}
	forger.RequireAccepted(t)
	return taken
}
