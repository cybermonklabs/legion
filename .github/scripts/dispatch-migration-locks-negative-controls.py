#!/usr/bin/env python3
"""Temporary, CI-only M11 proof; never merge this instrumentation.

--validate-only reads the mutation anchor and the permanent TestTheControls inventory.
It starts no process, opens no database and writes no file. A real run uses only
DISPATCH_TEST_DATABASE_URL's CI service and restores every original source byte.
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
SCAFFOLD = {SCRIPT, DATA, WORKFLOW, CALLER}
PACKAGE = "github.com/sjawhar/envoy/cmd/dispatch-migration-locks"
COMMAND = "packages/envoy/cmd/dispatch-migration-locks"
MUTABLE = {"packages/envoy/internal/pgmigrate/statement_locks.go"}
RULES = ("one-table", "every-page-list", "read-probe", "hold-timer", "write-bound")
MUTATION = "M11"
RUN_LABELS = ["baseline-before", MUTATION + "-TestTheControls", "baseline-after"]
FAILURE_ROWS = {"TestTheControls/role_grammar_500", "TestTheControls/messages_500"}
# M11 drops the migration's own lock_timeout, so the write bound fails each row it selects.
FLIP_RULE = "write-bound"
FLIP = RULES.index(FLIP_RULE)
FLIP_PREFIX = FLIP_RULE + r" passed false \(judged true, failures "
FLIP_SUFFIX = r"\), want P"
BAD_RUN = re.compile(
    r"a run failed for another reason than a rule:|NOT JUDGED|judged false|"
    r"panic:|fatal error:|\[build failed\]|the check could not be taken:|"
    r"the row's catalog pre-state:|build the controls' base:|build the base:|"
    r"drop the row's copy of the base:|failed to run:|\[no tests to run\]"
)
GO_DIAGNOSTIC = re.compile(r"^\s+\S+\.go:\d+:\s?(.*)$", re.M)
REPORT_VERDICT = re.compile(r"^\s*verdict (\S+) ([a-z-]+): (.*)$", re.M)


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
    """Read the permanent rows and all five expected verdicts, not a second test list."""
    controls = source_path(f"{COMMAND}/controls_test.go").read_text()
    require("func TestTheControls(t *testing.T) {" in controls, "missing TestTheControls")
    require("checkVerdicts(t, got, row.verdicts, row.fails)" in controls,
            "the controls no longer check their complete permanent verdict vectors")
    rows = controls.split("func controlRows(", 1)[1].split("func TestTheControls(", 1)[0]
    found = re.findall(r'\bname:\s+"([^"\n]+)"(.*?)(?=\bname:\s+"|\Z)', rows, re.S)
    require(found, "the controls inventory is empty")
    tests = {}
    for row, body in found:
        files = re.findall(r'\bfile:\s+"([^"\n]+)"', body)
        vectors = re.findall(r'\bverdicts:\s+"([PF](?: [PF]){4})"', body)
        require(len(files) == len(vectors) == 1, f"incomplete permanent control row: {row}")
        name = "TestTheControls/" + row
        require(name not in tests, f"duplicate permanent control row: {name}")
        tests[name] = {"migration": files[0], "verdicts": vectors[0]}
    return tests


def mutant_vector(permanent):
    """A selected row's permanent verdicts with only the write bound failed."""
    marks = permanent.split()
    marks[FLIP] = "F"
    return " ".join(marks)


def mutant_pattern(mutation):
    children = sorted(name.split("/", 1)[1] for name in mutation["failures"])
    return "^TestTheControls$/^(" + "|".join(re.escape(name) for name in children) + ")$"


def prepare(mutation):
    """Apply all anchors in memory before any file changes, as in the earlier driver."""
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
    for path in SCAFFOLD | {"packages/envoy/go.mod"}:
        source_path(path)
    require(set(data) == {"implementation_commit", "mutations"}, "unexpected or missing data fields")
    require(re.fullmatch(r"[0-9a-f]{40}", data["implementation_commit"]),
            "invalid implementation commit")
    require([m["id"] for m in data["mutations"]] == [MUTATION], "this proof must contain only M11")
    tests = inventory()
    mutation = data["mutations"][0]
    require(set(mutation) == {"id", "behavior", "edits", "failures"},
            f"{MUTATION}: unexpected or missing mutation fields")
    require(mutation["edits"] and set(mutation["failures"]) == FAILURE_ROWS,
            f"{MUTATION}: wrong failure rows")
    prepare(mutation)
    for name, diagnostics in mutation["failures"].items():
        require(name in tests, f"{MUTATION}: missing test: {name}")
        require(tests[name]["verdicts"].split()[FLIP] == "P",
                f"{MUTATION}: the permanent {FLIP_RULE} verdict is not P: {name}")
        require(diagnostics and len(diagnostics) == len(set(diagnostics)),
                f"{MUTATION}: empty or duplicate diagnostics: {name}")
        for diagnostic in diagnostics:
            re.compile(diagnostic)
        require(diagnostics[0].startswith(FLIP_PREFIX) and diagnostics[0].endswith(FLIP_SUFFIX),
                f"{MUTATION}: the required {FLIP_RULE} flip is missing: {name}")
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


def run_tests(label, pattern, expected, tests, env, output, events_dir, database_url):
    event_path = events_dir / f"negative-controls-{label}.jsonl"
    proof_events = output / "events" / event_path.name
    log_path = output / f"{label}.log"
    args = ["gotestsum", "--jsonfile", str(event_path), "--format", "standard-verbose",
            "--raw-command", "--", "go", "test", "-json", "-count=1", "-timeout", "30m",
            "-v", "-run", pattern, "./cmd/dispatch-migration-locks"]
    source_hashes = {path: sha256(source_path(path)) for path in sorted(MUTABLE)}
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
            # Keep a complete proof artifact as well as the existing Go-events artifact.
            if event_path.exists():
                events = redact(event_path.read_text(), database_url)
                event_path.write_text(events)
                proof_events.write_text(events)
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
            if not isinstance(event, dict):
                issues.append(f"invalid test2json object at line {number}")
                continue
            if event.get("Action") in ("build-fail", "build-output"):
                issues.append("compile/setup failure in Go events")
            if event.get("Package") != PACKAGE:
                issues.append(f"unexpected event package at line {number}: {event.get('Package')}")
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
    if BAD_RUN.search(log_path.read_text()):
        issues.append("compile, setup, incomplete-verdict or unrelated-run failure in the log")
    required = set(expected) | {"TestTheControls"}
    if runs != required:
        issues.append(f"wrong run inventory: missing {sorted(required - runs)}, extra {sorted(runs - required)}")
    if set(terminals) != required:
        issues.append(f"wrong terminal inventory: missing {sorted(required - terminals.keys())}, "
                      f"extra {sorted(terminals.keys() - required)}")
    negative = any(expected.values())
    matched, vectors = {}, {}
    for name in sorted(required):
        diagnostics = expected.get(name, [])
        want = "fail" if diagnostics or (name == "TestTheControls" and negative) else "pass"
        if terminals.get(name) != want:
            issues.append(f"{name}: expected {want}, got {terminals.get(name, 'missing')}")
        row = "".join(messages.get(name, []))
        actual_diagnostics = [text for text in GO_DIAGNOSTIC.findall(row) if text != "report:"]
        # The M11 patterns are searched within one diagnostic line each, as written for M11.
        matched[name] = []
        for diagnostic in diagnostics:
            matches = [text for text in actual_diagnostics if re.search(diagnostic, text)]
            if len(matches) != 1:
                issues.append(f"{name}: expected one diagnostic: {diagnostic}; got {len(matches)}")
            matched[name].extend(matches)
        for diagnostic in actual_diagnostics:
            if not any(re.search(pattern, diagnostic) for pattern in diagnostics):
                issues.append(f"{name}: unrelated diagnostic: {diagnostic}")
        if len(actual_diagnostics) != len(diagnostics):
            issues.append(f"{name}: {len(actual_diagnostics)} diagnostics, wanted {len(diagnostics)}")
        if name == "TestTheControls":
            continue
        permanent = tests[name]
        verdicts = REPORT_VERDICT.findall(row)
        if [(migration, rule) for migration, rule, _ in verdicts] != [
                (permanent["migration"], rule) for rule in RULES]:
            issues.append(f"{name}: missing, duplicate or unexpected report verdicts")
        if any(state not in ("pass", "FAIL") for _, _, state in verdicts):
            issues.append(f"{name}: incomplete report verdict")
        actual = " ".join("P" if state == "pass" else "F" for _, _, state in verdicts)
        wanted = mutant_vector(permanent["verdicts"]) if diagnostics else permanent["verdicts"]
        vectors[name] = {"permanent_expected": permanent["verdicts"], "expected": wanted, "actual": actual}
        if actual != wanted:
            issues.append(f"{name}: report vector {actual!r}, wanted {wanted!r}")
    if code != (1 if negative else 0):
        issues.append(f"unexpected process exit {code}; wanted {1 if negative else 0}")
    if package_results != ["fail" if negative else "pass"]:
        issues.append(f"missing or unexpected package result: {package_results}")
    if source_hashes != {path: sha256(source_path(path)) for path in sorted(MUTABLE)}:
        issues.append("mutation source bytes changed during the test run")
    result = {"label": label, "command": args, "exit": code,
              "seconds": round(time.monotonic() - started, 3), "log": str(log_path),
              "events": str(event_path), "proof_events": str(proof_events),
              "source_sha256": source_hashes, "tests": terminals, "diagnostics": matched,
              "verdicts": vectors, "issues": issues, "passed": not issues}
    (output / f"{label}.json").write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps({key: result[key] for key in ("label", "exit", "seconds", "diagnostics", "verdicts", "issues", "passed")}), flush=True)
    return result


def interrupted(signum, _frame):
    raise ProofError(f"proof interrupted by signal {signum}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--validate-only", action="store_true")
    parser.add_argument("--binary", type=Path, help="the unchanged command built by the existing CI step")
    args = parser.parse_args()
    data = json.loads(source_path(DATA).read_text())
    tests = validate(data)
    mutation = data["mutations"][0]
    if args.validate_only:
        print(f"Validated M11, its anchor and {len(tests)} permanent control rows with five verdicts; no execution or modification.")
        print(f"M11: {mutation['behavior']}; -run {mutant_pattern(mutation)}")
        for name, diagnostics in mutation["failures"].items():
            permanent = tests[name]["verdicts"]
            print(f"  {name}: permanent {permanent}, mutant {mutant_vector(permanent)}; diagnostics: " +
                  " | ".join(diagnostics))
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
    (output / "events").mkdir(parents=True)
    events_dir = runner_temp / "go-test-events"
    events_dir.mkdir(exist_ok=True)
    env = dict(os.environ, TMPDIR=str(runner_temp), GOTMPDIR=str(runner_temp))
    for name in ("OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_SQL_DSN", "OMP_SESSION_STORAGE"):
        env.pop(name, None)
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, interrupted)
    summary = {"implementation_commit": data["implementation_commit"], "mutation_ids": [MUTATION],
               "scope": "TestTheControls only: both baselines run every permanent row, and M11 runs its two rows",
               "runs": [], "mutations": [], "errors": [], "sources_restored": False, "passed": False}

    def save():
        (output / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")

    before, original_sources = None, {}
    baseline = {test: [] for test in tests}
    try:
        implementation = git("rev-parse", data["implementation_commit"] + "^{commit}").decode().strip()
        require(implementation == data["implementation_commit"], "implementation commit did not resolve exactly")
        head = git("rev-parse", "HEAD").decode().strip()
        changed = git("diff", "--name-only", "--no-renames", implementation, "--").decode().splitlines()
        require(set(changed) == SCAFFOLD, "the scratch diff must contain exactly the four temporary scaffold files")
        require(not git("diff", "--name-only", "HEAD", "--").strip(), "the scratch checkout has uncommitted tracked changes")
        require(not git("ls-files", "--others", "--exclude-standard", "-z"), "the scratch checkout has untracked files")
        before = permanent_hashes()
        original_sources = {path: source_path(path).read_bytes() for path in MUTABLE}
        build_args = ["go", "version", "-m", str(args.binary.resolve())]
        build = subprocess.run(build_args, cwd=ROOT, env=env, stdout=subprocess.PIPE,
                               stderr=subprocess.STDOUT, text=True, check=False)
        require(build.returncode == 0, "cannot read the unchanged command's build identity")
        identity = {"implementation_commit": implementation,
                    "implementation_tree": git("rev-parse", implementation + "^{tree}").decode().strip(),
                    "scratch_head": head, "scratch_tree": git("rev-parse", "HEAD^{tree}").decode().strip(),
                    "scratch_diff_paths": changed, "binary_sha256": sha256(args.binary),
                    "build_identity": {"command": build_args, "exit": build.returncode, "output": build.stdout},
                    "source_sha256": before, "control_inventory": tests,
                    "instrumentation_sha256": {path: sha256(source_path(path)) for path in sorted(SCAFFOLD)}}
        (output / "identity.json").write_text(json.dumps(identity, indent=2) + "\n")
        summary["identity"] = str(output / "identity.json")
        print(json.dumps({"implementation_commit": implementation, "implementation_tree": identity["implementation_tree"],
                          "scratch_head": head, "scratch_tree": identity["scratch_tree"],
                          "binary_sha256": identity["binary_sha256"], "build_identity": identity["build_identity"],
                          "identity_sha256": sha256(output / "identity.json"),
                          "mutation_source_sha256": {path: before[path] for path in sorted(MUTABLE)}}), flush=True)
        result = run_tests("baseline-before", "^TestTheControls$", baseline, tests,
                           env, output, events_dir, database_url)
        summary["runs"].append(result)
        save()
        require(result["passed"], "clean baseline failed; the mutation was not attempted")
        require_restored(before)
        originals, changed_files = prepare(mutation)
        try:
            for path, content in changed_files.items():
                source_path(path).write_bytes(content)
            summary["mutations"].append({
                "id": mutation["id"], "behavior": mutation["behavior"],
                "source_sha256": {path: sha256(source_path(path)) for path in changed_files},
                "failures": sorted(mutation["failures"]),
                "expected_vectors": {name: mutant_vector(tests[name]["verdicts"])
                                     for name in sorted(mutation["failures"])},
            })
            save()
            result = run_tests(mutation["id"] + "-TestTheControls", mutant_pattern(mutation),
                               dict(mutation["failures"]), tests, env, output, events_dir, database_url)
            summary["runs"].append(result)
            save()
        finally:
            for path, content in originals.items():
                (ROOT / path).write_bytes(content)
            require_restored(before)
    except (ProofError, OSError, ValueError, KeyError, IndexError, TypeError) as error:
        summary["errors"].append(redact(str(error), database_url))
    finally:
        try:
            for path, content in original_sources.items():
                (ROOT / path).write_bytes(content)
            if before is not None:
                require_restored(before)
                if any(run["label"] == "baseline-before" for run in summary["runs"]):
                    result = run_tests("baseline-after", "^TestTheControls$", baseline, tests,
                                       env, output, events_dir, database_url)
                    summary["runs"].append(result)
                require_restored(before)
                require(all(source_path(path).read_bytes() == content for path, content in original_sources.items()),
                        "original mutation source bytes were not restored")
                summary["sources_restored"] = True
        except (ProofError, OSError, ValueError, KeyError, IndexError, TypeError) as error:
            summary["errors"].append(redact(str(error), database_url))
        summary["passed"] = (summary["sources_restored"] and not summary["errors"] and
                             [run["label"] for run in summary["runs"]] == RUN_LABELS and
                             all(run["passed"] for run in summary["runs"]) and
                             [mutation["id"] for mutation in summary["mutations"]] == [MUTATION])
        save()
    print(json.dumps({"passed": summary["passed"], "errors": summary["errors"],
                      "sources_restored": summary["sources_restored"],
                      "summary": str(output / "summary.json")}), flush=True)
    return 0 if summary["passed"] else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (ProofError, OSError, ValueError, KeyError, IndexError, TypeError) as error:
        print(f"negative controls: {error}", file=sys.stderr)
        sys.exit(1)
