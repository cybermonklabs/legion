//go:build unix

package main

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

func TestBrokerBinaryScopesAWSNATSRole(t *testing.T) {
	t.Parallel()
	const (
		apiAudience  = "example-broker-http"
		natsAudience = "example-broker-nats"
		apiRole      = "arn:aws:iam::123456789012:role/http/dispatch"
		natsRole     = "arn:aws:iam::123456789012:role/nats/dispatch"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "aws-rs256")
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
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
			if err := connectService(t, hub, natscred.ServiceUser, token); !errors.Is(err, row.want) {
				t.Fatalf("NATS CONNECT returned %v, want %v", err, row.want)
			}
		})
	}
}
