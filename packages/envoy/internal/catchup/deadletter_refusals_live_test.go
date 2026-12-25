//go:build natslive

package catchup_test

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/listenerwire"
)

// refusalCounts are the replica's counts of the dead letters it refused for good, by code.
func refusalCounts(t *testing.T, p *replica) (notFound, badRequest int64) {
	t.Helper()
	count := func(code listenerwire.CatchupRefusalCode) int64 {
		return counter(t, p.service, catchup.DeadLetterRefusalsSeries+`{code="`+string(code)+`"}`)
	}
	return count(listenerwire.CatchupRefusalCopyNotFound), count(listenerwire.CatchupRefusalBadRequest)
}

// A dead letter with no mailbox_stream_id, as a library of an older contract sends it, does not
// decode: it is bad_request, counted once, and the replica's log names the session, the context and
// the reason.
func TestADeadLetterThatDoesNotDecodeIsCountedAndLogged(t *testing.T) {
	r := newRig(t, rigConfig{})
	logs := &logtest.Buffer{}
	a := r.start("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	c := r.contextOf(1, rigSession, 0)
	seq, _ := r.letterCopy(c.ctx, "", "a refused message")
	body, err := json.Marshal(map[string]any{"request_id": newRequestID(), "mailbox_seq": seq, "reason": letterReason})
	if err != nil {
		t.Fatal(err)
	}
	answer := ask[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, body)
	refusedAs(t, "the dead letter with no mailbox_stream_id", listenerwire.CatchupRefusalBadRequest, answer.Result, answer.Refusal)
	if notFound, bad := refusalCounts(t, a); notFound != 0 || bad != 1 {
		t.Errorf("the replica counts %d dead letters copy_not_found and %d bad_request, want 0 and 1", notFound, bad)
	}
	lines := logs.Lines("catch-up refused a dead letter bad_request")
	for _, want := range []string{`"session":"` + rigSession + `"`, `"context":"` + c.ctx + `"`, `"reason":`, "mailbox_stream_id"} {
		if !strings.Contains(lines, want) {
			t.Errorf("the refusal's log lacks %s:\n%s", want, lines)
		}
	}
	if letters := c.deadLetters(); len(letters) != 0 {
		t.Errorf("the refused dead letter left %+v on the dead-letter subject, want nothing", letters)
	}
}
