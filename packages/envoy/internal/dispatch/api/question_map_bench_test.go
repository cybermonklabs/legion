package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/pooltest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/wiretest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The production shape the benchmark reads: a spec of 45,793 bytes, and 152 comments that write a
// `#` candidate, half a block id (`#q2`) and half a pull-request number (`#6224`). That spec holds
// no question block, so the shape adds a second spec of the same size with the three of
// productionQuestionBlocks.
const (
	productionSpecBytes  = 45_793
	productionCandidates = 152
)

// productionQuestionBlocks are the question blocks of the shape's second spec, as settlement
// stores each once it has opened its ask: open asks carry no stored state attribute.
var productionQuestionBlocks = []struct{ id, text string }{
	{"q1", ":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n:::\n"},
	{"q2", ":::ask{#q2 urgency=\"med\" multiple=\"false\"}\nWho holds the rollout?\n:::\n"},
	{"q3", ":::ask{#q3 urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n:::\n"},
}

// BenchmarkQuestionMapRead measures one GET /api/v1/references/questions on the production
// shape, served by the registered handlers against the local Postgres
// (DISPATCH_TEST_DATABASE_URL): the map of the spec with no question block, the map of the spec
// with three settled question blocks, and the map of a comment on that spec, read in turn for each
// of the 152 comments, as a page reads one for each text it draws. Beside ns/op it reports
// statements/op, result_bytes/op (from wiretest.SentStatements) and parses/op (from refs' parse
// counter), counted on a traced pool over SentStore with the caller's identity resolved on an
// untraced one. The access log writes to io.Discard, so its line is not the time measured.
func BenchmarkQuestionMapRead(b *testing.B) {
	logtest.SetDefault(b, slog.NewTextHandler(io.Discard, nil))
	database := storetest.Open(b)
	sent := &wiretest.SentStatements{}
	recorded := wiretest.SentStore(b, database, sent)
	counter := &roundTrips{}
	traced := &store.Store{Pool: pooltest.Traced(b, recorded.Pool, counter, nil)}
	handler, _, _ := newTestServer(b, testServerOptions{store: traced, identity: headerIdentity(database)})
	if response := dispatchRequest(b, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "SHAPE", "name": "The production shape",
	}, "alice"); response.Code != http.StatusCreated {
		b.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	noBlocks := createShapeIssue(b, handler, "A spec with no question block", productionSpec(0))
	threeBlocks := createShapeIssue(b, handler, "A spec with three question blocks", productionSpec(len(productionQuestionBlocks)))
	comments := make([]string, productionCandidates)
	for index := range comments {
		body := fmt.Sprintf("Comment %d settles #q2 first.", index)
		if index%2 == 1 {
			body = fmt.Sprintf("Comment %d waits on #6224.", index)
		}
		created := dispatchRequest(b, handler, http.MethodPost, "/api/v1/issues/"+threeBlocks.Key+"/comments",
			map[string]any{"body": body}, "alice")
		if created.Code != http.StatusCreated {
			b.Fatalf("write comment %d: status=%d body=%s", index, created.Code, created.Body.String())
		}
		comments[index] = decodeBody[struct {
			ID string `json:"id"`
		}](b, created).ID
	}
	awaitProductionShape(b, database, noBlocks.PrimaryArtifactID, 0)
	awaitProductionShape(b, database, threeBlocks.PrimaryArtifactID, len(productionQuestionBlocks))

	questionMap := func(b *testing.B, kind, id string) *httptest.ResponseRecorder {
		b.Helper()
		ctx := context.WithValue(context.Background(), countedRead{}, true)
		request := httptest.NewRequestWithContext(ctx, http.MethodGet,
			"/api/v1/references/questions?kind="+url.QueryEscape(kind)+"&id="+url.QueryEscape(id), nil)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			b.Fatalf("read the question map of %s %s: status=%d body=%s", kind, id, response.Code, response.Body.String())
		}
		return response
	}
	threeIDs := []string{"q1", "q2", "q3"}
	for _, read := range []struct {
		name, kind string
		ids        []string
		blocks     []string
	}{
		{"document/no-blocks", "artifact", []string{noBlocks.PrimaryArtifactID}, []string{}},
		{"document/three-blocks", "artifact", []string{threeBlocks.PrimaryArtifactID}, threeIDs},
		{"comment", "comment", comments, threeIDs},
	} {
		b.Run(read.name, func(b *testing.B) {
			// One read before the loop holds the shape to its answer, so a map whose blocks never
			// settled is not what the loop times.
			answer := decodeBody[struct {
				Questions []struct {
					BlockID string `json:"block_id"`
				} `json:"questions"`
			}](b, questionMap(b, read.kind, read.ids[0]))
			blocks := []string{}
			for _, question := range answer.Questions {
				blocks = append(blocks, question.BlockID)
			}
			if !slices.Equal(blocks, read.blocks) {
				b.Fatalf("the question map of %s %s holds the blocks %v, want %v", read.kind, read.ids[0], blocks, read.blocks)
			}
			counter.take()
			beforeSent := len(sent.Statements())
			beforeParses := refs.DefaultQuestionBlocksCache().BlockParses()
			reads := 0
			for b.Loop() {
				questionMap(b, read.kind, read.ids[reads%len(read.ids)])
				reads++
			}
			tracedSQL := counter.take()
			if blind := sent.Blind(); len(blind) != 0 {
				b.Fatalf("the recorder could not read %q", blind)
			}
			statements := len(tracedSQL)
			if statements == 0 {
				b.Fatalf("UNKNOWN: %d reads of the question map of %s counted no statement, so the count read nothing", reads, read.kind)
			}
			bySQL := map[string][]int{}
			for _, stmt := range sent.Statements()[beforeSent:] {
				bySQL[stmt.SQL] = append(bySQL[stmt.SQL], stmt.ResultBytes)
			}
			totalResultBytes := 0
			for _, sql := range tracedSQL {
				if sizes := bySQL[sql]; len(sizes) > 0 {
					totalResultBytes += sizes[0]
					bySQL[sql] = sizes[1:]
				}
			}
			parses := refs.DefaultQuestionBlocksCache().BlockParses() - beforeParses
			b.ReportMetric(float64(statements)/float64(b.N), "statements/op")
			b.ReportMetric(float64(totalResultBytes)/float64(b.N), "result_bytes/op")
			b.ReportMetric(float64(parses)/float64(b.N), "parses/op")
		})
	}
}

// createShapeIssue creates an issue of project SHAPE with spec as its spec. The two specs of the
// shape share their prose, so each create is forced past the near-copy gate.
func createShapeIssue(b *testing.B, handler http.Handler, title, spec string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	b.Helper()
	created := dispatchRequest(b, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "SHAPE", "title": title, "spec": spec, "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		b.Fatalf("create the issue %q: status=%d body=%s", title, created.Code, created.Body.String())
	}
	return decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](b, created)
}

func productionSpec(blocks int) string {
	var spec strings.Builder
	spec.WriteString("# The rollout plan\n\n")
	written := 0
	for paragraph := 0; spec.Len() < productionSpecBytes-1_000; paragraph++ {
		if paragraph%75 == 74 && written < blocks {
			spec.WriteString(productionQuestionBlocks[written].text + "\n")
			written++
			continue
		}
		fmt.Fprintf(&spec, "Paragraph %d of the plan says which region moves first, who holds the rollout, and what the team checks before each step moves on to the next one.\n\n", paragraph)
	}
	for ; written < blocks; written++ {
		spec.WriteString(productionQuestionBlocks[written].text + "\n")
	}
	fill := productionSpecBytes - spec.Len() - len("\n")
	spec.WriteString(strings.Repeat("x", fill) + "\n")
	return spec.String()
}

func awaitProductionShape(b *testing.B, database *store.Store, document string, asks int) {
	b.Helper()
	ctx := context.Background()
	testwait.Until(b, fmt.Sprintf("spec %s to owe no settlement and hold %d asks", document, asks), func() (string, bool) {
		var pending, settled int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from doc_settlements_pending where artifact_id = $1::uuid),
			       (select count(*) from asks where block_artifact_id = $1::uuid)
		`, document).Scan(&pending, &settled); err != nil {
			b.Fatalf("read the settlement of spec %s: %v", document, err)
		}
		return fmt.Sprintf("%d settlements pending, %d asks", pending, settled), pending == 0 && settled == asks
	})
	var stored int
	if err := database.Pool.QueryRow(ctx, `
		select octet_length(markdown) from artifact_versions
		where artifact_id = $1::uuid and markdown is not null order by number desc limit 1
	`, document).Scan(&stored); err != nil {
		b.Fatalf("read the latest version of spec %s: %v", document, err)
	}
	if stored != productionSpecBytes {
		b.Fatalf("the latest version of spec %s is %d bytes, want the production shape's %d", document, stored, productionSpecBytes)
	}
}
