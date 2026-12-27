package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func noticeEditJSON(t *testing.T, value any) []byte {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		t.Fatal(err)
	}
	wire := bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
	if bytes.Contains(wire, []byte(`\u2028`)) {
		wire = bytes.ReplaceAll(wire, []byte(`\u2028`), []byte("\u2028"))
	}
	if bytes.Contains(wire, []byte(`\u2029`)) {
		wire = bytes.ReplaceAll(wire, []byte(`\u2029`), []byte("\u2029"))
	}
	return wire
}

func noticeEditFingerprint(t *testing.T, rig *noticeReceiverRig, id string) string {
	t.Helper()
	var state string
	if err := rig.database.Pool.QueryRow(context.Background(), `select md5(concat(
		(select to_jsonb(c)::text from comments c where id=$1),
		(select to_jsonb(s)::text from comment_block_state s where comment_id=$1),
		(select md5(string_agg(b.xmin::text || ':' || b.ctid::text, ',' order by block_id)) from comment_blocks b where comment_id=$1),
		(select count(*) from post_body_history where comment_id=$1), ':',
		(select count(*) from events), ':',
		(select count(*) from comment_mentions), ':',
		(select count(*) from comment_deliveries), ':',
		(select count(*) from item_person_mentions), ':',
		(select count(*) from user_threads)))`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func requireNoticeEditSource(t *testing.T, rig *noticeReceiverRig, id, want string) {
	t.Helper()
	var stored string
	if err := rig.database.Pool.QueryRow(context.Background(), `select body from comments where id=$1`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != want {
		t.Fatalf("stored correction has %d bytes, want the exact %d submitted bytes", len(stored), len(want))
	}
	for _, query := range []string{
		`select count(*) from comment_mentions where comment_id=$1`,
		`select count(*) from comment_deliveries where comment_id=$1`,
		`select count(*) from item_person_mentions where comment_id=$1`,
		`select count(*) from user_threads where thread_id=$1 and login='bob@example.com'`,
	} {
		if got := countRows(t, rig.database, query, id); got != 0 {
			t.Fatalf("edited notice acquired %d audience rows: %s", got, query)
		}
	}
}

type noticeEditBoundary int

const (
	noticeEditBlockUnits noticeEditBoundary = iota
	noticeEditBlockCount
	noticeEditRequestBytes
)

func TestAnEnlargedNoticeBlockCountKeepsAuthorCorrectionRules(t *testing.T) {
	t.Parallel()
	rig := newNoticeReceiverRig(t)
	runEnlargedNoticeAuthorCorrectionRules(t, rig, noticeEditBlockCount)
}

func TestAnEnlargedNoticeByteLifecycleKeepsAuthorCorrectionRules(t *testing.T) {
	t.Parallel()
	rig := newNoticeReceiverRig(t)
	runEnlargedNoticeAuthorCorrectionRules(t, rig, noticeEditRequestBytes)
}

func TestAnEnlargedNoticeUnitsAndEligibilityKeepAuthorCorrectionRules(t *testing.T) {
	t.Parallel()
	rig := newNoticeReceiverRig(t)
	runEnlargedNoticeAuthorCorrectionRules(t, rig, noticeEditBlockUnits)
}

func runEnlargedNoticeAuthorCorrectionRules(t *testing.T, rig *noticeReceiverRig, boundary noticeEditBoundary) {
	t.Helper()
	const ordinaryBytes = 1048576
	const physicalBytes = 1419928
	const suffix = "\n\n<!-- legion-outbox:7 -->"
	const sentence = "\n\nDispatch refused the full list that this comment links, with status 403 and code PROJECT_SCOPE."
	const personRaw = "Ready for [@Bob](dispatch://person/bob@example.com)."
	const personSource = `Ready for [@Bob](dispatch\://person/bob@example.com).`
	const largeRaw = "alpha "
	partyRaw := strings.Repeat("dispatch://role/a ", 1760)
	partySource := strings.Repeat(`dispatch\://role/a `, 1760)
	seedPeople(t, rig.database, mentionBob)
	seedExec(t, rig.database, "make the notice project private", `update projects set owner='alice',visibility='private' where key='TEST'`)
	seedExec(t, rig.database, "give the fixture person read access", `insert into project_access (project_key,principal_kind,principal,added_by)
		values ('TEST','person',$1,'{"kind":"user","id":"alice"}')`, mentionBob)

	create := func(t *testing.T, path, token string, input map[string]any) model.Comment {
		t.Helper()
		response := rig.serve(rig.caller.presenting(t, http.MethodPost, path, token, input))
		requireNoticeAnswer(t, response, http.StatusCreated, "")
		return decodeBody[model.Comment](t, response)
	}
	ordinaryPath := "/api/v1/issues/" + rig.issue + "/comments"
	ordinaryRoot := create(t, ordinaryPath, "notice-daemon-no-status", rig.input("alpha\n\nbeta"))
	personComment := rig.asPerson(t, http.MethodPost, ordinaryPath, map[string]any{"body": "person's original"})
	requireNoticeAnswer(t, personComment, http.StatusCreated, "")
	personID := decodeBody[model.Comment](t, personComment).ID
	ordinarySession := create(t, ordinaryPath, "notice-session", map[string]any{"body": "session's original"})

	positive := rig.asPerson(t, http.MethodPost, ordinaryPath, map[string]any{"body": personRaw})
	requireNoticeAnswer(t, positive, http.StatusCreated, "")
	positiveID := decodeBody[model.Comment](t, positive).ID
	if got := countRows(t, rig.database, `select count(*) from item_person_mentions where comment_id=$1 and login=$2`, positiveID, mentionBob); got != 1 {
		t.Fatalf("ordinary positive control recorded %d person mentions, want one", got)
	}
	if got := countRows(t, rig.database, `select count(*) from user_threads where thread_id=$1 and login=$2`, positiveID, mentionBob); got != 1 {
		t.Fatalf("ordinary positive control enrolled the fixture person %d times, want once", got)
	}

	replyInput := rig.input("own reply")
	replyInput["reply_to"] = ordinaryRoot.ID
	reply := create(t, ordinaryPath, "notice-daemon-no-status", replyInput)
	marginInput := rig.input("own margin")
	marginInput["anchor"] = map[string]any{"artifact": "spec", "quote": "the source"}
	margin := create(t, ordinaryPath, "notice-daemon-no-status", marginInput)
	projectDocument := createProjectDocument(t, rig.handler, "TEST", "notice-correction.md", "Document source.")
	document := create(t, "/api/v1/artifacts/"+projectDocument.ID+"/comments", "notice-daemon-no-status", rig.input("own document comment"))
	askResponse := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/asks", map[string]any{"question": "Which correction?", "asked_of": mentionBob})
	requireNoticeAnswer(t, askResponse, http.StatusCreated, "")
	askID := decodeBody[model.Ask](t, askResponse).ID
	askInput := rig.input("own ask-linked comment")
	askInput["ask_id"] = askID
	askComment := create(t, ordinaryPath, "notice-daemon-no-status", askInput)
	foreignIssue := createInteractionIssue(t, rig.handler, "OTHER", "A root outside the credential's project", "other source")
	foreign := create(t, "/api/v1/issues/"+foreignIssue.Key+"/comments", "notice-daemon-no-status", rig.input("own foreign root"))
	if reply.ReplyTo == nil || margin.Anchor == nil || document.ArtifactID == nil || askComment.AskID == nil || foreign.IssueKey == nil || *foreign.IssueKey != foreignIssue.Key {
		t.Fatal("excluded-placement fixtures do not have their intended placements")
	}
	seedExec(t, rig.database, "close the private issue", `update issues set status='done',closed_at=now() where key=$1`, rig.issue)

	routes := []struct{ name, method, version, tail string }{
		{"v1 PATCH", http.MethodPatch, "v1", ""},
		{"v2 PATCH", http.MethodPatch, "v2", ""},
		{"v2 PUT body", http.MethodPut, "v2", "/body"},
	}
	pathOf := func(route int, id string) string {
		return "/api/" + routes[route].version + "/comments/" + id + routes[route].tail
	}
	readBody := func(t *testing.T, id string) (commentBodyV2, string) {
		t.Helper()
		response := rig.serve(rig.caller.presenting(t, http.MethodGet, "/api/v2/comments/"+id+"/body", "notice-daemon-no-status", nil))
		body, etag, _ := commentBodyAnswer(t, "read the daemon author's current body", response)
		return body, etag
	}
	send := func(t *testing.T, route int, id, token, key string, raw []byte, tag string) (*httptest.ResponseRecorder, *http.Request) {
		t.Helper()
		request := rig.raw(routes[route].method, pathOf(route, id), token, key, raw)
		if routes[route].method == http.MethodPut {
			if tag == "" {
				_, tag = readBody(t, id)
			}
			if tag != "missing" {
				request.Header.Set("If-Match", tag)
			}
		}
		return rig.serve(request), request
	}
	replay := func(t *testing.T, original *http.Request, raw []byte, answer *httptest.ResponseRecorder) {
		t.Helper()
		parts := strings.Split(original.URL.Path, "/")
		id := parts[4]
		before := noticeEditFingerprint(t, rig, id)
		again := rig.raw(original.Method, original.URL.Path, "notice-daemon-no-status", original.Header.Get("Idempotency-Key"), raw)
		if tag := original.Header.Get("If-Match"); tag != "" {
			again.Header.Set("If-Match", tag)
		}
		response := rig.serve(again)
		requireNoticeAnswer(t, response, answer.Code, "")
		if response.Header().Get("Idempotency-Replayed") != "?1" {
			t.Fatal("keyed correction did not identify its repeated answer")
		}
		if answer.Body.Len() > 1048576 {
			if got := decodeBody[refusalAnswer](t, response).Code; got != "ANSWER_NOT_KEPT" {
				t.Fatalf("oversized saved answer repeated as %q, want ordinary ANSWER_NOT_KEPT", got)
			}
		} else if original.Method == http.MethodPatch && answer.Code >= 200 && answer.Code < 300 {
			first := decodeBody[model.Comment](t, answer)
			repeated := decodeBody[model.Comment](t, response)
			if repeated.ID != first.ID || repeated.Body != first.Body || !repeated.Author.SameAs(first.Author) {
				t.Fatal("keyed PATCH reread did not return the same comment, source and author")
			}
		} else if response.Body.String() != answer.Body.String() || response.Header().Get("ETag") != answer.Header().Get("ETag") {
			t.Fatal("kept keyed correction did not return the same saved answer and ETag")
		}
		if after := noticeEditFingerprint(t, rig, id); after != before {
			t.Fatal("keyed repeat changed the persisted comment, index, history, events or audience")
		}
	}
	refused := func(t *testing.T, id string, status int, code string, action func() *httptest.ResponseRecorder) {
		t.Helper()
		before := noticeEditFingerprint(t, rig, id)
		requireNoticeAnswer(t, action(), status, code)
		if after := noticeEditFingerprint(t, rig, id); after != before {
			t.Fatal("refused correction changed persisted comment, index, history, events or audience")
		}
	}
	checkFixture := func(t *testing.T, source string, wantBlocks, wantUnits int) {
		t.Helper()
		blocks := itemblocks.Split(source)
		units := 0
		for _, block := range blocks {
			units = max(units, text.Units16(block.Text))
		}
		if len(blocks) != wantBlocks || units != wantUnits {
			t.Fatalf("fixture has %d blocks and largest block %d units, want %d and %d", len(blocks), units, wantBlocks, wantUnits)
		}
	}

	byteRaw := "alpha\n\n" + strings.Repeat("dispatch://role/a ", 1600) + "\n\n" + strings.Repeat(strings.Repeat("x", 30000)+"\n\n", 33) + personRaw + suffix
	canonical, err := json.Marshal(rig.input(byteRaw))
	if err != nil {
		t.Fatal(err)
	}
	bytePadding := ordinaryBytes - 256 - len(canonical)
	if bytePadding < 0 || bytePadding+5 > 32000 {
		t.Fatalf("byte fixture padding %d does not fit its own ordinary block", bytePadding)
	}
	byteRaw = "alpha" + strings.Repeat("y", bytePadding) + strings.TrimPrefix(byteRaw, "alpha")
	byteSource := "alpha" + strings.Repeat("y", bytePadding) + "\n\n" + strings.Repeat(`dispatch\://role/a `, 1600) + "\n\n" + strings.Repeat(strings.Repeat("x", 30000)+"\n\n", 33) + personSource + suffix
	unitRaw := largeRaw + partyRaw + "\n\n" + personRaw + suffix
	unitSource := largeRaw + partySource + "\n\n" + personSource + suffix
	countRaw := "alpha " + personRaw + "\n\n" + strings.Repeat("x\n\n", 32766) + "<!-- legion-outbox:7 -->"
	countSource := "alpha " + personSource + "\n\n" + strings.Repeat("x\n\n", 32766) + strings.TrimPrefix(sentence, "\n\n") + suffix
	rows := []struct {
		boundary          noticeEditBoundary
		name, raw, source string
		metadata          any
		blocks, units     int
	}{
		{noticeEditBlockUnits, "block units", unitRaw, unitSource, nil, 3, 33446},
		{noticeEditBlockCount, "block count", countRaw, countSource, map[string]any{"status": 403, "code": "PROJECT_SCOPE"}, 32769, len(strings.TrimPrefix(sentence, "\n\n"))},
		{noticeEditRequestBytes, "request bytes", byteRaw, byteSource, nil, 37, 30400},
	}
	var commentID string
	for _, row := range rows {
		if row.boundary != boundary {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			rawBytes := len(noticeEditJSON(t, rig.input(row.raw)))
			sourceBytes := len(noticeEditJSON(t, rig.input(row.source)))
			checkFixture(t, row.source, row.blocks, row.units)
			switch row.boundary {
			case noticeEditBlockUnits:
				if rawBytes > ordinaryBytes || sourceBytes > ordinaryBytes {
					t.Fatal("unit fixture does not isolate generated per-block growth")
				}
			case noticeEditBlockCount:
				if rawBytes > ordinaryBytes || sourceBytes > ordinaryBytes {
					t.Fatal("count fixture also exceeds the byte bound")
				}
			case noticeEditRequestBytes:
				if rawBytes != ordinaryBytes-266 || sourceBytes != rawBytes+3202 || sourceBytes <= ordinaryBytes {
					t.Fatalf("byte-only boundary is raw=%d source=%d, want %d and %d", rawBytes, sourceBytes, ordinaryBytes-266, ordinaryBytes-266+3202)
				}
			}
			input := rig.input(row.raw)
			if row.metadata != nil {
				input["artifact_refusal"] = row.metadata
			}
			created := rig.send("notice-daemon-no-status", "", input)
			requireNoticeAnswer(t, created, http.StatusCreated, "")
			comment := decodeBody[model.Comment](t, created)
			if comment.Body != row.source || comment.Author.ID != "legion-daemon:TEST" {
				t.Fatal("notice create did not store the independent complete expected source and daemon author")
			}
			commentID = comment.ID
			current := row.source
			foreignInput := rig.input("bravo" + strings.TrimPrefix(row.source, "alpha"))
			foreignInput["actor"] = model.Actor{Kind: "session", ID: "legion-daemon:OTHER"}
			foreignRaw := noticeEditJSON(t, foreignInput)
			for route := range routes {
				t.Run(routes[route].name+"/other project's daemon", func(t *testing.T) {
					refused(t, comment.ID, http.StatusForbidden, "PROJECT_SCOPE", func() *httptest.ResponseRecorder {
						response, _ := send(t, route, comment.ID, "notice-other-daemon", "", foreignRaw, "")
						return response
					})
				})
				for _, keyed := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/keyed=%t", routes[route].name, keyed), func(t *testing.T) {
						for change := range 2 {
							body := current
							if change == 1 {
								if strings.HasPrefix(body, "alpha") {
									body = "bravo" + strings.TrimPrefix(body, "alpha")
								} else {
									body = "alpha" + strings.TrimPrefix(body, "bravo")
								}
								if len(body) != len(current) || body == current {
									t.Fatal("correction is not one equal-length word substitution")
								}
							}
							key := ""
							if keyed {
								key = fmt.Sprintf("notice-edit-%d-%d-%d", row.boundary, route, change)
							}
							raw := noticeEditJSON(t, rig.input(body))
							response, request := send(t, route, comment.ID, "notice-daemon-no-status", key, raw, "")
							requireNoticeAnswer(t, response, http.StatusOK, "")
							if got := decodeBody[struct {
								Body string `json:"body"`
							}](t, response).Body; got != body {
								t.Fatal("correction response replaced submitted source with the measured source")
							}
							requireNoticeEditSource(t, rig, comment.ID, body)
							if keyed && change == 1 {
								replay(t, request, raw, response)
							}
							current = body
						}
					})
				}
			}
			read, _ := readBody(t, comment.ID)
			if read.Body != current || !read.Indexed || len(read.Blocks) != row.blocks {
				t.Fatalf("current body read has %d blocks, indexed=%t, want %d blocks of submitted source", len(read.Blocks), read.Indexed, row.blocks)
			}
			body := row.source
			status, code := http.StatusBadRequest, "CAP_EXCEEDED"
			switch row.boundary {
			case noticeEditBlockUnits:
				body = strings.Repeat("z", 32001-31686) + body
			case noticeEditBlockCount:
				body += sentence
			case noticeEditRequestBytes:
				body = strings.Repeat("z", ordinaryBytes-rawBytes+1) + body
				status, code = http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE"
			}
			raw := noticeEditJSON(t, rig.input(body))
			for route := range routes {
				key := fmt.Sprintf("notice-over-%d-%d", row.boundary, route)
				refused(t, comment.ID, status, code, func() *httptest.ResponseRecorder {
					response, request := send(t, route, comment.ID, "notice-daemon-no-status", key, raw, "")
					if response.Code == status {
						replay(t, request, raw, response)
					}
					return response
				})
			}
		})
	}
	if commentID == "" {
		t.Fatal("notice boundary setup did not produce its edit fixture")
	}
	if boundary == noticeEditBlockCount {
		return
	}

	if boundary == noticeEditBlockUnits {
		unitID := commentID
		t.Run("unrelated backslashes grant no source allowance", func(t *testing.T) {
			for _, row := range []struct{ name, body string }{
				{"unrelated slash", strings.Repeat(`x\ `, 10667) + "x"},
				{"agent document link", strings.Repeat(`dispatch\://agent/s1/artifact/notes `, 1000)},
			} {
				t.Run(row.name, func(t *testing.T) {
					refused(t, unitID, http.StatusBadRequest, "CAP_EXCEEDED", func() *httptest.ResponseRecorder {
						response, _ := send(t, 1, unitID, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input(row.body)), "")
						return response
					})
				})
			}
		})

		t.Run("ordinary root keeps carried source offsets and preconditions", func(t *testing.T) {
			body := partySource + "\n\nomega"
			for route := range routes {
				read, _ := readBody(t, ordinaryRoot.ID)
				if len(read.Blocks) != 2 {
					t.Fatalf("ordinary root has %d blocks, want two", len(read.Blocks))
				}
				input := rig.input(body)
				input["blocks"] = carriedBlocks(read.Blocks[1].ID, 0, read.Blocks[0].ID, 33442)
				if routes[route].method != http.MethodPut {
					input["base_revision"] = read.revision
				}
				response, _ := send(t, route, ordinaryRoot.ID, "notice-daemon-no-status", "", noticeEditJSON(t, input), "")
				requireNoticeAnswer(t, response, http.StatusOK, "")
				requireNoticeEditSource(t, rig, ordinaryRoot.ID, body)
				written, tag := readBody(t, ordinaryRoot.ID)
				if len(written.Blocks) != 2 || written.Blocks[0].ID != read.Blocks[1].ID || written.Blocks[1].ID != read.Blocks[0].ID || written.Blocks[1].From != 33442 || written.Blocks[1].To != 33447 || written.Blocks[1].Text != "omega" {
					t.Fatal("carried block IDs or offsets used the measured body instead of submitted source")
				}
				for _, invalid := range []map[string]any{
					{"body": body, "blocks": carriedBlocks("not-a-block", 0), "base_revision": written.revision},
					{"body": body, "blocks": carriedBlocks(written.Blocks[0].ID, -1), "base_revision": written.revision},
				} {
					if routes[route].method == http.MethodPut {
						delete(invalid, "base_revision")
					}
					refused(t, ordinaryRoot.ID, http.StatusBadRequest, "INVALID_COMMENT", func() *httptest.ResponseRecorder {
						response, _ := send(t, route, ordinaryRoot.ID, "notice-daemon-no-status", "", noticeEditJSON(t, invalid), tag)
						return response
					})
				}
				if routes[route].method != http.MethodPut {
					refused(t, ordinaryRoot.ID, http.StatusBadRequest, "INVALID_COMMENT", func() *httptest.ResponseRecorder {
						response, _ := send(t, route, ordinaryRoot.ID, "notice-daemon-no-status", "", noticeEditJSON(t, map[string]any{"body": body, "blocks": carriedBlocks(written.Blocks[0].ID, 0)}), "")
						return response
					})
				}
			}
			_, current := readBody(t, ordinaryRoot.ID)
			for _, row := range []struct {
				name, tag string
				status    int
				code      string
			}{
				{"missing", "missing", http.StatusBadRequest, "PRECONDITION_REQUIRED"},
				{"wildcard", "*", http.StatusBadRequest, "PRECONDITION_REQUIRED"},
				{"stale", `"0-stale"`, http.StatusConflict, "PRECONDITION_FAILED"},
				{"weak", "W/" + current, http.StatusConflict, "PRECONDITION_FAILED"},
			} {
				t.Run(row.name, func(t *testing.T) {
					refused(t, ordinaryRoot.ID, row.status, row.code, func() *httptest.ResponseRecorder {
						response, _ := send(t, 2, ordinaryRoot.ID, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input(body)), row.tag)
						return response
					})
				})
			}
		})

		t.Run("excluded authors placements and refusal order", func(t *testing.T) {
			const ask = ":::ask{urgency=\"med\"}\nWhich transport?\n\n- A: first\n- B: second\n:::"
			largeDecision := partySource + "\n\n" + ask
			for _, row := range []struct{ name, id string }{
				{"own reply", reply.ID}, {"own document", document.ID}, {"own margin", margin.ID},
				{"own ask-linked comment", askComment.ID}, {"own other-project root", foreign.ID},
				{"another author", personID},
			} {
				t.Run(row.name, func(t *testing.T) {
					for _, body := range []string{partySource, largeDecision} {
						refused(t, row.id, http.StatusBadRequest, "CAP_EXCEEDED", func() *httptest.ResponseRecorder {
							response, _ := send(t, 1, row.id, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input(body)), "")
							return response
						})
					}
				})
			}
			for _, body := range []string{partySource, largeDecision} {
				refused(t, personID, http.StatusBadRequest, "CAP_EXCEEDED", func() *httptest.ResponseRecorder {
					return rig.asPerson(t, http.MethodPatch, "/api/v2/comments/"+personID, map[string]any{"body": body})
				})
				refused(t, ordinarySession.ID, http.StatusBadRequest, "CAP_EXCEEDED", func() *httptest.ResponseRecorder {
					return rig.serve(rig.caller.presenting(t, http.MethodPatch, "/api/v2/comments/"+ordinarySession.ID, "notice-session", map[string]any{"body": body}))
				})
			}
			refused(t, foreign.ID, http.StatusForbidden, "NOT_AUTHOR", func() *httptest.ResponseRecorder {
				return rig.serve(rig.caller.presenting(t, http.MethodPatch, "/api/v2/comments/"+foreign.ID, "notice-other-daemon", map[string]any{"body": "small correction"}))
			})
			refused(t, ordinaryRoot.ID, http.StatusForbidden, "NOT_AUTHOR", func() *httptest.ResponseRecorder {
				return rig.asPerson(t, http.MethodPatch, "/api/v2/comments/"+ordinaryRoot.ID, map[string]any{"body": "small correction"})
			})
			for _, prefix := range []string{"", "\ufeff"} {
				body := prefix + partySource + "\n\n<" + sentence + "!--\n\n" + ask
				measured := prefix + partyRaw + "\n\n<!--\n\n" + ask
				var decision *itemblocks.DecisionBlock
				if err := itemblocks.CheckDecisionBlocks("body", body); !errors.As(err, &decision) {
					t.Fatalf("submitted-source decision fixture holds no card: %v", err)
				}
				if err := itemblocks.CheckDecisionBlocks("body", measured); err != nil {
					t.Fatalf("independent measured fixture should hide the card in an HTML comment: %v", err)
				}
				for _, submitted := range []string{body, strings.ReplaceAll(body, "\n", "\r")} {
					refused(t, ordinaryRoot.ID, http.StatusBadRequest, "DECISION_BLOCK_IN_BODY", func() *httptest.ResponseRecorder {
						response, _ := send(t, 1, ordinaryRoot.ID, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input(submitted)), "")
						return response
					})
				}
			}
		})

		t.Run("an added unescaped party gets one mention and one delivery attempt", func(t *testing.T) {
			body := strings.Replace(unitSource, personSource, personSource+" Ping dispatch://role/tester", 1)
			checkFixture(t, body, 3, 33446)
			response, _ := send(t, 1, unitID, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input(body)), "")
			requireNoticeAnswer(t, response, http.StatusOK, "")
			if got := countRows(t, rig.database, `select count(*) from comments where id=$1 and body=$2`, unitID, body); got != 1 {
				t.Fatalf("stored correction is not the exact %d submitted bytes", len(body))
			}
			ledger := readMentionLedger(t, rig.database, unitID)
			if len(ledger.mentions) != 1 || ledger.mentions[0] != "role:tester steer" {
				t.Fatalf("over-limit correction recorded mentions %q, want one steer mention of role:tester", ledger.mentions)
			}
			if len(ledger.attempts) != 1 || ledger.attempts[0].Target != "role:tester" || ledger.attempts[0].Attempt != 1 {
				t.Fatalf("over-limit correction recorded attempts %#v, want attempt 1 of role:tester alone", ledger.attempts)
			}
		})
		return
	}

	byteID := commentID
	t.Run("effective body spellings and physical ceiling on every reader", func(t *testing.T) {
		spellings := []struct{ before, after string }{
			{`{"b\u006fdy":`, `}`},
			{`{"BODY":`, `,"body":null}`},
			{`{"body":"earlier","nested":{"body":"ignored"},"Body":`, `,"BODY":null}`},
		}
		rawBytes := len(noticeEditJSON(t, byteRaw))
		for route := range routes {
			shape := spellings[route]
			room := ordinaryBytes - len(shape.before) - len(shape.after) - rawBytes
			if room < 4 {
				t.Fatalf("effective-body fixture has only %d padding bytes", room)
			}
			expected := strings.Repeat("p", room) + byteSource
			value := string(noticeEditJSON(t, expected))
			wire := shape.before + strings.ReplaceAll(value, `\\`, `\u005c`) + shape.after
			remaining := physicalBytes - len(wire)
			slack := (5 - remaining%5) % 5
			expected = expected[slack:]
			value = string(noticeEditJSON(t, expected))
			wire = shape.before + strings.ReplaceAll(value, `\\`, `\u005c`) + shape.after
			remaining = physicalBytes - len(wire)
			if remaining < 0 || remaining%5 != 0 || strings.Count(wire, "x") < remaining/5 {
				t.Fatal("longest-ASCII fixture cannot reach the physical ceiling without charged padding")
			}
			wire = strings.Replace(wire, "x", `\u0078`, remaining/5)
			measured := shape.before + string(noticeEditJSON(t, strings.Repeat("p", room-slack)+byteRaw)) + shape.after
			if len(wire) != physicalBytes || len(measured) != ordinaryBytes-slack {
				t.Fatalf("physical fixture has %d sent bytes and %d measured bytes, want %d and %d", len(wire), len(measured), physicalBytes, ordinaryBytes-slack)
			}
			raw, above := []byte(wire), []byte(wire+" ")
			for _, keyed := range []bool{false, true} {
				key := ""
				if keyed {
					key = fmt.Sprintf("notice-spelling-%d", route)
				}
				response, request := send(t, route, byteID, "notice-daemon-no-status", key, raw, "")
				requireNoticeAnswer(t, response, http.StatusOK, "")
				requireNoticeEditSource(t, rig, byteID, expected)
				if keyed {
					replay(t, request, raw, response)
				}
				refused(t, byteID, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", func() *httptest.ResponseRecorder {
					response, _ := send(t, route, byteID, "notice-daemon-no-status", "", above, "")
					return response
				})
			}
		}
	})

	byteRoom := ordinaryBytes - len(noticeEditJSON(t, rig.input(byteRaw)))
	byteAtRaw := strings.Repeat("p", byteRoom) + byteRaw
	byteAtSource := strings.Repeat("p", byteRoom) + byteSource
	if got := len(noticeEditJSON(t, rig.input(byteAtRaw))); got != ordinaryBytes {
		t.Fatalf("independent measured byte boundary is %d, want %d", got, ordinaryBytes)
	}
	t.Run("all other wire bytes stay charged", func(t *testing.T) {
		raw := noticeEditJSON(t, rig.input(byteAtSource))
		accepted, _ := send(t, 2, byteID, "notice-daemon-no-status", "", raw, "")
		requireNoticeAnswer(t, accepted, http.StatusOK, "")
		requireNoticeEditSource(t, rig, byteID, byteAtSource)
		wire := string(raw)
		variants := []struct{ name, raw string }{
			{"one whitespace byte", wire + " "},
			{"unknown member", strings.TrimSuffix(wire, "}") + `,"extra":0}`},
			{"earlier body", `{"body":"earlier",` + strings.TrimPrefix(wire, "{")},
			{"nested body", strings.TrimSuffix(wire, "}") + `,"nested":{"body":"ignored"}}`},
			{"blocks and base revision", strings.TrimSuffix(wire, "}") + `,"blocks":[],"base_revision":1}`},
		}
		for index, row := range variants {
			route := (index + 2) % len(routes)
			t.Run(routes[route].name+"/"+row.name, func(t *testing.T) {
				refused(t, byteID, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", func() *httptest.ResponseRecorder {
					response, _ := send(t, route, byteID, "notice-daemon-no-status", fmt.Sprintf("notice-charged-%d", index), []byte(row.raw), "")
					return response
				})
			})
		}
	})

	t.Run("shortest Unicode encoding and sent CRLF bytes", func(t *testing.T) {
		unicodeRaw := strings.Replace(byteAtRaw, strings.Repeat("x", 13), "<>&\u2028\u2029🙂", 1)
		unicodeSource := strings.Replace(byteAtSource, strings.Repeat("x", 13), "<>&\u2028\u2029🙂", 1)
		literal := noticeEditJSON(t, rig.input(unicodeSource))
		escaped, err := json.Marshal(rig.input(unicodeSource))
		if err != nil {
			t.Fatal(err)
		}
		if len(noticeEditJSON(t, rig.input(unicodeRaw))) != ordinaryBytes || len(escaped)-len(literal) != 31 {
			t.Fatal("Unicode fixture does not separate shortest UTF-8 from default HTML and separator escaping")
		}
		for spelling, wire := range [][]byte{literal, escaped} {
			response, request := send(t, 1, byteID, "notice-daemon-no-status", fmt.Sprintf("notice-unicode-%d", spelling), wire, "")
			requireNoticeAnswer(t, response, http.StatusOK, "")
			requireNoticeEditSource(t, rig, byteID, unicodeSource)
			replay(t, request, wire, response)
		}
		crlfRaw := strings.ReplaceAll(byteAtRaw, "\n", "\r\n")
		crlfSource := strings.ReplaceAll(byteAtSource, "\n", "\r\n")
		charged := len(noticeEditJSON(t, rig.input(crlfRaw))) - ordinaryBytes
		if charged != 2*strings.Count(byteAtRaw, "\n") || charged > byteRoom {
			t.Fatalf("CRLF fixture charges %d extra bytes, want %d within padding %d", charged, 2*strings.Count(byteAtRaw, "\n"), byteRoom)
		}
		refused(t, byteID, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", func() *httptest.ResponseRecorder {
			response, _ := send(t, 1, byteID, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input(crlfSource)), "")
			return response
		})
		wire := noticeEditJSON(t, rig.input(crlfSource[charged:]))
		response, _ := send(t, 1, byteID, "notice-daemon-no-status", "", wire, "")
		requireNoticeAnswer(t, response, http.StatusOK, "")
		requireNoticeEditSource(t, rig, byteID, byteAtSource[charged:])
	})

	refused(t, byteID, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", func() *httptest.ResponseRecorder {
		response, _ := send(t, 2, byteID, "notice-daemon-no-status", "", append(noticeEditJSON(t, rig.input(byteAtSource)), ' '), "")
		return response
	})

	t.Run("credential alone selects the read ceiling and early drain", func(t *testing.T) {
		wire := noticeEditJSON(t, rig.input(byteSource))
		if len(wire) <= ordinaryBytes || len(wire) >= physicalBytes {
			t.Fatal("credential ceiling fixture is not between the two physical bounds")
		}
		for route := range routes {
			refused(t, byteID, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", func() *httptest.ResponseRecorder {
				response, _ := send(t, route, byteID, "notice-session", "", wire, `"0-unused"`)
				return response
			})
			refused(t, byteID, http.StatusForbidden, "ACTOR_SESSION_MISMATCH", func() *httptest.ResponseRecorder {
				input := rig.input(byteSource)
				input["actor"] = model.Actor{Kind: "session", ID: brokerTestSession}
				response, _ := send(t, route, byteID, "notice-daemon-no-status", "", noticeEditJSON(t, input), `"0-unused"`)
				return response
			})
		}
		seedExec(t, rig.database, "hide the other-project target from this daemon", `update projects set owner='bob',visibility='private' where key='OTHER'`)
		above := append(append([]byte{}, wire...), bytes.Repeat([]byte(" "), physicalBytes-len(wire)+1)...)
		for route := range routes {
			refused(t, foreign.ID, http.StatusForbidden, "PROJECT_SCOPE", func() *httptest.ResponseRecorder {
				response, _ := send(t, route, foreign.ID, "notice-daemon-no-status", "notice-outer-"+routes[route].version+routes[route].method, wire, `"0-unused"`)
				return response
			})
			refused(t, foreign.ID, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", func() *httptest.ResponseRecorder {
				response, _ := send(t, route, foreign.ID, "notice-daemon-no-status", "", above, `"0-unused"`)
				return response
			})
		}
	})

	t.Run("private read and closed author delete stay unchanged", func(t *testing.T) {
		unauthorized := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/comments/"+byteID, nil, "carol")
		requireNoticeAnswer(t, unauthorized, http.StatusNotFound, "COMMENT_NOT_FOUND")
		refused(t, byteID, http.StatusForbidden, "NOT_AUTHOR", func() *httptest.ResponseRecorder {
			return rig.asPerson(t, http.MethodDelete, "/api/v2/comments/"+byteID, nil)
		})
		deleted := rig.serve(rig.caller.presenting(t, http.MethodDelete, "/api/v2/comments/"+byteID, "notice-daemon-no-status", nil))
		requireNoticeAnswer(t, deleted, http.StatusOK, "")
		read := rig.serve(rig.caller.presenting(t, http.MethodGet, "/api/v2/comments/"+byteID, "notice-daemon-no-status", nil))
		requireNoticeAnswer(t, read, http.StatusOK, "")
		stored := decodeBody[model.Comment](t, read)
		if stored.DeletedAt == nil || stored.Body != "" {
			t.Fatal("daemon author did not delete its enlarged comment on the closed issue")
		}
		for route := range routes {
			refused(t, byteID, http.StatusConflict, "POST_DELETED", func() *httptest.ResponseRecorder {
				response, _ := send(t, route, byteID, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input("small correction")), "")
				return response
			})
			refused(t, byteID, http.StatusBadRequest, "CAP_EXCEEDED", func() *httptest.ResponseRecorder {
				response, _ := send(t, route, byteID, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input(partySource)), "")
				return response
			})
		}
	})
}
