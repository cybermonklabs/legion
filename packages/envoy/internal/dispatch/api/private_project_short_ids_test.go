// private_project_short_ids_test.go holds the reads that resolve an id a reference or a source
// writes short - the question map, ?to= and reference-targets - to the rule the prefix lookup holds
// each candidate to (refs.Viewer.Projects): an item of a project the caller does not read is no
// candidate, so it never makes a short id ambiguous, no answer lists or names it, and a short id
// that names nothing else the caller reads is kept, and refused, as it was written. The path
// layer's case is TestAShortIDOfAPrivateProjectsItemNamesNothingToACallerWhoDoesNotReadIt. A short id
// inside a text that is written names its item for whoever may read it, so there the answers to the
// writer are held to it instead. The rig is private_project_documents_test.go's.
package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var shortIDOwner = documentCaller{name: "the owner", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", brokerTestPerson) }}

type shortIDRead struct {
	route string
	path  func(id string) string
}

func (read shortIDRead) of(name, before, after string) shortIDRead {
	return shortIDRead{read.route + name, func(id string) string { return read.path(before + id + after) }}
}

var (
	toReads = []shortIDRead{
		{"GET /api/v1/references?to=", func(reference string) string { return "/api/v1/references?to=" + url.QueryEscape(reference) }},
		{"GET /api/v2/references?to=", func(reference string) string { return "/api/v2/references?to=" + url.QueryEscape(reference) }},
	}
	targetReads = []shortIDRead{
		{"GET /api/v1/reference-targets", func(reference string) string { return "/api/v1/reference-targets?ref=" + url.QueryEscape(reference) }},
		{"GET /api/v2/reference-targets", func(reference string) string { return "/api/v2/reference-targets?ref=" + url.QueryEscape(reference) }},
	}
)

func questionMapReads(kind string) []shortIDRead {
	return []shortIDRead{
		{"GET /api/v1/references/questions", func(id string) string { return "/api/v1/references/questions?kind=" + kind + "&id=" + id }},
		{"GET /api/v2/asks?source=", func(id string) string { return "/api/v2/asks?source=" + kind + ":" + id }},
	}
}

const unheldBlockPrefix = "0123abcd"

type shortIDItem struct {
	name, kind, insert, owner, reference, stem string
}

func privateShortIDItems(rig *privateDocumentRig) []shortIDItem {
	issue, handbook := "dispatch://"+rig.private.issue, rig.private.address()
	return []shortIDItem{
		{"an ask of the private project's issue", "ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.private.issue, issue + "/ask/", "a2"},
		{"a comment of the private project's issue", "comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.private.issue, issue + "/comment/", "c2"},
		{"a message of the private project's issue", "message", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.private.issue, issue + "/message/", "d2"},
		{"an ask on the private project's handbook", "ask", `insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.private.document, handbook + "/ask/", "a3"},
		{"a comment on the private project's handbook", "comment", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.private.document, handbook + "/comment/", "c3"},
	}
}

func (item shortIDItem) write(t *testing.T, rig *privateDocumentRig, id, text string) {
	t.Helper()
	seedExec(t, rig.database, item.name, item.insert, id, item.owner, idPrefixAuthor, text)
	if item.kind == "ask" && item.owner == rig.private.issue {
		seedAskOpenedEvent(t, rig.database, item.owner, id)
	}
}

// TestAShortIDAPrivateItemSharesNamesTheItemTheCallerReads: the question map - GET
// /api/v1/references/questions and the source filter of GET /api/v2/asks - resolves a source's
// short id among every item of its kind, and one that an item of the private project shares with an
// item of the public project names the public item for a caller who does not read the private
// project: the unlisted person, at a browser and by a personal token, is answered the short id with
// the status and the body of the public item's whole id. The owner is the control: for them the
// short id is 409 ID_AMBIGUOUS listing both items. An ask and a comment are written on each
// project's handbook, whose question map the read answers, and a message on each project's issue,
// whose text belongs to no document.
// If this test fails because it is brittle, delete it.
func TestAShortIDAPrivateItemSharesNamesTheItemTheCallerReads(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	awaitNoSettlementOwed(t, rig.database)
	unlisted := rig.deniedCallers(t)[:2]
	for _, item := range []struct{ kind, insert, private, public, prefix string }{
		{"ask", `insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.private.document, rig.public.document, "a5000002"},
		{"comment", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.private.document, rig.public.document, "c5000002"},
		{"message", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.private.issue, rig.public.issue, "d5000002"},
	} {
		hidden, twin := chosenID(item.prefix, 1), chosenID(item.prefix, 2)
		seedExec(t, rig.database, "the private "+item.kind, item.insert, hidden, item.private, idPrefixAuthor, "The private "+item.kind+" that shares its prefix.")
		seedExec(t, rig.database, "the public "+item.kind, item.insert, twin, item.public, idPrefixAuthor, "The public "+item.kind+" that shares its prefix.")
		for _, read := range questionMapReads(item.kind) {
			for _, caller := range unlisted {
				named := read.route + ", the " + item.kind + ", " + caller.name
				short, whole := rig.answer(caller, http.MethodGet, read.path(item.prefix), "", ""), rig.answer(caller, http.MethodGet, read.path(twin), "", "")
				shortBody, wholeBody := readTimeField.ReplaceAllString(short.Body.String(), ""), readTimeField.ReplaceAllString(whole.Body.String(), "")
				if short.Code != whole.Code || shortBody != wholeBody {
					t.Errorf("%s: the short id %s a private %s shares with a public one answers %d %s, and the public one's whole id %d %s; want the public one's answer",
						named, item.prefix, item.kind, short.Code, strings.TrimSpace(short.Body.String()), whole.Code, strings.TrimSpace(whole.Body.String()))
				}
			}
			listed := rig.answer(shortIDOwner, http.MethodGet, read.path(item.prefix), "", "")
			if body := listed.Body.String(); listed.Code != http.StatusConflict || !strings.Contains(body, hidden) || !strings.Contains(body, twin) {
				t.Errorf("%s, the %s, the owner: the short id %s answers %d %s, want 409 ID_AMBIGUOUS listing %s and %s",
					read.route, item.kind, item.prefix, listed.Code, strings.TrimSpace(body), hidden, twin)
			}
		}
	}
}

// TestAShortIDOnlyPrivateItemsCarryIsNotAmbiguousToACallerWhoDoesNotReadThem: a reference whose
// short id two items of the private project carry in the owner the reference names - an ask, a
// comment and a message of its issue, and an ask and a comment on its handbook - is answered by GET
// /api/v1/references?to=, GET /api/v2/references?to= and both reference-targets reads, to the
// unlisted person at a browser and by a personal token, exactly as a short id nothing carries
// (answerDifferences), so no answer lists either item or says the id is ambiguous. The owner is the
// control: ?to= is 409 ID_AMBIGUOUS listing both items, and reference-targets answers the reference
// ambiguous.
func TestAShortIDOnlyPrivateItemsCarryIsNotAmbiguousToACallerWhoDoesNotReadThem(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	unlisted := rig.deniedCallers(t)[:2]
	for _, item := range privateShortIDItems(rig) {
		two, none := item.stem+"000002", item.stem+"000009"
		first, second := chosenID(two, 1), chosenID(two, 2)
		for _, id := range []string{first, second} {
			item.write(t, rig, id, "The private "+item.kind+" that shares its prefix.")
		}
		ambiguous := func(answer string) bool { return strings.Contains(answer, `"ambiguous":true`) }
		listsBoth := func(answer string) bool { return strings.Contains(answer, first) && strings.Contains(answer, second) }
		for _, group := range []struct {
			reads  []shortIDRead
			status int
			names  func(string) bool
		}{
			{toReads, http.StatusConflict, listsBoth},
			{targetReads, http.StatusOK, ambiguous},
		} {
			for _, whole := range group.reads {
				read := whole.of("", item.reference, "")
				for _, caller := range unlisted {
					shared, nothing := rig.answer(caller, http.MethodGet, read.path(two), "", ""), rig.answer(caller, http.MethodGet, read.path(none), "", "")
					if differences := answerDifferences(shared, nothing, strings.NewReplacer(none, two)); len(differences) > 0 {
						t.Errorf("%s, %s, %s: the short id %s two private items carry %s; want the answer of the short id %s, which nothing carries",
							read.route, item.name, caller.name, two, strings.Join(differences, "; "), none)
					}
				}
				listed := rig.answer(shortIDOwner, http.MethodGet, read.path(two), "", "")
				if listed.Code != group.status || !group.names(listed.Body.String()) {
					t.Errorf("%s, %s, the owner: the short id %s answers %d %s, want %d naming the id ambiguous",
						read.route, item.name, two, listed.Code, strings.TrimSpace(listed.Body.String()), group.status)
				}
			}
		}
	}
}

// TestAShortIDThatNamesNothingTheCallerReadsKeepsTheIDItWrote: an id written short that names
// nothing the caller reads is kept as written by every read that resolves one - GET
// /api/v1/references?to= and GET /api/v2/references?to= (wholeReference), GET
// /api/v1/references/questions and the source filter of GET /api/v2/asks (questionSourceID),
// and both reference-targets reads (wholeReferences) - and each answer names the id as written. For
// an ask, a comment and a message of the private project's issue, and an ask and a comment on its
// handbook, each named as the item and as a block of it, the unlisted person, at a browser and by
// a personal token, is answered a short id only the private item carries exactly as a short id
// nothing carries (answerDifferences), since the prefix lookup leaves that item out for them
// (refs.Viewer.Projects). A block of the public project's handbook written as a prefix no block
// carries keeps its block id for every caller. The owner is the control: the short id only the
// private item carries names that item for them, so no read answers the owner it as the short id
// nothing carries.
func TestAShortIDThatNamesNothingTheCallerReadsKeepsTheIDItWrote(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	unlisted := rig.deniedCallers(t)[:2]
	for _, item := range privateShortIDItems(rig) {
		one, none := item.stem+"000001", item.stem+"000009"
		item.write(t, rig, chosenID(one, 1), "The private "+item.kind+" no other carries the prefix of.")
		var reads []shortIDRead
		for _, to := range toReads {
			reads = append(reads, to.of(" of the "+item.kind, item.reference, ""), to.of(" of a block of the "+item.kind, item.reference, "#b-b1"))
		}
		reads = append(reads, questionMapReads(item.kind)...)
		for _, targets := range targetReads {
			reads = append(reads, targets.of("", item.reference, ""))
		}
		as := strings.NewReplacer(none, one)
		for _, short := range reads {
			for _, caller := range unlisted {
				named := short.route + ", " + item.name + ", " + caller.name
				hidden, nothing := rig.answer(caller, http.MethodGet, short.path(one), "", ""), rig.answer(caller, http.MethodGet, short.path(none), "", "")
				for _, answer := range []struct {
					written string
					read    *httptest.ResponseRecorder
				}{{one, hidden}, {none, nothing}} {
					if !strings.Contains(answer.read.Body.String(), answer.written) {
						t.Errorf("%s: the short id %s answers %d %s, which loses the id as written", named, answer.written,
							answer.read.Code, strings.TrimSpace(answer.read.Body.String()))
					}
				}
				if differences := answerDifferences(hidden, nothing, as); len(differences) > 0 {
					t.Errorf("%s: the short id %s only the private %s carries %s; want the answer of the short id %s, which nothing carries",
						named, one, item.kind, strings.Join(differences, "; "), none)
				}
			}
			ownerHidden, ownerNothing := rig.answer(shortIDOwner, http.MethodGet, short.path(one), "", ""), rig.answer(shortIDOwner, http.MethodGet, short.path(none), "", "")
			if differences := answerDifferences(ownerHidden, ownerNothing, as); len(differences) == 0 {
				t.Errorf("%s, %s, %s: the short id %s answers as the short id %s, which nothing carries; want the private %s it names",
					short.route, item.name, shortIDOwner.name, one, none, item.kind)
			}
		}
	}

	for _, to := range toReads {
		for _, caller := range slices.Concat(unlisted, []documentCaller{shortIDOwner}) {
			answer := rig.answer(caller, http.MethodGet, to.path(rig.public.address()+"#b-"+unheldBlockPrefix), "", "")
			if !strings.Contains(answer.Body.String(), unheldBlockPrefix) {
				t.Errorf("%s of a block of the public project's handbook, %s: the short block id %s answers %d %s, which loses the id as written",
					to.route, caller.name, unheldBlockPrefix, answer.Code, strings.TrimSpace(answer.Body.String()))
			}
		}
	}
}

var (
	wholeIDPattern    = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	ownFieldsOfAWrite = []struct {
		pattern *regexp.Regexp
		as      string
	}{
		{regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(Z|[+-][0-9:]+)`), "TIME"},
		{regexp.MustCompile(`"(id|number|seq|[a-z_]+_seq|[a-z_]*event[a-z_]*)":[0-9]+`), `"$1":N`},
		{regexp.MustCompile(`"event_ids":\[[0-9,]*\]`), `"event_ids":[N]`},
		{regexp.MustCompile(`"rank":"[^"]*"`), `"rank":"R"`},
		// A new issue's event names the issues that its place in the list passed.
		{regexp.MustCompile(`"forced":\{[^}]*\},`), ""},
		{regexp.MustCompile(`[0-9a-f]{8,}`), "HEX"},
	}
)

// comparableText is body without what differs between any two writes: each whole id becomes its place among those of the
// body, so a further id still shows.
func comparableText(body string, named *strings.Replacer) string {
	body = named.Replace(body)
	places := map[string]string{}
	body = wholeIDPattern.ReplaceAllStringFunc(body, func(id string) string {
		if places[id] == "" {
			places[id] = fmt.Sprintf("ID-%d", len(places)+1)
		}
		return places[id]
	})
	for _, own := range ownFieldsOfAWrite {
		body = own.pattern.ReplaceAllString(body, own.as)
	}
	return body
}

func whereBodiesPart(got, want string) string {
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	around := func(body string) string { return body[max(0, at-160):min(len(body), at+240)] }
	return fmt.Sprintf("%q and %q", around(got), around(want))
}

// TestAWriterIsAnsweredAHiddenItemsShortIDAsOneNobodyHas: the server resolves a short id that a text writes among every
// item, so the text cites the private project's item for whoever reads that project. The writer who does not is answered
// by the write, and by each read of the text after it, as for a short id that nobody has. The owner is the control: for
// them the first text cites the item and the second cites nothing.
func TestAWriterIsAnsweredAHiddenItemsShortIDAsOneNobodyHas(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	type citedItem struct{ name, address, one, none, whole string }
	var items []citedItem
	for _, item := range privateShortIDItems(rig) {
		one := item.stem + "000001"
		item.write(t, rig, chosenID(one, 1), "The private "+item.kind+" that a stranger cites.")
		items = append(items, citedItem{item.name, item.reference, one, item.stem + "000009", chosenID(one, 1)})
	}
	const block, nobodysBlock = "b2000001", "b2000009"
	seedExec(t, rig.database, "a block of the private project's handbook", `insert into document_blocks
		(artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		select id, $2, ref_key || '#' || $2, 'paragraph', 'sha', 'The private block that a stranger cites.', 1, now() from artifacts where id = $1::uuid`,
		rig.private.document, block+"feed")
	items = append(items, citedItem{"a block of the private project's handbook", rig.private.address() + "#b-", block, nobodysBlock, block + "feed"})

	type written struct {
		answers map[string]*httptest.ResponseRecorder
		edges   map[string]string
		named   *strings.Replacer
	}
	write := func(t *testing.T, writer documentCaller, address, short string) written {
		t.Helper()
		issue := rig.issue(t, brokerTestProject, "The issue whose texts cite", nil)
		text := "See " + address + short + "."
		comment := rig.answer(writer, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonOf(map[string]string{"body": text}), "")
		requireTaken(t, "write the comment", comment, http.StatusCreated)
		document := rig.answer(writer, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
			jsonOf(map[string]string{"name": "notes.md", "content": "# Notes\n\n" + text + "\n"}), "")
		requireTaken(t, "write the document", document, http.StatusCreated)
		commentID := decodeBody[struct {
			ID string `json:"id"`
		}](t, comment).ID
		made := decodeBody[struct {
			Artifact struct {
				ID   string `json:"id"`
				Slug string `json:"slug"`
			} `json:"artifact"`
		}](t, document).Artifact
		answers := map[string]*httptest.ResponseRecorder{"the comment's write": comment, "the document's write": document}
		edges := map[string]string{
			"the comment":  "/api/v1/references?from=" + url.QueryEscape("dispatch://"+issue+"/comment/"+commentID),
			"the document": "/api/v1/references?from=" + url.QueryEscape("dispatch://"+issue+"/artifact/"+made.Slug),
		}
		reads := []string{"comments/" + commentID, "artifacts/" + made.ID, "issues/" + issue, "issues/" + issue + "/events",
			"issues/" + issue + "/comments", "issues/" + issue + "/references"}
		for _, version := range []string{"/api/v1/", "/api/v2/"} {
			for _, path := range reads {
				named := strings.NewReplacer(issue, "ISSUE", commentID, "COMMENT", made.ID, "DOCUMENT").Replace(version + path)
				answers[named] = rig.answer(writer, http.MethodGet, version+path, "", "")
			}
			for of, path := range edges {
				answers["the edges of "+of+" by "+version] = rig.answer(writer, http.MethodGet, strings.Replace(path, "/api/v1/", version, 1), "", "")
			}
		}
		for name, answer := range answers {
			if answer.Code >= http.StatusBadRequest {
				t.Fatalf("%s: status %d, body %s", name, answer.Code, answer.Body)
			}
		}
		return written{answers, edges, strings.NewReplacer(issue, "ISSUE", short, "SHORT")}
	}
	cited := func(target string) []string {
		t.Helper()
		response := rig.answer(shortIDOwner, http.MethodGet, target, "", "")
		requireTaken(t, "read the edges as the owner", response, http.StatusOK)
		var ends []string
		for _, edge := range decodeBody[model.GraphReferences](t, response).Edges {
			ends = append(ends, edge.Node.ID)
		}
		return ends
	}
	writer := rig.deniedCallers(t)[0]
	for _, item := range items {
		t.Run(item.name, func(t *testing.T) {
			hidden, nobodys := write(t, writer, item.address, item.one), write(t, writer, item.address, item.none)
			for name, answer := range hidden.answers {
				other := nobodys.answers[name]
				got, want := comparableText(answer.Body.String(), hidden.named), comparableText(other.Body.String(), nobodys.named)
				if answer.Code != other.Code || got != want {
					t.Errorf("%s: a hidden item's short id is answered %d and one nobody has %d, and the bodies part at %s",
						name, answer.Code, other.Code, whereBodiesPart(got, want))
				}
			}
			for of := range hidden.edges {
				cites, citesNone := cited(hidden.edges[of]), cited(nobodys.edges[of])
				if !slices.ContainsFunc(cites, func(id string) bool { return strings.Contains(id, item.whole) }) || len(citesNone) != len(cites)-1 {
					t.Errorf("%s: the owner reads the ends %q, and for the short id nobody has %q, want %s more in the first", of, cites, citesNone, item.whole)
				}
			}
		})
	}
}
