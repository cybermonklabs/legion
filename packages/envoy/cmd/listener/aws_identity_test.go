package main

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestListenerBinaryAdmitsOnlyTheListedAWSRoleBesideKubernetes(t *testing.T) {
	t.Parallel()
	const (
		role      = "arn:aws:iam::123456789012:role/workloads/dispatch"
		otherRole = "arn:aws:iam::123456789012:role/workloads/other"
		audience  = "envoy-aws"
	)
	aws, kubernetes, actor := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	awsKey := aws.PublishKey(t, "aws")
	kubernetesKey := kubernetes.PublishKey(t, "kubernetes")
	actorKey := actor.PublishKey(t, "actor")
	const actorSubject = "agent:trial:builder"
	awsToken := func(subject, principal, aud string) string {
		claims := aws.Claims(subject, aud)
		claims["exp"] = time.Now().Add(5 * time.Minute).Unix()
		claims["https://sts.amazonaws.com/"] = map[string]string{"aws_account": "123456789012", "principal_id": principal}
		return aws.Mint(t, awsKey, claims)
	}
	listener := startListenerProcess(t, armedListenerBinary(t), testnats.URL(t), "role-identity",
		"ENVOY_OIDC_ISSUER=cluster="+kubernetes.URL()+",substrate="+actor.URL(),
		"ENVOY_OIDC_AUDIENCE="+listenerTestAudience,
		"ENVOY_OIDC_ACCOUNTS="+listenerTestSubject+"=cluster,"+actorSubject+"=substrate",
		"ENVOY_OIDC_AWS_ISSUER="+aws.URL(),
		"ENVOY_OIDC_AWS_AUDIENCE="+audience,
		"ENVOY_OIDC_AWS_ROLES="+role,
		"ENVOY_DISPATCH_PRINCIPAL="+role)
	listener.waitHealthy(t)
	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
	const sessions = "/v1/sessions"
	const liveRegistration = "/v1/registry/absent-role-identity-session?view=live-move-registration"
	for _, test := range []struct {
		name, route, token string
		want               int
	}{
		{"listed role", sessions, awsToken(role, role, audience), http.StatusOK},
		{"role unlisted by the same issuer", sessions, awsToken(otherRole, otherRole, audience), http.StatusUnauthorized},
		{"the listed subject with a different requesting role", sessions, awsToken(role, otherRole, audience), http.StatusUnauthorized},
		{"token for another service", sessions, awsToken(role, role, "dispatch"), http.StatusUnauthorized},
		{"Kubernetes caller", sessions, kubernetes.Mint(t, kubernetesKey, kubernetes.Claims(listenerTestSubject, listenerTestAudience)), http.StatusOK},
		{"Agent Substrate actor", sessions, actor.Mint(t, actorKey, actor.Claims(actorSubject, listenerTestAudience)), http.StatusOK},
		{"the Kubernetes subject from the actor issuer", sessions, actor.Mint(t, actorKey, actor.Claims(listenerTestSubject, listenerTestAudience)), http.StatusUnauthorized},
		{"the Dispatch principal reaches the registration lookup", liveRegistration, awsToken(role, role, audience), http.StatusNotFound},
		{"the actor cannot read the live move registration", liveRegistration, actor.Mint(t, actorKey, actor.Claims(actorSubject, listenerTestAudience)), http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := mustRequest(t, http.MethodGet, base+test.route).WithContext(testwait.Context(t))
			request.Header.Set("Authorization", "Bearer "+test.token)
			status, body := do(t, request)
			if status != test.want {
				t.Fatalf("status %d, want %d: %s", status, test.want, body)
			}
		})
	}
}

func TestListenerRequiresIssuerOnNamedDispatchPrincipal(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "ENVOY_DISPATCH_PRINCIPAL" {
			return listenerTestSubject
		}
		return ""
	}
	_, err := listenerDispatchPrincipal(getenv, "cluster=https://cluster.example,substrate=https://substrate.example", nil, nil, nil, &namedListenerIdentities{})
	if err == nil {
		t.Fatal("listener accepted a privileged principal with no named issuer")
	}
}
