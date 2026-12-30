package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // It installs the process-wide block schema during requests.
func TestCompleteReadSurfacesShareOneSchemaRetryBudget(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &commentSchemaInstalls{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: installs, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "SRFACE", "A complete response", "Spec.\n")
	ask := createPartAsk(t, handler, issue.Key, schemaCommentBody, map[string]string{"label": "Ship", "description": schemaCommentBody})
	comment := sessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": schemaCommentBody})
	sessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": schemaCommentBody, "reply_to": comment.ID})
	document := createIssueDocument(t, handler, issue.Key, "schema.md", schemaCommentBody)
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", schemaCommentBody+"\n:::plan_task{#task steps=\"implementer\"}\nDo it.\n:::\n")
	editToVersion(t, handler, plan.ID, 2, map[string]any{"op": "replace", "find": "Do it.", "with": "Do it twice."})
	served.detached.Wait()
	var sequence int64
	var versions int
	readWrites := func() (int64, int) {
		t.Helper()
		var seq int64
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select last_seq, (select count(*) from artifact_versions) from issues where key = $1`, issue.Key).Scan(&seq, &count); err != nil {
			t.Fatal(err)
		}
		return seq, count
	}
	sequence, versions = readWrites()
	for _, row := range []struct {
		name, path, match, tree string
	}{
		{"single ask", "/api/v1/asks/" + ask.ID, "\n\t\twhere a.id = $1\n\t", "ask.question_tree"},
		{"single v2 ask", "/api/v2/asks/" + ask.ID + "?include=thread", "order by a.id", "question_tree"},
		{"v2 ask list", "/api/v2/asks?project=SRFACE&include=thread", "select statement_timestamp()", "items.0.question_tree"},
		{"comment thread", "/api/v1/comments/" + comment.ID, "from comments where id = $1", "comment.body_tree"},
		{"comment v2 thread", "/api/v2/comments/" + comment.ID, "from comments where id = $1", "body_tree"},
		{"legacy inbox", "/api/v1/inbox?project=SRFACE", "with recursive ask_visibility as materialized", "0.question_tree"},
		{"issue detail", "/api/v1/issues/" + issue.Key, "select url, kind from issue_external_links where issue_key", "open_asks.0.question_tree"},
		{"live artifact text", "/api/v1/artifacts/" + document.ID + "/text", "select coalesce(d.delete_count, 0)", "markdown_tree"},
		{"stored artifact blocks", "/api/v1/artifacts/" + plan.ID + "/versions/2?blocks=true&task-identities=true", "select f.task_run_starts", "markdown_tree"},
	} {
		t.Run(row.name, func(t *testing.T) {
			installs.match, installs.install = row.match, nil
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			before := listRead(t, handler, row.path, listReadOptions{trees: true})
			if before.Code != http.StatusOK {
				t.Fatalf("before the install: %d %s", before.Code, before.Body.Bytes())
			}
			old, held := valueAt(t, before, row.tree)
			if !held || bytes.Contains(old, []byte(`"kind":"note"`)) {
				t.Fatalf("before the install: %s=%s, want the old tree", row.tree, old)
			}
			reads := 0
			installs.install = func() {
				reads++
				if reads == 1 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Error(err)
					}
				}
			}
			after := listRead(t, handler, row.path, listReadOptions{trees: true, counted: true})
			if after.Code != http.StatusOK {
				t.Fatalf("one install: reads=%d status=%d body=%s", reads, after.Code, after.Body.Bytes())
			}
			tree, held := valueAt(t, after, row.tree)
			if reads != 2 || !held || !bytes.Contains(tree, []byte(`"kind":"note"`)) {
				t.Fatalf("one install: reads=%d %s=%s, want two whole reads and the installed tree", reads, row.tree, tree)
			}
			reads = 0
			installs.install = func() {
				reads++
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
					t.Error(err)
				}
			}
			unchanged := listRead(t, handler, row.path, listReadOptions{trees: true, counted: true})
			if unchanged.Code != http.StatusOK {
				t.Fatalf("unchanged: reads=%d status=%d body=%s, want 200", reads, unchanged.Code, unchanged.Body.Bytes())
			}
			if next, held := valueAt(t, unchanged, row.tree); reads != 1 || !held || !bytes.Equal(next, tree) {
				t.Fatalf("unchanged: reads=%d tree=%s, want one read and the accepted tree", reads, next)
			}
			reads = 0
			installs.install = func() {
				reads++
				since := pmdoc.BuiltSchemaVersion() + 1
				if reads == 2 {
					since = 1
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
					t.Error(err)
				}
			}
			refused := listRead(t, handler, row.path, listReadOptions{trees: true, counted: true})
			if reads != 2 || refused.Code != http.StatusServiceUnavailable || refused.Header().Get("ETag") != "" || bytes.Contains(refused.Body.Bytes(), []byte(`"kind":"note"`)) {
				t.Fatalf("two installs: reads=%d status=%d ETag=%s body=%s, want two attempts and no partial answer", reads, refused.Code, refused.Header().Get("ETag"), refused.Body.Bytes())
			}
			installs.install = nil
			if seq, count := readWrites(); seq != sequence || count != versions {
				t.Fatalf("reads changed stored writes: sequence=%d versions=%d, want %d and %d", seq, count, sequence, versions)
			}
			served.detached.Wait()
		})
	}
	wrong := listRead(t, handler, "/api/v2/asks/not-a-uuid", listReadOptions{trees: true})
	if wrong.Code != http.StatusNotFound || bytes.Contains(wrong.Body.Bytes(), []byte(`"question_tree"`)) {
		t.Fatalf("wrong ask id: %d %s, want not found without a tree", wrong.Code, wrong.Body.Bytes())
	}
}

//nolint:paralleltest // It installs the process-wide block schema during stream reads.
func TestTerminalAnswerStreamUsesTheSchemaInstalledBeforeItsEnding(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &commentSchemaInstalls{match: "from going_events\n\twhere request_id = $1::uuid and sequence > $2"}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: installs, clock: clocktest.Held()})
	rig := goingRoutesRig{handler: handler, database: database, server: served}
	id := rig.recordAnswer(t, going.Text(schemaCommentBody), going.End(3, 0))
	stored := rig.storedFrames(t, id)
	reads := 0
	installs.install = func() {
		reads++
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
			t.Error(err)
		}
	}
	response := listRead(t, handler, "/api/v2/going-requests/"+id+"/stream", listReadOptions{trees: true, counted: true})
	if response.Code != http.StatusOK || reads != 1 || response.Header().Get("Content-Type") != "text/event-stream" || !bytes.Contains(response.Body.Bytes(), []byte(`"kind":"note"`)) {
		t.Fatalf("ending after install: reads=%d status=%d body=%s, want the installed tree on the SSE ending", reads, response.Code, response.Body.Bytes())
	}
	installs.install = nil
	if got := rig.storedFrames(t, id); !reflect.DeepEqual(got, stored) {
		t.Fatalf("the stream rewrote frames: %+v, want %+v", got, stored)
	}
}

//nolint:paralleltest // It installs the process-wide block schema during complete response preparation.
func TestTerminalAnswerTreeConsumesOnlyTheCompleteResponsesBudget(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, moves := range []int{1, 2} {
		name := "one install"
		if moves == 2 {
			name = "two installs"
		}
		t.Run(name, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			attempts := 0
			answer, _, err := prepareDisplayResponse(t.Context(), func(ctx context.Context, _ pmdoc.Schema) ([]model.GraphFrame, error) {
				attempts++
				if attempts <= moves {
					since := 1
					if attempts == 2 {
						since = pmdoc.BuiltSchemaVersion() + 1
					}
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
						t.Fatal(err)
					}
				}
				return framesWithAnswerTree(ctx, []model.GraphFrame{{Sequence: 1, Name: "text", Data: map[string]any{"text": schemaCommentBody}}, {Sequence: 2, Name: "end", Data: map[string]any{"words": 3, "items": 0}}}), nil
			})
			if attempts != 2 {
				t.Fatalf("attempts=%d error=%v, want two total attempts", attempts, err)
			}
			if moves == 2 {
				if !errors.Is(err, pmdoc.ErrSchemaChangedTwice) || answer != nil {
					t.Fatalf("two installs: answer=%+v error=%v, want no terminal frame", answer, err)
				}
			} else if err != nil || len(answer) != 2 || !bytes.Contains(marshalRead(t, answer[1]), []byte(`"kind":"note"`)) {
				t.Fatalf("one install: frames=%+v error=%v, want the installed ending", answer, err)
			}
		})
	}
}

//nolint:paralleltest // It clears display trees and installs the process-wide schema during response preparation.
func TestWrittenAskPreparationRetriesWithoutMutatingOrReplayingItsSource(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &commentSchemaInstalls{match: "with requested as materialized ("}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: installs, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "WRTSCH", "A prepared write response", "Spec.\n")
	ask := createPartAsk(t, handler, issue.Key, schemaCommentBody, map[string]string{"label": "Ship", "description": schemaCommentBody})
	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": schemaCommentBody,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer the ask: %d %s", answered.Code, answered.Body.Bytes())
	}
	rows, err := served.writtenAskRowsV2(t.Context(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, ask.ID)
	if err != nil {
		t.Fatal(err)
	}
	source, rawAsk := marshalRead(t, rows), marshalRead(t, rows[0].Ask)
	var sequence int64
	if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, issue.Key).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	served.detached.Wait()
	for _, moves := range []int{1, 2} {
		name := "one install"
		if moves == 2 {
			name = "two installs"
		}
		t.Run(name, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			pmdoc.ForgetDisplayTreesForTest()
			reads := 0
			installs.install = func() {
				reads++
				if reads <= moves {
					since := 1
					if reads == 2 {
						since = pmdoc.BuiltSchemaVersion() + 1
					}
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
						t.Error(err)
					}
				}
			}
			ctx := context.WithValue(t.Context(), countedRead{}, true)
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v2/asks/"+ask.ID, nil)
			request.Header.Set(displayTreesHeader, "1")
			answer, err := served.completeWrittenAskV2(ctx, request, rows)
			if reads != 2 {
				t.Fatalf("tree reads=%d error=%v, want two response attempts", reads, err)
			}
			if moves == 2 {
				if !errors.Is(err, pmdoc.ErrSchemaChangedTwice) || answer.ID != "" {
					t.Fatalf("two installs: answer=%+v error=%v, want no prepared response", answer, err)
				}
			} else if err != nil || answer.Answer == nil || len(answer.Options) != 1 ||
				!bytes.Contains(answer.QuestionTree, []byte(`"kind":"note"`)) ||
				!bytes.Contains(answer.Options[0].DescriptionTree, []byte(`"kind":"note"`)) ||
				!bytes.Contains(answer.Answer.TextTree, []byte(`"kind":"note"`)) {
				t.Fatalf("one install: answer=%s error=%v, want all texts under the installed schema", marshalRead(t, answer), err)
			}
			if !bytes.Equal(source, marshalRead(t, rows)) || !bytes.Equal(rawAsk, marshalRead(t, rows[0].Ask)) {
				t.Fatal("response preparation mutated its reusable source row, options or answer")
			}
			installs.install = nil
			served.detached.Wait()
			var after int64
			if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, issue.Key).Scan(&after); err != nil || after != sequence {
				t.Fatalf("response preparation replayed a write: sequence=%d error=%v, want %d", after, err, sequence)
			}
		})
	}
}
