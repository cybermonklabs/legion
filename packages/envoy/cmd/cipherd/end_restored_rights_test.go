//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var restoredRightsEnd = map[string]string{
	"airlock_placeholders": `grant_id in (select id from grants where revoked_at is null)`,
	"approve_grants":       `credential_id in (select id from launcher_credentials where revoked_at is null)`,
	"browser_sessions":     `true`,
	"credential_requests": `not exists (select 1 from credential_request_events e where e.record_id = credential_requests.id
		and e.event in ('approved','denied','expired','cancelled'))`,
	"enrollments":                  `revoked_at is null or dormant_since is not null`,
	"grants":                       `revoked_at is null`,
	"launcher_credentials":         `revoked_at is null`,
	"oauth_access_tokens":          `active`,
	"oauth_actor_access_tokens":    `signature in (select signature from oauth_access_tokens where active)`,
	"oauth_actor_bindings":         `ended_at is null`,
	"oauth_device_codes":           `status <> -1`,
	"oauth_narrowed_access_tokens": `active`,
	"oauth_pane_sessions":          `released_at is null and expires_at > now()`,
	"oauth_pod_sessions":           `released_at is null and expires_at > now()`,
	"oauth_refresh_tokens":         `active`,
	"person_signin_approve_requests": `state = 'pending' and (person, thumbprint) in (
		select person, thumbprint from person_signins where revoked_at is null)`,
	"person_signins": `revoked_at is null`,
	"requests":       `state = 'pending'`,
	"result_grants":  `true`,
}

var tablesWithoutARight = map[string]string{
	"audit":                          "what was done",
	"broker_schema_migrations":       "the schema's versions",
	"broker_serving":                 "the beats of the copies",
	"connection_label_key":           "the key of labels",
	"credential_request_dismissals":  "what a person hid from a list",
	"credential_request_events":      "what was decided",
	"github_event_subscriptions":     "which slot made a subscription; a call needs a live grant beside it",
	"nats_cut_looks":                 "the looks of the auth processes",
	"nats_cutover":                   "a step of the hub's layout",
	"nats_cuts":                      "connections to end",
	"nats_ended":                     "an end, which stays",
	"nats_hold":                      "a hold, which stays",
	"nats_hold_log":                  "what was held",
	"nats_hold_record_deletes":       "what was held",
	"nats_hold_records":              "what was held",
	"nats_login_schema_migrations":   "the schema's versions",
	"oauth_dpop_nonces":              "a nonce proves no holder",
	"oauth_dpop_proofs":              "proofs that were used",
	"oauth_exchange_jtis":            "tokens that were used",
	"oauth_issuer_generation":        "the fence of the keys",
	"oauth_issuer_keys":              "the broker's own keys, which stay",
	"oauth_provider_secret":          "the broker's own key, which stays",
	"oauth_session_bindings":         "whose a name is; a trade needs more",
	"oauth_token_facts":              "what deleted tokens were",
	"onepassword_requests":           "what was asked of a store",
	"pane_session_registrars":        "whose a name is; a trade needs a registration",
	"person_member_kind":             "an answer of Dispatch, which stays",
	"person_replacement_generations": "ends, which stay",
	"person_standing":                "an answer of Dispatch, which stays: without its row a held person is served",
	"pod_session_registrars":         "whose a name is; a trade needs a registration",
	"policy_addresses":               "the policy, which stays",
	"policy_replicas":                "the processes at the policy",
	"policy_head":                    "the policy, which stays",
	"policy_revisions":               "the policy, which stays",
	"project_standing":               "an answer of Dispatch, which stays",
	"proof_jtis":                     "proofs that were used",
	"replaced_person_subjects":       "ends, which stay",
	"request_secrets":                "what a request names",
	"service_ends":                   "ends, which stay",
	"session_list_looks":             "the looks of the auth processes",
	"session_lists":                  "a session's projects at the hub; a login needs a token",
	"session_path_changes":           "what was changed",
	"session_path_refusals":          "what was refused",
	"session_paths":                  "a session's path; a login needs a token",
	"session_wakes":                  "messages that wait",
	"sessions_before_token_facts":    "names of old sessions",
	"signin_status":                  "what the sign-in has done",
	"slack_login_chains":             "the broker's own login",
	"slack_login_retired_seeds":      "seeds that were used",
	"withheld_secrets":               "secrets kept from a session",
}

type restoredStand struct {
	binary            string
	env               []string
	public            *front
	addr              string
	cluster, google   *oidctest.Issuer
	clusterKey        *oidctest.Key
	googleKey         *oidctest.Key
	apiToken          string
	registrarToken    string
	relayedRevocation string
}

func (s *restoredStand) serve(t *testing.T, databaseURL string) *brokerProcess {
	t.Helper()
	broker := startBroker(t, brokerOptions{Binary: s.binary, Env: append(slices.Clone(s.env), "BROKER_DATABASE_URL="+databaseURL)})
	s.public.route(t, broker)
	return broker
}

func (s *restoredStand) rig(t *testing.T, db *pgx.Conn) carryRig {
	return carryRig{t: t, ctx: testwait.Context(t), addr: s.addr, base: s.public.URL, db: db, google: s.google, googleKey: s.googleKey, signIn: s.cluster}
}

func (s *restoredStand) pods(t *testing.T) podBroker {
	return podBroker{t: t, base: s.public.URL, issuer: s.cluster, key: s.clusterKey, audience: enrolmentAudience}
}

func (s *restoredStand) relay(t *testing.T, path string, fields map[string]any, bearer string) map[string]any {
	t.Helper()
	status, body := newPlainBroker(s.addr).postJSON(t, path, fields, bearer)
	if status != http.StatusOK {
		t.Fatalf("POST %s = %d %v, want 200", path, status, body)
	}
	return body
}

func (s *restoredStand) machine(t *testing.T) string {
	t.Helper()
	return mintMachineToken(t, s.google, s.googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName)
}

func (s *restoredStand) signIn(t *testing.T, key *ecdsa.PrivateKey, session string, more ...string) (int, map[string]any) {
	t.Helper()
	form := signInForm(mintPersonToken(t, s.google, s.googleKey, fleetPerson, deviceAudience, true, signInDomain), s.machine(t), session)
	for i := 0; i < len(more); i += 2 {
		form.Set(more[i], more[i+1])
	}
	return newLiveBroker(s.addr, key).exchange(t, form)
}

func (s *restoredStand) revokeSignIn(t *testing.T, thumbprint string) {
	t.Helper()
	_, body := newPlainBroker(s.addr).callAs(t, http.MethodGet, "/v1/person-signins?person="+url.QueryEscape(fleetPerson), s.apiToken, "", "")
	rows, _ := body["signins"].([]any)
	for _, raw := range rows {
		if row, _ := raw.(map[string]any); row["thumbprint"] == thumbprint {
			s.relay(t, fmt.Sprintf("/v1/person-signins/%v/revoke", row["signin_id"]), map[string]any{"person": fleetPerson}, s.apiToken)
			return
		}
	}
	t.Fatalf("the sign-ins of %s are %v, want the one of the key %s", fleetPerson, rows, thumbprint)
}

func (s *restoredStand) register(t *testing.T, uid, session, thumbprint string) {
	t.Helper()
	status, body := newPlainBroker(s.addr).registerPodSession(t, mintPodToken(t, s.cluster, s.clusterKey, podAccount, enrolmentAudience, uid), session, thumbprint, s.registrarToken)
	if status != http.StatusOK {
		t.Fatalf("registering the pod %s for %s = %d %v, want 200", uid, session, status, body)
	}
}

func (s *restoredStand) podTrade(t *testing.T, uid, session string) url.Values {
	t.Helper()
	return exchangeForm(mintPodToken(t, s.cluster, s.clusterKey, podAccount, exchangeAudience, uid), session)
}

func (s *restoredStand) bindActor(t *testing.T, thumbprint string, generation int) (int, map[string]any) {
	t.Helper()
	return newPlainBroker(s.addr).postJSON(t, "/v1/oauth/exchange/actor-bindings", map[string]any{
		"session": restoredActorSession, "actor_uid": pilotUID, "binding_generation": generation, "thumbprint": thumbprint,
		"person": person, "project_scope": oauthwire.ProjectScopeNamed, "projects": []string{project},
	}, s.registrarToken)
}

func (s *restoredStand) actorTrade(t *testing.T) url.Values {
	t.Helper()
	claims := s.google.Claims(pilotSubject, machineAudience)
	claims["email"], claims["email_verified"] = pilotAccount, true
	return with(exchangeForm(s.google.Mint(t, s.googleKey, claims), restoredActorSession), "subject_token_type", oauthwire.SubjectTokenTypeGoogle)
}

func (s *restoredStand) registerPane(t *testing.T, thumbprint string, generation int) (principal string) {
	t.Helper()
	status, body := newPlainBroker(s.addr).postJSON(t, "/v1/oauth/exchange/pane-sessions", map[string]any{
		"session": restoredPaneSession, "thumbprint": thumbprint, "generation": generation,
	}, mintMachineToken(t, s.google, s.googleKey, poolFleetAccount, machineAudience, true, "", ""), http.Header{"X-Subject-Token-Type": {oauthwire.SubjectTokenTypeGoogle}})
	principal, _ = body["machine"].(string)
	if status != http.StatusOK || principal == "" {
		t.Fatalf("registering a pane = %d %v, want 200 naming the machine", status, body)
	}
	return principal
}

const (
	restoredActorSession = "ses_restored_actor"
	restoredPaneSession  = "restored-pane"
	restoredPodSession   = "restored-pod"
	restoredKeptSession  = "restored-pod-kept"
	restoredDormant      = "restored-dormant"
	restoredEndedPod     = "restored-ended-pod"
	restoredLogEndedPod  = "0f7c1c0e-1111-4222-8333-44445555dddd"
)

func thumbprintOf(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return thumbprint
}

func liveRights(t *testing.T, db *pgx.Conn) map[string]int {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := db.Query(ctx, `select table_name from information_schema.tables where table_schema = current_schema() and table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]int{}
	for _, table := range tables {
		where, ends := restoredRightsEnd[table]
		if reason := tablesWithoutARight[table]; ends == (reason != "") {
			t.Errorf("the table %s holds a right that broker %s ends, or it holds none and tablesWithoutARight says why: want exactly one of the two", table, endRestoredRightsCommand)
		}
		if !ends {
			continue
		}
		live[table] = countLive(t, db, table, where)
	}
	if len(live) != len(restoredRightsEnd) {
		t.Errorf("the database holds %d of the %d tables with a right: %v", len(live), len(restoredRightsEnd), live)
	}
	return live
}

func countLive(t *testing.T, db *pgx.Conn, table, where string) (rows int) {
	t.Helper()
	if err := db.QueryRow(testwait.Context(t), `select count(*) from `+pgx.Identifier{table}.Sanitize()+` where `+where).Scan(&rows); err != nil {
		t.Fatalf("count the live rights of %s: %v", table, err)
	}
	return rows
}

func awaitNoServingCopy(t *testing.T, db *pgx.Conn) {
	t.Helper()
	testwait.Eventually(t, "no copy to count as serving", func() bool {
		return countRows(t, db, `select count(*) from broker_serving where clock_timestamp() - last_serving_at <= not_serving_after`) == 0
	})
}

type olderBackup struct {
	name string
	last int
	// lacks are the tables of restoredRightsEnd that a later migration makes.
	lacks []string
	url   string
}

func (o olderBackup) liveRights(t *testing.T, db *pgx.Conn) map[string]int {
	t.Helper()
	live := map[string]int{}
	for table, where := range restoredRightsEnd {
		if !slices.Contains(o.lacks, table) {
			live[table] = countLive(t, db, table, where)
		}
	}
	return live
}

// restore makes the backup's database: the migrations up to last, and in their tables the rows of the database
// at from.
func (o *olderBackup) restore(t *testing.T, from string) {
	t.Helper()
	ctx := testwait.Context(t)
	const dir = "../../internal/cipher/store/migrations"
	migrations, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{}
	for _, migration := range migrations {
		number, _, _ := strings.Cut(migration.Name(), "_")
		if version, err := strconv.Atoi(number); err != nil || version > o.last {
			continue
		}
		text, err := os.ReadFile(filepath.Join(dir, migration.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files["migrations/"+migration.Name()] = &fstest.MapFile{Data: text}
	}
	const versions = "broker_schema_migrations"
	o.url = storetest.DatabaseURL(t)
	st, err := store.Open(ctx, o.url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.MigrateSet(ctx, store.MigrationSet{Files: files, Table: versions}); err != nil {
		t.Fatal(err)
	}

	source, target := connectToBroker(t, from), connectToBroker(t, o.url)
	defer func() { _, _ = source.Close(ctx), target.Close(ctx) }()
	if _, err := target.Exec(ctx, `set session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	rows, err := target.Query(ctx, `select quote_ident(table_name), string_agg(quote_ident(column_name), ', ' order by ordinal_position)
		from information_schema.tables join information_schema.columns using (table_schema, table_name)
		where table_schema = current_schema() and table_type = 'BASE TABLE' and is_generated = 'NEVER' and table_name <> $1
		group by table_name`, versions)
	if err != nil {
		t.Fatal(err)
	}
	type table struct{ Name, Columns string }
	tables, err := pgx.CollectRows(rows, pgx.RowToStructByPos[table])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		var stored bytes.Buffer
		if _, err := source.PgConn().CopyTo(ctx, &stored, `copy `+table.Name+` (`+table.Columns+`) to stdout`); err != nil {
			t.Fatalf("read %s: %v", table.Name, err)
		}
		if _, err := target.Exec(ctx, `delete from `+table.Name); err != nil {
			t.Fatalf("empty %s: %v", table.Name, err)
		}
		if _, err := target.PgConn().CopyFrom(ctx, &stored, `copy `+table.Name+` (`+table.Columns+`) from stdin`); err != nil {
			t.Fatalf("write %s: %v", table.Name, err)
		}
	}
	rows, err = target.Query(ctx, `select format('select setval(%L, (select coalesce(max(%I), 0) + 1 from %I), false)',
			pg_get_serial_sequence(quote_ident(table_name), column_name), column_name, table_name)
		from information_schema.columns where table_schema = current_schema() and pg_get_serial_sequence(quote_ident(table_name), column_name) is not null`)
	if err != nil {
		t.Fatal(err)
	}
	sequences, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, sequence := range sequences {
		if _, err := target.Exec(ctx, sequence); err != nil {
			t.Fatalf("%s: %v", sequence, err)
		}
	}
}

// TestARestoredBackupGivesNoRight makes one right of each kind, copies the database, ends some of them on the live one,
// and runs the command on the copy.
func TestARestoredBackupGivesNoRight(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	github.PublishKey(t, "github-key")
	ciphertest.SignIn(cluster, cluster.PublishKey(t, "signin-key"))
	databaseURL := storetest.URL(t)
	binary, giveUp := brokerGivingUp(t)
	s := &restoredStand{binary: binary, public: newFront(t), cluster: cluster, google: google,
		clusterKey: cluster.PublishKey(t, "cluster-key"), googleKey: google.PublishKey(t, "google-key"),
		relayedRevocation: "person sign-in revocation relayed"}
	s.addr = strings.TrimPrefix(s.public.URL, "http://")
	s.env = append(googleExchangeEnv(t, databaseURL, cluster, github, google, longAccessSeconds),
		giveUp, "BROKER_SWEEP_SECONDS=1", "BROKER_PUBLIC_URL="+s.public.URL, "BROKER_SIGNIN_ISSUER="+cluster.URL(),
		"BROKER_VM_EXCHANGE_ACCOUNTS="+pinnedFleetAccount+"="+fleetProject+"="+fleetPerson+" "+poolFleetAccount+"="+fleetProject+"="+fleetPerson+"=restored-daemon",
		"BROKER_PANE_REGISTRARS=google:"+poolFleetAccount,
		"BROKER_SERVICES="+registrarService+"="+podAccount, pilotSetting(registrarAccount, "example-owner", restoredActorSession))
	s.apiToken, s.registrarToken = accountToken(t, cluster, s.clusterKey, apiAccount), accountToken(t, cluster, s.clusterKey, registrarAccount)

	broker := s.serve(t, databaseURL)
	db := connectToBroker(t, databaseURL)
	rig, pods := s.rig(t, db), s.pods(t)
	tokens := map[string]string{}
	mint := func(name string, key *ecdsa.PrivateKey, form url.Values) {
		t.Helper()
		tokens[name] = newLiveBroker(s.addr, key).exchanged(t, form)
	}
	signedIn := func(key *ecdsa.PrivateKey, session string, more ...string) (credential string) {
		t.Helper()
		status, body := s.signIn(t, key, session, more...)
		tokens["the sign-in "+session], _ = body["access_token"].(string)
		credential, _ = body[oauthwire.ExtraCredentialID].(string)
		if status != http.StatusOK || credential == "" {
			t.Fatalf("the sign-in for %s = %d %v, want 200 with its machine login", session, status, body)
		}
		return credential
	}

	revokedKey, keptKey, laterKey := proofKey(t), proofKey(t), proofKey(t)
	signedIn(revokedKey, "restored-signin-revoked")
	keptCredential := signedIn(keptKey, "restored-signin-kept", oauthwire.FormApprove, "true")

	machineKey := proofKey(t)
	var refresh string
	tokens["the machine login"], refresh = newLiveBroker(s.addr, machineKey).machineLogin(t, machineKey, s.apiToken)

	launch := pods.logIn(registrarService, registrarAccount)
	enrolled := pods.enroll(launch, "restored-worker", podAccount, "restored-worker-session")
	grant := rig.grantedTo(enrolled, "restored-worker-session", personSecret, personSecretValue, fleetPerson)
	pending := pods.ask(enrolled, otherPersonSecret)
	if pending.State != "pending" || pending.RecordID == nil {
		t.Fatalf("the request for %s = %+v, want it pending on a record", otherPersonSecret, pending)
	}

	boxKey := proofKey(t)
	boxCredential := rig.machineCredential(boxKey, restoredDormant)
	old, dormantGrant := rig.grantOn(box{key: boxKey, credential: boxCredential}, restoredDormant, restoredDormant+"-1", personSecret, personSecretValue, fleetPerson)
	rig.endSession(boxKey, boxCredential, old)
	if _, err := db.Exec(ctx, `update launcher_credentials set revoked_at = now() where id = $1`, boxCredential); err != nil {
		t.Fatal(err)
	}

	podKey := proofKey(t)
	for _, session := range []string{restoredPodSession, restoredKeptSession} {
		s.register(t, session+"-uid", session, thumbprintOf(t, podKey))
		mint("the pod of "+session, podKey, s.podTrade(t, session+"-uid", session))
	}
	mint("the read of a pod", podKey, with(s.podTrade(t, restoredKeptSession+"-uid", restoredKeptSession), "scope", oauthwire.ScopeRead))

	paneKey := proofKey(t)
	paneTrade := with(exchangeForm(s.registerPane(t, thumbprintOf(t, paneKey), 1), restoredPaneSession), "subject_token_type", oauthwire.SubjectTokenTypePaneSession)
	mint("the pane", paneKey, paneTrade)

	actorKey := proofKey(t)
	if status, body := s.bindActor(t, thumbprintOf(t, actorKey), 1); status != http.StatusOK {
		t.Fatalf("the actor's binding = %d %v, want 200", status, body)
	}
	mint("the actor", actorKey, s.actorTrade(t))

	page := "/approve/" + *pending.RecordID
	browsers := map[string]*ciphertest.Browser{}
	cookies := map[string]*http.Cookie{}
	for _, name := range []string{"signed out", "kept"} {
		b := ciphertest.NewBrowser(t, s.public.URL, http.DefaultTransport, cluster)
		b.SignIn(t, *pending.RecordID, ciphertest.Person(person))
		browsers[name], cookies[name] = b, &http.Cookie{Name: sessionCookieName, Value: b.Cookie(t, sessionCookieName)}
	}

	deviceKey := proofKey(t)
	status, answer := startDeviceAuthorization(t, s.addr, deviceKey)
	var device struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	if err := json.Unmarshal(answer, &device); err != nil || status != http.StatusOK || device.DeviceCode == "" {
		t.Fatalf("the device authorization = %d %s, want 200 with a device code", status, answer)
	}
	deviceRecord, _ := s.relay(t, "/v1/machine-logins/lookup", map[string]any{"code": device.UserCode}, s.apiToken)["record_id"].(string)

	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	minted := func(kind string) oauthstore.MintedGrant {
		return oauthstore.MintedGrant{ID: uuid.NewString(), PlaceholderSHA256: placeholder.Hash(kind), Subject: kind, Session: kind, Principal: kind,
			Scopes: []string{kind}, EntryDigest: strings.Repeat("0123456789abcdef", 4), ExpiresAt: time.Now().Add(time.Hour)}
	}
	result, approve := minted("results"), minted("approve")
	if err := oauthstore.New(st.Pool).CreateResultGrant(ctx, result); err != nil {
		t.Fatal(err)
	}
	if _, err := oauthstore.New(st.Pool).CreateApproveGrant(ctx, approve, keptCredential, "approve"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
		select $1, 'held', id, $2, '~proxy-password', expires_at from grants where id = $3`, placeholder.Hash("held"), personSecret, grant); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, st.Pool, func(tx pgx.Tx) error {
		_, err := serviceends.StoreEnd(ctx, tx, serviceends.End{Kind: serviceends.KindPod, Record: restoredEndedPod, Reason: "its token leaked", By: "operator@example.com"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	stopBroker(t, broker)

	backupURL := backupOf(t, databaseURL)
	younger := []string{"oauth_pane_sessions", "oauth_actor_bindings", "oauth_actor_access_tokens"}
	older := []*olderBackup{
		{name: "a backup from before the ends", last: 76},
		{name: "a backup from before the panes and the actors", last: 64, lacks: younger},
	}
	for _, backup := range older {
		backup.restore(t, backupURL)
	}

	broker = s.serve(t, databaseURL)
	s.revokeSignIn(t, thumbprintOf(t, revokedKey))
	if status, body := s.signIn(t, laterKey, "restored-signin-later"); status != http.StatusOK {
		t.Fatalf("the sign-in after the backup = %d %v, want 200", status, body)
	}
	s.revokeSignIn(t, thumbprintOf(t, laterKey))
	db = connectToBroker(t, databaseURL)
	var machineCredential string
	if err := db.QueryRow(ctx, `select id::text from launcher_credentials where key_thumbprint = $1`, thumbprintOf(t, machineKey)).Scan(&machineCredential); err != nil {
		t.Fatal(err)
	}
	s.relay(t, "/v1/launcher-credentials/"+machineCredential+"/revoke-by-approver", map[string]any{"approver": person}, s.apiToken)
	s.relay(t, "/v1/grants/"+grant+"/revoke-by-approver", map[string]any{"approver": fleetPerson}, s.apiToken)
	s.relay(t, "/v1/oauth/exchange/pod-sessions/release", map[string]any{"sessions": []string{restoredPodSession}}, s.registrarToken)
	if res := browsers["signed out"].FromPage(t, "/signin/logout", url.Values{"next": {page}}); res.Status != http.StatusOK {
		t.Fatalf("signing the browser out = %d, want 200", res.Status)
	}
	var relayed strings.Builder
	for line := range strings.Lines(broker.Log()) {
		if record, ok := logRecord(line); ok && record["message"] == s.relayedRevocation {
			relayed.WriteString(line)
		}
	}
	stopBroker(t, broker)
	relayed.WriteString(`{"message":"` + s.relayedRevocation + `","person":"Hopper@example.com","signin":"00000000-0000-4000-8000-000000000000"}` + "\n")
	relayed.WriteString(endLine("pod_ended", "pod_uid", restoredLogEndedPod, time.Now()) + "\n")
	file := writeTempFile(t, "since-the-backup.jsonl", []byte(relayed.String()))

	broker = s.serve(t, backupURL)
	db = connectToBroker(t, backupURL)
	newLiveBroker(s.addr, machineKey).requireActive(t, tokens["the machine login"], s.apiToken, true, "a restored backup gives a revoked right back, or this test measures nothing")
	restored := liveRights(t, db)
	for table, rows := range restored {
		if rows == 0 {
			t.Errorf("the backup holds no live right in %s, so the command's work on it is not seen", table)
		}
	}
	t.Run("beside a serving copy it changes nothing", func(t *testing.T) {
		var serving string
		if err := db.QueryRow(ctx, `select process from broker_serving order by last_serving_at desc limit 1`).Scan(&serving); err != nil {
			t.Fatal(err)
		}
		if out := runWithDatabase(t, binary, backupURL, 1, endRestoredRightsCommand, file); !strings.Contains(out, serving) || !strings.Contains(out, "changed nothing") {
			t.Errorf("beside a serving copy the command printed %q, want the copy %s named and that it changed nothing", out, serving)
		}
		if after := liveRights(t, db); !maps.Equal(after, restored) {
			t.Errorf("beside a serving copy the command left the live rights %v, want the backup's %v", after, restored)
		}
	})
	stopBroker(t, broker)
	awaitNoServingCopy(t, db)

	printed := runWithDatabase(t, binary, backupURL, 0, endRestoredRightsCommand, file)
	left := liveRights(t, db)
	t.Run("it ends every right", func(t *testing.T) {
		t.Logf("the command printed:\n%s", printed)
		for table, rows := range left {
			if rows != 0 {
				t.Errorf("%d rights of the backup are live in %s after the command", rows, table)
			}
		}
		for _, line := range []string{
			"person sign-ins: 2", "revoked sign-ins of the log that the database did not know: 1", "approved secrets: 2", "pending requests: 1",
			"pod registrations: 2", "pane registrations: 1", "actor bindings: 1", "begun machine logins: 1", "result grants: 1",
			`lines "person sign-in revocation relayed": 3`, "  without a thumbprint: 1", "    hopper@example.com",
			`lines "login: an operator's act was stored": 1`, "  ends stored: 1",
		} {
			if !slices.Contains(strings.Split(printed, "\n"), line) {
				t.Errorf("the command did not print the line %q", line)
			}
		}
	})
	t.Run("a second run changes nothing", func(t *testing.T) {
		readAudit := func() (rows int) {
			t.Helper()
			if err := db.QueryRow(ctx, `select count(*) from audit`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		audited := readAudit()
		rights, ofTheFile, _ := strings.Cut(runWithDatabase(t, binary, backupURL, 0, endRestoredRightsCommand, file), "lines of the file: ")
		if !strings.Contains(ofTheFile, "\n  ends stored: 0\n") {
			t.Errorf("a second run printed %q on the file, want no end stored", ofTheFile)
		}
		for line := range strings.Lines(rights) {
			if _, n, counts := strings.Cut(strings.TrimSpace(line), ": "); counts && n != "0" {
				t.Errorf("a second run printed %q, want 0: the first ended them all", line)
			}
		}
		if rows := readAudit(); rows != audited {
			t.Errorf("a second run left %d rows in audit, want the %d of the first", rows, audited)
		}
	})

	requirePodsStayOut := func(t *testing.T, launch launcher, ended ...string) {
		t.Helper()
		for _, pod := range ended {
			if _, status, answer := s.pods(t).enrolPod(launch, pod, podAccount, ""); status != http.StatusForbidden || decodeError(t, answer).Code != "service_ended" {
				t.Errorf("the ended pod %s enrolled = %d %s, want 403 service_ended", pod, status, answer)
			}
		}
	}
	noRightIsServed := func(t *testing.T, databaseURL string, db *pgx.Conn) {
		t.Helper()
		for name, token := range tokens {
			newPlainBroker(s.addr).requireInactiveScalar(t, token, s.apiToken, name+" is a right of the backup")
		}
		refused := func(what string, key *ecdsa.PrivateKey, form url.Values) {
			t.Helper()
			if status, body := newLiveBroker(s.addr, key).exchange(t, form); status != http.StatusBadRequest || body["access_token"] != nil {
				t.Errorf("%s = %d %v, want 400 and no token", what, status, body)
			}
		}
		refused("the refresh token of the machine login", machineKey, url.Values{"grant_type": {refreshGrantType}, "refresh_token": {refresh}, "client_id": {oauthwire.ClientID}})
		refused("the poll of the login that had begun", deviceKey, url.Values{"grant_type": {deviceCodeGrantType}, "device_code": {device.DeviceCode}, "client_id": {oauthwire.ClientID}})
		refused("the trade of the released pod", podKey, s.podTrade(t, restoredPodSession+"-uid", restoredPodSession))
		refused("the trade of the kept pod", podKey, s.podTrade(t, restoredKeptSession+"-uid", restoredKeptSession))
		refused("the trade of the pane", paneKey, paneTrade)
		refused("the trade of the actor", actorKey, s.actorTrade(t))
		if status, body := newPlainBroker(s.addr).postJSON(t, "/v1/credential-requests/"+deviceRecord+"/approve", map[string]any{"approver": person, "code": device.UserCode}, s.apiToken); status == http.StatusOK {
			t.Errorf("approving the login that had begun = %d %v, want a refusal", status, body)
		}
		rig := s.rig(t, db)
		for holder, id := range map[*pod]string{&enrolled: grant, &old: dormantGrant} {
			if status, answer := rig.readValues(*holder, id); status == http.StatusOK {
				t.Errorf("the enrollment %s of the backup read its grant: %s", holder.runtimeID, bytes.TrimSpace(answer))
			}
		}
		for name, cookie := range cookies {
			requireSignInRedirect(t, cluster, ciphertest.NewBrowser(t, s.public.URL, http.DefaultTransport, cluster).Get(t, page, cookie), "the page with the cookie of the browser "+name)
		}
		st, err := store.Open(ctx, databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if held, err := oauthstore.New(st.Pool).ResultGrants().MintedByID(ctx, result.ID); err == nil {
			t.Errorf("the grant of a CI run is served: %+v", held)
		}
	}
	for _, backup := range older {
		t.Run(backup.name, func(t *testing.T) {
			held := connectToBroker(t, backup.url)
			for table, rows := range backup.liveRights(t, held) {
				if rows == 0 {
					t.Errorf("the backup holds no live right in %s, so the command's work on it is not seen", table)
				}
			}
			want := printed
			if len(backup.lacks) != 0 {
				want = strings.NewReplacer("pane registrations: 1", "pane registrations: 0", "actor bindings: 1", "actor bindings: 0").Replace(printed)
			}
			if out := runWithDatabase(t, binary, backup.url, 0, endRestoredRightsCommand, file); out != want {
				t.Errorf("the command printed\n%s\nwant\n%s", out, want)
			}
			broker := s.serve(t, backup.url)
			for table, rows := range liveRights(t, held) {
				if rows != 0 {
					t.Errorf("%d rights of the backup are live in %s once a copy of this release has started", rows, table)
				}
			}
			noRightIsServed(t, backup.url, held)
			requirePodsStayOut(t, s.pods(t).logIn(registrarService, registrarAccount), restoredLogEndedPod)
			stopBroker(t, broker)
		})
	}

	s.serve(t, backupURL)
	t.Run("no right of the backup is served", func(t *testing.T) { noRightIsServed(t, backupURL, db) })
	t.Run("the key of an ended sign-in is refused", func(t *testing.T) {
		for name, key := range map[string]*ecdsa.PrivateKey{
			"revoked after the backup": revokedKey, "that the backup alone held": keptKey, "made and revoked after the backup": laterKey,
		} {
			status, body := s.signIn(t, key, "restored-signin-again")
			if description, _ := body["error_description"].(string); status != http.StatusBadRequest || body["access_token"] != nil || !strings.Contains(description, "revoked this machine's sign-in") {
				t.Errorf("the key of the sign-in %s traded a new Google token = %d %v, want 400: nobody signed in with it again", name, status, body)
			}
		}
	})

	t.Run("the next process of a dormant session gets no secret", func(t *testing.T) {
		rig := s.rig(t, db)
		next := rig.enrol(boxKey, rig.machineCredential(boxKey, restoredDormant), restoredDormant+"-2", restoredDormant)
		if status, answer := rig.readValues(next, dormantGrant); status == http.StatusOK {
			t.Errorf("the next process read the grant of the one before: %s", bytes.TrimSpace(answer))
		}
		if asked := rig.pods().ask(next, personSecret); asked.State != "pending" {
			t.Errorf("the next process asked for %s and got %+v, want it to wait for a person", personSecret, asked)
		}
	})
	t.Run("a new right of each kind works", func(t *testing.T) {
		pods := s.pods(t)
		if status, body := s.signIn(t, proofKey(t), "restored-signin-new"); status != http.StatusOK {
			t.Errorf("the sign-in with a new key = %d %v, want 200", status, body)
		}
		key := proofKey(t)
		newLiveBroker(s.addr, key).machineLogin(t, key, s.apiToken)
		launch := pods.logIn(registrarService, registrarAccount)
		pods.enroll(launch, "restored-next-worker", podAccount, "restored-next-session")
		s.register(t, restoredPodSession+"-uid", restoredPodSession, thumbprintOf(t, podKey))
		newLiveBroker(s.addr, podKey).exchanged(t, s.podTrade(t, restoredPodSession+"-uid", restoredPodSession))
		s.registerPane(t, thumbprintOf(t, paneKey), 2)
		newLiveBroker(s.addr, paneKey).exchanged(t, paneTrade)
		if status, body := s.bindActor(t, thumbprintOf(t, actorKey), 1); status == http.StatusOK {
			t.Errorf("the actor's ended generation was bound again: %v", body)
		}
		if status, body := s.bindActor(t, thumbprintOf(t, actorKey), 2); status != http.StatusOK {
			t.Errorf("the actor's next generation = %d %v, want 200", status, body)
		}
		newLiveBroker(s.addr, actorKey).exchanged(t, s.actorTrade(t))
		requirePodsStayOut(t, launch, restoredEndedPod, restoredLogEndedPod)
	})
}

func TestTheCommandEndsWhatItWaitedForAtTheDatabasesOwnLevel(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := storetest.Open(t)
	repeatable := &store.Store{Pool: storetest.RepeatableReadByDefault(t, st)}
	writer, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, `insert into browser_sessions (secret_hash, login, expires_at) values (sha256('cookie'), $1, now() + interval '1 hour')`, person); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		browsers int
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		ended, err := endRestoredRights(ctx, repeatable, logSinceBackup{})
		answered <- answer{ended.BrowserSessions, err}
	}()
	storetest.AwaitLockWaiters(t, st.Pool, writer, 1)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the command", answered); got != (answer{browsers: 1}) {
		t.Errorf("the command ended %d browser sign-ins (%v), want the one whose writer it waited for", got.browsers, got.err)
	}
}

const (
	revokedLine = `{"severity":"INFO","message":"person sign-in revocation relayed","person":"ada@example.com","thumbprint":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`
	podEndLine  = `{"severity":"INFO","message":"login: an operator's act was stored","act":"pod_ended","pod_uid":"0f7c1c0e-1111-4222-8333-444455556666","by":"operator@example.com","at":"2026-12-29T10:00:00.123456Z"}`
	accountEnd  = `{"severity":"INFO","message":"login: an operator's act was stored","act":"account_ended","account":"fleet@example-project.iam.gserviceaccount.com","by":"operator@example.com","at":"2026-12-29T11:00:00Z"}`
	holdLine    = `{"severity":"INFO","message":"login: an operator's act was stored","act":"hold_changed","hold":"hold-1","phase":"held","gen":2,"by":"operator@example.com","at":"2026-12-29T12:00:00Z"}`
	otherLine   = `{"severity":"INFO","message":"broker listening","person":"ada@example.com"}`
)

func endLine(act, field, record string, at time.Time) string {
	return fmt.Sprintf(`{"message":"login: an operator's act was stored","act":%q,%q:%q,"by":"operator@example.com","at":%q}`, act, field, record, at.UTC().Format(time.RFC3339Nano))
}

func runEndOfRights(t *testing.T, binary, databaseURL string, args ...string) ranAtStart {
	t.Helper()
	return runAtStart(t, "broker "+endRestoredRightsCommand, binary, []string{"BROKER_DATABASE_URL=" + databaseURL, "PATH=" + os.Getenv("PATH")},
		append([]string{endRestoredRightsCommand}, args...)...)
}

func sinceBackup(t *testing.T, lines ...string) string {
	t.Helper()
	var content strings.Builder
	for _, line := range lines {
		content.WriteString(line + "\n")
	}
	return writeTempFile(t, "since-the-backup.jsonl", []byte(content.String()))
}

// oneRight gives the database at databaseURL one right, a browser's sign-in, and connects to it.
func oneRight(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	db := connectTo(t, databaseURL)
	if _, err := db.Exec(testwait.Context(t), `insert into browser_sessions (secret_hash, login, expires_at) values (sha256('cookie'), $1, now() + interval '1 hour')`, person); err != nil {
		t.Fatal(err)
	}
	return db
}

// restoredState is what the command changes in a database of oneRight: its tables, its right and its ends.
func restoredState(t *testing.T, db *pgx.Conn) string {
	t.Helper()
	state := fmt.Sprintf("%d tables, %d rights", countRows(t, db, `select count(*) from information_schema.tables where table_schema = current_schema()`),
		countRows(t, db, `select count(*) from browser_sessions`))
	if countRows(t, db, `select count(*) from information_schema.tables where table_schema = current_schema() and table_name = $1`, brokerEnds) == 0 {
		return state
	}
	return fmt.Sprintf("%s, the ends %v", state, endsIn(t, db, brokerEnds))
}

func TestEndRestoredRightsRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	binary, databaseURL := buildBroker(t), storetest.URL(t)
	db := oneRight(t, databaseURL)
	before := restoredState(t, db)
	refuse := func(name, names string, args ...string) {
		t.Run(name, func(t *testing.T) {
			ran := runEndOfRights(t, binary, databaseURL, args...)
			if ran.exit != 2 || ran.stdout != "" || !strings.Contains(ran.stderr, names) {
				t.Errorf("exit %d, %q, %q; want 2, nothing done and %q named", ran.exit, ran.stdout, ran.stderr, names)
			}
			if after := restoredState(t, db); after != before {
				t.Errorf("the refused command left %s, want %s", after, before)
			}
		})
	}
	const usage = "usage: broker " + endRestoredRightsCommand + " <file>"
	good := sinceBackup(t, revokedLine, podEndLine)
	refuse("no argument", usage)
	refuse("two files", usage, good, good)
	refuse("a file that is not there", "absent", t.TempDir()+"/absent")
	refuse("a file without a line of either kind", "none with the message", sinceBackup(t, otherLine, "a line of a shell"))
	refuse("a file with an empty line alone", "none with the message", sinceBackup(t, ""))

	without := func(line, field string) string {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil || fields[field] == nil {
			t.Fatalf("the line %s has no %s to leave out (%v)", line, field, err)
		}
		delete(fields, field)
		text, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	const pod, at = `"0f7c1c0e-1111-4222-8333-444455556666"`, `"2026-12-29T10:00:00.123456Z"`
	text, err := json.Marshal(map[string]string{"textPayload": podEndLine})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ name, line, names string }{
		{"the message on a sign-in without its JSON", "person sign-in revocation relayed person=ada@example.com", "one of the two messages"},
		{"the message on an act without its JSON", "login: an operator's act was stored act=pod_ended", "one of the two messages"},
		{"a line that is cut", podEndLine[:len(podEndLine)-9], "one of the two messages"},
		{"an entry of a log store around the line", `{"jsonPayload":` + podEndLine + `}`, "inside another entry"},
		{"an entry with the line as its text", string(text), "inside another entry"},
		{"a revoked sign-in in an entry of a log store", `{"jsonPayload":` + revokedLine + `}`, "inside another entry"},
		{"a revoked sign-in that names no person", without(revokedLine, "person"), "no person"},
		{"a thumbprint that is cut", strings.Replace(revokedLine, "AAA", "A", 1), "thumbprint"},
		{"a thumbprint that is no text", strings.Replace(revokedLine, `"thumbprint":"`, `"thumbprint":7,"was":"`, 1), "thumbprint"},
		{"an act without its name", without(podEndLine, "act"), "the act"},
		{"an act that this release does not know", strings.Replace(podEndLine, "pod_ended", "cluster_ended", 1), "cluster_ended"},
		{"a pod without its uid", without(podEndLine, "pod_uid"), "pod_uid"},
		{"a pod by its name", strings.Replace(podEndLine, pod, `"example-pod-0"`, 1), "example-pod-0"},
		{"an account without its address", without(accountEnd, "account"), "account"},
		{"an account with its kind before it", strings.Replace(accountEnd, `"fleet@`, `"google:fleet@`, 1), "google:fleet@"},
		{"an end without its time", without(podEndLine, "at"), "the time"},
		{"an end at no time", strings.Replace(podEndLine, at, `"yesterday"`, 1), "yesterday"},
		{"an end at the zero of time", strings.Replace(podEndLine, at, `"0001-01-01T00:00:00Z"`, 1), "0001-01-01"},
		{"an operator that is no text", strings.Replace(podEndLine, `"operator@example.com"`, "7", 1), "the operator"},
	} {
		refuse(row.name, "line 3 ", sinceBackup(t, revokedLine, podEndLine, row.line))
		refuse(row.name+" by its reason", row.names, sinceBackup(t, row.line))
	}
}

// requireEachLineCounted adds up what the command printed on its file, so that a line that it lost is seen.
func requireEachLineCounted(t *testing.T, printed string, lines int) {
	t.Helper()
	_, ofTheFile, found := strings.Cut(printed, "lines of the file: ")
	total, kinds, _ := strings.Cut(ofTheFile, "\n")
	if !found || total != strconv.Itoa(lines) {
		t.Fatalf("the command counted %q lines of the file, want %d:\n%s", total, lines, printed)
	}
	sum, open, of := 0, 0, ""
	closeKind := func() {
		if open != 0 {
			t.Errorf("the parts of %q lack %d of its lines:\n%s", of, open, printed)
		}
	}
	for line := range strings.Lines(kinds) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "    ") {
			continue
		}
		at := strings.LastIndex(line, ": ")
		counted, err := strconv.Atoi(line[at+2:])
		switch {
		case err != nil:
			t.Fatalf("the command printed %q, want a count", line)
		case strings.HasPrefix(line, "  "):
			open -= counted
		default:
			closeKind()
			sum += counted
			if open, of = 0, line; strings.HasPrefix(line, `lines "`) {
				open = counted
			}
		}
	}
	closeKind()
	if sum != lines {
		t.Errorf("the kinds of lines add up to %d, want the file's %d:\n%s", sum, lines, printed)
	}
}

func TestEndRestoredRightsStoresTheEndsOfTheLog(t *testing.T) {
	t.Parallel()
	binary, databaseURL := buildBroker(t), storetest.URL(t)
	db := oneRight(t, databaseURL)
	const (
		twicePod, earlierPod, byHandPod = "0f7c1c0e-1111-4222-8333-444455550001", "0f7c1c0e-1111-4222-8333-444455550002", "0f7c1c0e-1111-4222-8333-444455550003"
		project                         = "@example-project.iam.gserviceaccount.com"
		operator, before                = "operator@example.com", "before the backup"
	)
	first := time.Date(2026, 12, 29, 10, 0, 0, 123456000, time.UTC)
	last := first.Add(90 * time.Millisecond)
	for _, end := range []serviceends.End{
		{Kind: "pod", Record: earlierPod, At: first.Add(-time.Hour)}, {Kind: "service", Record: "ended-later" + project, At: last.Add(time.Hour)},
		{Kind: "service", Record: "ended-earlier" + project, At: first.Add(-time.Hour)},
	} {
		end.Reason, end.By = before, operator
		storeEndIn(t, db, brokerEnds, end)
	}
	lines := []string{
		endLine("pod_ended", "pod_uid", twicePod, last), endLine("account_ended", "account", "given-twice"+project, last),
		otherLine, revokedLine, "a line of a shell", holdLine, "",
		endLine("pod_ended", "pod_uid", twicePod, first), endLine("account_ended", "account", "given-twice"+project, first),
		endLine("pod_ended", "pod_uid", earlierPod, first), endLine("account_ended", "account", "ended-later"+project, first), endLine("account_ended", "account", "ended-earlier"+project, first),
		`{"message":"login: an operator's act was stored","act":"pod_ended","pod_uid":"` + byHandPod + `","at":"2026-12-29T10:00:00Z"}`,
		`{"message":"person sign-in revocation relayed","person":"Hopper@example.com"}`,
	}
	text := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	byLog := " " + endOfTheLogReason + " by "
	want := map[string]string{
		"pod " + twicePod: text(first) + byLog + operator, "service given-twice" + project: text(last) + byLog + operator,
		"pod " + earlierPod: text(first.Add(-time.Hour)) + " " + before + " by " + operator, "service ended-later" + project: text(last.Add(time.Hour)) + " " + before + " by " + operator,
		"service ended-earlier" + project: text(first) + byLog + operator, "pod " + byHandPod: "2026-12-29T10:00:00Z" + byLog + "broker:end-restored-rights",
	}
	file := sinceBackup(t, lines...)
	ends := func(stored []string, had int) string {
		return fmt.Sprintf("lines \"login: an operator's act was stored\": 9\n  ends stored: %d\n%s  ends that another line gave or the database had: %d\n  acts that end nothing: 1\nother lines: 1\nlines that are no JSON: 1\nempty lines: 1\n",
			len(stored), strings.Join(stored, ""), had)
	}
	for run, printed := range []string{
		ends([]string{
			"    the pod " + twicePod + " at " + text(first) + "\n", "    the pod " + byHandPod + " at 2026-12-29T10:00:00Z\n",
			"    the account ended-earlier" + project + " at " + text(first) + "\n", "    the account given-twice" + project + " at " + text(last) + "\n",
		}, 4),
		ends(nil, 8),
	} {
		ran := runEndOfRights(t, binary, databaseURL, file)
		if ran.exit != 0 || !strings.HasSuffix(ran.stdout, printed) {
			t.Errorf("run %d exited %d and printed\n%s%s\nwant 0 and at the end\n%s", run+1, ran.exit, ran.stdout, ran.stderr, printed)
		}
		requireEachLineCounted(t, ran.stdout, len(lines))
		if stored := endsIn(t, db, brokerEnds); !maps.Equal(stored, want) {
			t.Errorf("after run %d the database has the ends %v, want %v", run+1, stored, want)
		}
	}
	if left := countRows(t, db, `select count(*) from browser_sessions`); left != 0 {
		t.Errorf("%d rights of the backup are live, want none", left)
	}
}

func TestEndRestoredRightsTakesAnEmptyFile(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	db := oneRight(t, databaseURL)
	ran := runEndOfRights(t, buildBroker(t), databaseURL, sinceBackup(t))
	if ran.exit != 0 {
		t.Fatalf("with an empty file the command exited %d: %s", ran.exit, ran.stderr)
	}
	requireEachLineCounted(t, ran.stdout, 0)
	if left, stored := countRows(t, db, `select count(*) from browser_sessions`), endsIn(t, db, brokerEnds); left != 0 || len(stored) != 0 {
		t.Errorf("with an empty file the command left %d rights and stored the ends %v, want none of both", left, stored)
	}
}

// refuseTheEnd has the database refuse a late step of the command, and answers how to take that back.
func refuseTheEnd(t *testing.T, db *pgx.Conn) (allow func()) {
	t.Helper()
	change := func(sql string) {
		t.Helper()
		if _, err := db.Exec(testwait.Context(t), sql); err != nil {
			t.Fatal(err)
		}
	}
	change(`create function refuse_the_end() returns trigger language plpgsql as $$ begin raise exception 'a test refuses the end'; end $$`)
	change(`create trigger refuse_the_end before delete on browser_sessions for each statement execute function refuse_the_end()`)
	return func() {
		t.Helper()
		change(`drop trigger refuse_the_end on browser_sessions`)
		change(`drop function refuse_the_end`)
	}
}

// roleIn answers databaseURL for a user of its own, which may read each table there and has the rights that grants give it.
func roleIn(t *testing.T, db *pgx.Conn, databaseURL string, grants ...string) string {
	t.Helper()
	role := "restorer_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	var schema string
	if err := db.QueryRow(testwait.Context(t), `select quote_ident(current_schema())`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := db.Exec(ctx, strings.NewReplacer("ROLE", role, "SCHEMA", schema).Replace(statement)); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	run(testwait.Context(t), `create role ROLE`)
	t.Cleanup(func() { run(testwait.Context(t), `drop owned by ROLE`, `drop role ROLE`) })
	run(testwait.Context(t), append([]string{`grant ROLE to current_user`, `grant usage on schema SCHEMA to ROLE`, `grant select on all tables in schema SCHEMA to ROLE`}, grants...)...)
	with, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	query := with.Query()
	query.Set("role", role)
	with.RawQuery = query.Encode()
	return with.String()
}

func TestEndRestoredRightsOnABackupOfAnotherRelease(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	file := sinceBackup(t, podEndLine)
	older := func(t *testing.T) (db *pgx.Conn, databaseURL string) {
		t.Helper()
		databaseURL = storetest.URL(t)
		db = oneRight(t, databaseURL)
		backToBeforeTheEnds(t, db)
		return db, databaseURL
	}
	requireDone := func(t *testing.T, db *pgx.Conn, databaseURL string) {
		t.Helper()
		ran := runEndOfRights(t, binary, databaseURL, file)
		if ran.exit != 0 || !strings.Contains(ran.stdout, "\n  ends stored: 1\n") {
			t.Errorf("the command exited %d and printed %s%s, want 0 and one end stored", ran.exit, ran.stdout, ran.stderr)
		}
		stored := endsIn(t, db, brokerEnds)
		if at := stored["pod 0f7c1c0e-1111-4222-8333-444455556666"]; len(stored) != 1 || !strings.HasPrefix(at, "2026-12-29T10:00:00.123456Z ") {
			t.Errorf("the database has the ends %v, want that of the file with its time", stored)
		}
		if left := countRows(t, db, `select count(*) from browser_sessions`); left != 0 {
			t.Errorf("%d rights of the backup are live, want none", left)
		}
	}
	refused := func(t *testing.T, db *pgx.Conn, databaseURL string, names ...string) {
		t.Helper()
		before := restoredState(t, db)
		ran := runEndOfRights(t, binary, databaseURL, file)
		if ran.exit != 1 || ran.stdout != "" {
			t.Errorf("the command exited %d and printed %q, want 1 and nothing done", ran.exit, ran.stdout)
		}
		for _, name := range append(names, "changed nothing", "BROKER_DATABASE_URL") {
			if !strings.Contains(ran.stderr, name) {
				t.Errorf("the command said %q, want %q in it", ran.stderr, name)
			}
		}
		if after := restoredState(t, db); after != before {
			t.Errorf("the refused command left %s, want %s", after, before)
		}
	}
	t.Run("an older one gets the tables and the ends", func(t *testing.T) {
		t.Parallel()
		db, databaseURL := older(t)
		requireDone(t, db, databaseURL)
	})
	t.Run("a stop after the tables ends nothing and the next run finishes", func(t *testing.T) {
		t.Parallel()
		db, databaseURL := older(t)
		allow := refuseTheEnd(t, db)
		if ran := runEndOfRights(t, binary, databaseURL, file); ran.exit != 1 || ran.stdout != "" || !strings.Contains(ran.stderr, "ended nothing and stored nothing") {
			t.Errorf("the command that was stopped exited %d and printed %q, %q; want 1 and that it ended and stored nothing", ran.exit, ran.stdout, ran.stderr)
		}
		if rights, stored := countRows(t, db, `select count(*) from browser_sessions`), endsIn(t, db, brokerEnds); rights != 1 || len(stored) != 0 {
			t.Errorf("the command that was stopped left %d rights and the ends %v, want the one right and no end", rights, stored)
		}
		allow()
		requireDone(t, db, databaseURL)
	})
	t.Run("one of this release keeps its rights and no end where the last step fails", func(t *testing.T) {
		t.Parallel()
		databaseURL := storetest.URL(t)
		db := oneRight(t, databaseURL)
		refuseTheEnd(t, db)
		refused(t, db, databaseURL, "a test refuses the end")
	})
	t.Run("a newer one", func(t *testing.T) {
		t.Parallel()
		db, databaseURL := older(t)
		if _, err := db.Exec(testwait.Context(t), `insert into broker_schema_migrations (version) values (9000)`); err != nil {
			t.Fatal(err)
		}
		refused(t, db, databaseURL, "9000", "newer release")
	})
	t.Run("one from before the beats", func(t *testing.T) {
		t.Parallel()
		db, databaseURL := older(t)
		backToBeforeTheBeats(t, db)
		refused(t, db, databaseURL, "a backup from before migration 0019 is not supported", "42P01")
	})
	t.Run("a database that no copy has used", func(t *testing.T) {
		t.Parallel()
		databaseURL := storetest.DatabaseURL(t)
		if ran := runEndOfRights(t, binary, databaseURL, file); ran.exit != 1 || ran.stdout != "" || !strings.Contains(ran.stderr, "changed nothing: broker_schema_migrations records no version") {
			t.Errorf("the command exited %d and printed %q, %q; want 1 and that no copy has used the database", ran.exit, ran.stdout, ran.stderr)
		}
		if tables := countRows(t, connectTo(t, databaseURL), `select count(*) from information_schema.tables where table_schema = current_schema()`); tables != 0 {
			t.Errorf("the command made %d tables, want none", tables)
		}
	})
	t.Run("a user that may not make tables", func(t *testing.T) {
		t.Parallel()
		db, databaseURL := older(t)
		refused(t, db, roleIn(t, db, databaseURL), "restorer_", "CREATE on the schema")
	})
	t.Run("a user that does not own the tables", func(t *testing.T) {
		t.Parallel()
		db, databaseURL := older(t)
		refused(t, db, roleIn(t, db, databaseURL, `grant create on schema SCHEMA to ROLE`), "restorer_", "does not own broker_schema_migrations")
	})
	t.Run("beside a serving copy it makes no table", func(t *testing.T) {
		t.Parallel()
		db, databaseURL := older(t)
		beat(t, db)
		refused(t, db, databaseURL, "a copy that serves")
	})
}

// beat has a copy count as serving on the database of db.
func beat(t *testing.T, db *pgx.Conn) {
	t.Helper()
	if _, err := db.Exec(testwait.Context(t), `insert into broker_serving (process, last_serving_at, not_serving_after) values ('a copy that serves', clock_timestamp(), interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
}
