"""bazel/test-inventory.sh itself, run on a repository of one Bun target with a saved graph: the runner
of a command that files_run does not judge fails the inventory, which names the target. And the query
of the change base's rule graph that starts beside the tree's own query leaves no process and no
worktree behind when the inventory fails or is cancelled first."""

import json
import os
import shutil
import signal
import subprocess
import time
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main

BAZEL = Path(__file__).resolve().parent.parent
# The inventory and every module it imports. This repository holds no Go, and the Go checks hold
# rules of the real repository's Go tree (a plugin-pack test file, a race target), so they would
# fail here on every run: bazel/go/testhooks_off.py is an empty stub, and the run of
# bazel/go/go_name_lists.py reports no problem, while the inventory still imports its helpers.
FILES = ("test-inventory.sh", "bazel_patterns.py", "ratchet_moves.py", "size_ratchet.py", "slow_tests.py",
         "casecap/bun_timeouts.py", "casecap/graph.py", "casecap/prune_stale.py", "casecap/stale.py",
         "go/go_build_tags.py", "go/go_name_lists.py")


def copy_inventory(root):
    """The inventory and every module it imports, copied into root/bazel."""
    for name in FILES:
        Path(root, "bazel", name).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(BAZEL / name, Path(root, "bazel", name))


def write_bun_target(root, words):
    """In root, the files of //pkg:t, which runs `bun test` with words, and its saved graph rules.jsonl."""
    files = {
        "bazel/go/testhooks_off.py": "",
        "package.json": json.dumps({"name": "root", "workspaces": ["pkg"]}),
        "bun.lock": "{}",
        "pkg/package.json": json.dumps({"name": "pkg"}),
        "pkg/BUILD.bazel": 'bun_test(name = "t")\n',
        "pkg/test/a.test.ts": 'import { test } from "bun:test";\ntest("a", () => {});\n',
    }
    for path, text in files.items():
        Path(root, path).parent.mkdir(parents=True, exist_ok=True)
        Path(root, path).write_text(text)
    args = ["$(rlocationpath @bun//:bun)", "members", "pkg", "--junit", "--", "bun", "test", *words]
    attributes = {
        "srcs": ["//bazel/bun:runner.sh"],
        "data": ["//pkg:test/a.test.ts", "//:bun.lock", "//:package.json", "//pkg:package.json"],
        "tags": ["bun-runner", "bun-case-cap"],
        "args": args,
    }
    Path(root, "rules.jsonl").write_text(json.dumps({"type": "RULE", "rule": {
        "name": "//pkg:t", "ruleClass": "sh_test",
        "attribute": [{"name": key, "stringListValue": values} for key, values in attributes.items()],
        "ruleInput": attributes["srcs"] + attributes["data"],
    }}) + "\n")


def inventory(words):
    """(exit status, the last line, the ::error lines) of the inventory, where //pkg:t runs `bun test`
    with words."""
    with TemporaryDirectory() as root:
        copy_inventory(root)
        names = Path(root, "bazel/go/go_name_lists.py")
        run_line = "    emit(problems, main())\n    sys.exit(1 if problems else 0)\n"
        source = names.read_text()
        if source.count(run_line) != 1:
            raise AssertionError("bazel/go/go_name_lists.py no longer ends with the run this test stubs")
        names.write_text(source.replace(run_line, '    emit([], sys.argv[sys.argv.index("--findings") + 1])\n'))
        write_bun_target(root, words)
        git = ["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-C", root]
        subprocess.run([*git, "init", "-q"], check=True)
        subprocess.run([*git, "add", "-A"], check=True)
        subprocess.run([*git, "commit", "-qm", "one Bun target"], check=True)
        env = {key: value for key, value in os.environ.items()
               if key not in ("GITHUB_ACTIONS", "LEGION_BASE_SHA", "LEGION_INVENTORY_FINDINGS")}
        run = subprocess.run(["bash", "bazel/test-inventory.sh", "--rules", "rules.jsonl"], cwd=root,
                             env={**env, "BAZEL": "/bin/false"}, capture_output=True, text=True, timeout=120)
        lines = run.stdout.splitlines()
        return run.returncode, lines[-1:], [line for line in lines if line.startswith("::error")], run.stderr


# A stand-in for Bazel: the query of the change base's rule graph (a --batch query) writes its PID and
# holds, with IGNORE_TERM set deaf to SIGTERM, with SPAWN_ON_TERM set it starts a new process on
# SIGTERM and ends, and with END_AFTER_REMOVAL set it ends on SIGTERM once SLOW_RM has found a
# worktree, or 2 s after it. The tree's own query waits until that one runs, then fails, or with
# HOLD_HEAD set holds too, with HEAD_IGNORE_TERM also set deaf to SIGTERM.
STAND_IN = """#!/usr/bin/env bash
marks=$STAND_IN_MARKS
case " $* " in
  *" --batch "*" query "*)
    if [[ -n ${END_AFTER_REMOVAL:-} ]]; then
      trap 'for _ in $(seq 20); do [[ -e $marks/removed-a-worktree ]] && break; sleep 0.1; done; exit 143' TERM
      sleep 60 &
      echo $! > "$marks/base.pid.partial"; mv "$marks/base.pid.partial" "$marks/base.pid"
      wait
      exit 0
    fi
    if [[ -n ${SPAWN_ON_TERM:-} ]]; then
      trap 'sleep 60 & echo $! > "$marks/late.pid"; exit 0' TERM
      sleep 60 &
      echo $! > "$marks/base.pid.partial"; mv "$marks/base.pid.partial" "$marks/base.pid"
      wait
      exit 0
    fi
    if [[ -n ${IGNORE_TERM:-} ]]; then trap '' TERM; fi
    echo $$ > "$marks/base.pid.partial"; mv "$marks/base.pid.partial" "$marks/base.pid"; exec sleep 60 ;;
  *" query "*)
    for _ in $(seq 300); do [[ -s $marks/base.pid ]] && break; sleep 0.1; done
    if [[ -n ${HOLD_HEAD:-} ]]; then
      if [[ -n ${HEAD_IGNORE_TERM:-} ]]; then trap '' TERM; fi
      echo $$ > "$marks/head.pid"; exec sleep 60
    fi
    echo 'ERROR: the query of this tree fails' >&2
    exit 1 ;;
esac
exit 1
"""


# A sitecustomize module under which prctl fails, as where the kernel refuses PR_SET_PDEATHSIG.
NO_DEATH_SIGNAL = """import ctypes


class Library:
    def __init__(self, library):
        self.library = library

    def __getattr__(self, name):
        return (lambda *args: -1) if name == "prctl" else getattr(self.library, name)


load = ctypes.CDLL
ctypes.CDLL = lambda *args, **kwargs: Library(load(*args, **kwargs))
"""


# An rm that removes a git worktree as slowly as a loaded machine can: of each directory it is given,
# it takes a worktree's .git file first, marks that it found one, and takes the rest once git has
# dropped the worktree, or after 6 s.
SLOW_RM = """#!/usr/bin/env bash
held=()
for arg; do
  for git_file in "$arg"/*/.git "$arg"/*/*/.git; do
    if [[ -f $git_file ]]; then
      read -r gitdir < "$git_file"
      held+=("${gitdir#gitdir: }")
      REAL_RM -f -- "$git_file"
    fi
  done
done
if (( ${#held[@]} > 0 )); then
  : > "$STAND_IN_MARKS/removed-a-worktree"
  for _ in $(seq 60); do
    left=
    for gitdir in "${held[@]}"; do
      if [[ -e $gitdir ]]; then left=1; fi
    done
    [[ -n $left ]] || break
    sleep 0.1
  done
fi
exec REAL_RM "$@"
"""


def early_worker(pid):
    """Whether the process is the inventory's worker of the base graph, which writes early/base-rules.jsonl."""
    return any(arg.endswith(b"/early/base-rules.jsonl") for arg in Path(f"/proc/{pid}/cmdline").read_bytes().split(b"\0"))


def parent(pid):
    return Path(f"/proc/{pid}/stat").read_bytes().rsplit(b")", 1)[1].split()[1].decode()


def running(pid):
    try:
        return Path(f"/proc/{pid}/stat").read_bytes().rsplit(b")", 1)[1].split()[0] != b"Z"
    except OSError:
        return False


def waits_for(pid, child):
    """Whether the process waits for that child. Where its system call cannot be read, whether it
    waits for any child."""
    try:
        if Path(f"/proc/{pid}/wchan").read_text() != "do_wait":
            return False
    except OSError:
        return False
    try:
        return Path(f"/proc/{pid}/syscall").read_text().split()[1] == hex(int(child))
    except (OSError, IndexError):
        return True


def alive(pid_file):
    """Whether the process whose PID the file holds still runs a stand-in's sleep."""
    try:
        return b"sleep" in Path("/proc", Path(pid_file).read_text().strip(), "cmdline").read_bytes()
    except OSError:
        return False


class EarlyBaseGraphTest(TestCase):
    def setUp(self):
        self.root = self.enterContext(TemporaryDirectory())
        self.marks = Path(self.enterContext(TemporaryDirectory()))
        copy_inventory(self.root)
        write_bun_target(self.root, ["./test/a.test.ts"])
        for path in ("bazel/test-size-exceptions.tsv", "bazel/test-case-exceptions.tsv"):
            Path(self.root, path).write_text("")
        Path(self.marks, "bazel").write_text(STAND_IN)
        Path(self.marks, "bazel").chmod(0o755)
        self.git = ["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-C", self.root]
        subprocess.run([*self.git, "init", "-q"], check=True)
        subprocess.run([*self.git, "add", "-A"], check=True)
        subprocess.run([*self.git, "commit", "-qm", "base"], check=True)
        base = subprocess.run([*self.git, "rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout
        Path(self.root, "pkg/test/a.test.ts").write_text('import { test } from "bun:test";\ntest("b", () => {});\n')
        subprocess.run([*self.git, "commit", "-qam", "head"], check=True)
        env = {key: value for key, value in os.environ.items()
               if key not in ("GITHUB_ACTIONS", "CI_COMPARISON_KIND", "LEGION_INVENTORY_FINDINGS",
                              "LEGION_INVENTORY_OWN_OUTPUT_BASES")}
        self.env = {**env, "BAZEL": str(self.marks / "bazel"), "STAND_IN_MARKS": str(self.marks),
                    "LEGION_BASE_SHA": base.strip()}

    def worktrees(self):
        listed = subprocess.run([*self.git, "worktree", "list", "--porcelain"], check=True, capture_output=True,
                                text=True).stdout
        return [line for line in listed.splitlines() if line.startswith("worktree ")]

    def assert_nothing_left(self, pid_files, wait):
        # Where the inventory was cancelled, nothing waits for the early query's process, so it gets a
        # few seconds to end its query and remove its worktree.
        deadline = time.monotonic() + wait
        while time.monotonic() < deadline and (any(map(alive, pid_files)) or len(self.worktrees()) > 1):
            time.sleep(0.2)
        self.assertEqual([str(path) for path in pid_files if alive(path)], [])
        self.assertEqual(self.worktrees(), [f"worktree {Path(self.root).resolve()}"])

    def slow_removal(self):
        """The environment in which rm is SLOW_RM and the base graph query ends on SIGTERM once it has
        found a worktree."""
        tools = self.enterContext(TemporaryDirectory())
        Path(tools, "rm").write_text(SLOW_RM.replace("REAL_RM", shutil.which("rm", path=self.env["PATH"])))
        Path(tools, "rm").chmod(0o755)
        return {**self.env, "PATH": f"{tools}:{self.env['PATH']}", "END_AFTER_REMOVAL": "1"}

    def test_a_failed_query_of_the_tree_ends_the_early_query_and_removes_its_worktree(self):
        # The early query ignores SIGTERM, so only SIGKILL after the grace ends it.
        run = subprocess.run(["bash", "bazel/test-inventory.sh"], cwd=self.root,
                             env={**self.env, "IGNORE_TERM": "1"}, capture_output=True, text=True, timeout=120)
        self.assertEqual(run.returncode, 1, run.stderr[-2000:])
        self.assertIn("the query of this tree fails", run.stderr)
        self.assertTrue(Path(self.marks, "base.pid").is_file(), run.stderr[-2000:])
        # The inventory waited for the early query's process: nothing is left when it returns.
        self.assert_nothing_left([self.marks / "base.pid"], 0)

    def test_a_process_that_the_early_query_starts_as_it_ends_is_stopped_too(self):
        # Its parent ends at once, so only the process group still names it as the early query's.
        run = subprocess.run(["bash", "bazel/test-inventory.sh"], cwd=self.root,
                             env={**self.env, "SPAWN_ON_TERM": "1"}, capture_output=True, text=True, timeout=120)
        self.assertEqual(run.returncode, 1, run.stderr[-2000:])
        self.assertTrue(Path(self.marks, "late.pid").is_file(), run.stderr[-2000:])
        self.assert_nothing_left([self.marks / "base.pid", self.marks / "late.pid"], 0)

    def test_a_cancelled_inventory_leaves_no_query_and_no_worktree(self):
        # A cancelled job and bazel/check-inventory.sh's timeout each send SIGTERM to the inventory's
        # process group; the inventory passes it on to the early query's own group.
        inventory = subprocess.Popen(["bash", "bazel/test-inventory.sh"], cwd=self.root,
                                     env={**self.env, "HOLD_HEAD": "1"}, stdout=subprocess.DEVNULL,
                                     stderr=subprocess.PIPE, text=True, start_new_session=True)
        deadline = time.monotonic() + 60
        while not (alive(self.marks / "base.pid") and alive(self.marks / "head.pid")) and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue(alive(self.marks / "base.pid") and alive(self.marks / "head.pid"))
        os.killpg(inventory.pid, signal.SIGTERM)
        stderr = inventory.communicate(timeout=60)[1]
        self.assertEqual(inventory.returncode, -signal.SIGTERM, stderr[-2000:])
        self.assert_nothing_left([self.marks / "base.pid", self.marks / "head.pid"], 10)

    def test_a_signal_while_the_inventory_waits_for_the_early_query_ends_both(self):
        # With the tree's graph saved, the inventory reaches the size ratchet and waits for the early
        # query, which holds; the signal comes during that wait.
        inventory = subprocess.Popen(["bash", "bazel/test-inventory.sh", "--rules", "rules.jsonl"], cwd=self.root,
                                     env=self.env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                     start_new_session=True)
        deadline = time.monotonic() + 60
        while not alive(self.marks / "base.pid") and time.monotonic() < deadline:
            time.sleep(0.1)
        query = Path(self.marks, "base.pid").read_text().strip()
        worker = parent(query)
        self.assertTrue(early_worker(worker), "the base graph query is not the early worker's")
        main_process = parent(worker)
        while time.monotonic() < deadline and not waits_for(main_process, worker):
            time.sleep(0.1)
        self.assertTrue(waits_for(main_process, worker))
        os.killpg(inventory.pid, signal.SIGTERM)
        # The inventory's Python process ends within seconds: it does not wait out a timeout.
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline and running(main_process):
            time.sleep(0.1)
        self.assertFalse(running(main_process), "the inventory's Python process still runs 15 s after the signal")
        inventory.wait(timeout=60)
        self.assert_nothing_left([self.marks / "base.pid"], 0)

    def test_a_signal_ends_the_early_query_while_the_tree_query_ignores_it(self):
        # The tree's query is deaf to SIGTERM, so the inventory waits for it after the signal; the early
        # query and its worktree end within seconds all the same.
        inventory = subprocess.Popen(["bash", "bazel/test-inventory.sh"], cwd=self.root,
                                     env={**self.env, "HOLD_HEAD": "1", "HEAD_IGNORE_TERM": "1"},
                                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        deadline = time.monotonic() + 60
        while not (alive(self.marks / "base.pid") and alive(self.marks / "head.pid")) and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue(alive(self.marks / "base.pid") and alive(self.marks / "head.pid"))
        head = int(Path(self.marks, "head.pid").read_text())
        main_process = parent(head)
        os.killpg(inventory.pid, signal.SIGTERM)
        self.assert_nothing_left([self.marks / "base.pid"], 10)
        self.assertTrue(alive(self.marks / "head.pid"), "the tree's query ended, so nothing held the inventory")
        os.kill(head, signal.SIGKILL)
        inventory.wait(timeout=60)
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline and running(main_process):
            time.sleep(0.1)
        self.assertFalse(running(main_process), "the inventory's Python process still runs")

    def test_a_worker_that_cannot_get_sigterm_when_the_inventory_ends_starts_no_query(self):
        # Where prctl fails, the early worker ends at once, and the size ratchet queries the base itself.
        hooks = self.enterContext(TemporaryDirectory())
        Path(hooks, "sitecustomize.py").write_text(NO_DEATH_SIGNAL)
        inventory = subprocess.Popen(["bash", "bazel/test-inventory.sh", "--rules", "rules.jsonl"], cwd=self.root,
                                     env={**self.env, "PYTHONPATH": hooks}, stdout=subprocess.DEVNULL,
                                     stderr=subprocess.PIPE, text=True, start_new_session=True)
        deadline = time.monotonic() + 60
        while not alive(self.marks / "base.pid") and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue(alive(self.marks / "base.pid"))
        self.assertFalse(early_worker(parent(Path(self.marks, "base.pid").read_text().strip())),
                         "the early worker started the base graph query")
        os.killpg(inventory.pid, signal.SIGTERM)
        stderr = inventory.communicate(timeout=60)[1]
        self.assertIn("PR_SET_PDEATHSIG", stderr)
        self.assert_nothing_left([self.marks / "base.pid"], 10)

    def test_a_signal_removes_the_scratch_only_after_the_early_query_removed_its_worktree(self):
        inventory = subprocess.Popen(["bash", "bazel/test-inventory.sh", "--rules", "rules.jsonl"], cwd=self.root,
                                     env=self.slow_removal(), stdout=subprocess.DEVNULL, stderr=subprocess.PIPE,
                                     text=True, start_new_session=True)
        deadline = time.monotonic() + 60
        while not alive(self.marks / "base.pid") and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue(alive(self.marks / "base.pid"))
        os.killpg(inventory.pid, signal.SIGTERM)
        stderr = inventory.communicate(timeout=60)[1]
        self.assertEqual(inventory.returncode, -signal.SIGTERM, stderr[-2000:])
        self.assert_nothing_left([self.marks / "base.pid"], 10)
        self.assertFalse(Path(self.marks, "removed-a-worktree").exists(),
                         "the inventory's shell removed its scratch while a worktree was in it")

    def test_a_signal_to_the_shell_alone_ends_the_early_query_too(self):
        inventory = subprocess.Popen(["bash", "bazel/test-inventory.sh", "--rules", "rules.jsonl"], cwd=self.root,
                                     env=self.env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
                                     start_new_session=True)
        deadline = time.monotonic() + 60
        while not alive(self.marks / "base.pid") and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue(alive(self.marks / "base.pid"))
        os.kill(inventory.pid, signal.SIGTERM)
        stderr = inventory.communicate(timeout=30)[1]
        self.assertEqual(inventory.returncode, -signal.SIGTERM, stderr[-2000:])
        self.assert_nothing_left([self.marks / "base.pid"], 10)

    def test_a_signal_to_the_shell_alone_ends_the_tree_query_too(self):
        inventory = subprocess.Popen(["bash", "bazel/test-inventory.sh"], cwd=self.root,
                                     env={**self.env, "HOLD_HEAD": "1"}, stdout=subprocess.DEVNULL,
                                     stderr=subprocess.PIPE, text=True, start_new_session=True)
        deadline = time.monotonic() + 60
        while not (alive(self.marks / "base.pid") and alive(self.marks / "head.pid")) and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue(alive(self.marks / "base.pid") and alive(self.marks / "head.pid"))
        os.kill(inventory.pid, signal.SIGTERM)
        stderr = inventory.communicate(timeout=30)[1]
        self.assertEqual(inventory.returncode, -signal.SIGTERM, stderr[-2000:])
        self.assert_nothing_left([self.marks / "base.pid", self.marks / "head.pid"], 10)


class InventoryTest(TestCase):
    def test_the_inventory_names_the_target_of_a_command_it_cannot_judge(self):
        named = ("::error:://pkg:t: the inventory cannot tell which files its Bun command runs: pkg/nope names no "
                 "declared file")
        status, last, errors, stderr = inventory(["./test/a.test.ts", "./nope", ".."])
        self.assertEqual(last, ["test inventory: complete"], stderr[-2000:])
        self.assertEqual(status, 1)
        self.assertEqual(len([line for line in errors if line.startswith(named)]), 1, errors)
        self.assertIn("::error file=pkg/test/a.test.ts::pkg/test/a.test.ts is in no Bazel test target: add it to a "
                      "test target, or name it in EXCLUDED of bazel/test-inventory.sh with the reason", errors)
        # Control: the same target with a command files_run judges holds its file, and the repository has
        # no other fault, so the inventory passes: the failure above is the unjudged command's alone.
        status, last, errors, stderr = inventory(["./test/a.test.ts"])
        self.assertEqual(last, ["test inventory: complete"], stderr[-2000:])
        self.assertEqual((status, errors), (0, []), stderr[-2000:])


if __name__ == "__main__":
    main()
