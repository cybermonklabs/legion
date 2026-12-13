package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// fileDeleteAnswer is what one route answers for a deleted file or image of an issue or a
// project. Its zero value is no class, so an entry of deletedFileAnswers always names one of the
// four.
type fileDeleteAnswer int

const (
	// fileAnswer410 is the rule of a route that answers a live file with success: the deleted
	// file is answered 410 ARTIFACT_DELETED, whose body says who deleted it and when, wherever
	// the live file of the same owner and kind, sent the same request by the same caller, is
	// answered with success, and with the live file's own refusal wherever that file is refused
	// (an issue's file on a route of a project's, a caller the route does not take). Each such
	// route refuses the deleted file (fileDeletedError) after its own refusals.
	fileAnswer410 fileDeleteAnswer = iota + 1
	// fileAnswerLive is a read of what hangs on the file - its events, its comments, its asks and
	// its references - which answers the deleted file as it answered it live.
	fileAnswerLive
	// fileAnswerRefused is a route that refuses every live file and image, whatever its owner and
	// whoever calls (NOT_DOCUMENT, ARTIFACT_KIND_MISMATCH, TARGET_NOT_FOUND, a slug the route's
	// owner holds no artifact at), and refuses the deleted file the same way.
	fileAnswerRefused
	// fileAnswerDelete is a delete, of the whole file or of one version of it: the first deletes,
	// and a second answers 204 and writes nothing.
	fileAnswerDelete
)

// deletedFileAnswers is the answer of every route that reaches one file or image of an issue or
// a project, by "<method> <pattern>": each route of /api/v1 and /api/v2 that the walk takes
// (fileDeleteWalk). TestFileDeleteRouteAnswers holds it to the mounted table, so a route added
// under /artifacts/{id} or /artifacts/{slug} fails that test until it is classed here, and an entry
// whose route goes fails it until it is taken out; TestFileDeleteRoutes drives each route for a
// deleted file and its live twin and holds each to its class.
var deletedFileAnswers = map[string]fileDeleteAnswer{
	// A file by its id, at /api/v1 and at /api/v2. The two deletes, the restore and the delete of
	// one version are one routeRow each where both versions serve them.
	"DELETE /api/v1/artifacts/{id}":                          fileAnswerDelete,
	"DELETE /api/v2/artifacts/{id}":                          fileAnswerDelete,
	"DELETE /api/v1/artifacts/{id}/versions/{number}":        fileAnswerDelete,
	"DELETE /api/v2/artifacts/{id}/versions/{number}":        fileAnswerDelete,
	"POST /api/v1/artifacts/{id}/restores":                   fileAnswerRefused,
	"POST /api/v2/artifacts/{id}/restores":                   fileAnswerRefused,
	"GET /api/v1/artifacts/{id}":                             fileAnswer410,
	"PATCH /api/v1/artifacts/{id}":                           fileAnswerRefused,
	"POST /api/v1/artifacts/{id}/approval-requests":          fileAnswerRefused,
	"GET /api/v1/artifacts/{id}/asks":                        fileAnswerLive,
	"POST /api/v1/artifacts/{id}/asks":                       fileAnswer410,
	"GET /api/v1/artifacts/{id}/blocks":                      fileAnswerRefused,
	"GET /api/v1/artifacts/{id}/blocks/{block_id}":           fileAnswerRefused,
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     fileAnswerRefused,
	"GET /api/v1/artifacts/{id}/changes":                     fileAnswerRefused,
	"GET /api/v1/artifacts/{id}/comments":                    fileAnswerLive,
	"POST /api/v1/artifacts/{id}/comments":                   fileAnswer410,
	"POST /api/v1/artifacts/{id}/edits":                      fileAnswerRefused,
	"GET /api/v1/artifacts/{id}/events":                      fileAnswerLive,
	"POST /api/v1/artifacts/{id}/plan-reviews":               fileAnswerRefused,
	"POST /api/v1/artifacts/{id}/rebuild":                    fileAnswerRefused,
	"GET /api/v1/artifacts/{id}/references":                  fileAnswerLive,
	"GET /api/v1/artifacts/{id}/reviews":                     fileAnswer410,
	"POST /api/v1/artifacts/{id}/reviews":                    fileAnswerRefused,
	"GET /api/v1/artifacts/{id}/spec-form":                   fileAnswerRefused,
	"GET /api/v1/artifacts/{id}/subscribers":                 fileAnswer410,
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": fileAnswer410,
	"GET /api/v1/artifacts/{id}/text":                        fileAnswerRefused,
	"POST /api/v1/artifacts/{id}/versions":                   fileAnswerRefused,
	"GET /api/v1/artifacts/{id}/versions/{number}":           fileAnswer410,
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":  fileAnswerRefused,
	"GET /api/v2/artifacts/{id}":                             fileAnswer410,
	"PATCH /api/v2/artifacts/{id}":                           fileAnswerRefused,
	"GET /api/v2/artifacts/{id}/asks":                        fileAnswerLive,
	"GET /api/v2/artifacts/{id}/comments":                    fileAnswerLive,
	"GET /api/v2/artifacts/{id}/events":                      fileAnswerLive,
	"GET /api/v2/artifacts/{id}/references":                  fileAnswerLive,
	"GET /api/v2/artifacts/{id}/reviews":                     fileAnswer410,
	"POST /api/v2/artifacts/{id}/asks":                       fileAnswer410,
	"POST /api/v2/artifacts/{id}/comments":                   fileAnswer410,
	"POST /api/v2/artifacts/{id}/reviews":                    fileAnswerRefused,
	"POST /api/v2/artifacts/{id}/edits":                      fileAnswerRefused,
	"POST /api/v2/artifacts/{id}/versions":                   fileAnswerRefused,
	"POST /api/v2/artifacts/{id}/approval-requests":          fileAnswerRefused,
	"POST /api/v2/artifacts/{id}/plan-reviews":               fileAnswerRefused,
	"POST /api/v2/artifacts/{id}/rebuilds":                   fileAnswerRefused,
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":           fileAnswerRefused,
	"GET /api/v2/artifacts/{id}/changes":                     fileAnswerRefused,
	"GET /api/v2/artifacts/{id}/versions":                    fileAnswer410,
	"GET /api/v2/artifacts/{id}/versions/{number}":           fileAnswer410,
	"GET /api/v2/artifacts/{id}/subscribers":                 fileAnswer410,
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": fileAnswer410,

	// A file by its slug, which /api/v1 alone serves: an issue's routes find an issue's file and
	// no project's, a project's routes the reverse, and a conversation's routes neither, since a
	// file of an issue or a project names no session.
	"GET /api/v1/issues/{key}/artifacts/{slug}":                          fileAnswer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":                   fileAnswerRefused,
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                     fileAnswerRefused,
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":        fileAnswer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":                   fileAnswerRefused,
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":                fileAnswerRefused,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":       fileAnswerRefused,
	"GET /api/v1/projects/{key}/artifacts/{slug}":                        fileAnswer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":                 fileAnswerRefused,
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":                   fileAnswerRefused,
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":                fileAnswer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}":      fileAnswer410,
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":                 fileAnswerRefused,
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":              fileAnswerRefused,
	"GET /api/v1/agents/{session_id}/artifacts/{slug}":                   fileAnswerRefused,
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": fileAnswerRefused,

	// A reader's mark of the file, whose path holds its id outside /artifacts/.
	"GET /api/v1/me/documents/{id}/read": fileAnswer410,
	"PUT /api/v1/me/documents/{id}/read": fileAnswer410,
	"GET /api/v2/me/marks/{kind}/{id}":   fileAnswer410,
	"PATCH /api/v2/me/marks/{kind}/{id}": fileAnswer410,
}

// fileReachingRoutes is every route whose pattern neither holds /artifacts/{id} or
// /artifacts/{slug} nor declares an id of kind artifact, though one of its path's values names an
// artifact: a reader's mark of a document by {kind}/{id}, whose kind document names the file. The
// walk takes each of them as it takes the routes fileDeleteWalk names.
var fileReachingRoutes = []string{
	"GET /api/v2/me/marks/{kind}/{id}",
	"PATCH /api/v2/me/marks/{kind}/{id}",
}

// fileDeleteWalk reports whether the walk takes route on its own: a route whose declaration says
// its {id} is an artifact's (idRoute's Kind, which GET and PUT /api/v1/me/documents/{id}/read
// state too), or whose pattern holds /artifacts/{id} or /artifacts/{slug}, an agent's conversation's
// included, and no test hook (a path with a `_test` segment), which no deleted file's answer covers.
func fileDeleteWalk(route apiRoute) bool {
	if strings.Contains(route.Pattern, "/_test/") {
		return false
	}
	return (route.IDs != nil && route.IDs.Kind == "artifact") ||
		strings.Contains(route.Pattern, "/artifacts/{id}") || strings.Contains(route.Pattern, "/artifacts/{slug}")
}

// fileAnswerFaults names, sorted, each way answers disagrees with mounted, the routes /api/v1 and
// /api/v2 mount: a route the walk takes (fileDeleteWalk, fileReachingRoutes) that answers gives no
// class, a route of fileReachingRoutes nothing mounts, an entry no mounted route has, an entry for
// a mounted route the walk does not take, an entry whose class is none of the four, and a /api/v2
// route whose declared refusals say otherwise than its class: one classed fileAnswer410 declares
// the refusal of a deleted file (fileDeletedRefusal) and no other declares it. Each fault begins
// with the route it names.
func fileAnswerFaults(mounted []apiRoute, answers map[string]fileDeleteAnswer) []string {
	served := map[string]apiRoute{}
	taken := map[string]bool{}
	for _, route := range mounted {
		name := route.Method + " " + route.Pattern
		served[name] = route
		if fileDeleteWalk(route) {
			taken[name] = true
		}
	}
	var faults []string
	for _, name := range fileReachingRoutes {
		taken[name] = true
		if _, ok := served[name]; !ok {
			faults = append(faults, fmt.Sprintf("%s is in fileReachingRoutes, and no route of /api/v1 or /api/v2 is mounted there", name))
		}
	}
	for name := range taken {
		if _, classed := answers[name]; !classed {
			faults = append(faults, fmt.Sprintf("%s reaches a file, and deletedFileAnswers gives it no answer: class it as fileDeleteAnswer says", name))
		}
	}
	for name, answer := range answers {
		route, ok := served[name]
		switch {
		case !ok:
			faults = append(faults, fmt.Sprintf("%s is in deletedFileAnswers, and no route of /api/v1 or /api/v2 is mounted there", name))
		case !taken[name]:
			faults = append(faults, fmt.Sprintf("%s is in deletedFileAnswers, and the walk does not take it: it names no artifact", name))
		}
		if answer < fileAnswer410 || answer > fileAnswerDelete {
			faults = append(faults, fmt.Sprintf("%s has the answer %d in deletedFileAnswers, which is none of fileAnswer410, fileAnswerLive, fileAnswerRefused and fileAnswerDelete", name, answer))
		}
		if !ok || route.Version != apiV2 {
			continue
		}
		switch declared := slices.Contains(route.Refusals, fileDeletedRefusal); {
		case answer == fileAnswer410 && !declared:
			faults = append(faults, fmt.Sprintf("%s answers a deleted file 410 ARTIFACT_DELETED, and its row does not declare fileDeletedRefusal", name))
		case answer != fileAnswer410 && declared:
			faults = append(faults, fmt.Sprintf("%s declares fileDeletedRefusal, and deletedFileAnswers says it never answers a deleted file 410", name))
		}
	}
	slices.Sort(faults)
	return faults
}

// TestFileDeleteRouteAnswers walks every route /api/v1 and /api/v2 mount, read from the table alone
// with no database, and holds deletedFileAnswers to it (fileAnswerFaults): each route that names a
// file by its id or its slug, and each of fileReachingRoutes, has one answer for a deleted file,
// each entry names a route the walk takes, and each /api/v2 route answering a deleted file 410
// declares it. Its controls add a made-up route under /artifacts/{id} to the walk, an entry for it
// to the answers, and take the declaration off a route classed fileAnswer410, and each is refused
// by name.
func TestFileDeleteRouteAnswers(t *testing.T) {
	t.Parallel()
	mounted := (&server{}).routes()
	mounted = append(servedAt(apiV1, mounted), servedAt(apiV2, mounted)...)
	faults := fileAnswerFaults(mounted, deletedFileAnswers)
	for _, fault := range faults {
		t.Error(fault)
	}

	const widgets = "GET /api/v1/artifacts/{id}/widgets"
	// added is the faults beside the walk's own, so each control holds whatever the table holds.
	added := func(got []string) []string {
		return slices.DeleteFunc(got, func(fault string) bool { return slices.Contains(faults, fault) })
	}
	t.Run("control: a route keyed by a file that the answers do not class", func(t *testing.T) {
		route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/widgets"}, Version: apiV1}
		got := added(fileAnswerFaults(append(slices.Clone(mounted), route), deletedFileAnswers))
		if len(got) != 1 || !strings.HasPrefix(got[0], widgets+" reaches a file") {
			t.Fatalf("the walk with %s added faults %q beside its own, want one that names it unclassed", widgets, got)
		}
	})
	t.Run("control: an answer for a route that nothing mounts", func(t *testing.T) {
		answers := maps.Clone(deletedFileAnswers)
		answers[widgets] = fileAnswer410
		got := added(fileAnswerFaults(mounted, answers))
		if len(got) != 1 || !strings.HasPrefix(got[0], widgets+" is in deletedFileAnswers, and no route") {
			t.Fatalf("the answers with %s added faults %q beside their own, want one that names it unmounted", widgets, got)
		}
	})
	t.Run("control: a route that answers 410 and does not declare it", func(t *testing.T) {
		const read = "GET /api/v2/artifacts/{id}"
		stripped := slices.Clone(mounted)
		for index, route := range stripped {
			if route.Method+" "+route.Pattern == read {
				stripped[index].Refusals = slices.DeleteFunc(slices.Clone(route.Refusals),
					func(refusal apicode.Refusal) bool { return refusal == fileDeletedRefusal })
			}
		}
		got := added(fileAnswerFaults(stripped, deletedFileAnswers))
		if len(got) != 1 || !strings.HasPrefix(got[0], read+" answers a deleted file 410") {
			t.Fatalf("the walk with %s's declaration taken off added faults %q beside its own, want one that names it", read, got)
		}
	})
}

// fileRouteBody is what the walk sends a route of deletedFileAnswers beside its path: the JSON
// body (nil for none), whether that body names the session that acts, which an agent's token
// names in actor, and the query the path carries ("" for none).
type fileRouteBody struct {
	body   map[string]any
	acting bool
	query  string
}

// fileRouteBodies is what the walk sends each route of deletedFileAnswers, the body and the query
// a live file's success needs where it has one. TestFileDeleteRoutes holds the two to each other,
// so a route added there fails until it is named here.
var fileRouteBodies = map[string]fileRouteBody{
	"DELETE /api/v1/artifacts/{id}":                          {acting: true},
	"DELETE /api/v2/artifacts/{id}":                          {acting: true},
	"DELETE /api/v1/artifacts/{id}/versions/{number}":        {acting: true},
	"DELETE /api/v2/artifacts/{id}/versions/{number}":        {acting: true},
	"POST /api/v1/artifacts/{id}/restores":                   {acting: true},
	"POST /api/v2/artifacts/{id}/restores":                   {acting: true},
	"GET /api/v1/artifacts/{id}":                             {},
	"PATCH /api/v1/artifacts/{id}":                           {body: map[string]any{"name": "renamed-by-the-walk.txt"}},
	"POST /api/v1/artifacts/{id}/approval-requests":          {body: map[string]any{"summary": "Approve the walk."}},
	"GET /api/v1/artifacts/{id}/asks":                        {},
	"POST /api/v1/artifacts/{id}/asks":                       {body: walkAsk, acting: true},
	"GET /api/v1/artifacts/{id}/blocks":                      {},
	"GET /api/v1/artifacts/{id}/blocks/{block_id}":           {},
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     {body: map[string]any{"text_sha256": walkDigest}},
	"GET /api/v1/artifacts/{id}/changes":                     {query: "?from=1&to=2"},
	"GET /api/v1/artifacts/{id}/comments":                    {},
	"POST /api/v1/artifacts/{id}/comments":                   {body: walkComment, acting: true},
	"POST /api/v1/artifacts/{id}/edits":                      {body: walkEdit},
	"GET /api/v1/artifacts/{id}/events":                      {query: "?limit=200"},
	"POST /api/v1/artifacts/{id}/plan-reviews":               {body: map[string]any{"version": 1}},
	"POST /api/v1/artifacts/{id}/rebuild":                    {body: map[string]any{}},
	"GET /api/v1/artifacts/{id}/references":                  {},
	"GET /api/v1/artifacts/{id}/reviews":                     {},
	"POST /api/v1/artifacts/{id}/reviews":                    {body: walkReview, acting: true},
	"GET /api/v1/artifacts/{id}/spec-form":                   {},
	"GET /api/v1/artifacts/{id}/subscribers":                 {},
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": {},
	"GET /api/v1/artifacts/{id}/text":                        {},
	"POST /api/v1/artifacts/{id}/versions":                   {body: walkVersion},
	"GET /api/v1/artifacts/{id}/versions/{number}":           {},
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":  {body: walkReview, acting: true},
	"GET /api/v2/artifacts/{id}":                             {},
	"PATCH /api/v2/artifacts/{id}":                           {body: map[string]any{"name": "renamed-by-the-walk.txt"}},
	"GET /api/v2/artifacts/{id}/asks":                        {},
	"GET /api/v2/artifacts/{id}/comments":                    {},
	"GET /api/v2/artifacts/{id}/events":                      {},
	"GET /api/v2/artifacts/{id}/references":                  {},
	"GET /api/v2/artifacts/{id}/reviews":                     {},
	"POST /api/v2/artifacts/{id}/asks":                       {body: walkAsk, acting: true},
	"POST /api/v2/artifacts/{id}/comments":                   {body: walkComment, acting: true},
	"POST /api/v2/artifacts/{id}/reviews":                    {body: walkReview, acting: true},
	"POST /api/v2/artifacts/{id}/edits":                      {body: walkEdit},
	"POST /api/v2/artifacts/{id}/versions":                   {body: walkVersion},
	"POST /api/v2/artifacts/{id}/approval-requests":          {body: map[string]any{"summary": "Approve the walk."}},
	"POST /api/v2/artifacts/{id}/plan-reviews":               {body: map[string]any{"version": 1}},
	"POST /api/v2/artifacts/{id}/rebuilds":                   {body: map[string]any{}},
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":           {},
	"GET /api/v2/artifacts/{id}/changes":                     {query: "?version_from=1&version_to=2"},
	"GET /api/v2/artifacts/{id}/versions":                    {},
	"GET /api/v2/artifacts/{id}/versions/{number}":           {},
	"GET /api/v2/artifacts/{id}/subscribers":                 {},
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": {},

	"GET /api/v1/issues/{key}/artifacts/{slug}":                          {},
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":                   {},
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                     {},
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":        {},
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":                   {body: walkEdit},
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":                {body: walkVersion},
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":       {body: map[string]any{"prevented_by": []any{}}, acting: true},
	"GET /api/v1/projects/{key}/artifacts/{slug}":                        {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":                 {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":                   {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":                {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}":      {},
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":                 {body: walkEdit},
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":              {body: walkVersion},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}":                   {},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": {},

	"GET /api/v1/me/documents/{id}/read": {},
	"PUT /api/v1/me/documents/{id}/read": {body: map[string]any{"version": 1}},
	"GET /api/v2/me/marks/{kind}/{id}":   {},
	"PATCH /api/v2/me/marks/{kind}/{id}": {body: map[string]any{"read_version": 1}},
}

// fileWalkSession is the session the walk names in the path of an agent's conversation, which
// holds no file of an issue or a project.
const fileWalkSession = "session-0123456789abcdef"

// fileSubject is one file or image a file-delete fixture deletes, and its live twin: what it is,
// the /api/v1 path of its owner, the file deleted whole and the twin, each uploaded twice, and,
// once the fixture's deletes ran (deleteSubjects), when the delete took the deleted file and when
// the delete of the twin's version 1 took that version, the twin's newest version staying live.
type fileSubject struct {
	what      string
	owner     string
	deleted   model.Artifact
	live      model.Artifact
	deletedAt time.Time
	versionAt time.Time
}

// fileDeleteFixture is a project, an issue of it and the files a test deletes, an issue's and a
// project's file and image, each with its live twin of the same owner and kind, on a server of its
// own whose Envoy listener is the fakeListener listener stands in for, or none.
type fileDeleteFixture struct {
	handler  http.Handler
	database *store.Store
	project  string
	issue    string
	subjects []fileSubject
	listener *fakeListener
	sessions int
}

// newFileDeleteFixture builds the fixture of project on a server of its own, whose Envoy listener
// is a fakeListener where listen holds and none otherwise, nothing deleted yet.
func newFileDeleteFixture(t *testing.T, project string, listen bool) *fileDeleteFixture {
	t.Helper()
	f := &fileDeleteFixture{project: project}
	var envoyURL string
	if listen {
		envoyURL, f.listener = newFakeListener(t, nil, []map[string]any{})
	}
	f.handler, f.database, _ = newTestServer(t, testServerOptions{envoyURL: envoyURL})
	f.issue = createInteractionIssue(t, f.handler, project, "Files a delete takes", "The spec.\n").Key
	text := func(words string) []byte { return []byte(words + "\n") }
	for _, subject := range []struct {
		what, owner, prefix, extension, contentType string
		content                                     func(string) []byte
	}{
		{"an issue's file", "/api/v1/issues/" + f.issue, "issue", ".txt", "text/plain", text},
		{"an issue's image", "/api/v1/issues/" + f.issue, "issue", ".png", "image/png", pngBytes},
		{"a project's file", "/api/v1/projects/" + project, "project", ".txt", "text/plain", text},
		{"a project's image", "/api/v1/projects/" + project, "project", ".png", "image/png", pngBytes},
	} {
		upload := func(name string) model.Artifact {
			return uploadVersions(t, f.handler, subject.owner, name, subject.contentType,
				subject.content("The first version of "+name), subject.content("The second version of "+name))
		}
		f.subjects = append(f.subjects, fileSubject{
			what: subject.what, owner: subject.owner,
			deleted: upload(subject.prefix + "-gone" + subject.extension),
			live:    upload(subject.prefix + "-kept" + subject.extension),
		})
	}
	return f
}

// deleteSubjects deletes each subject's file whole and its twin's version 1, as alice, and keeps
// when each delete took them.
func (f *fileDeleteFixture) deleteSubjects(t *testing.T) {
	t.Helper()
	for index := range f.subjects {
		subject := &f.subjects[index]
		requireDeleteAnswered(t, "delete "+subject.what,
			dispatchRequest(t, f.handler, http.MethodDelete, "/api/v1/artifacts/"+subject.deleted.ID, nil, "alice"))
		requireDeleteAnswered(t, "delete version 1 of the twin of "+subject.what,
			dispatchRequest(t, f.handler, http.MethodDelete, "/api/v1/artifacts/"+subject.live.ID+"/versions/1", nil, "alice"))
		deleted, twin := fileVersionRows(t, f.database, subject.deleted.ID), fileVersionRows(t, f.database, subject.live.ID)
		if len(deleted) != 2 || deleted[1].DeletedAt == nil || len(twin) != 2 || twin[0].DeletedAt == nil || twin[1].DeletedAt != nil {
			t.Fatalf("after the deletes of %s the file's versions are %+v and its twin's %+v, want both of the file's deleted and the twin's first alone",
				subject.what, deleted, twin)
		}
		subject.deletedAt, subject.versionAt = *deleted[1].DeletedAt, *twin[0].DeletedAt
	}
}

// subscribed is a session the fixture's listener holds subscribed to artifact's own topics, a new
// one at each call, so each unsubscribe the walk sends finds its session subscribed.
func (f *fileDeleteFixture) subscribed(artifact model.Artifact) string {
	f.sessions++
	session := "ses-file-walk-" + strconv.Itoa(f.sessions)
	base := documentSubscriberBase(artifact.Project, artifact.Slug)
	f.listener.mu.Lock()
	f.listener.interests[session] = []string{base, base + ".>"}
	f.listener.mu.Unlock()
	return session
}

// target is the path and the query the walk sends route for artifact: its pattern with each value
// the route names filled in, number as the version, the fixture's issue or project as the owner a
// slug route names, and the route's query (fileRouteBodies).
func (f *fileDeleteFixture) target(route string, artifact model.Artifact, number int) string {
	_, pattern, _ := strings.Cut(route, " ")
	key := f.issue
	if strings.HasPrefix(pattern, "/api/v1/projects/") {
		key = f.project
	}
	session := fileWalkSession
	if strings.Contains(pattern, "/subscribers/{session_id}") {
		session = f.subscribed(artifact)
	}
	return strings.NewReplacer(
		"{id}", artifact.ID, "{key}", key, "{slug}", artifact.Slug, "{number}", strconv.Itoa(number),
		"{block_id}", "b-walk", "{kind}", "document", "{session_id}", session,
	).Replace(pattern) + fileRouteBodies[route].query
}

// fileCaller is a credential the walk sends each route with: a person's own, alice's, and the
// deployment's shared agent token, which names its session in actor where the body takes one.
type fileCaller struct {
	name string
	send func(t *testing.T, handler http.Handler, method, target string, body fileRouteBody) *httptest.ResponseRecorder
}

// fileCallers are the two credentials of the walk.
var fileCallers = []fileCaller{
	{
		name: "a person's own credential",
		send: func(t *testing.T, handler http.Handler, method, target string, body fileRouteBody) *httptest.ResponseRecorder {
			var payload any
			if body.body != nil {
				payload = body.body
			}
			return dispatchRequest(t, handler, method, target, payload, "alice")
		},
	},
	{
		name: "an agent's token",
		send: func(t *testing.T, handler http.Handler, method, target string, body fileRouteBody) *httptest.ResponseRecorder {
			t.Helper()
			payload := maps.Clone(body.body)
			if body.acting {
				if payload == nil {
					payload = map[string]any{}
				}
				payload["actor"] = sessionActor()
			}
			var reader io.Reader = http.NoBody
			if payload != nil {
				data, err := json.Marshal(payload)
				if err != nil {
					t.Fatalf("encode the body of %s %s: %v", method, target, err)
				}
				reader = bytes.NewReader(data)
			}
			request := httptest.NewRequest(method, target, reader)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer agent-token")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		},
	},
}

// send sends route for artifact as caller, with number as the version its path names.
func (f *fileDeleteFixture) send(t *testing.T, caller fileCaller, route string, artifact model.Artifact, number int) *httptest.ResponseRecorder {
	t.Helper()
	method, _, _ := strings.Cut(route, " ")
	return caller.send(t, f.handler, method, f.target(route, artifact, number), fileRouteBodies[route])
}

// answeredWithSuccess reports whether response is a success.
func answeredWithSuccess(response *httptest.ResponseRecorder) bool {
	return response.Code >= 200 && response.Code < 300
}

// requireFileDeletedAnswer fails unless response is 410 ARTIFACT_DELETED, kept by no cache, naming
// user alice as who deleted the file name at at in the spec's words, and, where version is not 0,
// that version of it, which its body names beside the mark.
func requireFileDeletedAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, name string, at time.Time, version int) {
	t.Helper()
	var body struct {
		Code      string       `json:"code"`
		Error     string       `json:"error"`
		DeletedAt *time.Time   `json:"deleted_at"`
		DeletedBy *model.Actor `json:"deleted_by"`
		Version   *int         `json:"version"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	when := at.UTC().Format(time.RFC3339)
	want := fmt.Sprintf("%s was deleted by user alice at %s.", name, when)
	if version != 0 {
		want = fmt.Sprintf("Version %d of %s was deleted by user alice at %s.", version, name, when)
	}
	versioned := (version == 0 && body.Version == nil) || (version != 0 && body.Version != nil && *body.Version == version)
	if response.Code != http.StatusGone || body.Code != apicode.ArtifactDeleted.V1Name() || body.Error != want ||
		body.DeletedAt == nil || !body.DeletedAt.Equal(at) || body.DeletedBy == nil || body.DeletedBy.Kind != "user" ||
		body.DeletedBy.ID != "alice" || !versioned || response.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%s: status=%d Cache-Control=%q body=%s, want 410 ARTIFACT_DELETED with no-store, deleted_at %s, deleted_by user alice and %q",
			what, response.Code, response.Header().Get("Cache-Control"), response.Body.String(), at.Format(time.RFC3339Nano), want)
	}
}

// requireSameFileRefusal fails unless deleted is the refusal live is: its status and its code.
func requireSameFileRefusal(t *testing.T, what string, live, deleted *httptest.ResponseRecorder) {
	t.Helper()
	if deleted.Code != live.Code || refusalCode(deleted.Body.Bytes()) != refusalCode(live.Body.Bytes()) {
		t.Errorf("%s: the deleted file is answered %d %s, want %d %s as its live twin is: %s",
			what, deleted.Code, deleted.Body.String(), live.Code, refusalCode(live.Body.Bytes()), live.Body.String())
	}
}

// fileWalkOrder is the routes of deletedFileAnswers in the order the walk sends them: the reads
// first, then the writes, so a write that changes a live twin - a comment, an ask, a subscriber's
// delete, a reader's mark - changes it after every read of it.
func fileWalkOrder() []string {
	routes := slices.Sorted(maps.Keys(deletedFileAnswers))
	slices.SortStableFunc(routes, func(left, right string) int {
		return boolOrder(!strings.HasPrefix(left, "GET "), !strings.HasPrefix(right, "GET "))
	})
	return routes
}

// TestFileDeleteRoutes drives every route of deletedFileAnswers through the handler, at /api/v1
// and /api/v2 alike, for a deleted file and for its live twin of the same owner and kind - an
// issue's file and image and a project's file and image - once with a person's own credential and
// once with an agent's token, with the body fileRouteBodies gives the route, and holds each to its
// class: a fileAnswer410 route answers the deleted file 410 ARTIFACT_DELETED with the mark and the
// file's words wherever it answers the twin with success, and the twin's refusal wherever it
// refuses the twin, and answers some twin with success; a fileAnswerRefused route refuses every
// twin and the deleted file the same way; a fileAnswerLive route answers the deleted file as it
// answered it before its delete, its status and every id it named, and as its twin's status; a
// delete answers the deleted file 204 and writes nothing. Each route keyed by a version answers
// the twin's deleted version 1 as a fileAnswer410 route answers the deleted file, in the version's
// words, wherever it answers the twin's live version 2 with success, and that version's refusal
// elsewhere. The subscriber routes reach the fixture's stand-in Envoy listener.
func TestFileDeleteRoutes(t *testing.T) {
	t.Parallel()
	for route := range deletedFileAnswers {
		if _, sent := fileRouteBodies[route]; !sent {
			t.Errorf("%s is a route of deletedFileAnswers that fileRouteBodies does not name", route)
		}
	}
	for route := range fileRouteBodies {
		if _, classed := deletedFileAnswers[route]; !classed {
			t.Errorf("%s is named by fileRouteBodies and is no route of deletedFileAnswers", route)
		}
	}
	if t.Failed() {
		return
	}

	f := newFileDeleteFixture(t, "FDRW", true)
	const number = 2
	routes := fileWalkOrder()
	key := func(route string, subject fileSubject, caller fileCaller) string {
		return route + " for " + subject.what + " as " + caller.name
	}
	before := map[string]deletedReadAnswer{}
	for _, route := range routes {
		if deletedFileAnswers[route] != fileAnswerLive {
			continue
		}
		for _, subject := range f.subjects {
			for _, caller := range fileCallers {
				before[key(route, subject, caller)] = deletedAnswerOf(f.send(t, caller, route, subject.deleted, number))
			}
		}
	}

	f.deleteSubjects(t)

	for _, route := range routes {
		successes := 0
		for _, subject := range f.subjects {
			for _, caller := range fileCallers {
				what := key(route, subject, caller)
				switch deletedFileAnswers[route] {
				case fileAnswerDelete:
					rows := fileVersionRows(t, f.database, subject.deleted.ID)
					removals := len(documentMarkEvents(t, f.database, "artifact.removed", subject.deleted.ID))
					requireDeleteAnswered(t, what, f.send(t, caller, route, subject.deleted, number))
					if again := fileVersionRows(t, f.database, subject.deleted.ID); !equalVersionRows(again, rows) {
						t.Errorf("%s changed the deleted file's versions: %+v, want %+v", what, again, rows)
					}
					if again := len(documentMarkEvents(t, f.database, "artifact.removed", subject.deleted.ID)); again != removals {
						t.Errorf("%s appended an artifact.removed: the file holds %d, want %d", what, again, removals)
					}
				case fileAnswer410:
					live, deleted := f.send(t, caller, route, subject.live, number), f.send(t, caller, route, subject.deleted, number)
					if answeredWithSuccess(live) {
						successes++
						requireFileDeletedAnswer(t, what, deleted, subject.deleted.Name, subject.deletedAt, 0)
					} else {
						requireSameFileRefusal(t, what, live, deleted)
					}
				case fileAnswerRefused:
					live, deleted := f.send(t, caller, route, subject.live, number), f.send(t, caller, route, subject.deleted, number)
					if answeredWithSuccess(live) {
						t.Errorf("%s: the live twin is answered %d %s, and deletedFileAnswers classes the route fileAnswerRefused",
							what, live.Code, live.Body.String())
					}
					requireSameFileRefusal(t, what, live, deleted)
				case fileAnswerLive:
					live, deleted := f.send(t, caller, route, subject.live, number), deletedAnswerOf(f.send(t, caller, route, subject.deleted, number))
					was := before[what]
					if deleted.status != was.status || deleted.status != live.Code {
						t.Errorf("%s: status=%d body=%s, want %d as before its delete and as its live twin's %d: %s",
							what, deleted.status, deleted.body, was.status, live.Code, was.body)
					}
					for _, id := range was.ids {
						if !slices.Contains(deleted.ids, id) {
							t.Errorf("%s no longer names %s, which it named before its delete: %s", what, id, deleted.body)
						}
					}
				default:
					t.Errorf("%s is classed %d, which the walk does not send", route, deletedFileAnswers[route])
				}
			}
		}
		if deletedFileAnswers[route] == fileAnswer410 && successes == 0 {
			t.Errorf("%s is classed fileAnswer410, and it answered no live twin with success", route)
		}
	}

	// A deleted version of a live file: each route keyed by a version answers the twin's version
	// 1, which its delete took, as it answers a deleted file, in the version's words, wherever it
	// answers the twin's live version 2 with success.
	for _, route := range routes {
		class := deletedFileAnswers[route]
		if !strings.Contains(route, "{number}") || class == fileAnswerDelete {
			continue
		}
		successes := 0
		for _, subject := range f.subjects {
			for _, caller := range fileCallers {
				what := key(route, subject, caller) + ", the twin's deleted version 1"
				live, deleted := f.send(t, caller, route, subject.live, 2), f.send(t, caller, route, subject.live, 1)
				if answeredWithSuccess(live) {
					successes++
					requireFileDeletedAnswer(t, what, deleted, subject.live.Name, subject.versionAt, 1)
				} else {
					requireSameFileRefusal(t, what, live, deleted)
				}
			}
		}
		if (class == fileAnswer410) != (successes > 0) {
			t.Errorf("%s is classed %d, and it answered %d live versions with success", route, class, successes)
		}
	}
}
