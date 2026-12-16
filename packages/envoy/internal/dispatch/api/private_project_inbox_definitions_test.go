// private_project_inbox_definitions_test.go holds a person's saved definitions and the Inbox's
// threads to the one rule of who reads a project (access.Resolve). A definition whose ask, question
// block or document belongs to a project its caller does not read now answers as a definition no
// row holds, and lists as one. An Inbox thread of such a project is in no list, no count and no
// write, however the request narrows the threads, so a narrowing to that project's document, issue
// or project answers as a narrowing to one that does not exist. The project's owner and a person
// its access list names keep theirs, and a person off the list keeps the public project's.
package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	// missingDefinition is a definition id that no definition holds.
	missingDefinition = "2e8f4a61-3b5c-4d7e-8f9a-0b1c2d3e4f5a"
	// lastWriter is a person on the private project's access list who writes last in each thread
	// seedInboxThreads makes, so each thread is unread for every other person in it.
	lastWriter = "dave@example.com"
)

// seedDefinitions stores one saved definition of person's for each subject a definition names in
// the rig - the public project's ask and document, and the private project's ask, its document's
// question block (an ask of no issue) and its document - the public ones oldest, and answers each
// definition's id by its subject.
func (rig *privateItemRig) seedDefinitions(t *testing.T, person string) map[string]string {
	t.Helper()
	ctx := context.Background()
	var block string
	if err := rig.database.Pool.QueryRow(ctx, `select id::text from asks where block_artifact_id = $1::uuid and block_id = $2`,
		rig.private.document, handbookQuestion).Scan(&block); err != nil {
		t.Fatalf("read the private handbook's question block: %v", err)
	}
	subjects := []struct{ name, ask, document string }{
		{"the public project's ask", rig.public.ask, ""},
		{"the public project's document", "", rig.public.document},
		{"the private project's ask", rig.private.ask, ""},
		{"the private project's question block", block, ""},
		{"the private project's document", "", rig.private.document},
	}
	saved := map[string]string{}
	for nth, subject := range subjects {
		var id string
		if err := rig.database.Pool.QueryRow(ctx, `
			insert into definitions (id, person, ask_id, artifact_id, words, created_at)
			values (gen_random_uuid(), $1, nullif($2, '')::uuid, nullif($3, '')::uuid, '{handbook}',
			        now() - make_interval(mins => $4::int))
			returning id::text`, person, subject.ask, subject.document, len(subjects)-nth).Scan(&id); err != nil {
			t.Fatalf("save %s's definition of %s: %v", person, subject.name, err)
		}
		saved[subject.name] = id
	}
	return saved
}

// definitionReader is one caller of the definitions routes: the person whose definitions it reads,
// how it sends a GET, and whether access.Resolve lets it read the private project.
type definitionReader struct {
	name, person string
	send         func(path string) *httptest.ResponseRecorder
	readsPrivate bool
}

// definitionReaders are the owner, the listed person and the unlisted person, each from their
// browser, and the owner's personal token, which lists no project and so reads no private one.
func (rig *privateItemRig) definitionReaders(t *testing.T) []definitionReader {
	t.Helper()
	ownerToken := mintPersonalToken(t, rig.handler, brokerTestPerson, "owner", nil).Token
	browser := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		}
	}
	return []definitionReader{
		{"the owner", brokerTestPerson, browser(brokerTestPerson), true},
		{"the listed person", listedPerson, browser(listedPerson), true},
		{"the unlisted person", unlistedPerson, browser(unlistedPerson), false},
		{"the owner's personal token", brokerTestPerson, func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, ownerToken)
		}, false},
	}
}

// TestASavedDefinitionOfAPrivateProjectAnswersAsAMissingOne: GET /definitions/{id}, at either
// version, answers a caller's own definition of the private project's ask, question block or
// document, where the caller does not read that project, exactly as it answers an id no definition
// holds: status, headers and body, once the missing id is read as the definition's. The owner and
// the listed person read theirs, and every caller reads its definitions of the public project.
func TestASavedDefinitionOfAPrivateProjectAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	saved := map[string]map[string]string{}
	for _, person := range []string{brokerTestPerson, listedPerson, unlistedPerson} {
		saved[person] = rig.seedDefinitions(t, person)
	}
	hidden := 0
	readers := rig.definitionReaders(t)
	for _, version := range []string{"v1", "v2"} {
		for _, reader := range readers {
			missing := reader.send("/api/" + version + "/definitions/" + missingDefinition)
			if missing.Code != http.StatusNotFound {
				t.Fatalf("%s: %s reads a missing definition %d %s, want 404", version, reader.name, missing.Code, missing.Body.String())
			}
			for _, subject := range slices.Sorted(maps.Keys(saved[reader.person])) {
				id := saved[reader.person][subject]
				read := reader.send("/api/" + version + "/definitions/" + id)
				if reader.readsPrivate || strings.Contains(subject, "public") {
					if read.Code != http.StatusOK {
						t.Errorf("%s: %s reads its definition of %s %d %s, want 200", version, reader.name, subject, read.Code, read.Body.String())
					}
					continue
				}
				hidden++
				replacer := strings.NewReplacer(missingDefinition, id)
				if read.Code != missing.Code || read.Body.String() != replacer.Replace(missing.Body.String()) {
					t.Errorf("%s: %s reads its definition of %s %d %s, and a missing one %d %s, want one answer",
						version, reader.name, subject, read.Code, strings.TrimSpace(read.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
					continue
				}
				if diff := headerDifference(read.Header(), missing.Header(), replacer); diff != "" {
					t.Errorf("%s: %s's definition of %s and a missing one answer different headers: %s", version, reader.name, subject, diff)
				}
			}
		}
	}
	if hidden == 0 {
		t.Fatal("compared no definition of the private project with a missing one")
	}
}

// TestMyDefinitionsHoldNoDefinitionOfAProjectItsCallerCannotRead: GET /me/definitions, at either
// version, at every page and past the last, answers the unlisted person byte for byte what it
// answers once their definitions of the private project are gone, so neither a page nor its total
// holds one. The owner and the listed person list all five of theirs, the owner's personal token
// lists the two of the public project, and the unlisted person lists their two.
func TestMyDefinitionsHoldNoDefinitionOfAProjectItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	saved := map[string]map[string]string{}
	for _, person := range []string{brokerTestPerson, listedPerson, unlistedPerson} {
		saved[person] = rig.seedDefinitions(t, person)
	}
	want := map[string]int{"the owner": 5, "the listed person": 5, "the unlisted person": 2, "the owner's personal token": 2}
	readers := rig.definitionReaders(t)
	for _, version := range []string{"v1", "v2"} {
		for _, reader := range readers {
			listed := reader.send("/api/" + version + "/me/definitions")
			requireTaken(t, version+": "+reader.name+" lists their definitions", listed, http.StatusOK)
			if total := decodeBody[struct {
				Total int `json:"total"`
			}](t, listed).Total; total != want[reader.name] {
				t.Errorf("%s: %s lists %d definitions, want %d: %s", version, reader.name, total, want[reader.name], listed.Body.String())
			}
		}
	}
	unlisted := readers[2]
	pages := []string{"", "?limit=1", "?limit=1&offset=1", "?limit=2&offset=1", "?offset=10"}
	before := map[string]*httptest.ResponseRecorder{}
	for _, version := range []string{"v1", "v2"} {
		for _, page := range pages {
			before[version+page] = unlisted.send("/api/" + version + "/me/definitions" + page)
		}
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `delete from definitions where person = $1 and id = any($2::uuid[])`,
		unlistedPerson, []string{
			saved[unlistedPerson]["the private project's ask"], saved[unlistedPerson]["the private project's question block"],
			saved[unlistedPerson]["the private project's document"],
		}); err != nil {
		t.Fatalf("delete the unlisted person's definitions of the private project: %v", err)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, page := range pages {
			hidden, gone := before[version+page], unlisted.send("/api/"+version+"/me/definitions"+page)
			if hidden.Code != gone.Code || hidden.Body.String() != gone.Body.String() {
				t.Errorf("%s /me/definitions%s: with the private project's definitions the unlisted person reads %d %s, and without them %d %s, want one answer",
					version, page, hidden.Code, strings.TrimSpace(hidden.Body.String()), gone.Code, strings.TrimSpace(gone.Body.String()))
			}
		}
	}
}

// inboxThreads are the comment threads seedInboxThreads makes, each by its root's id: one on each
// project's issue and one on each project's own document.
type inboxThreads struct {
	privateIssue, privateDocument, publicIssue, publicDocument string
}

// seedInboxThreads makes the private project public again for a moment, has the unlisted person
// open a comment thread on each project's issue and on each project's own document, has the listed
// person, the owner and lastWriter reply in each, in that order, and then makes the project private
// again. Each thread is then unread for the unlisted person, the listed person and the owner, and
// the unlisted person's rows of the private project are rows of a project they no longer read. The
// unlisted person signs in under a login that is no email, and an access list names only emails,
// so a visibility change is how they come to read the project for a while.
func (rig *privateItemRig) seedInboxThreads(t *testing.T) inboxThreads {
	t.Helper()
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	seedMember(t, rig.database, rig.deps, lastWriter, "full", privateTestProject)
	makeVisible := func(visibility string) {
		accessWrite(t, rig.database, "make "+privateTestProject+" "+visibility, func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, privateTestProject, visibility, by)
			return err
		})
	}
	makeVisible(model.ProjectPublic)
	thread := func(path string) string {
		write := func(login string, input map[string]any) string {
			response := dispatchRequest(t, rig.handler, http.MethodPost, path, input, login)
			requireTaken(t, login+" writes on "+path, response, http.StatusCreated)
			return decodeBody[model.Comment](t, response).ID
		}
		root := write(unlistedPerson, map[string]any{"body": "Is this current?"})
		for _, login := range []string{listedPerson, brokerTestPerson, lastWriter} {
			write(login, map[string]any{"body": "A reply from " + login + ".", "reply_to": root})
		}
		return root
	}
	threads := inboxThreads{
		privateIssue:    thread("/api/v1/issues/" + rig.private.issue + "/comments"),
		privateDocument: thread("/api/v1/artifacts/" + rig.private.document + "/comments"),
		publicIssue:     thread("/api/v1/issues/" + rig.public.issue + "/comments"),
		publicDocument:  thread("/api/v1/artifacts/" + rig.public.document + "/comments"),
	}
	makeVisible(model.ProjectPrivate)
	return threads
}

// asOfMember is the snapshot time a thread read answers, which differs from one read to the next.
var asOfMember = regexp.MustCompile(`"as_of":"[^"]*"`)

// threadsAnswer is a thread read's answer with its snapshot time left out.
func threadsAnswer(response *httptest.ResponseRecorder) string {
	return asOfMember.ReplaceAllString(response.Body.String(), `"as_of":""`)
}

// listedThreads is the thread id of each row a thread read answers, at either version, and the
// total it answers.
func listedThreads(t *testing.T, response *httptest.ResponseRecorder) ([]string, int) {
	t.Helper()
	type row struct {
		ThreadID string `json:"thread_id"`
	}
	body := decodeBody[struct {
		Rows  []row `json:"rows"`
		Items []row `json:"items"`
		Total *int  `json:"total"`
	}](t, response)
	threads := []string{}
	for _, read := range append(body.Rows, body.Items...) {
		threads = append(threads, read.ThreadID)
	}
	slices.Sort(threads)
	total := -1
	if body.Total != nil {
		total = *body.Total
	}
	return threads, total
}

// threadReads are the two thread reads, GET /api/v1/me/replies and GET /api/v2/me/threads.
var threadReads = []string{"/api/v1/me/replies", "/api/v2/me/threads"}

// TestAnInboxReadHoldsNoThreadOfAProjectItsCallerCannotRead: the two thread reads answer the
// unlisted person, in the unread and the inbox state, a narrowing to the private project's document
// or issue exactly as a narrowing to a document or an issue that does not exist, status, headers and
// body, the snapshot time aside. Unnarrowed, at every page, they answer byte for byte what they
// answer once that person's rows of the private project are gone. The owner and the listed person
// read the private project's threads under each narrowing and unnarrowed, and the unlisted person
// reads the public project's.
func TestAnInboxReadHoldsNoThreadOfAProjectItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	threads := rig.seedInboxThreads(t)
	every := []string{threads.privateIssue, threads.privateDocument, threads.publicIssue, threads.publicDocument}
	slices.Sort(every)
	for _, read := range threadReads {
		for _, state := range []string{"unread", "inbox"} {
			for _, narrowing := range []struct{ name, private, missing, public string }{
				{"artifact", rig.private.document, missingDocument, rig.public.document},
				{"issue", rig.private.issue, missingIssue, rig.public.issue},
			} {
				query := func(value string) string { return read + "?state=" + state + "&" + narrowing.name + "=" + value }
				hidden := dispatchRequest(t, rig.handler, http.MethodGet, query(narrowing.private), nil, unlistedPerson)
				missing := dispatchRequest(t, rig.handler, http.MethodGet, query(narrowing.missing), nil, unlistedPerson)
				if hidden.Code != missing.Code || threadsAnswer(hidden) != threadsAnswer(missing) {
					t.Errorf("%s: the unlisted person reads the private project's threads %d %s, and a missing %s's %d %s, want one answer",
						query(narrowing.private), hidden.Code, strings.TrimSpace(hidden.Body.String()), narrowing.name, missing.Code, strings.TrimSpace(missing.Body.String()))
				} else if diff := headerDifference(hidden.Header(), missing.Header(), strings.NewReplacer()); diff != "" {
					t.Errorf("%s: the private project's threads and a missing %s's answer different headers: %s", query(narrowing.private), narrowing.name, diff)
				}
				own := map[string]string{"artifact": threads.privateDocument, "issue": threads.privateIssue}[narrowing.name]
				for _, login := range []string{brokerTestPerson, listedPerson} {
					listed, _ := listedThreads(t, dispatchRequest(t, rig.handler, http.MethodGet, query(narrowing.private), nil, login))
					if !slices.Equal(listed, []string{own}) {
						t.Errorf("%s: %s reads %v, want the private project's thread %s", query(narrowing.private), login, listed, own)
					}
				}
				public := map[string]string{"artifact": threads.publicDocument, "issue": threads.publicIssue}[narrowing.name]
				if listed, _ := listedThreads(t, dispatchRequest(t, rig.handler, http.MethodGet, query(narrowing.public), nil, unlistedPerson)); !slices.Equal(listed, []string{public}) {
					t.Errorf("%s: the unlisted person reads %v, want the public project's thread %s", query(narrowing.public), listed, public)
				}
			}
			for _, login := range []string{brokerTestPerson, listedPerson} {
				if listed, _ := listedThreads(t, dispatchRequest(t, rig.handler, http.MethodGet, read+"?state="+state, nil, login)); !slices.Equal(listed, every) {
					t.Errorf("%s?state=%s: %s reads %v, want every thread %v", read, state, login, listed, every)
				}
			}
		}
	}
	// The unlisted person dismissed the public project's document thread first and the private
	// project's threads later, so an after between the two is past their last visible dismissal.
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update user_threads set dismissed_at = case when project_key = $2 then '2026-01-02T00:00:00Z'::timestamptz else '2026-01-01T00:00:00Z' end
		where login = $1 and (project_key = $2 or thread_id = $3::uuid)`,
		unlistedPerson, privateTestProject, threads.publicDocument); err != nil {
		t.Fatalf("dismiss the unlisted person's threads: %v", err)
	}
	unnarrowed := []string{}
	for _, read := range threadReads {
		for _, query := range []string{"", "?state=inbox", "?limit=1", "?limit=1&offset=1", "?state=inbox&limit=1", "?kind=reply,agent", "?state=dismissed"} {
			unnarrowed = append(unnarrowed, read+query)
		}
	}
	unnarrowed = append(unnarrowed, threadReads[1]+"?state=dismissed&after=2026-01-01T12:00:00Z,00000000-0000-4000-8000-000000000000")
	before := map[string]*httptest.ResponseRecorder{}
	for _, path := range unnarrowed {
		before[path] = dispatchRequest(t, rig.handler, http.MethodGet, path, nil, unlistedPerson)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `delete from user_threads where login = $1 and project_key = $2`,
		unlistedPerson, privateTestProject); err != nil {
		t.Fatalf("delete the unlisted person's rows of the private project: %v", err)
	}
	for _, path := range unnarrowed {
		hidden, gone := before[path], dispatchRequest(t, rig.handler, http.MethodGet, path, nil, unlistedPerson)
		if hidden.Code != gone.Code || threadsAnswer(hidden) != threadsAnswer(gone) {
			t.Errorf("%s: with the private project's rows the unlisted person reads %d %s, and without them %d %s, want one answer",
				path, hidden.Code, strings.TrimSpace(hidden.Body.String()), gone.Code, strings.TrimSpace(gone.Body.String()))
		}
	}
	if listed, total := listedThreads(t, before[threadReads[0]]); !slices.Equal(listed, sortedOf(threads.publicIssue, threads.publicDocument)) || total != 2 {
		t.Errorf("%s: the unlisted person reads %v of %d, want the public project's two threads", threadReads[0], listed, total)
	}
}

// sortedOf is values, sorted.
func sortedOf(values ...string) []string {
	slices.Sort(values)
	return values
}

// threadMarks is what a write to the Inbox's marks can change of login's rows of project: each
// row's read mark, dismissal and version, as a JSON array restoreThreadMarks writes back.
func (rig *privateItemRig) threadMarks(t *testing.T, login, project string) string {
	t.Helper()
	var marks string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce(jsonb_agg(jsonb_build_object('thread_id', thread_id, 'read_through', read_through,
		                                             'dismissed_at', dismissed_at, 'version', version) order by thread_id), '[]')::text
		from user_threads where login = $1 and project_key = $2`, login, project).Scan(&marks); err != nil {
		t.Fatalf("read %s's marks on %s: %v", login, project, err)
	}
	return marks
}

// restoreThreadMarks writes marks, what threadMarks read, back over login's rows, so the next write
// meets the rows as the first one did.
func (rig *privateItemRig) restoreThreadMarks(t *testing.T, login, marks string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update user_threads u set read_through = s.read_through, dismissed_at = s.dismissed_at, version = s.version
		from jsonb_to_recordset($2::jsonb) as s (thread_id uuid, read_through timestamptz, dismissed_at timestamptz, version bigint)
		where u.login = $1 and u.thread_id = s.thread_id`, login, marks); err != nil {
		t.Fatalf("restore %s's marks: %v", login, err)
	}
}

// inboxWrite is one filtered write to the Inbox's marks: its method and path, and its body with the
// narrowing given.
type inboxWrite struct {
	name, method, path string
	body               func(narrowing map[string]any) map[string]any
}

// inboxWrites are the filtered writes to the Inbox's marks, each through the moment it is built:
// the mark-all and the dismissal of /api/v1, by kind and by type, and PATCH /api/v2/me/marks
// setting a read mark and a dismissal.
func inboxWrites() []inboxWrite {
	through := time.Now().UTC().Format(time.RFC3339Nano)
	with := func(fields map[string]any) func(map[string]any) map[string]any {
		return func(narrowing map[string]any) map[string]any {
			body := map[string]any{}
			for name, value := range fields {
				body[name] = value
			}
			for name, value := range narrowing {
				body[name] = value
			}
			return body
		}
	}
	filtered := func(set map[string]any) func(map[string]any) map[string]any {
		return func(narrowing map[string]any) map[string]any {
			return map[string]any{"filter": narrowing, "set": set}
		}
	}
	return []inboxWrite{
		{"mark all read", http.MethodPost, "/api/v1/me/inbox/read", with(map[string]any{"read_through": through})},
		{"mark all read by type", http.MethodPost, "/api/v1/me/inbox/read-by-type", with(map[string]any{"read_through": through, "type": []string{"comment"}})},
		{"dismiss", http.MethodPost, "/api/v1/me/inbox/dismiss", with(map[string]any{"dismiss_through": through})},
		{"dismiss by type", http.MethodPost, "/api/v1/me/inbox/dismiss-by-type", with(map[string]any{"dismiss_through": through, "type": []string{"comment"}})},
		{"a read mark by filter", http.MethodPatch, "/api/v2/me/marks", filtered(map[string]any{"read_through": through})},
		{"a dismissal by filter", http.MethodPatch, "/api/v2/me/marks", filtered(map[string]any{"dismissed_through": through})},
	}
}

// TestAnInboxWriteChangesNoThreadOfAProjectItsCallerCannotRead: each filtered write to the Inbox's
// marks answers the unlisted person a narrowing to the private project's document, issue or project
// exactly as a narrowing to one that does not exist, status, headers and body, and changes none of
// that person's rows of the private project; nor does an unnarrowed write, which changes the
// public project's threads alone. The owner and the listed person mark and dismiss the private
// project's thread under the same narrowing, and the unlisted person the public project's.
func TestAnInboxWriteChangesNoThreadOfAProjectItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	rig.seedInboxThreads(t)
	narrowings := []struct{ name, private, missing, public string }{
		{"artifact", rig.private.document, missingDocument, rig.public.document},
		{"issue", rig.private.issue, missingIssue, rig.public.issue},
		{"project", privateTestProject, missingProject, brokerTestProject},
	}
	narrowed := func(name, value string) map[string]any {
		if name == "project" {
			return map[string]any{name: []string{value}}
		}
		return map[string]any{name: value}
	}
	before := rig.threadMarks(t, unlistedPerson, privateTestProject)
	if before == "[]" {
		t.Fatal("the unlisted person holds no row of the private project to write")
	}
	for _, write := range inboxWrites() {
		for _, narrowing := range narrowings {
			hidden := dispatchRequest(t, rig.handler, write.method, write.path, write.body(narrowed(narrowing.name, narrowing.private)), unlistedPerson)
			label := fmt.Sprintf("%s narrowed to the private project's %s", write.name, narrowing.name)
			if after := rig.threadMarks(t, unlistedPerson, privateTestProject); after != before {
				t.Errorf("%s changed the unlisted person's rows of the private project from %s to %s", label, before, after)
				rig.restoreThreadMarks(t, unlistedPerson, before)
			}
			missing := dispatchRequest(t, rig.handler, write.method, write.path, write.body(narrowed(narrowing.name, narrowing.missing)), unlistedPerson)
			if hidden.Code != http.StatusOK || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
				t.Errorf("%s answers %d %s, and narrowed to a missing %s %d %s, want one 200",
					label, hidden.Code, strings.TrimSpace(hidden.Body.String()), narrowing.name, missing.Code, strings.TrimSpace(missing.Body.String()))
			} else if diff := headerDifference(hidden.Header(), missing.Header(), strings.NewReplacer()); diff != "" {
				t.Errorf("%s and the same write narrowed to a missing %s answer different headers: %s", label, narrowing.name, diff)
			}
		}
	}
	writes := inboxWrites()
	changed := func(response *httptest.ResponseRecorder) int {
		t.Helper()
		body := decodeBody[struct {
			Marked    int `json:"marked"`
			Dismissed int `json:"dismissed"`
			Updated   int `json:"updated"`
		}](t, response)
		return body.Marked + body.Dismissed + body.Updated
	}
	for _, control := range []struct {
		login string
		write inboxWrite
		value string
		name  string
	}{
		{brokerTestPerson, writes[0], rig.private.document, "artifact"},
		{listedPerson, writes[2], rig.private.document, "artifact"},
		{listedPerson, writes[4], rig.private.issue, "issue"},
		{brokerTestPerson, writes[5], privateTestProject, "project"},
		{unlistedPerson, writes[0], rig.public.document, "artifact"},
		{unlistedPerson, writes[3], brokerTestProject, "project"},
	} {
		response := dispatchRequest(t, rig.handler, control.write.method, control.write.path, control.write.body(narrowed(control.name, control.value)), control.login)
		requireTaken(t, control.login+": "+control.write.name+" narrowed to "+control.value, response, http.StatusOK)
		if got := changed(response); got == 0 {
			t.Errorf("%s: %s narrowed to %s changed nothing, want its thread: %s", control.login, control.write.name, control.value, response.Body.String())
		}
	}
	for _, write := range writes {
		response := dispatchRequest(t, rig.handler, write.method, write.path, write.body(map[string]any{}), unlistedPerson)
		requireTaken(t, "the unlisted person's "+write.name+", narrowed to nothing", response, http.StatusOK)
		if after := rig.threadMarks(t, unlistedPerson, privateTestProject); after != before {
			t.Errorf("the unlisted person's %s, narrowed to nothing, changed their rows of the private project from %s to %s", write.name, before, after)
			rig.restoreThreadMarks(t, unlistedPerson, before)
		}
	}
}

// threadVersion is the version of login's row of thread.
func (rig *privateItemRig) threadVersion(t *testing.T, login, thread string) int64 {
	t.Helper()
	var version int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select version from user_threads where login = $1 and thread_id = $2::uuid`,
		login, thread).Scan(&version); err != nil {
		t.Fatalf("read %s's version of thread %s: %v", login, thread, err)
	}
	return version
}

// threadRequest is one request that names a thread by its id: its method, path and body.
type threadRequest struct {
	name, method, path string
	body               any
}

// threadWrites are the requests that name one thread by its id, each with the body it sends for
// thread, whose row's version is version: the read mark of /api/v1, the mark of /api/v2 read,
// set to a read mark and to a dismissal at its path and as an item, and the dismissal that names
// its rows.
func threadWrites(thread string, version int64) []threadRequest {
	through := time.Now().UTC().Format(time.RFC3339Nano)
	return []threadRequest{
		{"the read mark of /api/v1", http.MethodPut, "/api/v1/me/threads/" + thread + "/read", map[string]any{"read_through": through}},
		{"its mark", http.MethodGet, "/api/v2/me/marks/thread/" + thread, nil},
		{"its read mark", http.MethodPatch, "/api/v2/me/marks/thread/" + thread, map[string]any{"read_through": through}},
		{"its dismissal", http.MethodPatch, "/api/v2/me/marks/thread/" + thread, map[string]any{"dismissed": true, "version": version}},
		{"its read mark as an item", http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{{"kind": "thread", "id": thread, "read_through": through}}}},
		{"the dismissal naming it", http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{
			"threads": []string{"reply:" + thread}, "seen_replies": map[string]any{"reply:" + thread: map[string]any{"version": version}},
		}},
	}
}

// TestAThreadOfAPrivateProjectAnswersByItsIDAsAnUnknownOne: every request that names one thread
// by its id - the read mark of /api/v1, the mark of /api/v2 read and written at its path and as an
// item, and the dismissal that names its rows - answers the unlisted person, for each of their
// threads of the private project, exactly as it answers an id no thread has, status, headers and
// body once the unknown id is read as the thread's, and changes none of their rows. The list of
// their thread marks answers byte for byte what it answers once those rows are gone. The owner and
// the listed person write their marks of the private project's threads, and the unlisted person
// theirs of the public project's.
func TestAThreadOfAPrivateProjectAnswersByItsIDAsAnUnknownOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	threads := rig.seedInboxThreads(t)
	before := rig.threadMarks(t, unlistedPerson, privateTestProject)
	for _, thread := range []string{threads.privateIssue, threads.privateDocument} {
		version := rig.threadVersion(t, unlistedPerson, thread)
		unknown, hidden := threadWrites(missingComment, version), threadWrites(thread, version)
		for nth := range hidden {
			got := dispatchRequest(t, rig.handler, hidden[nth].method, hidden[nth].path, hidden[nth].body, unlistedPerson)
			if after := rig.threadMarks(t, unlistedPerson, privateTestProject); after != before {
				t.Errorf("%s of %s changed the unlisted person's rows of the private project from %s to %s", hidden[nth].name, thread, before, after)
				rig.restoreThreadMarks(t, unlistedPerson, before)
			}
			want := dispatchRequest(t, rig.handler, unknown[nth].method, unknown[nth].path, unknown[nth].body, unlistedPerson)
			replacer := strings.NewReplacer(missingComment, thread)
			if got.Code != want.Code || got.Body.String() != replacer.Replace(want.Body.String()) {
				t.Errorf("%s of the private project's thread %s answers %d %s, and of an unknown id %d %s, want one answer",
					hidden[nth].name, thread, got.Code, strings.TrimSpace(got.Body.String()), want.Code, strings.TrimSpace(want.Body.String()))
			} else if diff := headerDifference(got.Header(), want.Header(), replacer); diff != "" {
				t.Errorf("%s of the private project's thread %s and of an unknown id answer different headers: %s", hidden[nth].name, thread, diff)
			}
		}
	}
	for _, control := range []struct{ login, thread string }{
		{brokerTestPerson, threads.privateIssue}, {listedPerson, threads.privateDocument}, {unlistedPerson, threads.publicIssue},
	} {
		for _, write := range threadWrites(control.thread, rig.threadVersion(t, control.login, control.thread)) {
			response := dispatchRequest(t, rig.handler, write.method, write.path, write.body, control.login)
			if response.Code != http.StatusOK && response.Code != http.StatusNoContent {
				t.Errorf("%s: %s of %s answers %d %s, want it taken", control.login, write.name, control.thread, response.Code, response.Body.String())
			}
		}
	}
	lists := []string{"/api/v2/me/marks?kind=thread", "/api/v2/me/marks"}
	listed := map[string]*httptest.ResponseRecorder{}
	for _, path := range lists {
		listed[path] = dispatchRequest(t, rig.handler, http.MethodGet, path, nil, unlistedPerson)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `delete from user_threads where login = $1 and project_key = $2`,
		unlistedPerson, privateTestProject); err != nil {
		t.Fatalf("delete the unlisted person's rows of the private project: %v", err)
	}
	for _, path := range lists {
		hidden, gone := listed[path], dispatchRequest(t, rig.handler, http.MethodGet, path, nil, unlistedPerson)
		if hidden.Code != gone.Code || hidden.Body.String() != gone.Body.String() {
			t.Errorf("%s: with the private project's rows the unlisted person reads %d %s, and without them %d %s, want one answer",
				path, hidden.Code, strings.TrimSpace(hidden.Body.String()), gone.Code, strings.TrimSpace(gone.Body.String()))
		}
	}
}

// TestADefinitionOfAnAskOfNoProjectIsReadByItsPerson: a definition of an ask on a file of an
// agent's conversation, which no project owns, is read by its person at either version, by id and
// in their list, as it was before definitions were held to their subject's project.
func TestADefinitionOfAnAskOfNoProjectIsReadByItsPerson(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	ctx := context.Background()
	var file, ask, definition string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'notes-md', 'notes.md', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text`, conversationSession).Scan(&file); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question) values ($1::uuid, jsonb_build_object('kind', 'session', 'id', $2::text), 'Which way?')
		returning id::text`, file, conversationSession).Scan(&ask); err != nil {
		t.Fatalf("open an ask on the conversation's file: %v", err)
	}
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into definitions (id, person, ask_id, words) values (gen_random_uuid(), $1, $2::uuid, '{way}') returning id::text`,
		unlistedPerson, ask).Scan(&definition); err != nil {
		t.Fatalf("save the unlisted person's definition: %v", err)
	}
	for _, version := range []string{"v1", "v2"} {
		read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/definitions/"+definition, nil, unlistedPerson)
		if read.Code != http.StatusOK {
			t.Errorf("%s: the unlisted person reads their definition of an ask of no project %d %s, want 200", version, read.Code, read.Body.String())
		}
		listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/me/definitions", nil, unlistedPerson)
		if !strings.Contains(listed.Body.String(), definition) {
			t.Errorf("%s: the unlisted person lists %d %s, want their definition %s", version, listed.Code, listed.Body.String(), definition)
		}
	}
}
