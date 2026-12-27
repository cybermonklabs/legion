package ghreqtype

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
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
			got, ok := OfSegments(tt.method, mustSegments(t, tt.path))
			if ok != (tt.want != nil) || !slices.Equal(got, tt.want) {
				t.Errorf("OfSegments(%q, %q) = %v, %t; want %v, %t", tt.method, tt.path, got, ok, tt.want, tt.want != nil)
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
		"/repos/acme//widgets/pulls",
		"/repos/acme/./widgets/pulls",
		"/repos/acme/widgets/../widgets/pulls",
		"/repos/acme/widgets/contents/a//b",
		"/repos/acme/widgets/contents/a/",
		"/repos/acme/widgets/contents/a/../b",
		"/repos/acme/widgets/contents/a?ref=b",
		"/repos/acme/widgets/contents/a#b",
	} {
		t.Run(path, func(t *testing.T) {
			segments, err := Segments(path)
			if got, ok := OfSegments("GET", segments); err == nil && ok {
				t.Errorf("%q = %v, want no match", path, got)
			}
		})
	}
	for path, want := range map[string]RequestType{
		"/repos/acme/widgets/%70ulls":          {"pull_requests:read"},
		"/repos/acme/widgets/pulls/%63omments": {"pull_requests:read"},
		"/repos/acme/widgets/contents/a%2fb":   {"contents:read"},
	} {
		if got, ok := OfSegments("GET", mustSegments(t, path)); !ok || !slices.Equal(got, want) {
			t.Errorf("%s = %v, %t; want %v", path, got, ok, want)
		}
	}
	if got, ok := OfSegments("get", mustSegments(t, "/repos/acme/widgets/pulls")); ok || len(got) != 0 {
		t.Errorf("lowercase method = %v, %t; want no match", got, ok)
	}
}

func TestLookupResultsDoNotChangeLaterDecisions(t *testing.T) {
	segments := mustSegments(t, "/repos/acme/widgets/pulls")
	got, ok := OfSegments("GET", segments)
	if !ok || len(got) != 1 {
		t.Fatalf("pull request lookup = %v, %t", got, ok)
	}
	got[0] = "contents:write"
	if next, _ := OfSegments("GET", segments); !slices.Equal(next, RequestType{"pull_requests:read"}) {
		t.Errorf("modifying the result changed the next request type: %v", next)
	}
}

func TestTableLoadsInstallationRows(t *testing.T) {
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
	for id, permissions := range want {
		segments := sampleSegments(id[0])
		got, ok := MatchSegments(id[1], segments)
		if !ok || got.Template != id[0] || got.Method != id[1] || !slices.Equal(got.RequestType, slices.Sorted(maps.Keys(permissions))) {
			t.Errorf("%s %s: got %+v (%t), want %v", id[1], id[0], got, ok, permissions)
		}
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
		if got, ok := table.matchSegments("GET", mustSegments(t, tt.path)); !ok || !slices.Equal(got.RequestType, RequestType{tt.permission}) {
			t.Errorf("GET %s = %v, %t; want %s", tt.path, got.RequestType, ok, tt.permission)
		}
	}
}

func TestEqualRankConflictFailsClosed(t *testing.T) {
	for _, tt := range []struct {
		path string
		want RequestType
	}{
		{"/repos/acme/widgets/issues/comments/reactions", nil},
		{"/repos/acme/widgets/issues/comments/12345/reactions", RequestType{"issues:read"}},
		{"/repos/acme/widgets/issues/12345/reactions", RequestType{"issues:read"}},
	} {
		got, ok := OfSegments("GET", mustSegments(t, tt.path))
		if ok != (tt.want != nil) || !slices.Equal(got, tt.want) {
			t.Errorf("%q = %v, %t; want %v", tt.path, got, ok, tt.want)
		}
	}
}

func mustSegments(t *testing.T, path string) []string {
	t.Helper()
	segments, err := Segments(path)
	if err != nil {
		t.Fatal(err)
	}
	return segments
}

func sampleSegments(template string) []string {
	sample := strings.Split(strings.TrimPrefix(template, "/"), "/")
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
		case param == "path":
			sample[i] = "docs/README.md"
		case param == "id" || param == "number" || param == "run_attempt" ||
			strings.HasSuffix(param, "_id") || strings.HasSuffix(param, "_number"):
			sample[i] = "12345"
		default:
			sample[i] = "v1"
		}
	}
	return sample
}
