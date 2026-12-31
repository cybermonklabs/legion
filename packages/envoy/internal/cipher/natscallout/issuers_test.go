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
	"github.com/sjawhar/envoy/natslevel"
)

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

func requireNotListed(t *testing.T, err error, reason string) {
	t.Helper()
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "it was admitted: %v", err)
	require.Equal(t, labelServiceNotListed, refused.Label)
	require.Equal(t, reason, refused.Reason)
}

func TestAServiceTokenIsTakenFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	const stranger = "system:serviceaccount:example-ns:stranger"
	now := time.Now()
	services, err := config.ParseNATSServices("daemon/-/*="+daemonAccount+" listener/example-hub/*="+listenerAccount+"=first,second"+
		" measure/-/*=google:"+measureAccount+" operator/-/*="+operatorAccount+"=second", namedIssuers(t))
	require.NoError(t, err)
	token := func(account, issuer string) platformToken {
		return platformToken{account: account, issuer: issuer, issued: now, expiry: now.Add(time.Hour)}
	}
	tokens := map[string]platformToken{
		"daemon-of-first":    token(daemonAccount, "first"),
		"daemon-of-second":   token(daemonAccount, "second"),
		"listener-of-first":  token(listenerAccount, "first"),
		"listener-of-second": token(listenerAccount, "second"),
		"operator-of-first":  token(operatorAccount, "first"),
		"operator-of-second": token(operatorAccount, "second"),
		"stranger-of-first":  token(stranger, "first"),
		"stranger-of-second": token(stranger, "second"),
		"measure":            {account: measureAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
	}
	deps := Deps{ServiceToken: serviceTokens(tokens)}
	for raw, listed := range map[string]bool{
		"daemon-of-first": true, "daemon-of-second": false,
		"listener-of-first": true, "listener-of-second": true,
		"operator-of-first": false, "operator-of-second": true,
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

func TestAScopedDaemonsProjectsAreThoseOfItsTokensIssuer(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services, err := config.ParseNATSServices("daemon/-/-="+daemonAccount+"=first,second", namedIssuers(t))
	require.NoError(t, err)
	deps := Deps{
		ServiceToken: serviceTokens(map[string]platformToken{
			"of-first":  {account: daemonAccount, issuer: "first", issued: now, expiry: now.Add(time.Hour)},
			"of-second": {account: daemonAccount, issuer: "second", issued: now, expiry: now.Add(time.Hour)},
		}),
		DaemonProjects: func(account, issuer string) ([]string, bool) {
			return []string{"ACME"}, account == daemonAccount && issuer == "first"
		},
	}
	decision, err := Decide(t.Context(), deps, services, serviceRequest("of-first"))
	require.NoError(t, err)
	want, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"ACME"}, daemonAccount)
	require.NoError(t, err)
	require.Equal(t, want, decision.Grant)

	_, err = Decide(t.Context(), deps, services, serviceRequest("of-second"))
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "the daemon of another cluster was admitted: %v", err)
	require.Equal(t, labelHeldToProjects, refused.Label)
}

func TestAnEdgeListenersTokenIsTakenFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services, err := config.ParseNATSServices("edge-listener/edge-a/PRIV="+edgeAccount+"=first", namedIssuers(t))
	require.NoError(t, err)
	tokens := map[string]platformToken{
		"edge-of-first":  {account: edgeAccount, issuer: "first", issued: now, expiry: now.Add(time.Hour)},
		"edge-of-second": {account: edgeAccount, issuer: "second", issued: now, expiry: now.Add(time.Hour)},
	}
	deps := Deps{ServiceToken: serviceTokens(tokens)}
	decision, err := Decide(t.Context(), deps, services, serviceRequest("edge-of-first"))
	require.NoError(t, err)
	want, err := natsgrant.Edge("edge-a", []string{"PRIV"})
	require.NoError(t, err)
	require.Equal(t, Decision{Name: "edge-listener/edge-a", Grant: want, Owner: natsgrant.ListenerPairOwner("edge-a"), Expires: now.Add(time.Hour), Drawn: true}, decision)
	_, err = Decide(t.Context(), deps, services, serviceRequest("edge-of-second"))
	requireNotListed(t, err, "service not listed: "+edgeAccount)
}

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
	require.Equal(t, Decision{Name: "stepdown/" + both, Grant: natsgrant.StepDown(), Expires: now.Add(time.Hour), Drawn: true}, decision)
	decision, err = Decide(t.Context(), deps, services, serviceRequest("of-first"))
	require.NoError(t, err, "the user service with a token of the issuer its entry takes")
	require.Equal(t, Decision{Name: "jsread/" + both, Grant: natsgrant.JSRead(), Expires: now.Add(time.Hour), Drawn: true}, decision)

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
	require.Equal(t, Decision{Name: "jsread/" + account, Grant: natsgrant.JSRead(), Expires: expiry, Drawn: true}, jsread)
	require.Contains(t, jsread.Grant.Publish, "$JS.API.STREAM.NAMES")
	require.NotContains(t, jsread.Grant.Publish, "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS")
}

func TestEachAuditKindIsAnsweredWithItsOwnGrantForTheUserItConnectsAs(t *testing.T) {
	t.Parallel()
	const reader, pods = "system:serviceaccount:example-ns:audit-reader", "system:serviceaccount:example-ns:example-worker"
	now := time.Now()
	expiry := now.Add(30 * time.Minute)
	services, err := config.ParseNATSServices("audit-read/-/*="+reader+" jsread/-/*="+pods+
		" audit-drill/-/*="+pods+" audit-drill-control/-/*="+pods, namedIssuers(t))
	require.NoError(t, err)
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"of-reader": {account: reader, issuer: "first", issued: now, expiry: expiry},
		"of-pods":   {account: pods, issuer: "first", issued: now, expiry: expiry},
	})}
	as := func(user, token string) Request {
		req := serviceRequest(token)
		req.User = user
		req.Received = now
		return req
	}
	for _, row := range []struct {
		user, token, name string
		grant             natsgrant.Permissions
	}{
		{"service", "of-reader", "audit-read/" + reader, natsgrant.AuditRead()},
		{"service", "of-pods", "jsread/" + pods, natsgrant.JSRead()},
		{"audit-drill", "of-pods", "audit-drill/" + pods, natsgrant.AuditDrill()},
		{"audit-drill-control", "of-pods", "audit-drill-control/" + pods, natsgrant.AuditDrillControl()},
	} {
		for _, operatorMade := range []bool{false, true} {
			deps.StreamsOperatorMade = operatorMade
			req := as(row.user, row.token)
			decision, err := Decide(t.Context(), deps, services, req)
			require.NoError(t, err, "%s as %s, streams operator-made: %t", row.token, row.user, operatorMade)
			require.Equal(t, Decision{Name: row.name, Grant: row.grant, Expires: expiry, Drawn: true}, decision, "streams operator-made: %t", operatorMade)
			user, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), req, decision, nil, now, nil)
			require.Nil(t, refused, "%s, streams operator-made: %t", row.name, operatorMade)
			require.Equal(t, row.grant, natsgrant.Permissions{
				Publish: user.Pub.Allow, PublishDeny: user.Pub.Deny,
				Subscribe: user.Sub.Allow, SubscribeDeny: user.Sub.Deny,
			}, "the user issued to %s, streams operator-made: %t", row.name, operatorMade)
		}
	}
	_, err = Decide(t.Context(), deps, services, as("audit-drill", "of-reader"))
	requireNotListed(t, err, "service not listed: "+reader+" as user audit-drill")
}
