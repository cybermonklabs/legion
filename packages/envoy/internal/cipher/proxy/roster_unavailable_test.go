package proxy

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestAnAirlockRefusalOfAStaleRosterIsUnavailable: a grant whose session is a person's pod of a
// role namespace whose roster group has no read two hours old or newer is refused 503
// ROSTER_UNAVAILABLE, which a command sends again, and never 407 GRANT_NOT_LIVE, which it reads as
// final and stops on. The grant is not ended: the broker leaves it for the read that recovers. A
// grant one of whose names has a requesters group with no fresh read is refused the same way, in
// words that name that name and the group: requests.RequesterGroupUnread, which requests'
// TestRoleReaderGrantChecksCurrentPlacementAndGroup and TestAStaleRequestersGroupPausesItsGrants
// show AirlockConnection and AirlockValues answer. Each row is read both ways the proxy reads a
// grant: the connection read of a CONNECT, and the values read of a call to the bound host. The
// controls: a grant that has ended, bare and as the EndedGrantError AirlockConnection answers for a
// row it found ended, keeps its 407 GRANT_NOT_LIVE, in the words of the refusal.
//
// The named reverts: drop the podperson.ErrRosterUnavailable case from grantRefusal, and the stale
// roster answers 503 GRANT_UNREADABLE, which says only that a read did not happen; drop the
// requests.RequesterGroupUnread case, and the unread group answers in the pod roster's words, which
// name no secret.
func TestAnAirlockRefusalOfAStaleRosterIsUnavailable(t *testing.T) {
	t.Parallel()
	stale := fmt.Errorf("%w: the roster group engineering@example.com of the namespace %q has no read two hours old or newer", podperson.ErrRosterUnavailable, "engineering")
	for _, row := range []struct {
		name   string
		why    error
		status int
		code   string
		says   string
	}{
		{"a stale roster", stale, http.StatusServiceUnavailable, codeRosterUnavailable, "try again"},
		{"an unread requesters group", requests.RequesterGroupUnread{Name: "TEAM_READER", Groups: "approvers@example.com"}, http.StatusServiceUnavailable, codeRosterUnavailable,
			"TEAM_READER's requesters name the group approvers@example.com, whose members the broker has not read in the last two hours; the grant is paused, not ended, until a fresh read of that group; try again"},
		{"the control: an ended grant", requests.ErrGrantNotLive, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error()},
		{"the control: a grant the broker found ended", &requests.EndedGrantError{GrantID: "grant-1", Reason: &requests.EndedGrant{GrantID: "grant-1", Why: requests.GrantRevoked}},
			http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error()},
	} {
		t.Run(row.name+"/connection read", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, Options{})
			r.grants.refuseConnection(workerPlaceholder, row.why)
			answer := connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			if answer.status != row.status || answer.header.Get("Cipher-Proxy-Code") != row.code || !strings.Contains(answer.body, row.says) {
				t.Fatalf("the CONNECT answered %d %q %q; want %d %s saying %q", answer.status, answer.header.Get("Cipher-Proxy-Code"), answer.body, row.status, row.code, row.says)
			}
		})
		t.Run(row.name+"/values read", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, Options{})
			r.grants.refuseValues(row.why)
			answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
			if answer.StatusCode != row.status || answer.Header.Get("Cipher-Proxy-Code") != row.code || !strings.Contains(body, row.says) {
				t.Fatalf("the call answered %d %q %q; want %d %s saying %q", answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code"), body, row.status, row.code, row.says)
			}
			if strings.Contains(body, workerValue) {
				t.Fatalf("the refusal %q carries the value", body)
			}
			if seen := r.requests(); len(seen) != 0 {
				t.Fatalf("the bound host was sent %d requests; want none", len(seen))
			}
		})
	}
}
