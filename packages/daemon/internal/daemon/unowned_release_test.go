package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const stoppedImplementerFailures = 3

func (r *idleRig) stoppedImplementer(t *testing.T, keepsProcess bool) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update claims set state = 'failed',
		launch_failures = $2, locator = case when $3 then locator else null end,
		updated_at = now() - interval '30 minutes' where token = $1`,
		string(r.token), stoppedImplementerFailures, keepsProcess); err != nil {
		t.Fatalf("fail the implementer: %v", err)
	}
}

func (r *idleRig) wrote(t *testing.T, token claim.Token, minutes int) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update claims
		set updated_at = now() - make_interval(mins => $2) where token = $1`, string(token), minutes); err != nil {
		t.Fatalf("backdate %s: %v", token, err)
	}
}

func (r *idleRig) releaseMark(t *testing.T) (kind, role string) {
	t.Helper()
	if err := r.pool.QueryRow(context.Background(), `select kind, role from issue_releases where issue = $1`,
		r.issue.Key).Scan(&kind, &role); err != nil {
		t.Fatalf("read the release's mark: %v", err)
	}
	return kind, role
}

func (r *idleRig) storedClaim(t *testing.T, token claim.Token) supervise.Claim {
	t.Helper()
	c, found, err := r.st.ReadClaim(context.Background(), token)
	if err != nil {
		t.Fatalf("read the stored claim: %v", err)
	}
	if !found {
		t.Fatalf("no stored claim for %s", token)
	}
	return c
}

type releasedBetweenReads struct {
	issuePods
	finish func()
	read   bool
}

func (s *releasedBetweenReads) IssueSandbox(issue string) (string, bool) {
	name, present := s.issuePods.IssueSandbox(issue)
	if !s.read {
		s.read = true
		s.finish()
	}
	return name, present
}

const secretsReleased = "legion.dev/secrets-released"

type answerStatus struct {
	http.ResponseWriter
	status int
}

func (a *answerStatus) WriteHeader(code int) {
	a.status = code
	a.ResponseWriter.WriteHeader(code)
}
