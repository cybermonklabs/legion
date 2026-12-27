package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestADelegatedReplyIsJudgedAtItsAttemptsStoredTarget(t *testing.T) {
	t.Parallel()
	listener := newRoleRouteListener(t)
	rig := newDelegationAPIRigWithRoles(t, listener)
	const role, other = "role:acme-mapped-reviewer", "session:acme-other"
	listener.claim("acme-mapped-reviewer", rig.subject, true)
	direct := func(session string) string {
		return createdID(t, postAgentMessage(t, rig.handler, session, map[string]any{"body": "Is the release ready?", "delivery": "btw"}, "alice"))
	}
	own, others := direct(rig.subject), direct("acme-other")
	storetest.InstallRelease1Mapping(t, rig.database)
	storetest.ArmRelease1Mapping(t, rig.database)
	storetest.CarryRelease1Posts(t, rig.database, own, others)
	settleAttempt(t, rig.database, own, "session:"+rig.subject, 1, "sent", rig.subject)
	settleAttempt(t, rig.database, others, other, 1, "sent", "acme-other")
	for _, seeded := range []struct {
		target, state string
		attempt       int
	}{{role, "queued", 2}, {other, "failed", 3}} {
		if got := release1Attempt(t, rig.database, own, seeded.target); got != seeded.attempt {
			t.Fatalf("the attempt at %s is %d, want %d", seeded.target, got, seeded.attempt)
		}
		settleAttempt(t, rig.database, own, seeded.target, 1, seeded.state, "")
	}
	execRows(t, rig.database, 1, `update messages set target = $2 where id = $1`, others, role)

	reply := func(post string, attempt int) (string, map[string]any) {
		return "/api/v1/messages/" + post + "/reply", map[string]any{"attempt": attempt, "body": "The release is ready."}
	}
	for _, refused := range []struct {
		name, post string
		attempt    int
	}{
		{"another session's attempt of the subject's own message", own, 3},
		{"another session's attempt of a message that now names the subject's role", others, 1},
	} {
		t.Run(refused.name, func(t *testing.T) {
			before := delegationEffectSnapshot(t, rig)
			path, body := reply(refused.post, refused.attempt)
			requireDelegationRefusal(t, refused.name, rig.send(t, http.MethodPost, path, body, ""))
			delegationUnchanged(t, rig, before, refused.name)
		})
	}
	t.Run("an attempt kept for the subject's role", func(t *testing.T) {
		path, body := reply(own, 2)
		requireDelegationStatus(t, "the role holder's reply", rig.send(t, http.MethodPost, path, body, ""), http.StatusCreated)
		if got, want := enterPostAttemptAddresses(t, rig.database, `
			select format('%s=%s/%s by %s', attempt, comment_target, comment_attempt, session_id) from message_deliveries
			where message_id = $1 and reply_id is not null
		`, own), []string{"2=" + role + "/1 by " + rig.subject}; !slices.Equal(got, want) {
			t.Errorf("the reply is on the attempts %q, want %q", got, want)
		}
	})
}
