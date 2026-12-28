//go:build twobuild

package main

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rule of transcripts that historicalSessionBuild runs is the one that the migrations replace.
const historicalSessionBuild = "5d31354332e46caf706d01c6787d93132781d175"

const (
	historicalSessionPlace = "ELSEWHERE"
	historicalOwner        = "owner@example.com"
)

type historicalSession struct{ name, project, handle string }

func (c historicalSession) session() string { return "session-" + c.name }

func (c historicalSession) person() string { return c.handle + "@example.com" }

var historicalPrefixControl = flag.String("historical-prefix-control", "",
	"late-history applies the session history migration only just before the historical restrictions, so that the earlier build's messages to a session fail between the two")

func newHistoricalSessionBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	if _, set := os.LookupEnv(previousBuildVariable); !set {
		t.Fatalf("%s is unset, and this proof runs the earlier build %s", previousBuildVariable, historicalSessionBuild)
	}
	build := openPreviousBuild(t)
	if _, commit := twoBuildCurrentSource(t); build.commit == commit {
		t.Skipf("%s holds this source's own build, so there is no earlier build to migrate beside", previousBuildVariable)
	}
	if build.commit != historicalSessionBuild {
		t.Fatalf("%s holds a build of %s, and this proof runs the earlier build %s", previousBuildVariable, build.commit, historicalSessionBuild)
	}
	builds := twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), previousOnlyDatabase(t, build))
	requireEarlierBuildAlone(t, builds.database, build.commit)
	return builds
}

func TestTheEarlierBuildsTranscriptRestrictionOutlastsTheSwitch(t *testing.T) {
	t.Parallel()
	builds := newHistoricalSessionBuilds(t)
	dispatchSlots.reserve(t, 2)

	reached := historicalSession{name: "historical-reached", project: "HISTRQ", handle: "historyq"}
	free := historicalSession{name: "historical-free", handle: "historyf"}
	cases := []historicalSession{reached, free}
	credentials := historicalCredentials(t, builds.database, cases)
	owner := credentials[historicalOwner]
	env := historicalProcessEnvironment(t, cases)
	earlier := builds.startPrevious(t, env)
	seedHistoricalSessions(t, builds.database, earlier, owner, reached, free)

	want := map[string]bool{
		reached.person() + " " + reached.session(): false,
		reached.person() + " " + free.session():    true,
		historicalOwner + " " + reached.session():  true,
		historicalOwner + " " + free.session():     true,
	}
	if got := historicalTranscripts(t, builds.database, "session_content_visible", reached, free); !maps.Equal(got, want) {
		t.Fatalf("before the migration the earlier build's rule shows the transcripts %v, want %v", got, want)
	}

	builds.migrateLane(t, builds.executable)
	if err := builds.database.FillKeys(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	requireHistoricalSession(t, builds.database, reached.session(), "{"+reached.project+"}")
	requireHistoricalSession(t, builds.database, free.session(), "{}")
	for _, rule := range []string{"session_content_visible", "dispatch_session_content_visible"} {
		if got := historicalTranscripts(t, builds.database, rule, reached, free); !maps.Equal(got, want) {
			t.Errorf("after the migration and the fill %s shows the transcripts %v, want %v as before", rule, got, want)
		}
	}

	candidate := builds.startCurrent(t, env)
	for _, person := range []string{reached.person(), historicalOwner} {
		titles := historicalSessionTitles(t, candidate, credentials[person], cases)
		for _, c := range cases {
			title := ""
			if want[person+" "+c.session()] {
				title = c.name
			}
			if got, listed := titles[c.session()]; !listed || got != title {
				t.Errorf("the candidate shows %s the session %s: listed=%t, title %q; want true, %q", person, c.session(), listed, got, title)
			}
		}
	}

	for _, process := range []*dispatchProcess{earlier, candidate} {
		requireHistoricalAgents(t, process, owner)
		for _, c := range cases {
			requireHistoricalRoster(t, builds.database, c.session())
		}
	}
	historicalWrite(t, earlier, owner, http.MethodPost, "/api/v2/projects",
		`{"key":"HISTLATE","name":"Written by the earlier build after the switch"}`, http.StatusCreated)
	if read := candidate.send(t, http.MethodGet, laneReadProjects, "", owner); read.status != http.StatusOK || !strings.Contains(string(read.body), "HISTLATE") {
		t.Errorf("the candidate reads the project that the earlier build wrote after the switch: %s, want 200 naming HISTLATE", read)
	}
}

func TestTheEarlierBuildWritesToASessionAfterEachMigration(t *testing.T) {
	t.Parallel()
	builds := newHistoricalSessionBuilds(t)
	earlier := builds.startPrevious(t, map[string]string{"ENVOY_URL": startHandoffListener(t).URL})
	testwait.Until(t, "the earlier build to relay its messages", func() (string, bool) {
		publishing, err := storedTwoBuildPublishing(earlier)
		return fmt.Sprintf("outbox_publisher=%t, error=%v", publishing, err), err == nil && publishing
	})

	const held, absent = "historical-prefix-held", "historical-prefix-absent"
	ctx := testwait.Context(t)
	var written []string
	for _, migration := range historicalPrefixes(t, builds.database) {
		applied, err := builds.database.MigrateVersions(ctx, nil, []int{migration.Version})
		if err != nil {
			t.Fatalf("apply %s beside the earlier build: %v", migration.Name, err)
		}
		if len(applied) == 0 {
			continue
		}
		if strings.HasSuffix(migration.Name, "_agent_sessions.up.sql") {
			if _, err := builds.database.Pool.Exec(ctx, `insert into agent_sessions (id, person) values ($1, 'historyp@example.com')`, held); err != nil {
				t.Fatalf("record the session's only person: %v", err)
			}
		}
		for _, session := range []string{held, absent} {
			answer, err := earlier.tryCall(http.MethodPost, "/api/v1/agents/"+session+"/messages",
				`{"body":"Written while the migrations run.","delivery":"aside"}`, http.StatusCreated)
			if err != nil {
				t.Errorf("after %s the earlier build writes a message to %s: %v", migration.Name, session, err)
				continue
			}
			var message struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(answer, &message); err != nil || message.ID == "" {
				t.Fatalf("after %s the earlier build's message to %s: %v: %s", migration.Name, session, err, answer)
			}
			written = append(written, message.ID)
		}
	}

	var stored int
	var readers []string
	if err := builds.database.Pool.QueryRow(ctx, `select (select count(*) from messages where id = any($1::uuid[])),
		(select parties from messages where target = $2 order by created_at desc limit 1)`, written, "session:"+held).Scan(&stored, &readers); err != nil {
		t.Fatalf("read the earlier build's messages: %v", err)
	}
	if want := []string{"person:" + dispatchTestLogin}; stored != len(written) || !slices.Equal(readers, want) {
		t.Errorf("the database holds %d of the %d messages, and the last one to %s has the readers %q; want each message, and its writer alone, %q",
			stored, len(written), held, readers, want)
	}
}

func historicalPrefixes(t *testing.T, database *store.Store) []pgmigrate.Migration {
	t.Helper()
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := pgmigrate.ReadRecorded(t.Context(), database.Pool, "schema_migrations")
	if err != nil {
		t.Fatalf("read the migrations that the earlier build recorded: %v", err)
	}
	recorded := make(map[int]bool, len(rows))
	for _, row := range rows {
		recorded[row.Version] = true
	}
	prefixes := pgmigrate.PlanRun(migrations, recorded, pgmigrate.Through(math.MaxInt)).Steps
	at := func(name string) int {
		t.Helper()
		index := slices.IndexFunc(prefixes, func(m pgmigrate.Migration) bool { return strings.HasSuffix(m.Name, "_"+name+".up.sql") })
		if index < 0 {
			t.Fatalf("no migration that the earlier build lacks is named %s", name)
		}
		return index
	}
	for _, name := range []string{
		"agent_sessions", "content_columns_messages", "session_history_complete", "content_writer_keys", "content_row_security",
		"content_policy_messages", "historical_session_restrictions", "content_session_access",
	} {
		at(name)
	}
	switch *historicalPrefixControl {
	case "":
	case "late-history":
		from := at("session_history_complete")
		late := prefixes[from]
		prefixes = slices.Delete(prefixes, from, from+1)
		prefixes = slices.Insert(prefixes, at("historical_session_restrictions"), late)
	default:
		t.Fatalf("-historical-prefix-control=%s names no control", *historicalPrefixControl)
	}
	return prefixes
}

func historicalSessionListener(t *testing.T, cases []historicalSession) string {
	t.Helper()
	rows := make([]map[string]any, 0, len(cases))
	for _, c := range cases {
		rows = append(rows, map[string]any{
			"session_id": c.session(), "state": "live", "machine_id": "fixture-machine", "host": "fixture-host", "dir": "/workspace",
			"title": c.name, "capabilities": []string{}, "topics": []string{}, "roles": []string{}, "last_seen": time.Now().UnixMilli(),
			"projects": []string{cmp.Or(c.project, historicalSessionPlace)},
		})
	}
	answer := jsonBody(t, rows)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(listener.Close)
	return listener.URL
}

func seedHistoricalSessions(t *testing.T, database *store.Store, earlier *dispatchProcess, owner http.Header, reached, free historicalSession) {
	t.Helper()
	execute := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, project := range []string{historicalSessionPlace, reached.project} {
		historicalWrite(t, earlier, owner, http.MethodPost, "/api/v2/projects", jsonBody(t, map[string]string{"key": project, "name": project}), http.StatusCreated)
	}
	historicalWrite(t, earlier, owner, http.MethodPost, "/api/v1/issues",
		jsonBody(t, map[string]any{"project": historicalSessionPlace, "title": "Where the older sessions wrote", "spec": "Older work.", "force": true}), http.StatusCreated)
	var issue string
	if err := database.Pool.QueryRow(t.Context(), `select key from issues where project_key = $1`, historicalSessionPlace).Scan(&issue); err != nil {
		t.Fatalf("read the seeded issue: %v", err)
	}
	for _, c := range []historicalSession{reached, free} {
		seedAgentCall(t, earlier, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Written before the switch.", "actor": map[string]string{"kind": "session", "id": c.session()},
		}, http.StatusCreated)
	}
	grant := "/api/v2/projects/" + reached.project + "/access/persons/" + reached.person()
	historicalWrite(t, earlier, owner, http.MethodPut, grant, "", http.StatusOK)
	execute(`update projects set visibility = 'private' where key = $1`, reached.project)
	execute(`insert into session_owners (session_id, login) values ($1, $2), ($3, $4)`, reached.session(), reached.person(), free.session(), free.person())
	execute(`insert into session_projects_filled (filled_at) values (now())`)
	historicalWrite(t, earlier, owner, http.MethodDelete, grant, "", http.StatusOK)
	requireHistoricalAgents(t, earlier, owner)
	for _, c := range []historicalSession{reached, free} {
		requireHistoricalRoster(t, database, c.session())
		var wrote, named, titled bool
		var pairs string
		if err := database.Pool.QueryRow(t.Context(), `select
			exists (select from events where actor->>'kind' = 'session' and actor->>'id' = $1),
			exists (select from events where actor->>'kind' = 'session' and actor->>'id' = $1 and coalesce(actor->>'project', '') <> ''),
			exists (select from session_titles where session_id = $1),
			coalesce((select string_agg(distinct project_key, ' ') from session_reached_projects where session_id = $1), '')`,
			c.session()).Scan(&wrote, &named, &titled, &pairs); err != nil {
			t.Fatal(err)
		}
		if !wrote || named || titled || pairs != c.project {
			t.Fatalf("the earlier build left the session %s with an event=%t, an event that names a project=%t, a stored title=%t and the pairs %q; want true, false, false, %q",
				c.session(), wrote, named, titled, pairs, c.project)
		}
	}
}

func historicalTranscripts(t *testing.T, database *store.Store, rule string, reached, free historicalSession) map[string]bool {
	t.Helper()
	shown := map[string]bool{}
	for person, sees := range map[string][]string{
		reached.person(): {historicalSessionPlace},
		historicalOwner:  {historicalSessionPlace, reached.project},
	} {
		viewer := access.VisibilityArgument(model.Viewer{Open: true, AnyPrivate: true, Person: person, Sees: sees})
		for _, c := range []historicalSession{reached, free} {
			var visible bool
			if err := database.Pool.QueryRow(t.Context(), `select public.`+rule+`($1, $2::jsonb)`, c.session(), viewer).Scan(&visible); err != nil {
				t.Fatalf("read the transcript rule: %v", err)
			}
			shown[person+" "+c.session()] = visible
		}
	}
	return shown
}

func requireHistoricalSession(t *testing.T, database *store.Store, session, projects string) {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce((select concat_ws(' ', coalesce(project_key, '-'), coalesce(person, '-'), target_project_keys::text, seen_before)
		from agent_sessions where id = $1), 'no row')`, session).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if want := "- - " + projects + " t"; held != want {
		t.Errorf("the session %s holds %q, want %q", session, held, want)
	}
}

func requireHistoricalAgents(t *testing.T, process *dispatchProcess, credential http.Header) {
	t.Helper()
	if answer := process.send(t, http.MethodGet, "/api/v1/agents", "", credential); answer.status != http.StatusOK {
		t.Fatalf("list the agents: %s, want 200", answer)
	}
}

func historicalSessionTitles(t *testing.T, process *dispatchProcess, credential http.Header, cases []historicalSession) map[string]string {
	t.Helper()
	asked := url.Values{}
	for _, c := range cases {
		asked.Add("id", c.session())
	}
	answer := process.send(t, http.MethodGet, "/api/v1/agents/known?"+asked.Encode(), "", credential)
	var known struct {
		Sessions []struct {
			SessionID string  `json:"session_id"`
			Title     *string `json:"title"`
		} `json:"sessions"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &known) != nil {
		t.Fatalf("read the known sessions: %s, want 200", answer)
	}
	titles := map[string]string{}
	for _, session := range known.Sessions {
		titles[session.SessionID] = ""
		if session.Title != nil {
			titles[session.SessionID] = *session.Title
		}
	}
	return titles
}

func historicalCredentials(t *testing.T, database *store.Store, cases []historicalSession) map[string]http.Header {
	t.Helper()
	keys := auth.SingleSigningKey(multiprocessSigningKey)
	people := peoplestore.NewPgPeopleStore(database.Pool, keys, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	credentials := make(map[string]http.Header, len(cases)+1)
	logins := []string{historicalOwner}
	for _, c := range cases {
		logins = append(logins, c.person())
	}
	for _, login := range logins {
		if err := people.SignInSubject(t.Context(), login, "subject-"+login, "not-a-secret-refresh", ""); err != nil {
			t.Fatalf("record the fixture's sign-in: %v", err)
		}
		generation, err := sessions.EnsureSession(t.Context(), login)
		if err != nil {
			t.Fatal(err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, keys, false))
		if err != nil {
			t.Fatal(err)
		}
		credentials[login] = http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}}
	}
	return credentials
}

func historicalWrite(t *testing.T, process *dispatchProcess, credential http.Header, method, path, body string, status int) {
	t.Helper()
	header := credential.Clone()
	header.Set("Origin", process.url(""))
	answer := process.send(t, method, path, body, header)
	if answer.status != status {
		t.Fatalf("%s %s: %s, want %d", method, path, answer, status)
	}
}

func requireHistoricalRoster(t *testing.T, database *store.Store, session string) {
	t.Helper()
	var listed, projected bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (
		select from route_roster, jsonb_array_elements(sessions) entry
		where answered and entry->>'session_id' = $1 and not (entry ? 'projects')),
		coalesce((select projects ? $1 from route_roster_session_projects where id = true), false)`, session).Scan(&listed, &projected); err != nil {
		t.Fatal(err)
	}
	if !listed || projected {
		t.Fatalf("session %s: roster entry without projects = %t, legacy projection entry = %t; want true, false", session, listed, projected)
	}
}

func historicalProcessEnvironment(t *testing.T, cases []historicalSession) map[string]string {
	t.Helper()
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/token" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"not-a-secret-monitoring","token_type":"Bearer","expires_in":3600}`)
	}))
	t.Cleanup(tokens.Close)
	certificate, roots := historicalCertificate(t)
	monitoring := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Host == "accounts.google.com" && r.URL.Path == "/.well-known/openid-configuration" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": "https://accounts.google.com", "authorization_endpoint": "https://accounts.google.com/authorize",
				"token_endpoint": "https://accounts.google.com/token", "jwks_uri": "https://accounts.google.com/keys",
				"revocation_endpoint": "https://accounts.google.com/revoke", "id_token_signing_alg_values_supported": []string{"RS256"},
			})
			return
		}
		if r.Host != "monitoring.googleapis.com" || r.Method != http.MethodPost ||
			r.URL.Path != "/v1/projects/example-project/location/global/prometheus/api/v1/query" || r.ParseForm() != nil {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer not-a-secret-monitoring" {
			http.Error(w, "the fixture requires its own monitoring token", http.StatusUnauthorized)
			return
		}
		query := r.Form.Get("query")
		var samples []map[string]any
		sample := func(labels map[string]string) map[string]any {
			return map[string]any{"metric": labels, "value": []any{float64(time.Now().UnixMilli()) / 1000, "1"}}
		}
		if strings.Contains(query, "kube_customresource_sandbox_info") {
			samples = append(samples, sample(map[string]string{
				"project_id": "example-project", "cluster": "example-cluster", "namespace": "pod-owner-metrics",
				"job": "pod-owner-metrics", "podview_exporter_health": "1",
			}))
		}
		if !strings.Contains(query, "timestamp(up{") || !strings.Contains(query, "time() - 90") {
			http.Error(w, "the fixture requires a fresh owner-exporter query", http.StatusBadRequest)
			return
		}
		for _, c := range cases {
			labels := map[string]string{
				"project_id": "example-project", "cluster": "example-cluster", "exported_namespace": "example-sessions",
				"namespace": "pod-owner-metrics", "job": "pod-owner-metrics", "pod": "pod-" + c.handle,
			}
			switch {
			case strings.Contains(query, "kube_customresource_sandbox_info"):
				labels["recorded_omp_session"], labels["label_owner"] = c.session(), c.handle
			case strings.Contains(query, "kube_pod_labels"):
				labels["label_agent_session_owner"] = c.handle
			default:
				http.Error(w, "the fixture serves binding queries alone", http.StatusBadRequest)
				return
			}
			samples = append(samples, sample(labels))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": samples}})
	}))
	monitoring.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	monitoring.StartTLS()
	t.Cleanup(monitoring.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "monitoring.googleapis.com:443" && r.Host != "accounts.google.com:443" {
			http.Error(w, "the fixture reaches only Monitoring and Google sign-in", http.StatusForbidden)
			return
		}
		upstream, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", monitoring.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		connection, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer connection.Close()
		if _, err := io.WriteString(connection, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
			return
		}
		go func() {
			_, _ = io.Copy(upstream, buffered)
			_ = upstream.(*net.TCPConn).CloseWrite()
		}()
		_, _ = io.Copy(connection, upstream)
	}))
	t.Cleanup(proxy.Close)
	return map[string]string{
		"ENVOY_URL": historicalSessionListener(t, cases), "DISPATCH_IDENTITY": "cookie", "DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com",
		"DISPATCH_SIGNIN_CLIENT_ID": "fixture-client", "DISPATCH_SIGNIN_CLIENT_SECRET": "not-a-secret", "DISPATCH_SIGNIN_DOMAIN": "example.com",
		"DISPATCH_POD_VIEW_PROJECT": "example-project", "DISPATCH_POD_VIEW_LOCATIONS": "example-cluster/example-sessions",
		"HTTPS_PROXY": proxy.URL, "SSL_CERT_FILE": roots,
		"GOOGLE_APPLICATION_CREDENTIALS": writeFile(t, "monitoring-credential.json", jsonBody(t, map[string]string{
			"type": "authorized_user", "client_id": "fixture-client", "client_secret": "not-a-secret",
			"refresh_token": "not-a-secret-refresh", "token_uri": tokens.URL + "/token",
		})),
	}
}

func historicalCertificate(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"monitoring.googleapis.com", "accounts.google.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	roots := writeFile(t, "monitoring-roots.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, roots
}
