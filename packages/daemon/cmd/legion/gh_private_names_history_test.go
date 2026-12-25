package main

import (
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegionGhChecksPrivateNamesBeforeWritingHistory(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	const (
		legion = "cybermonklabs/legion"
		sha    = "0123456789abcdef0123456789abcdef01234567"
	)
	for _, tc := range []struct {
		name, method, endpoint string
		stdin                  string
		fields                 []string
		repo                   string
		allowFixture           bool
	}{
		{
			name: "pull merge title", method: "PUT", endpoint: "pulls/42/merge",
			fields: []string{"-f", "commit_title=Add {name}"},
		},
		{
			name: "contents encoded path", method: "PUT", endpoint: "contents/docs/{encoded-path}.md",
			fields: []string{"-f", "message=Add a file", "-f", "content=cHVibGlj"},
		},
		{
			name: "contents base64 from JSON stdin", method: "PUT", endpoint: "contents/docs/example.md",
			stdin: `{"message":"Add a file","content":"{base64}"}` + "\n",
		},
		{
			name: "contents base64 from field", method: "PUT", endpoint: "contents/docs/example.md",
			fields: []string{"-f", "message=Add a file", "-F", "content={base64}"},
		},
		{
			name: "contents base64 with encoded separators", method: "PUT", endpoint: "contents/docs%2F..%2F..%2Fexample.md",
			fields: []string{"-f", "message=Add a file", "-f", "content={base64}"},
		},
		{
			name: "contents commit message", method: "PUT", endpoint: "contents/docs/example.md",
			fields: []string{"-f", "message=Add {name}", "-f", "content=cHVibGlj"},
		},
		{
			name: "contents deletion message", method: "DELETE", endpoint: "contents/docs/example.md",
			fields: []string{"-f", "message=Remove {name}", "-f", "sha=" + sha},
		},
		{
			name: "contents deletion path", method: "DELETE", endpoint: "contents/docs/{encoded-path}.md",
			fields: []string{"-f", "message=Remove a file", "-f", "sha=" + sha},
		},
		{
			name: "blob base64", method: "POST", endpoint: "git/blobs",
			fields: []string{"-f", "content={base64}", "-f", "encoding=base64"},
		},
		{
			name: "blob UTF-8", method: "POST", endpoint: "git/blobs",
			fields: []string{"-f", "content={name}", "-f", "encoding=utf-8"},
		},
		{
			name: "blob UTF-8 that looks like base64", method: "POST", endpoint: "git/blobs",
			fields: []string{"-f", "content={base64}", "-f", "encoding=utf-8"}, allowFixture: true,
		},
		{
			name: "tree path", method: "POST", endpoint: "git/trees",
			stdin: `{"tree":[{"path":"docs/{name}.md","mode":"100644","type":"blob","sha":"` + sha + `"}]}`,
		},
		{
			name: "tree inline content", method: "POST", endpoint: "git/trees",
			stdin: `{"tree":[{"path":"docs/example.md","mode":"100644","type":"blob","content":"Text {name}"}]}`,
		},
		{
			name: "commit message", method: "POST", endpoint: "git/commits",
			fields: []string{"-f", "message=Add {name}", "-f", "tree=" + sha},
		},
		{
			name: "merge commit message", method: "POST", endpoint: "merges",
			fields: []string{"-f", "base=main", "-f", "head=feature", "-f", "commit_message=Merge {name}"},
		},
		{
			name: "tag name", method: "POST", endpoint: "git/tags",
			fields: []string{"-f", "tag=v1-{name}", "-f", "message=Release v1", "-f", "object=" + sha, "-f", "type=commit"},
		},
		{
			name: "tag message", method: "POST", endpoint: "git/tags",
			fields: []string{"-f", "tag=v1", "-f", "message=Release {name}", "-f", "object=" + sha, "-f", "type=commit"},
		},
		{
			name: "create ref", method: "POST", endpoint: "git/refs",
			fields: []string{"-f", "ref=refs/heads/{name}", "-f", "sha=" + sha},
		},
		{
			name: "update ref unchanged", method: "PATCH", endpoint: "git/refs/heads/{name}",
			fields: []string{"-f", "sha=" + sha, "-F", "force=false"}, allowFixture: true,
		},
		{
			name: "other repository unchanged", method: "POST", endpoint: "git/commits",
			fields: []string{"-f", "message=Add {name}", "-f", "tree=" + sha}, repo: "cybermonklabs/other", allowFixture: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := tc.repo
			if repo == "" {
				repo = legion
			}
			for _, fixture := range []string{fakePrivateName, "public-example"} {
				encodedPath := fmt.Sprintf("%%%02X%s", fixture[0], fixture[1:])
				base64Content := base64.StdEncoding.EncodeToString([]byte(fixture))
				fill := strings.NewReplacer("{name}", fixture, "{encoded-path}", encodedPath, "{base64}", base64Content)
				args := []string{"api", "repos/" + repo + "/" + fill.Replace(tc.endpoint), "-X", tc.method}
				stdin := fill.Replace(tc.stdin)
				if tc.stdin != "" {
					args = append(args, "--input", "-")
				}
				for _, field := range tc.fields {
					args = append(args, fill.Replace(field))
				}
				code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, stdin, args...)
				if fixture == fakePrivateName && !tc.allowFixture {
					if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") {
						t.Errorf("planted write: exit %d, sent %q, stderr %q; want a refusal before gh runs", code, sent, stderr)
					}
					if strings.Contains(stderr, fixture) || strings.Contains(stderr, encodedPath) || strings.Contains(stderr, base64Content) {
						t.Errorf("the refusal echoed the matched text: %q", stderr)
					}
				} else if want := strings.Join(args, " ") + "\n" + stdin; code != 0 || sent != want || stderr != "" {
					t.Errorf("allowed write: exit %d, sent %q, stderr %q; want exit 0 and %q", code, sent, stderr, want)
				}
			}
		})
	}
}

const privateHistoryUnread = "cannot read the history content for the Legion private-name scan (redacted). Give each parameter once. Use a JSON object with --input. Use standard base64 for encoded content"

func TestLegionGhRefusesDuplicateRESTHistoryKeys(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	body := `{"message":"Add contents","content":"` + base64.StdEncoding.EncodeToString([]byte(fakePrivateName)) +
		`","content":"Y2xlYW4="}`
	args := []string{"api", "repos/cybermonklabs/legion/contents/docs/example.md", "-X", "PUT", "--input", "-"}
	code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, body, args...)
	privateNamesUnchecked(t, code, sent, stderr, strings.Join(args, " ")+"\n"+body, privateHistoryUnread)
}

func TestLegionGhChecksPrivateNamesBeforeReverting(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	base := []string{"pr", "revert", "42", "-R", "cybermonklabs/legion", "--draft"}
	body := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "body.md"), fakePrivateName+"\n")
	for _, flags := range [][]string{
		{"--title", fakePrivateName, "--body", "Clean body"},
		{"--title", "Clean title", "--body", fakePrivateName},
		{"--title", "Clean title", "--body-file", body},
	} {
		args := append(append([]string(nil), base...), flags...)
		code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "", args...)
		if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") || strings.Contains(stderr, fakePrivateName) {
			t.Errorf("planted revert: exit %d, sent %q, stderr %q; want a redacted refusal", code, sent, stderr)
		}
	}
	code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "", base...)
	if code != 2 || sent != "" || !strings.Contains(stderr, "Supply --title") {
		t.Errorf("generated revert text: exit %d, sent %q, stderr %q; want a refusal naming the explicit text options", code, sent, stderr)
	}
	args := append(base, "--title", "Clean title", "--body", "Clean body")
	code, sent, stderr = run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "", args...)
	if want := strings.Join(args, " ") + "\n"; code != 0 || sent != want || stderr != "" {
		t.Errorf("clean revert: exit %d, sent %q, stderr %q; want exit 0 and %q", code, sent, stderr, want)
	}
}

func TestLegionGhChecksGraphQLCommitText(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	const ref = "REF_kwDOExampleNode"
	const mutation = `"query":"mutation Write($input:CreateCommitOnBranchInput!){createCommitOnBranch(input:$input){commit{oid}}}"`
	const fields = `"branch":{"id":"` + ref + `"},"expectedHeadOid":"0123456789abcdef0123456789abcdef01234567"`
	for _, tc := range []struct {
		name, input string
		wantRefusal bool
	}{
		{"headline", `"message":{"headline":"{name}"},"fileChanges":{"deletions":[{"path":"old.md"}]}`, true},
		{"body", `"message":{"headline":"Example","body":"{name}"},"fileChanges":{"deletions":[{"path":"old.md"}]}`, true},
		{"addition path", `"message":{"headline":"Example"},"fileChanges":{"additions":[{"path":"{name}.md","contents":"Y2xlYW4="}]}`, true},
		{"addition contents", `"message":{"headline":"Example"},"fileChanges":{"additions":[{"path":"example.md","contents":"{base64}"}]}`, true},
		{"deletion path", `"message":{"headline":"Example"},"fileChanges":{"deletions":[{"path":"{name}.md"}]}`, true},
		{"clean addition", `"message":{"headline":"Example"},"fileChanges":{"additions":[{"path":"example.md","contents":"Y2xlYW4="}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			replacements := strings.NewReplacer("{name}", fakePrivateName, "{base64}", base64.StdEncoding.EncodeToString([]byte(fakePrivateName)))
			input := `{` + mutation + `,"variables":{"input":{` + fields + `,` + replacements.Replace(tc.input) + `}}}`
			record := filepath.Join(t.TempDir(), "lookup")
			env := map[string]string{
				"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_NODE_RECORD": record,
				"GH_STANDIN_NODE_RESPONSE": `{"data":{"nodes":[{"__typename":"Ref","repository":{"nameWithOwner":"cybermonklabs/legion"}}]}}`,
			}
			file := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "commit.json"), input)
			code, sent, stderr := run(t, env, "", "api", "graphql", "--input", file)
			lookup := readRecord(t, record)
			if tc.wantRefusal {
				assertPrivateNamesStdinCalls(t, record, 1)
				if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") || strings.Contains(stderr, fakePrivateName) {
					t.Errorf("exit %d, sent %q, stderr %q; want a redacted refusal before the mutation", code, sent, stderr)
				}
				if strings.Count(lookup, ref) != 1 || strings.Contains(lookup, "createCommitOnBranch") {
					t.Errorf("lookup %q; want one read for the ref alone", lookup)
				}
			} else {
				assertPrivateNamesStdinCalls(t, record, 0)
				if code != 0 || sent != "api graphql --input /dev/fd/3\n" || stderr != "" || lookup != "" {
					t.Errorf("clean mutation: exit %d, sent %q, stderr %q, lookup %q", code, sent, stderr, lookup)
				}
			}
		})
	}
}

func TestLegionGhChecksGraphQLCommitAdditionsFromFields(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	const expected = "0123456789abcdef0123456789abcdef01234567"
	const query = `mutation($input:CreateCommitOnBranchInput!){createCommitOnBranch(input:$input){commit{oid}}}`
	for _, tc := range []struct {
		name, additions, content, diagnostic string
	}{
		{"planted in second addition", "[]", fakePrivateName, "private-name rules match"},
		{"unsupported array form", "[][]", fakePrivateName, privateHistoryUnread},
		{"clean additions", "[]", "Public text", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			additions := "input[fileChanges][additions]" + tc.additions
			args := []string{"api", "graphql", "-f", "query=" + query,
				"-f", "input[branch][repositoryNameWithOwner]=cybermonklabs/legion",
				"-f", "input[branch][branchName]=main",
				"-f", "input[expectedHeadOid]=" + expected,
				"-f", "input[message][headline]=Example",
				"-f", additions + "[path]=clean.md", "-f", additions + "[contents]=Y2xlYW4=",
				"-f", additions + "[path]=second.md", "-f", additions + "[contents]=" + base64.StdEncoding.EncodeToString([]byte(tc.content)),
			}
			code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "", args...)
			switch tc.diagnostic {
			case "":
				if code != 0 || sent == "" || stderr != "" {
					t.Errorf("exit %d, sent %q, stderr %q; want the clean write forwarded", code, sent, stderr)
				}
			case privateHistoryUnread:
				privateNamesUnchecked(t, code, sent, stderr, strings.Join(args, " ")+"\n", privateHistoryUnread)
			default:
				if code != 2 || sent != "" || !strings.Contains(stderr, tc.diagnostic) || strings.Contains(stderr, fakePrivateName) {
					t.Errorf("exit %d, sent %q, stderr %q; want a redacted refusal containing %q", code, sent, stderr, tc.diagnostic)
				}
			}
		})
	}
}

func TestLegionGhChecksEveryGraphQLCommitDestination(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	const commentID = "I_kwDOExampleNode"
	const query = `mutation Write($input:CreateCommitOnBranchInput!,$subject:ID!){addComment(input:{subjectId:$subject,body:"Clean comment"}){clientMutationId} createCommitOnBranch(input:$input){commit{oid}}}`
	for _, tc := range []struct {
		name, requested, canonical string
		wantRefusal, wantRead      bool
	}{
		{"Legion", "cybermonklabs/legion", "cybermonklabs/legion", true, false},
		{"former name", "sjawhar/legion", "cybermonklabs/legion", true, false},
		{"redirect to Legion", "cybermonklabs/old-example", "cybermonklabs/legion", true, true},
		{"unresolved named repository", "cybermonklabs/old-example", "", true, true},
		{"both outside Legion", "cybermonklabs/other", "cybermonklabs/other", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := `{"query":"` + strings.ReplaceAll(query, `"`, `\"`) + `","variables":{"subject":"` + commentID +
				`","input":{"branch":{"repositoryNameWithOwner":"` + tc.requested + `","branchName":"main"},` +
				`"expectedHeadOid":"0123456789abcdef0123456789abcdef01234567","message":{"headline":"Commit"},` +
				`"fileChanges":{"additions":[{"path":"example.md","contents":"` +
				base64.StdEncoding.EncodeToString([]byte(fakePrivateName)) + `"}]}}}}`
			file := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "mutation.json"), payload)
			lookup := filepath.Join(t.TempDir(), "lookup")
			env := map[string]string{
				"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_NODE_RECORD": lookup,
				"GH_STANDIN_NODE_RESPONSE": `{"data":{"nodes":[{"__typename":"Issue","repository":{"nameWithOwner":"cybermonklabs/other"}}],` +
					`"repo0":{"nameWithOwner":"` + tc.canonical + `"}}}`,
			}
			code, sent, stderr := run(t, env, "", "api", "graphql", "--input", file)
			if tc.wantRefusal {
				if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") || strings.Contains(stderr, fakePrivateName) {
					t.Errorf("exit %d, sent %q, stderr %q; want a redacted refusal", code, sent, stderr)
				}
			} else if code != 0 || sent != "api graphql --input /dev/fd/3\n" || stderr != "" {
				t.Errorf("exit %d, sent %q, stderr %q; want the entirely external mutation to pass", code, sent, stderr)
			}
			read := readRecord(t, lookup)
			if tc.wantRead {
				assertPrivateNamesStdinCalls(t, lookup, 1)
				if strings.Count(read, commentID) != 1 || strings.Count(read, "query PrivateNamesRepositories") != 1 ||
					!strings.Contains(read, `repo0: repository(owner:`) || !strings.Contains(read, `"owner0":"cybermonklabs"`) ||
					strings.Contains(read, fakePrivateName) {
					t.Errorf("lookup %q; want one read for both destinations, with no submitted text", read)
				}
			} else {
				assertPrivateNamesStdinCalls(t, lookup, 0)
			}
		})
	}
}
