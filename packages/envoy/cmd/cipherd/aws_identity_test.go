package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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

func TestBrokerBinarySwitchesAWSRoleAtPolicyActivation(t *testing.T) {
	t.Parallel()
	const (
		audience = "broker-aws-rollout"
		roleA    = "arn:aws:iam::123456789012:role/machines/runner-a"
		roleB    = "arn:aws:iam::123456789012:role/machines/runner-b"
		service  = "fixture-runner"
		sessionA = "rollout-runner-a"
		sessionB = "rollout-runner-b"
	)
	databaseURL := storetest.URL(t)
	issuer, cluster := oidctest.New(t), oidctest.New(t)
	awsKey := issuer.PublishKey(t, "aws-rs256")
	clusterKey := cluster.PublishKey(t, "cluster-rs256")
	binary, giveUp := brokerGivingUp(t)
	env := []string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_AWS_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_AWS_OIDC_AUDIENCE=" + audience,
		"BROKER_API_ACCOUNTS=dispatch=" + apiAccount + " listener=" + listenerAccount,
		"BROKER_EXCHANGE_INTROSPECTORS=" + roleB + "=" + listenerAccount,
		"BROKER_ACCESS_TOKEN_SECONDS=900",
	}
	next := newRollout(t, slices.Concat(env, []string{emptyProfilesAt(t, 2), "BROKER_AWS_MACHINE_ROLES=" + service + "=" + roleB}))
	broker := startBroker(t, brokerOptions{Binary: binary, Env: slices.Concat(env, next.Env, []string{
		emptyProfilesAt(t, 1), "BROKER_AWS_MACHINE_ROLES=" + service + "=" + roleA,
	})})

	keyA, keyB := proofKey(t), proofKey(t)
	machineA, machineB := newLiveBroker(broker.Addr, keyA), newLiveBroker(broker.Addr, keyB)
	dispatch := accountToken(t, cluster, clusterKey, apiAccount)
	listener := accountToken(t, cluster, clusterKey, listenerAccount)
	sourceExpiry := time.Now().Add(3 * time.Minute).Unix()
	roleForm := func(role, session string) url.Values {
		claims := issuer.Claims(role, audience)
		claims["exp"] = sourceExpiry
		claims["https://sts.amazonaws.com/"] = map[string]string{"aws_account": "123456789012", "principal_id": role}
		return with(exchangeForm(issuer.Mint(t, awsKey, claims), session), "subject_token_type", oauthwire.SubjectTokenTypeAWS)
	}
	formA, formB := roleForm(roleA, sessionA), roleForm(roleB, sessionB)

	sendForm := func(client *http.Client, path string, form url.Values, bearer string) (int, []byte) {
		t.Helper()
		ctx, cancel := callContext(t)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, machineA.base+path, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatalf("cannot build the request to %s", path)
		}
		request.Header.Set("Content-Type", formContentType)
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("POST %s failed: %v", path, err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		if err != nil {
			t.Fatalf("cannot read the response to POST %s", path)
		}
		return response.StatusCode, body
	}
	postForm := func(client *http.Client, path string, form url.Values, bearer string) (int, map[string]any) {
		t.Helper()
		status, raw := sendForm(client, path, form, bearer)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil || body == nil {
			t.Fatalf("POST %s returned HTTP %d without a JSON object", path, status)
		}
		return status, body
	}
	exchange := func(machine *liveBroker, form url.Values, label string) (access, credential string) {
		t.Helper()
		status, body := postForm(machine.dpop, "/v1/oauth/token", form, "")
		access, _ = body["access_token"].(string)
		credential, _ = body["credential_id"].(string)
		if status != http.StatusOK || access == "" || credential == "" || body["token_type"] != "DPoP" {
			t.Fatalf("%s returned HTTP %d, DPoP=%t, access token=%t, launcher credential=%t. Want HTTP 200 with both credentials",
				label, status, body["token_type"] == "DPoP", access != "", credential != "")
		}
		return access, credential
	}
	requireRefused := func(machine *liveBroker, form url.Values, role, label string) {
		t.Helper()
		status, body := postForm(machine.dpop, "/v1/oauth/token", form, "")
		_, hasAccess := body["access_token"]
		_, hasCredential := body["credential_id"]
		description, _ := body["error_description"].(string)
		wantReason := "The subject token was refused: exchange: no entry lists this identity: the broker's policy lists the machine account " + role + " for no service."
		policyRefusal := strings.HasSuffix(description, wantReason)
		if status != http.StatusBadRequest || body["error"] != "invalid_request" || hasAccess || hasCredential || !policyRefusal {
			t.Fatalf("%s returned HTTP %d, invalid_request=%t, policy refusal=%t, access token field=%t, launcher credential field=%t",
				label, status, body["error"] == "invalid_request", policyRefusal, hasAccess, hasCredential)
		}
	}
	introspect := func(token, reader string) (int, map[string]any) {
		t.Helper()
		return postForm(machineA.plain, "/v1/oauth/introspect", url.Values{"token": {token}}, reader)
	}
	requireActive := func(token, reader, session, label string) float64 {
		t.Helper()
		status, body := introspect(token, reader)
		expiry, _ := body["exp"].(float64)
		if status != http.StatusOK || body["active"] != true || body["service"] != service || body["session"] != session ||
			expiry <= float64(time.Now().Unix()) || expiry > float64(sourceExpiry) {
			t.Fatalf("%s returned HTTP %d, active=%t, service matches=%t, session matches=%t, expiry=%.0f. Want the live service token bounded by its source expiry",
				label, status, body["active"] == true, body["service"] == service, body["session"] == session, expiry)
		}
		return expiry
	}
	requireInactive := func(token, reader, label string) {
		t.Helper()
		status, body := introspect(token, reader)
		if status != http.StatusOK || len(body) != 1 || body["active"] != false {
			t.Errorf("%s returned HTTP %d with active=%t. Want HTTP 200 and only {\"active\":false}", label, status, body["active"] == true)
		}
	}

	accessA, _ := exchange(machineA, formA, "role A exchange before activation")
	expiryA := requireActive(accessA, dispatch, sessionA, "role A introspection before activation")
	requireRefused(machineB, formB, roleB, "role B exchange before activation")

	next.publish(t)
	broker.AwaitRecord(t, policyActivationCommittedMessage, map[string]any{"request_id": next.request.ID, "generation": "2"})

	requireRefused(machineA, formA, roleA, "role A exchange after activation")
	if got := requireActive(accessA, dispatch, sessionA, "role A introspection after activation"); got != expiryA {
		t.Errorf("activation changed the issued role A token's expiry from %.0f to %.0f", expiryA, got)
	}
	accessB, credentialB := exchange(machineB, formB, "role B exchange after activation")
	requireActive(accessB, listener, sessionB, "role B introspection by its bound listener")

	client := ciphertest.NewClient(t, machineB.base, broker.Addr)
	status, body := enrollSessionKey(t, client, keyB, credentialB, sessionB, proofKey(t))
	var enrolled struct {
		ID string `json:"enrollment_id"`
	}
	if err := json.Unmarshal(body, &enrolled); status != http.StatusCreated || err != nil || enrolled.ID == "" {
		t.Fatalf("role B enrollment returned HTTP %d with an enrollment ID=%t. Want HTTP 201 with an enrollment ID", status, enrolled.ID != "")
	}

	requireInactive(accessB, dispatch, "role B introspection by the unbound Dispatch reader")
	status, body = sendForm(machineB.plain, revokePath, url.Values{"token": {accessB}, "client_id": {oauthwire.ExchangeClientID}}, dispatch)
	if status != http.StatusOK || len(body) != 0 {
		t.Fatalf("revocation of the role B token returned HTTP %d with %d response bytes. Want HTTP 200 with an empty response", status, len(body))
	}
	requireInactive(accessB, listener, "role B introspection by its bound listener after revocation")
}
