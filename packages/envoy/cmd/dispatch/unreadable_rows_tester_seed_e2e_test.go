//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testwait"
)

var unreadableQuotes = []string{"amber", "birch", "cedar", "dune"}

func unreadableMergeBaseForm(t *testing.T, server *e2eServer, keys ...string) {
	t.Helper()
	literal := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	for _, key := range keys {
		server.exec(t, "the merge base's form of key "+key, `do $$
			declare
				kept_keys text[] := array[`+literal(key)+`, `+literal(strconv.Quote(key))+`];
			begin
				if not exists (select 1 from request_keys where idempotency_key = any(kept_keys) and status is not null) then
					raise exception 'no answer is kept under %', kept_keys;
				end if;
				if exists (select 1 from information_schema.columns
					where table_schema = current_schema() and table_name = 'request_keys' and column_name = 'answered_before_read_check') then
					execute format('update request_keys set answered_before_read_check = default where idempotency_key = any(%L)', kept_keys);
				end if;
			end $$`)
	}
}

func unreadablePrefixed(t *testing.T, of string) string {
	t.Helper()
	if !unreadableUUID.MatchString(of) || len(of) != 36 {
		t.Fatalf("%q is no canonical uuid", of)
	}
	of = strings.ToLower(of)
	const digits = "0123456789abcdef"
	for index := 9; index < len(of); index++ {
		if at := strings.IndexByte(digits, of[index]); at >= 0 && at < len(digits)-1 {
			return of[:index] + digits[at+1:at+2] + of[index+1:]
		}
	}
	t.Fatalf("%s holds no digit past its first eight to raise", of)
	return ""
}

func unreadableShortIDs(t *testing.T, hidden, readable string) (both, hiddenOnly, none string) {
	t.Helper()
	if len(hidden) != len(readable) || hidden[:8] != readable[:8] {
		t.Fatalf("%s and %s share no first eight hex digits", hidden, readable)
	}
	differ := 8
	for differ < len(hidden) && hidden[differ] == readable[differ] {
		differ++
	}
	if differ == len(hidden) {
		t.Fatalf("%s is %s", hidden, readable)
	}
	return hidden[:8], hidden[:differ+1], hidden[:differ] + unreadableOtherDigit(hidden[differ], readable[differ])
}

func unreadableOtherDigit(taken ...byte) string {
	for _, digit := range []byte("0123456789abcdef") {
		if !strings.ContainsRune(strings.ToLower(string(taken)), rune(digit)) {
			return string(digit)
		}
	}
	return ""
}

func unreadableGrant(t *testing.T, server *e2eServer, project string) {
	t.Helper()
	server.exec(t, "the access list's row of "+project+" naming "+e2ePerson,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)
		on conflict do nothing`,
		project, e2ePerson, `{"kind":"user","id":"`+unreadableOwner+`"}`)
}

func unreadableProbe(t *testing.T, rows []unreadableRow) string {
	t.Helper()
	for index, route := range unreadableRoutes {
		if route.seed == unreadableComment {
			return rows[index].id
		}
	}
	t.Fatal("no route takes a plain comment for the proof to read")
	return ""
}

func (p *unreadableProof) seedIssue(t *testing.T, project, childProject, title string) (string, []unreadableRow) {
	t.Helper()
	type created struct {
		Key string `json:"key"`
	}
	key := openAPILiveJSON[created](t, p.create(t, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": unreadableSpec, "force": true,
	})).Key
	p.create(t, "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": "verification.md", "content": unreadableVerification})
	child := openAPILiveJSON[created](t, p.create(t, "/api/v1/issues", map[string]any{
		"project": childProject, "title": title + ", checked by its parent", "parent": key, "force": true,
	})).Key
	rows := make([]unreadableRow, len(unreadableRoutes))
	quotes := 0
	for index, route := range unreadableRoutes {
		var id string
		switch route.seed {
		case unreadableComment, unreadableResolved:
			id = unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "The comment of the " + route.label + " row."}))
			if route.seed == unreadableResolved {
				p.send(t, p.owner, http.MethodPost, "/api/v1/comments/"+id+"/resolve", nil, "").require(t, http.StatusOK, "")
			}
		case unreadableSuggestion:
			if quotes == len(unreadableQuotes) {
				t.Fatalf("the spec holds %d words to suggest over, and the routes take more", len(unreadableQuotes))
			}
			quote := unreadableQuotes[quotes]
			quotes++
			id = unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/comments", map[string]any{
				"body":       "The suggestion of the " + route.label + " row.",
				"anchor":     map[string]any{"artifact": "spec", "quote": quote},
				"suggestion": map[string]any{"replace_with": strings.ToUpper(quote)},
			}))
		case unreadableMessage:
			id = unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/messages", map[string]any{"body": "The message of the " + route.label + " row."}))
		case unreadableResult:
			id = p.recordResult(t, key, route.label)
		case unreadablePrivateCheck:
			id = p.recordResult(t, child, route.label)
		case unreadableAsk:
			id = unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": "Does the " + route.label + " row stay hidden?",
				"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
			}))
		default:
			t.Fatalf("route %s takes no row the proof seeds (%d)", route.label, route.seed)
		}
		rows[index] = unreadableRow{id: id}
		if route.ifMatch {
			rows[index].etag = p.bodyTag(t, id)
		}
	}
	return key, rows
}

type unreadableLater struct {
	checkSecret, retractedSecret, ownSecret                                                            [2]string
	ownSecretBrowser, ownSecretPersonal, ownSecretRetracted                                            [2]string
	checkPrivate, ownPublic, ownerRetracted, otherSession                                              [2]string
	retractedPublic, reply, open, accepted, answered, resolved, notOpen, closedAsk, approval, authored string
	direct, settled                                                                                    string
	unmade                                                                                             map[string]string
	approvals, approvalAnswers                                                                         [4]string
	keptPersonal, keptBrowser                                                                          []unreadableRow
	keptBrowserStatus                                                                                  []int
	keptRetracted, keptReply                                                                           string
	shortPublicApproval, shortPrivateApproval, privateApproval                                         string
}

func (p *unreadableProof) seedLater(t *testing.T, browser, personal unreadableCaller) unreadableLater {
	t.Helper()
	later := unreadableLater{unmade: map[string]string{}, keptBrowserStatus: make([]int, len(unreadableRoutes))}
	owned := func(method, path, body string, status int) {
		p.send(t, p.owner, method, path, nil, body).require(t, status, "")
	}
	retract := func(id string) {
		owned(http.MethodPost, "/api/v1/results/"+id+"/retract", `{"reason":"The owner retracts it before the proof."}`, http.StatusCreated)
	}
	secretCheck, _ := p.issue(t, unreadableSecret, "", "A check of the secret project", true)
	secretChild, _ := p.issue(t, unreadablePublic, secretCheck, "A public child checked in the secret project", false)
	publicCheck, _ := p.issue(t, unreadablePublic, "", "A check of the public project", true)
	publicChild, _ := p.issue(t, unreadableSecret, publicCheck, "A secret child checked in the public project", false)
	privateCheck, _ := p.issue(t, unreadablePrivate, "", "A check of the private project", true)
	privateChild, _ := p.issue(t, unreadablePublic, privateCheck, "A public child checked in the private project", false)
	for v, version := range []string{"v1", "v2"} {
		later.checkSecret[v] = p.recordResult(t, secretChild, "check-secret-"+version)
		later.retractedSecret[v] = p.recordResult(t, secretCheck, "retracted-secret-"+version)
		retract(later.retractedSecret[v])
		later.ownSecret[v] = p.recordResult(t, publicChild, "own-secret-"+version)
		later.checkPrivate[v] = p.recordResult(t, privateChild, "check-private-"+version)
		later.ownSecretBrowser[v] = p.recordResult(t, publicChild, "own-secret-browser-"+version)
		later.ownSecretPersonal[v] = p.recordResult(t, publicChild, "own-secret-personal-"+version)
		later.ownSecretRetracted[v] = p.recordResult(t, publicChild, "own-secret-retracted-"+version)
		retract(later.ownSecretRetracted[v])
		later.ownPublic[v] = p.recordResult(t, publicCheck, "own-public-"+version)
		later.ownerRetracted[v] = p.recordResult(t, publicCheck, "owner-retracted-"+version)
		retract(later.ownerRetracted[v])
		later.otherSession[v] = p.recordResult(t, publicCheck, "other-session-"+version)
	}
	later.retractedPublic = p.recordResult(t, secretChild, "retracted-public")
	retract(later.retractedPublic)

	order, _ := p.issue(t, unreadableSecret, "", "Rows whose rules read the stored row", false)
	root := p.comment(t, order, map[string]any{"body": "The thread root of the proof's reply."})
	later.reply = p.comment(t, order, map[string]any{"body": "The proof's reply.", "reply_to": root})
	later.open = p.comment(t, order, map[string]any{"body": "A thread the proof leaves open."})
	later.accepted = p.comment(t, order, map[string]any{
		"body":       "A suggestion the owner accepts.",
		"anchor":     map[string]any{"artifact": "spec", "quote": unreadableQuotes[0]},
		"suggestion": map[string]any{"replace_with": strings.ToUpper(unreadableQuotes[0])},
	})
	owned(http.MethodPost, "/api/v1/comments/"+later.accepted+"/accept", "", http.StatusOK)
	later.settled = p.comment(t, order, map[string]any{"body": "A thread the owner resolves before the proof."})
	owned(http.MethodPost, "/api/v1/comments/"+later.settled+"/resolve", "", http.StatusOK)
	later.answered = p.ask(t, order, "Does the proof's answered ask stay hidden?")
	owned(http.MethodPost, "/api/v1/asks/"+later.answered+"/answer", `{"selected":["Yes"],"expected_edited_at":null}`, http.StatusOK)
	later.resolved = p.ask(t, order, "Does the proof's resolved ask stay hidden?")
	later.notOpen = p.ask(t, order, "Does the proof's settled ask stay hidden?")
	for _, id := range []string{later.resolved, later.notOpen} {
		owned(http.MethodPost, "/api/v1/asks/"+id+"/resolve", `{"kind":"resolved","reason":"The owner settles it before the proof."}`, http.StatusOK)
	}
	closed, _ := p.issue(t, unreadableSecret, "", "An issue the owner closes", false)
	later.closedAsk = p.ask(t, closed, "Does the proof's ask of a closed issue stay hidden?")
	if answer := p.send(t, p.owner, http.MethodPatch, "/api/v1/issues/"+closed, nil, `{"status":"done"}`); answer.status != http.StatusOK {
		later.closedAsk, later.unmade["closed"] = "", unreadableUnmade(answer)
	}
	_, spec := p.issue(t, unreadableSecret, "", "A spec whose approval the owner asks", false)
	later.approval, later.unmade["approval"] = p.approval(t, spec)
	authored := p.send(t, browser, http.MethodPost, "/api/v1/issues/"+order+"/comments", nil,
		`{"body":"A comment e2ePerson writes while the project is public."}`)
	authored.require(t, http.StatusCreated, "")
	later.authored = unreadableID(t, authored)
	direct := p.send(t, p.owner, http.MethodPost, "/api/v1/agents/"+unreadableOwnerSession+"/messages", nil,
		`{"body":"The owner's direct message to its own session.","delivery":"btw"}`)
	if direct.status == http.StatusCreated {
		later.direct = unreadableID(t, direct)
	} else {
		later.unmade["direct"] = unreadableUnmade(direct)
	}
	for at := range later.approvals {
		_, spec := p.issue(t, unreadablePrivate, "", "A private spec whose approval request an approve-only token answers as missing, "+strconv.Itoa(at), false)
		later.approvals[at], later.approvalAnswers[at] = p.approval(t, spec)
	}
	_, privateSpec := p.issue(t, unreadablePrivate, "", "A private spec whose approval request the approve-only token sends in read order", false)
	later.privateApproval, later.unmade["private-approval"] = p.approval(t, privateSpec)
	later.shortPublicApproval, later.shortPrivateApproval, later.unmade["short-approval"] = p.shortApprovals(t)
	_, later.keptPersonal = p.seedIssue(t, unreadableKept, unreadablePublic, "Rows the personal token keys while public")
	_, later.keptBrowser = p.seedIssue(t, unreadableKept, unreadablePublic, "Rows the browser keys while public")
	for index, route := range unreadableRoutes {
		if !route.keepsKeys() {
			continue
		}
		for _, kept := range []struct {
			by     string
			caller unreadableCaller
			row    unreadableRow
		}{{"personal", personal, later.keptPersonal[index]}, {"browser", browser, later.keptBrowser[index]}} {
			key := unreadableKeptKey(route, kept.by)
			answer := p.writeKeyed(t, route, kept.caller, kept.row.id, kept.row.etag, key, route.bodyFor(t, kept.caller))
			t.Logf("%s by the %s while %s is public, under its key: %d %s", route.name(), kept.by, unreadableKept, answer.status, errorCodeOf(string(answer.body)))
			if kept.by == "browser" {
				later.keptBrowserStatus[index] = answer.status
			}
			missing := p.writeKeyed(t, route, kept.caller, unreadableMissingID, kept.row.etag, key+"-missing", route.bodyFor(t, kept.caller))
			t.Logf("%s by the %s while %s is public, for an id no row holds, under its own key: %d %s", route.name(), kept.by, unreadableKept, missing.status, errorCodeOf(string(missing.body)))
		}
	}
	for _, refused := range unreadableRefusedBodies {
		for index, route := range unreadableRoutes {
			if route.label != refused.label {
				continue
			}
			route.body = refused.body
			row, key := later.keptPersonal[index], unreadableRefusedKey(route)
			for _, sent := range []struct{ id, key string }{{row.id, key}, {unreadableMissingID, key + "-missing"}} {
				answer := p.writeKeyed(t, route, personal, sent.id, row.etag, sent.key, route.bodyFor(t, personal))
				t.Logf("%s by the personal token while %s is public, with a body its worker refuses, under %s: %d %s",
					route.name(), unreadableKept, sent.key, answer.status, errorCodeOf(string(answer.body)))
			}
		}
	}
	keep, _ := p.issue(t, unreadableKept, "", "Rows the browser is refused after it reads them", true)
	later.keptRetracted = p.recordResult(t, keep, "kept-retracted")
	retract(later.keptRetracted)
	keptRoot := p.comment(t, keep, map[string]any{"body": "The thread root of the browser's reply."})
	later.keptReply = p.comment(t, keep, map[string]any{"body": "The reply the browser reopens.", "reply_to": keptRoot})
	return later
}

type unreadableShort struct {
	kind, hidden, readable, unmade string
	labels                         []string
}

func (p *unreadableProof) seedShort(t *testing.T, issue, direct string) []unreadableShort {
	t.Helper()
	author := `{"kind":"user","id":"` + unreadableOwner + `"}`
	const slug, name = "unreadable-rows-png", "unreadable-rows.png"
	message := unreadableShort{kind: "message", hidden: direct, labels: []string{"v1-message-edit", "v2-message-edit"}}
	if direct == "" {
		message.unmade = "the owner's direct message was not made"
	} else {
		message.readable = unreadablePrefixed(t, direct)
		if err := unreadableTryExec(t, p.server, unreadableStatement{
			`insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			[]any{message.readable, issue, author, "A message of the public issue that a short id names."},
		}); err != nil {
			message.unmade = "the public issue's message: " + err.Error()
		}
	}
	fileErr := unreadableTryExec(t, p.server,
		unreadableStatement{`insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, $2, $3, 'image', jsonb_build_object('kind', 'session', 'id', $1::text))`,
			[]any{unreadableOwnerSession, slug, name}},
		unreadableStatement{`insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
			select id, 1, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64), jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $1::text))
			from artifacts where session_id = $1 and slug = $2`,
			[]any{unreadableOwnerSession, slug}})

	comment := unreadableShort{kind: "comment", labels: []string{"v1-comment-edit", "v2-comment-edit"}}
	comment.readable = p.comment(t, issue, map[string]any{"body": "A remark of the public issue that a short id names."})
	comment.hidden = unreadablePrefixed(t, comment.readable)
	ask := unreadableShort{kind: "ask", labels: []string{"v1-ask-edit", "v2-ask-edit"}}
	ask.readable = p.ask(t, issue, "Which way, named by a short id?")
	p.send(t, p.owner, http.MethodPost, "/api/v1/asks/"+ask.readable+"/resolve", nil,
		`{"kind":"resolved","reason":"The owner settles it before the proof."}`).require(t, http.StatusOK, "")
	ask.hidden = unreadablePrefixed(t, ask.readable)
	if fileErr != nil {
		comment.unmade = "the file of the owner's conversation: " + fileErr.Error()
		ask.unmade = comment.unmade
		return []unreadableShort{message, comment, ask}
	}
	if err := unreadableTryExec(t, p.server, unreadableStatement{
		`insert into comments (id, artifact_id, author, body) select $1::uuid, id, $3::jsonb, $4 from artifacts where session_id = $2 and slug = $5`,
		[]any{comment.hidden, unreadableOwnerSession, author, "A remark on the conversation's file.", slug},
	}); err != nil {
		comment.unmade = "the comment on the file of the owner's conversation: " + err.Error()
	}
	if err := unreadableTryExec(t, p.server,
		unreadableStatement{
			`insert into asks (id, artifact_id, author, question, options)
			select $1::uuid, id, $3::jsonb, $4, $5::jsonb from artifacts where session_id = $2 and slug = $6`,
			[]any{ask.hidden, unreadableOwnerSession, author, "Which way, on the conversation's file?", `[{"label":"Yes"},{"label":"No"}]`, slug},
		},
		unreadableStatement{
			`insert into events (artifact_id, seq, type, actor, payload, notify)
			select file.id, (select coalesce(max(seq), 0) + 1 from events where artifact_id = file.id), 'ask.opened', $3::jsonb, jsonb_build_object('id', $1::text), false
			from artifacts file where file.session_id = $2 and file.slug = $4`,
			[]any{ask.hidden, unreadableOwnerSession, author, slug},
		},
	); err != nil {
		ask.unmade = "the ask on the file of the owner's conversation: " + err.Error()
	}
	return []unreadableShort{message, comment, ask}
}

type unreadableStatement struct {
	sql  string
	args []any
}

func unreadableTryExec(t *testing.T, server *e2eServer, statements ...unreadableStatement) error {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), server.process.databaseURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	return pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
		for _, statement := range statements {
			if _, err := tx.Exec(t.Context(), statement.sql, statement.args...); err != nil {
				return fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement.sql), " "), err)
			}
		}
		return nil
	})
}

func unreadableRetractions(t *testing.T, server *e2eServer, id string) string {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), server.process.databaseURL)
	if err != nil {
		t.Fatalf("connect to the process's database to read the retractions of %s: %v", id, err)
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(t.Context(), `select row_to_json(r)::text from check_result_retractions r
		where result_id = $1 order by created_at`, id)
	if err != nil {
		t.Fatalf("read the retractions of %s: %v", id, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the retractions of %s: %v", id, err)
	}
	return strings.Join(lines, "\n")
}

func (p *unreadableProof) issue(t *testing.T, project, parent, title string, verified bool) (string, string) {
	t.Helper()
	fields := map[string]any{"project": project, "title": title, "spec": unreadableSpec, "force": true}
	if parent != "" {
		fields["parent"] = parent
	}
	type created struct {
		Key  string `json:"key"`
		Spec string `json:"primary_artifact_id"`
	}
	issue := openAPILiveJSON[created](t, p.create(t, "/api/v1/issues", fields))
	if issue.Key == "" || issue.Spec == "" {
		t.Fatalf("the issue %q of %s was answered with no key or no spec", title, project)
	}
	if verified {
		p.create(t, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "verification.md", "content": unreadableVerification})
	}
	return issue.Key, issue.Spec
}

func (p *unreadableProof) comment(t *testing.T, key string, fields map[string]any) string {
	t.Helper()
	return unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/comments", fields))
}

func (p *unreadableProof) ask(t *testing.T, key, question string) string {
	t.Helper()
	return unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}))
}

func (p *unreadableProof) approval(t *testing.T, spec string) (string, string) {
	t.Helper()
	answer := p.send(t, p.owner, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", nil, "")
	type requested struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}
	var made requested
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &made) != nil || made.Ask.ID == "" {
		return "", unreadableUnmade(answer)
	}
	return made.Ask.ID, ""
}

func (p *unreadableProof) shortApprovals(t *testing.T) (public, private, unmade string) {
	t.Helper()
	_, publicSpec := p.issue(t, unreadablePublic, "", "A public spec whose approval request shares a short id with a private one", false)
	_, privateSpec := p.issue(t, unreadablePrivate, "", "A private spec whose approval request shares a short id with a public one", false)
	if public, unmade = p.approval(t, publicSpec); public == "" {
		return "", "", unmade
	}
	requested, unmade := p.approval(t, privateSpec)
	if requested == "" {
		return "", "", unmade
	}
	private = unreadablePrefixed(t, public)
	if err := unreadableTryExec(t, p.server, unreadableStatement{
		`insert into asks select (jsonb_populate_record(null::asks, to_jsonb(a) || jsonb_build_object('id', $2::text))).* from asks a where a.id = $1::uuid`,
		[]any{requested, private},
	}); err != nil {
		return "", "", "the copy " + private + " of the private approval request " + requested + ": " + err.Error()
	}
	return public, private, ""
}

func unreadableUnmade(answer serviceDescReply) string {
	return answer.request + " answered " + strconv.Itoa(answer.status) + ": " + string(answer.body)
}

func (p *unreadableProof) recordResult(t *testing.T, key, label string) string {
	t.Helper()
	path := "/api/v1/issues/" + key + "/results"
	body := unreadableJSON(t, map[string]any{
		"check": unreadableCheck, "verdict": "pass", "commit": unreadableCommit, "observed": "The result of the " + label + " row.",
		"negative_control": "Remove the row's read check from its worker: the two answers differ.",
	})
	answer := testwait.Until(t, "a result of "+unreadableCheck+" on "+key+" to be recorded", func() (serviceDescReply, bool) {
		answer := p.send(t, p.owner, http.MethodPost, path, nil, body)
		return answer, answer.status != http.StatusBadRequest || errorCodeOf(string(answer.body)) != "UNKNOWN_CHECK"
	})
	answer.require(t, http.StatusCreated, "")
	type recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	id := openAPILiveJSON[recorded](t, answer).Result.ID
	if id == "" {
		t.Fatalf("%s answered no result id: %.512s", answer.request, answer.body)
	}
	return id
}

func (p *unreadableProof) bodyTag(t *testing.T, id string) string {
	t.Helper()
	path := "/api/v2/comments/" + id + "/body"
	return testwait.Until(t, "the blocks of comment "+id+" to be indexed", func() (string, bool) {
		answer := p.send(t, p.owner, http.MethodGet, path, nil, "")
		answer.require(t, http.StatusOK, "")
		type body struct {
			Indexed bool `json:"indexed"`
		}
		tag := answer.header.Get("ETag")
		return tag, tag != "" && openAPILiveJSON[body](t, answer).Indexed
	})
}

func unreadableConversationRetractions(t *testing.T, rig *e2eRig, servers [2]*e2eServer, hooks *dispatchProcess, client *http.Client) {
	t.Helper()
	required := []unreadableCaseID{
		{method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", arm: "retracted", caller: "person-broker",
			relationship: "conversation-readable/person-broker/own-session-ask", rowKind: "ask", bodyForm: "valid", idForm: "full", keyMode: unreadableKeyNever, comparison: "admitted/head-base"},
		{method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", arm: "retracted", caller: "person-broker",
			relationship: "conversation-readable/person-broker/own-session-block-ask", rowKind: "block-ask", bodyForm: "valid", idForm: "full", keyMode: unreadableKeyNever, comparison: "admitted/head-base"},
		{method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", arm: "retracted", caller: "restricted-person-broker",
			relationship: "supplementary/restricted-person-broker/ask-participant", rowKind: "ask", bodyForm: "valid", idForm: "full", keyMode: unreadableKeyNever, comparison: "admitted/head-base"},
		{method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", arm: "retracted", caller: "restricted-person-broker",
			relationship: "supplementary/restricted-person-broker/block-ask-participant", rowKind: "block-ask", bodyForm: "valid", idForm: "full", keyMode: unreadableKeyNever, comparison: "admitted/head-base"},
	}
	plan := []struct {
		member string
		block  bool
		id     unreadableCaseID
	}{
		{member: "full", block: false},
		{member: "full", block: true},
		{member: "restricted", block: false},
		{member: "restricted", block: true},
	}
	offered := make(map[unreadableCaseID]int, len(plan))
	for index := range plan {
		entry := &plan[index]
		rowKind := "ask"
		if entry.block {
			rowKind = "block-ask"
		}
		caller := "person-broker"
		relationship := "conversation-readable/person-broker/own-session-" + rowKind
		switch entry.member {
		case "full":
		case "restricted":
			caller = "restricted-person-broker"
			relationship = "supplementary/restricted-person-broker/" + rowKind + "-participant"
		default:
			t.Fatalf("conversation-retractions offered plan has unsupported member kind %q", entry.member)
		}
		entry.id = unreadableCaseID{
			method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", arm: "retracted", caller: caller,
			relationship: relationship, rowKind: rowKind, bodyForm: "valid", idForm: "full", keyMode: unreadableKeyNever, comparison: "admitted/head-base",
		}
		offered[entry.id]++
	}
	if err := unreadableCasesComplete(required, offered); err != nil {
		t.Fatalf("conversation-retractions offered plan: %v", err)
	}
	selected := make([]unreadableCaseID, 0, len(plan))
	observed := map[unreadableCaseID]int{}
	t.Cleanup(func() {
		if err := unreadableCasesComplete(selected, observed); err != nil {
			t.Errorf("conversation-retractions selected cases: %v", err)
		}
		t.Logf("conversation-retractions: %d required cases, %d offered cases, %d selected cases, %d terminal identities", len(required), len(plan), len(selected), len(observed))
	})
	var members []string
	for _, entry := range plan {
		if !slices.Contains(members, entry.member) {
			members = append(members, entry.member)
		}
	}
	registered := make(map[unreadableCaseID]int, len(plan))
	for _, member := range members {
		for _, entry := range plan {
			if entry.member == member {
				registered[entry.id]++
			}
		}
	}
	if err := unreadableCasesComplete(required, registered); err != nil {
		t.Fatalf("conversation-retractions registered plan: %v", err)
	}
	for _, member := range members {
		t.Run(member, func(t *testing.T) {
			for _, entry := range plan {
				if entry.member != member {
					continue
				}
				id, block := entry.id, entry.block
				t.Run(id.rowKind, func(t *testing.T) {
					selected = append(selected, id)
					if servers[0].process.databaseURL == servers[1].process.databaseURL || hooks.databaseURL != servers[0].process.databaseURL {
						t.Fatal("conversation retractions require distinct head/base databases and the head's actual read hook")
					}
					var databases [2]*pgx.Conn
					const grantsSQL = `select coalesce(jsonb_agg(to_jsonb(g) order by project_key), '[]'::jsonb)::text
						from project_access g where principal_kind = 'person' and principal = $1`
					for index, server := range servers {
						conn, err := pgx.Connect(t.Context(), server.process.databaseURL)
						if err != nil {
							t.Fatal(err)
						}
						databases[index] = conn
						var originalMember, originalGrants string
						var private int
						if err := conn.QueryRow(t.Context(), `select member_kind,
							(select count(*) from projects where visibility = 'private') from people where email = $1`,
							e2ePerson).Scan(&originalMember, &private); err != nil {
							conn.Close(context.Background())
							t.Fatal(err)
						}
						if err := conn.QueryRow(t.Context(), grantsSQL, e2ePerson).Scan(&originalGrants); err != nil {
							conn.Close(context.Background())
							t.Fatal(err)
						}
						t.Cleanup(func() {
							defer conn.Close(context.Background())
							if _, err := conn.Exec(context.Background(), `update people set member_kind = $2 where email = $1`, e2ePerson, originalMember); err != nil {
								t.Errorf("restore conversation member kind on side %d: %v", index, err)
							}
							var grants string
							if err := conn.QueryRow(context.Background(), grantsSQL, e2ePerson).Scan(&grants); err != nil {
								t.Errorf("read conversation grants on side %d: %v", index, err)
							} else if grants != originalGrants {
								t.Errorf("conversation retractions changed unrelated grants on side %d: before=%s after=%s", index, originalGrants, grants)
							}
						})
						if private < 1 {
							t.Fatalf("conversation retractions side %d requires private projects, got %d", index, private)
						}
						t.Logf("conversation-retractions precondition side=%d private_projects=%d original_member_kind=%s actual_project_grants=%s", index, private, originalMember, originalGrants)
					}
					token := "unreadable-rows-conversation-retractions-" + e2eRandom(t)
					rig.broker.Says(token, ciphertoken.Introspection{
						Active: true, Session: unreadablePersonSession, Person: e2ePerson,
						ProjectScope: ciphertoken.ProjectScopePerson, Scope: "dispatch.write",
						ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
						ClientID: ciphertoken.ExchangeClientID, Thumbprint: rig.agent.JKT(),
					})
					caller := unreadableCaller{name: "person-broker", headers: func(t *testing.T, method, path string) http.Header {
						return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
					}}
					proofs := [2]*unreadableProof{{client: client, server: servers[0]}, {client: client, server: servers[1]}}
					hook := &unreadableProof{client: client, server: &e2eServer{process: hooks}}
					route := unreadableRouteNamed(t, "v1-ask-retract")
					body := route.bodyFor(t, caller)
					author := `{"kind":"session","id":"` + unreadableOwnerSession + `"}`
					var files [2]string
					for index, proof := range proofs {
						conn := databases[index]
						if _, err := conn.Exec(t.Context(), `update people set member_kind = $2 where email = $1`, e2ePerson, member); err != nil {
							t.Fatal(err)
						}
						identity := proof.send(t, caller, http.MethodGet, "/api/v2/me", nil, "")
						identity.require(t, http.StatusOK, "")
						me := openAPILiveJSON[struct {
							Kind         string   `json:"kind"`
							Person       string   `json:"person"`
							Session      *string  `json:"session"`
							Project      *string  `json:"project"`
							ProjectScope *string  `json:"project_scope"`
							Member       string   `json:"member_kind"`
							Scopes       []string `json:"scopes"`
						}](t, identity)
						t.Logf("conversation-retractions identity side=%d member_kind=%s body=%s", index, member, identity.body)
						if me.Kind != "agent" || me.Person != e2ePerson || me.Session == nil || *me.Session != unreadablePersonSession ||
							me.Project != nil || me.ProjectScope == nil || *me.ProjectScope != ciphertoken.ProjectScopePerson ||
							me.Member != member || len(me.Scopes) != 1 || me.Scopes[0] != "person" {
							t.Fatalf("side %d did not resolve the original person-broker credential class: %s", index, identity.body)
						}
						name := "conversation-retraction-" + member + "-" + e2eRandom(t) + ".txt"
						var form bytes.Buffer
						writer := multipart.NewWriter(&form)
						part, err := writer.CreateFormFile("file", name)
						if err == nil {
							_, err = part.Write([]byte("A file of the unreadable rows check.\n"))
						}
						if err == nil {
							err = writer.WriteField("name", name)
						}
						if err == nil {
							err = writer.Close()
						}
						if err != nil {
							t.Fatal(err)
						}
						path := "/api/v1/agents/" + unreadablePersonSession + "/artifacts"
						header := caller.headers(t, http.MethodPost, path)
						header.Set("Content-Type", writer.FormDataContentType())
						upload := proof.server.send(t, proof.server.caller, http.MethodPost, e2eCanonical+path, header, form.String())
						var uploaded struct {
							Artifact struct{ ID string } `json:"artifact"`
						}
						if upload.status != http.StatusCreated || json.Unmarshal(upload.body, &uploaded) != nil || uploaded.Artifact.ID == "" {
							t.Fatalf("side %d upload the member's own conversation file: %s", index, upload)
						}
						files[index] = uploaded.Artifact.ID
						var fileState string
						var owned bool
						if err := conn.QueryRow(t.Context(), `select to_jsonb(a)::text,
							a.session_id = $2 and a.issue_key is null and a.project_key is null
							and a.created_by->>'kind' = 'session' and a.created_by->>'id' = $2
							from artifacts a where a.id = $1::uuid`, files[index], unreadablePersonSession).Scan(&fileState, &owned); err != nil {
							t.Fatal(err)
						}
						t.Logf("conversation-retractions uploaded-file side=%d member_kind=%s status=%d owned=%t row=%s", index, member, upload.status, owned, fileState)
						if !owned {
							t.Fatalf("side %d upload is not the credential's own projectless conversation file", index)
						}
					}
					if files[0] == files[1] {
						t.Fatal("head and base must upload separate conversation files")
					}
					var rows, before, after [2]string
					prestate := "open"
					if block {
						prestate = "resolved"
					}
					for index, proof := range proofs {
						raw := e2eRandom(t)
						rows[index] = raw[:8] + "-" + raw[8:12] + "-4" + raw[13:16] + "-8" + raw[17:20] + "-" + raw[20:]
						if err := unreadableTryExec(t, proof.server,
							unreadableStatement{`insert into asks (id, artifact_id, author, question, options, block_artifact_id, block_id, state, resolution)
								values ($1::uuid, $2::uuid, $3::jsonb, 'Which conversation-file proof?', '[{"label":"Yes"},{"label":"No"}]'::jsonb,
								case when $4 then $2::uuid end, case when $4 then $1::text end,
								case when $4 then 'resolved' else 'open' end,
								case when $4 then '{"kind":"resolved","reason":"Settled before the prefix proof."}'::jsonb end)`,
								[]any{rows[index], files[index], author, block}},
							unreadableStatement{`insert into events (artifact_id, seq, type, actor, payload, notify)
								select $2::uuid, coalesce(max(seq), 0) + 1, 'ask.opened', $3::jsonb, jsonb_build_object('id', $1::text), false
								from events where artifact_id = $2::uuid`, []any{rows[index], files[index], author}},
						); err != nil {
							t.Fatal(err)
						}
						var valid bool
						if err := databases[index].QueryRow(t.Context(), `select to_jsonb(q)::text,
							q.issue_key is null and q.artifact_id = $2::uuid and q.author = $3::jsonb
							and q.state = $5 and q.answer is null
							and q.resolution is not distinct from case when $4 then '{"kind":"resolved","reason":"Settled before the prefix proof."}'::jsonb end
							and case when $4 then q.block_artifact_id = $2::uuid and q.block_id = $1::text
								else q.block_artifact_id is null and q.block_id is null end
							and a.session_id = $6 and a.issue_key is null and a.project_key is null
							from asks q join artifacts a on a.id = coalesce(q.artifact_id, q.block_artifact_id)
							where q.id = $1::uuid`, rows[index], files[index], author, block, prestate, unreadablePersonSession).Scan(&before[index], &valid); err != nil {
							t.Fatal(err)
						}
						t.Logf("conversation-retractions seeded case_id=%s side=%d member_kind=%s prestate=%s valid=%t row=%s", id.String(), index, member, prestate, valid, before[index])
						if !valid {
							t.Fatalf("side %d does not have the legacy own-session %s prestate", index, id.rowKind)
						}
					}
					for _, read := range []struct {
						id   string
						want bool
					}{{rows[0], true}, {unreadableMissingID, false}} {
						path := "/api/v2/_test/read-check/ask/" + read.id
						answer := hook.send(t, caller, http.MethodGet, path, nil, "")
						answer.require(t, http.StatusOK, "")
						admission := openAPILiveJSON[struct {
							Admitted *bool `json:"admitted"`
						}](t, answer)
						t.Logf("conversation-retractions admission case_id=%s row=%s body=%s", id.String(), read.id, answer.body)
						if admission.Admitted == nil || *admission.Admitted != read.want {
							t.Fatalf("actual head hook must admit the conversation ask and refuse a missing full UUID: %s", answer.body)
						}
					}
					var answers [2]serviceDescReply
					var codes, compared [2]string
					for index, proof := range proofs {
						answers[index] = proof.send(t, caller, route.method, route.path(rows[index]), nil, body)
						answer := answers[index]
						if err := databases[index].QueryRow(t.Context(), `select to_jsonb(q)::text from asks q where id = $1::uuid`, rows[index]).Scan(&after[index]); err != nil {
							t.Fatal(err)
						}
						codes[index] = errorCodeOf(string(answer.body))
						compared[index] = strings.ReplaceAll(string(answer.body), rows[index], "{id}")
						t.Logf("conversation-retractions response case_id=%s side=%d member_kind=%s admitted=true missing_admitted=false row_kind=%s prestate=%s row=%s status=%d code=%q body=%s state_before=%s state_after=%s",
							id.String(), index, member, id.rowKind, prestate, rows[index], answer.status, codes[index], answer.body, before[index], after[index])
						if answer.status < http.StatusOK || answer.status >= 600 || answer.status == http.StatusNotFound ||
							codes[index] == "ID_AMBIGUOUS" || codes[index] == "NOT_FOUND" || strings.HasSuffix(codes[index], "_NOT_FOUND") {
							t.Fatalf("side %d gave no admitted-row application answer: %d %s", index, answer.status, answer.body)
						}
						if answer.status >= http.StatusInternalServerError && (answer.status != http.StatusInternalServerError || codes[index] != "INTERNAL") {
							t.Fatalf("side %d gave an unsupported server failure: %d %s", index, answer.status, answer.body)
						}
						if answer.status >= http.StatusBadRequest && before[index] != after[index] {
							t.Fatalf("side %d refused the write but changed its stored ask", index)
						}
					}
					if answers[0].status != answers[1].status || codes[0] != codes[1] || compared[0] != compared[1] {
						t.Fatal("head/base conversation retraction answers differ under requested-ID-only substitution")
					}
					preservationOnly := answers[0].status == http.StatusInternalServerError
					if preservationOnly {
						t.Log("equal 500 INTERNAL preserves the unsupported baseline response only; neither mutation succeeded")
					}
					t.Logf("unreadable-native-terminal %s", unreadableJSON(t, map[string]any{
						"case_id": id.String(), "comparison": id.comparison, "key": "unkeyed", "member_kind": member,
						"admitted": true, "missing_admitted": false, "row_kind": id.rowKind, "prestate": prestate,
						"equal_500_internal_preservation_only": preservationOnly,
						"first":                                map[string]any{"row": rows[0], "status": answers[0].status, "code": codes[0], "body": string(answers[0].body), "state_before": before[0], "state_after": after[0]},
						"second":                               map[string]any{"row": rows[1], "status": answers[1].status, "code": codes[1], "body": string(answers[1].body), "state_before": before[1], "state_after": after[1]},
					}))
					observed[id]++
				})
			}
		})
	}
}
