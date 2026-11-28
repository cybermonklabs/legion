package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// R24's seventh row. The retry of row (2) of TestARetryOfAWithdrawnLateForwardReachesTheRolesHolderOnce
// meets the withdrawn frame as a duplicate, and the read of whether its withdrawal mark stands fails
// (withdrawalRead): the route cannot tell whether any session will read the frame, so it answers the
// stored-copy 503 with code maybe_stored and Retry-After 1, never 200, and forwards nothing past the
// frame, so A receives nothing. The control is the same retry once the read answers: it is answered
// 200 naming A, and A receives the message once. A route that answered 200 when the read failed
// fails the first half.
func TestARetryWhoseWithdrawalCannotBeReadIsAnsweredAnError(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_unreadable_a", "ses_lateretry_unreadable_b", "lateretry-unreadable"
	const message = "a withdrawn forward whose mark cannot be read"
	toB := rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn)

	var reads atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{withdrawalRead: func(r string, seq uint64) error {
		if r != role || seq != withdrawn.seq {
			return nil
		}
		reads.Add(1)
		return errors.New("the stream did not answer the read")
	}})
	refused := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
	var refusal listenerwire.APIError
	if err := json.Unmarshal(refused.Body.Bytes(), &refusal); err != nil || refused.Code != http.StatusServiceUnavailable ||
		refusal.Code != listenerwire.CodeMaybeStored || refused.Header().Get("Retry-After") != "1" ||
		!strings.HasPrefix(refusal.Error, storedCopyUnreadablePrefix+": ") {
		t.Fatalf("the retry whose withdrawal could not be read answered %d %s (Retry-After %q), want 503 code %s under %q with Retry-After 1",
			refused.Code, refused.Body.String(), refused.Header().Get("Retry-After"), listenerwire.CodeMaybeStored, storedCopyUnreadablePrefix)
	}
	if reads.Load() == 0 {
		t.Fatal("the route never read whether the frame's withdrawal stands: the row forces nothing")
	}
	if got := framesOf(crashDrain(back, 2*time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the message %d times after a retry answered 503, want none", a, len(got))
	}

	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
	retry := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(retry.Body.Bytes(), &answer); err != nil || retry.Code != http.StatusOK || answer.Holder != a {
		t.Fatalf("control: the retry once the read answers answered %d %s, want 200 naming %s", retry.Code, retry.Body.String(), a)
	}
	if got := framesOf(crashDrain(back, 3*time.Second), message); len(got) != 1 {
		t.Fatalf("control: %s received the message %d times after the retry answered 200, want exactly once", a, len(got))
	}
	if extra := framesOf(crashDrain(toB, time.Second), message); len(extra) != 0 {
		t.Fatalf("%s, which no longer holds the role, received the message %d times", b, len(extra))
	}
}
