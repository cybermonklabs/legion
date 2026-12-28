package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	actListComments      = 5000
	actListAgents        = 40
	actListSessions      = 5000
	actListReaders       = 10
	actListHiddenProject = "HIDE"
)

// BenchmarkACommentListWithActs reads one list as a full member from whom a project is hidden: as the finished copy that
// a list without an act keeps, and as the list that an act keeps out of that copy. Half of the agents are hidden.
func BenchmarkACommentListWithActs(b *testing.B) {
	logtest.SetDefault(b, slog.NewTextHandler(io.Discard, nil))
	handler, database, _, served := newRegisteredTestServer(b, testServerOptions{})
	benchmarkFeedProject(b, database, "FEED")
	benchmarkFeedProject(b, database, actListHiddenProject)
	actListExec(b, database, "a full member outside the hidden project",
		`insert into people (email, member_kind) values ($1, 'full') on conflict (email) do update set member_kind = excluded.member_kind`, fullOutsider)
	actListExec(b, database, "the stored agents", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		select 'agent-' || g, case when g % 2 = 0 then 'FEED' else $2 end, true, 'alice' from generate_series(1, $1::int) g`,
		actListSessions, actListHiddenProject)

	lists := []struct {
		name   string
		every  int
		target string
	}{{name: "no act"}, {name: "one act", every: actListComments}, {name: "an act in 1 of 10", every: 10}}
	for index := range lists {
		key := benchmarkFeedIssue(b, handler, "A list with "+lists[index].name)
		lists[index].target = commentListOf(key)
		actListExec(b, database, "the comments of "+key, `
			insert into comments (issue_key, author, body, created_at)
			select $1, case when g % nullif($3::int, 0) = 0
				then jsonb_build_object('kind', 'user', 'id', 'alice', 'act', jsonb_build_object(
					'session', 'agent-' || (1 + (g / nullif($3::int, 0) - 1) % $5::int), 'session_proven', true, 'scopes', jsonb_build_array('person')))
				else '{"kind":"user","id":"alice"}'::jsonb end,
			       $4::text || ' ' || md5(g::text), now() - ((10000 - g) || ' seconds')::interval
			from generate_series(1, $2::int) g`, key, actListComments, lists[index].every, benchmarkFeedComment, actListAgents)
	}
	actListExec(b, database, "the hidden project", `update projects set visibility = 'private', owner = 'alice' where key = $1`, actListHiddenProject)
	actListExec(b, database, "the statistics", `analyze comments; analyze comment_list_marks; analyze agent_sessions`)
	served.detached.Wait()
	logActingAgentsPlan(b, database)

	for _, list := range lists {
		first := actListRead(b, handler, list.target, "")
		if first.Code != http.StatusOK {
			b.Fatalf("GET %s = %d %s, want the list", list.target, first.Code, first.Body)
		}
		tag, sent := first.Header().Get("ETag"), first.Body.Len()
		text := string(gunzipBenchmarkFeed(b, first))
		if hidden := strings.Count(text, `"act":{"session":"dispatch"`); (hidden != 0) != (list.every != 0) {
			b.Fatalf("%s: %d acts name a hidden agent as dispatch", list.name, hidden)
		}
		b.Logf("%s: %d bytes, %d compressed", list.name, len(text), sent)

		for _, read := range []struct {
			name, tag string
			readers   int
			want      int
		}{
			{"the list", "", 1, http.StatusOK},
			{"a repeat with its tag", tag, 1, http.StatusNotModified},
			{"ten readers at once", "", actListReaders, http.StatusOK},
			{"ten repeats at once", tag, actListReaders, http.StatusNotModified},
		} {
			b.Run(list.name+"/"+read.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					var readers sync.WaitGroup
					for range read.readers {
						readers.Go(func() {
							if answer := actListRead(b, handler, list.target, read.tag); answer.Code != read.want {
								b.Errorf("GET %s = %d, want %d", list.target, answer.Code, read.want)
							}
						})
					}
					readers.Wait()
				}
			})
		}
	}
}

func actListRead(b *testing.B, handler http.Handler, target, tag string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", fullOutsider)
	request.Header.Set("Accept-Encoding", "gzip")
	if tag != "" {
		request.Header.Set("If-None-Match", tag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func actListExec(b *testing.B, database *store.Store, what, statement string, arguments ...any) {
	b.Helper()
	if err := storetest.WithoutStatementTimeout(b.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(b.Context(), statement, arguments...)
		return err
	}); err != nil {
		b.Fatalf("seed %s: %v", what, err)
	}
}

// logActingAgentsPlan prints the plan of the question that hiddenAgents asks for the agents of a list, as a request sends
// it. Its buffers count the reads inside the function that judges each agent.
func logActingAgentsPlan(b *testing.B, database *store.Store) {
	b.Helper()
	const person = "alice"
	requests := storetest.Request(b, database)
	viewer := model.Viewer{Person: fullOutsider, Open: true, AnyPrivate: true, Sees: []string{"FEED"}}
	ctx := store.WithViewer(b.Context(), storeViewerOf(viewer))
	agents := make([]contracts.DispatchWorkflowActor, actListAgents)
	ids, owners := make([]string, actListAgents), make([]*string, actListAgents)
	for index := range agents {
		ids[index], owners[index] = "agent-"+strconv.Itoa(index+1), new(person)
		agents[index] = contracts.DispatchWorkflowActor{Kind: "session", ID: ids[index], Owner: person}
	}
	hides, err := hiddenAgents(ctx, requests.Pool, viewer, agents)
	if err != nil {
		b.Fatalf("ask for the agents: %v", err)
	}
	hidden := 0
	for _, agent := range agents {
		if hides(agent) {
			hidden++
		}
	}
	if hidden != actListAgents/2 {
		b.Fatalf("%d of %d agents are hidden from the reader, want half", hidden, actListAgents)
	}
	var role string
	if err := requests.Pool.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
		b.Fatalf("read the role of a request: %v", err)
	}
	rows, err := requests.Pool.Query(ctx, `explain (analyze, buffers) `+agentFactsStatement, ids, owners, []string(nil))
	if err != nil {
		b.Fatalf("explain the question for the agents: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		b.Fatalf("read the plan: %v", err)
	}
	plan := strings.Join(lines, "\n")
	b.Logf("%d agents of %d, asked as %s:\n%s", actListAgents, actListSessions, role, plan)
}
