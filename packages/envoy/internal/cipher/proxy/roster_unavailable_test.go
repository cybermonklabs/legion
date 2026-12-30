package proxy

import (
	"fmt"
	"net"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestAnAirlockRefusalOfAStaleRosterIsUnavailable: a grant whose session is a person's pod of a
// role namespace whose roster group has no read two hours old or newer is refused 503
// ROSTER_UNAVAILABLE, which a command sends again, and never 407 GRANT_NOT_LIVE, which it reads as
// final and stops on. The grant is not ended: the broker leaves it for the read that recovers. A
// grant one of whose names has a requesters group with no fresh read is refused the same way
// (requests' requesterGroupUnread, which is podperson.ErrRosterUnavailable to errors.Is; requests'
// TestRoleReaderGrantChecksCurrentPlacementAndGroup holds that). The controls: a grant that has
// ended, bare and as the EndedGrantError AirlockConnection answers for a row it found ended, keeps
// its 407 GRANT_NOT_LIVE.
//
// The named revert: drop the podperson.ErrRosterUnavailable case from refusalFor, and the stale
// roster answers 407 GRANT_NOT_LIVE, which stops the command for good.
func TestAnAirlockRefusalOfAStaleRosterIsUnavailable(t *testing.T) {
	t.Parallel()
	stale := fmt.Errorf("%w: the roster group engineering@example.com of the namespace %q has no read two hours old or newer", podperson.ErrRosterUnavailable, "engineering")
	for _, row := range []struct {
		name   string
		why    error
		status int
		code   string
	}{
		{"a stale roster", stale, http.StatusServiceUnavailable, codeRosterUnavailable},
		{"the control: an ended grant", requests.ErrGrantNotLive, http.StatusProxyAuthRequired, codeGrantNotLive},
		{"the control: a grant the broker found ended", &requests.EndedGrantError{GrantID: "grant-1", Reason: &requests.EndedGrant{GrantID: "grant-1", Why: requests.GrantRevoked}},
			http.StatusProxyAuthRequired, codeGrantNotLive},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, Options{})
			r.grants.refuseConnection(workerPlaceholder, row.why)
			answer := connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			if answer.status != row.status || answer.header.Get("Cipher-Proxy-Code") != row.code {
				t.Fatalf("the CONNECT answered %d %q; want %d %s", answer.status, answer.header.Get("Cipher-Proxy-Code"), row.status, row.code)
			}
		})
	}
}
