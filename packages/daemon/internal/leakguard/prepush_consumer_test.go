package leakguard_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

const prepushConsumerRoot = "../../../.."

var consumerTools struct {
	sync.Once
	reader string
}

func prepushConsumerTools(t *testing.T) string {
	t.Helper()
	consumerTools.Do(func() {
		var reader string
		if os.Getenv("TEST_SRCDIR") != "" {
			reader = testcheckout.Runfile("tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache")
		} else {
			dir := filepath.Join(leakguard.PrepushHarnessDir, "consumer-tools")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			reader = filepath.Join(dir, "bazel-cache")
			command := exec.Command("go", "build", "-p", "2", "-o", reader, "./bazelci/cmd/bazel-cache")
			command.Dir = testcheckout.In(t, filepath.Join(prepushConsumerRoot, "tools"))
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("build the real native verdict reader: %v\n%s", err, out)
			}
		}
		if info, err := os.Stat(reader); err != nil || info.Mode()&0o111 == 0 {
			t.Fatal("the push part holds no executable native verdict reader")
		}
		consumerTools.reader = reader
	})
	if consumerTools.reader == "" {
		t.Fatal("the native verdict reader was not built; the first requesting test says why")
	}
	return consumerTools.reader
}

type consumerRig struct {
	*prepushRig
	files   map[string]string
	base    string
	reader  string
	fixture string
}

func newConsumerRig(t *testing.T, kit *prepushKit) *consumerRig {
	t.Helper()
	r := newPrepushRig(t, kit)
	fixture := filepath.Join(r.root, "consumer-fixture")
	if err := os.Mkdir(fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	generator, err := filepath.Abs(filepath.Join(prepushConsumerRoot, "bazel/prepush.test.sh"))
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("bash", generator, "--fixture", fixture, "push")
	command.Dir, command.Env = fixture, r.setup.Env
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate shared consumer process fixture: %v\n%s", err, out)
	}
	c := &consumerRig{prepushRig: r, files: map[string]string{}, reader: prepushConsumerTools(t), fixture: fixture}
	if err := filepath.WalkDir(fixture, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(fixture, path)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err == nil {
			c.files[filepath.ToSlash(name)] = string(body)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.base = r.commit(t, r.q, c.tree(nil), "main 3: consumer fixture", r.main[2])
	tip := r.commit(t, r.q, c.tree(map[string]string{"tip.txt": "main moved on\n"}), "main 4: moved tip", c.base)
	r.git(t, r.q, "update-ref", "refs/heads/main", tip)
	return c
}

func (c *consumerRig) tree(files map[string]string) map[string]string {
	tree := maps.Clone(c.files)
	maps.Copy(tree, files)
	return tree
}

func (c *consumerRig) pushConsumer(t *testing.T, repo string, push prepushPush) prepushResult {
	t.Helper()
	goCommand, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	push.system = filepath.Dir(goCommand) + ":/usr/bin:/bin"
	environment := []string{
		"PROBE_NATIVE=" + c.reader,
		"PROBE_LOG=" + filepath.Join(c.root, "bazel.jsonl"), "PROBE_AFFECTED=" + filepath.Join(c.root, "affected.log"),
		"PROBE_CONTEXT=" + filepath.Join(c.fixture, "runtime-context.json"), "PROBE_INTERRUPT=" + filepath.Join(c.root, "interrupted"),
		"PREPUSH_CACHE=" + filepath.Join(c.root, "cache"),
	}
	push.env = append(environment, push.env...)
	push.record = true
	res := c.push(t, repo, push)
	for _, program := range res.programs {
		switch filepath.Base(program.argv[0]) {
		case "docker", "dockerd", "postgres", "postmaster", "pg_ctl", "initdb":
			t.Errorf("push started a container or PostgreSQL process: %q", program.argv)
		}
	}
	return res
}

type consumerRun struct {
	commit, label string
}

func (c *consumerRig) checkConsumerRuns(t *testing.T, repo string, res prepushResult, expected ...consumerRun) {
	t.Helper()
	commits := make([]string, len(expected))
	for i, run := range expected {
		commits[i] = run.commit
	}
	added := []string{"PREPUSH_GIT_COMMAND", "PREPUSH_RM_COMMAND", "PYTHONDONTWRITEBYTECODE", "LEGION_BASE_SHA",
		"CI_COMPARISON_KIND", "CI_TOOLS_MANIFEST", "BAZEL", "BAZEL_DIFF", "BAZELISK_HOME", "BAZELISK_VERIFY_SHA256",
		"PREPUSH_BAZEL", "PREPUSH_BAZEL_RC", "PREPUSH_OUTPUT_BASE", "RUNNER_TEMP", "CI_LEG_CONTEXT",
		"CI_LOCAL_RUN_ID", "CI_LOCAL_HEAD_SHA", "CI_LOCAL_OUTPUT_BASE", "CI_LOCAL_LEG_DIR", "CI_LOCAL_VERDICT_READER",
		"LEGION_RUN_FUZZ_ITERS", "LEGION_KEPT_PROPERTY_RUNS", "GOCACHE", "GOMODCACHE", "GOROOT", "LC_CTYPE"}
	for i, run := range c.checkWorktrees(t, repo, res, commits) {
		commit := commits[i]
		if run.pwd != run.source || run.env["CI_LOCAL_HEAD_SHA"] != commit || run.env["LEGION_BASE_SHA"] != c.mergeBase(t, repo, commit) || run.env["LEGION_BASE_SHA"] == c.holds(t, c.q, "main") {
			t.Errorf("consumer did not check immutable H against its merge base: %+v", run)
		}
		parent := run.env["PREPUSH_SCRATCH_PARENT"]
		if filepath.Base(parent) != commit || filepath.Base(filepath.Dir(parent)) != "scratch" || run.env["PREPUSH_FAILURE_MARKER"] != filepath.Join(parent, "native-failures") {
			t.Errorf("consumer did not retain the push's owned control paths: %+v", run.env)
		}
		scratch := filepath.Dir(filepath.Dir(run.source))
		if run.env["TMPDIR"] != filepath.Join(scratch, "tmp") || run.env["CI_LOCAL_RUN_ID"] != filepath.Base(scratch) ||
			run.env["CI_LEG_CONTEXT"] != "local" || run.env["CI_LOCAL_VERDICT_READER"] != filepath.Join(scratch, "helpers/bazel-cache") {
			t.Errorf("consumer did not retain its owned local execution context: %+v", run.env)
		}
		if requested, err := os.ReadFile(filepath.Join(run.dir, "requested")); err != nil || string(requested) != expected[i].label+"\n" {
			t.Errorf("consumer requested %q (%v), want %s alone", requested, err, expected[i].label)
		}
		for _, name := range []string{"PREPUSH_DIR", "PREPUSH_EVIDENCE_DIR", "HEAD", "BASE", "CI", "GITHUB_EVENT_NAME", "GITHUB_ACTIONS", "LEGION_RUNNER_TOOLS", "LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS"} {
			if _, found := run.env[name]; found {
				t.Errorf("check inherited %s", name)
			}
		}
		for i, pair := range c.pairs {
			if run.env["GIT_CONFIG_KEY_"+strconv.Itoa(i)] != pair[0] || run.env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] != pair[1] {
				t.Error("consumer changed the runtime's Git settings")
			}
		}
		for name, value := range run.env {
			pushed, carried := res.env[name]
			if carried && name != "PATH" && name != "TMPDIR" && value != pushed {
				t.Errorf("consumer changed %s=%q, pushed %q", name, value, pushed)
			} else if !carried && !slices.Contains(prepushAdded, name) && !slices.Contains(added, name) {
				t.Errorf("check received unexpected %s=%q", name, value)
			}
		}
	}
}

func consumerFailed(t *testing.T, res prepushResult) {
	t.Helper()
	if !strings.Contains(res.out, "prepush: //checks:quality: FAIL;") {
		t.Fatalf("push did not name the actual consumer's failed quality check:\n%s", res.out)
	}
}

func TestPushStepRunsTheHeadsConsumer(t *testing.T) {
	kit := harnessKit(t)
	prepushConsumerTools(t)
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *consumerRig, prepushClient)
	}{
		{"case-a a commit that holds FAIL", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			fail := c.commit(t, repo, c.tree(map[string]string{"FAIL": "x\n"}), "failing commit", c.base)
			c.branch(t, repo, "a", fail)
			before := c.refs(t, c.q)
			res := c.pushConsumer(t, repo, prepushPush{args: client.push("a")})
			c.refusedAt(t, res, c.q, before, fail)
			consumerFailed(t, res)
			c.checkConsumerRuns(t, repo, res, consumerRun{fail, "//checks:quality"})
		}},
		{"case-b a clean pushed commit differs from the dirty checkout", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			c.jj(t, repo, "new", "-r", "main@origin")
			clean := c.commit(t, repo, c.tree(nil), "clean commit", c.base)
			c.branch(t, repo, "b", clean)
			if c.git(t, repo, "rev-parse", "HEAD") == clean {
				t.Fatal("pushed and checkout heads must differ")
			}
			if err := os.WriteFile(filepath.Join(repo, "source.txt"), []byte("dirty index\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			c.git(t, repo, "add", "source.txt")
			for name, body := range map[string]string{"source.txt": "dirty worktree\n", "FAIL": "uncommitted\n"} {
				if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			writeExecutable(t, filepath.Join(repo, "bazel/prepush.sh"), []byte("#!/bin/sh\necho uncommitted-consumer-ran >&2\nexit 1\n"))
			others := filepath.Join(c.root, "unrelated")
			other := filepath.Join(others, "kept")
			if err := os.Mkdir(others, 0o700); err != nil {
				t.Fatal(err)
			}
			c.git(t, repo, "worktree", "add", "--detach", other, c.base)
			if err := os.WriteFile(filepath.Join(other, "source.txt"), []byte("unrelated dirty worktree\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			index, diff := c.git(t, repo, "write-tree"), c.git(t, repo, "diff", "--binary", "HEAD")
			var diagnostic *prepushCallerDiagnostic
			if client == jjClient && *prepushCallerDiagnosticEnabled {
				diagnostic = c.callerDiagnostic(t, repo)
			}
			args := client.push("b")
			if client == jjClient {
				// jj's own snapshot is not part of the consumer's caller-preservation contract.
				args = append([]string{"jj", "--ignore-working-copy"}, args[1:]...)
			}
			res := c.pushConsumer(t, repo, prepushPush{args: args, others: others, diagnostic: diagnostic})
			c.landed(t, res, c.q, "b", clean)
			saysLine(t, res, "prepush "+clean+": pass", "prepush: PASS")
			c.checkConsumerRuns(t, repo, res, consumerRun{clean, "//checks:quality"})
			if strings.Contains(res.out, "uncommitted-consumer-ran") {
				t.Error("checkout consumer ran")
			}
			afterIndex := c.git(t, repo, "write-tree")
			afterDiff := c.git(t, repo, "diff", "--binary", "HEAD")
			indexUnchanged, diffUnchanged := afterIndex == index, afterDiff == diff
			if diagnostic != nil {
				diagnostic.comparisons(t, index, afterIndex, diff, afterDiff)
			}
			if !indexUnchanged || !diffUnchanged {
				t.Errorf("consumer changed the caller's index or tracked worktree: index unchanged=%t, tracked diff unchanged=%t; index before=%s after=%s; tracked diff before=%q after=%q", indexUnchanged, diffUnchanged, index, afterIndex, diff, afterDiff)
			}
			if got, err := os.ReadFile(filepath.Join(repo, "FAIL")); err != nil || string(got) != "uncommitted\n" {
				t.Errorf("consumer changed the caller's untracked FAIL: %q (%v)", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(other, "source.txt")); err != nil || string(got) != "unrelated dirty worktree\n" || c.git(t, other, "rev-parse", "HEAD") != c.base {
				t.Errorf("consumer changed the unrelated worktree: %q (%v)", got, err)
			}
		}},
		{"case-c two refs FAIL first", func(t *testing.T, c *consumerRig, client prepushClient) {
			consumerTwoRefs(t, c, client, true)
		}},
		{"case-d two refs FAIL second", func(t *testing.T, c *consumerRig, client prepushClient) {
			consumerTwoRefs(t, c, client, false)
		}},
		{"case-e two refs at one clean commit", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			clean := c.commit(t, repo, c.tree(nil), "clean commit", c.base)
			c.branch(t, repo, "e1", clean)
			c.branch(t, repo, "e2", clean)
			res := c.pushConsumer(t, repo, prepushPush{args: client.push("e1", "e2")})
			c.landed(t, res, c.q, "e1", clean, "e2", clean)
			c.checkConsumerRuns(t, repo, res, consumerRun{clean, "//checks:quality"})
		}},
		{"case-f-g deletions retain exact update lines", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			landed := c.commit(t, repo, c.tree(map[string]string{"landed": "x\n"}), "landed", c.base)
			clean := c.commit(t, repo, c.tree(map[string]string{"clean": "x\n"}), "clean", c.base)
			c.branch(t, repo, "f-gone", landed)
			c.branch(t, repo, "g-gone", landed)
			c.land(t, repo, "f-gone", "g-gone")
			c.branch(t, repo, "g-new", clean)
			client.deleteBookmark(t, c.prepushRig, repo, "f-gone")
			res := c.pushConsumer(t, repo, prepushPush{args: client.push(":f-gone")})
			c.landed(t, res, c.q, "f-gone", "")
			if len(res.runs) != 0 || res.sentinel || res.lines != client.line("f-gone", prepushZero, landed) {
				t.Error("deletion alone ran a check or changed update lines")
			}
			client.deleteBookmark(t, c.prepushRig, repo, "g-gone")
			res = c.pushConsumer(t, repo, prepushPush{args: client.push(":g-gone", "g-new")})
			c.landed(t, res, c.q, "g-gone", "", "g-new", clean)
			c.checkConsumerRuns(t, repo, res, consumerRun{clean, "//checks:quality"})
			if res.lines != client.line("g-gone", prepushZero, landed)+client.line("g-new", clean, prepushZero) {
				t.Error("mixed deletion changed leak-check update lines")
			}
		}},
		{"case-h leak refusal precedes consumer execution", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			first := c.commit(t, repo, c.tree(nil), "clean commit", c.base)
			second := c.commit(t, repo, c.tree(map[string]string{"notes.txt": "the box answers at " + leakguardtest.RulesHost + "\n"}), "private name", first)
			c.branch(t, repo, "h1", first)
			c.branch(t, repo, "h2", second)
			before := c.refs(t, c.q)
			var results []prepushResult
			for _, trusted := range []bool{true, false} {
				if !trusted {
					kit.setTrusted(t, false, c.qURL)
					defer kit.setTrusted(t, true, c.qURL)
				}
				res := c.pushConsumer(t, repo, prepushPush{args: client.push("h1", "h2")})
				if res.code == 0 || c.refs(t, c.q) != before {
					t.Error("private-name leak reached the destination")
				}
				saysLine(t, res, "LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it")
				if !strings.Contains(res.out, leakguardtest.RulesHostClass+`: matched "`+leakguardtest.RulesHost+`"`) {
					t.Error("leak refusal did not name the fixture rule")
				}
				noStep(t, res)
				if res.sentinel || res.lines != client.line("h1", first, prepushZero)+client.line("h2", second, prepushZero) {
					t.Error("leak refusal ran a check or changed update-line bytes")
				}
				results = append(results, res)
			}
			samePrograms(t, results[0].programs, results[1].programs)
		}},
		{"case-i commit predates workspace and consumer", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			old := c.commit(t, repo, map[string]string{"README": "before Bazel\n"}, "old commit", c.main[1])
			c.branch(t, repo, "i", old)
			res := c.pushConsumer(t, repo, prepushPush{args: client.push("i")})
			c.landed(t, res, c.q, "i", old)
			saysLine(t, res, "prepush "+old+": incomplete, the commit holds no bazel/prepush.sh")
			if len(res.runs) != 0 || res.sentinel || strings.Contains(res.out, ": FAIL") {
				t.Error("absent consumer became failure or ran a check")
			}
		}},
		{"case-j missing remote-tracking default ref", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, false)
			fail := c.commit(t, repo, c.tree(map[string]string{"FAIL": "x\n"}), "failing commit", c.base)
			c.branch(t, repo, "j", fail)
			res := c.pushConsumer(t, repo, prepushPush{args: client.push("j")})
			c.landed(t, res, c.q, "j", fail)
			saysLine(t, res, "prepush: no remote-tracking ref of the destination's default branch here, not checked")
			if len(res.runs) != 0 || res.sentinel {
				t.Error("missing ref ran consumer checks")
			}
		}},
		{"case-k failed dependency preparation is incomplete", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			commit := c.commit(t, repo, c.tree(map[string]string{"FAIL": "x\n", "PREPFAIL": "x\n"}), "preparation fails", c.base)
			c.branch(t, repo, "k", commit)
			res := c.pushConsumer(t, repo, prepushPush{args: client.push("k")})
			c.landed(t, res, c.q, "k", commit)
			saysLine(t, res, "prepush "+commit+": incomplete")
			if !strings.Contains(res.out, "setup_bazel_install exited 7") || len(res.runs) != 0 || res.sentinel || strings.Contains(res.out, ": FAIL") {
				t.Error("preparation failure lost its reason, became failure or ran checks")
			}
		}},
		{"case-n caller Git context and evidence noise", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			clean := c.commit(t, repo, c.tree(nil), "clean commit", c.base)
			c.branch(t, repo, "n", clean)
			objects := filepath.Join(c.root, "empty-objects")
			if err := os.Mkdir(objects, 0o700); err != nil {
				t.Fatal(err)
			}
			gitDir := filepath.Join(repo, ".git")
			exported := map[string]string{"GIT_DIR": gitDir, "GIT_WORK_TREE": repo, "GIT_INDEX_FILE": filepath.Join(gitDir, "index"),
				"GIT_OBJECT_DIRECTORY": filepath.Join(gitDir, "objects"), "GIT_ALTERNATE_OBJECT_DIRECTORIES": objects,
				"GIT_COMMON_DIR": gitDir, "GIT_PREFIX": repo, "GIT_CONFIG_PARAMETERS": "'user.name'='caller'"}
			env := []string{"PREPUSH_EVIDENCE_DIR=" + filepath.Join(c.root, "caller-evidence")}
			for _, name := range prepushGitContext {
				env = append(env, name+"="+exported[name])
			}
			res := c.pushConsumer(t, repo, prepushPush{args: client.push("n"), env: env})
			c.landed(t, res, c.q, "n", clean)
			c.checkConsumerRuns(t, repo, res, consumerRun{clean, "//checks:quality"})
			if _, err := os.Stat(filepath.Join(c.root, "caller-evidence")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("caller evidence was used: %v", err)
			}
		}},
		{"untrusted and missing fixed lists start no consumer", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			fail := c.commit(t, repo, c.tree(map[string]string{"FAIL": "x\n"}), "failing commit", c.base)
			c.branch(t, repo, "untrusted", fail)
			kit.setTrusted(t, false, c.qURL)
			defer kit.setTrusted(t, true, c.qURL)
			res := c.pushConsumer(t, repo, prepushPush{args: client.push("untrusted"), env: []string{"LEGION_PREPUSH_REPOSITORIES=" + c.qURL}})
			c.landed(t, res, c.q, "untrusted", fail)
			noStep(t, res)
			if res.sentinel || res.lines != client.line("untrusted", fail, prepushZero) {
				t.Error("untrusted destination ran a check or changed update-line bytes")
			}
			c.unpush(t, repo, c.q, "origin", map[string]string{"untrusted": fail})
			without := c.pushConsumer(t, repo, prepushPush{args: client.push("untrusted"), kit: steplessKit(t), env: []string{"LEGION_PREPUSH_REPOSITORIES=" + c.qURL}})
			c.landed(t, without, c.q, "untrusted", fail)
			noStep(t, without)
			if without.sentinel || without.lines != res.lines {
				t.Error("missing fixed list ran a check or changed update-line bytes")
			}
			samePrograms(t, atKit(res.programs, kit.dir), atKit(without.programs, steplessKit(t).dir))
		}},
		{"known failure survives later incomplete work", func(t *testing.T, c *consumerRig, client prepushClient) {
			consumerInterrupted(t, c, client, "fail-then-incomplete", false)
		}},
		{"known failure survives native cancellation", func(t *testing.T, c *consumerRig, client prepushClient) {
			consumerInterrupted(t, c, client, "interrupted-fail", true)
		}},
		{"known failure survives later cancellation", func(t *testing.T, c *consumerRig, client prepushClient) {
			consumerInterrupted(t, c, client, "fail-then-interrupted", true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachClient(t, func(t *testing.T, client prepushClient) { tc.run(t, newConsumerRig(t, kit), client) })
		})
	}
}

func TestPushStepRecoversTheHeadsNativeFailureAfterAHardStop(t *testing.T) {
	kit := harnessKit(t)
	prepushConsumerTools(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		c := newConsumerRig(t, kit)
		repo := c.repo(t, "repo", c.qURL, true)
		commit := c.commit(t, repo, c.tree(map[string]string{"MODE": "hard-stop-native-fail"}), "native failure before a hard stop", c.base)
		c.branch(t, repo, "hard-stop", commit)
		before := c.refs(t, c.q)
		ready := filepath.Join(c.root, "hard-stop.json")
		standIn := standInBin(t, filepath.Join(c.root, "stand-in"), map[string]func(string) string{"timeout": prepushTimeoutStandIn(kit.bound)})
		record := ""
		res := c.pushConsumer(t, repo, prepushPush{
			args: client.push("hard-stop"), path: []string{standIn},
			env: []string{"PROBE_HARD_STOP=" + ready, prepushHarnessTimeoutAfter + "=scratch/" + commit + "/recorded"},
			during: func(t *testing.T, run *prepushRunning) {
				var held struct {
					Runner, Consumer, Launcher, Follower int
					Group                                string
				}
				if !run.waitFor(func() bool {
					body, err := os.ReadFile(ready)
					return err == nil && json.Unmarshal(body, &held) == nil
				}) {
					t.Error("the real native follower never recorded the held producer's failure")
					return
				}
				scratch := filepath.Dir(filepath.Dir(held.Group))
				parent := filepath.Dir(scratch)
				if !strings.HasPrefix(scratch, filepath.Join(run.dir, "tmp")+string(os.PathSeparator)) ||
					filepath.Base(parent) != commit || held.Group != filepath.Join(scratch, "groups", "1") {
					t.Errorf("the held native group is outside this push's commit scratch: %q", held.Group)
					return
				}
				defer func() {
					if err := os.WriteFile(filepath.Join(parent, "recorded"), []byte("held\n"), 0o600); err != nil {
						t.Error(err)
					}
				}()
				for _, pid := range []int{held.Runner, held.Consumer, held.Launcher, held.Follower} {
					environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
					if pid <= 1 || err != nil || !slices.Contains(strings.Split(string(environ), "\x00"), prepushPushMark+"="+run.dir) {
						t.Errorf("hard-stop pid %d is not a live process of this push: %v", pid, err)
						return
					}
				}
				record = filepath.Join(held.Group, "native-failures")
				if body, err := os.ReadFile(record); err != nil || !strings.Contains(string(body), "//checks:quality") {
					t.Errorf("the real follower left no selected native failure: %q (%v)", body, err)
					return
				}
				// Stop both recovery owners before either can turn the live record into an exit verdict.
				if err := syscall.Kill(held.Launcher, syscall.SIGSTOP); err != nil {
					t.Error(err)
					return
				}
				if !run.waitFor(func() bool {
					stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(held.Launcher), "stat"))
					fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
					return err == nil && len(fields) > 0 && (fields[0] == "T" || fields[0] == "t")
				}) {
					t.Error("the consumer launcher did not stop before the hard kill")
					return
				}
				for _, stop := range []struct {
					pid    int
					signal syscall.Signal
				}{{held.Consumer, syscall.SIGKILL}, {held.Follower, syscall.SIGKILL}, {held.Runner, syscall.SIGTERM}} {
					if err := syscall.Kill(stop.pid, stop.signal); err != nil {
						t.Error(err)
						return
					}
				}
				if !run.waitFor(func() bool {
					stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(held.Runner), "stat"))
					fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
					return errors.Is(err, os.ErrNotExist) || err == nil && len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X")
				}) {
					t.Error("the native owner did not finish its producer cleanup")
					return
				}
				if info, err := os.Stat(filepath.Join(held.Group, "ordinary", "verdict.json")); err != nil || info.Size() != 0 {
					t.Errorf("a completed native verdict could mask failure recovery: %v", err)
				}
				for _, path := range []string{filepath.Join(parent, "native-failures"), filepath.Join(scratch, "aggregation-complete")} {
					if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("aggregation could mask the hard-stop recovery path at %s: %v", path, err)
					}
				}
			},
		})
		c.refusedFor(t, res, c.q, before, commit)
		saysLine(t, res, "prepush: the check ended with status 3 before its verdicts, not checked")
		verdicts(t, res, "prepush "+commit+": FAIL, its native failure record "+record+" is not empty")
		c.checkConsumerRuns(t, repo, res, consumerRun{commit, "//checks:quality"})
		endedWithin(t, res)
	})
}

func consumerTwoRefs(t *testing.T, c *consumerRig, client prepushClient, failFirst bool) {
	t.Helper()
	repo := c.repo(t, "repo", c.qURL, true)
	fail := c.commit(t, repo, c.tree(map[string]string{"FAIL": "x\n"}), "failing commit", c.base)
	clean := c.commit(t, repo, c.tree(map[string]string{"clean": "x\n"}), "clean commit", c.base)
	first, second := clean, fail
	if failFirst {
		first, second = fail, clean
	}
	c.branch(t, repo, "p1", first)
	c.branch(t, repo, "p2", second)
	before := c.refs(t, c.q)
	res := c.pushConsumer(t, repo, prepushPush{args: client.push("p1", "p2")})
	c.refusedAt(t, res, c.q, before, fail)
	consumerFailed(t, res)
	saysLine(t, res, "prepush "+clean+": pass")
	c.checkConsumerRuns(t, repo, res, consumerRun{first, "//checks:quality"}, consumerRun{second, "//checks:quality"})
}

func consumerInterrupted(t *testing.T, c *consumerRig, client prepushClient, mode string, interrupted bool) {
	t.Helper()
	repo := c.repo(t, "repo", c.qURL, true)
	commit := c.commit(t, repo, c.tree(map[string]string{"MODE": mode}), "native failure with incomplete work", c.base)
	c.branch(t, repo, "known-failure", commit)
	before := c.refs(t, c.q)
	res := c.pushConsumer(t, repo, prepushPush{args: client.push("known-failure")})
	c.refusedAt(t, res, c.q, before, commit)
	saysLine(t, res, "prepush: FAIL")
	c.checkConsumerRuns(t, repo, res, consumerRun{commit, "//checks:quality"}, consumerRun{commit, "//later:quality"})
	if interrupted {
		if got, err := os.ReadFile(filepath.Join(c.root, "interrupted")); err != nil || string(got) != "producer stopped" {
			t.Errorf("native producer did not observe cancellation: %q (%v)", got, err)
		}
	} else {
		consumerFailed(t, res)
		if !strings.Contains(res.out, "ordinary execution ended incomplete (exit 3)") {
			t.Error("later missing terminal outcome was not incomplete")
		}
	}
}
