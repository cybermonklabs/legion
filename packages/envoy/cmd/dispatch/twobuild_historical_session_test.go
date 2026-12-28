//go:build twobuild

package main

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const historicalSessionPlace = "ELSEWHERE"

var historicalPrefixControl = flag.String("historical-prefix-control", "",
	"late-history applies the session history migration only just before the historical restrictions, so that the earlier build's messages to a session fail between the two")

func newHistoricalSessionBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	if _, set := os.LookupEnv(previousBuildVariable); !set {
		t.Fatalf("%s is unset, and this proof runs the earlier build %s", previousBuildVariable, lostProjectReaderCommit)
	}
	build := openPreviousBuild(t)
	if _, commit := twoBuildCurrentSource(t); build.commit == commit {
		t.Skipf("%s holds this source's own build, so there is no earlier build to migrate beside", previousBuildVariable)
	}
	if build.commit != lostProjectReaderCommit {
		t.Fatalf("%s holds a build of %s, and this proof runs the earlier build %s", previousBuildVariable, build.commit, lostProjectReaderCommit)
	}
	builds := twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), previousOnlyDatabase(t, build))
	requireEarlierBuildAlone(t, builds.database, build.commit)
	return builds
}

func TestTheEarlierBuildsTranscriptRestrictionOutlastsTheSwitch(t *testing.T) {
	t.Parallel()
	builds := newHistoricalSessionBuilds(t)
	dispatchSlots.reserve(t, 2)

	reached := lostProjectCase{name: "historical-reached", project: "HISTRQ", handle: "historyq"}
	free := lostProjectCase{name: "historical-free", handle: "historyf"}
	cases := []lostProjectCase{reached, free}
	credentials := lostProjectCredentials(t, builds.database, cases)
	owner := credentials[lostProjectOwner]
	env := lostProjectProcessEnvironment(t, cases)
	env["ENVOY_URL"] = historicalSessionListener(t, cases)
	earlier := builds.startPrevious(t, env)
	seedHistoricalSessions(t, builds.database, earlier, owner, reached, free)

	want := map[string]bool{
		reached.person() + " " + reached.session(): false,
		reached.person() + " " + free.session():    true,
		lostProjectOwner + " " + reached.session(): true,
		lostProjectOwner + " " + free.session():    true,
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
	for _, person := range []string{reached.person(), lostProjectOwner} {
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
			requireLostProjectRoster(t, builds.database, c.session())
		}
	}
	lostProjectWrite(t, earlier, owner, http.MethodPost, "/api/v2/projects",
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

func historicalSessionListener(t *testing.T, cases []lostProjectCase) string {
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

func seedHistoricalSessions(t *testing.T, database *store.Store, earlier *dispatchProcess, owner http.Header, reached, free lostProjectCase) {
	t.Helper()
	execute := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, project := range []string{historicalSessionPlace, reached.project} {
		lostProjectWrite(t, earlier, owner, http.MethodPost, "/api/v2/projects", jsonBody(t, map[string]string{"key": project, "name": project}), http.StatusCreated)
	}
	lostProjectWrite(t, earlier, owner, http.MethodPost, "/api/v1/issues",
		jsonBody(t, map[string]any{"project": historicalSessionPlace, "title": "Where the older sessions wrote", "spec": "Older work.", "force": true}), http.StatusCreated)
	var issue string
	if err := database.Pool.QueryRow(t.Context(), `select key from issues where project_key = $1`, historicalSessionPlace).Scan(&issue); err != nil {
		t.Fatalf("read the seeded issue: %v", err)
	}
	for _, c := range []lostProjectCase{reached, free} {
		seedAgentCall(t, earlier, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Written before the switch.", "actor": map[string]string{"kind": "session", "id": c.session()},
		}, http.StatusCreated)
	}
	grant := "/api/v2/projects/" + reached.project + "/access/persons/" + reached.person()
	lostProjectWrite(t, earlier, owner, http.MethodPut, grant, "", http.StatusOK)
	execute(`update projects set visibility = 'private' where key = $1`, reached.project)
	execute(`insert into session_owners (session_id, login) values ($1, $2), ($3, $4)`, reached.session(), reached.person(), free.session(), free.person())
	execute(`insert into session_projects_filled (filled_at) values (now())`)
	lostProjectWrite(t, earlier, owner, http.MethodDelete, grant, "", http.StatusOK)
	requireHistoricalAgents(t, earlier, owner)
	for _, c := range []lostProjectCase{reached, free} {
		requireLostProjectRoster(t, database, c.session())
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

func historicalTranscripts(t *testing.T, database *store.Store, rule string, reached, free lostProjectCase) map[string]bool {
	t.Helper()
	shown := map[string]bool{}
	for person, sees := range map[string][]string{
		reached.person(): {historicalSessionPlace},
		lostProjectOwner: {historicalSessionPlace, reached.project},
	} {
		viewer := access.VisibilityArgument(model.Viewer{Open: true, AnyPrivate: true, Person: person, Sees: sees})
		for _, c := range []lostProjectCase{reached, free} {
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

func historicalSessionTitles(t *testing.T, process *dispatchProcess, credential http.Header, cases []lostProjectCase) map[string]string {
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
