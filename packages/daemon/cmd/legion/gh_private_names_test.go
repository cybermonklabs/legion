package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const fakePrivateName = "zebracorn-fixture"

const ghPrivateNamesTestRules = `[[rules]]
id = "test-private-name"
regex = '''(?i)zebracorn[-]fixture'''
`

func TestLegionGhChecksPrivateNamesBeforeWriting(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "override.toml"), ghPrivateNamesTestRules)
	for _, tc := range []struct {
		name, stdin string
		args        []string
	}{
		{"pr body", "", []string{"pr", "create", "-R", "cybermonklabs/legion", "--title", "Title", "--body", "Text {fixture}"}},
		{"pr title", "", []string{"pr", "create", "-R", "cybermonklabs/legion", "--title=Title {fixture}", "--body", "Body"}},
		{"pr edit file", "", []string{"pr", "edit", "42", "-R", "cybermonklabs/legion", "--body-file", "{file}"}},
		{"pr comment URL", "", []string{"pr", "comment", "https://github.com/SJAWHAR/Legion/pull/42", "--body", "Text {fixture}"}},
		{"pr review stdin", "Text {fixture}\n", []string{"pr", "review", "42", "-R", "cybermonklabs/legion", "--comment", "-F", "-"}},
		{"issue title", "", []string{"issue", "create", "-R", "cybermonklabs/legion", "--title", "Title {fixture}", "--body", "Body"}},
		{"issue edit file", "", []string{"issue", "edit", "42", "-R", "cybermonklabs/legion", "--body-file={file}"}},
		{"issue comment stdin", "Text {fixture}\n", []string{"issue", "comment", "42", "-R", "cybermonklabs/legion", "--body-file", "-"}},
		{"pr close comment", "", []string{"pr", "close", "42", "-R", "cybermonklabs/legion", "--comment", "Text {fixture}"}},
		{"pr reopen comment", "", []string{"pr", "reopen", "42", "-R", "cybermonklabs/legion", "--comment", "Text {fixture}"}},
		{"issue close comment", "", []string{"issue", "close", "42", "-R", "cybermonklabs/legion", "--comment", "Text {fixture}"}},
		{"issue reopen comment", "", []string{"issue", "reopen", "42", "-R", "cybermonklabs/legion", "--comment", "Text {fixture}"}},
		{"pr merge subject", "", []string{"pr", "merge", "42", "-R", "cybermonklabs/legion", "--squash", "--subject", "Text {fixture}"}},
		{"pr merge body", "", []string{"pr", "merge", "42", "-R", "cybermonklabs/legion", "--squash", "--body", "Text {fixture}"}},
		{"pr merge file", "", []string{"pr", "merge", "42", "-R", "cybermonklabs/legion", "--squash", "--body-file", "{file}"}},
		{"api merge", "", []string{"api", "repos/cybermonklabs/legion/pulls/42/merge", "--method", "PUT", "-f", "commit_message=Text {fixture}"}},
		{"api review update", "", []string{"api", "repos/cybermonklabs/legion/pulls/42/reviews/17", "--method", "PUT", "-f", "body=Text {fixture}"}},
		{"api raw field", "", []string{"api", "repos/cybermonklabs/legion/issues/42/comments", "-f", "body=Text {fixture}"}},
		{"api implicit POST update", "", []string{"api", "repos/cybermonklabs/legion/issues/42", "-f", "body=Text {fixture}"}},
		{"api issue number suffix", "", []string{"api", "repos/cybermonklabs/legion/issues/42x", "-X", "PATCH", "-f", "body=Text {fixture}"}},
		{"api issue encoded sign", "", []string{"api", "repos/cybermonklabs/legion/issues/%2B42", "-X", "PATCH", "-f", "body=Text {fixture}"}},
		{"api merge number suffix", "", []string{"api", "repos/cybermonklabs/legion/pulls/42.json/merge", "-X", "PUT", "-f", "commit_message=Text {fixture}"}},
		{"api issue ID with encoded separator", "", []string{"api", "repos/cybermonklabs/legion/issues/42%2Fx", "-X", "PATCH", "-f", "body=Text {fixture}"}},
		{"api issue ID with trailing encoded separator", "", []string{"api", "repos/cybermonklabs/legion/issues/42%2F", "-X", "PATCH", "-f", "body=Text {fixture}"}},
		{"api issue comment ID with encoded separator", "", []string{"api", "repos/cybermonklabs/legion/issues/42%2Fx/comments", "-f", "body=Text {fixture}"}},
		{"api merge ID with encoded separator", "", []string{"api", "repos/cybermonklabs/legion/pulls/42%2Fx/merge", "-X", "PUT", "-f", "commit_message=Text {fixture}"}},
		{"api merge ID with encoded dot segments", "", []string{"api", "repos/cybermonklabs/legion/pulls/42%2F..%2F..%2Fx/merge", "-X", "PUT", "-f", "commit_message=Text {fixture}"}},
		{"api composite repository placeholder", "", []string{"api", "repos/{owner}/leg{repo}/issues", "-f", "title=Title {fixture}"}},
		{"api typed field file", "", []string{"api", "repos/sjawhar/legion/pulls/42", "-X", "PATCH", "-F", "body=@{file}"}},
		{"api typed field stdin", "Text {fixture}\n", []string{"api", "repos/cybermonklabs/legion/pulls/42/reviews", "-F", "body=@-", "-f", "event=COMMENT"}},
		{"api encoded path and inline reply", "", []string{"api", "/repos/cybermonklabs/legion/pull%73/42/comments/17/replies", "-f", "body=Text {fixture}"}},
		{"api decoded JSON", `{"body":"Text {fixture}"}`, []string{"api", "https://api.github.com/repos/cybermonklabs/legion/issues/comments/42", "-X", "PATCH", "--input", "-"}},
		{"api repository placeholders", "", []string{"api", "repos/{owner}/{repo}/pulls", "-f", "title=Title {fixture}", "-f", "body=Body"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, fixture := range []string{fakePrivateName, "public-example"} {
				file := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "body.md"), "Text "+fixture+"\n")
				replacement := fixture
				if tc.name == "api decoded JSON" && fixture == fakePrivateName {
					replacement = `zebracorn\u002dfixture`
				}
				fill := strings.NewReplacer("{fixture}", replacement, "{file}", file)
				args := make([]string, len(tc.args))
				for i, arg := range tc.args {
					args[i] = fill.Replace(arg)
				}
				stdin := fill.Replace(tc.stdin)
				repo := "cybermonklabs/legion"
				if tc.name == "api composite repository placeholder" {
					repo = "cybermonklabs/ion"
				}
				code, sent, stderr := run(t, map[string]string{
					"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_REPO": repo,
				}, stdin, args...)
				if fixture == fakePrivateName {
					if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") {
						t.Errorf("planted write: exit %d, sent %q, stderr %q; want a refusal before gh runs", code, sent, stderr)
					}
					if strings.Contains(stderr, fixture) || strings.Contains(stderr, replacement) {
						t.Errorf("the refusal echoed the matched text: %q", stderr)
					}
				} else {
					wanted := strings.ReplaceAll(strings.Join(args, " "), file, "/dev/fd/3") + "\n" + stdin
					if code != 0 || sent != wanted || stderr != "" {
						t.Errorf("clean write: exit %d, sent %q, stderr %q; want exit 0 and %q", code, sent, stderr, wanted)
					}
				}
			}
		})
	}
}

func TestLegionGhScansTheValueOfAnAttachedTitle(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), `[[rules]]
id = "test-whole-title"
regex = '''^zebracorn[-]fixture$'''
`)
	for _, arg := range [][]string{{"--title", fakePrivateName}, {"--title=" + fakePrivateName}} {
		args := append([]string{"pr", "create", "-R", "cybermonklabs/legion", "--body", "Clean body"}, arg...)
		code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "", args...)
		if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") {
			t.Errorf("%v: exit %d, sent %q, stderr %q; want a refusal on the title alone", arg, code, sent, stderr)
		}
	}
}

func TestLegionGhScansAFileAsEachInputNamedByTheCall(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	body := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "body.json"), `{"body":"zebracorn\u002dfixture"}`)
	code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "",
		"api", "repos/cybermonklabs/legion/pulls/42", "-X", "PATCH", "-F", "extra=@"+body, "--input", body)
	if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") {
		t.Errorf("exit %d, sent %q, stderr %q; want a refusal on the decoded body", code, sent, stderr)
	}
}

func TestLegionGhHandsGhTheBodyFileBytesItScanned(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	body := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "body.md"), "Clean body\n")
	code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_REPLACE_BODY": body}, "",
		"pr", "create", "-R", "cybermonklabs/legion", "--title=Title", "-dF="+body)
	if code != 0 || sent != "Clean body\n" || stderr != "" {
		t.Errorf("exit %d, sent %q, stderr %q; want the bytes the guard scanned", code, sent, stderr)
	}
	if got, err := os.ReadFile(body); err != nil || string(got) != fakePrivateName+"\n" {
		t.Errorf("the stand-in did not replace the original body: %q, %v", got, err)
	}
}

func TestLegionGhRefusesUnseenPrivateNamesInput(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	for _, flag := range []string{"--fill", "--fill-first", "--fill-verbose"} {
		code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "",
			"pr", "create", "-R", "cybermonklabs/legion", "--title", "Clean title", flag)
		if code != 2 || sent != "" || !strings.Contains(stderr, "Supply --title and --body or --body-file") {
			t.Errorf("%s: exit %d, sent %q, stderr %q; want a refusal before gh generates the body", flag, code, sent, stderr)
		}
	}
}

func TestLegionGhRequiresPrivateNamesRulesForProtectedWrites(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	for _, tc := range []struct{ name, contents, reason string }{
		{"missing", "", "is missing"},
		{"invalid TOML", "[[rules\n", "is invalid"},
		{"invalid expression", "[[rules]]\nid = 'bad'\nregex = '" + fakePrivateName + "['\n", "is invalid"},
		{"no rules", "rules = []\n", "is invalid"},
		{"cannot be read", "", "cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "rules.toml")
			if tc.name == "cannot be read" {
				// A directory fails the byte read even when the test runs as root.
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if tc.contents != "" {
				writeGhPrivateNamesTestFile(t, path, tc.contents)
			}
			args := []string{"pr", "comment", "42", "-R", "cybermonklabs/legion", "--body", "Clean body"}
			code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": path}, "", args...)
			if code != 2 || sent != "" || !strings.Contains(stderr, path+" "+tc.reason) || !strings.Contains(stderr, "Install a valid gitleaks rules file") {
				t.Errorf("exit %d, sent %q, stderr %q; want a refusal naming %q, %q and how to fix it", code, sent, stderr, path, tc.reason)
			}
			if strings.Contains(stderr, fakePrivateName) {
				t.Errorf("the refusal echoed the contents of the rule file: %q", stderr)
			}
		})
	}
}

func TestLegionGhFindsDefaultPrivateNamesRules(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	home := t.TempDir()
	config := t.TempDir()
	for _, tc := range []struct {
		name, base string
		env        map[string]string
	}{
		{"XDG config", config, map[string]string{"XDG_CONFIG_HOME": config, "HOME": t.TempDir()}},
		{"home", filepath.Join(home, ".config"), map[string]string{"HOME": home}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			writeGhPrivateNamesTestFile(t, filepath.Join(tc.base, "gitleaks", "private-names.toml"), ghPrivateNamesTestRules)
			code, sent, stderr := run(t, tc.env, "", "pr", "comment", "42", "-R", "cybermonklabs/legion", "--body", fakePrivateName)
			if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") {
				t.Errorf("exit %d, sent %q, stderr %q; want the default rules to refuse the write", code, sent, stderr)
			}
		})
	}
}

func TestLegionGhLeavesOtherCallsUnchangedByPrivateNamesRules(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	missing := filepath.Join(t.TempDir(), "missing.toml")
	for _, args := range [][]string{
		{"pr", "comment", "42", "-R", "cybermonklabs/other", "--body", fakePrivateName},
		{"api", "repos/cybermonklabs/legion/issues/42", "-X", "GET"},
		{"api", "repos/cybermonklabs/legion/labels", "-f", "name=" + fakePrivateName},
		{"pr", "close", "42", "-R", "cybermonklabs/legion"},
		{"issue", "reopen", "42", "-R", "cybermonklabs/legion"},
		{"pr", "merge", "42", "-R", "cybermonklabs/legion", "--squash"},
	} {
		code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": missing}, "", args...)
		if want := strings.Join(args, " ") + "\n"; code != 0 || sent != want || stderr != "" {
			t.Errorf("%v: exit %d, sent %q, stderr %q; want exit 0 and %q", args, code, sent, stderr, want)
		}
	}
}

func TestLegionGhChecksABranchPlaceholderThatSelectsLegion(t *testing.T) {
	t.Parallel()
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	for _, tc := range []struct {
		name, branch, forwarded string
		tag                     bool
	}{
		{"Legion branch", "legion", "", false},
		{"Legion branch and same-named tag", "legion", "", true},
		{"other branch", "other", "other", true},
		{"braces are literal after expansion", "{branch}", "%7Bbranch%7D", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			git := fixturegit.Isolated(t, t.TempDir())
			git.Run(dir, fixturegit.InitWorkTree("", tc.branch)...)
			if tc.tag {
				git.Run(dir, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "fixture")
				git.Run(dir, "git", "tag", tc.branch)
			}
			run := privateNamesGh(t, dir)
			args := []string{"api", "repos/cybermonklabs/{branch}/issues/42/comments", "-f", "body=" + fakePrivateName}
			code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "", args...)
			if tc.branch == "legion" {
				if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") {
					t.Errorf("exit %d, sent %q, stderr %q; want a refusal before gh runs", code, sent, stderr)
				}
			} else if want := strings.ReplaceAll(strings.Join(args, " "), "{branch}", tc.forwarded) + "\n"; code != 0 || sent != want || stderr != "" {
				t.Errorf("exit %d, sent %q, stderr %q; want exit 0 and %q", code, sent, stderr, want)
			}
		})
	}
}

func TestLegionGhRefusesUnscannedTypedRESTField(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fixturegit.Isolated(t, t.TempDir()).Run(dir, fixturegit.InitWorkTree("", fakePrivateName)...)
	run := privateNamesGh(t, dir)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	const endpoint = "repos/cybermonklabs/legion/pulls/42"
	code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "", "api", endpoint, "-F", "body={branch}")
	if code != 2 || sent != "" || !strings.Contains(stderr, "--raw-field") {
		t.Errorf("typed field: exit %d, sent %q, stderr %q; want an actionable refusal before gh expands the branch name", code, sent, stderr)
	}
	code, sent, stderr = run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "", "api", endpoint, "-f", "body={branch}")
	if want := "api " + endpoint + " -f body={branch}\n"; code != 0 || sent != want || stderr != "" {
		t.Errorf("literal field: exit %d, sent %q, stderr %q; want exit 0 and %q", code, sent, stderr, want)
	}
}

func TestLegionGhResolvesGraphQLPrivateNameFindingsBeforeWriting(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	const nodeID = "R_kgDOExampleNode"
	for _, tc := range []struct {
		name, response, text string
		refused, lookup      bool
	}{
		{"protected", `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"cybermonklabs/legion"}]}}`, fakePrivateName, true, true},
		{"former name", `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"sjawhar/legion"}]}}`, fakePrivateName, true, true},
		{"other repository", `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"cybermonklabs/other"}]}}`, fakePrivateName, false, true},
		{"unresolved", `{"data":{"nodes":[null]}}`, fakePrivateName, true, true},
		{"clean", "", "Public text", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := filepath.Join(t.TempDir(), "lookup")
			env := map[string]string{
				"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_NODE_RESPONSE": tc.response, "GH_STANDIN_NODE_RECORD": record,
			}
			args := []string{"api", "graphql", "-f", `query=mutation($id:ID!,$body:String!){createIssue(input:{repositoryId:$id,title:"Title",body:$body}){issue{id}}}`, "-f", "id=" + nodeID, "-f", "body=" + tc.text}
			code, sent, stderr := run(t, env, "", args...)
			if tc.refused {
				if code != 2 || sent != "" || strings.Contains(stderr, fakePrivateName) || !strings.Contains(stderr, "private-name rules match") {
					t.Errorf("exit %d, sent %q, stderr %q; want a redacted refusal before the mutation", code, sent, stderr)
				}
			} else if want := strings.Join(args, " ") + "\n"; code != 0 || sent != want || stderr != "" {
				t.Errorf("exit %d, sent %q, stderr %q; want exit 0 and %q", code, sent, stderr, want)
			}
			if got := readRecord(t, record); tc.lookup {
				assertPrivateNamesStdinCalls(t, record, 1)
				if strings.Count(got, nodeID) != 1 || strings.Contains(got, tc.text) || strings.Contains(got, "createIssue") {
					t.Errorf("lookup %q; want exactly one lookup for the ID alone", got)
				}
			} else {
				assertPrivateNamesStdinCalls(t, record, 0)
			}
		})
	}
}

func TestLegionGhReadsAPIBooleanAssignmentWithoutInventingAField(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	for _, query := range []string{
		`query { viewer { login } }`,
		`mutation { createIssue(input:{repositoryId:"R_kgDOExampleNode",title:"Public text"}){issue{id}} }`,
	} {
		for _, flags := range [][]string{{}, {"-i=false"}} {
			args := append([]string{"api", "graphql", "-f", "query=" + query}, flags...)
			code, sent, stderr := run(t, map[string]string{"PRIVATE_NAMES_GITLEAKS_CONFIG": rules}, "", args...)
			if want := strings.Join(args, " ") + "\n"; code != 0 || sent != want || stderr != "" {
				t.Errorf("exit %d, sent %q, stderr %q; want exit 0 and %q", code, sent, stderr, want)
			}
		}
	}
}

func TestLegionGhTakesGraphQLDestinationFromSentBody(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	const bodyID, urlID = "R_kgDOExampleBody", "R_kgDOExampleURL"
	for _, tc := range []struct {
		name, endpoint, body, repo string
		flags                      []string
	}{
		{"URL cannot replace default repository", "graphql?id=" + urlID, fakePrivateName, "cybermonklabs/legion", nil},
		{"fields cannot replace default repository or operation", "graphql", fakePrivateName, "sjawhar/legion", []string{"-f", "id=" + urlID, "-f", "operationName=Q"}},
		{"outside body still passes", "graphql?id=" + urlID, fakePrivateName, "cybermonklabs/other", []string{"-f", "operationName=Q"}},
		{"URL text is still scanned", "graphql?note=" + fakePrivateName, "Clean title", "cybermonklabs/legion", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := `{"query":"mutation M($id:ID! = \"` + bodyID + `\"){createIssue(input:{repositoryId:$id,title:\"` + tc.body + `\"}){issue{id}}}"}`
			file := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "input.json"), input)
			record := filepath.Join(t.TempDir(), "lookup")
			env := map[string]string{
				"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_NODE_RECORD": record,
				"GH_STANDIN_NODE_RESPONSE": `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"` + tc.repo + `"}]}}`,
			}
			args := append([]string{"api", tc.endpoint, "--input", file}, tc.flags...)
			code, sent, stderr := run(t, env, "", args...)
			if tc.repo == "cybermonklabs/other" {
				if code != 0 || sent == "" || stderr != "" {
					t.Errorf("exit %d, sent %q, stderr %q; want the outside write forwarded", code, sent, stderr)
				}
			} else if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") || strings.Contains(stderr, fakePrivateName) {
				t.Errorf("exit %d, sent %q, stderr %q; want a redacted refusal before the write", code, sent, stderr)
			}
			if read := readRecord(t, record); strings.Count(read, bodyID) != 1 || strings.Contains(read, urlID) || strings.Contains(read, fakePrivateName) {
				t.Errorf("lookup %q; want exactly the ID from the body", read)
			}
		})
	}
}

func TestLegionGhUsesSuppliedGraphQLIDAfterAttachedBoolean(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	const outside, protected = "I_kgDOOutsideIssue", "I_kgDOLegionIssue"
	query := `mutation($id:ID = "` + outside + `"){addComment(input:{subjectId:$id,body:"` + fakePrivateName + `"}){clientMutationId}}`
	for _, tc := range []struct {
		name, wantID    string
		include, refuse bool
	}{
		{"supplied ID without Boolean", protected, false, true},
		{"supplied ID after Boolean", protected, true, true},
		{"outside ID after Boolean", outside, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := filepath.Join(t.TempDir(), "lookup")
			env := map[string]string{
				"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_NODE_RECORD": record,
				"GH_STANDIN_NODE_RESPONSE":         `{"data":{"nodes":[{"__typename":"Issue","repository":{"nameWithOwner":"cybermonklabs/legion"}}]}}`,
				"GH_STANDIN_OUTSIDE_NODE_ID":       outside,
				"GH_STANDIN_OUTSIDE_NODE_RESPONSE": `{"data":{"nodes":[{"__typename":"Issue","repository":{"nameWithOwner":"cybermonklabs/other"}}]}}`,
			}
			args := []string{"api", "graphql", "-f", "query=" + query}
			if tc.include {
				args = append(args, "-i=t")
			}
			args = append(args, "-F", "id="+tc.wantID)
			code, sent, stderr := run(t, env, "", args...)
			if tc.refuse {
				if code != 2 || sent != "" || !strings.Contains(stderr, "private-name rules match") || strings.Contains(stderr, fakePrivateName) {
					t.Errorf("exit %d, sent %q, stderr %q; want no write and a redacted refusal", code, sent, stderr)
				}
			} else if code != 0 || sent == "" || stderr != "" {
				t.Errorf("outside command: exit %d, sent %q, stderr %q; want the write forwarded", code, sent, stderr)
			}
			var request struct {
				Variables struct{ IDs []string }
			}
			read := readRecord(t, record)
			if strings.Contains(read, fakePrivateName) || json.Unmarshal([]byte(read), &request) != nil ||
				len(request.Variables.IDs) != 1 || request.Variables.IDs[0] != tc.wantID {
				t.Errorf("lookup %q; want only the supplied ID %q", read, tc.wantID)
			}
		})
	}
}

func TestLegionGhScopesTypedGraphQLPlaceholders(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	const issueID = "I_kgDOExampleIssue"
	const query = `mutation($id:ID!,$body:String!){addComment(input:{subjectId:$id,body:$body}){clientMutationId}}`
	for _, tc := range []struct {
		name, repo, flag, value, id string
		refuse, lookup              bool
	}{
		{"outside typed interpolation", "cybermonklabs/other", "-F", "see {owner}", issueID, false, true},
		{"protected typed interpolation", "cybermonklabs/legion", "-F", "see {owner}", issueID, true, true},
		{"literal prefixes are not placeholders", "cybermonklabs/legion", "-F", "see :owners and :repository", issueID, false, false},
		{"raw fields do not interpolate", "cybermonklabs/legion", "-f", "see {owner}", issueID, false, false},
		{"interpolated destination proves nothing", "cybermonklabs/other", "-f", "Clean text", "{owner}", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := filepath.Join(t.TempDir(), "lookup")
			args := []string{"api", "graphql", "-f", "query=" + query, "-F", "id=" + tc.id, tc.flag, "body=" + tc.value}
			env := map[string]string{
				"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_NODE_RECORD": record,
				"GH_STANDIN_NODE_RESPONSE": `{"data":{"nodes":[{"__typename":"Issue","repository":{"nameWithOwner":"` + tc.repo + `"}}]}}`,
			}
			code, sent, stderr := run(t, env, "", args...)
			if tc.refuse {
				if code != 2 || sent != "" || !strings.Contains(stderr, "cannot read the GraphQL request") {
					t.Errorf("exit %d, sent %q, stderr %q; want a refusal before the write", code, sent, stderr)
				}
			} else if want := strings.Join(args, " ") + "\n"; code != 0 || sent != want || stderr != "" {
				t.Errorf("exit %d, sent %q, stderr %q; want exit 0 and %q", code, sent, stderr, want)
			}
			if tc.lookup {
				assertPrivateNamesStdinCalls(t, record, 1)
			} else {
				assertPrivateNamesStdinCalls(t, record, 0)
			}
			read := readRecord(t, record)
			if (read != "") != tc.lookup || (tc.lookup && (strings.Count(read, issueID) != 1 || strings.Contains(read, tc.value))) {
				t.Errorf("lookup %q; want lookup=%t using only the issue ID", read, tc.lookup)
			}
		})
	}
}

func TestLegionGhDoesNotClearAnUnexpandedGraphQLIDList(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	lookup := filepath.Join(t.TempDir(), "lookup")
	env := map[string]string{
		"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_NODE_RECORD": lookup,
		"GH_STANDIN_NODE_RESPONSE": `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"cybermonklabs/other"}]}}`,
	}
	const query = `mutation($input:CreateIssueInput!){createIssue(input:$input){clientMutationId}}`
	code, sent, stderr := run(t, env, "", "api", "graphql", "-f", "query="+query,
		"-f", "input[repositoryId]=R_kgDOExampleOutside", "-f", "input[title]=Clean title", "-F", "input[labelIds][]=LA_kgDO{repo}")
	if code != 2 || sent != "" || !strings.Contains(stderr, "cannot read the GraphQL request") || readRecord(t, lookup) != "" {
		t.Errorf("exit %d, sent %q, stderr %q; want a refusal before lookup or write", code, sent, stderr)
	}
	// This caller used fields, so any stdin GraphQL invocation is an internal lookup attempt.
	assertPrivateNamesStdinCalls(t, lookup, 0)
}

func TestLegionGhHandlesGraphQLRequestShapes(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), `[[rules]]
id = "test-whole-value"
regex = '''^zebracorn[-]fixture$'''
[[rules]]
id = "test-block-literal"
regex = '''^one\\"""two\\$'''
[[rules]]
id = "test-block-whitespace"
regex = '''^(?:indented-fixture\r|alpha(?:\r\n|\n\t)beta)$'''
`)
	const protectedID = "R_kgDOLegion"
	const read = `query { repository(owner:"cybermonklabs",name:"legion"){nameWithOwner} }`
	const intro = `query { repository(owner:"cybermonklabs",name:"legion"){nameWithOwner}`
	const duplicateMutation = `mutation M($id:ID!,$title:String!){createIssue(input:{repositoryId:$id,title:$title}){issue{id}}}`
	const blockMutation = `mutation { createIssue(input:{repositoryId:"` + protectedID +
		`",labelIds:["""example\"""""],title:"""` + "\r\n  indented-fixture\r\n" + `"""}){issue{id}} }`
	const fragmentWithBlock = `fragment F on Repository { issues(labels: ["""a`
	const mutationAfterFragment = `""""""y"]) { totalCount } }
mutation { createIssue(input: {repositoryId: "` + protectedID + `", title: "` + fakePrivateName + `"}) { issue { repository { ...F } } } }
# """]) { totalCount } } query { viewer { login } }`
	const commentMutation = `mutation Write { createIssue(input:{repositoryId:"` + protectedID + `",title:"` + fakePrivateName + `"}){issue{id}} }`
	const duplicateVariables = `,"variables":{"id":"R_kgDOOther","id":"` + protectedID + `","title":"` + fakePrivateName + `"}`
	for _, tc := range []struct {
		name, body, diagnostic string
		lookup                 bool
	}{
		{"duplicate key read", `{"query":false,"query":` + graphQLQueryJSON(t, read) + `}`, "", false},
		{"duplicate keys mutation", `{"query":` + graphQLQueryJSON(t, read) + `,"query":` +
			graphQLQueryJSON(t, duplicateMutation) + duplicateVariables + `}`, "private-name rules match", true},
		{"block string read", `{"query":` + graphQLQueryJSON(t, intro+
			` nodes(ids:["""example\""""I_Fixture"]) @skip(if:true) {id} }`) + `}`, "", false},
		{"backtracked block string read", `{"query":` + graphQLQueryJSON(t,
			`query Read($name:String = """example\"""){ repository(owner:"cybermonklabs",name:$name){nameWithOwner} }`) + `}`, "", false},
		{"block string mutation", `{"query":` + graphQLQueryJSON(t, blockMutation) + `}`, "private-name rules match", true},
		{"six quotes before mutation", `{"query":` + graphQLQueryJSON(t, fragmentWithBlock+mutationAfterFragment) + `}`,
			"private-name rules match", true},
		{"backslash six quotes before mutation", `{"query":` + graphQLQueryJSON(t, fragmentWithBlock+`\`+mutationAfterFragment) + `}`,
			"private-name rules match", true},
		{"unterminated block string mutation", `{"query":` + graphQLQueryJSON(t, `mutation { createIssue(input:{title:"""`+fakePrivateName) +
			`}`, "cannot read the GraphQL request", false},
		{"mutation with an unmatched trailing quote", `{"query":` + graphQLQueryJSON(t,
			`query Read { viewer { login } } mutation Write { createIssue(input:{repositoryId:"R_fixture",title:"Clean text"}){issue{id}} } "`) +
			`,"operationName":"Write"}`, "cannot read the GraphQL request", false},
		{"carriage return in comment before quoted mutation", `{"query":` + graphQLQueryJSON(t,
			"#\r\"\"\"\n"+commentMutation+"\n# \"\"\"") + `}`, "cannot read the GraphQL request", false},
		{"carriage return in comment before mutation", `{"query":` + graphQLQueryJSON(t,
			"#\r"+commentMutation) + `}`, "cannot read the GraphQL request", false},
		{"block value preserves backslashes", `{"query":` + graphQLQueryJSON(t,
			`mutation { createIssue(input:{repositoryId:"`+protectedID+`",title:"""one\"""two\"""}){issue{id}} }`) +
			`}`, "private-name rules match", true},
		{"block value keeps CRLF", `{"query":` + graphQLQueryJSON(t,
			`mutation { createIssue(input:{repositoryId:"`+protectedID+`",title:"""alpha`+"\r\n"+`beta"""}){issue{id}} }`) +
			`}`, "private-name rules match", true},
		{"block value keeps tab indentation", `{"query":` + graphQLQueryJSON(t,
			`mutation { createIssue(input:{repositoryId:"`+protectedID+`",title:"""alpha`+"\n\t"+`beta"""}){issue{id}} }`) +
			`}`, "private-name rules match", true},
		{"comment with ignored text after CR", `{"query":` + graphQLQueryJSON(t, "# comment\r \t,\ufeff\n"+read) + `}`, "", false},
		{"CRLF comment read", `{"query":` + graphQLQueryJSON(t, "# comment\r\n"+read) + `}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "input.json"), tc.body)
			record := filepath.Join(t.TempDir(), "lookup")
			env := map[string]string{
				"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_NODE_RECORD": record,
				"GH_STANDIN_NODE_RESPONSE": `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"cybermonklabs/legion"}]}}`,
			}
			code, sent, stderr := run(t, env, "", "api", "graphql", "--input", file)
			if tc.diagnostic == "" {
				if code != 0 || !strings.HasPrefix(sent, "api graphql --input ") || stderr != "" {
					t.Errorf("read: exit %d, sent %q, stderr %q; want the read forwarded", code, sent, stderr)
				}
			} else if code != 2 || sent != "" || !strings.Contains(stderr, tc.diagnostic) || strings.Contains(stderr, fakePrivateName) {
				t.Errorf("mutation: exit %d, sent %q, stderr %q; want redacted refusal %q", code, sent, stderr, tc.diagnostic)
			}
			got := readRecord(t, record)
			if tc.lookup {
				assertPrivateNamesStdinCalls(t, record, 1)
				var request struct {
					Variables struct{ IDs []string }
				}
				if json.Unmarshal([]byte(got), &request) != nil || len(request.Variables.IDs) != 1 ||
					request.Variables.IDs[0] != protectedID || strings.Contains(got, fakePrivateName) {
					t.Errorf("lookup %q; want only the protected ID %q", got, protectedID)
				}
			} else {
				assertPrivateNamesStdinCalls(t, record, 0)
			}
		})
	}
}

func graphQLQueryJSON(t *testing.T, query string) string {
	t.Helper()
	data, err := json.Marshal(query)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLegionGhDistinguishesLookupFromStdinMutation(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	record := filepath.Join(t.TempDir(), "lookup")
	env := map[string]string{
		"PRIVATE_NAMES_GITLEAKS_CONFIG": rules, "GH_STANDIN_NODE_RECORD": record,
		"GH_STANDIN_NODE_RESPONSE": `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"cybermonklabs/other"}]}}`,
	}
	const id = "R_kgDOOutside"
	const body = `{"query":"query PrivateNamesRepositories($id:ID!){node(id:$id){id}} mutation Write($id:ID!,$title:String!){createIssue(input:{repositoryId:$id,title:$title}){issue{id}}}",` +
		`"operationName":"Write","variables":{"id":"` + id + `","title":"` + fakePrivateName + `"}}` + "\n\n"
	code, sent, stderr := run(t, env, body, "api", "graphql", "--input", "-")
	if code != 0 || sent != "api graphql --input -\n"+body || stderr != "" {
		t.Errorf("exit %d, sent %q, stderr %q; want the original mutation forwarded on stdin", code, sent, stderr)
	}
	if got := readRecord(t, record); strings.Count(got, id) != 1 || strings.Contains(got, fakePrivateName) {
		t.Errorf("lookup %q; want one lookup for the repository ID alone", got)
	}
	assertPrivateNamesStdinCalls(t, record, 2)
}

func TestLegionGhLookupFixtureReadsFormattedJSON(t *testing.T) {
	t.Parallel()
	run := privateNamesGh(t)
	record := filepath.Join(t.TempDir(), "lookup")
	const response = `{"data":{"nodes":[]}}`
	const body = `{
  "query": "query PrivateNamesRepositories($ids:[ID!]!){nodes(ids:$ids){id}}",
  "variables": {"ids":[]}
}
`
	env := map[string]string{
		"PRIVATE_NAMES_GITLEAKS_CONFIG": filepath.Join(t.TempDir(), "absent.toml"),
		"GH_STANDIN_NODE_RECORD":        record,
		"GH_STANDIN_NODE_RESPONSE":      response,
	}
	if code, sent, stderr := run(t, env, body, "api", "graphql", "--input", "-"); code != 0 || sent != response+"\n" || stderr != "" {
		t.Errorf("exit %d, sent %q, stderr %q; want the lookup response", code, sent, stderr)
	}
	if got := readRecord(t, record); got != body {
		t.Errorf("lookup %q; want the original JSON, including whitespace", got)
	}
	assertPrivateNamesStdinCalls(t, record, 1)
}

func TestPrivateNamesRecorderKeepsUnrecognizedStdin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, payload string }{
		{"empty input", ""},
		{"broken JSON", "{\"query\":\n\n"},
		{"incomplete named query", `{"query":"query PrivateNamesRepositories($ids:[ID!]!){nodes(ids:$ids){id}"}` + "\n\n"},
		{"no selected operation", `{"query":"query PrivateNamesRepositories($ids:[ID!]!){nodes(ids:$ids){id}} query Other{viewer{login}}"}` + "\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			record := filepath.Join(dir, "lookup")
			cmd := exec.CommandContext(testwait.Context(t), legionCopy(t), "--test-private-names-graphql-stdin")
			cmd.Env = append(fixtureenv.Isolated(dir), testMainEnv+"=1", "GH_STANDIN_NODE_RECORD="+record)
			code, sent, stderr := runLegionCommand(t, cmd, tc.payload)
			if code != 0 || sent != "api graphql --input -\n"+tc.payload || stderr != "" {
				t.Errorf("exit %d, sent %q, stderr %q; want the exact unrecognized input recorded", code, sent, stderr)
			}
			if got := readRecord(t, record); got != "" {
				t.Errorf("unrecognized request recorded as a lookup: %q", got)
			}
			assertPrivateNamesStdinCalls(t, record, 1)
		})
	}
}

// privateNamesGh keeps destination lookups separate from the forwarded request.
func privateNamesGh(t *testing.T, workingDir ...string) func(*testing.T, map[string]string, string, ...string) (int, string, string) {
	t.Helper()
	root := t.TempDir()
	expires := time.Now().Add(time.Hour)
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{Default: "cybermonklabs", Dirs: map[string]ghconfig.Rendered{
		"cybermonklabs": ghconfig.Render("fixture", "implement", expires),
		"sjawhar":       ghconfig.Render("fixture", "implement", expires),
	}}, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	help, err := filepath.Abs(filepath.Join(ghHelpWalkDir, "2.104.0"))
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	record := `
if [ -n "${GH_STANDIN_REPLACE_BODY:-}" ]; then
  printf '%s\n' '` + fakePrivateName + `' >"$GH_STANDIN_REPLACE_BODY"
  for arg; do
    case "$arg" in -dF=*) exec cat "${arg#-dF=}";; esac
  done
  exit 1
fi
if [ "$*" = 'api graphql --input -' ]; then
  exec ` + shellWord(legionCopy(t)) + ` --test-private-names-graphql-stdin
fi
printf '%s\n' "$*"
cat
`
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+record), 0o700); err != nil {
		t.Fatal(err)
	}
	check := ghCheckAt(t, ghCheckPasses)
	return func(t *testing.T, env map[string]string, stdin string, args ...string) (int, string, string) {
		t.Helper()
		env["LEGION_GH_PATH"] = stub
		env["GH_CONFIG_DIR"] = ghconfig.Dir(root, "cybermonklabs")
		env["LEGION_GH_OWNERS_DIR"] = root
		env["PUBLIC_LEAK_CHECK"] = check
		dir := t.TempDir()
		env["LEAK_CHECK_RECORD"] = filepath.Join(dir, "check")
		if env["GH_STANDIN_NODE_RECORD"] == "" {
			env["GH_STANDIN_NODE_RECORD"] = filepath.Join(dir, "lookup")
		}
		if len(workingDir) != 0 {
			return legionGhIn(t, workingDir[0], env, stdin, args...)
		}
		return legionGhIn(t, t.TempDir(), env, stdin, args...)
	}
}

func privateNamesGraphQLStdin() error {
	record := os.Getenv("GH_STANDIN_NODE_RECORD")
	if record == "" {
		return errors.New("GraphQL stand-in has no recording path")
	}
	// The guard captures a lookup's stdout, so write the attempt before reading the request.
	if err := appendPrivateNamesFixtureRecord(record+".calls", []byte("api graphql --input -\n")); err != nil {
		return err
	}
	payload, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	var request struct {
		Query         string
		OperationName string
		Variables     struct{ IDs []string }
	}
	// A request that escapes the guard must be observable even if the guard cannot parse it.
	if json.Unmarshal(payload, &request) != nil || !isPrivateNamesLookup(request.Query, request.OperationName) {
		_, err := fmt.Fprintf(os.Stdout, "api graphql --input -\n%s", payload)
		return err
	}
	if err := appendPrivateNamesFixtureRecord(record, payload); err != nil {
		return err
	}
	response := os.Getenv("GH_STANDIN_NODE_RESPONSE")
	if id := os.Getenv("GH_STANDIN_OUTSIDE_NODE_ID"); id != "" && slices.Contains(request.Variables.IDs, id) {
		response = os.Getenv("GH_STANDIN_OUTSIDE_NODE_RESPONSE")
	}
	_, err = fmt.Fprintln(os.Stdout, response)
	return err
}

func appendPrivateNamesFixtureRecord(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Close())
}

func assertPrivateNamesStdinCalls(t *testing.T, record string, want int) {
	t.Helper()
	if got := readRecord(t, record+".calls"); got != strings.Repeat("api graphql --input -\n", want) {
		t.Errorf("GraphQL stdin invocations: %q; want %d", got, want)
	}
}

// isPrivateNamesLookup recognizes only the fixture's named, single query. The generated lookup
// passes all values as variables, so its document needs no string literals or comments.
func isPrivateNamesLookup(query, operationName string) bool {
	const name = "PrivateNamesRepositories"
	if operationName != "" && operationName != name {
		return false
	}
	query = strings.TrimSpace(query)
	header, selection, ok := strings.Cut(query, "{")
	if !ok || !strings.HasPrefix(header, "query "+name+"(") ||
		!strings.HasSuffix(strings.TrimSpace(header), ")") || strings.ContainsAny(query, `"#`) {
		return false
	}
	depth := 1
	for i := range len(selection) {
		switch selection[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i+1 == len(selection)
			}
		}
	}
	return false
}

func writeGhPrivateNamesTestFile(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
