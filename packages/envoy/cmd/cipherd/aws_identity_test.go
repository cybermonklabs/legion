package main

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func TestBrokerBinaryScopesAWSRoleIdentity(t *testing.T) {
	t.Parallel()
	const (
		audience    = "broker-aws-fixture"
		apiRole     = "arn:aws:iam::123456789012:role/workloads/listener"
		otherRole   = "arn:aws:iam::123456789012:role/other/listener"
		machineRole = "arn:aws:iam::123456789012:role/machines/runner"
		service     = "fixture-runner"
		secretName  = "FIXTURE_AWS_SECRET"
		secretValue = "fixture-aws-value"
		awsType     = "urn:envoy:params:oauth:token-type:aws-identity"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "aws-rs256")
	otherAlgorithm := oidctest.NewES256Key(t, "aws-es256")
	issuer.Publish(otherAlgorithm)
	elsewhere := oidctest.New(t)
	elsewhereKey := elsewhere.PublishKey(t, "other-rs256")
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-rs256")
	binary, giveUp := brokerGivingUp(t)
	secrets := writeTempFile(t, "aws-fixture-secrets.json", []byte(`{"secrets":[`+fakeSecret("example/agent-secrets/fixture-aws-secret", service, secretValue)+`]}`))
	broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		giveUp,
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secrets,
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_AWS_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_AWS_OIDC_AUDIENCE=" + audience,
		"BROKER_API_ACCOUNTS=dispatch=" + namedCaller + " listener=" + apiRole,
		"BROKER_AWS_MACHINE_ROLES=" + service + "=" + machineRole,
		"BROKER_ACCESS_TOKEN_SECONDS=900",
	}})
	mint := func(t *testing.T, issuer *oidctest.Issuer, key *oidctest.Key, subject, principal, audience string, expires time.Time) string {
		t.Helper()
		claims := issuer.Claims(subject, audience)
		claims["iat"], claims["exp"] = time.Now().Add(-time.Minute).Unix(), expires.Unix()
		if principal != "" {
			claims["https://sts.amazonaws.com/"] = map[string]string{"aws_account": "123456789012", "principal_id": principal}
		}
		return issuer.Mint(t, key, claims)
	}
	expires := time.Now().Add(3 * time.Minute).Truncate(time.Second)
	apiToken := mint(t, issuer, key, apiRole, apiRole, audience, expires)
	machineToken := mint(t, issuer, key, machineRole, machineRole, audience, expires)
	machineKey := proofKey(t)
	live := newLiveBroker(broker.Addr, machineKey)

	status, settings := live.callAs(t, http.MethodGet, "/v1/settings", "", "", "")
	if status != http.StatusOK || settings["aws_exchange_issuer"] != issuer.URL() || settings["aws_exchange_audience"] != audience {
		t.Fatalf("settings returned %d %v, want the configured AWS machine issuer and audience", status, settings)
	}
	metadata := readMetadata(t, broker.Addr)
	if !slices.Contains(metadata.SubjectTokenTypesSupported, awsType) {
		t.Fatalf("broker discovers %v as exchange subject types, want %s to be available", metadata.SubjectTokenTypesSupported, awsType)
	}

	t.Run("named caller", func(t *testing.T) {
		for _, row := range []struct {
			name, token string
			status      int
			code        string
		}{
			{"listed role", apiToken, http.StatusOK, ""},
			{"same short name from another path", mint(t, issuer, key, otherRole, otherRole, audience, expires), http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
			{"role listed only for machine exchange", machineToken, http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
			{"different principal", mint(t, issuer, key, apiRole, otherRole, audience, expires), http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
			{"missing principal", mint(t, issuer, key, apiRole, "", audience, expires), http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
			{"expired token", mint(t, issuer, key, apiRole, apiRole, audience, time.Now().Add(-time.Second)), http.StatusUnauthorized, "ACCOUNT_TOKEN_EXPIRED"},
			{"wrong audience", mint(t, issuer, key, apiRole, apiRole, "another-service", expires), http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
			{"wrong issuer", mint(t, elsewhere, elsewhereKey, apiRole, apiRole, audience, expires), http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
			{"wrong algorithm", mint(t, issuer, otherAlgorithm, apiRole, apiRole, audience, expires), http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
			{"Kubernetes caller", accountToken(t, cluster, clusterKey, namedCaller), http.StatusOK, ""},
		} {
			t.Run(row.name, func(t *testing.T) {
				status, answer := live.introspect(t, "a-token-nobody-issued", row.token)
				if status != row.status || row.code != "" && answer["code"] != row.code || row.status == http.StatusOK && answer["active"] != false {
					t.Fatalf("introspection returned %d %v, want %d %q", status, answer, row.status, row.code)
				}
			})
		}
		status, answer := live.callAs(t, http.MethodGet, "/v1/pending?approver=approver@example.com", apiToken, "", "")
		if status != http.StatusForbidden || answer["code"] != "ACCOUNT_LACKS_POWER" {
			t.Fatalf("the listener role reached pending approvals with %d %v, want 403 ACCOUNT_LACKS_POWER", status, answer)
		}
	})

	t.Run("machine exchange", func(t *testing.T) {
		form := with(exchangeForm(machineToken, "example-ec2-machine"), "subject_token_type", awsType)
		status, answer := live.exchange(t, form)
		access, _ := answer["access_token"].(string)
		credential, _ := answer["credential_id"].(string)
		if status != http.StatusOK || access == "" || credential == "" || answer["token_type"] != "DPoP" {
			t.Fatalf("machine exchange returned %d, access token %t, credential %t, type %v and error %v, want a DPoP access token and launcher credential", status, access != "", credential != "", answer["token_type"], answer["error"])
		}
		answerStatus, introspected := live.introspect(t, access, apiToken)
		exp, _ := introspected["exp"].(float64)
		validFor, _ := introspected["valid_for"].(float64)
		if answerStatus != http.StatusOK || introspected["active"] != true || introspected["service"] != service || validFor <= 0 || exp > float64(expires.Unix()) {
			t.Fatalf("introspection returned %d %v, want the selected machine role's active service token bounded by source expiry %d", answerStatus, introspected, expires.Unix())
		}
		machine := podBroker{t: t, base: live.base}
		enrolled := machine.enrolMachine(machineKey, credential, "example-ec2-machine")
		grant := machine.ask(enrolled, secretName)
		if grant.State != "granted" || grant.GrantID == nil {
			t.Fatalf("the machine's enrolled session answered %s for its service secret, want granted", grant.State)
		}
		if value := machine.values(enrolled, *grant.GrantID)[secretName]; value != secretValue {
			t.Fatal("the machine's enrolled session did not receive its service secret")
		}
		for _, row := range []struct {
			name, token, projects string
		}{
			{"role listed only as an API caller", apiToken, ""},
			{"unlisted role", mint(t, issuer, key, otherRole, otherRole, audience, expires), ""},
			{"wrong principal", mint(t, issuer, key, machineRole, otherRole, audience, expires), ""},
			{"private project requested by service alone", machineToken, "PRIVATE"},
		} {
			t.Run(row.name, func(t *testing.T) {
				request := with(form, "subject_token", row.token)
				if row.projects != "" {
					request.Set("projects", row.projects)
				}
				status, answer := live.exchange(t, request)
				if status != http.StatusBadRequest || answer["access_token"] != nil || answer["credential_id"] != nil {
					t.Fatalf("machine exchange returned status %d, error %v, access token %t, credential %t, want 400 and no credentials", status, answer["error"], answer["access_token"] != nil, answer["credential_id"] != nil)
				}
			})
		}
	})
}
