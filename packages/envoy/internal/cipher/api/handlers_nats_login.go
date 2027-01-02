package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const natsLoginIntrospectPath = "/v1/nats/login/introspect"

// NATSLogin is what POST /v1/nats/login/introspect answers from. Introspect reads a token as the login of the
// NATS hub in this process does. Database is the id of the login's database, "" while it is not read.
type NATSLogin struct {
	Introspect func(ctx context.Context, token string) (oauthwire.Introspection, error)
	Database   func() string
}

// loginIntrospectionResponse is POST /v1/nats/login/introspect's answer: oauthwire.LoginIntrospection itself,
// named here because the broker's generated HTTP reference documents a route's answer from a type this package
// declares.
type loginIntrospectionResponse = oauthwire.LoginIntrospection

// introspectForTheHubsLogin is POST /v1/nats/login/introspect: a form with the access token to read back and
// left_ms, the whole milliseconds that the login has left for its whole decision. The question ends left_ms after
// the request arrives, so the check of the caller's account counts too, and the hold gate keeps its reserve of
// that time for the rest of the decision, as it does for a sign-in in this process. The refusals are introspect's.
func (s *server) introspectForTheHubsLogin(w http.ResponseWriter, r *http.Request, _ string) {
	began := answer.FromContext(r.Context()).Arrived(s.clock)
	token, ok := tokenOfForm(w, r)
	if !ok {
		return
	}
	left, err := strconv.ParseInt(r.PostForm.Get(oauthwire.FormLeft), 10, 64)
	if err != nil || left < 1 || left > oauthwire.MaxLoginLeft.Milliseconds() {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", fmt.Sprintf("%s must be a whole number of milliseconds from 1 to %d",
			oauthwire.FormLeft, oauthwire.MaxLoginLeft.Milliseconds()))
		return
	}
	ctx, cancel := s.clock.WithDeadline(r.Context(), began.Add(time.Duration(left)*time.Millisecond))
	defer cancel()
	var answer loginIntrospectionResponse
	read, err := s.deps.NATSLogin.Introspect(ctx, token)
	if err != nil {
		refuseIntrospection(w, err)
		return
	}
	answer = oauthwire.ForLogin(read, s.deps.NATSLogin.Database())
	writeJSON(w, http.StatusOK, answer)
}
