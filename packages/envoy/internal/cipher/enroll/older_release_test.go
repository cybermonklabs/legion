package enroll

import (
	_ "embed"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/oidc"
)

// olderRows is what a broker of a release that knows no origin stored, as its database held it.
//
//go:embed testdata/older_release_rows.json
var olderRows []byte

const (
	olderPod       = "0f7c1c0e-1111-4222-8333-444455556666"
	olderDaemonPod = "0f7c1c0e-1111-4222-8333-444455557777"
	olderMachines  = "example-pool@example-project.iam.gserviceaccount.com"
)

func (r endRig) takeOlderRows(t *testing.T) (betweenItsGoogleTokens time.Time) {
	t.Helper()
	pool := r.svc.Store.Pool
	var rows map[string][]map[string]any
	require.NoError(t, json.Unmarshal(olderRows, &rows))
	for _, table := range []string{"launcher_credentials", "enrollments", "oauth_access_tokens"} {
		columns := strings.Join(slices.Sorted(maps.Keys(rows[table][0])), ", ")
		_, err := pool.Exec(t.Context(), `insert into `+table+` (`+columns+`) select `+columns+` from jsonb_populate_recordset(null::`+table+`, $1)`, rows[table])
		require.NoError(t, err, "take the older rows of %s", table)
	}
	var passed int64
	require.NoError(t, pool.QueryRow(t.Context(), `select extract(epoch from now() - max(created_at))::bigint from launcher_credentials`).Scan(&passed))
	for _, move := range []string{
		`update launcher_credentials set expires_at = expires_at + make_interval(secs => $1)`,
		`update enrollments set lease_expires_at = lease_expires_at + make_interval(secs => $1)`,
		`update oauth_access_tokens set expires_at = expires_at + make_interval(secs => $1),
			request = jsonb_set(request, '{session,subject_token,iat}', to_jsonb((request #> '{session,subject_token,iat}')::bigint + $1::bigint))`,
	} {
		_, err := pool.Exec(t.Context(), move, passed)
		require.NoError(t, err)
	}
	require.NoError(t, pool.QueryRow(t.Context(), `select to_timestamp(min((request #> '{session,subject_token,iat}')::bigint) + 30)
		from oauth_access_tokens where request #>> '{session,subject_token,email}' = $1`, olderMachines).Scan(&betweenItsGoogleTokens))
	return betweenItsGoogleTokens
}

func (r endRig) keysOf(t *testing.T, sql string) map[string]string {
	t.Helper()
	keys := map[string]string{}
	rows, err := r.svc.Store.Pool.Query(t.Context(), sql)
	require.NoError(t, err)
	var name, key string
	_, err = pgx.ForEachRow(rows, []any{&name, &key}, func() error {
		keys[name] = key
		return nil
	})
	require.NoError(t, err)
	return keys
}

func TestRowsOfAnOlderReleaseEndWithTheirPodOrAccount(t *testing.T) {
	t.Parallel()
	r := newEndRig(t)
	cutoff := r.takeOlderRows(t)
	r.svc.Policy = fleets(map[string]string{olderMachines: "example-pool"})
	r.svc.ServiceLogins = map[string]ServiceLogin{"system:serviceaccount:example-ns:example-daemon": {Service: "legion-daemon"}}
	r.svc.ServicesByAccount = map[string]string{"system:serviceaccount:example-ns:example-worker": "legion-daemon"}
	r.svc.Issuers = []oidc.NamedIssuer{{URL: "http://127.0.0.1:23462"}}
	tokens := r.keysOf(t, `select request #>> '{session,extra,session}', signature from oauth_access_tokens`)
	logins := r.keysOf(t, `select coalesce(l.pod_uid, e.runtime_id), l.id::text from launcher_credentials l
		left join enrollments e on e.launcher_credential_id = l.id and l.pod_uid is null`)
	enrollments := r.keysOf(t, `select runtime_id, id::text from enrollments`)
	live := map[string]bool{}
	for kind, keys := range map[string]map[string]string{"the token of ": tokens, "the login of ": logins, "the enrollment of ": enrollments} {
		require.Len(t, keys, 4)
		for name := range keys {
			live[kind+name] = true
		}
	}
	requireLive := func(when string, ended ...string) {
		t.Helper()
		for _, name := range ended {
			require.True(t, live[name], "%s was not live before", name)
			live[name] = false
		}
		got := map[string]bool{}
		for name, signature := range tokens {
			_, err := r.tokens.GetAccessTokenSession(t.Context(), signature, oauthstore.NewExchangeSession())
			if err != nil && !errors.Is(err, oauth2.ErrNotFound) && !errors.Is(err, oauth2.ErrInactiveToken) {
				t.Fatalf("read the token of %s: %v", name, err)
			}
			got["the token of "+name] = err == nil
		}
		for name, id := range logins {
			_, served, err := r.svc.AuthenticateLauncher(t.Context(), id)
			require.NoError(t, err)
			got["the login of "+name] = served
		}
		for name, id := range enrollments {
			_, err := r.svc.Renew(t.Context(), id, "")
			if err != nil && !errors.Is(err, ErrNotLive) && !errors.Is(err, ErrMachineLoginEnded) {
				t.Fatalf("renew the enrollment of %s: %v", name, err)
			}
			got["the enrollment of "+name] = err == nil
		}
		require.Equal(t, live, got, when)
	}
	requireLive("before the ends")

	met := r.end(t, podEnd(olderPod))
	require.Empty(t, met.Logins)
	require.EqualValues(t, 1, met.Enrollments)
	requireLive("after the end of a pod that a daemon enrolled", "the token of ses_ended", "the enrollment of "+olderPod)

	met = r.end(t, podEnd(olderDaemonPod))
	require.Equal(t, []string{logins[olderDaemonPod]}, idsOf(met))
	require.Zero(t, met.Enrollments)
	requireLive("after the end of a daemon's pod", "the login of "+olderDaemonPod)

	met = r.end(t, serviceends.End{Kind: serviceends.KindAccount, Record: olderMachines, Reason: "its token leaked", By: "operator@example.com", At: cutoff})
	require.Equal(t, []string{logins["example-box-1"]}, idsOf(met))
	requireLive("after the end of the machines' account", "the token of example-pool-1", "the login of example-box-1", "the enrollment of example-box-1")
}

func idsOf(met Inspection) (ids []string) {
	for _, id := range loginIDs(met) {
		ids = append(ids, id.String())
	}
	return ids
}
