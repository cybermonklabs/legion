//go:build !race

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// This file is copied unchanged to c62e57598f7327e611e8589535879477cc6c9d2c.
// Head-only fills belong in priority_read_private_bound_test.go.
//
//go:embed priority_read_private_timing_test.go
var privateReadTimingSource []byte

const privateReadOutsider = "reader-outside@example.test"

func TestThePrioritiesReadWithAProjectPrivateAtTheBase(t *testing.T) {
	// Not parallel: it measures request latency on the database server's shared machine.
	privateReadStamp(t)
	corpus := seedPrioritiesReadCorpus(t)
	fmt.Println(corpus.census)
	corpus.census.hold(t)
	privateReadMembershipFill(t, corpus.database)
	privateReadMakePrivate(t, corpus.database)
	measurePrivatePriorities(t, corpus.database, "walk", priorityReadQuery, prioritySummaryQuery)
}

func privateReadStamp(t *testing.T) {
	t.Helper()
	timing := os.Getenv(benchtime.TimingEnv)
	if timing == "" && os.Getenv("DISPATCH_MEASUREMENT_COMMIT") != "" {
		t.Fatal("a measurement commit was supplied without " + benchtime.TimingEnv + "; the measurement must not skip")
	}
	benchtime.Timing(t, timing)
	commit := os.Getenv("DISPATCH_MEASUREMENT_COMMIT")
	if len(commit) != 40 || strings.Trim(commit, "0123456789abcdef") != "" {
		t.Fatal("set DISPATCH_MEASUREMENT_COMMIT to the full source commit used to build this test binary")
	}
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL must name the Job's isolated test database; the measurement must not skip")
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				if commit != "" && commit != setting.Value {
					t.Fatalf("DISPATCH_MEASUREMENT_COMMIT=%s differs from the built revision %s", commit, setting.Value)
				}
			}
		}
	}
	fmt.Printf("private-read-measurement: commit=%s timing_sha256=%x\n", commit, sha256.Sum256(privateReadTimingSource))
}

func privateReadMembershipFill(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	// The corpus builder already filled membership. Rewind only its test progress so this
	// reading includes a complete recomputation, rather than timing an already-done no-op.
	if _, err := database.Pool.Exec(ctx, `update priority_members_fill
		set cursor = '', done = false, completed_at = null, migration_xid = '0'::xid8`); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	rows, err := database.FillPriorityMembers(ctx)
	if err != nil {
		t.Fatalf("fill priority membership: %v", err)
	}
	fmt.Printf("private-read-measurement: fill=membership rows=%d duration_ms=%.3f\n", rows, readMilliseconds(time.Since(began)))
	if done, err := database.PriorityMembersFillDone(ctx); err != nil || !done {
		t.Fatalf("membership fill done=%t: %v", done, err)
	}
	fillPriorityMembers(t, database)
	settleSpeedCorpus(t, database)
}

func privateReadMakePrivate(t *testing.T, database *store.Store) string {
	t.Helper()
	project := readCorpusLargestProjects(t, database, 1)[0]
	seedPeople(t, database, "alice", privateReadOutsider)
	makeRLSPrivate(t, database, events.NewBroker(), project)
	for _, reader := range privateReadViewers {
		viewer := personViewer(t, database, reader.login)
		if !viewer.Open || viewer.ReadsEveryRow() || viewer.SeesProject(project) != (reader.name == "member") {
			t.Fatalf("%s must be off the fast path, with sees(%s)=%t; got every_row=%t sees=%t",
				reader.name, project, reader.name == "member", viewer.ReadsEveryRow(), viewer.SeesProject(project))
		}
	}
	fmt.Printf("private-read-measurement: private_project=%s\n", project)
	return project
}

var privateReadViewers = []struct{ name, login string }{
	{"member", "alice"},
	{"outsider", privateReadOutsider},
}

type privateReadServer struct {
	prioritiesReadServer
	login string
}

func newPrivateReadServer(t *testing.T, database *store.Store, plan prioritiesReadPlan, login string) privateReadServer {
	t.Helper()
	held := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.MaxConnLifetime, config.MaxConnIdleTime = 24*time.Hour, 24*time.Hour
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = plan.mode
		config.ConnConfig.RuntimeParams["jit"] = "off"
	})
	trace := &speedTrace{}
	handler, served, deps, _ := newRegisteredTestServer(t, testServerOptions{
		store: held, system: database, tracer: trace, identity: headerIdentity(database),
	})
	requireReadCorpusJITOff(t, served, "the private-project measurement")
	return privateReadServer{
		prioritiesReadServer: prioritiesReadServer{
			plan: plan, handler: handler, requests: deps.Store, trace: trace,
			viewed: store.WithViewer(context.Background(), personViewer(t, database, login)),
		},
		login: login,
	}
}

func (s privateReadServer) countedAs(t *testing.T, target string) (*httptest.ResponseRecorder, []speedStatement) {
	t.Helper()
	s.trace.take()
	request := httptest.NewRequestWithContext(context.WithValue(context.Background(), countedRead{}, true), http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", s.login)
	response := httptest.NewRecorder()
	s.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%.300s", target, s.login, response.Code, response.Body.String())
	}
	sent, _ := s.trace.takeRead()
	if len(sent) == 0 {
		t.Fatalf("GET %s as %s sent no measured statement", target, s.login)
	}
	return response, sent
}

func (s privateReadServer) readAs(t *testing.T, target string) time.Duration {
	t.Helper()
	began := time.Now()
	response := dispatchRequest(t, s.handler, http.MethodGet, target, nil, s.login)
	took := time.Since(began)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%.300s", target, s.login, response.Code, response.Body.String())
	}
	return took
}

func privateReadLatencies(t *testing.T, count int, read func() time.Duration) (time.Duration, time.Duration) {
	t.Helper()
	if count < 1 {
		t.Fatal("a latency series must contain at least one read")
	}
	readings := make([]time.Duration, count)
	for index := range readings {
		readings[index] = read()
		if readings[index] <= 0 {
			t.Fatalf("read %d has no positive elapsed time", index+1)
		}
	}
	slices.Sort(readings)
	return nearestRank(readings, .5), nearestRank(readings, .9)
}

func privateReadMembershipDone(t *testing.T, database *store.Store, done bool) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update priority_members_fill set done = $1`, done); err != nil {
		t.Fatal(err)
	}
}

func privatePriorityStatement(t *testing.T, sent []speedStatement, summary bool, storedFull, storedSummary string) (string, speedStatement) {
	t.Helper()
	stored, walking := storedFull, priorityReadWalkQuery
	if summary {
		stored, walking = storedSummary, prioritySummaryWalkQuery
	}
	var shape string
	var body speedStatement
	for _, statement := range sent {
		if statement.sql != stored && statement.sql != walking {
			continue
		}
		if shape != "" {
			t.Fatal("one priorities request sent more than one body statement")
		}
		shape, body = "walk", statement
		if statement.sql == stored {
			shape = "stored"
		}
	}
	if shape == "" {
		t.Fatal("the trace saw neither the stored priorities statement nor its walking statement")
	}
	return shape, body
}

func measurePrivatePriorities(t *testing.T, database *store.Store, wantShape, storedFull, storedSummary string) {
	t.Helper()
	series := 0
	for _, plan := range prioritiesReadPlans {
		for _, reader := range privateReadViewers {
			privateReadMembershipDone(t, database, false)
			walker := newPrivateReadServer(t, database, plan, reader.login)
			want := map[string][]byte{}
			for _, form := range prioritiesReadForms {
				answer, sent := walker.countedAs(t, form.target(nil))
				if shape, _ := privatePriorityStatement(t, sent, form.summary, storedFull, storedSummary); shape != "walk" {
					t.Fatal("the reference priorities request did not send the walk")
				}
				want[form.name] = bytes.Clone(answer.Body.Bytes())
			}
			privateReadMembershipDone(t, database, true)
			served := newPrivateReadServer(t, database, plan, reader.login)
			for _, form := range prioritiesReadForms {
				target := form.target(nil)
				answer, sent := served.countedAs(t, target)
				if !bytes.Equal(answer.Body.Bytes(), want[form.name]) {
					t.Fatalf("%s %s %s differs from the walk: %s", form.name, plan.name, reader.name,
						firstJSONDifference(answer.Body.Bytes(), want[form.name]))
				}
				shape, statement := privatePriorityStatement(t, sent, form.summary, storedFull, storedSummary)
				for range prioritiesReadWarmReads {
					served.readAs(t, target)
				}
				p50, p90 := privateReadLatencies(t, prioritiesReadReads, func() time.Duration { return served.readAs(t, target) })
				fmt.Printf("c-priorities-bound: reading: form=%s plan=%s viewer=%s p50=%.3f p90=%.3f\n",
					form.name, plan.name, reader.name, readMilliseconds(p50), readMilliseconds(p90))
				fmt.Printf("c-priorities-bound: shape: form=%s plan=%s viewer=%s statement=%s\n", form.name, plan.name, reader.name, shape)
				served.requirePlansRun(t, prioritiesReadStatements([]speedStatement{statement}), prioritiesReadWarmReads+prioritiesReadReads)
				if shape != wantShape {
					t.Errorf("%s %s %s sent %s, want %s", form.name, plan.name, reader.name, shape, wantShape)
				}
				series++
			}
		}
	}
	if series != 8 {
		t.Fatalf("read %d priorities series, want 8", series)
	}
}

type privateListingRequest struct {
	name, query string
	v2, paged   bool
}

var privateListingRequests = []privateListingRequest{
	{name: "unpaged"},
	{name: "open", query: "&open=true"},
	{name: "paged-v1", query: "&limit=50", paged: true},
	{name: "paged-v2", query: "&limit=50", paged: true, v2: true},
}

func (r privateListingRequest) target(priority string) string {
	version := "v1"
	if r.v2 {
		version = "v2"
	}
	return "/api/" + version + "/issues?advances=" + priority + r.query
}

func (r privateListingRequest) texts() (walk, stored, resolved string) {
	texts := listingTextsV1
	if r.v2 {
		texts = listingTextsV2
	}
	if r.paged {
		return texts.walk.paged, texts.stored.paged, texts.resolved.paged
	}
	return texts.walk.unpaged, texts.stored.unpaged, texts.resolved.unpaged
}

// Head-only query shapes are registered by priority_read_private_bound_test.go so this file
// also builds unchanged at the required base.
var privateListingExtraWalks map[string]string

func privateListingStatement(t *testing.T, request privateListingRequest, sent []speedStatement) (string, speedStatement) {
	t.Helper()
	walk, stored, resolved := request.texts()
	extraWalk := privateListingExtraWalks[request.name]
	var shape string
	var body speedStatement
	for _, statement := range sent {
		if statement.sql != walk && statement.sql != extraWalk && statement.sql != stored && statement.sql != resolved && !isPriorityListingText(statement.sql) {
			continue
		}
		if shape != "" {
			t.Fatal("one listing request sent more than one listing statement")
		}
		shape, body = "stored", statement
		if statement.sql == walk || (extraWalk != "" && statement.sql == extraWalk) {
			shape = "walk"
		}
	}
	if shape == "" {
		t.Fatal("the trace saw no production listing statement")
	}
	return shape, body
}

func measurePrivateListings(t *testing.T, database *store.Store, publicControl bool) {
	t.Helper()
	var priority string
	if err := database.Pool.QueryRow(context.Background(), `select m.priority_id
		from priority_members m join priority_nodes n on n.kind = 'priority' and n.id = m.priority_id and n.state = 'live'
		group by m.priority_id order by count(*) desc, m.priority_id limit 1`).Scan(&priority); err != nil {
		t.Fatal(err)
	}
	series := 0
	for _, plan := range prioritiesReadPlans {
		for _, reader := range privateReadViewers {
			served := newPrivateReadServer(t, database, plan, reader.login)
			for _, request := range privateListingRequests {
				target := request.target(priority)
				answer, sent := served.countedAs(t, target)
				shape, statement := privateListingStatement(t, request, sent)
				walk, _, _ := request.texts()
				arguments := statement.arguments
				if isPriorityListingText(statement.sql) {
					// The indexed page's parameters are not the general listing's. Obtain the
					// walk's parameters from the same route, rather than translating them.
					privateReadMembershipDone(t, database, false)
					walking := newPrivateReadServer(t, database, plan, reader.login)
					walked, walkSent := walking.countedAs(t, target)
					walkShape, _ := privateListingStatement(t, request, walkSent)
					if walkShape != "walk" {
						t.Fatalf("%s did not obtain the walking control", target)
					}
					if request.paged && !request.v2 {
						// Indexed pages add a cursor that the general listing does not carry.
						// holdPage is the existing indexed-versus-general comparison.
						got := decodeBody[priorityPageAnswer](t, answer)
						want := decodeBody[priorityPageAnswer](t, walked)
						cursor := holdPage(t, target, got, want, 0)
						if got.Offset != want.Offset || got.Offset != 0 {
							t.Fatalf("%s answered indexed offset %d and walking offset %d, want both 0", target, got.Offset, want.Offset)
						}
						if cursor != "" {
							var rows []model.IssueSummary
							if err := json.Unmarshal(got.Issues, &rows); err != nil {
								t.Fatal(err)
							}
							if cursor != priorityPageCursorOf(rows[len(rows)-1]) {
								t.Fatalf("%s's next_after is not the cursor of its last issue", target)
							}
						}
					} else if !bytes.Equal(answer.Body.Bytes(), walked.Body.Bytes()) {
						t.Fatalf("%s %s %s does not equal the walking request: %s", request.name, plan.name, reader.name,
							firstJSONDifference(answer.Body.Bytes(), walked.Body.Bytes()))
					}
					privateReadMembershipDone(t, database, true)
				} else {
					walker := &server{deps: Deps{Store: served.requests, System: database}}
					want := viewedListingAnswer(t, served.viewed, walker, target, walk, arguments)
					if !bytes.Equal(answer.Body.Bytes(), want.body) {
						t.Fatalf("%s %s %s differs from the walk: %s", request.name, plan.name, reader.name,
							firstJSONDifference(answer.Body.Bytes(), want.body))
					}
				}
				for range prioritiesReadWarmReads {
					served.readAs(t, target)
				}
				p50, p90 := privateReadLatencies(t, prioritiesReadReads, func() time.Duration { return served.readAs(t, target) })
				prefix := "c-listing-bound"
				wantShape := "walk"
				if publicControl {
					prefix, wantShape = "c-listing-bound-public-control", "stored"
				}
				fmt.Printf("%s: reading: request=%s plan=%s viewer=%s p50=%.3f p90=%.3f\n", prefix,
					request.name, plan.name, reader.name, readMilliseconds(p50), readMilliseconds(p90))
				fmt.Printf("%s: shape: request=%s plan=%s viewer=%s text=%s\n", prefix, request.name, plan.name, reader.name, shape)
				served.requirePlansRun(t, prioritiesReadStatements([]speedStatement{statement}), prioritiesReadWarmReads+prioritiesReadReads)
				if shape != wantShape {
					t.Errorf("%s %s %s sent %s, want %s", request.name, plan.name, reader.name, shape, wantShape)
				}
				if p90 > 200*time.Millisecond {
					fmt.Printf("%s: above-bound: request=%s plan=%s viewer=%s p90=%.3f report-before-runtime-change=true\n", prefix,
						request.name, plan.name, reader.name, readMilliseconds(p90))
				}
				series++
			}
		}
	}
	if series != 16 {
		t.Fatalf("read %d listing series, want 16", series)
	}
}
