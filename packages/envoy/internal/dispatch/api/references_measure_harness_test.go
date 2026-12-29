package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	refsMeasureInputEnv       = "DISPATCH_REFS_MEASURE"
	refsMeasureRoute          = "/api/v1/issues/{key}/references"
	refsMeasureDefaultReads   = 10
	refsMeasureDefaultRaised  = 5 * time.Minute
	refsMeasureWriteProbe     = `delete from issues where false`
	refsMeasureFirstPerson    = "people.first_email"
	refsMeasureFirstPersonSQL = `select email from people order by email limit 1`
	refsMeasureFastEnough     = 300.0
)

//nolint:paralleltest // it installs the measured database's block schema as this process's (schemanodes.InstallFromStore), its name cache is the process's, and it times reads that nothing else in the process runs beside.
func TestReferencesMeasureWholeRead(t *testing.T) {
	path := os.Getenv(refsMeasureInputEnv)
	if path == "" {
		t.Skip(refsMeasureInputEnv + " names no measurement input; CI leaves it unset")
	}
	input := readRefsMeasureInput(t, path)
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Fatalf("%s names an input, and %s names no database to read", refsMeasureInputEnv, benchtime.DatabaseURLEnv)
	}
	run := refsMeasureRun{
		Test: t.Name(), Head: refsMeasureCheckout(t), Started: time.Now(),
		GoVersion: runtime.Version(), GOMAXPROCS: runtime.GOMAXPROCS(0), Input: input,
	}
	config, err := store.PoolConfig(databaseURL)
	if err != nil {
		t.Fatalf("read %s: %v", benchtime.DatabaseURLEnv, err)
	}
	harness := openRefsMeasureHarness(t, config, refsMeasureOptions{
		installSchema: true,
		origins:       text.ServerOrigins(input.Origins.Server, input.Origins.Served, input.Origins.Former),
		buildCommit:   input.BuildCommit,
		variants:      input.Variants,
		listForm:      input.Emulate.ListFormScopes,
		nameCache:     input.Emulate.NameCache,
	})
	run.Census = harness.census(t)
	readers := harness.readers(t, input.Readers)
	for _, reader := range readers {
		run.Readers = append(run.Readers, reader.record())
	}
	harness.run(t, input, readers, run)
}

type refsMeasureInput struct {
	Keys        []string                 `json:"keys"`
	Readers     []refsMeasureReaderInput `json:"readers"`
	Reads       int                      `json:"reads"`
	RaisedBound string                   `json:"raised_bound"`
	Origins     refsMeasureOrigins       `json:"origins"`
	BuildCommit string                   `json:"build_commit"`
	Variants    []refsMeasureVariant     `json:"variants"`
	Emulate     refsMeasureEmulate       `json:"emulate"`
	Out         string                   `json:"out"`
}

type refsMeasureEmulate struct {
	ListFormScopes bool `json:"list_form_scopes"`
	NameCache      bool `json:"name_cache"`
}

type refsMeasureReaderInput struct {
	Name      string    `json:"name"`
	Caller    string    `json:"caller"`
	Owner     string    `json:"owner,omitempty"`
	OwnerFrom string    `json:"owner_from,omitempty"`
	Scopes    *[]string `json:"scopes,omitempty"`
	Projects  *[]string `json:"projects,omitempty"`
}

type refsMeasureOrigins struct {
	Server string   `json:"server"`
	Served []string `json:"served"`
	Former []string `json:"former"`
}

func readRefsMeasureInput(t *testing.T, path string) refsMeasureInput {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (%s): %v", refsMeasureInputEnv, path, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var input refsMeasureInput
	if err := decoder.Decode(&input); err != nil {
		t.Fatalf("decode %s (%s): %v", refsMeasureInputEnv, path, err)
	}
	input.Reads = cmp.Or(input.Reads, refsMeasureDefaultReads)
	keys := slices.Compact(slices.Sorted(slices.Values(input.Keys)))
	switch {
	case len(input.Keys) == 0 || slices.Contains(input.Keys, ""):
		t.Fatalf("%s names no keys, or an empty one", path)
	case len(keys) != len(input.Keys):
		t.Fatalf("%s names a key twice", path)
	case len(input.Readers) == 0:
		t.Fatalf("%s names no readers", path)
	case input.Reads < 1:
		t.Fatalf("%s asks for %d warm reads of each key and reader; want at least 1", path, input.Reads)
	case input.Out == "":
		t.Fatalf("%s names no out prefix, and each run's raw output is kept", path)
	}
	return input
}

func (input refsMeasureInput) raisedBound(t *testing.T) time.Duration {
	t.Helper()
	if input.RaisedBound == "" {
		return refsMeasureDefaultRaised
	}
	bound, err := time.ParseDuration(input.RaisedBound)
	if err != nil || bound <= referencesClosureBound {
		t.Fatalf("raised_bound %q: want a Go duration above today's %s", input.RaisedBound, referencesClosureBound)
	}
	return bound
}

func refsMeasureCheckout(t *testing.T) string {
	t.Helper()
	directory, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the test's directory: %v", err)
	}
	git := func(args ...string) string {
		command := exec.Command("git", append([]string{"--no-optional-locks"}, args...)...)
		command.Dir = directory
		command.Env = slices.DeleteFunc(os.Environ(), func(variable string) bool { return strings.HasPrefix(variable, "GIT_") })
		output, err := command.Output()
		if err != nil {
			t.Fatalf("git %s in %s: %v; the harness measures only a committed checkout, so each reading names the code that made it",
				strings.Join(args, " "), directory, err)
		}
		return strings.TrimSpace(string(output))
	}
	if changed := git("status", "--porcelain", "--untracked-files=all"); changed != "" {
		t.Fatalf("the checkout holds changes no commit holds; commit them first, so each reading names the code that made it:\n%s", changed)
	}
	return git("rev-parse", "HEAD")
}

var refsMeasureNameCache func() (take func() (hits, misses int64), stop func())

type refsMeasureHarness struct {
	database *store.Store
	served   *server
	route    apiRoute
	recorder *refsMeasureRecorder
	variants *refsMeasureVariants
	names    func() (hits, misses int64)
}

type refsMeasureOptions struct {
	installSchema bool
	origins       text.Origins
	buildCommit   string
	variants      []refsMeasureVariant
	listForm      bool
	nameCache     bool
	rewrite       func(string) string
}

func openRefsMeasureHarness(t testing.TB, config *pgxpool.Config, options refsMeasureOptions) *refsMeasureHarness {
	t.Helper()
	ctx := context.Background()
	recorder := &refsMeasureRecorder{}
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = map[string]string{}
	}
	config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	config.ConnConfig.Tracer = recorder
	config.AfterConnect = refsMeasureReadOnlyConnect(config.AfterConnect)
	variants, err := newRefsMeasureVariants(options.variants, options.listForm)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to the measured database: %v", err)
	}
	testcleanup.Add(t, opened.Close)
	var decorators []store.Decorator
	if variants != nil {
		decorators = append(decorators, refsMeasureRewriting(variants.sql))
	}
	if options.rewrite != nil {
		decorators = append(decorators, refsMeasureRewriting(options.rewrite))
	}
	database := &store.Store{Pool: store.NewPool(opened, decorators...)}
	if err := refuseRefsMeasureWrite(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	if options.installSchema {
		if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
			t.Fatalf("install the measured database's block schema, as a server's start does: %v", err)
		}
	}
	served := &server{deps: Deps{Store: database, Origins: options.origins, BuildCommit: options.buildCommit}}
	harness := &refsMeasureHarness{database: database, served: served, recorder: recorder, variants: variants}
	if options.nameCache {
		if refsMeasureNameCache == nil {
			t.Fatal("name_cache serves names from the cache of the m0-emulation overlay of refs/heads.go, and this test binary was built without that overlay (go test -overlay)")
		}
		take, stop := refsMeasureNameCache()
		testcleanup.Add(t, stop)
		harness.names = take
	}
	for _, route := range served.routes() {
		if route.Method == http.MethodGet && route.Pattern == refsMeasureRoute {
			harness.route = route
			return harness
		}
	}
	t.Fatalf("the route table holds no GET %s", refsMeasureRoute)
	return nil
}

func refsMeasureReadOnlyConnect(registered func(context.Context, *pgx.Conn) error) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error {
		if registered != nil {
			if err := registered(ctx, conn); err != nil {
				return err
			}
		}
		results, err := conn.PgConn().Exec(ctx, "show default_transaction_read_only").ReadAll()
		if err != nil {
			return fmt.Errorf("read the connection's default_transaction_read_only: %w", err)
		}
		if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 || string(results[0].Rows[0][0]) != "on" {
			return errors.New("the connection's default_transaction_read_only is not on, and the harness reads through no connection that may write")
		}
		return nil
	}
}

func refuseRefsMeasureWrite(ctx context.Context, pool *store.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the write probe: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, err = tx.Exec(ctx, refsMeasureWriteProbe)
	if store.ReadSQLState(err).Is(pgerrcode.ReadOnlySQLTransaction) {
		return nil
	}
	return fmt.Errorf("%q answered %v on the harness's pool, where a pool that writes nothing answers SQLSTATE %s",
		refsMeasureWriteProbe, err, pgerrcode.ReadOnlySQLTransaction)
}

type refsMeasureCensus struct {
	PrivateProjects   int64 `json:"private_projects"`
	RestrictedMembers int64 `json:"restricted_members"`
}

func (h *refsMeasureHarness) census(t testing.TB) refsMeasureCensus {
	t.Helper()
	var census refsMeasureCensus
	if err := h.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from projects where visibility = 'private'),
		       (select count(*) from people where member_kind = $1)`, string(model.MemberRestricted),
	).Scan(&census.PrivateProjects, &census.RestrictedMembers); err != nil {
		t.Fatalf("count the private projects and the restricted members: %v", err)
	}
	return census
}

type refsMeasureReader struct {
	name, caller string
	actor        model.Actor
	held         *model.Viewer
}

type refsMeasureReaderRecord struct {
	Name     string   `json:"name"`
	Caller   string   `json:"caller"`
	Owner    string   `json:"owner,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
	Projects []string `json:"projects"`
}

func (reader refsMeasureReader) record() refsMeasureReaderRecord {
	record := refsMeasureReaderRecord{Name: reader.name, Caller: reader.caller}
	if reader.actor.Owner != nil {
		record.Owner = *reader.actor.Owner
	}
	if reader.actor.Credential != nil {
		record.Scopes, record.Projects = reader.actor.Credential.Scopes, reader.actor.Credential.Projects
	}
	return record
}

func (h *refsMeasureHarness) readers(t testing.TB, inputs []refsMeasureReaderInput) []refsMeasureReader {
	t.Helper()
	readers := make([]refsMeasureReader, 0, len(inputs))
	for _, input := range inputs {
		if slices.ContainsFunc(readers, func(other refsMeasureReader) bool { return other.name == input.Name }) {
			t.Fatalf("two readers are named %q", input.Name)
		}
		reader, err := refsMeasureReaderOf(t.Context(), h.database.Pool, input)
		if err != nil {
			t.Fatal(err)
		}
		readers = append(readers, reader)
	}
	return readers
}

func refsMeasureReaderOf(ctx context.Context, q store.Queryer, input refsMeasureReaderInput) (refsMeasureReader, error) {
	reader := refsMeasureReader{name: input.Name, caller: input.Caller}
	if input.Name == "" {
		return reader, errors.New("a reader needs a name")
	}
	tokenFields := input.Owner != "" || input.OwnerFrom != "" || input.Scopes != nil || input.Projects != nil
	switch input.Caller {
	case "shared-token":
		reader.actor = model.Actor{Credential: scopelessCredential}
	case "all-seeing":
		reader.held = model.ServerViewer
	case "token":
		if input.Scopes == nil || input.Projects == nil {
			return reader, fmt.Errorf("token reader %q names no scopes or no projects; both are the token's own, and an empty list is written []", input.Name)
		}
		owner, err := refsMeasureTokenOwner(ctx, q, input)
		if err != nil {
			return reader, err
		}
		reader.actor = model.Actor{Kind: "session", Owner: &owner, Credential: &model.Credential{Scopes: *input.Scopes, Projects: *input.Projects}}
		return reader, nil
	default:
		return reader, fmt.Errorf("reader %q: caller %q is none of shared-token, token and all-seeing", input.Name, input.Caller)
	}
	if tokenFields {
		return reader, fmt.Errorf("reader %q: owner, owner_from, scopes and projects are a token reader's alone", input.Name)
	}
	return reader, nil
}

func refsMeasureTokenOwner(ctx context.Context, q store.Queryer, input refsMeasureReaderInput) (string, error) {
	switch {
	case input.Owner != "" && input.OwnerFrom == "":
		return input.Owner, nil
	case input.Owner == "" && input.OwnerFrom == refsMeasureFirstPerson:
		var owner string
		if err := q.QueryRow(ctx, refsMeasureFirstPersonSQL).Scan(&owner); err != nil {
			return "", fmt.Errorf("read the owner of token reader %q (%s): %w", input.Name, refsMeasureFirstPersonSQL, err)
		}
		return owner, nil
	}
	return "", fmt.Errorf("token reader %q names its owner as owner or as owner_from %q, and not both", input.Name, refsMeasureFirstPerson)
}

type refsMeasureBound struct {
	name  string
	value time.Duration
}

type refsMeasureRead struct {
	Head        string                 `json:"head"`
	Key         string                 `json:"key"`
	Reader      string                 `json:"reader"`
	Bound       string                 `json:"bound"`
	BoundMS     int64                  `json:"bound_ms"`
	Sample      int                    `json:"sample"`
	Cold        bool                   `json:"cold"`
	Status      int                    `json:"status"`
	Error       string                 `json:"error,omitempty"`
	TotalMS     float64                `json:"total_ms"`
	Stages      refsMeasureStages      `json:"stages"`
	Parts       refsMeasureParts       `json:"parts"`
	Members     int                    `json:"members"`
	Links       int                    `json:"links"`
	LinkedFrom  int                    `json:"linked_from"`
	AnswerBytes int                    `json:"answer_bytes"`
	SentBytes   int                    `json:"sent_bytes"`
	Encoding    string                 `json:"content_encoding,omitempty"`
	ETag        string                 `json:"etag,omitempty"`
	Variants    map[string]int         `json:"variants,omitempty"`
	NameHits    int64                  `json:"name_hits,omitempty"`
	NameMisses  int64                  `json:"name_misses,omitempty"`
	Statements  []refsMeasureStatement `json:"statements"`

	unrewritten map[string]int
}

type refsMeasureStages struct {
	Gate    float64 `json:"gate_ms"`
	Members float64 `json:"members_ms"`
	Encode  float64 `json:"encode_ms"`
	ETag    float64 `json:"etag_ms"`
	Write   float64 `json:"write_ms"`
}

type refsMeasureAnswer struct {
	plain, sent []byte
}

type refsMeasureMarks struct {
	started, passed, members, encoded, tagged, written, ended time.Time
}

type refsMeasureTrace struct {
	gate, members, after []refsMeasureTraced
}

func (h *refsMeasureHarness) read(ctx context.Context, key string, reader refsMeasureReader, bound refsMeasureBound) (refsMeasureRead, refsMeasureAnswer) {
	h.served.referencesBound = bound.value
	read := refsMeasureRead{Key: key, Reader: reader.name, Bound: bound.name, BoundMS: h.served.referencesClosureAllowance().Milliseconds()}
	var answer refsMeasureAnswer
	pprof.Do(ctx, pprof.Labels("key", key, "reader", reader.name, "bound", bound.name), func(labeled context.Context) {
		caller := context.WithValue(labeled, admittedCallerKey{}, resolvedCaller{actor: reader.actor})
		if reader.held != nil {
			caller = withHeldViewer(caller, *reader.held)
		}
		request := httptest.NewRequestWithContext(caller, http.MethodGet, "/api/v1/issues/"+url.PathEscape(key)+"/references", nil)
		request.SetPathValue("key", key)
		request.Header.Set("Accept-Encoding", compressedEncoding)
		answered := httptest.NewRecorder()
		var marks refsMeasureMarks
		var traced refsMeasureTrace
		gate := h.served.holdToSightClass(h.route, func(w http.ResponseWriter, r *http.Request) {
			marks.passed = time.Now()
			traced.gate = h.recorder.take()
			answer.plain = h.answer(w, r, key, &read, &marks, &traced)
		})
		h.recorder.take()
		h.variants.take()
		h.takeNames()
		marks.started = time.Now()
		pprof.Do(caller, pprof.Labels("stage", "gate"), func(context.Context) { gate(answered, request) })
		marks.ended = time.Now()
		if marks.passed.IsZero() {
			traced.gate = h.recorder.take()
		} else {
			traced.after = h.recorder.take()
		}
		read.Status = answered.Code
		read.ETag = answered.Header().Get("ETag")
		read.Encoding = answered.Header().Get("Content-Encoding")
		read.SentBytes = answered.Body.Len()
		answer.sent = answered.Body.Bytes()
		read.Variants, read.unrewritten = h.variants.take()
		read.NameHits, read.NameMisses = h.takeNames()
		read.measured(marks, traced, h.variants)
	})
	return read, answer
}

func (h *refsMeasureHarness) takeNames() (hits, misses int64) {
	if h.names == nil {
		return 0, 0
	}
	return h.names()
}

func (h *refsMeasureHarness) answer(w http.ResponseWriter, r *http.Request, key string, read *refsMeasureRead, marks *refsMeasureMarks, traced *refsMeasureTrace) []byte {
	who, ok := h.served.actingReader(w, r)
	if !ok {
		return nil
	}
	var members []model.ReferenceMember
	var closure refs.References
	var err error
	pprof.Do(r.Context(), pprof.Labels("stage", "members"), func(context.Context) {
		members, closure, err = h.served.issueReferenceMembers(r.Context(), who, key, false)
	})
	marks.members = time.Now()
	traced.members = h.recorder.take()
	if err != nil {
		read.Error = err.Error()
		h.served.writeHandlerError(w, r, err)
		return nil
	}
	read.Members, read.Links, read.LinkedFrom = len(members), len(closure.Links), len(closure.LinkedFrom)
	var encoded bytes.Buffer
	pprof.Do(r.Context(), pprof.Labels("stage", "encode"), func(context.Context) {
		err = json.NewEncoder(&encoded).Encode(newIssueReferencesRead(model.IssueReferences{
			Members:    members,
			Truncated:  false,
			Links:      closure.Links,
			LinkedFrom: closure.LinkedFrom,
		}, false))
	})
	marks.encoded = time.Now()
	if err != nil {
		read.Error = err.Error()
		h.served.writeHandlerError(w, r, fmt.Errorf("encode the issue's references: %w", err))
		return nil
	}
	read.AnswerBytes = encoded.Len()
	var etag string
	pprof.Do(r.Context(), pprof.Labels("stage", "etag"), func(context.Context) {
		etag = h.served.referencesETag(encoded.Bytes(), false, false)
	})
	marks.tagged = time.Now()
	pprof.Do(r.Context(), pprof.Labels("stage", "write"), func(context.Context) {
		compressAnswers(func(writer http.ResponseWriter, request *http.Request) {
			if answerNotModified(writer, request, etag) {
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusOK)
			_, _ = writer.Write(encoded.Bytes())
		})(w, r)
	})
	marks.written = time.Now()
	return encoded.Bytes()
}

func (read *refsMeasureRead) measured(marks refsMeasureMarks, traced refsMeasureTrace, variants *refsMeasureVariants) {
	read.TotalMS = refsMeasureSpan(marks.started, marks.ended)
	read.Stages.Gate = refsMeasureSpan(marks.started, marks.passed)
	if marks.passed.IsZero() {
		read.Stages.Gate = read.TotalMS
	}
	read.Stages.Members = refsMeasureSpan(marks.passed, marks.members)
	read.Stages.Encode = refsMeasureSpan(marks.members, marks.encoded)
	read.Stages.ETag = refsMeasureSpan(marks.encoded, marks.tagged)
	read.Stages.Write = refsMeasureSpan(marks.tagged, marks.written)
	read.Statements = slices.Concat(
		refsMeasureStatementsOf("gate", traced.gate, variants),
		refsMeasureStatementsOf("members", traced.members, variants),
		refsMeasureStatementsOf("after", traced.after, variants),
	)
	read.Parts = refsMeasurePartsOf(read.Statements, read.Stages.Members)
	read.Parts.WithoutLinks = read.TotalMS - read.Parts.LinksOut - read.Parts.LinksIn
}

func (h *refsMeasureHarness) run(t *testing.T, input refsMeasureInput, readers []refsMeasureReader, run refsMeasureRun) {
	t.Helper()
	bounds := []refsMeasureBound{{name: "raised", value: input.raisedBound(t)}, {name: "today"}}
	out := openRefsMeasureOut(t, input.Out)
	ctx := t.Context()
	for _, key := range input.Keys {
		cold, _ := h.read(ctx, key, readers[0], bounds[0])
		cold.Cold = true
		if err := out.keep(run.Head, cold); err != nil {
			t.Fatal(err)
		}
		for _, reader := range readers {
			for _, bound := range bounds {
				for sample := range input.Reads {
					read, _ := h.read(ctx, key, reader, bound)
					read.Sample = sample + 1
					if err := out.keep(run.Head, read); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
	run.Ended = time.Now()
	run.Unfired = h.variants.unfired()
	out.finish(run)
	if len(run.Unfired) > 0 {
		t.Errorf("variants %v matched no statement any read sent, so these readings are of today's text", run.Unfired)
	}
}
