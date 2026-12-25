package workspace

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAGitRefusalReaderWritesAReceiptForEachGitHub429InGitsOwnWords(t *testing.T) {
	t.Parallel()
	const (
		widgets  = "https://github.com/acme/widgets.git/"
		refsRead = "fatal: unable to access '" + widgets + "': The requested URL returned error: 429"
		packRead = "error: RPC failed; HTTP 429 curl 22 The requested URL returned error: 429"
		retried  = "warning: rate limited, waiting 1 seconds before retry"
		gaveUp   = "error: rate limited by '" + widgets + "', please try again in 1 seconds"
	)
	mark := GitCredentialMark("101", "", "github.com", "/acme/gadgets.git")
	receipt := func(repository, installation, credential string) string {
		line, _ := json.Marshal(gitRefusalReceipt{Msg: "github_quota_refusal", Source: "git", Installation: installation, Credential: credential,
			Resource: "git", Status: 429, Class: "git_transport", Owner: "acme", Repository: repository, Role: "tester", Issue: "ABC-1"})
		return string(line)
	}
	for _, tc := range []struct {
		name           string
		argv           []string
		unmarked       string
		lines          []string
		want, wantSeen []string
	}{
		{name: "git 2.47's refused read of the refs, no credential asked for", unmarked: "anonymous", lines: []string{refsRead},
			want: []string{receipt("widgets", "", "anonymous")}, wantSeen: []string{refsRead}},
		{name: "a refused pack after a credential mark names the mark's request and installation", lines: []string{mark, packRead},
			want: []string{receipt("gadgets", "101", "")}, wantSeen: []string{packRead}},
		{name: "git 2.54's two refusals, one retried, one given up on", lines: []string{mark, retried, gaveUp},
			want: []string{receipt("gadgets", "101", ""), receipt("widgets", "101", "")}, wantSeen: []string{retried, gaveUp}},
		{name: "a refusal by a host that is not GitHub", lines: []string{strings.Replace(refsRead, "github.com", "git-cache.example.test", 1)},
			wantSeen: []string{strings.Replace(refsRead, "github.com", "git-cache.example.test", 1)}},
		{name: "a mark for a host that is not GitHub", lines: []string{GitCredentialMark("", "cache", "git-cache.example.test", "/acme/widgets.git"), packRead},
			wantSeen: []string{packRead}},
		{name: "a refusal that names no URL, before any mark, names the URL git was given", argv: []string{"fetch", "https://github.com/acme/tools.git"},
			lines: []string{packRead}, want: []string{receipt("tools", "", "unknown")}, wantSeen: []string{packRead}},
		{name: "the provisioning token's mark names no path, so the URL git was given does", argv: []string{"fetch", "--", "https://github.com/acme/tools.git"},
			lines: []string{GitCredentialMark("", ProvisioningCredential, "github.com", ""), packRead},
			want:  []string{receipt("tools", "", "provisioning")}, wantSeen: []string{packRead}},
		{name: "a refusal of a remote no word names", argv: []string{"fetch", "origin"}, lines: []string{packRead},
			want:     []string{`{"issue":"ABC-1","msg":"legion_gh_quota_gap","role":"tester","source":"git","unnamed":1,"why":"a 429 from a remote git named none"}`},
			wantSeen: []string{packRead}},
		{name: "a 403 and git's other words", lines: []string{"fatal: unable to access '" + widgets + "': The requested URL returned error: 403", "remote: Counting objects"},
			wantSeen: []string{"fatal: unable to access '" + widgets + "': The requested URL returned error: 403", "remote: Counting objects"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var written, seen []string
			reader := &GitRefusalReader{Argv: tc.argv, Role: "tester", Issue: "ABC-1", Unmarked: tc.unmarked,
				Write: func(line []byte) bool { written = append(written, string(line)); return true }}
			for _, line := range tc.lines {
				if reader.Line([]byte(line)) {
					seen = append(seen, line)
				}
			}
			reader.Finish()
			var got []string
			for _, line := range written {
				var fields map[string]any
				if !strings.HasSuffix(line, "\n") || json.Unmarshal([]byte(line), &fields) != nil {
					t.Fatalf("the reader wrote %q, no JSON line", line)
				}
				if at, ok := fields["observed_timestamp_seconds"].(float64); ok {
					if since := time.Since(time.Unix(int64(at), 0)); since < -time.Second || since > time.Minute {
						t.Errorf("receipt %q is not stamped with the time git was refused", line)
					}
				}
				got = append(got, withoutStamp(t, line))
			}
			var want []string
			for _, line := range tc.want {
				want = append(want, withoutStamp(t, line))
			}
			if !slices.Equal(got, want) {
				t.Errorf("the reader wrote\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if !slices.Equal(seen, tc.wantSeen) {
				t.Errorf("the reader passed on %q, want %q: a credential mark is no line of git's", seen, tc.wantSeen)
			}
		})
	}
}

// withoutStamp is line, a JSON object, with its fields in one order and no time of its own.
func withoutStamp(t *testing.T, line string) string {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(line), &fields); err != nil {
		t.Fatalf("%q is no JSON object: %v", line, err)
	}
	delete(fields, "observed_timestamp_seconds")
	canonical, _ := json.Marshal(fields)
	return string(canonical)
}

func TestAGitRefusalReaderCountsTheReceiptsItCouldNotWrite(t *testing.T) {
	t.Parallel()
	var written []string
	full := true
	reader := &GitRefusalReader{Argv: []string{"fetch", "https://github.com/acme/widgets.git"},
		Write: func(line []byte) bool {
			if full {
				return false
			}
			written = append(written, string(line))
			return true
		}}
	for range 2 {
		reader.Line([]byte("error: RPC failed; HTTP 429 curl 22 The requested URL returned error: 429"))
	}
	full = false
	reader.Finish()
	if want := []string{`{"msg":"legion_gh_quota_gap","source":"git","unwritten":2}` + "\n"}; !slices.Equal(written, want) {
		t.Fatalf("after two receipts it could not write, the reader wrote %q, want %q", written, want)
	}
}
