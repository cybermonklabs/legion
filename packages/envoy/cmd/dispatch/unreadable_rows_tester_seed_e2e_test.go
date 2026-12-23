//go:build e2e

package main

// The proof's rows: those the owner writes through the routes while every project is public,
// those written in SQL where no route writes them (an access list's row, a key in the merge
// base's form, a short id's row as an older build left it), and the ids a subtest names them by.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unreadableQuotes are the words of unreadableSpec a suggestion row replaces, one a row.
var unreadableQuotes = []string{"amber", "birch", "cedar", "dune"}

// unreadableMergeBaseForm leaves each of keys the form a server built at the head's merge base with
// main leaves it in, on the row the head wrote for it: that server writes the claim's login,
// idempotency_key, request_digest, method and path (claimRequestKey) and the answer's status,
// headers and response with leased_at cleared (keyedAnswer's update), which the head writes alike,
// and knows no answered_before_read_check, which the head adds with the default false: that
// default is that server's row. Each key is the proof's own, kept by one login alone, and the head
// may store it as the header sent it, quoted, or as its value, so both are named. A key no answer
// was kept under fails the step.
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

// unreadablePrefixed is the id that is of with one hex digit made one greater: the first past its
// first eight that is not f. It so shares of's first eight hex digits, the shortest short id
// (mentions.IsIDPrefix), and sorts after of, so a list of the two is in one order on every run.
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

// unreadableShortIDs are the short ids of hidden and readable, two ids that share their first eight
// hex digits: both, those eight; hiddenOnly, hidden up to and with the first character the two
// differ in; and none, as long as hiddenOnly and differing from both ids in that character, which
// no row carries.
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

// unreadableOtherDigit is a lower-case hex digit that is none of taken.
func unreadableOtherDigit(taken ...byte) string {
	for _, digit := range []byte("0123456789abcdef") {
		if !strings.ContainsRune(strings.ToLower(string(taken)), rune(digit)) {
			return string(digit)
		}
	}
	return ""
}

// unreadableGrant names e2ePerson on project's access list, as the reader subtest does, where no
// row names them yet.
func unreadableGrant(t *testing.T, server *e2eServer, project string) {
	t.Helper()
	server.exec(t, "the access list's row of "+project+" naming "+e2ePerson,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)
		on conflict do nothing`,
		project, e2ePerson, `{"kind":"user","id":"`+unreadableOwner+`"}`)
}

// unreadableProbe is the id of the first plain comment of rows, the row a subtest reads to learn
// whether its callers read the rows' project: GET /api/v2/comments/{id}/followers answers a comment
// of a project its caller does not read as one that does not exist (readsProjectOf), and GET
// /api/v1/issues/{key} reads an issue by its key for every caller.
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

// seedIssue makes, as the owner, an issue of project with a spec and a Verification document, a
// child of it in childProject, and one row of it for each route, in the routes' order.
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

// unreadableLater are the rows of the subtests after "index", made by the owner, but the one comment
// e2ePerson writes, while every project is public. A result changed by a request has one row for
// each version: [0] for /api/v1, [1] for /api/v2.
type unreadableLater struct {
	// result-rows: a result of a public child whose check is a secret issue's, one of a secret issue
	// retracted already, and one of a secret child whose check is a public issue's; and results of
	// a secret child checked in the public project, for the browser and for the personal token, and
	// one retracted already, whose check's project each reads and whose own project it does not.
	checkSecret, retractedSecret, ownSecret                 [2]string
	ownSecretBrowser, ownSecretPersonal, ownSecretRetracted [2]string
	// result-readers: a result of a public child whose check is a private issue's, for the browser,
	// and a result of a public issue checked there, for the personal token; one of that issue the
	// owner retracted already, and one the shared agent token's session neither recorded nor claims.
	checkPrivate, ownPublic, ownerRetracted, otherSession [2]string
	// read-order, all of unreadableSecret: a public result checked there and retracted already, a
	// reply, an open thread, a suggestion accepted already, an ask answered, two resolved, one on a
	// closed issue, an approval request, and a comment e2ePerson's browser wrote.
	retractedPublic, reply, open, accepted, answered, resolved, notOpen, closedAsk, approval, authored string
	// direct is the owner's direct message to its own session. unmade is, by the read-order tag of
	// the row ("closed", "approval", "direct"), what the owner's request answered where it did not
	// make the row, whose subtest then fails on it alone.
	direct string
	unmade map[string]string
	// approvals are approval requests of unreadablePrivate, one for each answer of approve-readers,
	// and approvalAnswers what each request answered where it made none.
	approvals, approvalAnswers [4]string
	// keptPersonal and keptBrowser are unreadableKept's rows, one for each route, on which the
	// personal token and the browser sent their request under a key while the project was public
	// (unreadableKeptKey).
	keptPersonal, keptBrowser []unreadableRow
	// keptBrowserStatus is the status each route's request under the browser's kept key answered,
	// by the route's index: merge-base-keys takes the keys that kept a success.
	keptBrowserStatus []int
	// keptRetracted is a result of unreadableKept retracted already, and keptReply a reply there:
	// the browser, which reads that project once it is private, is refused each after the row's
	// read check.
	keptRetracted, keptReply string
}

// seedLater makes the later subtests' rows, and sends the requests whose keys kept-keys repeats.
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
	// A message of no issue, to the owner's session, which wrote in every private project: the
	// conversation rule admits a viewer to it only where that viewer sees each private project the
	// session's person sees (access.SessionContentClause), and no caller of e2ePerson's sees
	// unreadableSecret.
	direct := p.send(t, p.owner, http.MethodPost, "/api/v1/agents/"+unreadableOwnerSession+"/messages", nil,
		`{"body":"The owner's direct message to its own session.","delivery":"btw"}`)
	if direct.status == http.StatusCreated {
		later.direct = unreadableID(t, direct)
	} else {
		later.unmade["direct"] = unreadableUnmade(direct)
	}
	for at := range later.approvals {
		_, spec := p.issue(t, unreadablePrivate, "", "A spec whose approval an approve-only token answers, "+strconv.Itoa(at), false)
		later.approvals[at], later.approvalAnswers[at] = p.approval(t, spec)
	}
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
			// The same request for an id no row holds, sent under its own key, which the repeat of
			// the hidden row is held to where the route's own read check answers (a kept answer
			// replays alike for both); where the outer sight hold answers, it keeps no key.
			missing := p.writeKeyed(t, route, kept.caller, unreadableMissingID, kept.row.etag, key+"-missing", route.bodyFor(t, kept.caller))
			t.Logf("%s by the %s while %s is public, for an id no row holds, under its own key: %d %s", route.name(), kept.by, unreadableKept, missing.status, errorCodeOf(string(missing.body)))
		}
	}
	// The bodies the /api/v1 workers refuse before they read the row, which the personal token sends
	// under keys of their own (unreadableRefusedKey) to its row and for an id no row holds.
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

// unreadableShort is one kind's rows of short-ids and short-readers: a row e2ePerson's callers
// read and a row the conversation rule does not admit them to, whose ids share their first eight
// hex digits, the routes each short id is sent on, and what failed where a row was not made.
type unreadableShort struct {
	kind, hidden, readable, unmade string
	labels                         []string
}

// seedShort makes, as the owner while every project is public, the rows of the short ids on issue,
// a public project's. For messages, the hidden row is the owner's direct message, and the readable
// one a message of issue written as an older build left one, under the id unreadablePrefixed gives
// (no route takes an id). For comments and asks, the readable row is the owner's on issue, the ask
// resolved so that a reword is refused for its state, and the hidden one is on a file of the
// owner's conversation, written as an older build left it under the id unreadablePrefixed gives:
// no route writes a comment or an ask there (ARTIFACT_AGENT_OWNED), and the conversation rule
// admits no caller of e2ePerson's to the owner's conversation (see seedLater). The readable rows
// are the owner's, so e2ePerson's edits are refused for their author, and no request of the
// subtests changes the row it names. A row a statement does not make is answered in unmade, which
// fails the subtests that take that kind alone: the base run reads a server whose tables may
// differ.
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

// unreadableStatement is one statement of unreadableTryExec, with its arguments.
type unreadableStatement struct {
	sql  string
	args []any
}

// unreadableTryExec runs statements in one transaction on the server's database and answers the
// first one's failure, where server.exec would stop the test: a row a later subtest alone takes.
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

// unreadableRetractions is every retraction of the result id on the server's database, one JSON
// row a line in the order they were written.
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

// issue makes, as the owner, an issue of project under parent where it is not empty, with the
// proof's spec and, where verified, its Verification document, and answers its key and its spec's
// id.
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

// comment writes, as the owner, the comment fields name on issue key, and answers its id.
func (p *unreadableProof) comment(t *testing.T, key string, fields map[string]any) string {
	t.Helper()
	return unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/comments", fields))
}

// ask opens, as the owner, an ask of question with the options Yes and No on issue key, and
// answers its id.
func (p *unreadableProof) ask(t *testing.T, key, question string) string {
	t.Helper()
	return unreadableID(t, p.create(t, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}))
}

// approval asks, as the owner, the approval of the document spec, and answers the ask's id, or no
// id and what the request answered: the subtests that take the request fail on it alone.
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

// unreadableUnmade is what a request that did not make its row answered, for the failure of the
// subtest that takes the row.
func unreadableUnmade(answer serviceDescReply) string {
	return answer.request + " answered " + strconv.Itoa(answer.status) + ": " + string(answer.body)
}

// recordResult records a passing result of the private issue's check on issue key, as the owner,
// and answers its id. The check is read from the Verification document as soon as its upload
// stores it; a check it does not find yet is asked again. Each result observes its route, so no
// two results are one record.
func (p *unreadableProof) recordResult(t *testing.T, key, label string) string {
	t.Helper()
	path := "/api/v1/issues/" + key + "/results"
	// A pass of a before_merge check states its negative control (NEGATIVE_CONTROL_REQUIRED).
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

// bodyTag is the ETag of comment id's body once its blocks are indexed, read by the owner: the tag
// every body PUT of the row names, so a reader's PUT is held to the body it would have read.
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
