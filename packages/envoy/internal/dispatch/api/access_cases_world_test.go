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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const (
	accessCaseSecret      = "The vault under the private project opens at dusk."
	accessCaseShownSecret = "The public handbook names the door at noon."

	accessCaseLastWriter    = "dave@example.com"
	accessCaseReadSession   = "ses_accesscasesread"
	accessCaseReadToken     = "a-read-only-token-of-a-full-member"
	accessCasePublicX       = "PUBX"
	accessCasePrivateX      = "PRIVX"
	accessCasePrivateLens   = "3f1c9a2e-6b7d-4e8f-9a0b-1c2d3e4f5a6b"
	accessCaseMissingLens   = "4a2d0b3f-7c8e-4f90-8b1c-2d3e4f5a6b7c"
	accessCaseMissingSlug   = "no-such-document-md"
	accessCaseMissingIssueX = "NONEX-1"
)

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

var accessCaseDocumentCommentPrefix = accessCaseShortKind{"document comment", "b1000001", "b1000002", "e9999995"}

const (
	accessCaseDocumentAskQuestion = "Which way does the handbook of %s take?"
)

type accessCaseShortKind struct{ kind, shared, hidden, unheld string }

var accessCaseShortKinds = []accessCaseShortKind{
	{"ask", "a1000001", "a1000002", "e9999991"},
	{"comment", "c1000001", "c1000002", "e9999992"},
	{"message", "d1000001", "d1000002", "e9999993"},
	{"artifact", "f1000001", "f1000002", "e9999994"},
}

type accessCasePlace struct {
	project, issue, issueSlug                           string
	document, documentSlug                              string
	ask, comment, message                               string
	documentComment                                     string
	thread, documentThread                              string
	definitionOfAsk, definitionOfDocument               string
	listAsk, ownerAsk                                   string
	documentAsk, shortDocumentComment                   string
	shortAsk, shortComment, shortMessage, shortDocument string
	sharedAsk                                           string
	issueX                                              string
	secret                                              string
}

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

type accessCaseWorld struct {
	*privateDocumentRig
	hidden, shown, absent       accessCasePlace
	saved                       []accessCaseSaved
	identities                  *strings.Replacer
	reads                       *accessCaseReads
	privateXIssue, publicXIssue string
	live                        func(header http.Header) *socketClient
}

func newAccessCaseWorld(t *testing.T) *accessCaseWorld {
	t.Helper()
	reads := &accessCaseReads{}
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

type accessCaseSaved struct {
	person, project   string
	ofAsk, ofDocument string
}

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

func (world *accessCaseWorld) placeOf(place accessCasePlace, login string) accessCasePlace {
	for _, saved := range world.saved {
		if saved.person == login && saved.project == place.project {
			place.definitionOfAsk, place.definitionOfDocument = saved.ofAsk, saved.ofDocument
		}
	}
	return place
}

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

func accessCaseListQuestion(project string) string {
	return "Which way, the list ask of " + project + "?"
}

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
		place.shortAsk = chosenID(accessCaseShortKinds[0].shared, nth+1)
		place.shortComment = chosenID(accessCaseShortKinds[1].shared, nth+1)
		place.shortMessage = chosenID(accessCaseShortKinds[2].shared, nth+1)
		place.shortDocument = chosenID(accessCaseShortKinds[3].shared, nth+1)
		place.sharedAsk = chosenID(accessCaseShortKinds[0].shared, nth+1)
	}
	for _, short := range accessCaseShortKinds {
		seed(world.hidden, short.kind, chosenID(short.hidden, 1), short.kind+" alone")
	}
	world.hidden.shortAsk = accessCaseShortKinds[0].hidden
	world.hidden.shortComment = accessCaseShortKinds[1].hidden
	world.hidden.shortMessage = accessCaseShortKinds[2].hidden
	world.hidden.shortDocument = accessCaseShortKinds[3].hidden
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

func (world *accessCaseWorld) seedLens(t *testing.T) {
	t.Helper()
	writeReasoningAs(t, world.database, world.hidden.issue, model.Actor{Kind: "user", ID: brokerTestPerson},
		newLens(accessCasePrivateLens, "trade-off", storedEnd{kind: graphstore.KindIssue, id: world.hidden.issue}, "", nil))
}

func (world *accessCaseWorld) writeVersion(t *testing.T, document, secret, summary string) {
	t.Helper()
	requireTaken(t, "write a version of document "+document, dispatchRequest(t, world.handler, http.MethodPost,
		"/api/v1/artifacts/"+document+"/edits", map[string]any{
			"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": secret + "\n"}},
			"summary": summary,
		}, brokerTestPerson), http.StatusOK)
}

func (world *accessCaseWorld) writeHiddenVersion(t *testing.T, summary string) {
	t.Helper()
	world.writeVersion(t, world.hidden.document, accessCaseSecret, summary)
}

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

type accessCaseReads struct {
	mu   sync.Mutex
	sent []sentStatement
}

type accessCaseHandlerStatements struct{}

func (reads *accessCaseReads) record(ctx context.Context, sql string, args []any) {
	if ctx.Value(accessCaseHandlerStatements{}) != nil {
		reads.mu.Lock()
		reads.sent = append(reads.sent, sentStatement{sql: sql, args: args})
		reads.mu.Unlock()
	}
}

func (reads *accessCaseReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	reads.record(ctx, data.SQL, data.Args)
	return ctx
}

func (reads *accessCaseReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (reads *accessCaseReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (reads *accessCaseReads) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	reads.record(ctx, data.SQL, data.Args)
}

func (reads *accessCaseReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (reads *accessCaseReads) take() []sentStatement {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	sent := reads.sent
	reads.sent = nil
	return sent
}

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

const accessCaseRenameTitle = "Renamed for the access cases"
