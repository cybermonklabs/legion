//go:build unix

package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func TestBrokerBinaryScopesAWSNATSRole(t *testing.T) {
	t.Parallel()
	const (
		apiAudience  = "example-broker-http"
		natsAudience = "example-broker-nats"
		apiRole      = "arn:aws:iam::123456789012:role/http/dispatch"
		natsRole     = "arn:aws:iam::123456789012:role/nats/dispatch"
		allowed      = "notifications.dispatch.broker-fixture"
		denied       = "ungranted.broker-fixture"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "aws-rs256")
	keys := testnats.NewCalloutKeys(t)
	observerSeed, observerKey := testnats.User(t)
	hub := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: observerKey, Subscribe: []string{allowed}})
	observer, err := testnats.ConnectSeed(t, hub, observerSeed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	received, err := observer.SubscribeSync(allowed)
	if err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(calloutSeedEnv(t, keys),
		giveUp,
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+emptyMemoryFile(t),
		"BROKER_AWS_OIDC_ISSUER="+issuer.URL(),
		"BROKER_AWS_OIDC_AUDIENCE="+apiAudience,
		"BROKER_API_ACCOUNTS=dispatch="+apiRole,
		"BROKER_NATS_URLS="+hub,
		"BROKER_NATS_AWS_AUDIENCE="+natsAudience,
		"BROKER_NATS_SERVICES=dispatch/example-hub/*="+natsRole,
	)})
	broker.Await(t, "broker: the NATS auth service is answering")
	for _, row := range []struct {
		name, role, audience string
		want                 error
	}{
		{"listed role", natsRole, natsAudience, nil},
		{"role listed only for HTTP", apiRole, natsAudience, nats.ErrAuthorization},
		{"HTTP audience on a NATS role", natsRole, apiAudience, nats.ErrAuthorization},
		{"listed role still active", natsRole, natsAudience, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			claims := issuer.Claims(row.role, row.audience)
			claims["exp"] = time.Now().Add(2 * time.Minute).Unix()
			claims["https://sts.amazonaws.com/"] = map[string]string{"aws_account": "123456789012", "principal_id": row.role}
			token := issuer.Mint(t, key, claims)
			refusals := make(chan error, 4)
			conn, err := nats.Connect(hub, nats.UserInfo(natscred.ServiceUser, token), nats.NoReconnect(),
				nats.Timeout(5*time.Second), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
					refusals <- err
				}))
			if !errors.Is(err, row.want) {
				t.Fatalf("NATS CONNECT returned %v, want %v", err, row.want)
			}
			if err != nil {
				return
			}
			defer conn.Close()
			if err := conn.Publish(allowed, []byte(row.name)); err != nil {
				t.Fatal(err)
			}
			if err := conn.Publish(denied, nil); err != nil {
				t.Fatal(err)
			}
			if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			refusal := testwait.Receive(t, "the ungranted subject to be refused", refusals)
			if !errors.Is(refusal, nats.ErrPermissionViolation) || !strings.Contains(refusal.Error(), denied) {
				t.Fatalf("NATS refused %v, want a permissions violation naming %s", refusal, denied)
			}
			message, err := received.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if string(message.Data) != row.name {
				t.Fatalf("observer received %q, want this role's marker %q", message.Data, row.name)
			}
		})
	}
}
