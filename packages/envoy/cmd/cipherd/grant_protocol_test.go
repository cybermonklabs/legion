package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	grantService      = "example-grant-service"
	grantLoginAccount = "system:serviceaccount:example:grant-registrar"
	grantAccount      = "system:serviceaccount:example:grant-service"
	otherGrantAccount = "system:serviceaccount:example:other-grant-service"
)

type grantProtocolRig struct {
	pods       podclient.Pods
	pod, other podclient.Pod
	db         *pgx.Conn
	binary     string
	env        []string
	broker     *brokerProcess
}

func newGrantProtocolRig(t *testing.T, judged bool, binary string, extraEnv ...string) grantProtocolRig {
	t.Helper()
	database := storetest.URL(t)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "grant-key")
	secrets := `{"secrets":[`
	for i, entry := range []struct{ name, cap string }{
		{"HOUR_KEY", "1h"}, {"SHORT_KEY", "10m"}, {"SECOND_KEY", "1s"},
		{"TIGHT_KEY", "2m"},
		{"CONCURRENT_KEY", "1h"}, {"REVOKED_KEY", "1h"}, {"EXPIRED_KEY", "1h"}, {"POLICY_KEY", "1h"},
	} {
		if i != 0 {
			secrets += ","
		}
		secrets += fmt.Sprintf(`{"name":%q,"tags":{"owner":%q,"tier":"agent","max-grant":%q},"value":"fixture-value"}`, testSecretsPrefix+strings.ToLower(strings.ReplaceAll(entry.name, "_", "-")), grantService, entry.cap)
	}
	secrets += `,{"name":"example/agent-secrets/judged-key","tags":{"owner":"shared","tier":"human","judge":"300"},"value":"fixture-value"}`
	secrets += `,{"name":"example/agent-secrets/judged-cap-key","tags":{"owner":"shared","tier":"human","judge":"300","max-grant":"2m"},"value":"fixture-value"}`
	secrets += `,{"name":"example/agent-secrets/session-key","tags":{"owner":"` + grantService + `","tier":"agent","default-grant":"session"},"value":"fixture-value"}]}`
	file := filepath.Join(t.TempDir(), "secrets.json")
	if err := os.WriteFile(file, []byte(secrets), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"BROKER_DATABASE_URL=" + database,
		"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE=" + file,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(), "BROKER_K8S_OIDC_AUDIENCE=grant-test",
		"BROKER_SERVICE_LOGINS=" + grantService + "=" + grantLoginAccount,
		"BROKER_SERVICES=" + grantService + "=" + grantAccount + " " + grantService + "=" + otherGrantAccount,
	}
	env = append(env, extraEnv...)
	if judged {
		model, dispatch := newCountingServer(t, `{}`), newCountingServer(t, `{}`)
		env = append(env, "BROKER_JUDGE_MODEL_URL="+model.URL,
			"BROKER_JUDGE_MODEL="+testJudgeModel, "BROKER_JUDGE_MODEL_AUDIENCE="+testJudgeAudience,
			"BROKER_JUDGE_DISPATCH_URL="+dispatch.URL, "BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE="+judgeTokenFile(t))
	}
	broker := startBroker(t, brokerOptions{Binary: binary, Env: env})
	requireHealthy(t, broker.Addr)
	pods := podclient.Pods{T: t, Base: "http://" + broker.Addr, Token: podclient.IssuerTokens(t, issuer, key, "grant-test")}
	launcher := pods.LogIn(grantService, grantLoginAccount)
	pod := pods.Enroll(launcher, "grant-pod", grantAccount)
	other := pods.Enroll(launcher, "other-grant-pod", otherGrantAccount)
	db, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return grantProtocolRig{pods: pods, pod: pod, other: other, db: db, binary: binary, env: env, broker: broker}
}

type protocolGrant struct {
	RequestID       string `json:"request_id"`
	State           string `json:"state"`
	GrantID         string `json:"grant_id"`
	LifetimeSeconds *int   `json:"lifetime_seconds"`
}

func protocolGranted(t *testing.T, pods podclient.Pods, pod podclient.Pod, name string, seconds int, replaces string) protocolGrant {
	t.Helper()
	status, body := pods.Send(pod, podclient.Request{Names: []string{name}, LifetimeSeconds: &seconds, Replaces: replaces})
	var reply protocolGrant
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || reply.State != "granted" || reply.GrantID == "" || reply.LifetimeSeconds == nil || *reply.LifetimeSeconds != seconds {
		t.Fatalf("request = %d %s; want a grant for %d seconds", status, body, seconds)
	}
	return reply
}

func protocolGrantTimes(t *testing.T, db *pgx.Conn, id string) (created, expires time.Time, revoked bool) {
	t.Helper()
	if err := db.QueryRow(t.Context(), `select created_at, expires_at, revoked_at is not null from grants where id=$1`, id).Scan(&created, &expires, &revoked); err != nil {
		t.Fatal(err)
	}
	return
}

func protocolCounts(t *testing.T, rig grantProtocolRig) [3]int {
	t.Helper()
	var n [3]int
	if err := rig.db.QueryRow(t.Context(), `select (select count(*) from requests), (select count(*) from grants), (select count(*) from audit)`).Scan(&n[0], &n[1], &n[2]); err != nil {
		t.Fatal(err)
	}
	return n
}

func protocolBroker(t *testing.T, rig grantProtocolRig, params url.Values, env ...string) podclient.Pods {
	t.Helper()
	database, err := url.Parse(rig.db.Config().ConnString())
	if err != nil {
		t.Fatal("the isolated database URL could not be parsed")
	}
	query := database.Query()
	for key, values := range params {
		query[key] = values
	}
	database.RawQuery = query.Encode()
	broker := startBroker(t, brokerOptions{Binary: rig.binary, Env: append(append(append([]string{}, rig.env...), "BROKER_DATABASE_URL="+database.String()), env...)})
	pods := rig.pods
	pods.Base = "http://" + broker.Addr
	return pods
}

func protocolHoldClock(t *testing.T, rig grantProtocolRig) (time.Time, func(time.Time), podclient.Pods) {
	t.Helper()
	var schema string
	var fixed time.Time
	if err := rig.db.QueryRow(t.Context(), `select current_schema(), clock_timestamp()`).Scan(&schema, &fixed); err != nil {
		t.Fatal(err)
	}
	setClock := func(at time.Time) {
		t.Helper()
		statement := fmt.Sprintf(`create or replace function %s.now() returns timestamptz language sql stable as $$ select '%s'::timestamptz $$`, pgx.Identifier{schema}.Sanitize(), at.UTC().Format(time.RFC3339Nano))
		if _, err := rig.db.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	setClock(fixed)
	return fixed, setClock, protocolBroker(t, rig, url.Values{"search_path": {schema + ",pg_catalog"}})
}

func protocolSecretsFile(t *testing.T, tags map[string]string) string {
	t.Helper()
	entries := make([]string, 0, len(tags))
	for _, name := range slices.Sorted(maps.Keys(tags)) {
		entries = append(entries, fmt.Sprintf(`{"name":%q,"tags":%s,"value":"fixture-value"}`, testSecretsPrefix+strings.ToLower(strings.ReplaceAll(name, "_", "-")), tags[name]))
	}
	file := filepath.Join(t.TempDir(), "secrets.json")
	if err := os.WriteFile(file, []byte(`{"secrets":[`+strings.Join(entries, ",")+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestTheClientAsksWithinTheBrokersLifetimeBound(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	rig := newGrantProtocolRig(t, true, binary, giveUp)
	long := 7200
	for _, row := range []struct {
		name     string
		names    []string
		lifetime *int
		bound    int
		words    string
	}{
		{"max-grant", []string{"HOUR_KEY"}, &long, 3600, "HOUR_KEY allows at most 1h; ask with agent-secrets --ttl 1h"},
		{"default", []string{"HOUR_KEY"}, nil, 3600, "HOUR_KEY allows at most 1h; ask with agent-secrets --ttl 1h"},
		{"smallest max-grant", []string{"HOUR_KEY", "SHORT_KEY"}, &long, 600, "HOUR_KEY allows at most 1h; ask with agent-secrets --ttl 1h"},
		{"judge", []string{"JUDGED_KEY"}, &long, 300, "JUDGED_KEY's judge grants at most 5m; ask with agent-secrets --ttl 5m"},
		{"judge and max-grant", []string{"JUDGED_CAP_KEY"}, &long, 120, "JUDGED_CAP_KEY's judge grants at most 5m; ask with agent-secrets --ttl 5m"},
		{"judge beside max-grant", []string{"JUDGED_KEY", "TIGHT_KEY"}, &long, 120, "JUDGED_KEY's judge grants at most 5m; ask with agent-secrets --ttl 5m"},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, body := rig.pods.Send(rig.pod, podclient.Request{Names: row.names, LifetimeSeconds: row.lifetime})
			var old struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(body, &old); err != nil {
				t.Fatal(err)
			}
			want := "a requested secret requires a shorter grant lifetime: " + row.words
			bound := cipherclient.LifetimeBound(body)
			if status != http.StatusBadRequest || old.Code != cipherclient.GrantRequiresLifetimeCode || old.Error != want || bound == nil || bound.MaxLifetimeSeconds != row.bound {
				t.Fatalf("refusal = %d %s; want unchanged code/message and bound %d", status, body, row.bound)
			}
			if !strings.HasPrefix(row.names[0], "JUDGED") {
				status, body = rig.pods.Send(rig.pod, podclient.Request{Names: row.names, LifetimeSeconds: &bound.MaxLifetimeSeconds})
				var reply protocolGrant
				if err := json.Unmarshal(body, &reply); err != nil {
					t.Fatal(err)
				}
				if status != http.StatusOK || reply.State != "granted" || reply.LifetimeSeconds == nil || *reply.LifetimeSeconds != row.bound {
					t.Fatalf("bounded re-ask = %d %s", status, body)
				}
				_, end, revoked := protocolGrantTimes(t, rig.db, reply.GrantID)
				if revoked || !end.After(time.Now()) {
					t.Fatal("bounded request made no live grant")
				}
			}
		})
	}
}

func TestSuccessorRequestsAdvanceAndOrdinaryReuseIsUnchanged(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	rig := newGrantProtocolRig(t, false, binary, giveUp)
	g1 := protocolGranted(t, rig.pods, rig.pod, "HOUR_KEY", 3600, "")
	ordinary := protocolGranted(t, rig.pods, rig.pod, "HOUR_KEY", 3600, "")
	if ordinary.GrantID != g1.GrantID {
		t.Fatal("an ordinary request stopped reusing its live grant")
	}
	g2 := protocolGranted(t, rig.pods, rig.pod, "HOUR_KEY", 3600, g1.GrantID)
	g3 := protocolGranted(t, rig.pods, rig.pod, "HOUR_KEY", 3600, g2.GrantID)
	_, end1, revoked1 := protocolGrantTimes(t, rig.db, g1.GrantID)
	_, end2, revoked2 := protocolGrantTimes(t, rig.db, g2.GrantID)
	start3, end3, _ := protocolGrantTimes(t, rig.db, g3.GrantID)
	if g2.GrantID == g1.GrantID || g3.GrantID == g1.GrantID || g3.GrantID == g2.GrantID || !end2.After(end1) || !end3.After(end2) || !start3.Before(end1) || revoked1 || revoked2 {
		t.Fatal("G1 -> G2 -> G3 did not overlap and advance while keeping both predecessors live")
	}
	retry := protocolGranted(t, rig.pods, rig.pod, "HOUR_KEY", 3600, g1.GrantID)
	_, retryEnd, _ := protocolGrantTimes(t, rig.db, retry.GrantID)
	if !retryEnd.After(end1) {
		t.Fatal("a replacement retry returned a non-advancing grant")
	}
	var count int
	if err := rig.db.QueryRow(t.Context(), `select count(*) from grants where enrollment_id=$1`, rig.pod.EnrollmentID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("replacement retry wrote another grant: got %d, want 3", count)
	}
	for _, row := range []struct {
		name    string
		request podclient.Request
	}{
		{"different names", podclient.Request{Names: []string{"POLICY_KEY"}, LifetimeSeconds: new(3600), Replaces: g1.GrantID}},
		{"shorter lifetime", podclient.Request{Names: []string{"HOUR_KEY"}, LifetimeSeconds: new(1800), Replaces: g1.GrantID}},
		{"longer lifetime", podclient.Request{Names: []string{"HOUR_KEY"}, LifetimeSeconds: new(7200), Replaces: g1.GrantID}},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, body := rig.pods.Send(rig.pod, row.request)
			var refusal struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(body, &refusal); err != nil {
				t.Fatal(err)
			}
			if status != http.StatusBadRequest || refusal.Code != "REQUEST_INVALID" {
				t.Fatalf("mismatched replacement = %d %s", status, body)
			}
		})
	}
}

func TestAOneSecondGrantGetsAnOverlappingSuccessor(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	rig := newGrantProtocolRig(t, false, binary, giveUp)
	status, body := rig.pods.Send(rig.pod, podclient.Request{Names: []string{"SECOND_KEY"}})
	bound := cipherclient.LifetimeBound(body)
	if status != http.StatusBadRequest || bound == nil || bound.MaxLifetimeSeconds != 1 {
		t.Fatalf("one-second bound refusal = %d %s", status, body)
	}
	g1 := protocolGranted(t, rig.pods, rig.pod, "SECOND_KEY", bound.MaxLifetimeSeconds, "")
	g2 := protocolGranted(t, rig.pods, rig.pod, "SECOND_KEY", bound.MaxLifetimeSeconds, g1.GrantID)
	_, end1, revoked := protocolGrantTimes(t, rig.db, g1.GrantID)
	start2, end2, _ := protocolGrantTimes(t, rig.db, g2.GrantID)
	if g1.GrantID == g2.GrantID || !start2.Before(end1) || !end2.After(end1) || revoked {
		t.Fatal("a one-second successor reused, did not overlap/advance, or revoked its predecessor")
	}
	status, body = rig.pods.Signed(rig.pod, http.MethodPost, "/v1/grants/"+g2.GrantID+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("successor release = %d (body length %d)", status, len(body))
	}
	var release struct {
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &release); err != nil {
		t.Fatal(err)
	}
	if !release.ExpiresAt.Equal(end2) {
		t.Fatal("the release did not report the grant's actual stored expiry")
	}
}

func TestReplacementHidesUnknownForeignRevokedAndExpiredGrants(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	rig := newGrantProtocolRig(t, false, binary, giveUp)
	foreign := protocolGranted(t, rig.pods, rig.other, "HOUR_KEY", 3600, "")
	revoked := protocolGranted(t, rig.pods, rig.pod, "REVOKED_KEY", 3600, "")
	if status, _ := rig.pods.Signed(rig.pod, http.MethodPost, "/v1/grants/"+revoked.GrantID+"/revoke", nil); status != http.StatusOK {
		t.Fatalf("revoke = %d", status)
	}
	expired := protocolGranted(t, rig.pods, rig.pod, "EXPIRED_KEY", 3600, "")
	if _, err := rig.db.Exec(t.Context(), `update grants set expires_at=clock_timestamp()-interval '1 second' where id=$1`, expired.GrantID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{uuid.NewString(), foreign.GrantID, revoked.GrantID, expired.GrantID} {
		status, body := rig.pods.Send(rig.pod, podclient.Request{Names: []string{"HOUR_KEY"}, LifetimeSeconds: new(3600), Replaces: id})
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(body, &refusal); err != nil {
			t.Fatal(err)
		}
		if status != http.StatusNotFound || refusal.Code != "NOT_FOUND" || refusal.Error != "no such grant" {
			t.Fatalf("replacement of an unavailable grant = %d %s", status, body)
		}
	}
}

type protocolResult struct {
	status int
	body   []byte
	err    error
}

func protocolStartRequest(t *testing.T, ctx context.Context, rig grantProtocolRig, reqBody podclient.Request) <-chan protocolResult {
	t.Helper()
	body, err := json.Marshal(rig.pods.Body(rig.pod, reqBody))
	if err != nil {
		t.Fatal(err)
	}
	target := rig.pods.Base + "/v1/requests"
	signed, err := proof.Sign(rig.pod.Key, rig.pod.EnrollmentID, http.MethodPost, target, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Proof", signed)
	req.Header.Set("Content-Type", "application/json")
	answers := make(chan protocolResult, 1)
	go func() {
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			answers <- protocolResult{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		answers <- protocolResult{status: response.StatusCode, body: body, err: err}
	}()
	return answers
}

func protocolRead(t *testing.T, ctx context.Context, answers <-chan protocolResult) protocolResult {
	t.Helper()
	select {
	case answer := <-answers:
		if answer.err != nil {
			t.Fatal(answer.err)
		}
		return answer
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return protocolResult{}
	}
}

func protocolHoldNames(t *testing.T, ctx context.Context, rig grantProtocolRig, name string) pgx.Tx {
	t.Helper()
	tx, err := rig.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	lock, _ := json.Marshal([]string{rig.pod.EnrollmentID, name})
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, string(lock)); err != nil {
		t.Fatal(err)
	}
	return tx
}

func protocolAwaitLocked(t *testing.T, ctx context.Context, tx pgx.Tx, want int) {
	t.Helper()
	testwait.Until(t, "successor requests waiting for the names lock", func() (string, bool) {
		var waiting int
		err := tx.QueryRow(ctx, `select count(*) from pg_locks where locktype='advisory' and not granted and database=(select oid from pg_database where datname=current_database())`).Scan(&waiting)
		return fmt.Sprintf("waiting=%d, read failed=%t", waiting, err != nil), err == nil && waiting == want
	})
}

// protocolAppBroker is a broker of its own database, holding one GitHub App credential and a
// profiles file that opts into the conversion of it (policy_store), so its first load converts that
// credential into the policy store, or the broker does not start. The rig's database holds no App
// and converts nothing, and stays the store of the other rows. Its pod is enrolled against this
// broker, since the rig's enrolment lives in the database it leaves behind.
func protocolAppBroker(t *testing.T, rig grantProtocolRig) grantProtocolRig {
	t.Helper()
	// The App's key is this test's own, so the stand can verify the JSON Web Token the broker
	// signs for GET /app: policytest's fixture value keeps its key to itself, and a stand with
	// no App key refuses that read 401, which the conversion's gate reports as a population it
	// could not read.
	key, pemText := githubtest.Key(t)
	app, err := json.Marshal(map[string]string{"app_id": "123456", "private_key": pemText})
	if err != nil {
		t.Fatal(err)
	}
	// The memory store holds each value as a JSON string, so the App's own JSON is quoted into
	// one, as rereadAppSecret does.
	value, err := json.Marshal(string(app))
	if err != nil {
		t.Fatal(err)
	}
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"ada": 7},
		Repositories:  map[string][]string{"ada": {"widgets"}},
		AppKey:        &key.PublicKey,
	}).Answer)
	secrets := writeTempFile(t, "app-secrets.json", []byte(`{"secrets": [{"name": "`+testSecretsPrefix+`app-key",
		"tags": {"owner": "`+grantService+`", "tier": "agent", "`+policy.TagType+`": "`+policy.TypeGitHubApp+`", "`+policy.TagGitHubOwners+`": "ada"},
		"value": `+string(value)+`}]}`))
	profiles := profilesFile(t, policytest.PolicyStore(`{"generation": 1, "profiles": [{"name": "APP_KEY", "github": {"accounts": ["ada"], "permissions": {"metadata": "read"}}}]}`, "APP_KEY"))
	database := storetest.URL(t)
	env := append(slices.Clone(rig.env),
		"BROKER_DATABASE_URL="+database,
		"BROKER_MEMORY_SECRETS_FILE="+secrets,
		"BROKER_PROFILES_FILE="+profiles,
		gateOwnerTableEnv(t, map[string]string{"APP_KEY": ada}),
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE="+github.URL())
	broker := startBroker(t, brokerOptions{Binary: rig.binary, Env: env})
	requireHealthy(t, broker.Addr)
	pods := rig.pods
	pods.Base = "http://" + broker.Addr
	launcher := pods.LogIn(grantService, grantLoginAccount)
	db, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return grantProtocolRig{pods: pods, pod: pods.Enroll(launcher, "grant-app-pod", grantAccount), other: rig.other, db: db, binary: rig.binary, env: env, broker: broker}
}

// protocolUnconvertedAppBroker is a broker of the next profile generation on the rig's own database,
// in place of the rig's own broker: that one has served its purpose once it enrolled the rig's pods.
// Its profiles file raises the generation without opting into the conversion (no policy_store), so the
// store stays unconverted and the github_app field is answered by the settings, as the release before
// this one answered it. BROKER_GITHUB_APP_FIELD_REQUESTERS names the rig's service and
// BROKER_GITHUB_APP_FIELD_SECRETS names APP_KEY. The rig's pod is enrolled in that database, so it
// asks this broker as it is. The broker is a separate process, so the row that uses it holds the side
// it stands on through the database it wrote (requireProtocolUnconverted).
func protocolUnconvertedAppBroker(t *testing.T, rig grantProtocolRig) podclient.Pods {
	t.Helper()
	value, err := json.Marshal(policytest.TypeValue(policy.TypeGitHubApp))
	if err != nil {
		t.Fatal(err)
	}
	secrets := writeTempFile(t, "app-secrets.json", []byte(`{"secrets": [{"name": "`+testSecretsPrefix+`app-key",
		"tags": {"owner": "`+grantService+`", "tier": "agent", "`+policy.TagType+`": "`+policy.TypeGitHubApp+`", "`+policy.TagGitHubOwners+`": "ada"},
		"value": `+string(value)+`}]}`))
	profiles := profilesFile(t, `{"generation": 1, "profiles": [{"name": "APP_KEY", "github": {"accounts": ["ada"], "permissions": {"metadata": "read"}}}]}`)
	settings := []string{"BROKER_MEMORY_SECRETS_FILE=" + secrets, "BROKER_PROFILES_FILE=" + profiles,
		"BROKER_GITHUB_APP_FIELD_REQUESTERS=" + grantService, "BROKER_GITHUB_APP_FIELD_SECRETS=APP_KEY"}
	rig.broker.stop(t)
	raiseGeneration(t, rig.binary, rig.env, append(slices.Clone(rig.env), settings...))
	return protocolBroker(t, rig, nil, settings...)
}

// requireProtocolUnconverted fails unless db's head is the routine raise to generation 1 that
// protocolUnconvertedAppBroker's file commits, at the descriptor version the release before this
// one writes, and the store records no conversion and holds no converted row: a broker over that
// head answers the github_app field by the settings and by nothing the policy store holds.
func requireProtocolUnconverted(t *testing.T, ctx context.Context, db *pgx.Conn) {
	t.Helper()
	head, err := store.ReadPolicyHead(ctx, db)
	if err != nil {
		t.Fatalf("read the policy head: %v", err)
	}
	var conversions, credentials int
	if err := db.QueryRow(ctx, `select (select count(*) from policy_conversions), (select count(*) from cedar_credentials)`).Scan(&conversions, &credentials); err != nil {
		t.Fatalf("count the conversion's tables: %v", err)
	}
	if head.ProfileGeneration != 1 || head.DescriptorVersion != policytest.MainDescriptorVersion || conversions != 0 || credentials != 0 {
		t.Fatalf("the head is of generation %d and descriptor version %d, beside %d conversions and %d converted rows; want generation 1, version %d and nothing converted, the store this row holds to the settings",
			head.ProfileGeneration, head.DescriptorVersion, conversions, credentials, policytest.MainDescriptorVersion)
	}
}

func TestConcurrentReplacementsMakeOneSuccessor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		app  bool
		// unconverted asks a broker whose store has converted nothing (protocolUnconvertedAppBroker), in
		// place of the converted one.
		unconverted bool
		request     podclient.Request
	}{
		{"no target", false, false, podclient.Request{Names: []string{"CONCURRENT_KEY"}, LifetimeSeconds: new(3600)}},
		{"target", true, false, podclient.Request{Names: []string{"APP_KEY"}, LifetimeSeconds: new(3600), Target: "https://github.com/ada/r0"}},
		{"target, unconverted", true, true, podclient.Request{Names: []string{"APP_KEY"}, LifetimeSeconds: new(3600), Target: "https://github.com/ada/r0"}},
		{"narrowed, unconverted", true, true, podclient.Request{Names: []string{"APP_KEY"}, LifetimeSeconds: new(3600), GitHubApp: json.RawMessage(`{"owner": "ada"}`)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			binary, giveUp := brokerGivingUp(t)
			rig := newGrantProtocolRig(t, false, binary, giveUp)
			switch {
			case row.unconverted:
				rig.pods = protocolUnconvertedAppBroker(t, rig)
			case row.app:
				rig = protocolAppBroker(t, rig)
			}
			status, body := rig.pods.Send(rig.pod, row.request)
			var g1 protocolGrant
			if err := json.Unmarshal(body, &g1); err != nil {
				t.Fatal(err)
			}
			if status != http.StatusOK || g1.State != "granted" || g1.GrantID == "" {
				t.Fatalf("predecessor = %d %s; want a grant", status, body)
			}
			ctx := testwait.Context(t)
			if row.unconverted {
				requireProtocolUnconverted(t, ctx, rig.db)
			}
			tx := protocolHoldNames(t, ctx, rig, row.request.Names[0])
			successor := row.request
			successor.Replaces = g1.GrantID
			a, b := protocolStartRequest(t, ctx, rig, successor), protocolStartRequest(t, ctx, rig, successor)
			protocolAwaitLocked(t, ctx, tx, 2)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, answers := range []<-chan protocolResult{a, b} {
				answer := protocolRead(t, ctx, answers)
				var reply protocolGrant
				if err := json.Unmarshal(answer.body, &reply); err != nil {
					t.Fatal(err)
				}
				if answer.status != http.StatusOK || reply.GrantID == "" {
					t.Fatalf("concurrent replacement = %d %s", answer.status, answer.body)
				}
				ids = append(ids, reply.GrantID)
			}
			if ids[0] != ids[1] || ids[0] == g1.GrantID {
				t.Fatalf("concurrent replacements got grants %v of predecessor %s; want one new successor", ids, g1.GrantID)
			}
			var count int
			if err := rig.db.QueryRow(ctx, `select count(*) from grants where enrollment_id=$1`, rig.pod.EnrollmentID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 2 {
				t.Fatalf("concurrent replacement made %d grants including its predecessor, want 2", count)
			}
		})
	}
}

func TestASuccessorHoldsOneConnectionUnderTheNamesLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		changedDigest bool
		wantRows      int
	}{
		{"reuses a new candidate", false, 2},
		{"checks a new candidate", true, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			binary, giveUp := brokerGivingUp(t)
			rig := newGrantProtocolRig(t, false, binary, giveUp)
			ctx := testwait.Context(t)
			application := "successor-one-connection-" + uuid.NewString()
			rig.pods = protocolBroker(t, rig, url.Values{"pool_max_conns": {"1"}, "application_name": {application}})
			rig.pods.Context = ctx
			launcher := rig.pods.LogIn(grantService, grantLoginAccount)
			rig.pod = rig.pods.Enroll(launcher, "one-connection-grant-pod", grantAccount)
			first := protocolGranted(t, rig.pods, rig.pod, "CONCURRENT_KEY", 3600, "")
			candidate := protocolGranted(t, rig.pods, rig.pod, "CONCURRENT_KEY", 3600, first.GrantID)
			_, firstEnd, _ := protocolGrantTimes(t, rig.db, first.GrantID)
			_, candidateEnd, revoked := protocolGrantTimes(t, rig.db, candidate.GrantID)
			if candidate.GrantID == first.GrantID || !candidateEnd.After(firstEnd) || revoked {
				t.Fatal("the candidate is not a live successor of the predecessor")
			}
			if status, body := rig.pods.Signed(rig.pod, http.MethodPost, "/v1/grants/"+candidate.GrantID+"/values", nil); status != http.StatusOK {
				t.Fatalf("the candidate's release = %d (body length %d); want a usable fixture grant", status, len(body))
			}
			if _, err := rig.db.Exec(ctx, `update grants set expires_at=$2 where id=$1`, candidate.GrantID, firstEnd); err != nil {
				t.Fatal(err)
			}
			tx := protocolHoldNames(t, ctx, rig, "CONCURRENT_KEY")
			request := podclient.Request{Names: []string{"CONCURRENT_KEY"}, LifetimeSeconds: new(3600), Replaces: first.GrantID}
			answers := protocolStartRequest(t, ctx, rig, request)
			var backend int
			testwait.Until(t, "the one-connection broker request to queue behind the names lock", func() (string, bool) {
				err := tx.QueryRow(ctx, `select pid from pg_stat_activity where datname=current_database()
					and application_name=$1 and $2::int=any(pg_blocking_pids(pid))`, application, int(rig.db.PgConn().PID())).Scan(&backend)
				if err == nil {
					return fmt.Sprintf("broker backend %d queued behind the names lock", backend), true
				}
				if err != pgx.ErrNoRows {
					t.Fatal(err)
				}
				select {
				case answer := <-answers:
					t.Fatalf("successor answered before queuing behind the names lock: %d %s (%v)", answer.status, answer.body, answer.err)
				default:
				}
				return "the broker request has not queued", false
			})
			if _, err := tx.Exec(ctx, `update grants set expires_at=$2 where id=$1`, candidate.GrantID, candidateEnd); err != nil {
				t.Fatal(err)
			}
			if row.changedDigest {
				if _, err := tx.Exec(ctx, `update request_secrets set airlock_digest='stale-profile' where request_id=$1`, candidate.RequestID); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			answer := protocolRead(t, ctx, answers)
			var reply protocolGrant
			if err := json.Unmarshal(answer.body, &reply); err != nil {
				t.Fatal(err)
			}
			if answer.status != http.StatusOK || reply.State != "granted" || reply.GrantID == "" || reply.GrantID == first.GrantID || reply.LifetimeSeconds == nil || *reply.LifetimeSeconds != 3600 {
				t.Fatalf("one-connection successor = %d %s; want a new 3600-second grant", answer.status, answer.body)
			}
			_, end, ended := protocolGrantTimes(t, rig.db, reply.GrantID)
			_, _, candidateEnded := protocolGrantTimes(t, rig.db, candidate.GrantID)
			_, _, firstEnded := protocolGrantTimes(t, rig.db, first.GrantID)
			if ended || firstEnded || !end.After(firstEnd) || candidateEnded != row.changedDigest || (reply.GrantID == candidate.GrantID) == row.changedDigest {
				t.Fatalf("successor %s ended=%t, predecessor ended=%t, candidate %s ended=%t; want an advancing grant after the candidate's full checks", reply.GrantID, ended, firstEnded, candidate.GrantID, candidateEnded)
			}
			retry := protocolGranted(t, rig.pods, rig.pod, "CONCURRENT_KEY", 3600, first.GrantID)
			ordinary := protocolGranted(t, rig.pods, rig.pod, "CONCURRENT_KEY", 3600, "")
			if retry.GrantID != reply.GrantID || ordinary.GrantID != reply.GrantID {
				t.Fatal("the successor retry and ordinary request did not reuse the single valid successor")
			}
			var requests, grants, later int
			if err := rig.db.QueryRow(ctx, `select
				(select count(*) from requests where enrollment_id=$1),
				count(*), count(*) filter (where revoked_at is null and expires_at>$2)
				from grants where enrollment_id=$1`, rig.pod.EnrollmentID, firstEnd).Scan(&requests, &grants, &later); err != nil {
				t.Fatal(err)
			}
			if requests != row.wantRows || grants != row.wantRows || later != 1 {
				t.Fatalf("one-connection successor left requests=%d, grants=%d, later live grants=%d; want %d, %d, 1", requests, grants, later, row.wantRows, row.wantRows)
			}
		})
	}
}

func TestReplacementRechecksRevocationAndExpiryUnderTheNamesLock(t *testing.T) {
	t.Parallel()
	for _, change := range []string{
		`update grants set revoked_at=clock_timestamp(), revoked_by='broker' where id=$1`,
		`update grants set expires_at=clock_timestamp() where id=$1`,
	} {
		binary, giveUp := brokerGivingUp(t)
		rig := newGrantProtocolRig(t, false, binary, giveUp)
		g1 := protocolGranted(t, rig.pods, rig.pod, "CONCURRENT_KEY", 3600, "")
		ctx := testwait.Context(t)
		tx := protocolHoldNames(t, ctx, rig, "CONCURRENT_KEY")
		answers := protocolStartRequest(t, ctx, rig, podclient.Request{Names: []string{"CONCURRENT_KEY"}, LifetimeSeconds: new(3600), Replaces: g1.GrantID})
		protocolAwaitLocked(t, ctx, tx, 1)
		if _, err := tx.Exec(ctx, change, g1.GrantID); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		answer := protocolRead(t, ctx, answers)
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(answer.body, &refusal); err != nil {
			t.Fatal(err)
		}
		if answer.status != http.StatusNotFound || refusal.Code != "NOT_FOUND" || refusal.Error != "no such grant" {
			t.Fatalf("replacement after predecessor ended under lock = %d %s", answer.status, answer.body)
		}
		var count int
		if err := rig.db.QueryRow(ctx, `select count(*) from grants where enrollment_id=$1`, rig.pod.EnrollmentID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("ended predecessor gained a successor: grants=%d", count)
		}
	}
}

func TestSuccessorUsesCurrentPolicyAndReleaseCarriesNoLifetimeBound(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	rig := newGrantProtocolRig(t, false, binary, giveUp)
	grant := protocolGranted(t, rig.pods, rig.pod, "POLICY_KEY", 3600, "")
	hour := protocolGranted(t, rig.pods, rig.pod, "HOUR_KEY", 3600, "")
	pods := protocolBroker(t, rig, nil, "BROKER_SERVICES="+grantService+"="+otherGrantAccount, "BROKER_MEMORY_SECRETS_FILE="+protocolSecretsFile(t, map[string]string{
		"POLICY_KEY": `{"owner":"example-grant-service","tier":"agent","max-grant":"1h"}`,
		"HOUR_KEY":   `{"owner":"example-grant-service","tier":"agent","max-grant":"30m"}`,
	}))
	status, body := pods.Send(rig.pod, podclient.Request{Names: []string{"POLICY_KEY"}, LifetimeSeconds: new(3600), Replaces: grant.GrantID})
	var reply protocolGrant
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || reply.State != "denied" || reply.GrantID != "" {
		t.Fatalf("successor under current policy = %d %s, want denied", status, body)
	}
	status, body = pods.Signed(rig.pod, http.MethodPost, "/v1/grants/"+hour.GrantID+"/values", nil)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusForbidden || fields["max_lifetime_seconds"] != nil || cipherclient.LifetimeBound(body) != nil {
		t.Fatalf("release refusal = %d %s, want no lifetime bound", status, body)
	}
}

func TestASuccessorIsRefusedTheBoundLoweredSinceItsGrant(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key     string
		seconds       int
		before, after string
		bound         int
		words         string
	}{
		{"max-grant", "HOUR_KEY", 3600,
			`{"owner":"example-grant-service","tier":"agent","max-grant":"1h"}`,
			`{"owner":"example-grant-service","tier":"agent","max-grant":"30m"}`,
			1800, "HOUR_KEY allows at most 30m; ask with agent-secrets --ttl 30m"},
		{"judge", "JUDGED_KEY", 300,
			`{"owner":"example-grant-service","tier":"agent","judge":"300"}`,
			`{"owner":"shared","tier":"human","judge":"120"}`,
			120, "JUDGED_KEY's judge grants at most 2m; ask with agent-secrets --ttl 2m"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			binary, giveUp := brokerGivingUp(t)
			rig := newGrantProtocolRig(t, true, binary, giveUp)
			before := protocolBroker(t, rig, nil, "BROKER_MEMORY_SECRETS_FILE="+protocolSecretsFile(t, map[string]string{row.key: row.before}))
			first := protocolGranted(t, before, rig.pod, row.key, row.seconds, "")
			after := protocolBroker(t, rig, nil, "BROKER_MEMORY_SECRETS_FILE="+protocolSecretsFile(t, map[string]string{row.key: row.after}))
			status, body := after.Send(rig.pod, podclient.Request{Names: []string{row.key}, LifetimeSeconds: &row.seconds, Replaces: first.GrantID})
			var refusal struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(body, &refusal); err != nil {
				t.Fatal(err)
			}
			bound := cipherclient.LifetimeBound(body)
			if status != http.StatusBadRequest || refusal.Code != cipherclient.GrantRequiresLifetimeCode || refusal.Error != "a requested secret requires a shorter grant lifetime: "+row.words || bound == nil || bound.MaxLifetimeSeconds != row.bound {
				t.Fatalf("successor after the bound was lowered = %d %s; want 400 %s with bound %d", status, body, cipherclient.GrantRequiresLifetimeCode, row.bound)
			}
		})
	}
}

func TestASuccessorOfAnEndlessGrantIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	rig := newGrantProtocolRig(t, false, binary, giveUp)
	status, body := rig.pods.Send(rig.pod, podclient.Request{Names: []string{"SESSION_KEY"}})
	var endless struct {
		State           string `json:"state"`
		GrantID         string `json:"grant_id"`
		LifetimeSeconds *int   `json:"lifetime_seconds"`
	}
	if err := json.Unmarshal(body, &endless); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || endless.State != "granted" || endless.GrantID == "" || endless.LifetimeSeconds != nil {
		t.Fatalf("session-long grant = %d %s; want a grant with no lifetime", status, body)
	}
	var noEnd bool
	if err := rig.db.QueryRow(t.Context(), `select expires_at is null from grants where id=$1`, endless.GrantID).Scan(&noEnd); err != nil || !noEnd {
		t.Fatalf("the session-long grant's expires_at is not NULL (%v)", err)
	}
	before := protocolCounts(t, rig)
	for attempt := 1; attempt <= 2; attempt++ {
		status, body := rig.pods.Send(rig.pod, podclient.Request{Names: []string{"SESSION_KEY"}, Replaces: endless.GrantID})
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(body, &refusal); err != nil {
			t.Fatal(err)
		}
		if status != http.StatusBadRequest || refusal.Code != cipherclient.GrantNeverEndsCode || cipherclient.GrantNeverEnds(body) == nil {
			t.Fatalf("replacement %d of an endless grant = %d %s; want 400 GRANT_NEVER_ENDS", attempt, status, body)
		}
		if got := protocolCounts(t, rig); got != before {
			t.Fatalf("replacement %d of an endless grant changed [requests grants audit] from %v to %v", attempt, before, got)
		}
	}
	ordinary := protocolGrant{}
	status, body = rig.pods.Send(rig.pod, podclient.Request{Names: []string{"SESSION_KEY"}})
	if err := json.Unmarshal(body, &ordinary); err != nil {
		t.Fatal(err)
	}
	if after := protocolCounts(t, rig); status != http.StatusOK || ordinary.GrantID != endless.GrantID || after[0] != before[0] || after[1] != before[1] {
		t.Fatalf("ordinary request after the refusals = %d %s; want the endless grant %s reused", status, body, endless.GrantID)
	}
}

func TestOrdinaryAndSuccessorGrantsUseTheSameExpiryInsert(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	rig := newGrantProtocolRig(t, false, binary, giveUp)
	first := protocolGranted(t, rig.pods, rig.pod, "HOUR_KEY", 3600, "")
	fixed, setClock, pods := protocolHoldClock(t, rig)
	fixed = fixed.Add(time.Second)
	setClock(fixed)
	ordinary := protocolGranted(t, pods, rig.other, "HOUR_KEY", 3600, "")
	successor := protocolGranted(t, pods, rig.pod, "HOUR_KEY", 3600, first.GrantID)
	_, ordinaryEnd, _ := protocolGrantTimes(t, rig.db, ordinary.GrantID)
	_, successorEnd, _ := protocolGrantTimes(t, rig.db, successor.GrantID)
	if ordinary.GrantID == successor.GrantID || !ordinaryEnd.Equal(fixed.Add(time.Hour)) || !successorEnd.Equal(ordinaryEnd) {
		t.Fatalf("ordinary end=%s, successor end=%s; want the common insert's %s", ordinaryEnd, successorEnd, fixed.Add(time.Hour))
	}
}
