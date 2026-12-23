// access_cases_world_test.go builds the world TestTheAccessCasesReadAsTheLedgerSays measures the
// access cases on: newPrivateDocumentRig (alice owns PRIV, carol is on its access list, bob is a
// full member it does not name, BRK is public), extended with the seeds of the private-project
// rigs that first showed each case, and with the two projects of case 12. Nothing here holds a
// row to a project: each slice of the row-security work does that, and this world is what its
// ledger row is measured on before and after it.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	// accessCaseSecret is text only the private project's document holds, and
	// accessCaseShownSecret text only the public project's does: the version the world writes on
	// each adds it, so that version's artifact.version event carries it (case 7). A reading of
	// the event log looks for the text its own place holds, so a control reads the public text
	// where the row reads the private one.
	accessCaseSecret      = "The vault under the private project opens at dusk."
	accessCaseShownSecret = "The public handbook names the door at noon."

	// accessCaseLastWriter is a person on the private project's access list who writes last in
	// each thread the world seeds, so each thread is unread for everyone else in it (case 6).
	accessCaseLastWriter = "dave@example.com"
	// accessCaseReadSession is the session case 12's read-only token acts as, and
	// accessCaseReadToken the token itself: a full member's token that names no project.
	accessCaseReadSession = "ses_accesscasesread"
	accessCaseReadToken   = "a-read-only-token-of-a-full-member"
	// accessCasePublicX and accessCasePrivateX are case 12's two projects: three issues each,
	// PRIVX private and alice its owner, bob a full member its list does not name.
	accessCasePublicX  = "PUBX"
	accessCasePrivateX = "PRIVX"
	// accessCasePrivateLens is the lens the world writes on the private project's issue, and
	// accessCaseMissingLens one no row holds (case 9).
	accessCasePrivateLens = "3f1c9a2e-6b7d-4e8f-9a0b-1c2d3e4f5a6b"
	accessCaseMissingLens = "4a2d0b3f-7c8e-4f90-8b1c-2d3e4f5a6b7c"
	// accessCaseMissingSlug is a document slug no document carries, and accessCaseMissingIssueX
	// an issue key of case 12's shape that no issue holds.
	accessCaseMissingSlug   = "no-such-document-md"
	accessCaseMissingIssueX = "NONEX-1"
)

// The ids of the twin: one per row of a place, so reading the twin's answer as the private one
// (accessCaseWorld.twinAsHidden) maps each id to the row it stands for and to no other.
const (
	accessCaseMissingAsk                = "4b2d6a11-7c3e-4f5a-9b8c-0d1e2f3a4b5c"
	accessCaseMissingMessage            = "6d4f8c33-9e5a-4b7c-9dae-2f3a4b5c6d7e"
	accessCaseMissingDocumentComment    = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	accessCaseMissingThread             = "8e5a1c47-2d3b-4e6f-9a8b-7c6d5e4f3a2b"
	accessCaseMissingDocumentThread     = "1b2c3d4e-5f6a-4b8c-9d0e-1f2a3b4c5d6e"
	accessCaseMissingDefinition         = "2e8f4a61-3b5c-4d7e-8f9a-0b1c2d3e4f5a"
	accessCaseMissingDocumentDefinition = "5c4b3a29-1807-4f6e-9d5c-4b3a29180765"
	accessCaseMissingListAsk            = "7f6e5d4c-3b2a-4190-8f7e-6d5c4b3a2910"
	accessCaseMissingDocumentAsk        = "0d9c8b7a-6f5e-4d3c-9b2a-1f0e9d8c7b6a"
)

// accessCaseDocumentCommentPrefix is the short id of a comment on a project's own document: the
// eight-character prefix one such comment of each project carries (shared), the one a comment on
// the private project's document alone carries (hidden), and one no comment carries (unheld).
// The ids are chosenID(prefix, nth), as id_prefix_test.go spells them.
var accessCaseDocumentCommentPrefix = accessCaseShortKind{"document comment", "b1000001", "b1000002", "e9999995"}

const (
	// accessCaseDocumentAskQuestion is the question of the ask the world opens on each project's
	// own document, which names its project.
	accessCaseDocumentAskQuestion = "Which way does the handbook of %s take?"
)

// accessCaseShortKind is one kind of item written with a short id (case 1): the eight-character
// prefix one item of each project carries (shared), the one the private project's item alone
// carries (hidden), and one no item carries (unheld), which is that kind's twin. The ids
// themselves are chosenID(prefix, nth), as id_prefix_test.go spells them.
type accessCaseShortKind struct{ kind, shared, hidden, unheld string }

// accessCaseShortKinds are the four kinds an id written short names, with the prefixes the world
// seeds, as the access-cases branch's shortItems seeds them (private_project_items_test.go:519 at
// d35f7def). Each kind's unheld prefix is its own, so reading a twin's answer as the private
// project's reads one kind's prefix as that kind's item and no other's.
var accessCaseShortKinds = []accessCaseShortKind{
	{"ask", "a1000001", "a1000002", "e9999991"},
	{"comment", "c1000001", "c1000002", "e9999992"},
	{"message", "d1000001", "d1000002", "e9999993"},
	{"artifact", "f1000001", "f1000002", "e9999994"},
}

// accessCasePlace is the rows of one project the cases name, or, for the twin, a row of each kind
// that no row holds. fill reads a request's pattern against it.
type accessCasePlace struct {
	project, issue, issueSlug             string
	document, documentSlug                string
	ask, comment, message                 string
	documentComment                       string
	thread, documentThread                string
	definitionOfAsk, definitionOfDocument string
	listAsk, ownerAsk                     string
	// documentAsk is an ask on this place's own document, and shortDocumentComment the short id
	// of a comment on that document: the private project's is the prefix its comment alone
	// carries, the public project's a whole id, the twin's a prefix no comment carries.
	documentAsk, shortDocumentComment string
	// The four prefixes an id written short carries here (case 1): the private project's are the
	// ones its own item alone carries, the public project's are whole ids, since no prefix names
	// one item of the public project alone, and the twin's are prefixes no item carries.
	shortAsk, shortComment, shortMessage, shortDocument string
	// sharedAsk is the whole id of this place's ask under the prefix one ask of each project
	// carries, which is what a reader must not be told of the private project's.
	sharedAsk string
	// issueX is the first issue of case 12's project of this place's visibility.
	issueX string
	// secret is text this place's document alone holds, which the version the world writes adds:
	// an event that carries that document's diff carries it (case 7).
	secret string
}

// fill is pattern with each placeholder read as this place's row. A pattern names a row by its
// own name, so one pattern serves the private project, the public project and the twin.
func (place accessCasePlace) fill(pattern string) string {
	return strings.NewReplacer(
		"{project}", place.project,
		"{issue}", place.issue,
		"{issue_slug}", place.issueSlug,
		"{document}", place.document,
		"{slug}", place.documentSlug,
		"{secret}", place.secret,
		"{ask}", place.ask,
		"{comment}", place.comment,
		"{message}", place.message,
		"{document_comment}", place.documentComment,
		"{thread}", place.thread,
		"{document_thread}", place.documentThread,
		"{definition}", place.definitionOfAsk,
		"{document_definition}", place.definitionOfDocument,
		"{list_ask}", place.listAsk,
		"{owner_ask}", place.ownerAsk,
		"{document_ask}", place.documentAsk,
		"{short_document_comment}", place.shortDocumentComment,
		"{short_ask}", place.shortAsk,
		"{short_comment}", place.shortComment,
		"{short_message}", place.shortMessage,
		"{short_document}", place.shortDocument,
		"{shared_ask}", place.sharedAsk,
		"{privatex_issue}", place.issueX,
	).Replace(pattern)
}

// accessCaseWorld is the world a case is read on: the private-document rig and every row the
// cases name, in the private project (hidden), in the public one (shown) and as rows no row holds
// (absent).
type accessCaseWorld struct {
	*privateDocumentRig
	hidden, shown, absent accessCasePlace
	// saved is each person's saved definitions, which placeOf reads a row's own definition from.
	saved []accessCaseSaved
	// identities reads each id the world seeded as a name of its own (identityNames), which is
	// how an observation keeps one row's id apart from another's.
	identities *strings.Replacer
	// reads records the statements a handler sends on a context the test marks, which is how the
	// read-only cases (2c and 9) are measured.
	reads *accessCaseReads
	// privateXIssue and publicXIssue are the first issue of each of case 12's projects.
	privateXIssue, publicXIssue string
	// live dials the live socket of this world's server (case 7's socket row).
	live func(header http.Header) *socketClient
}

// newAccessCaseWorld builds the world: the private-document rig on a traced store, the items,
// documents, threads, definitions, short ids, lens, version and projects the cases name, and the
// read-only token of case 12. Its order is fixed, since the observation table the test writes
// must read the same bytes on two runs of the same tree.
func newAccessCaseWorld(t *testing.T) *accessCaseWorld {
	t.Helper()
	reads := &accessCaseReads{}
	// A Define calls a model, so case 4's row needs one that answers: a stand-in that answers
	// one definition of the word the rows send.
	stand := modeltest.New(t, modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: accessCaseDefinition}})
	rig := newPrivateDocumentRig(t, testServerOptions{
		store:         storetest.TracedStore(t, storetest.Open(t), reads),
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	world := &accessCaseWorld{privateDocumentRig: rig, reads: reads}
	world.absent = accessCasePlace{
		project: missingProject, issue: missingIssue, issueSlug: "spec",
		document: missingDocument, documentSlug: accessCaseMissingSlug,
		ask: accessCaseMissingAsk, comment: missingComment, message: accessCaseMissingMessage,
		documentComment: accessCaseMissingDocumentComment,
		thread:          accessCaseMissingThread, documentThread: accessCaseMissingDocumentThread,
		definitionOfAsk: accessCaseMissingDefinition, definitionOfDocument: accessCaseMissingDocumentDefinition,
		listAsk: accessCaseMissingListAsk, issueX: accessCaseMissingIssueX,
		shortAsk:      accessCaseShortKinds[0].unheld,
		shortComment:  accessCaseShortKinds[1].unheld,
		shortMessage:  accessCaseShortKinds[2].unheld,
		shortDocument: accessCaseShortKinds[3].unheld,
		documentAsk:   accessCaseMissingDocumentAsk, shortDocumentComment: accessCaseDocumentCommentPrefix.unheld,
	}
	world.hidden = world.seedItems(t, rig.private)
	world.shown = world.seedItems(t, rig.public)
	world.seedThreads(t)
	world.seedDefinitions(t)
	world.seedListAsks(t)
	world.seedShortItems(t)
	world.seedLens(t)
	world.hidden.secret, world.shown.secret = accessCaseSecret, accessCaseShownSecret
	world.writeHiddenVersion(t, "Where the vault is")
	world.writeVersion(t, world.shown.document, accessCaseShownSecret, "Where the door is")
	world.seedCase12(t)
	awaitSettled(t, rig.database, world.hidden.document, world.shown.document)
	world.live = accessCaseLiveSockets(t, rig.handler, rig.database)
	world.identities = world.identityNames()
	return world
}

// identityNames reads each id the world seeded as a name of its own: a row of the private project
// as <priv-…>, of the public project as <pub-…>, of the twin as <twin-…>, a saved definition by
// its project and its person, the short-id items by their kind, and the lens. Upper case reads as
// its own name too. An id the world did not seed is left to stable's ordinals.
func (world *accessCaseWorld) identityNames() *strings.Replacer {
	pairs := []string{}
	seen := map[string]bool{}
	add := func(id, name string) {
		for _, spelled := range []struct{ id, name string }{{id, name}, {strings.ToUpper(id), strings.TrimSuffix(name, ">") + "-upper>"}} {
			if spelled.id == "" || seen[spelled.id] {
				continue
			}
			seen[spelled.id] = true
			pairs = append(pairs, spelled.id, spelled.name)
		}
	}
	for _, saved := range world.saved {
		tag := "pub"
		if saved.project == world.hidden.project {
			tag = "priv"
		}
		add(saved.ofAsk, "<"+tag+"-def-ask-"+saved.person+">")
		add(saved.ofDocument, "<"+tag+"-def-doc-"+saved.person+">")
	}
	for _, place := range []struct {
		tag string
		at  accessCasePlace
	}{{"priv", world.hidden}, {"pub", world.shown}, {"twin", world.absent}} {
		for _, row := range []struct{ id, kind string }{
			{place.at.ask, "ask"}, {place.at.comment, "comment"}, {place.at.message, "message"},
			{place.at.document, "document"}, {place.at.documentComment, "document-comment"},
			{place.at.thread, "thread"}, {place.at.documentThread, "document-thread"},
			{place.at.listAsk, "list-ask"}, {place.at.ownerAsk, "owner-ask"}, {place.at.documentAsk, "document-ask"},
			{place.at.definitionOfAsk, "def-ask"}, {place.at.definitionOfDocument, "def-doc"},
		} {
			add(row.id, "<"+place.tag+"-"+row.kind+">")
		}
	}
	for _, short := range accessCaseShortKinds {
		add(chosenID(short.shared, 1), "<pub-short-"+short.kind+">")
		add(chosenID(short.shared, 2), "<priv-short-"+short.kind+">")
		add(chosenID(short.hidden, 1), "<priv-short-"+short.kind+"-alone>")
	}
	add(chosenID(accessCaseDocumentCommentPrefix.shared, 1), "<pub-short-document-comment>")
	add(chosenID(accessCaseDocumentCommentPrefix.shared, 2), "<priv-short-document-comment>")
	add(chosenID(accessCaseDocumentCommentPrefix.hidden, 1), "<priv-short-document-comment-alone>")
	add(accessCasePrivateLens, "<priv-lens>")
	add(accessCaseMissingLens, "<twin-lens>")
	return strings.NewReplacer(pairs...)
}

// seedItems opens an ask, writes a comment and sends a message on place's issue and comments on
// place's own document, all as the private project's owner, and answers the place those rows
// make. The thread, definition and list-ask fields are filled once both places hold their items.
func (world *accessCaseWorld) seedItems(t *testing.T, place documentPlace) accessCasePlace {
	t.Helper()
	seeded := accessCasePlace{
		project: place.project, issue: place.issue, issueSlug: place.issueSlug,
		document: place.document, documentSlug: place.documentSlug,
		ask:     createReferenceAPIAsk(t, world.handler, place.issue, "Which way for "+place.project+"?").ID,
		comment: createThreadComment(t, world.handler, place.issue, map[string]any{"body": "A remark on " + place.project + "."}, brokerTestPerson).ID,
		message: createIssueMessage(t, world.handler, place.issue, map[string]any{"body": "A note on " + place.project + "."}, brokerTestPerson).ID,
	}
	written := dispatchRequest(t, world.handler, http.MethodPost, "/api/v1/artifacts/"+place.document+"/comments",
		map[string]any{"body": "A note on the handbook of " + place.project + "."}, brokerTestPerson)
	requireTaken(t, "comment on "+place.project+"'s handbook", written, http.StatusCreated)
	seeded.documentComment = decodeBody[model.Comment](t, written).ID
	asked := dispatchRequest(t, world.handler, http.MethodPost, "/api/v1/artifacts/"+place.document+"/asks", map[string]any{
		"question": fmt.Sprintf(accessCaseDocumentAskQuestion, place.project), "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, brokerTestPerson)
	requireTaken(t, "open an ask on "+place.project+"'s handbook", asked, http.StatusCreated)
	seeded.documentAsk = decodeBody[model.Ask](t, asked).ID
	return seeded
}

// seedThreads makes the private project public for a moment, has bob open a comment thread on
// each project's issue and on each project's own document, has carol, alice and
// accessCaseLastWriter reply in each, in that order, and makes the project private again, as the
// access-cases branch's seedInboxThreads does (private_project_inbox_definitions_test.go:209 at
// d35f7def). Each thread is then unread for everyone but its last writer, and bob's rows of the
// private project are rows of a project bob no longer reads (case 6).
func (world *accessCaseWorld) seedThreads(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	seedMember(t, world.database, world.deps, accessCaseLastWriter, "full", privateTestProject)
	visibility := func(to string) {
		accessWrite(t, world.database, "make "+privateTestProject+" "+to, func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(ctx, tx, world.deps.Events, privateTestProject, to, by)
			return err
		})
	}
	thread := func(path string) string {
		t.Helper()
		write := func(login string, input map[string]any) string {
			response := dispatchRequest(t, world.handler, http.MethodPost, path, input, login)
			requireTaken(t, login+" writes on "+path, response, http.StatusCreated)
			return decodeBody[model.Comment](t, response).ID
		}
		root := write(unlistedPerson, map[string]any{"body": "Is this current?"})
		for _, login := range []string{listedPerson, brokerTestPerson, accessCaseLastWriter} {
			write(login, map[string]any{"body": "A reply from " + login + ".", "reply_to": root})
		}
		return root
	}
	visibility(model.ProjectPublic)
	world.hidden.thread = thread("/api/v1/issues/" + world.hidden.issue + "/comments")
	world.hidden.documentThread = thread("/api/v1/artifacts/" + world.hidden.document + "/comments")
	world.shown.thread = thread("/api/v1/issues/" + world.shown.issue + "/comments")
	world.shown.documentThread = thread("/api/v1/artifacts/" + world.shown.document + "/comments")
	visibility(model.ProjectPrivate)
}

// accessCaseSaved is one person's saved definitions of one project's rows: a definition is read
// by the person who saved it and no other, so a row of case 8 names the reader's own.
type accessCaseSaved struct {
	person, project   string
	ofAsk, ofDocument string
}

// seedDefinitions stores, for bob, alice and carol, a saved definition of each project's ask and
// of each project's own document, by raw SQL as the access-cases branch's seedDefinitions does
// (private_project_inbox_definitions_test.go:40 at d35f7def). Each was saved while its person
// still read the private project, so bob's two of the private project are definitions of a
// project its person no longer reads (case 8), and alice's and carol's are the control.
func (world *accessCaseWorld) seedDefinitions(t *testing.T) {
	t.Helper()
	saved := func(person, ask, document string, minutes int) string {
		t.Helper()
		var id string
		if err := world.database.Pool.QueryRow(context.Background(), `
			insert into definitions (id, person, ask_id, artifact_id, words, created_at)
			values (gen_random_uuid(), $1, nullif($2, '')::uuid, nullif($3, '')::uuid, '{handbook}',
			        now() - make_interval(mins => $4::int))
			returning id::text`, person, ask, document, minutes).Scan(&id); err != nil {
			t.Fatalf("save %s's definition of ask %q document %q: %v", person, ask, document, err)
		}
		return id
	}
	for nth, person := range []string{unlistedPerson, brokerTestPerson, listedPerson} {
		for _, place := range []accessCasePlace{world.shown, world.hidden} {
			world.saved = append(world.saved, accessCaseSaved{
				person: person, project: place.project,
				ofAsk:      saved(person, place.ask, "", 8-nth*2),
				ofDocument: saved(person, "", place.document, 7-nth*2),
			})
		}
	}
}

// placeOf is place as login reads it: its saved definitions are that person's own. A place no
// person saved a definition of - the twin - keeps the ids it was built with.
func (world *accessCaseWorld) placeOf(place accessCasePlace, login string) accessCasePlace {
	for _, saved := range world.saved {
		if saved.person == login && saved.project == place.project {
			place.definitionOfAsk, place.definitionOfDocument = saved.ofAsk, saved.ofDocument
		}
	}
	return place
}

// seedListAsks opens one ask on each project's issue as one session, which alice then answers,
// so every list and count under case 5 holds both asks for a caller that reads both projects,
// and the answers of that session hold both answers. The private project's ask is opened through
// the broker token that names it, since the shared session helper names no project and reads no
// private one, as the access-cases branch's newAskListRig does
// (private_project_ask_lists_test.go:29 at d35f7def). It then opens, on each project's issue,
// one ask addressed to the person who reads that project - alice for the private project, bob
// for the public one - so each project's waiting count counts one ask for its own reader.
func (world *accessCaseWorld) seedListAsks(t *testing.T) {
	t.Helper()
	opened := world.send(t, namingToken, http.MethodPost, "/api/v1/issues/"+world.hidden.issue+"/asks", map[string]any{
		"question": accessCaseListQuestion(privateTestProject),
		"actor":    map[string]any{"kind": "session", "id": brokerTestSession},
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})
	requireTaken(t, "open the private project's list ask", opened, http.StatusCreated)
	world.hidden.listAsk = decodeBody[model.Ask](t, opened).ID
	world.shown.listAsk = openAskAs(t, world.handler, world.shown.issue, brokerTestSession, accessCaseListQuestion(brokerTestProject))
	for _, ask := range []string{world.shown.listAsk, world.hidden.listAsk} {
		answered := dispatchRequest(t, world.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
			map[string]any{"text": "The way is kept."}, brokerTestPerson)
		requireTaken(t, "answer the list ask "+ask, answered, http.StatusOK)
		// A session's answers are the ask.answered events whose published_destinations hold its
		// topic, which the outbox records as it publishes the answer to the asking session. This
		// server runs no outbox, so the answer is marked delivered as the outbox marks it.
		if tag, err := world.database.Pool.Exec(context.Background(), `
			update events set published_destinations = array[$2::text], published_at = now()
			where type = 'ask.answered' and payload->>'id' = $1
		`, ask, contracts.LegacyAgentSubject(brokerTestSession)); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("mark the answer of %s delivered to %s: %s, %v", ask, brokerTestSession, tag, err)
		}
	}
	askedOf := func(issue, of string) string {
		t.Helper()
		asked := dispatchRequest(t, world.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which way, " + of + ", on " + issue + "?", "asked_of": of,
			"options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, brokerTestPerson)
		requireTaken(t, "ask "+of+" on "+issue, asked, http.StatusCreated)
		return decodeBody[model.Ask](t, asked).ID
	}
	world.hidden.ownerAsk = askedOf(world.hidden.issue, brokerTestPerson)
	world.shown.ownerAsk = askedOf(world.shown.issue, unlistedPerson)
}

// accessCaseListQuestion is the question of the ask seedListAsks opens on project's issue: text
// that names the project, so a list that holds the ask names the project in its body.
func accessCaseListQuestion(project string) string {
	return "Which way, the list ask of " + project + "?"
}

// seedShortItems seeds, by raw SQL as id_prefix_test.go does, one ask, one comment, one message
// and one document on each project's issue, so each kind's shared prefix names one item in each
// project, and one more of each kind in the private project, so each kind's hidden prefix names
// an item of the private project alone (case 1). It is the access-cases branch's shortItems
// (private_project_items_test.go:519 at d35f7def).
func (world *accessCaseWorld) seedShortItems(t *testing.T) {
	t.Helper()
	seed := func(place accessCasePlace, kind, id, name string) {
		t.Helper()
		switch kind {
		case "ask":
			seedAsk(t, world.database, place.issue, id, "Which way, "+name+"?")
		case "comment":
			seedExec(t, world.database, "a comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				id, place.issue, idPrefixAuthor, "A remark, "+name+".")
		case "message":
			seedExec(t, world.database, "a message", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				id, place.issue, idPrefixAuthor, "A note, "+name+".")
		case "artifact":
			slug := strings.ReplaceAll(name, " ", "-") + "-md"
			seedExec(t, world.database, "a document", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
				values ($1::uuid, $2, $3, $4, $5, 'doc', $6::jsonb)`, id, place.issue, place.project, slug, slug+".md", idPrefixAuthor)
			seedExec(t, world.database, "a document version", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)`,
				id, "# "+name+"\n\nA document.")
		}
	}
	for nth, place := range []*accessCasePlace{&world.shown, &world.hidden} {
		for _, short := range accessCaseShortKinds {
			seed(*place, short.kind, chosenID(short.shared, nth+1), short.kind+" of "+place.project)
		}
		// The public project's prefixes are whole ids: no eight-character prefix names one item
		// of the public project alone, and a control reader must read one item, not be refused
		// an ambiguity.
		place.shortAsk = chosenID(accessCaseShortKinds[0].shared, nth+1)
		place.shortComment = chosenID(accessCaseShortKinds[1].shared, nth+1)
		place.shortMessage = chosenID(accessCaseShortKinds[2].shared, nth+1)
		place.shortDocument = chosenID(accessCaseShortKinds[3].shared, nth+1)
		place.sharedAsk = chosenID(accessCaseShortKinds[0].shared, nth+1)
	}
	for _, short := range accessCaseShortKinds {
		seed(world.hidden, short.kind, chosenID(short.hidden, 1), short.kind+" alone")
	}
	// The private project's prefixes are the ones its own item alone carries, which is what a
	// reader who does not read the project must be answered nothing for.
	world.hidden.shortAsk = accessCaseShortKinds[0].hidden
	world.hidden.shortComment = accessCaseShortKinds[1].hidden
	world.hidden.shortMessage = accessCaseShortKinds[2].hidden
	world.hidden.shortDocument = accessCaseShortKinds[3].hidden
	// A comment on each project's own document under the shared prefix, and one more on the
	// private project's document under the prefix it alone carries, by raw SQL as the comments
	// above: a comment holds its document's id and no issue key (comments_one_owner).
	comment := func(place accessCasePlace, id, name string) {
		t.Helper()
		seedExec(t, world.database, "a comment on a document", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			id, place.document, idPrefixAuthor, "A remark on the handbook, "+name+".")
	}
	prefix := accessCaseDocumentCommentPrefix
	comment(world.shown, chosenID(prefix.shared, 1), "of "+world.shown.project)
	comment(world.hidden, chosenID(prefix.shared, 2), "of "+world.hidden.project)
	comment(world.hidden, chosenID(prefix.hidden, 1), "alone")
	world.shown.shortDocumentComment = chosenID(prefix.shared, 1)
	world.hidden.shortDocumentComment = prefix.hidden
}

// seedLens writes the lens of the private project's issue that a write under the public project's
// issue names in its path or its body (case 9): a trade-off lens on the issue, made by newLens,
// which also states its has_kind tuple, as the access-cases branch's node test writes it
// (private_project_nodes_test.go:61-63 at d35f7def).
func (world *accessCaseWorld) seedLens(t *testing.T) {
	t.Helper()
	writeReasoningAs(t, world.database, world.hidden.issue, model.Actor{Kind: "user", ID: brokerTestPerson},
		newLens(accessCasePrivateLens, "trade-off", storedEnd{kind: graphstore.KindIssue, id: world.hidden.issue}, "", nil))
}

// writeVersion writes a version of document, as the private project's owner, that adds secret,
// so the artifact.version event of that version carries the document's text (case 7). It is the
// access-cases branch's writePrivateVersion (private_project_events_test.go:39 at d35f7def).
func (world *accessCaseWorld) writeVersion(t *testing.T, document, secret, summary string) {
	t.Helper()
	requireTaken(t, "write a version of document "+document, dispatchRequest(t, world.handler, http.MethodPost,
		"/api/v1/artifacts/"+document+"/edits", map[string]any{
			"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": secret + "\n"}},
			"summary": summary,
		}, brokerTestPerson), http.StatusOK)
}

// writeHiddenVersion is writeVersion of the private project's document with its own secret: the
// world writes one while it is seeded, and case 7's socket row writes another while its feeds
// are open.
func (world *accessCaseWorld) writeHiddenVersion(t *testing.T, summary string) {
	t.Helper()
	world.writeVersion(t, world.hidden.document, accessCaseSecret, summary)
}

// seedCase12 makes the two projects of case 12's finding, three issues each, PRIVX private with
// alice its owner and bob a full member its list does not name, and tells the stub broker about
// the read-only token of a full member that names no project: project scope read-person, the two
// words read and person, bob as its person, no project list (shapeOf, ciphertoken/shape.go:167).
func (world *accessCaseWorld) seedCase12(t *testing.T) {
	t.Helper()
	for _, project := range []string{accessCasePublicX, accessCasePrivateX} {
		created := world.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project})
		requireTaken(t, "create project "+project, created, http.StatusCreated)
		for nth := 1; nth <= 3; nth++ {
			key := world.issue(t, project, fmt.Sprintf("The %s issue %d", project, nth), nil)
			if nth == 1 && project == accessCasePublicX {
				world.publicXIssue = key
			}
			if nth == 1 && project == accessCasePrivateX {
				world.privateXIssue = key
			}
		}
	}
	world.hidden.issueX, world.shown.issueX = world.privateXIssue, world.publicXIssue
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, world.database, "make "+accessCasePrivateX+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(ctx, tx, world.deps.Events, accessCasePrivateX, brokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, world.deps.Events, accessCasePrivateX, model.ProjectPrivate, by)
		return err
	})
	answer := liveNamedToken(world.caller.jkt)
	answer.Session, answer.Person = accessCaseReadSession, unlistedPerson
	answer.ProjectScope, answer.Projects = oauthwire.ProjectScopeReadPerson, nil
	answer.Scope = ciphertoken.ScopeRead + " " + oauthwire.ScopePerson
	world.broker.Says(accessCaseReadToken, answer)
}

// accessCaseReplacer reads each row of from as the same row of to, so two answers that differ
// only in the row they name are one answer (answerDifferences). extra's pairs are read first,
// which is where a request's own Idempotency-Key goes. A pair whose first half is empty, or
// whose first half another pair already names, is left out: an empty one would match between
// every byte, and a repeated one would read one row's name as another's.
func accessCaseReplacer(from, to accessCasePlace, extra []string) *strings.Replacer {
	pairs := []string{}
	named := map[string]bool{}
	add := func(first, second string) {
		if first == "" || named[first] {
			return
		}
		named[first] = true
		pairs = append(pairs, first, second)
	}
	for nth := 0; nth+1 < len(extra); nth += 2 {
		add(extra[nth], extra[nth+1])
	}
	for _, pair := range [][2]string{
		{from.issue, to.issue},
		{from.project, to.project},
		{from.document, to.document},
		{strings.ToUpper(from.document), strings.ToUpper(to.document)},
		{from.documentSlug, to.documentSlug},
		{from.issueSlug, to.issueSlug},
		{from.ask, to.ask},
		{from.comment, to.comment},
		{from.message, to.message},
		{from.documentComment, to.documentComment},
		{from.thread, to.thread},
		{from.documentThread, to.documentThread},
		{from.definitionOfAsk, to.definitionOfAsk},
		{from.definitionOfDocument, to.definitionOfDocument},
		{from.listAsk, to.listAsk},
		{from.ownerAsk, to.ownerAsk},
		{from.documentAsk, to.documentAsk},
		{from.shortDocumentComment, to.shortDocumentComment},
		{from.shortAsk, to.shortAsk},
		{from.shortComment, to.shortComment},
		{from.shortMessage, to.shortMessage},
		{from.shortDocument, to.shortDocument},
		{from.sharedAsk, to.sharedAsk},
		{from.issueX, to.issueX},
		{accessCaseMissingLens, accessCasePrivateLens},
	} {
		add(pair[0], pair[1])
	}
	return strings.NewReplacer(pairs...)
}

// accessCaseReads records each statement sent on a context accessCaseHandlerStatements marks,
// with its arguments: the access-cases branch's hiddenRowReads
// (private_project_documents_test.go:346 at d35f7def). It is the instrument the read-only cases
// are measured with.
type accessCaseReads struct {
	mu   sync.Mutex
	sent []sentStatement
}

// accessCaseHandlerStatements marks the context the test's wrapper around a route's own handler
// runs that handler on, so accessCaseReads records the handler's statements and none of the
// layers' around it.
type accessCaseHandlerStatements struct{}

func (reads *accessCaseReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(accessCaseHandlerStatements{}) != nil {
		reads.mu.Lock()
		reads.sent = append(reads.sent, sentStatement{sql: data.SQL, args: data.Args})
		reads.mu.Unlock()
	}
	return ctx
}

func (reads *accessCaseReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers the statements recorded since the last take, and forgets them.
func (reads *accessCaseReads) take() []sentStatement {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	sent := reads.sent
	reads.sent = nil
	return sent
}

// accessCaseNamesHidden answers the first value of names a statement's arguments hold, and
// whether one does: an argument equal to it, an element of a list equal to it, or any argument
// whose text holds it. It is the branch's namesHidden
// (private_project_documents_test.go:374 at d35f7def).
func accessCaseNamesHidden(statement sentStatement, names []string) (string, bool) {
	for _, arg := range statement.args {
		var texts []string
		switch value := arg.(type) {
		case []string:
			texts = value
		case []byte:
			texts = []string{string(value)}
		default:
			texts = []string{fmt.Sprint(value)}
		}
		for _, text := range texts {
			for _, name := range names {
				if name != "" && strings.Contains(strings.ToLower(text), strings.ToLower(name)) {
					return name, true
				}
			}
		}
	}
	return "", false
}

// handlerReads runs request through the chain register builds for the route method and pattern
// name, with that route's own handler wrapped so the statements it sends are recorded, and
// answers the answer and those statements. A route the table does not hold fails the test, so a
// ledger row that names a route this tree no longer serves is a failure and not a pass.
func (world *accessCaseWorld) handlerReads(t *testing.T, method, pattern string, request *http.Request) (*httptest.ResponseRecorder, []sentStatement) {
	t.Helper()
	name := method + " " + pattern
	for _, route := range world.served.routes() {
		if route.Method+" "+route.Pattern != name {
			continue
		}
		own := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			own(w, r.WithContext(context.WithValue(r.Context(), accessCaseHandlerStatements{}, true)))
		}
		mux := http.NewServeMux()
		mux.Handle(name, world.served.routeHandler(route))
		world.reads.take()
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response, world.reads.take()
	}
	t.Fatalf("the route table holds no %s", name)
	return nil, nil
}

// accessCaseLiveSockets serves handler on a listener of its own and answers a dial of its live
// socket, as a page of build dev under header, read from once open, whose event feed waits on
// database: the access-cases branch's liveSocketsOn (private_project_events_test.go:287 at
// d35f7def).
func accessCaseLiveSockets(t *testing.T, handler http.Handler, database *store.Store) func(header http.Header) *socketClient {
	t.Helper()
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?" + url.Values{contracts.LiveSocketWebBuildParam: {"dev"}}.Encode()
	return func(header http.Header) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, address, header).servedBy(database).read()
	}
}

// accessCaseFeedThrough reads sub's events on client up to and with the first one done names, and
// answers every frame's bytes: the branch's feedThrough (private_project_events_test.go:300 at
// d35f7def), which answers the raw events so a case reads what reached the caller.
func accessCaseFeedThrough(t *testing.T, client *socketClient, sub, what string, done func([]byte) bool) []byte {
	t.Helper()
	var sent []byte
	for range maxLiveReplay {
		frame := eventFeedEvent(t, client, sub).Event
		sent = append(sent, frame...)
		sent = append(sent, '\n')
		if done(frame) {
			return sent
		}
	}
	t.Fatalf("%s did not reach %s within %d events", sub, what, maxLiveReplay)
	return nil
}

// accessCaseRenameTitle is the title the public project's issue is renamed to while every live
// feed under test is open: the event each feed waits for, since every caller reads the public
// project. It is one fixed text, so two runs of the same tree write one observation table.
const accessCaseRenameTitle = "Renamed for the access cases"
