// private_project_short_ids_test.go holds the reads that resolve an id a reference or a source
// writes short - the question map, ?to= and reference-targets - to the rule the prefix lookup holds
// each candidate to (refs.Viewer.Projects): an item of a project the caller does not read is no
// candidate, so it never makes a short id ambiguous, no answer lists or names it, and a short id
// that names nothing else the caller reads is kept, and refused, as it was written. The path
// layer's case is TestAShortIDOfAPrivateProjectsItemNamesNothingToACallerWhoDoesNotReadIt. The rig
// is private_project_documents_test.go's.
package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// shortIDOwner is the private project's owner at a browser, each test's control: the owner reads
// every item of the project, so a short id names for them each item it names.
var shortIDOwner = documentCaller{name: "the owner", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", brokerTestPerson) }}

// shortIDRead is one read that resolves an id a request writes short: route names it, and path
// is its request with the id written as id.
type shortIDRead struct {
	route string
	path  func(id string) string
}

// of is read of a reference that writes the id between before and after, named read's route
// followed by name.
func (read shortIDRead) of(name, before, after string) shortIDRead {
	return shortIDRead{read.route + name, func(id string) string { return read.path(before + id + after) }}
}

// toReads are the reads of the reference graph that resolve a ?to= written short (wholeReference),
// and targetReads are both reference-targets reads (wholeReferences), each with the whole
// reference as its id.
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

// questionMapReads are the reads of the question map that resolve a source of kind written short
// - GET /api/v1/references/questions and the source filter of GET /api/v2/asks
// (readQuestionMapWithTag) - each with the source's id as its id.
func questionMapReads(kind string) []shortIDRead {
	return []shortIDRead{
		{"GET /api/v1/references/questions", func(id string) string { return "/api/v1/references/questions?kind=" + kind + "&id=" + id }},
		{"GET /api/v2/asks?source=", func(id string) string { return "/api/v2/asks?source=" + kind + ":" + id }},
	}
}

// unheldBlockPrefix is a short block id no block of the public project's handbook carries.
const unheldBlockPrefix = "0123abcd"

// shortIDItem is an item of the private project that a reference names by its id: what it is, its
// kind, the statement that writes one, the issue or document it belongs to, the reference to it
// less its id, and the two digits each id a test writes of it starts with.
type shortIDItem struct {
	name, kind, insert, owner, reference, stem string
}

// privateShortIDItems are the private project's items a reference names by id: an ask, a comment
// and a message of its issue, and an ask and a comment on its handbook. No two stems are alike, so
// the question map, which resolves a short id among every item of its kind, tells each apart.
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

// write writes item under id with text, and for an ask of the issue the ask.opened event every
// read of an ask resolves (seedAskOpenedEvent).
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
func TestAShortIDAPrivateItemSharesNamesTheItemTheCallerReads(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	// Each handbook's question block becomes its ask by settlement, which runs beside the write;
	// the map of a handbook names that ask, so every read waits it out first.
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
// /api/v1/references/questions and the source filter of GET /api/v2/asks (readQuestionMapWithTag),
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

	// A block of the public project's handbook, written as a prefix no block of it carries.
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

// TestAShortIDThatNamesNothingTheCallerReadsIsRefusedInWordsThatNameIt: GET /api/v1/references?to=
// and GET /api/v2/references?to= refuse a reference whose short id names nothing the caller reads
// with a 404 whose words name the id as written: "no <kind> at <id>" for an ask, a comment or a
// message (readReferences), "no <kind> <id>" for a block of one (itemBlockReferenceNode), and `no
// block "<id>" in <document>` for a block of a document, unpinned (movedBlockNode) and pinned to a
// version (pinnedBlockNode). The unlisted person, at a browser and by a personal token, names each
// item of privateShortIDItems once by the prefix only that item carries and once by a prefix
// nothing carries, and the block by unheldBlockPrefix.
func TestAShortIDThatNamesNothingTheCallerReadsIsRefusedInWordsThatNameIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	unlisted := rig.deniedCallers(t)[:2]
	type refusal struct{ reference, words string }
	var refusals []refusal
	for _, item := range privateShortIDItems(rig) {
		one, none := item.stem+"000001", item.stem+"000009"
		item.write(t, rig, chosenID(one, 1), "The private "+item.kind+" no other carries the prefix of.")
		for _, id := range []string{one, none} {
			refusals = append(refusals,
				refusal{item.reference + id, "no " + item.kind + " at " + id},
				refusal{item.reference + id + "#b-b1", "no " + item.kind + " " + id})
		}
	}
	handbook := rig.public.address()
	refusals = append(refusals,
		refusal{handbook + "#b-" + unheldBlockPrefix, `no block "` + unheldBlockPrefix + `" in ` + handbook},
		refusal{handbook + "#b-" + unheldBlockPrefix + "@v1", `no block "` + unheldBlockPrefix + `" in ` + handbook + " at version 1"})
	for _, to := range toReads {
		for _, refused := range refusals {
			for _, caller := range unlisted {
				answer := rig.answer(caller, http.MethodGet, to.path(refused.reference), "", "")
				if code, words := refusalOf(t, answer); answer.Code != http.StatusNotFound || code != apicode.NotFound.V1Name() || words != refused.words {
					t.Errorf("%s%s, %s: %d %s %q, want 404 %s %q", to.route, refused.reference, caller.name, answer.Code, code, words, apicode.NotFound.V1Name(), refused.words)
				}
			}
		}
	}
}
