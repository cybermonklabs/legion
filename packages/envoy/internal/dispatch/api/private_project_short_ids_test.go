package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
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
