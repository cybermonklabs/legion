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

type noticeEditRoute struct{ name, method, version, tail string }

var noticeEditRoutes = []noticeEditRoute{
	{"v1 PATCH", http.MethodPatch, "v1", ""},
	{"v2 PATCH", http.MethodPatch, "v2", ""},
	{"v2 PUT body", http.MethodPut, "v2", "/body"},
}

func noticeEditRoutePath(route noticeEditRoute, id string) string {
	return "/api/" + route.version + "/comments/" + id + route.tail
}

func readNoticeEditBody(t *testing.T, rig *noticeReceiverRig, id string) (commentBodyV2, string) {
	t.Helper()
	response := rig.serve(rig.caller.presenting(t, http.MethodGet, "/api/v2/comments/"+id+"/body", "notice-daemon-no-status", nil))
	body, etag, _ := commentBodyAnswer(t, "read the daemon author's current body", response)
	return body, etag
}

func sendNoticeEdit(t *testing.T, rig *noticeReceiverRig, route noticeEditRoute, id, token, key string, raw []byte, tag string) (*httptest.ResponseRecorder, *http.Request) {
	t.Helper()
	request := rig.raw(route.method, noticeEditRoutePath(route, id), token, key, raw)
	if route.method == http.MethodPut {
		if tag == "" {
			_, tag = readNoticeEditBody(t, rig, id)
		}
		if tag != "missing" {
			request.Header.Set("If-Match", tag)
		}
	}
	return rig.serve(request), request
}

func replayNoticeEdit(t *testing.T, rig *noticeReceiverRig, original *http.Request, raw []byte, answer *httptest.ResponseRecorder) {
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

func refusedNoticeEdit(t *testing.T, rig *noticeReceiverRig, id string, status int, code string, action func() *httptest.ResponseRecorder) {
	t.Helper()
	before := noticeEditFingerprint(t, rig, id)
	requireNoticeAnswer(t, action(), status, code)
	if after := noticeEditFingerprint(t, rig, id); after != before {
		t.Fatal("refused correction changed persisted comment, index, history, events or audience")
	}
}

func checkNoticeEditFixture(t *testing.T, source string, wantBlocks, wantUnits int) {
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

func TestADaemonEditAtTheByteLimitKeepsAuthorCorrections(t *testing.T) {
	t.Parallel()
	const physicalBytes = 1419928
	const suffix = "\n\n<!-- legion-outbox:7 -->"
	rig := newNoticeReceiverRig(t)
	seedExec(t, rig.database, "make the notice project private", `update projects set owner='alice',visibility='private' where key='TEST'`)
	seedExec(t, rig.database, "close the private issue", `update issues set status='done',closed_at=now() where key=$1`, rig.issue)
	created := rig.send("notice-daemon-no-status", "", rig.input("alpha"+suffix))
	requireNoticeAnswer(t, created, http.StatusCreated, "")
	comment := decodeBody[model.Comment](t, created)

	lead := strings.Repeat("a\n\n", 32800)
	baseWire := noticeEditJSON(t, rig.input(lead+"alpha "+suffix))
	rest := physicalBytes - len(baseWire)
	if rest <= 32000 {
		t.Fatalf("physical-ceiling tail has %d bytes, want more than 32000", rest)
	}
	tail := strings.Repeat("b", rest)
	words := []string{"alpha", "bravo", "delta", "gamma", "kappa", "omega"}
	step := 0
	for routeIndex, route := range noticeEditRoutes {
		for _, keyed := range []bool{false, true} {
			body := lead + words[step] + " " + tail + suffix
			step++
			if step == 1 {
				if strings.Contains(body, "dispatch") || strings.Contains(body, `\`) || strings.Contains(body, "Dispatch refused") {
					t.Fatal("physical-ceiling body carries generated text")
				}
				checkNoticeEditFixture(t, body, 32802, 6+rest)
			}
			raw := noticeEditJSON(t, rig.input(body))
			above := noticeEditJSON(t, rig.input(lead+words[step-1]+" "+tail+"b"+suffix))
			if len(raw) != physicalBytes || len(above) != physicalBytes+1 {
				t.Fatalf("physical ceiling fixture has %d and %d bytes, want %d and %d", len(raw), len(above), physicalBytes, physicalBytes+1)
			}
			key := ""
			overKey := ""
			if keyed {
				key = fmt.Sprintf("notice-physical-%d", routeIndex)
				overKey = fmt.Sprintf("notice-physical-over-%d", routeIndex)
			}
			response, request := sendNoticeEdit(t, rig, route, comment.ID, "notice-daemon-no-status", key, raw, "")
			requireNoticeAnswer(t, response, http.StatusOK, "")
			if got := decodeBody[struct {
				Body string `json:"body"`
			}](t, response).Body; got != body {
				t.Fatal("physical-ceiling correction did not return the exact submitted source")
			}
			requireNoticeEditSource(t, rig, comment.ID, body)
			if keyed {
				replayNoticeEdit(t, rig, request, raw, response)
			}
			refusedNoticeEdit(t, rig, comment.ID, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", func() *httptest.ResponseRecorder {
				response, _ := sendNoticeEdit(t, rig, route, comment.ID, "notice-daemon-no-status", overKey, above, `"0-unused"`)
				return response
			})
		}
	}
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

	routes := noticeEditRoutes
	readBody := func(t *testing.T, id string) (commentBodyV2, string) {
		t.Helper()
		return readNoticeEditBody(t, rig, id)
	}
	send := func(t *testing.T, route int, id, token, key string, raw []byte, tag string) (*httptest.ResponseRecorder, *http.Request) {
		t.Helper()
		return sendNoticeEdit(t, rig, routes[route], id, token, key, raw, tag)
	}
	replay := func(t *testing.T, original *http.Request, raw []byte, answer *httptest.ResponseRecorder) {
		t.Helper()
		replayNoticeEdit(t, rig, original, raw, answer)
	}
	refused := func(t *testing.T, id string, status int, code string, action func() *httptest.ResponseRecorder) {
		t.Helper()
		refusedNoticeEdit(t, rig, id, status, code, action)
	}
	checkFixture := func(t *testing.T, source string, wantBlocks, wantUnits int) {
		t.Helper()
		checkNoticeEditFixture(t, source, wantBlocks, wantUnits)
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
	unitRaw := largeRaw + strings.Repeat("dispatch://role/a ", 1760) + "\n\n" + personRaw + suffix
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
			var foreignRaw []byte
			if row.boundary != noticeEditBlockCount {
				foreignInput := rig.input("bravo" + strings.TrimPrefix(row.source, "alpha"))
				foreignInput["actor"] = model.Actor{Kind: "session", ID: "legion-daemon:OTHER"}
				foreignRaw = noticeEditJSON(t, foreignInput)
			}
			for route := range routes {
				if row.boundary == noticeEditBlockUnits || (row.boundary == noticeEditRequestBytes && route == 0) {
					t.Run(routes[route].name+"/other project's daemon", func(t *testing.T) {
						refused(t, comment.ID, http.StatusForbidden, "PROJECT_SCOPE", func() *httptest.ResponseRecorder {
							response, _ := send(t, route, comment.ID, "notice-other-daemon", "", foreignRaw, "")
							return response
						})
					})
				}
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
								t.Fatal("correction response did not return the exact submitted source")
							}
							requireNoticeEditSource(t, rig, comment.ID, body)
							if keyed && change == 1 && (row.boundary != noticeEditBlockCount || route == 0) {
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
		t.Run("a plain paragraph past 32,000 units passes for the daemon alone", func(t *testing.T) {
			plainLarge := strings.Repeat("a", 32001)
			checkFixture(t, plainLarge, 1, 32001)
			response, _ := send(t, 1, unitID, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input(plainLarge)), "")
			requireNoticeAnswer(t, response, http.StatusOK, "")
			requireNoticeEditSource(t, rig, unitID, plainLarge)
			refused(t, personID, http.StatusBadRequest, "CAP_EXCEEDED", func() *httptest.ResponseRecorder {
				return rig.asPerson(t, http.MethodPatch, "/api/v2/comments/"+personID, map[string]any{"body": plainLarge})
			})
			refused(t, ordinarySession.ID, http.StatusBadRequest, "CAP_EXCEEDED", func() *httptest.ResponseRecorder {
				return rig.serve(rig.caller.presenting(t, http.MethodPatch, "/api/v2/comments/"+ordinarySession.ID, "notice-session", map[string]any{"body": plainLarge}))
			})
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
					t.Fatal("carried block IDs or offsets did not use submitted source")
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

		t.Run("ask blocks stay refused on both allowance paths", func(t *testing.T) {
			const ask = ":::ask{urgency=\"med\"}\nWhich transport?\n\n- A: first\n- B: second\n:::"
			ordinaryFiller := strings.Repeat(strings.Repeat("x", 30000)+"\n\n", 36) + "end"
			for _, row := range []struct {
				name      string
				body      string
				overBytes bool
			}{
				{"alone past units", ask + "\n\n" + partySource, false},
				{"BOM tilde-fenced ask past units", "\ufeff~~~\n" + ask + "\n~~~\n\n" + partySource, false},
				{"alone past bytes with ordinary blocks", ask + "\n\n" + ordinaryFiller, true},
				{"BOM tilde-fenced ask past bytes with ordinary blocks", "\ufeff~~~\n" + ask + "\n~~~\n~~~\n\n" + ordinaryFiller, true},
			} {
				t.Run(row.name, func(t *testing.T) {
					raw := noticeEditJSON(t, rig.input(row.body))
					blocks := itemblocks.Split(row.body)
					maxUnits := 0
					for _, block := range blocks {
						maxUnits = max(maxUnits, text.Units16(block.Text))
					}
					if row.overBytes {
						if len(raw) <= ordinaryBytes || len(raw) > physicalBytes || len(blocks) > 32768 || maxUnits > 32000 {
							t.Fatalf("over-bytes ask fixture has %d bytes, %d blocks, largest %d units", len(raw), len(blocks), maxUnits)
						}
					} else {
						if len(raw) > ordinaryBytes || maxUnits <= 32000 {
							t.Fatalf("over-units ask fixture has %d bytes, largest %d units", len(raw), maxUnits)
						}
					}
					for route := range routes {
						t.Run(routes[route].name, func(t *testing.T) {
							refused(t, ordinaryRoot.ID, http.StatusBadRequest, "DECISION_BLOCK_IN_BODY", func() *httptest.ResponseRecorder {
								response, _ := send(t, route, ordinaryRoot.ID, "notice-daemon-no-status", "", raw, "")
								return response
							})
						})
					}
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
				var decision *itemblocks.DecisionBlock
				if err := itemblocks.CheckDecisionBlocks("body", body); !errors.As(err, &decision) {
					t.Fatalf("submitted-source decision fixture holds no card: %v", err)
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
		above := noticeEditJSON(t, rig.input(strings.Repeat("x", physicalBytes-len(wire)+1)+byteSource))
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

func partyLines(form, lead string, total, items int) string {
	var lines strings.Builder
	for total > 0 {
		count := min(total, items)
		lines.WriteString(lead + strings.TrimSuffix(strings.Repeat(form+" ", count), " ") + "\n\n")
		total -= count
	}
	return lines.String()
}

func nearElementLimitNotices() (x, y string) {
	const marker = "\n\n<!-- legion-outbox:7 -->"
	x = partyLines("<dispatch://role/a>", "- ", 15000, 1400) +
		partyLines(`dispatch\://role/a`, "- ", 25000, 1400) +
		"```\ncode" + marker
	y = partyLines(`<dispatch\://role/a>`, "", 30000, 1400) +
		strings.Repeat("x", 20000) + "\n```dispatch://role/a\ncode " + strings.Repeat("x", 13000) + marker
	return x, y
}

func nearElementLimitStored() (x, y string) {
	const marker = "\n\n<!-- legion-outbox:7 -->"
	x = partyLines(`<dispatch\://role/a>`, "- ", 15000, 1400) +
		partyLines(`dispatch\://role/a`, "- ", 25000, 1400) +
		"```\ncode" + marker
	y = partyLines(`<dispatch\://role/a>`, "", 30000, 1400) +
		strings.Repeat("x", 20000) + "\n```dispatch\\://role/a\ncode " + strings.Repeat("x", 13000) + marker
	return x, y
}

func TestANoticeNearTheElementLimitKeepsAuthorCorrections(t *testing.T) {
	t.Parallel()
	rig := newNoticeReceiverRig(t)
	seedExec(t, rig.database, "make the notice project private", `update projects set owner='alice',visibility='private' where key='TEST'`)
	ordinaryPath := "/api/v1/issues/" + rig.issue + "/comments"
	sessionResponse := rig.serve(rig.caller.presenting(t, http.MethodPost, ordinaryPath, "notice-session", map[string]any{"body": "session's original"}))
	requireNoticeAnswer(t, sessionResponse, http.StatusCreated, "")
	ordinarySession := decodeBody[model.Comment](t, sessionResponse)
	seedExec(t, rig.database, "close the private issue", `update issues set status='done',closed_at=now() where key=$1`, rig.issue)

	rawX, rawY := nearElementLimitNotices()
	storedX, storedY := nearElementLimitStored()
	for _, row := range []struct {
		name   string
		raw    string
		stored string
		bytes  int
		blocks int
		units  int
	}{
		{"X", rawX, storedX, 790121, 2, 790085},
		{"Y", rawY, storedY, 663076, 24, 33028},
	} {
		t.Run(row.name, func(t *testing.T) {
			if len(row.stored) != row.bytes {
				t.Fatalf("stored %s has %d bytes, want %d", row.name, len(row.stored), row.bytes)
			}
			blocks := itemblocks.Split(row.stored)
			maxUnits := 0
			for _, block := range blocks {
				maxUnits = max(maxUnits, text.Units16(block.Text))
			}
			if len(blocks) != row.blocks || maxUnits != row.units {
				t.Fatalf("stored %s has %d blocks and largest %d units, want %d and %d", row.name, len(blocks), maxUnits, row.blocks, row.units)
			}
			if strings.Count(row.stored, "code") != 1 {
				t.Fatalf("stored %s contains %d copies of code, want 1", row.name, strings.Count(row.stored, "code"))
			}
			edited := strings.Replace(row.stored, "code", "edit", 1)
			if len(edited) != len(row.stored) || edited == row.stored {
				t.Fatal("edited fixture is not one equal-length word substitution")
			}
			for _, candidate := range []string{row.stored, edited} {
				var capErr *itemblocks.CapExceeded
				if err := itemblocks.Check("body", candidate); !errors.As(err, &capErr) {
					t.Fatalf("ordinary Check(%s) = %v, want CapExceeded", row.name, err)
				}
				if err := itemblocks.CheckDecisionBlocks("body", candidate); err != nil {
					t.Fatalf("CheckDecisionBlocks(%s) = %v, want nil", row.name, err)
				}
			}
			created := rig.send("notice-daemon-no-status", "", rig.input(row.raw))
			requireNoticeAnswer(t, created, http.StatusCreated, "")
			comment := decodeBody[model.Comment](t, created)
			if comment.Body != row.stored || comment.Author.ID != "legion-daemon:TEST" {
				t.Fatalf("notice %s did not store the independent expected source and daemon author", row.name)
			}
			editPath := "/api/v2/comments/" + comment.ID
			for _, body := range []string{row.stored, edited} {
				response := rig.serve(rig.raw(http.MethodPatch, editPath, "notice-daemon-no-status", "", noticeEditJSON(t, rig.input(body))))
				requireNoticeAnswer(t, response, http.StatusOK, "")
				if got := decodeBody[model.Comment](t, response).Body; got != body {
					t.Fatalf("daemon edit of %s did not return the exact submitted source", row.name)
				}
				requireNoticeEditSource(t, rig, comment.ID, body)
			}
			sessionEditPath := "/api/v2/comments/" + ordinarySession.ID
			for _, body := range []string{row.stored, edited} {
				before := noticeEditFingerprint(t, rig, ordinarySession.ID)
				response := rig.serve(rig.raw(http.MethodPatch, sessionEditPath, "notice-session", "", noticeEditJSON(t, map[string]any{"body": body})))
				requireNoticeAnswer(t, response, http.StatusBadRequest, "CAP_EXCEEDED")
				if after := noticeEditFingerprint(t, rig, ordinarySession.ID); after != before {
					t.Fatalf("refused ordinary-session edit of %s changed persisted state", row.name)
				}
			}
		})
	}
}
