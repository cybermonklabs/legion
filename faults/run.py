#!/usr/bin/env python3
import argparse
import fcntl
import contextlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET


ANSI = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")
TEST_LITERAL = re.compile(r"\btest(?:\.(?:only|skip|each|todo))?\(\s*([\"'`])([^\n]*?)\1")
EACH_LITERAL = re.compile(r"\)\s*\(\s*([\"'`])([^\n]*?)\1")


def title_matches(title, wanted):
    title = normalized(title)
    parts = re.split(r"(\$\{[^}]*\}|%[sdifjo#$]|\$[A-Za-z_]\w*)", title)
    fixed = "".join(parts[::2]).strip()
    if len(fixed) < 4:
        return False
    pattern = "".join(re.escape(part) if index % 2 == 0 else ".+?"
                      for index, part in enumerate(parts))
    return bool(re.match("^" + pattern, wanted)) or title.startswith(wanted)


def normalized(text):
    return re.sub(r"\s+", " ", text.replace(" > ", " ")).strip()


def compact(text):
    return re.sub(r"\s+", "", text)


def package_root(tree):
    nested = tree / "packages" / "envoy-client"
    return nested if nested.is_dir() else tree


def source_path(tree, package, name):
    for base in (tree, package):
        candidate = (base / name).resolve()
        if candidate.is_relative_to(tree) and candidate.is_file():
            return candidate
    raise ValueError(f"source does not exist inside the tree: {name}")


def candidate_files(package, wanted, expected):
    leaf = normalized(wanted.split(" > ")[-1])
    candidates = []
    fallback = []
    case_prefix = re.search(r"\b[A-Z]{2}\d+:", leaf)
    for directory in (package / "src" / "__tests__", package / "test"):
        if not directory.is_dir():
            continue
        for path in sorted(set(directory.rglob("*.test.ts")) - {directory / "dispatch-http.test.ts"}):
            text = path.read_text()
            literals = [value for _, value in TEST_LITERAL.findall(text)]
            literals.extend(value for _, value in EACH_LITERAL.findall(text))
            named = any(title_matches(title, leaf) or title_matches(title, normalized(wanted))
                        for title in literals)
            if named:
                candidates.append(path)
            elif compact(expected) in compact(text) and (
                (case_prefix is not None and case_prefix.group(0) in text) or
                (case_prefix is None and leaf[:24] in normalized(text))
            ):
                fallback.append(path)
    if candidates or fallback:
        return candidates or fallback
    outer = f'describe("{wanted.split(" > ")[0]}"'
    return [path for path in sorted((package / "src" / "__tests__").rglob("*.test.ts"))
            if outer in path.read_text() and compact(expected) in compact(path.read_text())]


def command(package, files, report, pattern=None):
    args = ["bun", "test", "--timeout", os.environ.get("FAULT_TEST_TIMEOUT", "9000"), "--reporter=junit", f"--reporter-outfile={report}"]
    args.extend(str(path.relative_to(package)) for path in files)
    if pattern is not None:
        args.extend(["-t", pattern])
    env = {**os.environ, "NO_COLOR": "1", "FORCE_COLOR": "0"}
    try:
        with Path(os.environ.get("POD_LOCK", "/legion/scratch/tmp/role-docs/pod.lock")).open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            run = subprocess.run(args, cwd=package, env=env, text=True,
                                 stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=int(os.environ.get("FAULT_COMMAND_TIMEOUT", "60")))
        return run.returncode, ANSI.sub("", run.stdout)
    except subprocess.TimeoutExpired as error:
        output = error.stdout or b""
        if isinstance(output, bytes):
            output = output.decode(errors="replace")
        return 124, ANSI.sub("", output) + "\ncommand time limit (60 seconds)\n"
def testcases(report, package):
    if not report.is_file():
        return []
    result = []
    for case in ET.parse(report).iter("testcase"):
        if case.find("skipped") is not None:
            continue
        name = case.get("name", "")
        group = case.get("classname", "")
        result.append({"name": name, "full": normalized(f"{group} {name}"),
                       "file": (package / case.get("file", "")).resolve(), "node": case})
    return result


def matching(cases, wanted):
    wanted = normalized(wanted)
    if re.search(r"\$[a-z]\w*", wanted):
        form = re.compile("^" + ".+?".join(re.escape(part) for part in re.split(r"\$[a-z]\w*", wanted)))
        return [case for case in cases if form.match(case["full"])]
    exact = [case for case in cases if wanted in (normalized(case["name"]), case["full"])]
    return exact or [case for case in cases if case["full"].startswith(wanted) or
                    normalized(case["name"]).startswith(wanted)]


def assertion_failure(output, selected, expected, variants=False):
    errors = list(re.finditer(r"^error: (.*)$", output, re.MULTILINE))
    for error in errors:
        if not error.group(1).startswith("expect("):
            continue
        rest = output[error.start():]
        location = None
        for match in re.finditer(r"(?:\(|\s)([^\n()]+\.test\.ts):(\d+):(\d+)\)?", rest):
            if Path(match.group(1).strip()).resolve() == selected:
                location = match
                break
        if location is None:
            continue
        lines = selected.read_text().splitlines()
        line = int(location.group(2))
        source = "\n".join(lines)
        before = "\n".join(lines[:line])
        starts = list(re.finditer(r"\bexpect\s*\(", before))
        if not starts:
            continue
        start = starts[-1].start()
        next_start = re.search(r"\bexpect\s*\(", source[len(before):])
        stop = len(source) if next_start is None else len(before) + next_start.start()
        expression = source[start:stop]
        if compact(expected) not in compact(expression):
            if variants:
                continue
            return False, f"another assertion at {selected.name}:{line}: {lines[line - 1].strip()}"
        details = rest[:location.start()].strip()
        details = re.split(r"\n\s+at ", details)[0].strip()
        return True, f"{selected.name}:{line}: {lines[line - 1].strip()} — {details}"
    return False, "not an assertion at the named test's source: " + output.strip()[-1200:]


@contextlib.contextmanager
def planted(edits):
    originals = {path: path.read_bytes() for path, _, _ in edits}
    try:
        for path, old, new in edits:
            text = path.read_text()
            count = text.count(old)
            if count != 1:
                raise ValueError(f"{path}: from occurs {count} times")
            path.write_text(text.replace(old, new, 1))
        yield
    finally:
        for path, original in originals.items():
            path.write_bytes(original)


def cell(value):
    return str(value).replace("|", "\\|").replace("\n", " <br> ")


def main():
    parser = argparse.ArgumentParser(description="Plant one named session-mail fault at a time, restoring every source.")
    parser.add_argument("tree", type=Path)
    parser.add_argument("json", type=Path)
    parser.add_argument("filter", nargs="?", default="")
    args = parser.parse_args()
    tree = args.tree.resolve()
    package = package_root(tree)
    manifest = args.json.resolve()
    faults = json.loads(manifest.read_text())
    if not isinstance(faults, list):
        raise ValueError("the manifest must be a list")
    if args.filter:
        pattern = re.compile(args.filter)
        faults = [fault for fault in faults if pattern.search(f"{fault.get('case', '')} {fault.get('build', '')} {fault.get('test', '')}")]
    if not faults:
        raise ValueError("the filter selected no faults")
    results = []
    prepared = []
    all_files = set()
    for fault in faults:
        try:
            for field in ("case", "build", "edits", "test", "expects"):
                if field not in fault:
                    raise ValueError(f"missing {field}")
            if not fault["edits"] or not (fault["expects"] or "").strip():
                raise ValueError("edits and expects must not be empty")
            edits = []
            for edit in fault["edits"]:
                path = source_path(tree, package, edit["file"])
                count = path.read_text().count(edit["from"])
                if not edit["from"] or count != 1:
                    raise ValueError(f"{edit['file']}: from occurs {count} times")
                edits.append((path, edit["from"], edit["to"]))
            files = [source_path(tree, package, name) for name in fault.get("files") or []] or candidate_files(package, fault["test"], fault["expects"])
            if not files:
                raise ValueError(f"no test source matches {fault['test']!r}")
            prepared.append((fault, edits, files))
            all_files.update(files)
        except (KeyError, ValueError, OSError) as error:
            results.append({**fault, "found": False, "details": str(error)})
            print(f"NOT FOUND | {fault.get('case', '?')} | {fault.get('build', '?')} | {str(error).replace(chr(10), ' / ')}", flush=True)
    output_dir = Path(tempfile.mkdtemp(prefix=f"{manifest.stem}-run-", dir=Path(__file__).resolve().parent))
    baseline_cases = []
    baseline_ok = False
    if all_files:
        baseline = output_dir / "baseline.xml"
        status, output = command(package, sorted(all_files), baseline)
        (output_dir / "baseline.log").write_text(output)
        baseline_cases = testcases(baseline, package)
        baseline_ok = status == 0 and bool(baseline_cases) and not any(case["node"].find("failure") is not None for case in baseline_cases)
        if not baseline_ok:
            print("baseline did not pass; no fault is credited", flush=True)
            print(output, flush=True)
    for index, (fault, edits, candidates) in enumerate(prepared):
        found = False
        details = "baseline did not pass"
        if baseline_ok:
            try:
                matches = [case for case in matching(baseline_cases, fault["test"]) if case["file"] in candidates]
                variants = bool(fault.get("variants"))
                if len(matches) != 1 and not (variants and matches and len({case["file"] for case in matches}) == 1):
                    raise ValueError(f"test name resolves to {len(matches)} tests, needs exactly one: {[case['full'] for case in matches][:8]}")
                selected = matches[0]
                path = selected["file"]
                thrown = fault["expects"].startswith(("error: ", "SyntaxError: "))
                if not thrown and compact(fault["expects"]) not in compact(path.read_text()):
                    raise ValueError("expects does not occur in the test's source")
                report = output_dir / f"{index}.xml"
                pattern = "^(" + "|".join(re.escape(case["full"]) for case in matches) + ")$"
                with planted(edits):
                    status, output = command(package, [path], report, pattern)
                (output_dir / f"{index}.log").write_text(output)
                ran = [case for case in testcases(report, package) if case["full"] in {one["full"] for one in matches}]
                failed = [case for case in ran if case["node"].find("failure") is not None]
                if status == 0:
                    details = "the named test did not fail"
                elif status == 124 or "timed out after" in output:
                    details = "a time limit, not the named assertion"
                elif len(ran) != len(matches) or not failed:
                    details = "not an assertion: the named test did not fail (import, type, or runner error): " + output[-1200:]
                elif thrown:
                    found = f"\n{fault['expects']}\n" in output
                    details = f"{path.name} throws: {fault['expects']}" if found else "another failure: " + output[-1200:]
                else:
                    found, details = assertion_failure(output, path, fault["expects"], variants)
                if variants and found:
                    details = f"{len(failed)} of {len(matches)} variants; {details}"
            except (KeyError, ValueError, OSError, ET.ParseError) as error:
                details = str(error)
        row = {**fault, "found": found, "details": details}
        results.append(row)
        print(f"{'FOUND' if found else 'NOT FOUND'} | {fault['case']} | {fault['build']} | {details.replace(chr(10), ' / ')}", flush=True)
    found = sum(result["found"] for result in results)
    print(f"found {found}, not found {len(results) - found}", flush=True)
    table = ["| Case | Build | Change | Test | Assertion, expected and received / finding |", "|---|---|---|---|---|"]
    for result in results:
        change = "; ".join(f"{edit.get('file')}: {edit.get('from')} → {edit.get('to')}" for edit in result.get("edits", []))
        table.append("| " + " | ".join(cell(value) for value in (result.get("case"), result.get("build"), change, result.get("test"), result["details"])) + " |")
    text = "\n".join(table) + "\n"
    print(text)
    stem = manifest.stem + ("-filtered" if args.filter else "")
    table_path = manifest.parent / f"{stem}-results.md"
    table_path.write_text(text)
    (manifest.parent / f"{stem}-results.json").write_text(json.dumps({"tree": str(tree), "baseline_passed": baseline_ok, "found": found, "not_found": len(results) - found, "logs": str(output_dir), "results": results}, indent=2) + "\n")
    print(f"table: {table_path}\nlogs: {output_dir}", flush=True)
    return 0 if found == len(faults) else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (ValueError, OSError, json.JSONDecodeError) as error:
        print(f"run.py: {error}", file=sys.stderr)
        sys.exit(1)
