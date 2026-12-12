package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var fixtureResultPaths = []string{"/api/v1/results/_test/import", "/api/v2/_test/results/import"}
var fixtureCompletePaths = []string{"/api/v1/fixtures/_test/complete", "/api/v2/_test/fixtures/complete"}

// Both checks are present before result import: c1 belongs to CI; c2 accepts historical results.
func fixtureVerification(t *testing.T, handler http.Handler, issue string) fixtureImportInput {
	t.Helper()
	markdown := storedSource(t, handler, "# Verification\n\n"+ciCheckBlock("c1", ciCheckKept)+"\n"+
		ciCheckBlock("c2", ciCheckOrdinary+` subject="production" program="fixture-program"`))
	input := fixtureArtifact(issue, "doc", "verification.md", "verification-md",
		unselectedText(1, 20, importTime(2, 0), fixtureAlice),
		selectedText(3, markdown, importTime(3, 0), fixtureBob))
	requireImported(t, handler, input)
	return input
}

func fixtureResultBody(t *testing.T, database *store.Store, issue, artifact, block string) fixtureResultInput {
	t.Helper()
	indexed, err := indexedCheckBlock(t.Context(), database.Pool, checkBlockRef{ArtifactID: artifact, BlockID: block}, block)
	if err != nil {
		t.Fatalf("read the imported check: %v", err)
	}
	source, target := uuid.NewString(), uuid.NewString()
	observed := "The historical run recorded two failures."
	negative := "The deliberately broken run failed."
	return fixtureResultInput{
		IssueKey: issue, CheckIssueKey: issue, CheckArtifactID: artifact, CheckBlockID: block,
		SourceID: source, ID: target, SourceObserved: &observed, SourceSHA256: fixtureDigest([]byte(observed)),
		SourceNegativeControl: &negative, SourceNegativeControlSHA256: fixtureDigest([]byte(negative)),
		Surface: "historical pod", Run: "go test ./internal/check", Verdict: "fail", CommitSHA: strings.Repeat("a", 40),
		Failed: 2, Skipped: 1, Excluded: 1, Role: "tester", Screenshots: []string{"dispatch://SRC-9/old-shot"},
		Session: "historical-session", Actor: model.Actor{Kind: "session", ID: "historical-session"},
		CreatedAt: importTime(4, 0), CheckVersion: indexed.Version, CheckSHA256: indexed.SHA256,
		IDs: []fixtureImportIdentity{{Kind: "result", Source: source, Target: target}},
	}
}

func requireFixtureResult(t *testing.T, handler http.Handler, path string, input fixtureResultInput) fixtureResultReceipt {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("import a result at %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return decodeBody[fixtureResultReceipt](t, response)
}

func fixtureResultState(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	state := issueCreateRowCounts(t, database)
	for _, table := range []string{"check_results", "check_result_retractions", "artifact_versions", "request_keys"} {
		var count int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		state[table] = count
	}
	return state
}

func requireFixtureResultRefusal(t *testing.T, handler http.Handler, database *store.Store, path string, input any, status int, code apicode.Code) {
	t.Helper()
	before := fixtureResultState(t, database)
	response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	requireRefused(t, response, status, code.Name())
	if after := fixtureResultState(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused result changed facts from %v to %v", before, after)
	}
}

func forceFixtureSettlement(t *testing.T, database *store.Store, documents *docs.Service, issue, artifact string) {
	t.Helper()
	seedExec(t, database, "an explicit settlement pass over the imported checks", `
		insert into doc_settlements_pending (artifact_id) values ($1::uuid)
		on conflict (artifact_id) do update set marked_at = now()
	`, artifact)
	settleIssue(t, documents, issue)
	var pending bool
	if err := database.Pool.QueryRow(t.Context(), `select exists(select 1 from doc_settlements_pending where artifact_id = $1::uuid)`, artifact).Scan(&pending); err != nil || pending {
		t.Fatalf("forced settlement remains pending=%t (%v), want the pass completed", pending, err)
	}
}

// Control: omit the explicit created_at insert, mint the result id, skip any source digest or map
// derivation, publish an event, or let the import/settlement add a version.
func TestFixtureResultImportPreservesHistoricalRowsWithoutVersions(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureResultPaths {
		for _, retract := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s retracted=%t", path, retract), func(t *testing.T) {
				handler, database, deps := newTestServer(t, testServerOptions{testHooks: true, documentTestHooks: true, settle: time.Hour})
				documents := deps.Docs.(*docs.Service)
				issue := createArtifactIssue(t, handler)
				document := fixtureVerification(t, handler, issue.Key)
				input := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")
				// Exercise owner resolution, as well as the explicit owner exercised by refusals.
				input.CheckIssueKey = ""
				mapped, copied, outside := uuid.NewString(), uuid.NewString(), uuid.NewString()
				observed := "See dispatch://result/" + mapped + " and dispatch://" + issue.Key + "/comment/" + outside + ".\r\nTwo failures.\rRun complete."
				negative := "Break dispatch://result/" + mapped + ".\r\nThe run failed.\rAs expected."
				input.SourceObserved, input.SourceSHA256 = &observed, fixtureDigest([]byte(observed))
				input.SourceNegativeControl, input.SourceNegativeControlSHA256 = &negative, fixtureDigest([]byte(negative))
				input.IDs = append(input.IDs, fixtureImportIdentity{Kind: "result", Source: mapped, Target: copied})
				input.Surface, input.Run = "historical\r\npod\rreport", "go test\r\n./internal/check\r-v"
				if retract {
					reason := " \r\nWrong environment; see dispatch://result/" + mapped + ".\r\nRepeat required.\rUse the right pod. \r\n"
					input.Retraction = &fixtureResultRetraction{
						SourceReason: &reason, SourceSHA256: fixtureDigest([]byte(reason)), Actor: fixtureBob,
						Session: "historical-review", CreatedAt: importTime(5, 0),
					}
				}
				settleIssue(t, documents, issue.Key)
				before := documentVersions(t, handler, document.Artifact.ID)
				state := fixtureResultState(t, database)
				published, unsubscribe := deps.Events.Subscribe()
				defer unsubscribe()
				receipt := requireFixtureResult(t, handler, path, input)
				got := receipt.Result
				wantObserved := "See dispatch://result/" + copied + " and dispatch://" + issue.Key + "/comment/" + outside + ".\nTwo failures.\nRun complete."
				if receipt.SourceID != input.SourceID || receipt.ID != input.ID || got.ID != input.ID ||
					!slices.Equal(receipt.Created, []string{input.ID}) || !slices.Equal(receipt.AllocatedNotCreated, []string{copied}) ||
					receipt.SourceSHA256 != input.SourceSHA256 || receipt.StoredSHA256 != fixtureDigest([]byte(wantObserved)) ||
					receipt.SourceSHA256 == receipt.StoredSHA256 || len(receipt.Unresolved) != 1 || receipt.Unresolved[0].Source != outside ||
					len(receipt.Protected) != 0 {
					t.Fatalf("result receipt = %+v, want mapped identities, separate digests and one unmapped comment", receipt)
				}
				if got.IssueKey != issue.Key || got.CheckIssueKey != issue.Key || got.CheckArtifactID != document.Artifact.ID || got.CheckBlockID != "c2" ||
					got.CheckVersion != input.CheckVersion || got.CheckSHA256 != input.CheckSHA256 || got.Role != input.Role ||
					got.Surface != "historical\npod\nreport" || got.Run != "go test\n./internal/check\n-v" || got.Observed != wantObserved || got.CommitSHA != input.CommitSHA ||
					got.NegativeControl != "Break dispatch://result/"+copied+".\nThe run failed.\nAs expected." || got.Verdict != input.Verdict ||
					got.Failed != input.Failed || got.Skipped != input.Skipped || got.Excluded != input.Excluded ||
					!slices.Equal(got.Screenshots, input.Screenshots) || got.Session != input.Session || !got.Actor.SameAs(input.Actor) ||
					!got.CreatedAt.Equal(input.CreatedAt) || got.EventSeq == nil {
					t.Fatalf("stored result = %+v, want the source's row with target references", got)
				}
				stored, err := scanCheckResult(database.Pool.QueryRow(t.Context(), `select `+checkResultColumns+` from check_results where id = $1::uuid`, input.ID))
				if err != nil || stored.ID != got.ID || stored.Observed != got.Observed || !stored.CreatedAt.Equal(input.CreatedAt) ||
					stored.Session != input.Session || !stored.Actor.SameAs(input.Actor) {
					t.Fatalf("database result = %+v (%v), want the historical row from the receipt", stored, err)
				}
				var subject, program string
				if err := database.Pool.QueryRow(t.Context(), `select check_subject, check_program from check_results where id = $1::uuid`, input.ID).Scan(&subject, &program); err != nil ||
					subject != "production" || program != "fixture-program" {
					t.Fatalf("check snapshot = %q %q (%v), want the target block's subject and program", subject, program, err)
				}
				wantRetractions, wantEvents := int64(0), int64(1)
				if retract {
					wantRetractions, wantEvents = 1, 2
					var reason, session string
					var actor []byte
					var at time.Time
					if err := database.Pool.QueryRow(t.Context(), `select reason, session, actor, created_at from check_result_retractions where result_id = $1::uuid`, input.ID).Scan(&reason, &session, &actor, &at); err != nil {
						t.Fatal(err)
					}
					var by model.Actor
					if err := json.Unmarshal(actor, &by); err != nil {
						t.Fatal(err)
					}
					if got.Retracted == nil || reason != "Wrong environment; see dispatch://result/"+copied+".\nRepeat required.\nUse the right pod." || got.Retracted.Reason != reason ||
						session != input.Retraction.Session || !at.Equal(input.Retraction.CreatedAt) || !got.Retracted.CreatedAt.Equal(at) || !by.SameAs(input.Retraction.Actor) {
						t.Fatalf("retraction = %+v, row %q %q %s %+v, want source metadata and rewritten reason", got.Retracted, reason, session, at, by)
					}
				} else if got.Retracted != nil {
					t.Fatalf("unretracted fixture returned %+v", got.Retracted)
				}
				after := fixtureResultState(t, database)
				if after["check_results"] != state["check_results"]+1 || after["check_result_retractions"] != state["check_result_retractions"]+wantRetractions ||
					after["events"] != state["events"]+wantEvents || after["graph_nodes"] != state["graph_nodes"] || after["graph_tuples"] != state["graph_tuples"] {
					t.Fatalf("historical result moved counts from %v to %v, want only result rows and their events", state, after)
				}
				if importIssueEvents(t, database, issue.Key, "result.recorded") != 1 || importIssueEvents(t, database, issue.Key, "result.retracted") != int(wantRetractions) || len(published) != 0 {
					t.Fatalf("wrong result events or %d published events; want recorded history without publication", len(published))
				}
				var total, alreadyPublished int64
				if err := database.Pool.QueryRow(t.Context(), `
					select count(*), count(*) filter (where published_at is not null)
					from events where payload->>'result_id' = $1
				`, input.ID).Scan(&total, &alreadyPublished); err != nil {
					t.Fatalf("read imported result event publication: %v", err)
				}
				if total != wantEvents || alreadyPublished != total {
					t.Fatalf("imported result has %d events, %d already published; want all %d excluded from the outbox", total, alreadyPublished, wantEvents)
				}
				if current := documentVersions(t, handler, document.Artifact.ID); !reflect.DeepEqual(current, before) {
					t.Fatalf("result import changed versions from %+v to %+v", before, current)
				}
				forceFixtureSettlement(t, database, documents, issue.Key, document.Artifact.ID)
				if current := documentVersions(t, handler, document.Artifact.ID); !reflect.DeepEqual(current, before) {
					t.Fatalf("forced settlement changed versions from %+v to %+v", before, current)
				}
				if invalid := importIssueEvents(t, database, issue.Key, "block.invalid"); invalid != 0 {
					t.Fatalf("settlement wrote %d block.invalid events, want none", invalid)
				}
				read := checkOf(t, readResults(t, handler, issue.Key), "c2")
				if len(read.Results) != 1 || read.Results[0].ID != input.ID || read.Results[0].Observed != wantObserved ||
					(read.Results[0].Retracted != nil) != retract {
					t.Fatalf("consumer results = %+v, want the imported historical result and retraction", read.Results)
				}
			})
		}
	}
}

// Control: normalize before digest verification, so the normalized digest is accepted in place
// of the raw source digest, or leave any result or retraction text with carriage returns.
func TestFixtureResultImportVerifiesRawTextBeforeNormalizingLineFeeds(t *testing.T) {
	t.Parallel()
	source, target := uuid.NewString(), uuid.NewString()
	raw := "First line.\r\nSecond line.\rThird line."
	normalized := "First line.\nSecond line.\nThird line."
	reason := " \r\nWrong environment.\rRepeat required. \r\n"
	input := fixtureResultInput{
		IssueKey: "COPY-1", CheckArtifactID: uuid.NewString(), CheckBlockID: "c2",
		ID: target, SourceID: source, SourceObserved: &raw, SourceSHA256: fixtureDigest([]byte(raw)),
		SourceNegativeControl: &raw, SourceNegativeControlSHA256: fixtureDigest([]byte(raw)),
		Surface: raw, Run: raw, Actor: fixtureAlice, CreatedAt: importTime(4, 0),
		CheckVersion: 1, CheckSHA256: strings.Repeat("a", 64),
		Retraction: &fixtureResultRetraction{
			SourceReason: &reason, SourceSHA256: fixtureDigest([]byte(reason)),
			Actor: fixtureBob, CreatedAt: importTime(5, 0),
		},
		IDs: []fixtureImportIdentity{{Kind: "result", Source: source, Target: target}},
	}
	written, err := input.request(text.Origins{})
	if err != nil {
		t.Fatalf("import verified raw text: %v", err)
	}
	if written.Result.Observed != normalized || written.Result.NegativeControl != normalized ||
		written.Result.Surface != normalized || written.Result.Run != normalized ||
		written.Retraction == nil || written.Retraction.Reason != "Wrong environment.\nRepeat required." {
		t.Fatalf("normalized fixture = %+v, retraction = %+v", written.Result, written.Retraction)
	}
	for _, field := range []string{"observed", "negative_control", "retraction"} {
		t.Run(field, func(t *testing.T) {
			invalid := input
			switch field {
			case "observed":
				invalid.SourceSHA256 = fixtureDigest([]byte(normalized))
			case "negative_control":
				invalid.SourceNegativeControlSHA256 = fixtureDigest([]byte(normalized))
			case "retraction":
				row := *input.Retraction
				row.SourceSHA256 = fixtureDigest([]byte(" \nWrong environment.\nRepeat required. \n"))
				invalid.Retraction = &row
			}
			if _, err := invalid.request(text.Origins{}); err == nil {
				t.Fatalf("accepted a %s digest over normalized bytes instead of the raw source", field)
			}
		})
	}
}

type fixtureResultUnlockedRead struct {
	docs.API
	t        *testing.T
	database *store.Store
	issue    string
	read     bool
}

func (d *fixtureResultUnlockedRead) Text(ctx context.Context, artifactID string) (string, error) {
	d.read = true
	if holder := readIssueOwnerLockHolder(d.t, d.database, d.issue); holder != nil {
		d.t.Fatalf("fixture result reads the live check while its issue owner lock is held by %s", holder)
	}
	return d.API.Text(ctx, artifactID)
}

// Control: move checkBlockAttributes back under lockIssueOwners in writeFixtureResult.
func TestFixtureResultImportReadsLiveCheckBeforeTakingOwnerLocks(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{
		testHooks: true, documentTestHooks: true, settle: time.Hour,
	})
	issue := createArtifactIssue(t, handler)
	document := fixtureVerification(t, handler, issue.Key)
	input := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")
	fixture, err := input.request(deps.Origins)
	if err != nil {
		t.Fatal(err)
	}
	reads := &fixtureResultUnlockedRead{API: deps.Docs, t: t, database: database, issue: issue.Key}
	deps.Docs = reads
	s := &server{deps: deps}
	if err := s.writeFixtureResult(t.Context(), &fixture); err != nil {
		t.Fatalf("import a result while observing its live check read: %v", err)
	}
	if !reads.read {
		t.Fatal("fixture result import did not read the live check")
	}
}

// Control: remove refuseCheckProvedByCI from writeFixtureResult; the row/event then commits and a
// forced settlement removes ci_check, writes block.invalid and adds a version.
func TestFixtureResultImportRefusesCIProvedChecksWithoutWrites(t *testing.T) {
	t.Parallel()
	handler, database, documents := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	document := fixtureVerification(t, handler, issue.Key)
	before := documentVersions(t, handler, document.Artifact.ID)
	for _, path := range fixtureResultPaths {
		input := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c1")
		requireFixtureResultRefusal(t, handler, database, path, input, http.StatusConflict, apicode.CheckProvedByCI)
		// CI refusal wins over the ordinary result fields, just as it does on the normal writer.
		input.Verdict = "invalid"
		requireFixtureResultRefusal(t, handler, database, path, input, http.StatusConflict, apicode.CheckProvedByCI)
	}
	forceFixtureSettlement(t, database, documents, issue.Key, document.Artifact.ID)
	if after := documentVersions(t, handler, document.Artifact.ID); !reflect.DeepEqual(after, before) || importIssueEvents(t, database, issue.Key, "block.invalid") != 0 {
		t.Fatalf("refused CI imports changed versions from %+v to %+v or invalidated a block", before, after)
	}
}

// Control: drop any metadata, digest, collision, indexed check or ordinary input refusal.
func TestFixtureResultImportRefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	document := fixtureVerification(t, handler, issue.Key)
	for _, path := range fixtureResultPaths {
		for _, row := range []struct {
			name   string
			change func(*fixtureResultInput)
			code   apicode.Code
		}{
			{"digest", func(b *fixtureResultInput) { b.SourceSHA256 = strings.Repeat("0", 64) }, apicode.ArtifactInput},
			{"negative digest", func(b *fixtureResultInput) { b.SourceNegativeControlSHA256 = strings.Repeat("0", 64) }, apicode.ArtifactInput},
			{"missing source", func(b *fixtureResultInput) { b.SourceObserved = nil }, apicode.ArtifactInput},
			{"missing negative source", func(b *fixtureResultInput) { b.SourceNegativeControl = nil }, apicode.ArtifactInput},
			{"unknown check", func(b *fixtureResultInput) { b.CheckBlockID = "missing" }, apicode.UnknownCheck},
			{"unknown document", func(b *fixtureResultInput) { b.CheckArtifactID = uuid.NewString() }, apicode.UnknownCheck},
			{"wrong check owner", func(b *fixtureResultInput) { b.CheckArtifactID = issue.PrimaryArtifactID }, apicode.UnknownCheck},
			{"verdict", func(b *fixtureResultInput) { b.Verdict = "invalid" }, apicode.ResultInput},
			{"negative failed", func(b *fixtureResultInput) { b.Failed = -1 }, apicode.ResultInput},
			{"negative skipped", func(b *fixtureResultInput) { b.Skipped = -1 }, apicode.ResultInput},
			{"negative excluded", func(b *fixtureResultInput) { b.Excluded = -1 }, apicode.ResultInput},
			{"integer overflow", func(b *fixtureResultInput) { b.Failed = int(maxIntegerColumn) + 1 }, apicode.ResultInput},
			{"pass counts failures", func(b *fixtureResultInput) { b.Verdict = "pass" }, apicode.ResultContradicts},
			{"commit", func(b *fixtureResultInput) { b.CommitSHA = "bad" }, apicode.ResultInput},
			{"role", func(b *fixtureResultInput) { b.Role = "bad role" }, apicode.ResultInput},
			{"controller", func(b *fixtureResultInput) { b.Role = "controller" }, apicode.ResultInput},
			{"role starts with digit", func(b *fixtureResultInput) { b.Role = "9x" }, apicode.ResultInput},
			{"role is hyphen", func(b *fixtureResultInput) { b.Role = "-" }, apicode.ResultInput},
			{"id", func(b *fixtureResultInput) { b.ID = "bad" }, apicode.ArtifactInput},
			{"source id", func(b *fixtureResultInput) { b.SourceID = "bad" }, apicode.ArtifactInput},
			{"actor", func(b *fixtureResultInput) { b.Actor.ID = "" }, apicode.ArtifactInput},
			{"actor kind", func(b *fixtureResultInput) { b.Actor.Kind = "unknown" }, apicode.ArtifactInput},
			{"time", func(b *fixtureResultInput) { b.CreatedAt = time.Time{} }, apicode.ArtifactInput},
			{"submicrosecond time", func(b *fixtureResultInput) { b.CreatedAt = b.CreatedAt.Add(time.Nanosecond) }, apicode.ArtifactInput},
			{"check version", func(b *fixtureResultInput) { b.CheckVersion = 0 }, apicode.ArtifactInput},
			{"check digest", func(b *fixtureResultInput) { b.CheckSHA256 = "bad" }, apicode.ArtifactInput},
			{"map missing", func(b *fixtureResultInput) { b.IDs = nil }, apicode.ArtifactInput},
			{"map mismatch", func(b *fixtureResultInput) { b.IDs[0].Target = uuid.NewString() }, apicode.ArtifactInput},
			{"map repeated source", func(b *fixtureResultInput) { b.IDs = append(b.IDs, b.IDs[0]) }, apicode.ArtifactInput},
			{"map repeated target", func(b *fixtureResultInput) {
				b.IDs = append(b.IDs, fixtureImportIdentity{Kind: "comment", Source: uuid.NewString(), Target: b.ID})
			}, apicode.ArtifactInput},
			{"map kind", func(b *fixtureResultInput) {
				b.IDs = append(b.IDs, fixtureImportIdentity{Kind: "unknown", Source: uuid.NewString(), Target: uuid.NewString()})
			}, apicode.ArtifactInput},
		} {
			t.Run(path+"/"+row.name, func(t *testing.T) {
				input := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")
				row.change(&input)
				requireFixtureResultRefusal(t, handler, database, path, input, http.StatusBadRequest, row.code)
			})
		}
		input := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")
		requireFixtureResult(t, handler, path, input)
		requireFixtureResultRefusal(t, handler, database, path, input, http.StatusBadRequest, apicode.ArtifactInput)
		encoded, err := json.Marshal(fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2"))
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(encoded, &body); err != nil {
			t.Fatal(err)
		}
		body["observed"] = "caller-derived target text"
		requireFixtureResultRefusal(t, handler, database, path, body, http.StatusBadRequest, apicode.InvalidJSON)
	}
}

// Control: skip a retraction's digest/metadata check or commit the result before its retraction.
func TestFixtureResultImportRetractionRefusalsAreAtomic(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	document := fixtureVerification(t, handler, issue.Key)
	for _, change := range []struct {
		name string
		edit func(*fixtureResultRetraction)
	}{
		{"wrong digest", func(r *fixtureResultRetraction) { r.SourceSHA256 = strings.Repeat("0", 64) }},
		{"missing source", func(r *fixtureResultRetraction) { r.SourceReason = nil }},
		{"two sources", func(r *fixtureResultRetraction) { r.Reason = r.SourceReason }},
		{"empty reason", func(r *fixtureResultRetraction) {
			empty := " "
			r.SourceReason = &empty
			r.SourceSHA256 = fixtureDigest([]byte(empty))
		}},
		{"missing actor", func(r *fixtureResultRetraction) { r.Actor.ID = "" }},
		{"missing time", func(r *fixtureResultRetraction) { r.CreatedAt = time.Time{} }},
		{"predates result", func(r *fixtureResultRetraction) { r.CreatedAt = importTime(3, 0) }},
		{"submicrosecond time", func(r *fixtureResultRetraction) { r.CreatedAt = r.CreatedAt.Add(time.Nanosecond) }},
	} {
		t.Run(change.name, func(t *testing.T) {
			input := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")
			reason := "Wrong environment."
			input.Retraction = &fixtureResultRetraction{SourceReason: &reason, SourceSHA256: fixtureDigest([]byte(reason)), Actor: fixtureBob, CreatedAt: importTime(5, 0)}
			change.edit(input.Retraction)
			requireFixtureResultRefusal(t, handler, database, fixtureResultPaths[0], input, http.StatusBadRequest, apicode.ArtifactInput)
		})
	}
	input := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")
	reason := "Wrong environment."
	input.Retraction = &fixtureResultRetraction{Reason: &reason, SourceSHA256: fixtureDigest([]byte(reason)), Actor: fixtureBob, CreatedAt: importTime(5, 0)}
	seedExec(t, database, "a retraction row failure after result insertion", `
		create function test_fixture_retraction_failure() returns trigger language plpgsql as $$
		begin raise exception 'test retraction insert failure'; end $$;
		create trigger test_fixture_retraction_failure before insert on check_result_retractions
		for each row execute function test_fixture_retraction_failure()
	`)
	requireFixtureResultRefusal(t, handler, database, fixtureResultPaths[0], input, http.StatusInternalServerError, apicode.InternalError)
	seedExec(t, database, "remove this test's retraction failure", `drop trigger test_fixture_retraction_failure on check_result_retractions`)
	requireFixtureResult(t, handler, fixtureResultPaths[0], input)
}

// Control: move decoding before either hook guard or authentication in either handler.
func TestFixtureResultAndCompletionKeepGuardsBeforeDecoding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                           string
		global, service, authenticated bool
		status                         int
		code                           string
	}{
		{"global off", false, true, true, http.StatusNotFound, ""},
		{"service off", true, false, true, http.StatusNotFound, apicode.TestHooksOff.Name()},
		{"unauthenticated", true, true, false, http.StatusUnauthorized, apicode.NoIdentity.Name()},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{testHooks: row.global, documentTestHooks: row.service, settle: time.Hour})
			before := fixtureResultState(t, database)
			for _, path := range slices.Concat(fixtureResultPaths, fixtureCompletePaths) {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{"))
				request.Header.Set("Content-Type", "application/json")
				if row.authenticated {
					request.Header.Set("X-Dispatch-User", "alice")
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != row.status || row.code != "" && !strings.Contains(response.Body.String(), row.code) ||
					row.code == "" && strings.Contains(response.Body.String(), apicode.TestHooksOff.Name()) {
					t.Fatalf("guard at %s = %d %s, want %d %s", path, response.Code, response.Body.String(), row.status, row.code)
				}
			}
			if after := fixtureResultState(t, database); !reflect.DeepEqual(after, before) {
				t.Fatalf("guard refusal changed facts from %v to %v", before, after)
			}
		})
	}
}

func TestFixtureResultImportKeepsItsReceiptOnAKeyedRepeat(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	document := fixtureVerification(t, handler, issue.Key)
	for _, path := range fixtureResultPaths {
		input := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")
		key := uuid.NewString()
		first := pressedAs(t, handler, http.MethodPost, path, input, "alice", nil, key)
		before := fixtureResultState(t, database)
		repeated := pressedAs(t, handler, http.MethodPost, path, input, "alice", nil, key)
		if first.Code != http.StatusCreated || repeated.Code != http.StatusCreated || first.Body.String() != repeated.Body.String() {
			t.Fatalf("keyed receipt at %s: first %d %s, repeat %d %s", path, first.Code, first.Body.String(), repeated.Code, repeated.Body.String())
		}
		if after := fixtureResultState(t, database); !reflect.DeepEqual(after, before) {
			t.Fatalf("keyed repeat changed facts from %v to %v", before, after)
		}
	}
}

// Control: accept one missing target, accept a row in a different kind's table, or report only
// the first missing identity. Each single-kind omission and all four missing together refuse.
func TestFixtureCompletionRequiresEveryMappedIdentity(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	document := fixtureVerification(t, handler, issue.Key)
	comment := fixtureCommentBody(issue.Key, "A consumed comment.")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/_test/import", comment, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("import the mapped comment: %d %s", response.Code, response.Body.String())
	}
	ask := fixtureAskBody(issue.Key, "A consumed ask?")
	requireFixtureAsk(t, handler, fixtureAskPaths[0], ask)
	message := fixtureMessageBody(issue.Key, "A consumed message.")
	requireFixtureMessage(t, handler, fixtureMessagePaths[0], message)
	result := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")
	requireFixtureResult(t, handler, fixtureResultPaths[0], result)
	ids := slices.Concat(comment.IDs, ask.IDs, message.IDs, result.IDs)
	before := fixtureResultState(t, database)
	for _, path := range fixtureCompletePaths {
		for index := range ids {
			missing := slices.Clone(ids)
			missing[index].Target = uuid.NewString()
			response := dispatchRequest(t, handler, http.MethodPost, path, fixtureCompleteInput{IDs: missing}, "alice")
			requireRefused(t, response, http.StatusConflict, apicode.FixtureIncomplete.Name())
			refusal := decodeBody[refusedAnswer](t, response)
			for _, word := range []string{missing[index].Kind, missing[index].Source, missing[index].Target} {
				if !strings.Contains(refusal.Error, word) {
					t.Errorf("completion refusal %q omits unconsumed identity %q", refusal.Error, word)
				}
			}
		}
		missing := slices.Clone(ids)
		for index := range missing {
			missing[index].Target = uuid.NewString()
		}
		response := dispatchRequest(t, handler, http.MethodPost, path, fixtureCompleteInput{IDs: missing}, "alice")
		requireRefused(t, response, http.StatusConflict, apicode.FixtureIncomplete.Name())
		for _, identity := range missing {
			for _, word := range []string{identity.Kind, identity.Source, identity.Target} {
				if !strings.Contains(response.Body.String(), word) {
					t.Errorf("completion refusal omits %q: %s", word, response.Body.String())
				}
			}
		}
		wrongKind := fixtureImportIdentity{Kind: "comment", Source: uuid.NewString(), Target: message.Message.ID}
		response = dispatchRequest(t, handler, http.MethodPost, path, fixtureCompleteInput{IDs: []fixtureImportIdentity{wrongKind}}, "alice")
		requireRefused(t, response, http.StatusConflict, apicode.FixtureIncomplete.Name())
		for _, entries := range [][]fixtureImportIdentity{ids, {}} {
			response := dispatchRequest(t, handler, http.MethodPost, path, fixtureCompleteInput{IDs: entries}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("complete consumed map at %s: %d %s", path, response.Code, response.Body.String())
			}
			receipt := decodeBody[fixtureCompleteReceipt](t, response)
			if !receipt.Complete || receipt.Checked != len(entries) || receipt.Missing == nil || len(receipt.Missing) != 0 {
				t.Fatalf("completion receipt = %+v, want complete, checked=%d, missing=[]", receipt, len(entries))
			}
		}
	}
	if after := fixtureResultState(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("completion wrote facts, moving %v to %v", before, after)
	}
}

func TestFixtureCompletionRefusesInvalidMaps(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	identity := fixtureImportIdentity{Kind: "comment", Source: uuid.NewString(), Target: uuid.NewString()}
	for _, path := range fixtureCompletePaths {
		for _, input := range []any{
			map[string]any{},
			fixtureCompleteInput{IDs: []fixtureImportIdentity{identity, identity}},
			fixtureCompleteInput{IDs: []fixtureImportIdentity{identity, {Kind: "ask", Source: uuid.NewString(), Target: identity.Target}}},
			fixtureCompleteInput{IDs: []fixtureImportIdentity{{Kind: "unknown", Source: uuid.NewString(), Target: uuid.NewString()}}},
			fixtureCompleteInput{IDs: []fixtureImportIdentity{{Kind: "comment", Source: "bad", Target: uuid.NewString()}}},
			fixtureCompleteInput{IDs: []fixtureImportIdentity{{Kind: "comment", Source: uuid.NewString(), Target: "bad"}}},
		} {
			requireFixtureResultRefusal(t, handler, database, path, input, http.StatusBadRequest, apicode.ArtifactInput)
		}
		requireFixtureResultRefusal(t, handler, database, path, map[string]any{"ids": []any{}, "complete": true}, http.StatusBadRequest, apicode.InvalidJSON)
		requireFixtureResultRefusal(t, handler, database, path, map[string]any{"ids": []any{map[string]any{
			"kind": "comment", "source": identity.Source, "target": identity.Target, "extra": true,
		}}}, http.StatusBadRequest, apicode.InvalidJSON)
	}
}
