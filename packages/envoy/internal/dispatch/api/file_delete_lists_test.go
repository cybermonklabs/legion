package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// fileDeleteList is how TestFileDeleteLists reads one list of an owner's artifacts: the array
// member of its answer that holds them ("" for an array at the top), whether it holds the
// fixture's issue's artifacts alone (an issue's list, read and summary) or every artifact of the
// project (a project's lists), and whether it takes include_deleted=true.
type fileDeleteList struct {
	member         string
	issueOnly      bool
	includeDeleted bool
}

// fileDeleteLists is every route whose answer lists an owner's artifacts and leaves a deleted one
// out, by "<method> <pattern>", each reached through one of the four statements that filter on the
// live test (model.ArtifactLiveOf): issueArtifactsStatement, behind an issue's /api/v1 list and
// both reads of an issue; getIssueSummary's; listProjectArtifacts'; and artifactList.live, behind
// both /api/v2 lists.
var fileDeleteLists = map[string]fileDeleteList{
	"GET /api/v1/issues/{key}/artifacts":   {member: "", issueOnly: true, includeDeleted: true},
	"GET /api/v2/issues/{key}/artifacts":   {member: "items", issueOnly: true, includeDeleted: true},
	"GET /api/v1/projects/{key}/artifacts": {member: "", includeDeleted: true},
	"GET /api/v2/projects/{key}/artifacts": {member: "items", includeDeleted: true},
	"GET /api/v1/issues/{key}":             {member: "artifacts", issueOnly: true},
	"GET /api/v2/issues/{key}":             {member: "artifacts", issueOnly: true},
	"GET /api/v1/issues/{key}/summary":     {member: "documents", issueOnly: true},
}

// fileDeleteListReasons is every route whose answer lists artifacts and that fileDeleteLists does
// not read, with the reason no deleted file can be in it.
var fileDeleteListReasons = map[string]string{
	"GET /api/v1/agents/{session_id}/artifacts": "a conversation's file is never deleted (conversationFileRefusal)",
	"GET /api/v2/agents/{session_id}/artifacts": "a conversation's file is never deleted (conversationFileRefusal)",
}

// artifactRowTypes are the types an answer lists artifacts as: the artifact, the dashboard's row
// of it, the /api/v2 row and an issue summary's row.
var artifactRowTypes = []reflect.Type{
	reflect.TypeFor[model.Artifact](), reflect.TypeFor[artifactRead](), reflect.TypeFor[artifactV2](),
	reflect.TypeFor[issueSummaryDocument](),
}

// listsArtifacts reports whether a route's success answer, response (routeShape.Response), is a
// list of artifacts: an array of an artifact row type (artifactRowTypes), or an object one of whose
// members, its own or an embedded struct's, is one, as a /api/v2 page's items and an issue read's
// artifacts are.
func listsArtifacts(response any) bool {
	if response == nil {
		return false
	}
	answer := reflect.TypeOf(response)
	for answer.Kind() == reflect.Pointer {
		answer = answer.Elem()
	}
	return artifactRows(answer) || (answer.Kind() == reflect.Struct && holdsArtifactRows(answer))
}

// artifactRows reports whether value is a slice of an artifact row type.
func artifactRows(value reflect.Type) bool {
	return value.Kind() == reflect.Slice && slices.Contains(artifactRowTypes, value.Elem())
}

// holdsArtifactRows reports whether a field of object, or of a struct it embeds, is a slice of an
// artifact row type.
func holdsArtifactRows(object reflect.Type) bool {
	for index := range object.NumField() {
		field := object.Field(index)
		member := field.Type
		for member.Kind() == reflect.Pointer {
			member = member.Elem()
		}
		if artifactRows(member) || (field.Anonymous && member.Kind() == reflect.Struct && holdsArtifactRows(member)) {
			return true
		}
	}
	return false
}

// listedItems is the objects of the array member names in body ("" for the top level), by id.
func listedItems(body []byte, member string) map[string]map[string]any {
	var items []map[string]any
	if member == "" {
		_ = json.Unmarshal(body, &items)
	} else {
		var object map[string]json.RawMessage
		_ = json.Unmarshal(body, &object)
		_ = json.Unmarshal(object[member], &items)
	}
	listed := map[string]map[string]any{}
	for _, item := range items {
		if id, ok := item["id"].(string); ok {
			listed[id] = item
		}
	}
	return listed
}

// requireListedFileDeleted fails unless item is a deleted file's row, with the mark of its delete
// at at by user alice and no bytes: no hash and no token, on the row or on any version it lists,
// each of which carries its own mark.
func requireListedFileDeleted(t *testing.T, what string, item map[string]any, at time.Time) {
	t.Helper()
	by, _ := item["deleted_by"].(map[string]any)
	marked, _ := item["deleted_at"].(string)
	stamped, err := time.Parse(time.RFC3339Nano, marked)
	if item == nil || err != nil || !stamped.Equal(at) || by["kind"] != "user" || by["id"] != "alice" {
		t.Errorf("%s lists %v, want the deleted file with deleted_at %s and deleted_by user alice", what, item, at.Format(time.RFC3339Nano))
		return
	}
	for _, member := range []string{"sha256", "token", "markdown"} {
		if _, held := item[member]; held {
			t.Errorf("%s lists the deleted file with %s: %v", what, member, item)
		}
	}
	versions, _ := item["versions"].([]any)
	for _, listed := range versions {
		version, _ := listed.(map[string]any)
		_, hash := version["sha256"]
		_, token := version["token"]
		if version["deleted_at"] == nil || hash || token {
			t.Errorf("%s lists a version of the deleted file as %v, want its mark and no hash and no token", what, version)
		}
	}
}

// TestFileDeleteLists: each list of an owner's artifacts (fileDeleteLists), reached through its
// route, leaves a deleted file and a deleted image out and lists each live twin, the twin whose
// version 1 is deleted among them; a list that takes include_deleted=true lists the deleted file
// with its mark - who deleted it and when, its newest version's - and no bytes, and the twin with
// no mark. The set is held by the route table: every route of /api/v1 and /api/v2 whose answer is
// a list of artifacts (routeShape.Response, listsArtifacts) is read here or has a reason no
// deleted file can be in it (fileDeleteListReasons), and each entry names such a route.
func TestFileDeleteLists(t *testing.T) {
	t.Parallel()
	routes := (&server{}).routes()
	listing := map[string]bool{}
	for _, route := range append(servedAt(apiV1, routes), servedAt(apiV2, routes)...) {
		name := route.Method + " " + route.Pattern
		_, read := fileDeleteLists[name]
		_, reasoned := fileDeleteListReasons[name]
		lists := listsArtifacts(route.Shape.Response)
		listing[name] = lists
		if lists && !read && !reasoned {
			t.Errorf("%s answers a list of artifacts, and fileDeleteLists does not read it nor fileDeleteListReasons say why no deleted file is in it", name)
		}
	}
	for _, name := range slices.Concat(slices.Collect(maps.Keys(fileDeleteLists)), slices.Collect(maps.Keys(fileDeleteListReasons))) {
		if !listing[name] {
			t.Errorf("%s is named by fileDeleteLists or fileDeleteListReasons, and no mounted route there answers a list of artifacts", name)
		}
	}
	if t.Failed() {
		return
	}

	f := newFileDeleteFixture(t, "FDLS", false)
	f.deleteSubjects(t)
	for _, route := range slices.Sorted(maps.Keys(fileDeleteLists)) {
		list := fileDeleteLists[route]
		_, pattern, _ := strings.Cut(route, " ")
		target := strings.ReplaceAll(pattern, "{key}", f.issue)
		if strings.HasPrefix(pattern, "/api/v1/projects/") || strings.HasPrefix(pattern, "/api/v2/projects/") {
			target = strings.ReplaceAll(pattern, "{key}", f.project)
		}
		read := func(target string) map[string]map[string]any {
			t.Helper()
			response := dispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			return listedItems(response.Body.Bytes(), list.member)
		}
		listed := read(target)
		var withDeleted map[string]map[string]any
		if list.includeDeleted {
			withDeleted = read(target + "?include_deleted=true")
		}
		for _, subject := range f.subjects {
			if list.issueOnly && !strings.HasPrefix(subject.owner, "/api/v1/issues/") {
				continue
			}
			if _, held := listed[subject.deleted.ID]; held {
				t.Errorf("GET %s lists %s, which its delete took", target, subject.what)
			}
			if _, held := listed[subject.live.ID]; !held {
				t.Errorf("GET %s leaves out the live twin of %s, whose version 1 alone is deleted", target, subject.what)
			}
			if !list.includeDeleted {
				continue
			}
			what := "GET " + target + "?include_deleted=true"
			requireListedFileDeleted(t, what+" of "+subject.what+", which its delete took", withDeleted[subject.deleted.ID], subject.deletedAt)
			if twin, held := withDeleted[subject.live.ID]; !held || twin["deleted_at"] != nil || twin["deleted_by"] != nil {
				t.Errorf("%s lists the live twin of %s as %v, want it with no mark", what, subject.what, twin)
			}
		}
	}
}
