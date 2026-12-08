#!/usr/bin/env python3
"""Temporary, CI-only negative controls; never merge this instrumentation.

Adapted from 45341337870180538f6a53ca7bc2ea43343fdaf1 for M1, M3-M11 and R1-R3.
--validate-only reads paths, mutation anchors and the permanent test inventory. It
starts no process, opens no database and writes no file. A real run uses only the
CI service named by DISPATCH_TEST_DATABASE_URL and restores every edited byte.
Clean baselines run the complete TestTheControls and TestTheHoldBracket groups and
the three single-root replay tests that R1-R3 break.
"""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import time
from urllib.parse import urlsplit


ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ".github/scripts/dispatch-migration-locks-negative-controls.py"
DATA = ".github/scripts/dispatch-migration-locks-negative-controls.json"
WORKFLOW = ".github/workflows/ci-job-dispatch-multiprocess.yaml"
CALLER = ".github/workflows/ci.yaml"
SCAFFOLDS = (SCRIPT, DATA, WORKFLOW, CALLER)
IMPLEMENTATION_COMMIT = "3bf6fdf7479606755f4e4020b9af324dc250d977"
ORIGINAL_PROOF_COMMIT = "45341337870180538f6a53ca7bc2ea43343fdaf1"
REPLAY_ROOTS = (
    "TestEachAddedForwardMigrationIsJudgedOnceInVersionOrder",
    "TestTheNewestReleaseIsTheTagTheBuildScriptResolves",
    "TestTheBaseSchemaIsEveryBaseFileFromTheBaseCommitInVersionOrder",
)
BASELINE_ROOTS = ("TestTheControls", "TestTheHoldBracket") + REPLAY_ROOTS
BASELINE_PATTERN = "^(" + "|".join(BASELINE_ROOTS) + ")$"
PACKAGE = "github.com/sjawhar/envoy/cmd/dispatch-migration-locks"
COMMAND = "packages/envoy/cmd/dispatch-migration-locks"
MUTABLE = {
    f"{COMMAND}/{name}.go" for name in ("report", "scenario", "observe", "check", "change")
} | {
    "packages/envoy/internal/pgmigrate/statement_locks.go",
    "packages/envoy/scripts/build-dispatch-build.sh",
}
BAD_RUN = re.compile(
    r"a run failed for another reason than a rule:|NOT JUDGED|judged false|"
    r"panic:|fatal error:|\[build failed\]|the check could not be taken:|"
    r"the row's catalog pre-state:|build the controls' base:|"
    r"drop the row's copy of the base:|failed to run:"
)


class ProofError(Exception):
    pass


def require(condition, message):
    if not condition:
        raise ProofError(message)


def source_path(relative):
    path = ROOT / relative
    require(not Path(relative).is_absolute() and path.resolve().is_relative_to(ROOT),
            f"path escapes the checkout: {relative}")
    require(path.is_file() and not path.is_symlink(), f"missing regular file: {relative}")
    return path


def inventory():
    tests = set()
    for path in (ROOT / COMMAND).glob("*_test.go"):
        tests.update(re.findall(r"^func (Test\w+)\(t \*testing\.T\)", path.read_text(), re.M))
    require(set(BASELINE_ROOTS) <= tests, "a complete baseline group is missing")
    controls = source_path(f"{COMMAND}/controls_test.go").read_text()
    controls = controls.split("func controlRows(", 1)[1].split("func TestTheControls(", 1)[0]
    tests.update("TestTheControls/" + row for row in re.findall(r'\bname:\s+"([^"\n]+)"', controls))
    hold = source_path(f"{COMMAND}/hold_test.go").read_text()
    # Only TestTheHoldBracket's own rows: later test functions in this file have t.Run rows too.
    hold = hold.split("func TestTheHoldBracket(", 1)[1].split("\nfunc ", 1)[0]
    tests.update("TestTheHoldBracket/" + row for row in re.findall(r't\.Run\("([^"\n]+)"', hold))
    require("TestTheControls/question_map_original" in tests, "the controls inventory is empty")
    require("TestTheHoldBracket/505ms_first_granted_8ms_late" in tests, "the hold inventory is empty")
    return {name for name in tests if name.split("/", 1)[0] in BASELINE_ROOTS}


def prepare(mutation):
    """Apply one mutation in memory first, including multi-anchor changes to one file."""
    originals, changed = {}, {}
    for edit in mutation["edits"]:
        relative = edit["path"]
        require(relative in MUTABLE, f"{mutation['id']}: not a program mutation: {relative}")
        if relative not in originals:
            originals[relative] = source_path(relative).read_bytes()
            changed[relative] = originals[relative]
        old, new = edit["old"].encode(), edit["new"].encode()
        require(old and old != new and changed[relative].count(old) == 1,
                f"{mutation['id']}: expected one anchor in {relative}")
        changed[relative] = changed[relative].replace(old, new, 1)
    return originals, changed


def validate(data):
    for path in SCAFFOLDS:
        source_path(path)
    source_path("packages/envoy/go.mod")
    require(data["implementation_commit"] == IMPLEMENTATION_COMMIT, "wrong implementation commit")
    require([m["id"] for m in data["mutations"]] ==
            ["M1"] + [f"M{i}" for i in range(3, 12)] + ["R1", "R2", "R3"],
            "the data must contain exactly M1, M3-M11 and R1-R3, in order")
    tests = inventory()
    for mutation in data["mutations"]:
        require(mutation["edits"] and mutation["failures"], f"{mutation['id']}: empty mutation")
        require(bool(mutation.get("whole_hold_suite")) == (mutation["id"] in ("M6", "M7")),
                f"{mutation['id']}: the original whole-hold-suite coverage changed")
        prepare(mutation)
        for name, diagnostics in mutation["failures"].items():
            require(name in tests, f"{mutation['id']}: missing test: {name}")
            require(diagnostics, f"{mutation['id']}: no diagnostic for {name}")
            for diagnostic in diagnostics:
                re.compile(diagnostic)
        if mutation.get("expected_schema_error"):
            require(mutation["id"] == "R3", "only the deleted-base-file mutation can break its schema")
            re.compile(mutation["expected_schema_error"])
    return tests


def sha256(path):
    if path.is_symlink():
        return hashlib.sha256(b"symlink\0" + os.readlink(path).encode()).hexdigest()
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def git(*args):
    result = subprocess.run(["git", "-C", str(ROOT), *args], cwd=ROOT,
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    require(result.returncode == 0, f"git {args[0]} failed; no proof was taken")
    return result.stdout


def permanent_hashes():
    paths = git("ls-files", "-z", "--", "packages/envoy", "packages/contracts", "go.work", "go.work.sum")
    return {name: sha256(ROOT / name) for name in sorted(paths.decode().strip("\0").split("\0"))
            if name}


def require_restored(before, paths=None):
    current = permanent_hashes() if paths is None else {path: sha256(ROOT / path) for path in paths}
    expected = before if paths is None else {path: before[path] for path in paths}
    require(current == expected, "permanent program or test bytes changed during the proof")


def redact(text, database_url):
    text = text.replace(database_url, "[CI database URL]")
    return re.sub(r"(postgres(?:ql)?://[^\s/:@]+:)[^@\s]+@", r"\1[REDACTED]@", text)


def run_tests(label, pattern, expected, env, output, events_dir, database_url,
              expected_schema_error=None):
    event_path = events_dir / f"negative-controls-{label}.jsonl"
    log_path = output / f"{label}.log"
    args = ["gotestsum", "--jsonfile", str(event_path), "--format", "standard-verbose",
            "--raw-command", "--", "go", "test", "-json", "-count=1", "-timeout", "30m",
            "-v"]
    if pattern:
        args += ["-run", pattern]
    args += ["./cmd/dispatch-migration-locks"]
    sources = {path: sha256(source_path(path)) for path in sorted(MUTABLE)}
    started = time.monotonic()
    with log_path.open("w") as log:
        log.write("command: " + " ".join(args) + "\n")
        log.flush()
        process = subprocess.Popen(args, cwd=ROOT / "packages/envoy", env=env,
                                   stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                   text=True, errors="replace", start_new_session=True)
        try:
            for line in process.stdout:
                log.write(redact(line, database_url))
                log.flush()
            code = process.wait()
        finally:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait()
            process.stdout.close()
            # A cancelled run must not leave credentials in a partially written event file.
            if event_path.exists():
                event_path.write_text(redact(event_path.read_text(), database_url))
    issues, terminals, messages, runs, package_results = [], {}, {}, set(), []
    if not event_path.exists():
        issues.append("missing test2json event file")
    else:
        for number, line in enumerate(event_path.read_text().splitlines(), 1):
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                issues.append(f"invalid test2json event at line {number}")
                continue
            if event.get("Action") in ("build-fail", "build-output"):
                issues.append("compile/setup failure in Go events")
            if event.get("Package") != PACKAGE:
                continue
            name, action = event.get("Test"), event.get("Action")
            if name:
                messages.setdefault(name, []).append(event.get("Output", ""))
                if action == "run":
                    if name in runs:
                        issues.append(f"duplicate run event: {name}")
                    runs.add(name)
                if action in ("pass", "fail", "skip"):
                    if name in terminals:
                        issues.append(f"duplicate terminal event: {name}")
                    terminals[name] = action
            elif action in ("pass", "fail", "skip"):
                package_results.append(action)
    text = log_path.read_text()
    if BAD_RUN.search(text):
        issues.append("compile, setup, incomplete-verdict or unrelated-run failure in the log")
    if "build the base:" in text:
        if not expected_schema_error or not re.search(expected_schema_error, text):
            issues.append("unexpected base setup failure")
    for name in runs - terminals.keys():
        issues.append(f"test started without a terminal event: {name}")
    for name, action in terminals.items():
        if action == "skip":
            issues.append(f"skipped test: {name}")
    # Include each selected group's parent, whose failure follows its failing children.
    expected_actions = {name: "fail" if diagnostics else "pass"
                        for name, diagnostics in expected.items()}
    for name, action in list(expected_actions.items()):
        while "/" in name:
            name = name.rsplit("/", 1)[0]
            if action == "fail" or name not in expected_actions:
                expected_actions[name] = action
    for name, action in expected_actions.items():
        if name not in runs or name not in terminals:
            issues.append(f"missing expected run or result: {name}")
        if terminals.get(name) != action:
            issues.append(f"{name}: expected {action}, got {terminals.get(name, 'missing')}")
    for name in (runs | terminals.keys()) - expected_actions.keys():
        issues.append(f"unexpected test outside the complete run inventory: {name}")
    matched = {}
    for name, diagnostics in expected.items():
        row = "".join(messages.get(name, []))
        matched[name] = []
        for diagnostic in diagnostics:
            match = re.search(diagnostic, row)
            if not match:
                issues.append(f"{name}: missing diagnostic: {diagnostic}")
            else:
                matched[name].append(match.group())
    # A parent fails when one of its children fails. Every failing leaf must instead
    # name this mutation's assertion; an arbitrary nonzero process exit is no proof.
    for name, action in terminals.items():
        if action != "fail" or any(other.startswith(name + "/") for other in terminals):
            continue
        diagnostics = expected.get(name)
        if not diagnostics or not all(re.search(d, "".join(messages.get(name, []))) for d in diagnostics):
            issues.append(f"unexpected failure or wrong diagnostic: {name}")
    negative = any(expected.values())
    if code != (1 if negative else 0):
        issues.append(f"unexpected process exit {code}; wanted {1 if negative else 0}")
    if package_results != ["fail" if negative else "pass"]:
        issues.append(f"missing or unexpected package result: {package_results}")
    if sources != {path: sha256(source_path(path)) for path in sorted(MUTABLE)}:
        issues.append("mutation sources changed during the test command")
    result = {"label": label, "command": args, "cwd": str(ROOT / "packages/envoy"), "exit": code,
              "seconds": round(time.monotonic() - started, 3), "log": str(log_path),
              "log_sha256": sha256(log_path), "events": str(event_path),
              "events_sha256": sha256(event_path) if event_path.exists() else None,
              "source_sha256": sources, "expected_tests": expected_actions,
              "required_diagnostics": expected, "expected_schema_error": expected_schema_error,
              "tests": terminals, "diagnostics": matched, "issues": issues, "passed": not issues}
    print(json.dumps({key: result[key] for key in ("label", "exit", "seconds", "diagnostics", "issues", "passed")}), flush=True)
    return result


def mutation_groups(mutation, tests):
    required = mutation["failures"]
    roots = sorted({name.split("/", 1)[0] for name in required})
    for root in roots:
        rows = {name: diagnostics for name, diagnostics in required.items() if name.split("/", 1)[0] == root}
        if root == "TestTheHoldBracket" and mutation.get("whole_hold_suite"):
            pattern = "^TestTheHoldBracket$"
            for name in sorted(tests):
                if name.startswith(root + "/"):
                    rows.setdefault(name, [])
        elif root in rows:
            pattern = "^" + root + "$"
        else:
            children = sorted(name.split("/", 1)[1] for name in rows)
            pattern = "^" + root + "$/^(" + "|".join(re.escape(name) for name in children) + ")$"
        yield root, pattern, rows


def interrupted(signum, _frame):
    raise ProofError(f"proof interrupted by signal {signum}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--validate-only", action="store_true")
    parser.add_argument("--binary", type=Path, help="the unchanged command built by the existing CI step")
    args = parser.parse_args()
    data = json.loads(source_path(DATA).read_text())
    tests = validate(data)
    baseline = {test: [] for test in sorted(tests)}
    if args.validate_only:
        print(f"Validated {len(data['mutations'])} mutations, all anchors and {len(tests)} named tests/rows; no execution or modification.")
        print("Complete baseline groups: " + ", ".join(BASELINE_ROOTS))
        print("Complete baseline inventory: " + ", ".join(sorted(tests)))
        for mutation in data["mutations"]:
            print(mutation["id"] + ": " + ", ".join(mutation["failures"]))
            for root, pattern, expected in mutation_groups(mutation, tests):
                print(f"  {root}: -run {pattern}; inventory: " + ", ".join(sorted(expected)))
            if mutation.get("expected_schema_error"):
                print("  permitted base setup error: " + mutation["expected_schema_error"])
        return 0

    require(os.environ.get("GITHUB_ACTIONS") == "true", "real negative controls run only in GitHub Actions")
    runner_temp = Path(os.environ.get("RUNNER_TEMP", ""))
    require(runner_temp.is_absolute() and runner_temp.is_dir(), "RUNNER_TEMP must name an existing absolute directory")
    require(not runner_temp.resolve().is_relative_to(ROOT), "RUNNER_TEMP must be outside the checkout")
    database_url = os.environ.get("DISPATCH_TEST_DATABASE_URL", "")
    parsed = urlsplit(database_url)
    require(parsed.scheme in ("postgres", "postgresql") and parsed.hostname in ("localhost", "127.0.0.1", "::1")
            and parsed.port == 5432 and parsed.path == "/postgres" and parsed.username == "postgres",
            "DISPATCH_TEST_DATABASE_URL must name the job's local PostgreSQL service")
    require(args.binary is not None and args.binary.is_file(), "--binary must name the existing CI build")
    require(not args.binary.resolve().is_relative_to(ROOT), "the existing CI build must be outside the checkout")
    output = runner_temp / "dispatch-migration-locks-negative-controls"
    require(not output.exists(), "proof output already exists; do not overwrite earlier evidence")
    output.mkdir()
    events_dir = runner_temp / "go-test-events"
    events_dir.mkdir(exist_ok=True)
    env = dict(os.environ, TMPDIR=str(runner_temp), GOTMPDIR=str(runner_temp))
    for name in ("OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_SQL_DSN", "OMP_SESSION_STORAGE"):
        env.pop(name, None)
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, interrupted)
    summary = {"implementation_commit": data["implementation_commit"], "runs": [], "errors": [], "passed": False}

    def save():
        (output / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")

    before, mutated, identity = None, False, None
    try:
        head = git("rev-parse", "HEAD").decode().strip()
        product_tree = git("rev-parse", data["implementation_commit"] + "^{tree}").decode().strip()
        scratch_tree = git("rev-parse", "HEAD^{tree}").decode().strip()
        changed = git("diff", "--name-only", "--no-renames", data["implementation_commit"], "HEAD", "--").decode().splitlines()
        require(set(changed) <= set(SCAFFOLDS), "the scratch diff contains changes beyond temporary CI instrumentation")
        require(not git("status", "--porcelain", "--untracked-files=all").strip(),
                "the scratch checkout has uncommitted or untracked files")
        before = permanent_hashes()
        build_command = ["go", "version", "-m", str(args.binary.resolve())]
        build = subprocess.run(build_command, cwd=ROOT, env=env,
                               stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, check=False)
        require(build.returncode == 0, "cannot read the unchanged command's build identity")
        identity = {"implementation_commit": data["implementation_commit"], "implementation_tree": product_tree,
                    "original_proof_commit": ORIGINAL_PROOF_COMMIT, "scratch_head": head,
                    "scratch_tree": scratch_tree, "scratch_diff_paths": changed,
                    "github_run_id": os.environ.get("GITHUB_RUN_ID"),
                    "github_run_attempt": os.environ.get("GITHUB_RUN_ATTEMPT"),
                    "binary_sha256": sha256(args.binary), "build_identity_command": build_command,
                    "build_identity_exit": build.returncode, "build_identity": build.stdout,
                    "source_sha256": before, "baseline_pattern": BASELINE_PATTERN,
                    "baseline_inventory": sorted(tests),
                    "instrumentation_sha256": {path: sha256(source_path(path)) for path in SCAFFOLDS}}
        (output / "identity.json").write_text(json.dumps(identity, indent=2) + "\n")
        summary["identity"] = str(output / "identity.json")
        print(json.dumps({"implementation_commit": data["implementation_commit"], "implementation_tree": product_tree,
                          "scratch_head": head, "scratch_tree": scratch_tree,
                          "binary_sha256": identity["binary_sha256"], "build_identity": build.stdout,
                          "source_manifest_sha256": sha256(output / "identity.json"),
                          "mutation_source_sha256": {path: before[path] for path in sorted(MUTABLE)}}), flush=True)
        result = run_tests("baseline-before", BASELINE_PATTERN, baseline, env, output, events_dir, database_url)
        summary["runs"].append(result)
        save()
        require(result["passed"], "clean baseline failed; mutations were not attempted")
        for mutation in data["mutations"]:
            require_restored(before, MUTABLE)
            originals, changed_files = prepare(mutation)
            mutated = True
            try:
                for path, content in changed_files.items():
                    source_path(path).write_bytes(content)
                record = {"id": mutation["id"], "behavior": mutation["behavior"],
                          "original_source_sha256": {path: before[path] for path in changed_files},
                          "source_sha256": {path: sha256(source_path(path)) for path in changed_files}}
                summary.setdefault("mutations", []).append(record)
                for root, pattern, expected in mutation_groups(mutation, tests):
                    result = run_tests(mutation["id"] + "-" + root, pattern, expected,
                                       env, output, events_dir, database_url,
                                       mutation.get("expected_schema_error"))
                    summary["runs"].append(result)
                    save()
            finally:
                for path, content in originals.items():
                    (ROOT / path).write_bytes(content)
                require_restored(before, MUTABLE)
                if "record" in locals() and record.get("id") == mutation["id"]:
                    record["restored_source_sha256"] = {path: sha256(source_path(path)) for path in originals}
                    record["sources_restored"] = True
                save()
    except (ProofError, OSError, ValueError, KeyError) as error:
        summary["errors"].append(redact(str(error), database_url))
    finally:
        try:
            if before is not None:
                require_restored(before)
                if mutated:
                    result = run_tests("baseline-after", BASELINE_PATTERN, baseline,
                                       env, output, events_dir, database_url)
                    summary["runs"].append(result)
                    require_restored(before)
                (output / "restored-source-sha256.json").write_text(json.dumps(permanent_hashes(), indent=2) + "\n")
                summary["sources_restored"] = True
            if identity is not None:
                require(sha256(args.binary) == identity["binary_sha256"], "the original CI build changed during the proof")
                require({path: sha256(source_path(path)) for path in SCAFFOLDS} == identity["instrumentation_sha256"],
                        "temporary instrumentation changed during the proof")
                require(not git("status", "--porcelain", "--untracked-files=all").strip(),
                        "the scratch checkout was not restored exactly")
                summary["checkout_restored"] = True
        except (ProofError, OSError, ValueError, KeyError) as error:
            summary["errors"].append(redact(str(error), database_url))
        summary["passed"] = (mutated and not summary["errors"] and
                             all(run["passed"] for run in summary["runs"]) and
                             len(summary.get("mutations", [])) == len(data["mutations"]) and
                             len(summary["runs"]) == 2 + sum(len(list(mutation_groups(m, tests))) for m in data["mutations"]))
        save()
    print(json.dumps({"passed": summary["passed"], "errors": summary["errors"],
                      "summary": str(output / "summary.json")}), flush=True)
    return 0 if summary["passed"] else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (ProofError, OSError, ValueError, KeyError) as error:
        print(f"negative controls: {error}", file=sys.stderr)
        sys.exit(1)
