package ghreqtype

import (
	"slices"
	"strings"
	"testing"
)

func TestSegmentsSplitBeforeDecoding(t *testing.T) {
	got, err := Segments("/repos/acme/widgets/branches/feature%2Fx")
	if want := []string{"repos", "acme", "widgets", "branches", "feature/x"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("Segments = %q, %v; want %q", got, err, want)
	}
}

func TestCensusRefForms(t *testing.T) {
	for _, tc := range []struct{ suffix, template string }{
		{"branches/feature%2Fx", "branches/{branch}"},
		{"git/ref/tags/v1%2F2", "git/ref/{ref}"},
		{"compare/a...b%2Fc", "compare/{basehead}"},
		{"branches/feature%2Fx/protection", "branches/{branch}/protection"},
		{"contents/dir%2Ffile", "contents/{path}"},
		{"contents/dir/file", "contents/{path}"},
	} {
		t.Run(tc.suffix, func(t *testing.T) { assertSegmentMatch(t, tc.suffix, tc.template) })
	}
}

func assertSegmentMatch(t *testing.T, suffix, template string) {
	t.Helper()
	segments, err := Segments("/repos/acme/widgets/" + suffix)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := MatchSegments("GET", segments)
	if want := "/repos/{owner}/{repo}/" + template; !ok || got.Template != want {
		t.Fatalf("MatchSegments = %v, %v; want %s", got, ok, want)
	}
	permissions, ok := OfSegments("GET", segments)
	if !ok || !slices.Equal(permissions, got.RequestType) {
		t.Fatalf("OfSegments = %v, %v; want %v", permissions, ok, got.RequestType)
	}
}

func TestSlashOnlyInSlashHoldingParameters(t *testing.T) {
	for _, path := range []string{
		"/repos/ac%2Fme/widgets/pulls", "/repos/acme/wid%2Fgets/pulls", "/repos/acme/widgets/pulls/1%2F2", "/repos/acme/widgets/git/commits/a%2Fb",
	} {
		segments, err := Segments(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := MatchSegments("GET", segments); ok {
			t.Errorf("%s matched %s", path, got.Template)
		}
	}
	assertSegmentMatch(t, "commits/a%2Fb", "commits/{ref}")
}

func TestEnvironmentNameEncodedOnly(t *testing.T) {
	assertSegmentMatch(t, "environments/prod%2Feu", "environments/{environment_name}")
	segments, err := Segments("/repos/acme/widgets/environments/prod%2Feu/deployment-branch-policies")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := MatchSegments("GET", segments); !ok || got.Template != "/repos/{owner}/{repo}/environments/{environment_name}/deployment-branch-policies" {
		t.Fatalf("deployment branch policies = %v, %v", got, ok)
	}
	if got, ok := MatchSegments("GET", []string{"repos", "acme", "widgets", "environments", "prod", "eu"}); ok {
		t.Fatalf("literal slash matched %s", got.Template)
	}
}

func TestLiteralBranchSuffixClassifiesAsBranch(t *testing.T) {
	assertSegmentMatch(t, "branches/feature/x/protection", "branches/{branch}")
	assertSegmentMatch(t, "branches/feature%2Fx/protection", "branches/{branch}/protection")
}

func TestSegmentsRefuse(t *testing.T) {
	for _, path := range []string{
		"/a%5Cb", "/a%5cb", `/a\b`, "/a/%2E%2E/b", "/a/%2e/b", "/a/../b", "/a/./b", "/contents/a%2F..%2Fb", "/branches/a%2F%2Fb", "/branches/%2Fa", "/branches/a%2F", "/branches/%252F", "/branches/a%2", "/branches/x/", "/branches//x", "/", "branches/x", "/branches/x?q=1", "/branches/x#f",
		"/a/.;/b", "/a/..;x/b", "/a/%2e%2e;x/b", "/a/..%3Bx/b", "/contents/a%2F..%3bx%2Fb",
	} {
		if got, err := Segments(path); err == nil {
			t.Errorf("Segments(%q) = %q, want a refusal", path, got)
		}
	}
}

func TestSegmentsKeepNonDotParameters(t *testing.T) {
	got, err := Segments("/contents/file.txt%3Bx")
	if want := []string{"contents", "file.txt;x"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("Segments = %q, %v; want %q", got, err, want)
	}
}

func TestSlashHoldingListFromTable(t *testing.T) {
	seen := make(map[string]bool)
	for _, routes := range upstream.byMethod {
		for _, route := range routes {
			endpoint := route.endpoint
			template := strings.Split(endpoint.Template[1:], "/")
			for i, part := range template {
				name, param := strings.CutPrefix(part, "{")
				if !param {
					continue
				}
				name = strings.TrimSuffix(name, "}")
				want := slices.Contains([]string{"ref", "branch", "basehead", "tag", "path", "dir", "environment_name"}, name)
				if want {
					seen[name] = true
				}
				sample := sampleSegments(endpoint.Template)
				sample[i] = "feature/topic"
				got, ok := MatchSegments(endpoint.Method, sample)
				if (ok && got.Template == endpoint.Template) != want {
					t.Errorf("%s: slash for %s matched %q, want own template: %t", endpoint.Template, part, got.Template, want)
				}
				if i == len(template)-1 && route.tail != (want && name != "environment_name") {
					t.Errorf("%s: incorrect tail recognition", endpoint.Template)
				}
			}
		}
	}
	if len(seen) != 7 {
		t.Fatalf("pinned table uses %v; want all seven slash-holding parameters", seen)
	}
}
