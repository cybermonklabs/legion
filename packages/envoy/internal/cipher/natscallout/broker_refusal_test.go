package natscallout

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
)

// The refusal of the broker's token is the one rule that joins a refresh, and it holds before any
// answer: a first refresh in which Dispatch refuses the token on every question refuses PUB's
// daemon project_access_refused, naming that Dispatch refuses the broker's token, and not
// project_access_unknown or member_kind_unknown, which would tell the operator to wait for an
// answer that cannot come. Every member kind and project answer is asked with that token, so the
// refusal is read before either (scopeGrant). Two rows: Dispatch answers the person's member kind
// and refuses every project's question; and Dispatch refuses the member-kind question too, which
// leaves the member kind unanswered. Each is refused project_access_refused, and the refresh's one
// error line names the refusal. The controls: check the projects' answers before the refusal, and
// the first row is refused project_access_unknown; check the member kind before it, and the second
// row is refused member_kind_unknown; the test fails naming that label.
func TestARefusalOfTheBrokersTokenBeforeAnyAnswerIsNamedSo(t *testing.T) {
	t.Parallel()
	refused := func(context.Context, string, string) (projectaccess.Answer, error) {
		return projectaccess.Answer{}, dispatchread.ErrBrokerRefused
	}
	for _, row := range []struct {
		name          string
		memberKind    func(context.Context, string) (string, time.Time, error)
		label, reason string
	}{
		{
			name: "every project's question refused",
			memberKind: func(context.Context, string) (string, time.Time, error) {
				return projectaccess.MemberFull, time.Now(), nil
			},
			label: labelAccessRefused, reason: "Dispatch refuses the broker's own account token",
		},
		{
			name: "the member-kind question refused too",
			memberKind: func(context.Context, string) (string, time.Time, error) {
				return "", time.Time{}, dispatchread.ErrBrokerRefused
			},
			label: labelAccessRefused, reason: "Dispatch refuses the broker's own account token",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := time.Now()
			services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}}
			tokens := map[string]platformToken{"token": {account: pubDaemonAccount, issued: now, expiry: now.Add(time.Hour)}}
			var logged bytes.Buffer
			deps := refreshedDeps(t, Deps{
				ServiceToken: serviceTokens(tokens), Exchange: exchangeOf(map[string][]string{pubDaemonAccount: {"PUB"}}),
				Access: refused, MemberKind: row.memberKind,
				Log: slog.New(slog.NewTextHandler(&logged, nil)),
			}, services)
			require.False(t, deps.held.known("PUB", entryPerson), "a refused question was held as an answer")

			_, err := Decide(t.Context(), deps, services, serviceRequest("token"))
			requireRefused(t, err, row.label, row.reason)
			require.Equal(t, 1, strings.Count(logged.String(), "level=ERROR"), "want one error line naming the refusal:\n%s", logged.String())
			require.Contains(t, logged.String(), "Dispatch refuses the broker's own account token")
		})
	}
}
