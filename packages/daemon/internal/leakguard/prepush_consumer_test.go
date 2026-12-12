package leakguard_test

import (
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
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// These cases use the current split push rig, its real git/jj wrappers and hook, and each
// pushed H's real consumer/planner/list/run/follower. The boundary's one fixture generator
// supplies only Bazel/bootstrap/bazel-diff and host identities, never a replacement planner.
// The rig's no-key/empty default trust and all leak/update-line decisions remain unchanged.
const prepushConsumerRoot = "../../../.."

var consumerTools struct {
	sync.Once
	paths map[string]string
}

func prepushConsumerTools(t *testing.T) map[string]string {
	t.Helper()
	consumerTools.Do(func() {
		paths := map[string]string{}
		if os.Getenv("TEST_SRCDIR") != "" {
			for _, name := range []string{"bazel-cache", "bazel-shards"} {
				paths[name] = testcheckout.Runfile("tools/bazelci/cmd/" + name + "/" + name + "_/" + name)
				if info, err := os.Stat(paths[name]); err != nil || info.Mode()&0o111 == 0 {
					t.Fatalf("the push part's data holds no %s executable", name)
				}
			}
		} else {
			dir := filepath.Join(leakguard.PrepushHarnessDir, "consumer-tools")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			command := exec.Command("go", "build", "-p", "2", "-o", dir, "./bazelci/cmd/bazel-cache", "./bazelci/cmd/bazel-shards")
			command.Dir = testcheckout.In(t, filepath.Join(prepushConsumerRoot, "tools"))
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("build the real configured helpers: %v\n%s", err, out)
			}
			for _, name := range []string{"bazel-cache", "bazel-shards"} {
				paths[name] = filepath.Join(dir, name)
			}
		}
		consumerTools.paths = paths
	})
	if consumerTools.paths == nil {
		t.Fatal("the configured helpers were not built; the first requesting test says why")
	}
	return consumerTools.paths
}

type consumerRig struct {
	*prepushRig
	files map[string]string
	base  string
	tools map[string]string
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
	c := &consumerRig{prepushRig: r, files: map[string]string{}, tools: prepushConsumerTools(t)}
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

func (c *consumerRig) pushConsumer(t *testing.T, repo string, args []string, extra ...string) prepushResult {
	t.Helper()
	environment := []string{
		"PROBE_SHARDS=" + c.tools["bazel-shards"], "PROBE_NATIVE=" + c.tools["bazel-cache"],
		"PROBE_LOG=" + filepath.Join(c.root, "bazel.jsonl"), "PROBE_AFFECTED=" + filepath.Join(c.root, "affected.log"),
		"PREPUSH_CACHE=" + filepath.Join(c.root, "cache"), "PROBE_RUNNER_TEMP=" + filepath.Join(c.root, "cache/runner-temp"),
	}
	return c.push(t, repo, prepushPush{args: args, env: append(environment, extra...)})
}

func (c *consumerRig) checkConsumerRuns(t *testing.T, repo string, res prepushResult, commits ...string) {
	t.Helper()
	added := []string{"PREPUSH_GIT_COMMAND", "PREPUSH_RM_COMMAND", "PYTHONDONTWRITEBYTECODE", "HEAD", "BASE", "CI_BASE_SHA",
		"NO_BASE_REASON", "CI_COMPARISON_KIND", "CI_TOOLS_MANIFEST", "BAZEL", "BAZEL_DIFF", "BAZELISK_HOME", "BAZELISK_VERIFY_SHA256",
		"PREPUSH_BAZEL", "PREPUSH_BAZEL_RC", "PREPUSH_OUTPUT_BASE", "LEGION_TEST_RUNTIME_ID", "LEGION_RUNNER_TOOLS",
		"LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS", "REGISTRY_MODE", "REGISTRY_HEAD_SHA", "CONFIGURED_GROUP",
		"PRECEDENCE", "FORWARDED", "LC_CTYPE", "JOB", "UNIT", "LEG", "LIST_ONLY", "CHANGES", "WORKFLOW_FILE"}
	for i, run := range c.checkWorktrees(t, repo, res, commits) {
		commit := commits[i]
		if run.pwd != run.source || run.env["HEAD"] != commit || run.env["BASE"] != c.mergeBase(t, repo, commit) || run.env["BASE"] == c.holds(t, c.q, "main") {
			t.Errorf("consumer did not check immutable H against its merge base: %+v", run)
		}
		parent := run.env["PREPUSH_SCRATCH_PARENT"]
		if filepath.Base(parent) != commit || filepath.Base(filepath.Dir(parent)) != "scratch" || run.env["PREPUSH_FAILURE_MARKER"] != filepath.Join(parent, "native-failures") {
			t.Errorf("consumer did not retain the push's owned control paths: %+v", run.env)
		}
		if want := filepath.Join(parent, filepath.Base(filepath.Dir(filepath.Dir(run.source))), "tmp"); run.env["TMPDIR"] != want {
			t.Errorf("TMPDIR=%q, want owned %q", run.env["TMPDIR"], want)
		}
		if requested, err := os.ReadFile(filepath.Join(run.dir, "requested")); err != nil || string(requested) != "//checks:quality\n" {
			t.Errorf("consumer requested %q (%v), want the configured quality target alone", requested, err)
		}
		for _, name := range []string{"PREPUSH_DIR", "PREPUSH_EVIDENCE_DIR"} {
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
	// The kit's ordinary fixture trust route is unchanged; no deployment trust/key is installed.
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
			res := c.pushConsumer(t, repo, client.push("a"))
			c.refusedAt(t, res, c.q, before, fail)
			consumerFailed(t, res)
			c.checkConsumerRuns(t, repo, res, fail)
		}},
		{"case-b a clean pushed commit differs from the dirty checkout", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			clean := c.commit(t, repo, c.tree(nil), "clean commit", c.base)
			c.branch(t, repo, "b", clean)
			if err := os.WriteFile(filepath.Join(repo, "FAIL"), []byte("uncommitted\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(repo, "bazel"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeExecutable(t, filepath.Join(repo, "bazel/prepush.sh"), []byte("#!/bin/sh\necho uncommitted-consumer-ran >&2\nexit 1\n"))
			res := c.pushConsumer(t, repo, client.push("b"))
			c.landed(t, res, c.q, "b", clean)
			saysLine(t, res, "prepush "+clean+": pass", "prepush: PASS")
			c.checkConsumerRuns(t, repo, res, clean)
			if strings.Contains(res.out, "uncommitted-consumer-ran") {
				t.Error("checkout consumer ran")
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
			res := c.pushConsumer(t, repo, client.push("e1", "e2"))
			c.landed(t, res, c.q, "e1", clean, "e2", clean)
			c.checkConsumerRuns(t, repo, res, clean)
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
			res := c.pushConsumer(t, repo, client.push(":f-gone"))
			c.landed(t, res, c.q, "f-gone", "")
			if len(res.runs) != 0 || res.sentinel || res.lines != client.line("f-gone", prepushZero, landed) {
				t.Error("deletion alone ran a check or changed update lines")
			}
			client.deleteBookmark(t, c.prepushRig, repo, "g-gone")
			res = c.pushConsumer(t, repo, client.push(":g-gone", "g-new"))
			c.landed(t, res, c.q, "g-gone", "", "g-new", clean)
			c.checkConsumerRuns(t, repo, res, clean)
			if res.lines != client.line("g-gone", prepushZero, landed)+client.line("g-new", clean, prepushZero) {
				t.Error("mixed deletion changed leak-check update lines")
			}
		}},
		{"case-i commit predates workspace and consumer", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			old := c.commit(t, repo, map[string]string{"README": "before Bazel\n"}, "old commit", c.main[1])
			c.branch(t, repo, "i", old)
			res := c.pushConsumer(t, repo, client.push("i"))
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
			res := c.pushConsumer(t, repo, client.push("j"))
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
			res := c.pushConsumer(t, repo, client.push("k"))
			c.landed(t, res, c.q, "k", commit)
			saysLine(t, res, "prepush "+commit+": incomplete", "prepush: INCOMPLETE: Bazel's preparation failed: setup-bazel's setup_bazel_install exited 7")
			if len(res.runs) != 0 || res.sentinel || strings.Contains(res.out, ": FAIL") {
				t.Error("preparation became failure or ran checks")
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
			res := c.pushConsumer(t, repo, client.push("n"), env...)
			c.landed(t, res, c.q, "n", clean)
			c.checkConsumerRuns(t, repo, res, clean)
			if _, err := os.Stat(filepath.Join(c.root, "caller-evidence")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("caller evidence was used: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachClient(t, func(t *testing.T, client prepushClient) { tc.run(t, newConsumerRig(t, kit), client) })
		})
	}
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
	res := c.pushConsumer(t, repo, client.push("p1", "p2"))
	c.refusedAt(t, res, c.q, before, fail)
	consumerFailed(t, res)
	saysLine(t, res, "prepush "+clean+": pass")
	c.checkConsumerRuns(t, repo, res, first, second)
}
