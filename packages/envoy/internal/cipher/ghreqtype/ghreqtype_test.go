package ghreqtype

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestVendoredPermissionTableMatchesRecordedDigest(t *testing.T) {
	digest := fmt.Sprintf("%x", sha256.Sum256(permissionsJSON))
	if !slices.Contains(strings.Split(source, "\n"), "SHA-256: `"+digest+"`.") {
		t.Fatalf("embedded GitHub permission table has SHA-256 %s, which does not match SOURCE.md", digest)
	}
}

func TestRequestType(t *testing.T) {
	for _, tt := range []struct {
		name, method, path string
		want               RequestType
	}{
		{"pull list", "GET", "/repos/acme/widgets/pulls", RequestType{"pull_requests:read"}},
		{"pull create", "POST", "/repos/acme/widgets/pulls", RequestType{"pull_requests:write"}},
		{"literal beats parameter", "GET", "/repos/acme/widgets/pulls/comments", RequestType{"pull_requests:read"}},
		{"parameter without literal", "GET", "/repos/acme/widgets/pulls/42", RequestType{"contents:read", "pull_requests:read"}},
		{"path tail", "GET", "/repos/acme/widgets/contents/a/b/c.txt", RequestType{"contents:read"}},
		{"reference tail", "GET", "/repos/acme/widgets/commits/refs/heads/main", RequestType{"contents:read"}},
		{"multiple permissions, duplicate row", "DELETE", "/repos/acme/widgets/contents/file.txt", RequestType{"contents:write", "workflows:write"}},
		{"comment by ID", "GET", "/repos/acme/widgets/issues/comments/123", RequestType{"issues:read", "pull_requests:read"}},
		{"issue reactions by ID", "GET", "/repos/acme/widgets/issues/123/reactions", RequestType{"issues:read"}},
		{"user token only", "GET", "/repos/acme/widgets/import", nil},
		{"unknown method", "PATCH", "/repos/acme/widgets/pulls", nil},
		{"unknown route", "GET", "/repos/acme/widgets/no-such-route", nil},
		{"ordinary parameter is one segment", "GET", "/repos/acme/widgets/pulls/42/extra", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Of(tt.method, tt.path)
			if ok != (tt.want != nil) || !slices.Equal(got, tt.want) {
				t.Errorf("Of(%q, %q) = %v, %t; want %v, %t", tt.method, tt.path, got, ok, tt.want, tt.want != nil)
			}
		})
	}
}

func TestRequestTypeCanonicalPathForms(t *testing.T) {
	for _, path := range []string{
		"/repos/acme/widgets/pulls/",
		"/repos/acme/widgets/pulls?state=open",
		"/repos/acme/widgets/pulls#x",
		"/repos/acme%2Fwidgets/pulls",
		"/repos/acme/widgets/%70ulls",
		"/repos/acme//widgets/pulls",
		"/repos/acme/./widgets/pulls",
		"/repos/acme/widgets/../widgets/pulls",
		"/repos/acme/widgets/pulls/%63omments",
		"/repos/acme/widgets/contents/a%2fb",
		"/repos/acme/widgets/contents/a//b",
		"/repos/acme/widgets/contents/a/",
		"/repos/acme/widgets/contents/a/../b",
		"/repos/acme/widgets/contents/a?ref=b",
		"/repos/acme/widgets/contents/a#b",
	} {
		t.Run(path, func(t *testing.T) {
			if got, ok := Of("GET", path); ok || len(got) != 0 {
				t.Errorf("Of(GET, %q) = %v, %t; want no match", path, got, ok)
			}
		})
	}
	if got, ok := Of("get", "/repos/acme/widgets/pulls"); ok || len(got) != 0 {
		t.Errorf("Of(get, pulls) = %v, %t; want no match for a lowercase method", got, ok)
	}
}

func TestKeysAndReadAt(t *testing.T) {
	keys := Keys()
	for _, key := range []string{"contents", "metadata", "pull_requests", "workflows"} {
		if _, ok := slices.BinarySearch(keys, key); !ok {
			t.Errorf("sorted permission keys lack %q", key)
		}
	}
	if !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != len(keys) {
		t.Fatal("permission keys must be sorted and unique")
	}
	if _, err := time.Parse(time.DateOnly, ReadAt()); err != nil {
		t.Errorf("ReadAt() is not a calendar date: %v", err)
	}
}

func TestValidPermission(t *testing.T) {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(permissionsJSON, &data); err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("no permission keys read")
	}
	for key := range data {
		for _, access := range []string{"read", "write", "admin"} {
			if entry := key + ":" + access; !ValidPermission(entry) {
				t.Errorf("ValidPermission(%q) = false for a table key with a valid access level", entry)
			}
		}
	}
	for _, entry := range []string{"packages:read", "packages:write", "packages:admin"} {
		if !ValidPermission(entry) {
			t.Errorf("ValidPermission(%q) rejects a package scope", entry)
		}
	}
	for _, endpoint := range Endpoints() {
		for _, entry := range endpoint.RequestType {
			if strings.HasPrefix(entry, "packages:") {
				t.Errorf("annotation validation added a package scope to %s %s", endpoint.Method, endpoint.Template)
			}
		}
	}
	for _, entry := range []string{"nosuch:read", "pull_requests:delete", "pull_requests", "pull_requests:read,", "pull_requests:read:write", "Pull_requests:read", "pull_requests:READ"} {
		if ValidPermission(entry) {
			t.Errorf("ValidPermission(%q) = true for an invalid permission", entry)
		}
	}
}

func TestLookupResultsDoNotChangeLaterDecisions(t *testing.T) {
	got, ok := Of("GET", "/repos/acme/widgets/pulls")
	if !ok || len(got) != 1 {
		t.Fatalf("pull request lookup = %v, %t", got, ok)
	}
	got[0] = "contents:write"
	if next, _ := Of("GET", "/repos/acme/widgets/pulls"); !slices.Equal(next, RequestType{"pull_requests:read"}) {
		t.Errorf("modifying the result changed the next request type: %v", next)
	}
	keys := Keys()
	first := keys[0]
	keys[0] = "not_a_permission"
	if next := Keys()[0]; next != first {
		t.Errorf("modifying Keys changed the next call: %q", next)
	}
}

func TestEndpointsEnumerateInstallationRows(t *testing.T) {
	var raw map[string]struct {
		Permissions []map[string]any
	}
	if err := json.Unmarshal(permissionsJSON, &raw); err != nil {
		t.Fatal(err)
	}
	want := make(map[[2]string]map[string]bool)
	rows := 0
	for key, group := range raw {
		for _, row := range group.Permissions {
			if row["server-to-server"] != true {
				continue
			}
			rows++
			id := [2]string{row["requestPath"].(string), strings.ToUpper(row["verb"].(string))}
			if want[id] == nil {
				want[id] = make(map[string]bool)
			}
			want[id][key+":"+row["access"].(string)] = true
		}
	}
	if rows == 0 || rows == len(want) {
		t.Fatalf("expected a table with installation rows sharing endpoints, got %d rows and %d endpoints", rows, len(want))
	}
	endpoints := Endpoints()
	if len(endpoints) != len(want) {
		t.Fatalf("Endpoints returned %d endpoints, want %d from %d installation rows", len(endpoints), len(want), rows)
	}
	var prev [2]string
	for _, e := range endpoints {
		id := [2]string{e.Template, e.Method}
		if prev[0] > id[0] || (prev[0] == id[0] && prev[1] >= id[1]) {
			t.Fatalf("endpoint %v is out of order after %v", id, prev)
		}
		prev = id
		if !slices.IsSorted(e.RequestType) || len(e.RequestType) != len(want[id]) {
			t.Errorf("%v: unexpected permissions %v, want sorted keys of %v", id, e.RequestType, want[id])
		}
		for _, permission := range e.RequestType {
			if !ValidPermission(permission) {
				t.Errorf("%v: %q is not valid in a policy annotation", id, permission)
			}
			if !want[id][permission] {
				t.Errorf("%v: unexpected or duplicate permission %s", id, permission)
			}
			delete(want[id], permission)
		}
		delete(want, id)
	}
	if len(want) != 0 {
		t.Errorf("endpoints missing: %v", want)
	}
	first, firstPermission := endpoints[0], endpoints[0].RequestType[0]
	endpoints[0].RequestType[0] = "not_a_permission"
	endpoints[0] = Endpoint{}
	if got := Endpoints()[0]; got.Template != first.Template || got.Method != first.Method || got.RequestType[0] != firstPermission {
		t.Errorf("mutating Endpoints altered the next read: %+v", got)
	}
}

func TestFewerMultiSegmentParametersBreaksTie(t *testing.T) {
	table := load([]byte(`{
		"contents": {"permissions": [
			{"verb":"get","requestPath":"/repos/{owner}/{repo}/ref/{ref}","access":"read","server-to-server":true}
		]},
		"metadata": {"permissions": [
			{"verb":"get","requestPath":"/repos/{owner}/{repo}/ref/{id}","access":"read","server-to-server":true}
		]}
	}`))
	for _, tt := range []struct {
		path, permission string
	}{
		{"/repos/acme/widgets/ref/main", "metadata:read"},
		{"/repos/acme/widgets/ref/feature/topic", "contents:read"},
	} {
		if got, ok := table.match("GET", tt.path); !ok || !slices.Equal(got.RequestType, RequestType{tt.permission}) {
			t.Errorf("GET %s = %v, %t; want %s", tt.path, got.RequestType, ok, tt.permission)
		}
	}
}

func TestEqualRankConflictFailsClosed(t *testing.T) {
	for _, tt := range []struct {
		path, template string
	}{
		{"/repos/acme/widgets/issues/comments/reactions", ""},
		{"/repos/acme/widgets/issues/comments/12345/reactions", "/repos/{owner}/{repo}/issues/comments/{comment_id}/reactions"},
		{"/repos/acme/widgets/issues/12345/reactions", "/repos/{owner}/{repo}/issues/{issue_number}/reactions"},
	} {
		got, ok := Match("GET", tt.path)
		if ok != (tt.template != "") || got.Template != tt.template {
			t.Errorf("Match(GET, %q) = %+v, %t; want template %q", tt.path, got, ok, tt.template)
		}
	}
}

func TestEndpointsSortedFreshAndAgreeWithOf(t *testing.T) {
	for _, e := range Endpoints() {
		sample := strings.Split(e.Template, "/")
		for i, part := range sample {
			param, ok := strings.CutPrefix(part, "{")
			if !ok {
				continue
			}
			param = strings.TrimSuffix(param, "}")
			switch {
			case param == "owner" || param == "org" || param == "username" || param == "enterprise":
				sample[i] = "acme"
			case param == "repo":
				sample[i] = "widgets"
			case param == "ref" || param == "tag" || param == "branch":
				sample[i] = "main"
			case param == "basehead":
				sample[i] = "main...feature"
			case param == "path" || param == "file_path":
				sample[i] = "docs/README.md"
			case param == "id" || param == "number" || param == "run_attempt" ||
				strings.HasSuffix(param, "_id") || strings.HasSuffix(param, "_number"):
				sample[i] = "12345"
			default:
				sample[i] = "v1"
			}
		}
		path := strings.Join(sample, "/")
		match, ok := Match(e.Method, path)
		if !ok || match.Method != e.Method || match.Template != e.Template || !slices.Equal(match.RequestType, e.RequestType) {
			t.Errorf("Match(%s, %q) = %+v, %t; want %+v", e.Method, path, match, ok, e)
		}
		if got, ok := Of(e.Method, path); !ok || !slices.Equal(got, e.RequestType) {
			t.Errorf("Of(%s, %q) = %v, %t; want %v", e.Method, path, got, ok, e.RequestType)
		}
	}
}
