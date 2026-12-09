#!/usr/bin/env python3
"""Keep BEP-named testlogs and convert each Go result without flattening execution identity.

bazel-go-test-events.py logs|events <leg output directory>
bazel-go-test-events.py outputs <leg output directory> <label>
bazel-go-test-events.py pack <leg output directory> <label> <staging directory>
bazel-go-test-events.py groups <leg output directory> <unit> <leg> <label>...

Logs retain testlogs/<configuration>/<original path below testlogs/>. Events are untimed
records of what ran, never live timelines. The one-config, unsharded, one-run, one-attempt
basename is unchanged; other results append --<configuration>, each on-disk run/shard directory,
and --attempt_<BEP attempt> when that target had retries. UNIT and LEG name the action invocation.
"""
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from urllib.parse import unquote, urlsplit
from collections import defaultdict
from decimal import Decimal, InvalidOperation
from datetime import datetime


class ResultRows(list):
    """One parse, indexed by the identities shared by producer and readers."""
    def __init__(self):
        super().__init__()
        self.by_label = defaultdict(list)
        self.summaries = {}
        self.by_execution = defaultdict(list)
        self.finish_us = None

    def append(self, row):
        super().append(row)
        self.by_label[row["identity"]["label"]].append(row)
        self.by_execution[result_key(row["identity"])[:4]].append(row)


def result_key(identity):
    key = (identity["label"], identity["configuration"]["id"],
           identity["run"], identity["shard"], identity["attempt"])
    if (any(not isinstance(value, str) or not value for value in key[:2])
            or any(type(value) is not int or value < 1 for value in key[2:])):
        raise ValueError("incomplete BEP configuration/run/shard/attempt identity: " + str(key))
    return key


def testlogs_path(value):
    """Configuration and original path, independent of runner/sandbox execroot prefixes."""
    uri = urlsplit(value)
    if uri.scheme not in ("", "file") or uri.netloc not in ("", "localhost"):
        raise ValueError("test output is not a local path: " + value)
    path = Path(unquote(uri.path))
    parts = path.parts
    split = len(parts) - 1 - parts[::-1].index("testlogs")
    if split < 2 or parts[split - 2] != "bazel-out":
        raise ValueError("test output has no bazel-out/<configuration>/testlogs path: " + value)
    relative = Path(*parts[split + 1:])
    if ".." in relative.parts:
        raise ValueError("test output escapes testlogs: " + value)
    return parts[split - 1], relative


def cpu_identity_matches(cpu, identity, result):
    """Bazel moves a failed attempt's original XML into test_attempts after the wrapper exits."""
    if cpu.get("target") != identity["label"]:
        return False
    for field, value in (("run", identity["run"]), ("shard", identity["shard"] - 1),
                         ("attempt", identity["attempt"])):
        if cpu.get(field) is not None and str(cpu[field]) != str(value):
            return False
    xml = testlogs_path(cpu["test_xml"])
    for output in result.get("testActionOutput", []):
        if output["name"] != "test.xml":
            continue
        config, relative = testlogs_path(output["uri"])
        if (config, relative) == xml:
            return True
        if (relative.parent.name == "test_attempts"
                and relative.name == f"attempt_{identity['attempt']}.xml"
                and (config, relative.parent.parent / "test.xml") == xml):
            return True
    return False


def events(path):
    """Strict event records for live timelines; native historical readers keep their decoder."""
    with path.open(encoding="utf-8") as handle:
        for line, raw in enumerate(handle, 1):
            event = json.loads(raw)
            if not raw.endswith("\n") or not isinstance(event, dict):
                raise ValueError(f"{path.name} record {line}: incomplete event object")
            yield event


def milliseconds_us(value):
    if type(value) is int and value >= 0:
        return value * 1000
    if isinstance(value, str) and value.isascii() and value.isdigit():
        return int(value) * 1000
    return None


def seconds_us(value):
    if type(value) not in (int, float, Decimal):
        return None
    try:
        number = Decimal(str(value))
        return number * 1000000 if number.is_finite() else None
    except InvalidOperation:
        return None


def attempt_start_us(result):
    if "testAttemptStartMillisEpoch" in result:
        return milliseconds_us(result["testAttemptStartMillisEpoch"])
    try:
        stamp = datetime.fromisoformat(result["testAttemptStart"].replace("Z", "+00:00"))
        return seconds_us(stamp.timestamp()) if stamp.tzinfo is not None else None
    except (KeyError, ValueError, TypeError, AttributeError, OverflowError):
        return None


def row_in_attempt(cpu, result, next_result, finish_us):
    """BEP start precedes setup; duration is process time, not a wall-clock end minus start."""
    start = seconds_us(cpu.get("start"))
    wall = seconds_us(cpu.get("wall_s"))
    attempt_start = attempt_start_us(result)
    duration = milliseconds_us(result.get("testAttemptDurationMillis"))
    if duration is None and "testAttemptDurationMillis" not in result:
        raw = result.get("testAttemptDuration")
        try:
            seconds = Decimal(raw[:-1]) if isinstance(raw, str) and raw.endswith("s") else None
        except InvalidOperation:
            seconds = None
        if seconds is not None and seconds.is_finite() and seconds >= 0:
            # Match the deprecated field's integer-millisecond precision, including zero.
            duration = int(seconds * 1000) * 1000
    if any(value is None for value in (start, wall, attempt_start, duration, finish_us)) or wall < 0:
        return False
    end = start + wall
    if start < attempt_start or wall > duration + 1000 or end >= finish_us + 1000:
        return False
    if next_result is not None:
        next_start = attempt_start_us(next_result)
        if next_start is None or next_start <= attempt_start or end >= next_start + 1000:
            return False
    return True


def capture_end_gap(cpu):
    start, wall = seconds_us(cpu.get("start")), seconds_us(cpu.get("wall_s"))
    capture_end = seconds_us(cpu.get("capture_end"))
    if capture_end is None:
        return "missing or invalid capture_end for live timeline"
    if start is None or wall is None or wall < 0 or capture_end < start + wall:
        return "capture_end precedes the binary end or the binary window is invalid"
    return None


def live_window_gap(cpu, result, first, terminal, eps=.001):
    """The converter starts before the binary and flushes its terminal event after wait4."""
    gap = capture_end_gap(cpu)
    if gap:
        return gap
    start, wall = seconds_us(cpu["start"]), seconds_us(cpu["wall_s"])
    capture_end = seconds_us(cpu["capture_end"])
    first, terminal = seconds_us(first), seconds_us(terminal)
    attempt_start = attempt_start_us(result)
    if (first is None or terminal is None or attempt_start is None or first < attempt_start
            or first > start + 1 or terminal < start + wall - seconds_us(eps)
            or terminal > capture_end + 1):
        return "live events lie outside the binary/capture execution window"
    return None


def valid_attempt_sequence(attempts):
    starts = [attempt_start_us(result) for _, result in sorted(attempts)]
    return all(start is not None for start in starts) and all(left < right for left, right in zip(starts, starts[1:]))


def matching_results(cpu, rows):
    """Bind full result identity using sequential attempts and the invocation's actual finish."""
    matches = []
    for row in rows.by_label.get(cpu.get("target"), []):
        identity, result = row["identity"], row["result"]
        if not cpu_identity_matches(cpu, identity, result):
            continue
        group = rows.by_execution[result_key(identity)[:4]]
        if not valid_attempt_sequence([(other["identity"]["attempt"], other["result"]) for other in group]):
            continue
        later = [other for other in group if other["identity"]["attempt"] > identity["attempt"]]
        following = min(later, key=lambda other: other["identity"]["attempt"])["result"] if later else None
        if row_in_attempt(cpu, result, following, rows.finish_us):
            matches.append(row)
    return matches

sys.dont_write_bytecode = True
SPEC = importlib.util.spec_from_file_location("go_cpu_exec", Path(__file__).with_name("go-cpu-exec.py"))
WRAPPER = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(WRAPPER)


def results(out):
    configured = set()
    rows = ResultRows()
    seen = set()
    with (out / "bep.json").open(encoding="utf-8") as handle:
        for line in handle:
            event = json.loads(line)
            identity = event.get("id", {})
            if "buildFinished" in identity:
                if rows.finish_us is not None:
                    raise ValueError("duplicate BEP buildFinished")
                finished = event.get("finished")
                if not isinstance(finished, dict):
                    raise ValueError("BEP buildFinished has no finished object")
                rows.finish_us = milliseconds_us(finished.get("finishTimeMillis"))
            if "testSummary" in identity:
                summary = identity["testSummary"]
                key = (summary["label"], (summary.get("configuration") or {}).get("id"))
                if key in rows.summaries:
                    raise ValueError("duplicate BEP testSummary: " + str(key))
                rows.summaries[key] = event["testSummary"]
            if "targetConfigured" in identity and event.get("configured", {}).get("targetKind") == "go_test rule":
                configured.add(identity["targetConfigured"]["label"])
            if "testResult" not in identity:
                continue
            result = identity["testResult"]
            key = result_key(result)
            if key in seen:
                raise ValueError("duplicate BEP testResult: " + str(key))
            seen.add(key)
            logs = [output for output in event["testResult"].get("testActionOutput", [])
                    if output["name"] == "test.log"]
            if len(logs) != 1:
                raise ValueError("missing or ambiguous BEP test.log: " + str(key))
            log = Path(unquote(urlsplit(logs[0]["uri"]).path))
            configuration, relative = testlogs_path(logs[0]["uri"])
            rows.append({"identity": result, "result": event["testResult"], "log": log,
                         "configuration": configuration, "relative": relative,
                         "copy": out / "testlogs" / configuration / relative})
    return configured, rows


def keep_logs(rows):
    copied = set()
    for row in rows:
        if not row["log"].is_file():
            continue
        source, destination = row["log"].parent, row["copy"].parent
        if destination in copied:
            continue
        shutil.copytree(source, destination, dirs_exist_ok=True, ignore_dangling_symlinks=True)
        copied.add(destination)

def event_filename(row, rows, unit, leg):
    """The untimed filename of one BEP-named result; rows includes all Go results of the leg."""
    identity = row["identity"]
    label = identity["label"]
    package, name = label[label.index("//") + 2:].split(":", 1)
    group = rows.by_label[label] if isinstance(rows, ResultRows) else [other for other in rows if other["identity"]["label"] == label]
    execution_dirs = [part for part in row["relative"].parts[len(Path(package).parts) + 1:-1]
                      if part.startswith(("run_", "shard_"))]
    retries = any(other["identity"].get("attempt", 1) > 1 for other in group)
    distinct = execution_dirs or retries or len({other["configuration"] for other in group}) > 1
    suffix = ""
    if distinct:
        suffix = "--" + "--".join([row["configuration"], *execution_dirs,
                                    *(["attempt_" + str(identity.get("attempt", 1))] if retries else [])])
    return f"bazel-{unit}-{leg}-{package.replace('/', '-')}-{name}{suffix}.jsonl"


def keep_events(configured, rows):
    selected = [row for row in rows if row["identity"]["label"] in configured]
    events = Path(os.environ["RUNNER_TEMP"]) / "go-test-events"
    if not selected:
        return
    events.mkdir(parents=True, exist_ok=True)
    outputs = set()
    go_bin = None
    for row in selected:
        label = row["identity"]["label"]
        if not row["copy"].is_file():
            raise ValueError("missing copied test.log: " + str(row["copy"]))
        package, _ = label[label.index("//") + 2:].split(":", 1)
        import_path = WRAPPER.bazel_import_path(package)
        if import_path is None:
            continue
        filename = event_filename(row, rows, os.environ["UNIT"], os.environ["LEG"])
        if filename in outputs:
            raise ValueError("BEP results map to the same event file: " + filename)
        outputs.add(filename)
        if go_bin is None:
            go_bin = shutil.which("go")
            if go_bin is None:
                raise RuntimeError("converting " + label + "/test.log requires go on PATH; run actions/setup-go before bazel-test")
        with row["copy"].open("rb") as source, (events / filename).open("wb") as output:
            subprocess.run([go_bin, "tool", "test2json", "-p", import_path], stdin=source,
                           stdout=output, check=True)


def final_attempts(rows, labels):
    """Last attempt per (label, configuration_id, run, shard) for matching labels."""
    latest = {}
    for row in rows:
        ident = row["identity"]
        label = ident.get("label", "")
        if label not in labels:
            continue
        config_id = (ident.get("configuration") or {}).get("id") or row["configuration"]
        key = (label, config_id, ident.get("run", 1), ident.get("shard", 1))
        attempt = ident.get("attempt", 1)
        if attempt >= latest.get(key, (-1, None))[0]:
            latest[key] = (attempt, row)
    return [row for _, (_, row) in sorted(latest.items(), key=lambda item: item[0])]


def selected_targets(out):
    labels = [line.strip() for line in (out / "targets.txt").read_text().splitlines() if line.strip()]
    if len(labels) != len(set(labels)) or any(not label.startswith("//") or ":" not in label or
                                             any(character.isspace() for character in label) for label in labels):
        raise ValueError("malformed or duplicate saved target selection: " + str(out / "targets.txt"))
    return labels


def print_outputs(rows, label, out, destination=None):
    selected = selected_targets(out)
    matching = [row for row in rows if row["identity"]["label"] == label]
    if label in selected and not matching:
        raise ValueError("selected target has no BEP result: " + label)
    if matching and label not in selected:
        raise ValueError("BEP result is absent from the saved selection: " + label)
    directories = []
    for row in matching:
        directory = row["copy"].with_suffix(".outputs")
        if not directory.is_dir():
            raise ValueError("target ran but its output directory is missing: " + str(directory))
        tarballs = sorted(directory.glob("*.tgz"))
        if not tarballs:
            raise ValueError("target ran but produced no .tgz: " + str(directory))
        if destination is not None:
            kept = destination / directory.relative_to(out / "testlogs")
            kept.mkdir(parents=True, exist_ok=True)
            for tarball in tarballs:
                shutil.copy2(tarball, kept / tarball.name)
            directory = kept
        if directory not in directories:
            directories.append(directory)
    for directory in directories:
        print(directory)


def groups(configured, rows, unit, leg, labels):
    go_rows = ResultRows()
    for row in rows:
        if row["identity"]["label"] in configured:
            go_rows.append(row)
    grouped = {}
    for row in final_attempts(go_rows, set(labels)):
        ident = row["identity"]
        config_id = (ident.get("configuration") or {}).get("id") or row["configuration"]
        key = (row["configuration"], config_id, ident.get("run", 1))
        entry = grouped.setdefault(key, {"configuration": row["configuration"], "configuration_id": config_id,
                                         "run": ident.get("run", 1), "labels": {}})
        entry["labels"].setdefault(ident["label"], []).append({
            "copy": str(row["copy"]),
            "event_file": event_filename(row, go_rows, unit, leg),
        })
    return {"groups": [grouped[k] for k in sorted(grouped)]}


def main():
    if len(sys.argv) < 3:
        raise SystemExit("usage: bazel-go-test-events.py logs|events|outputs|groups <leg output directory> ...")
    verb, out = sys.argv[1], Path(sys.argv[2])
    if verb in ("logs", "events"):
        if len(sys.argv) != 3:
            raise SystemExit(f"usage: bazel-go-test-events.py {verb} <leg output directory>")
        if not (out / "bep.json").is_file():
            return
        configured, rows = results(out)
        if verb == "logs":
            keep_logs(rows)
        else:
            keep_events(configured, rows)
    elif verb in ("outputs", "pack"):
        if len(sys.argv) != (5 if verb == "pack" else 4):
            raise SystemExit("usage: bazel-go-test-events.py outputs|pack <leg output directory> <label> [destination]")
        # A missing BEP is only an unreached pack when the saved selection proves that.
        if not (out / "bep.json").is_file():
            selected = selected_targets(out)
            if sys.argv[3] in selected:
                raise ValueError("selected pack target has no BEP: " + sys.argv[3])
            return
        _, rows = results(out)
        print_outputs(rows, sys.argv[3], out, Path(sys.argv[4]) if verb == "pack" else None)
    elif verb == "groups":
        if len(sys.argv) < 6:
            raise SystemExit("usage: bazel-go-test-events.py groups <leg output directory> <unit> <leg> <label>...")
        if not (out / "bep.json").is_file():
            print(json.dumps({"groups": []}))
            return
        configured, rows = results(out)
        print(json.dumps(groups(configured, rows, sys.argv[3], sys.argv[4], sys.argv[5:])))
    else:
        raise SystemExit("usage: bazel-go-test-events.py logs|events|outputs|groups <leg output directory> ...")

if __name__ == "__main__":
    main()
