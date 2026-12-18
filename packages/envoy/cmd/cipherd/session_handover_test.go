package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	handoverSucceeded      = "broker: the token exchange handed a session name over as BROKER_SESSION_HANDOVERS declares"
	handoverRefused        = "broker: the token exchange refused a declared session handover: the name's holder is not the one BROKER_SESSION_HANDOVERS declares"
	handoverPrimary        = "01900000-0000-7000-8000-000000000001"
	handoverUndeclared     = "01900000-0000-7000-8000-000000000002"
	handoverWrongHolder    = "01900000-0000-7000-8000-000000000003"
	handoverReleased       = "01900000-0000-7000-8000-000000000004"
	handoverOtherRegistrar = "01900000-0000-7000-8000-000000000005"
	handoverRace           = "01900000-0000-7000-8000-000000000006"
	handoverRollback       = "01900000-0000-7000-8000-000000000007"
	handoverNoSetting      = "01900000-0000-7000-8000-000000000008"
	handoverRegistrar2     = "system:serviceaccount:example-ns:example-second-registrar"
)

// handoverDeclaration is the operator's JSON wire format, not the broker's configuration type:
// process tests exercise the environment contract independently of internal configuration types.
type handoverDeclaration struct {
	Session   string `json:"session"`
	From      string `json:"from"`
	To        string `json:"to"`
	Registrar string `json:"registrar"`
}

func handoverJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// handoverState keeps complete, ordered rows in memory. Diagnostics name only the table that
// changed: OAuth request JSON and login rows must never become a credential dump on failure.
// Nonces, replay proofs, audit and serving heartbeats are deliberately not state under test.
type handoverState map[string][]string

func readHandoverState(t *testing.T, db *pgx.Conn, session string) handoverState {
	t.Helper()
	ctx := testwait.Context(t)
	state := handoverState{}
	for _, table := range []string{
		"enrollments", "grants", "requests", "request_secrets", "withheld_secrets",
		"launcher_credentials", "person_signins", "browser_sessions",
		"credential_requests", "credential_request_events", "person_signin_approve_requests",
		"oauth_access_tokens", "oauth_refresh_tokens", "oauth_narrowed_access_tokens",
		"oauth_device_codes", "oauth_pod_sessions", "pod_session_registrars",
		"binding", "other_bindings",
	} {
		query := `select to_jsonb(r)::text from ` + pgx.Identifier{table}.Sanitize() + ` r order by to_jsonb(r)::text`
		var args []any
		if table == "binding" || table == "other_bindings" {
			comparison := "="
			if table == "other_bindings" {
				comparison = "<>"
			}
			query = `select to_jsonb(r)::text from oauth_session_bindings r where session ` + comparison + ` $1 order by to_jsonb(r)::text`
			args = []any{session}
		}
		rows, err := db.Query(ctx, query, args...)
		if err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		state[table] = []string{}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				rows.Close()
				t.Fatalf("snapshot %s row: %v", table, err)
			}
			state[table] = append(state[table], row)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatalf("snapshot %s rows: %v", table, err)
		}
	}
	return state
}

func (before handoverState) unchanged(t *testing.T, after handoverState, except ...string) {
	t.Helper()
	for table, rows := range before {
		if !slices.Contains(except, table) && !reflect.DeepEqual(rows, after[table]) {
			t.Errorf("%s changed; want every stored row unchanged (contents withheld)", table)
		}
	}
}

func requireHandoverToken(t *testing.T, status int, body map[string]any) string {
	t.Helper()
	token, _ := body["access_token"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the declared registered pod's exchange was refused: status=%d error=%v; want 200 with an access_token", status, body["error"])
	}
	return token
}

func requireHandoverRefusal(t *testing.T, status int, body map[string]any) {
	t.Helper()
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil || body["refresh_token"] != nil {
		t.Fatalf("exchange = status %d error=%v token_present=%t; want 400 invalid_grant and no token", status, body["error"], body["access_token"] != nil || body["refresh_token"] != nil)
	}
}

func requireHandoverHolder(t *testing.T, db *pgx.Conn, session, want string, fixed bool) {
	t.Helper()
	if holder, infinite := sessionHolder(t, db, session); holder != want || infinite != fixed {
		t.Fatalf("session %s has holder %q fixed=%t; want %q fixed=%t", session, holder, infinite, want, fixed)
	}
}

func TestTheBinaryHandsOverOnlyDeclaredRegisteredSessionNames(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	googleKey := google.PublishKey(t, "google-key")
	ciphertest.SignIn(cluster, clusterKey)
	db := connectToBroker(t, databaseURL)
	binary := buildBroker(t)
	from, to := "person:"+fleetPerson, kubernetes.Principal(podAccount)
	declarations := []handoverDeclaration{}
	for _, session := range []string{handoverPrimary, handoverWrongHolder, handoverReleased, handoverOtherRegistrar, handoverRace, handoverRollback, handoverNoSetting} {
		declarations = append(declarations, handoverDeclaration{session, from, to, registrarAccount})
	}
	// The other process alone fixes this name. Its locked database row, not this process's
	// configuration, must prevent a handover whose declared holder even matches it exactly.
	declarations = append(declarations, handoverDeclaration{readerSession, kubernetes.Principal(readerAccount), to, registrarAccount})
	parsedURL, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	applicationName := "handover-" + strings.TrimPrefix(parsedURL.Path, "/")
	query := parsedURL.Query()
	query.Set("application_name", applicationName)
	parsedURL.RawQuery = query.Encode()
	baseEnv := append(googleExchangeEnv(t, parsedURL.String(), cluster, github, google, longAccessSeconds),
		"BROKER_SIGNIN_ISSUER="+cluster.URL(),
		"BROKER_EXCHANGE_READ_ACCOUNTS=",
		"BROKER_EXCHANGE_ACCOUNTS="+podAccount+"== "+listedAccount+"==",
		"BROKER_SERVICES="+registrarService+"="+podAccount,
		"BROKER_SERVICE_LOGINS="+registrarService+"="+registrarAccount+" second-registrar="+handoverRegistrar2,
		"BROKER_POD_REGISTRARS="+registrarAccount+"="+podAccount+" "+registrarAccount+"="+listedAccount+" "+handoverRegistrar2+"="+podAccount,
		"BROKER_SESSION_ACCOUNT_PAIRS=",
	)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(slices.Clone(baseEnv), "BROKER_SESSION_HANDOVERS="+handoverJSON(t, declarations))})
	requireHealthy(t, broker.Addr)
	rig := carryRig{t: t, ctx: context.Background(), addr: broker.Addr, base: "http://" + broker.Addr,
		db: db, google: google, googleKey: googleKey, signIn: cluster}
	personKey := proofKey(t)
	credential := rig.signInCredential(personKey, "handover-person-bootstrap")
	personTokens := []string{}
	for _, session := range []string{"handover-person-token-one", "handover-person-token-two"} {
		status, body := newLiveBroker(broker.Addr, personKey).exchange(t, signInForm(
			mintPersonToken(t, google, googleKey, fleetPerson, deviceAudience, true, signInDomain),
			mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), session))
		personTokens = append(personTokens, requireHandoverToken(t, status, body))
		if body[oauthwire.ExtraCredentialID] != credential {
			t.Fatal("the same person's box minted a different launcher credential")
		}
	}
	old := rig.enrol(personKey, credential, "handover-person-primary", handoverPrimary)
	rig.grantedTo(old, handoverPrimary, otherPersonSecret, otherPersonSecretValue, person)
	automatic := rig.pods().ask(old, sharedSecret)
	if automatic.State != "granted" || automatic.GrantID == nil {
		t.Fatal("the person's shared-secret request did not produce an automatic grant")
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)
	plain := newPlainBroker(broker.Addr)
	if status, body := plain.postJSON(t, "/v1/grants/"+*automatic.GrantID+"/revoke-by-approver", map[string]any{"approver": fleetPerson}, apiToken); status != http.StatusOK || body["state"] != "revoked" {
		t.Fatalf("withholding the automatic grant = status %d; want 200 revoked", status)
	}
	if pending := rig.pods().ask(old, sharedSecret); pending.State != "pending" || pending.RecordID == nil || pending.GrantID != nil {
		t.Fatal("the withheld name did not produce a real pending request")
	}
	for _, session := range []string{handoverUndeclared, handoverReleased, handoverOtherRegistrar, handoverRace, handoverRollback, handoverNoSetting} {
		rig.enrol(personKey, credential, "person-"+session, session)
		requireHandoverHolder(t, db, session, from, false)
	}
	requireHandoverHolder(t, db, handoverPrimary, from, false)
	var populated bool
	if err := db.QueryRow(testwait.Context(t), `select
		exists(select 1 from grants where enrollment_id=$1 and revoked_at is null) and
		exists(select 1 from requests where enrollment_id=$1 and state='pending') and
		exists(select 1 from withheld_secrets where enrollment_id=$1 and name=$2) and
		exists(select 1 from launcher_credentials where id=$3 and operator=$4 and revoked_at is null) and
		exists(select 1 from person_signins where person=$4 and revoked_at is null) and
		exists(select 1 from browser_sessions where login=$5)`, old.enrollmentID, sharedSecret, credential, fleetPerson, person).Scan(&populated); err != nil {
		t.Fatal(err)
	}
	if !populated {
		t.Fatal("the person's fixture must have nonempty live grants, pending requests, withheld names, launcher logins, sign-ins and approval-page login state")
	}
	pods := podBroker{t: t, base: rig.base, issuer: cluster, key: clusterKey, audience: enrolmentAudience}
	serviceLogin := pods.logIn(registrarService, registrarAccount)
	key := proofKey(t)
	live := newLiveBroker(broker.Addr, key)
	register := func(t *testing.T, endpoint *liveBroker, account, uid, session, registrar string, key *ecdsa.PrivateKey) {
		t.Helper()
		thumbprint, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		status, body := endpoint.postJSON(t, "/v1/oauth/exchange/pod-sessions", map[string]any{
			"pod_token": mintPodToken(t, cluster, clusterKey, account, enrolmentAudience, uid),
			"session":   session, "thumbprint": thumbprint,
		}, registrar)
		if status != http.StatusOK || body["session"] != session {
			t.Fatalf("register pod %s for %s = status %d; want 200 naming that session", uid, session, status)
		}
	}
	trade := func(t *testing.T, endpoint *liveBroker, account, uid, session string) (int, map[string]any) {
		t.Helper()
		return endpoint.exchange(t, exchangeForm(mintPodToken(t, cluster, clusterKey, account, exchangeAudience, uid), session))
	}
	refusedTrade := func(t *testing.T, endpoint *liveBroker, account, uid, session string) map[string]any {
		t.Helper()
		before := readHandoverState(t, db, session)
		status, body := trade(t, endpoint, account, uid, session)
		requireHandoverRefusal(t, status, body)
		before.unchanged(t, readHandoverState(t, db, session))
		return body
	}
	register(t, live, podAccount, "handover-main-pod", handoverPrimary, registrarToken, key)

	// Assert the successful swap before any log wait or row that depends on it, so a failed
	// prerequisite reports the exchange refusal instead of a later dependent failure.
	if !t.Run("the exact declaration takes only the retained name", func(t *testing.T) {
		before := readHandoverState(t, db, handoverPrimary)
		status, body := trade(t, live, podAccount, "handover-main-pod", handoverPrimary)
		token := requireHandoverToken(t, status, body)
		after := readHandoverState(t, db, handoverPrimary)
		before.unchanged(t, after, "binding", "oauth_access_tokens")
		if len(after["oauth_access_tokens"]) != len(before["oauth_access_tokens"])+1 {
			t.Error("the successful exchange must add exactly one access token")
		}
		for _, row := range before["oauth_access_tokens"] {
			if !slices.Contains(after["oauth_access_tokens"], row) {
				t.Error("a pre-existing access token changed (contents withheld)")
			}
		}
		requireHandoverHolder(t, db, handoverPrimary, to, false)
		jkt, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		answer := live.introspected(t, token, apiToken)
		want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt,
			Session: handoverPrimary, Service: podAccount, ProjectScope: "named", ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor}
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("handed-over token identity = %+v; want %+v", answer, want)
		}
		for _, oldToken := range personTokens {
			if status, body := live.introspect(t, oldToken, apiToken); status != http.StatusOK || body["active"] != true || body["person"] != fleetPerson {
				t.Errorf("a pre-existing person's token is no longer active as that person: status=%d active=%v", status, body["active"])
			}
		}
		broker.AwaitRecord(t, handoverSucceeded, map[string]any{"severity": "INFO", "session": handoverPrimary, "from": from, "to": to})
	}) {
		t.FailNow()
	}

	t.Run("repeated trades and a replacement pod need no second handover", func(t *testing.T) {
		status, body := trade(t, live, podAccount, "handover-main-pod", handoverPrimary)
		requireHandoverToken(t, status, body)
		replacementKey := proofKey(t)
		replacement := newLiveBroker(broker.Addr, replacementKey)
		register(t, replacement, podAccount, "handover-replacement-pod", handoverPrimary, registrarToken, replacementKey)
		status, body = trade(t, replacement, podAccount, "handover-replacement-pod", handoverPrimary)
		token := requireHandoverToken(t, status, body)
		jkt, err := proof.Thumbprint(&replacementKey.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		answer := replacement.introspected(t, token, apiToken)
		if !answer.Active || answer.Session != handoverPrimary || answer.Service != podAccount || answer.Thumbprint != jkt {
			t.Fatal("the second registered pod's token did not retain its session, account and own key")
		}
		awaitLogCaughtUp(t, broker)
		if got := len(recordsWith(broker.Log(), handoverSucceeded, map[string]any{"session": handoverPrimary})); got != 1 {
			t.Errorf("the first take and subsequent trades logged %d handovers; want exactly one", got)
		}
	})

	t.Run("a different person-held name has no declaration", func(t *testing.T) {
		register(t, live, podAccount, "handover-undeclared-pod", handoverUndeclared, registrarToken, key)
		refusedTrade(t, live, podAccount, "handover-undeclared-pod", handoverUndeclared)
	})
	t.Run("a different live holder is private to the WARN log", func(t *testing.T) {
		register(t, live, listedAccount, "handover-actual-holder", handoverWrongHolder, registrarToken, key)
		status, body := trade(t, live, listedAccount, "handover-actual-holder", handoverWrongHolder)
		requireHandoverToken(t, status, body)
		actual := kubernetes.Principal(listedAccount)
		requireHandoverHolder(t, db, handoverWrongHolder, actual, false)
		register(t, live, podAccount, "handover-wrong-holder-pod", handoverWrongHolder, registrarToken, key)
		body = refusedTrade(t, live, podAccount, "handover-wrong-holder-pod", handoverWrongHolder)
		encoded := handoverJSON(t, body)
		if strings.Contains(encoded, actual) || strings.Contains(encoded, from) || strings.Contains(encoded, fleetPerson) || strings.Contains(encoded, listedAccount) {
			t.Error("the refused caller's complete response disclosed an actual or declared holder")
		}
		broker.AwaitRecord(t, handoverRefused, map[string]any{"severity": "WARNING", "session": handoverWrongHolder, "declared_from": from, "holder": actual})
	})
	t.Run("a reserved daemon name cannot be registered or exchanged", func(t *testing.T) {
		const reserved = "legion-daemon:EXAMPLE"
		before := readHandoverState(t, db, reserved)
		status, body := live.postJSON(t, "/v1/oauth/exchange/pod-sessions", map[string]any{
			"pod_token": mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, "handover-reserved-pod"), "session": reserved,
		}, registrarToken)
		if status != http.StatusBadRequest || body["code"] != "SESSION_INVALID" {
			t.Fatalf("registering a reserved name = status %d code=%v; want 400 SESSION_INVALID", status, body["code"])
		}
		status, body = trade(t, live, podAccount, "handover-reserved-pod", reserved)
		if status != http.StatusBadRequest || body["access_token"] != nil || body["refresh_token"] != nil {
			t.Fatalf("exchanging under a reserved name = status %d; want 400 with no token", status)
		}
		before.unchanged(t, readHandoverState(t, db, reserved))
	})
	t.Run("another listed destination account cannot take the declared name", func(t *testing.T) {
		register(t, live, listedAccount, "handover-wrong-destination", handoverNoSetting, registrarToken, key)
		refusedTrade(t, live, listedAccount, "handover-wrong-destination", handoverNoSetting)
	})
	t.Run("an unregistered target UID cannot take the name", func(t *testing.T) {
		refusedTrade(t, live, podAccount, "handover-never-registered", handoverNoSetting)
	})
	t.Run("a released registration cannot authorize the take", func(t *testing.T) {
		register(t, live, podAccount, "handover-released-pod", handoverReleased, registrarToken, key)
		if status, body := live.postJSON(t, "/v1/oauth/exchange/pod-sessions/release", map[string]any{"sessions": []string{handoverReleased}}, registrarToken); status != http.StatusOK || body["released"] != float64(1) {
			t.Fatalf("releasing the registration = status %d; want 200 releasing one", status)
		}
		refusedTrade(t, live, podAccount, "handover-released-pod", handoverReleased)
	})
	t.Run("a valid registration by a different registrar is not the declaration", func(t *testing.T) {
		secondRegistrar := accountToken(t, cluster, clusterKey, handoverRegistrar2)
		register(t, live, podAccount, "handover-registrar-two-pod", handoverOtherRegistrar, secondRegistrar, key)
		body := refusedTrade(t, live, podAccount, "handover-registrar-two-pod", handoverOtherRegistrar)
		if description, _ := body["error_description"].(string); !strings.Contains(description, "belongs to another identity") {
			t.Error("the different registrar must pass ordinary registration checks and be refused at the retained name")
		}
	})
	t.Run("a registration for another key cannot authorize the take", func(t *testing.T) {
		register(t, live, podAccount, "handover-wrong-key-pod", handoverNoSetting, registrarToken, proofKey(t))
		refusedTrade(t, live, podAccount, "handover-wrong-key-pod", handoverNoSetting)
	})
	t.Run("a declaration is not enrollment consent", func(t *testing.T) {
		before := readHandoverState(t, db, handoverNoSetting)
		_, status, body := pods.enrolPod(serviceLogin, "handover-enrollment-declared", podAccount, handoverNoSetting)
		if status != http.StatusForbidden || decodeError(t, body).Code != "SESSION_HELD" {
			t.Fatalf("enrollment with a declaration = status %d; want 403 SESSION_HELD", status)
		}
		before.unchanged(t, readHandoverState(t, db, handoverNoSetting))
	})
	t.Run("enrollment without a declaration is still refused", func(t *testing.T) {
		before := readHandoverState(t, db, handoverUndeclared)
		_, status, body := pods.enrolPod(serviceLogin, "handover-enrollment-undeclared", podAccount, handoverUndeclared)
		if status != http.StatusForbidden || decodeError(t, body).Code != "SESSION_HELD" {
			t.Fatalf("enrollment without a declaration = status %d; want 403 SESSION_HELD", status)
		}
		before.unchanged(t, readHandoverState(t, db, handoverUndeclared))
	})

	refusePersonEnrollment := func(t *testing.T, addr, runtimeID string) {
		t.Helper()
		before := readHandoverState(t, db, handoverPrimary)
		thumbprint, err := proof.Thumbprint(&proofKey(t).PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		base := "http://" + addr
		signed, err := proof.SignLauncher(personKey, credential, http.MethodPost, base+"/v1/enrollments", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		status, answer := (podBroker{t: t, base: base}).post("/v1/enrollments", map[string]string{"Proof": signed}, map[string]any{
			"kind": "session", "runtime_id": runtimeID, "thumbprint": thumbprint, "session_id": handoverPrimary,
		})
		if status != http.StatusForbidden || decodeError(t, answer).Code != "SESSION_HELD" {
			t.Fatalf("the old person's later enrollment = status %d; want 403 SESSION_HELD", status)
		}
		before.unchanged(t, readHandoverState(t, db, handoverPrimary))
	}
	t.Run("the old person cannot reclaim the handed-over name", func(t *testing.T) {
		refusePersonEnrollment(t, broker.Addr, "handover-old-person-reclaim")
	})
	t.Run("the locked holder is read after the competing transaction commits", func(t *testing.T) {
		register(t, live, podAccount, "handover-racing-pod", handoverRace, registrarToken, key)
		before := readHandoverState(t, db, handoverRace)
		lockConn := connectToBroker(t, databaseURL)
		tx, err := lockConn.Begin(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		// This defer runs before any process/database cleanup, even if the wait fails.
		defer tx.Rollback(context.Background())
		actual := kubernetes.Principal(listedAccount)
		if _, err := tx.Exec(testwait.Context(t), `update oauth_session_bindings set principal=$2 where session=$1`, handoverRace, actual); err != nil {
			t.Fatal(err)
		}
		type result struct {
			status int
			body   map[string]any
		}
		done := make(chan result, 1)
		go func() {
			defer close(done)
			status, body := trade(t, live, podAccount, "handover-racing-pod", handoverRace)
			done <- result{status, body}
		}()
		const lockedRead = `select principal, expires_at > now() from oauth_session_bindings where session = $1 for update`
		var waiterPID int
		queryCtx := testwait.Context(t)
		testwait.Until(t, "the exact broker claim backend to queue behind this transaction", func() (string, bool) {
			err := db.QueryRow(queryCtx, `select a.pid from pg_stat_activity a
				where a.datname=current_database() and a.application_name=$1 and a.query=$2
				and $3::int=any(pg_blocking_pids(a.pid))`, applicationName, lockedRead, int(lockConn.PgConn().PID())).Scan(&waiterPID)
			if err == nil {
				return fmt.Sprintf("broker backend %d blocked by test backend %d", waiterPID, lockConn.PgConn().PID()), true
			}
			if err != pgx.ErrNoRows {
				t.Fatal(err)
			}
			select {
			case <-done:
				t.Fatal("the broker's exact exchange answered before queuing behind the held session row")
			default:
			}
			return "the exact exchange has not queued", false
		})
		if err := tx.Commit(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		answer := testwait.Receive(t, "the exchange refused after the competing holder committed", done)
		requireHandoverRefusal(t, answer.status, answer.body)
		after := readHandoverState(t, db, handoverRace)
		before.unchanged(t, after, "binding")
		requireHandoverHolder(t, db, handoverRace, actual, false)
		var oldBinding, newBinding map[string]any
		if len(before["binding"]) != 1 || len(after["binding"]) != 1 {
			t.Fatal("the competing transaction must leave exactly one session binding")
		}
		if err := json.Unmarshal([]byte(before["binding"][0]), &oldBinding); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(after["binding"][0]), &newBinding); err != nil {
			t.Fatal(err)
		}
		oldBinding["principal"] = actual
		if !reflect.DeepEqual(oldBinding, newBinding) {
			t.Error("the racing exchange changed the binding beyond the competitor's committed principal")
		}
		encoded := handoverJSON(t, answer.body)
		if strings.Contains(encoded, actual) || strings.Contains(encoded, from) {
			t.Error("the racing refusal disclosed a holder to the caller")
		}
		broker.AwaitRecord(t, handoverRefused, map[string]any{"severity": "WARNING", "session": handoverRace, "declared_from": from, "holder": actual})
		if len(recordsWith(broker.Log(), handoverSucceeded, map[string]any{"session": handoverRace})) != 0 {
			t.Error("the competing holder's refusal logged a successful handover")
		}
	})
	t.Run("a commit failure rolls back the attempted swap and tokens", func(t *testing.T) {
		register(t, live, podAccount, "handover-rollback-pod", handoverRollback, registrarToken, key)
		// nextval survives rollback. It proves this deferred trigger saw the exact swap at
		// COMMIT, rather than accepting an unrelated server error as a rollback proof. The
		// sequence, function and trigger are the fixture administrator's (storetest.AdminURL),
		// as is each read of the sequence; the broker's restricted serving login, which runs the
		// deferred trigger at its COMMIT, is granted USAGE on that sequence alone, the one right
		// nextval needs.
		admin := connectToBroker(t, storetest.AdminURL(t, databaseURL))
		if _, err := admin.Exec(testwait.Context(t), `create sequence test_handover_commit_reached;
			grant usage on sequence test_handover_commit_reached to `+pgx.Identifier{db.Config().User}.Sanitize()+`;
			create function test_refuse_handover_commit() returns trigger language plpgsql as $$
			begin
				perform nextval('test_handover_commit_reached');
				raise exception 'test: handover commit refused';
			end $$;
			create constraint trigger test_refuse_handover_commit after update on oauth_session_bindings
			deferrable initially deferred for each row
			when (old.session='`+handoverRollback+`' and old.principal='`+from+`' and new.principal='`+to+`')
			execute function test_refuse_handover_commit()`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := admin.Exec(context.Background(), `drop trigger test_refuse_handover_commit on oauth_session_bindings;
				drop function test_refuse_handover_commit(); drop sequence test_handover_commit_reached`); err != nil {
				t.Errorf("remove the test-created rollback trigger, function and sequence: %v", err)
			}
		}()
		before := readHandoverState(t, db, handoverRollback)
		var reached bool
		if err := admin.QueryRow(testwait.Context(t), `select is_called from test_handover_commit_reached`).Scan(&reached); err != nil {
			t.Fatal(err)
		}
		if reached {
			t.Fatal("the rollback trigger's sequence was already used before the exchange")
		}
		status, body := trade(t, live, podAccount, "handover-rollback-pod", handoverRollback)
		if status != http.StatusInternalServerError || body["error"] != "server_error" || body["access_token"] != nil || body["refresh_token"] != nil {
			t.Fatalf("exchange whose attempted swap failed at commit = status %d error=%v; want 500 server_error without tokens", status, body["error"])
		}
		before.unchanged(t, readHandoverState(t, db, handoverRollback))
		requireHandoverHolder(t, db, handoverRollback, from, false)
		awaitLogCaughtUp(t, broker)
		if err := admin.QueryRow(testwait.Context(t), `select is_called from test_handover_commit_reached`).Scan(&reached); err != nil {
			t.Fatal(err)
		}
		if !reached {
			t.Error("the deferred trigger did not observe the exact attempted swap at COMMIT")
		}
		if len(recordsWith(broker.Log(), handoverSucceeded, map[string]any{"session": handoverRollback})) != 0 {
			t.Error("the rolled-back transaction logged a successful handover")
		}
	})
	t.Run("an unset declaration refuses an unswapped name and preserves a completed swap", func(t *testing.T) {
		without := startBroker(t, brokerOptions{Binary: binary, Env: append(slices.Clone(baseEnv), "BROKER_SESSION_HANDOVERS=")})
		withoutLive := newLiveBroker(without.Addr, key)
		register(t, withoutLive, podAccount, "handover-no-setting-pod", handoverNoSetting, registrarToken, key)
		refusedTrade(t, withoutLive, podAccount, "handover-no-setting-pod", handoverNoSetting)
		status, body := trade(t, withoutLive, podAccount, "handover-main-pod", handoverPrimary)
		token := requireHandoverToken(t, status, body)
		if answer := withoutLive.introspected(t, token, apiToken); !answer.Active || answer.Session != handoverPrimary || answer.Service != podAccount {
			t.Fatal("removing the declaration prevented the account's ordinary registered trade")
		}
		requireHandoverHolder(t, db, handoverPrimary, to, false)
		refusePersonEnrollment(t, without.Addr, "handover-old-person-after-removal")
		awaitLogCaughtUp(t, without)
		if len(recordsWith(without.Log(), handoverSucceeded, nil)) != 0 {
			t.Error("a broker with no declaration logged a handover")
		}
	})
	t.Run("a fixed infinite hold is not transferable", func(t *testing.T) {
		// The handover process already exchanged at bootstrap. Its one-time reservation pass
		// cannot now release the infinity claim this other process is about to reserve.
		fixed := startBroker(t, brokerOptions{Binary: binary, Env: append(slices.Clone(baseEnv),
			"BROKER_SESSION_HANDOVERS=", "BROKER_EXCHANGE_READ_ACCOUNTS="+readerAccount+"="+readerService+"="+readerSession)})
		fixedLive := newLiveBroker(fixed.Addr, proofKey(t))
		status, body := trade(t, fixedLive, readerAccount, readerPodUID, "")
		requireHandoverToken(t, status, body)
		requireHandoverHolder(t, db, readerSession, kubernetes.Principal(readerAccount), true)
		register(t, live, podAccount, "handover-fixed-pod", readerSession, registrarToken, key)
		refusedTrade(t, live, podAccount, "handover-fixed-pod", readerSession)
		requireHandoverHolder(t, db, readerSession, kubernetes.Principal(readerAccount), true)
	})
	awaitLogCaughtUp(t, broker)
	if got := len(recordsWith(broker.Log(), handoverSucceeded, nil)); got != 1 {
		t.Errorf("the positive swap and every later refusal logged %d successful handovers; want only the one committed swap", got)
	}
}

func TestTheBrokerBootsOnlyWithAWellFormedHandoverList(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	binary := buildBroker(t)
	baseEnv := exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds)
	entry := map[string]any{"session": handoverPrimary, "from": "person:ada@example.com",
		"to": "account:system:serviceaccount:example-ns:example-session", "registrar": "system:serviceaccount:example-ns:example-registrar"}
	changed := func(field string, value any) string {
		copy := map[string]any{}
		for key, value := range entry {
			copy[key] = value
		}
		copy[field] = value
		return handoverJSON(t, []any{copy})
	}
	rows := []struct{ name, value string }{
		{"a non-list object", handoverJSON(t, entry)},
		{"null instead of a list", "null"},
		{"bad JSON", "[{"},
		{"trailing text", handoverJSON(t, []any{entry}) + " trailing"},
		{"an unknown field", changed("extra", "not-a-field")},
		{"a person destination", changed("to", "person:ada@example.com")},
		{"a bare account subject destination", changed("to", podAccount)},
		{"a malformed account destination", changed("to", "account:not-an-account")},
		{"a registrar with a principal prefix", changed("registrar", "account:"+registrarAccount)},
		{"a malformed registrar subject", changed("registrar", "system:serviceaccount:example-ns")},
		{"a person registrar", changed("registrar", "ada@example.com")},
		{"duplicate session entries", handoverJSON(t, []any{entry, entry})},
		{"a fixed exchange name", changed("session", readerSession)},
		{"a reserved daemon name", changed("session", "legion-daemon:EXAMPLE")},
		{"a whitespace session", changed("session", "not a session")},
		{"a wildcard session", changed("session", "session-*")},
	}
	for _, field := range []string{"session", "from", "to", "registrar"} {
		missing, wrongCase := map[string]any{}, map[string]any{}
		for key, value := range entry {
			if key != field {
				missing[key] = value
				wrongCase[key] = value
			}
		}
		wrongCase[strings.ToUpper(field[:1])+field[1:]] = entry[field]
		rows = append(rows,
			struct{ name, value string }{"missing " + field, handoverJSON(t, []any{missing})},
			struct{ name, value string }{"wrong-case " + field, handoverJSON(t, []any{wrongCase})},
			struct{ name, value string }{"empty " + field, changed(field, "")},
			struct{ name, value string }{"blank " + field, changed(field, " \t ")},
			struct{ name, value string }{"non-string " + field, changed(field, 23)},
			struct{ name, value string }{"null " + field, changed(field, nil)},
		)
	}
	for _, row := range rows {
		if !t.Run(row.name, func(t *testing.T) {
			broker := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true,
				Env: append(slices.Clone(baseEnv), "BROKER_SESSION_HANDOVERS="+row.value)})
			testwait.Until(t, "the malformed handover list to exit before readiness", func() (string, bool) {
				if _, _, listening := listeningIn(broker.Log()); listening {
					t.Fatal("the broker booted with malformed BROKER_SESSION_HANDOVERS; want a nonzero exit before readiness")
				}
				select {
				case <-broker.Exited:
					return "broker exited", true
				default:
					return "broker has not exited or listened", false
				}
			})
			if broker.AwaitExit(t) == nil {
				t.Error("the malformed handover list exited zero; want a nonzero refusal")
			}
			log := broker.Log()
			if _, _, listening := listeningIn(log); listening {
				t.Error("the broker booted with malformed BROKER_SESSION_HANDOVERS before exiting")
			}
			if !strings.Contains(log, "BROKER_SESSION_HANDOVERS") {
				t.Fatalf("the boot refusal did not name BROKER_SESSION_HANDOVERS:\n%s", log)
			}
		}) {
			// Stop at the first failed refusal rather than starting more brokers that
			// repeat the same failed boot contract.
			t.FailNow()
		}
	}
	valid := []handoverDeclaration{
		{handoverPrimary, "person:ada@example.com", "account:system:serviceaccount:example-ns:example-session", "system:serviceaccount:example-ns:example-registrar"},
		{handoverUndeclared, "person:ada@example.com", "account:system:serviceaccount:example-ns:example-session", "system:serviceaccount:example-ns:example-registrar"},
	}
	for _, row := range []struct{ name, value string }{
		{"unset", ""}, {"an empty list", "[]"}, {"two complete public-placeholder declarations", handoverJSON(t, valid)},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker := startBroker(t, brokerOptions{Binary: binary,
				Env: append(slices.Clone(baseEnv), "BROKER_SESSION_HANDOVERS="+row.value)})
			requireHealthy(t, broker.Addr)
		})
	}
}
