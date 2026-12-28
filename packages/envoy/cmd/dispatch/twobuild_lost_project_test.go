//go:build twobuild

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/listenerwire"
)

const lostProjectReaderCommit = "5d31354332e46caf706d01c6787d93132781d175"

const lostProjectOwner = "owner@example.com"

const lostProjectNextOwner = "next@example.com"

type lostProjectCase struct {
	name, project, handle, placement string
	transfer, control                bool
}

func (c lostProjectCase) session() string { return "lost-project-" + c.name }

func (c lostProjectCase) person() string { return c.handle + "@example.com" }

func TestTheEarlierBuildHidesSessionsAfterTheCandidateTakesAProject(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	if build.commit != lostProjectReaderCommit {
		t.Skipf("this proof needs the own-pod session reader at %s; the supplied earlier build is %s", lostProjectReaderCommit, build.commit)
	}
	cases := []lostProjectCase{
		{name: "grant-in-project", project: "LOSSGQ", handle: "grantq", placement: "LOSSGQ"},
		{name: "grant-elsewhere", project: "LOSSGE", handle: "grante", placement: "ELSEWHERE"},
		{name: "grant-unplaced", project: "LOSSGU", handle: "grantu"},
		{name: "transfer-in-project", project: "LOSSTQ", handle: "transferq", placement: "LOSSTQ", transfer: true},
		{name: "transfer-elsewhere", project: "LOSSTE", handle: "transfere", placement: "ELSEWHERE", transfer: true},
		{name: "transfer-unplaced", project: "LOSSTU", handle: "transferu", transfer: true},
		{name: "grant-without-triggers", project: "LOSSGC", handle: "grantc", placement: "LOSSGC", control: true},
		{name: "transfer-without-triggers", project: "LOSSTC", handle: "transferc", placement: "LOSSTC", transfer: true, control: true},
	}
	builds := newTwoBuildsOf(t, build)
	dispatchSlots.reserve(t, 2)
	credentials := lostProjectCredentials(t, builds.database, cases)
	env := lostProjectProcessEnvironment(t, cases)
	earlier := builds.startPrevious(t, env)
	candidate := builds.startCurrent(t, env)
	seedLostProjectCases(t, builds.database, earlier, credentials, cases)
	triggers := lostProjectTriggers(t, builds.database)
	requireLostProjectOlderTriggers(t, builds.database)

	dropped := false
	for index, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.control && !dropped {
				for _, trigger := range triggers {
					if _, err := builds.database.Pool.Exec(t.Context(), "drop trigger "+pgx.Identifier{trigger.name}.Sanitize()+" on "+pgx.Identifier{"public", trigger.table}.Sanitize()); err != nil {
						t.Fatalf("drop only the new %s trigger on %s: %v", trigger.name, trigger.table, err)
					}
				}
				dropped = true
				requireLostProjectOlderTriggers(t, builds.database)
			}
			requireLostProjectState(t, builds.database, c, false)
			requireLostProjectListed(t, earlier, credentials[c.person()], c.session(), true)
			requireLostProjectRoster(t, builds.database, c.session())
			requireLostProjectListed(t, earlier, credentials["stranger@example.com"], c.session(), false)

			writer := lostProjectOwner
			method := http.MethodDelete
			path := "/api/v2/projects/" + c.project + "/access/persons/" + c.person()
			body := ""
			if c.transfer {
				writer, method = c.person(), http.MethodPut
				path = "/api/v2/projects/" + c.project + "/access"
				body = jsonBody(t, map[string]string{"owner": lostProjectNextOwner})
			}
			lostProjectWrite(t, candidate, credentials[writer], method, path, body, http.StatusOK)
			requireLostProjectMutation(t, builds.database, c)
			requireLostProjectState(t, builds.database, c, !c.control)
			requireLostProjectListed(t, earlier, credentials[c.person()], c.session(), c.control)
		})
		if index == 0 {
			stop(t, earlier)
			earlier = builds.startPrevious(t, env)
			requireLostProjectListed(t, earlier, credentials[c.person()], c.session(), false)
		}
	}
}

func lostProjectCredentials(t *testing.T, database *store.Store, cases []lostProjectCase) map[string]http.Header {
	t.Helper()
	keys := auth.SingleSigningKey(multiprocessSigningKey)
	people := peoplestore.NewPgPeopleStore(database.Pool, keys, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	credentials := make(map[string]http.Header, len(cases)+3)
	logins := []string{lostProjectOwner, lostProjectNextOwner, "stranger@example.com"}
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

func seedLostProjectCases(t *testing.T, database *store.Store, earlier *dispatchProcess, credentials map[string]http.Header, cases []lostProjectCase) {
	t.Helper()
	lostProjectWrite(t, earlier, credentials[lostProjectOwner], http.MethodPost, "/api/v2/projects",
		`{"key":"ELSEWHERE","name":"Another placement"}`, http.StatusCreated)
	for _, c := range cases {
		owner := lostProjectOwner
		if c.transfer {
			owner = c.person()
		}
		lostProjectWrite(t, earlier, credentials[owner], http.MethodPost, "/api/v2/projects",
			jsonBody(t, map[string]string{"key": c.project, "name": c.name}), http.StatusCreated)
		if !c.transfer {
			lostProjectWrite(t, earlier, credentials[owner], http.MethodPut,
				"/api/v2/projects/"+c.project+"/access/persons/"+c.person(), "", http.StatusOK)
		}
		if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = $1`, c.project); err != nil {
			t.Fatalf("seed %s's private project: %v", c.name, err)
		}
		if _, err := database.Pool.Exec(t.Context(), `insert into session_owners (session_id, login) values ($1, $2)`, c.session(), c.person()); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys)
			values ($1, $2, nullif($3::text, ''), case when $3::text <> '' then true end,
				case when $3::text = '' then '{}'::text[] else array[$3::text] end)`, c.session(), c.person(), c.placement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `update route_roster set expires_at = '-infinity'`); err != nil {
		t.Fatal(err)
	}
}

func lostProjectWrite(t *testing.T, process *dispatchProcess, credential http.Header, method, path, body string, status int) {
	t.Helper()
	header := credential.Clone()
	header.Set("Origin", process.url(""))
	answer := process.send(t, method, path, body, header)
	if answer.status != status {
		t.Fatalf("%s %s: %s, want %d", method, path, answer, status)
	}
}

type lostProjectSession struct {
	Session string `json:"session_id"`
}

func requireLostProjectListed(t *testing.T, process *dispatchProcess, credential http.Header, session string, want bool) {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/api/v1/agents", "", credential)
	var listed []lostProjectSession
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &listed) != nil {
		t.Fatalf("earlier session directory: %s, want a 200 session array", answer)
	}
	if got := slices.ContainsFunc(listed, func(row lostProjectSession) bool { return row.Session == session }); got != want {
		t.Fatalf("earlier session directory lists %s = %t, want %t: %s", session, got, want, answer)
	}
}

func requireLostProjectRoster(t *testing.T, database *store.Store, session string) {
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

func requireLostProjectState(t *testing.T, database *store.Store, c lostProjectCase, reached bool) {
	t.Helper()
	var placement, person string
	var written, lost, otherLost bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, ''), coalesce(person, ''),
		exists (select from session_projects where session_id = $1),
		exists (select from session_reached_projects where session_id = $1 and project_key = $2),
		exists (select from session_reached_projects where session_id = $1 and project_key <> $2)
		from agent_sessions where id = $1`, c.session(), c.project).Scan(&placement, &person, &written, &lost, &otherLost); err != nil {
		t.Fatal(err)
	}
	if placement != c.placement || person != c.person() || written || lost != reached || otherLost {
		t.Fatalf("%s: placement=%q person=%q written=%t lost=%t otherLost=%t; want %q %q false %t false",
			c.name, placement, person, written, lost, otherLost, c.placement, c.person(), reached)
	}
}

func requireLostProjectMutation(t *testing.T, database *store.Store, c lostProjectCase) {
	t.Helper()
	var owner string
	var granted bool
	if err := database.Pool.QueryRow(t.Context(), `select owner, exists (
		select from project_access where project_key = $1 and principal_kind = 'person' and principal = $2)
		from projects where key = $1`, c.project, c.person()).Scan(&owner, &granted); err != nil {
		t.Fatal(err)
	}
	want := lostProjectOwner
	if c.transfer {
		want = lostProjectNextOwner
	}
	if owner != want || granted {
		t.Fatalf("candidate write left owner=%q and direct grant=%t; want %q and false", owner, granted, want)
	}
}

type lostProjectTrigger struct{ name, table string }

func lostProjectTriggers(t *testing.T, database *store.Store) []lostProjectTrigger {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select installed.tgname, relation.relname
		from pg_catalog.pg_trigger installed
		join pg_catalog.pg_class relation on relation.oid = installed.tgrelid
		join pg_catalog.pg_namespace namespace on namespace.oid = relation.relnamespace
		join pg_catalog.pg_proc routine on routine.oid = installed.tgfoid
		where namespace.nspname = 'public' and not installed.tgisinternal and installed.tgenabled in ('O', 'A')
			and relation.relname in ('project_access', 'projects') and installed.tgname <> 'projects_made_private_reached'
			and routine.prosrc ~* 'insert[[:space:]]+into[[:space:]]+(public[.])?session_reached_projects'
		order by relation.relname, installed.tgname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var triggers []lostProjectTrigger
	for rows.Next() {
		var trigger lostProjectTrigger
		if err := rows.Scan(&trigger.name, &trigger.table); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, trigger)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(triggers) != 2 || triggers[0].table != "project_access" || triggers[1].table != "projects" {
		t.Fatalf("lost-project triggers = %+v; want one on project_access and one on projects", triggers)
	}
	return triggers
}

func requireLostProjectOlderTriggers(t *testing.T, database *store.Store) {
	t.Helper()
	want := []string{"projects_made_private_reached", "projects_session_projects_swept", "route_roster_session_projects_sync"}
	var got []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(tgname::text order by tgname), '{}')
		from pg_catalog.pg_trigger where not tgisinternal and tgenabled in ('O', 'A') and tgname::text = any($1::text[])`, want).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("retained older triggers = %q, want %q", got, want)
	}
}

func lostProjectProcessEnvironment(t *testing.T, cases []lostProjectCase) map[string]string {
	t.Helper()
	roster := make([]listenerwire.SessionInfo, 0, len(cases))
	for _, c := range cases {
		roster = append(roster, listenerwire.SessionInfo{
			SessionID: c.session(), State: "live", MachineID: "fixture-machine", Host: "fixture-host", Dir: "/workspace",
			Title: c.name, Capabilities: []string{}, Topics: []string{}, Roles: []string{}, LastSeen: time.Now().UnixMilli(),
		})
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(roster)
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			_, _ = io.WriteString(w, `{"access_token":"not-a-secret-monitoring","token_type":"Bearer","expires_in":3600}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(listener.Close)
	certificate, roots := lostProjectCertificate(t)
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
		"ENVOY_URL": listener.URL, "DISPATCH_IDENTITY": "cookie", "DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com",
		"DISPATCH_SIGNIN_CLIENT_ID": "fixture-client", "DISPATCH_SIGNIN_CLIENT_SECRET": "not-a-secret", "DISPATCH_SIGNIN_DOMAIN": "example.com",
		"DISPATCH_POD_VIEW_PROJECT": "example-project", "DISPATCH_POD_VIEW_LOCATIONS": "example-cluster/example-sessions",
		"HTTPS_PROXY": proxy.URL, "SSL_CERT_FILE": roots,
		"GOOGLE_APPLICATION_CREDENTIALS": writeFile(t, "monitoring-credential.json", jsonBody(t, map[string]string{
			"type": "authorized_user", "client_id": "fixture-client", "client_secret": "not-a-secret",
			"refresh_token": "not-a-secret-refresh", "token_uri": listener.URL + "/token",
		})),
	}
}

func lostProjectCertificate(t *testing.T) (tls.Certificate, string) {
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
