// What the send route does with a send Dispatch marks with its role whose role moved before it
// arrived, when the send names no source session: it keeps such a send only for a session that
// holds the role live.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// noSourceSessionSendRefusal is the words the 404 of a marked send that names no source session
// ends with, after the role holder refusal's own (roleHolderRefusal).
const noSourceSessionSendRefusal = "; nothing was kept, because the send names no source_session: " +
	"a kept copy that no session took within its hour would expire with no notice to its sender"

// A send Dispatch marks with its role names no source session, so a copy kept for the role ends at
// its hour with no dead letter and no expiry notice: nobody would hear that it was never read. So
// when the role's claim names another session than the target, or none, no session holds the role
// live and no Legion daemon takes the message, the send route keeps nothing and answers the 404 a
// role publish that names no source session gets (handOffOrKeepRoleSend,
// requestRecord.refuseRoleSendNoSourceSession): the role holder refusal's reason and holder fields,
// its error saying that nothing was kept and why, the code role_not_kept that Dispatch sends the
// attempt again on (listenerwire.CodeRoleNotKept), the request line's outcome
// role_no_source_session, and the role's wake report still raised, since only the wake brings back
// a released pod for the sender's next attempt. That holds for a role nobody claims and for a
// claim whose holder's session has gone.
//
// The preserved rows: a role publish that names no source session is refused 404 as before, with
// no code; a marked send whose role another session holds live is kept for that holder, 202 kept,
// and the keep hands it to that holder at once, on the holder's own agent subject; and a marked
// send that names a source session is kept for the role's next holder, 202 kept, since its sender
// gets the copy's dead letter when its hour ends.
func TestAMarkedSendThatNamesNoSourceSessionIsKeptOnlyForALiveHolder(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	useDispatchPrincipal(rig.deps, principal)
	wakes := reportWakes(t, rig.deps)
	client := rig.harness.client
	const target = "ses_no_source_target"
	rig.register(t, target, nil)
	// sendRefused sends message to target marked with role and fails the test unless the answer is
	// the 404 that keeps nothing for role, for the reason want, naming holder, the send wrote
	// exactly one request line, a WARN with the outcome role_no_source_session and status 404, and
	// nothing is on role's kept lane.
	sendRefused := func(t *testing.T, role, message, want, holder string) {
		t.Helper()
		requestLines := func() []map[string]any {
			return linesIn(rig.harness.logs.String(), "listener send", map[string]any{"target_session": target})
		}
		before := len(requestLines())
		answer := sendMarkedByDispatch(t, rig.mux, principal, target, role, message)
		// The code is spelled here, not read from listenerwire, so the row also runs against a
		// listener that predates it and fails there on the code alone.
		var refusal struct {
			listenerwire.RoleRefusal
			Code string `json:"code"`
		}
		if err := json.Unmarshal([]byte(answer.raw), &refusal); err != nil {
			t.Fatalf("decode the refusal %s: %v", answer.raw, err)
		}
		if answer.status != http.StatusNotFound || string(refusal.Reason) != want || refusal.Holder != holder ||
			refusal.Code != "role_not_kept" || !strings.HasSuffix(refusal.Error, noSourceSessionSendRefusal) {
			t.Fatalf("a send marked with %s that names no source session: status %d, body %s; want 404 with code role_not_kept and reason %s naming holder %q, its error ending %q",
				role, answer.status, answer.raw, want, holder, noSourceSessionSendRefusal)
		}
		lines := requestLines()
		if len(lines) != before+1 {
			t.Fatalf("the send wrote %d request lines, want one: %v", len(lines)-before, lines[before:])
		}
		if line := lines[before]; line["outcome"] != "role_no_source_session" || line["status"] != float64(http.StatusNotFound) || line["level"] != "WARN" {
			t.Fatalf("the send's request line is %v, want a WARN with the outcome role_no_source_session and status 404", line)
		}
		assertNothingKept(t, client, role)
	}

	t.Run("changed: a role nobody claims keeps nothing and is refused 404, and its wake is raised", func(t *testing.T) {
		role := "no-source-unclaimed-" + id.New()
		sendRefused(t, role, "who takes this?", "unclaimed", "")
		awaitWake(t, wakes, wakeKindRole, role)
	})

	t.Run("changed: a claim whose holder's session has gone keeps nothing and is refused 404 naming that holder", func(t *testing.T) {
		role := "no-source-lapsed-" + id.New()
		holder := "ses_no_source_gone_" + id.New()
		claimRole(t, rig.deps, holder, role)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := rig.deps.sessions.Delete(ctx, holder); err != nil {
			t.Fatalf("end %s's session: %v", holder, err)
		}
		sendRefused(t, role, "are you there?", "holder_lapsed", holder)
	})

	t.Run("preserved: a role publish that names no source session to a role nobody claims is refused 404 with no code", func(t *testing.T) {
		role := "no-source-publish-" + id.New()
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", messageJSON(t, map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "message": "a publish that names no sender",
		}, nil)))
		var refusal listenerwire.RoleRefusal
		if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || recorder.Code != http.StatusNotFound ||
			refusal.Reason != "unclaimed" || strings.Contains(recorder.Body.String(), `"code"`) ||
			!strings.HasSuffix(refusal.Error, "; nothing was kept, because the publish names no source_session: "+
				"a kept copy that no session took within its hour would expire with no notice to its sender") {
			t.Fatalf("a role publish that names no source session to %s: status %d, body %s; want the 404 unclaimed it got before, with no code",
				role, recorder.Code, recorder.Body.String())
		}
		assertNothingKept(t, client, role)
	})

	t.Run("preserved: a role another session holds live is kept for that holder, 202 kept, and handed to it at once", func(t *testing.T) {
		role := "no-source-live-" + id.New()
		holder := "ses_no_source_live_" + id.New()
		claimRole(t, rig.deps, holder, role)
		kept := sendMarkedByDispatch(t, rig.mux, principal, target, role, "for the holder that took the role")
		if kept.status != http.StatusAccepted || !kept.Kept || kept.KeptUntil == 0 {
			t.Fatalf("a send marked with %s, held live by %s: status %d, body %s; want 202 kept", role, holder, kept.status, kept.raw)
		}
		if item := waitForKeptRoleMessage(t, client, role, kept.EventID); item.SourceSession != "" {
			t.Fatalf("the kept copy names source session %q, want none", item.SourceSession)
		}
		subject := contracts.LegacyAgentSubject(holder)
		waitFor(t, "the kept copy "+kept.EventID+" on the holder's agent subject "+subject, func() bool {
			for _, held := range storedEnvelopes(t, client, subject) {
				if held.item.EventID == kept.EventID {
					return true
				}
			}
			return false
		})
	})

	t.Run("preserved: a send that names a source session is kept for the role's next holder, 202 kept", func(t *testing.T) {
		role := "no-source-named-" + id.New()
		const sender = "ses_no_source_named_sender"
		encoded, err := json.Marshal(map[string]any{
			"target_session": target, "role": role, "source": "dispatch", "source_session": sender, "message": "from a named sender",
		})
		if err != nil {
			t.Fatal(err)
		}
		request := postJSON("/v1/messages/send", string(encoded))
		request = request.WithContext(withVerifiedPrincipal(request.Context(), principal))
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, request)
		var kept markedSendAnswer
		if err := json.Unmarshal(recorder.Body.Bytes(), &kept); err != nil || recorder.Code != http.StatusAccepted || !kept.Kept {
			t.Fatalf("a send marked with %s that names %s: status %d, body %s; want 202 kept", role, sender, recorder.Code, recorder.Body.String())
		}
		if item := waitForKeptRoleMessage(t, client, role, kept.EventID); item.SourceSession != sender || bus.ClassifyKeptCopy(item) != bus.KeptCopySession {
			t.Fatalf("the kept copy names source session %q (kind %d), want %s, a copy owed a dead letter", item.SourceSession, bus.ClassifyKeptCopy(item), sender)
		}
	})
}
