//go:build unix

package natscallout

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/natsgrant"
)

// namedIssuers is the identity providers' settings of a broker whose BROKER_K8S_OIDC_ISSUER names
// two issuers, first and second.
func namedIssuers(t *testing.T) boot.Settings {
	t.Helper()
	settings, err := boot.Load(func(name string) string {
		return map[string]string{
			"BROKER_K8S_OIDC_ISSUER":   "first=https://oidc.first.example,second=https://oidc.second.example",
			"BROKER_K8S_OIDC_AUDIENCE": "agent-secrets",
		}[name]
	})
	require.NoError(t, err)
	return settings
}

// requireNotListed fails t unless err is the refusal service_not_listed in reason's words.
func requireNotListed(t *testing.T, err error, reason string) {
	t.Helper()
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "it was admitted: %v", err)
	require.Equal(t, labelServiceNotListed, refused.Label)
	require.Equal(t, reason, refused.Reason)
}

// TestAServiceTokenIsTakenFromTheIssuersItsEntryNames: a Kubernetes service's token is taken only
// from an issuer its BROKER_NATS_SERVICES entry names, and an entry that names none takes the first
// issuer of BROKER_K8S_OIDC_ISSUER alone: the same account's token from another issuer is another
// cluster's ServiceAccount, refused as an account no entry lists. A Google entry names no issuer,
// and a subject no entry lists is refused from every issuer.
func TestAServiceTokenIsTakenFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	const stranger = "system:serviceaccount:example-ns:stranger"
	now := time.Now()
	services, err := config.ParseNATSServices("daemon/-/*="+daemonAccount+" listener/example-hub/*="+listenerAccount+"=first,second"+
		" measure/-/*=google:"+measureAccount, namedIssuers(t))
	require.NoError(t, err)
	token := func(account, issuer string) platformToken {
		return platformToken{account: account, issuer: issuer, issued: now, expiry: now.Add(time.Hour)}
	}
	tokens := map[string]platformToken{
		"daemon-of-first":    token(daemonAccount, "first"),
		"daemon-of-second":   token(daemonAccount, "second"),
		"listener-of-first":  token(listenerAccount, "first"),
		"listener-of-second": token(listenerAccount, "second"),
		"stranger-of-first":  token(stranger, "first"),
		"stranger-of-second": token(stranger, "second"),
		"measure":            {account: measureAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
	}
	deps := Deps{ServiceToken: serviceTokens(tokens)}
	for raw, listed := range map[string]bool{
		"daemon-of-first": true, "daemon-of-second": false,
		"listener-of-first": true, "listener-of-second": true,
		"stranger-of-first": false, "stranger-of-second": false,
		"measure": true,
	} {
		t.Run(raw, func(t *testing.T) {
			_, err := Decide(t.Context(), deps, services, serviceRequest(raw))
			if listed {
				require.NoError(t, err)
				return
			}
			requireNotListed(t, err, "service not listed: "+tokens[raw].account)
		})
	}
}

// TestAnEdgeListenersTokenIsTakenFromTheIssuersItsEntryNames: an edge listener's token is taken
// only from an issuer its entry names, as every Kubernetes service's is: its token of the issuer
// its entry names is answered with the edge's grant (natsgrant.Edge), and its token of another
// issuer is refused as an account no entry lists, never answered with that grant.
func TestAnEdgeListenersTokenIsTakenFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services, err := config.ParseNATSServices("edge-listener/edge-a="+edgeAccount+"=first", namedIssuers(t))
	require.NoError(t, err)
	tokens := map[string]platformToken{
		"edge-of-first":  {account: edgeAccount, issuer: "first", issued: now, expiry: now.Add(time.Hour)},
		"edge-of-second": {account: edgeAccount, issuer: "second", issued: now, expiry: now.Add(time.Hour)},
	}
	deps := Deps{ServiceToken: serviceTokens(tokens)}
	decision, err := Decide(t.Context(), deps, services, serviceRequest("edge-of-first"))
	require.NoError(t, err)
	want, err := natsgrant.Edge("edge-a")
	require.NoError(t, err)
	want.PublishDeny = append(want.PublishDeny, "notifications.envoy.deliver.registered.*")
	require.Equal(t, Decision{Name: "edge-listener/edge-a", Grant: want, Expires: now.Add(time.Hour)}, decision)
	_, err = Decide(t.Context(), deps, services, serviceRequest("edge-of-second"))
	requireNotListed(t, err, "service not listed: "+edgeAccount)
}

// TestTheNatsCalloutRefusesAnUnnamedIssuer: one account named in a stepdown entry that names the
// second issuer and in a jsread entry that names none, so the first: the callout picks the entry
// by the connection's user before it judges the issuer, so each user is held to its own entry's
// issuers. The user stepdown is admitted with a token of the second issuer and refused one of the
// first; the user service is admitted with a token of the first and refused one of the second.
// Each refusal is service_not_listed in the same words as an account with no entry for that user,
// "service not listed: <account>" with " as user stepdown" for the stepdown user, and names no
// issuer.
func TestTheNatsCalloutRefusesAnUnnamedIssuer(t *testing.T) {
	t.Parallel()
	const both = "system:serviceaccount:example-ns:example-legion"
	now := time.Now()
	services, err := config.ParseNATSServices("jsread/-/*="+both+" stepdown/-/*="+both+"=second", namedIssuers(t))
	require.NoError(t, err)
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"of-first":  {account: both, issuer: "first", issued: now, expiry: now.Add(time.Hour)},
		"of-second": {account: both, issuer: "second", issued: now, expiry: now.Add(time.Hour)},
	})}

	decision, err := Decide(t.Context(), deps, services, stepDownRequest("of-second"))
	require.NoError(t, err, "the user stepdown with a token of the issuer its entry names")
	require.Equal(t, Decision{Name: "stepdown/" + both, Grant: natsgrant.StepDown(), Expires: now.Add(time.Hour)}, decision)
	decision, err = Decide(t.Context(), deps, services, serviceRequest("of-first"))
	require.NoError(t, err, "the user service with a token of the issuer its entry takes")
	require.Equal(t, Decision{Name: "jsread/" + both, Grant: natsgrant.JSRead(), Expires: now.Add(time.Hour)}, decision)

	_, err = Decide(t.Context(), deps, services, stepDownRequest("of-first"))
	requireNotListed(t, err, "service not listed: "+both+" as user stepdown")
	_, err = Decide(t.Context(), deps, services, serviceRequest("of-second"))
	requireNotListed(t, err, "service not listed: "+both)
}

func TestCaptureReadAndJSReadGiveOneKubernetesAccountSeparateGrants(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:example-worker"
	now := time.Now()
	expiry := now.Add(30 * time.Minute)
	services, err := config.ParseNATSServices("jsread/-/*="+account+" capture-read/-/*="+account, namedIssuers(t))
	require.NoError(t, err)
	require.Len(t, services, 2)
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"listed":       {account: account, issuer: "first", issued: now, expiry: expiry},
		"other-issuer": {account: account, issuer: "second", issued: now, expiry: expiry},
		"other-pod":    {account: "system:serviceaccount:other-ns:example-worker", issuer: "first", issued: now, expiry: expiry},
		"google":       {account: measureAccount, google: true, issued: now, expiry: expiry},
	})}
	captureRequest := func(token string) Request {
		req := serviceRequest(token)
		req.User = "capture-read"
		return req
	}

	_, err = Decide(t.Context(), deps, services[:1], captureRequest("listed"))
	requireNotListed(t, err, "service not listed: "+account+" as user capture-read")
	_, err = Decide(t.Context(), deps, services[1:], serviceRequest("listed"))
	requireNotListed(t, err, "service not listed: "+account)
	_, err = Decide(t.Context(), deps, services, captureRequest("other-issuer"))
	requireNotListed(t, err, "service not listed: "+account+" as user capture-read")
	_, err = Decide(t.Context(), deps, services, captureRequest("other-pod"))
	requireNotListed(t, err, "service not listed: system:serviceaccount:other-ns:example-worker as user capture-read")

	// Exercise the runtime provider check even if an in-memory entry bypasses the parser.
	googleEntry := services[1]
	googleEntry.Account = identity.Account{Kind: google.Kind, Address: measureAccount}
	googleEntry.Issuers = nil
	_, err = Decide(t.Context(), deps, []config.NATSService{googleEntry}, captureRequest("google"))
	requireNotListed(t, err, "service not listed: "+measureAccount+" as user capture-read")

	capture, err := Decide(t.Context(), deps, services, captureRequest("listed"))
	require.NoError(t, err)
	require.Equal(t, "capture-read/"+account, capture.Name)
	require.Equal(t, expiry, capture.Expires)
	require.ElementsMatch(t, []string{
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
	}, capture.Grant.Publish)
	require.Equal(t, []string{"_INBOX_envoy._capture_read.>"}, capture.Grant.Subscribe)
	require.Empty(t, capture.Grant.PublishDeny)
	require.Empty(t, capture.Grant.SubscribeDeny)

	jsread, err := Decide(t.Context(), deps, services, serviceRequest("listed"))
	require.NoError(t, err)
	require.Equal(t, Decision{Name: "jsread/" + account, Grant: natsgrant.JSRead(), Expires: expiry}, jsread)
	require.Contains(t, jsread.Grant.Publish, "$JS.API.STREAM.NAMES")
	require.NotContains(t, jsread.Grant.Publish, "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS")
}
