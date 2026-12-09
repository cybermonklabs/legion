#!/usr/bin/env python3
"""Keep BEP-named testlogs and convert each Go result without flattening execution identity.

bazel-go-test-events.py logs|events <leg output directory>
bazel-go-test-events.py outputs <leg output directory> <label>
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

sys.dont_write_bytecode = True
SPEC = importlib.util.spec_from_file_location("go_cpu_exec", Path(__file__).with_name("go-cpu-exec.py"))
WRAPPER = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(WRAPPER)


def results(out):
    configured = set()
    rows = []
    with (out / "bep.json").open(encoding="utf-8") as handle:
        for line in handle:
            event = json.loads(line)
            identity = event.get("id", {})
            if "targetConfigured" in identity and event.get("configured", {}).get("targetKind") == "go_test rule":
                configured.add(identity["targetConfigured"]["label"])
            if "testResult" not in identity:
                continue
            result = identity["testResult"]
            for output in event["testResult"].get("testActionOutput", []):
                if output["name"] != "test.log":
                    continue
                uri = urlsplit(output["uri"])
                if uri.scheme != "file" or uri.netloc not in ("", "localhost"):
                    continue
                log = Path(unquote(uri.path))
                parts = log.parts
                split = len(parts) - 1 - parts[::-1].index("testlogs")
                if split < 2 or parts[split - 2] != "bazel-out":
                    raise ValueError("BEP test.log has no bazel-out/<configuration>/testlogs path: " + str(log))
                configuration = parts[split - 1]
                relative = Path(*parts[split + 1:])
                rows.append({"identity": result, "log": log, "configuration": configuration,
                             "relative": relative, "copy": out / "testlogs" / configuration / relative})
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
    group = [other for other in rows if other["identity"]["label"] == label]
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
    rows = [row for row in rows if row["identity"]["label"] in configured and row["copy"].is_file()]
    events = Path(os.environ["RUNNER_TEMP"]) / "go-test-events"
    if not rows:
        return
    events.mkdir(parents=True, exist_ok=True)
    outputs = set()
    go_bin = None
    for row in rows:
        label = row["identity"]["label"]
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


def print_outputs(rows, label):
    seen = set()
    for row in final_attempts(rows, {label}):
        directory = row["copy"].with_suffix(".outputs")
        if directory.is_dir() and str(directory) not in seen:
            seen.add(str(directory))
            print(directory)


def print_groups(configured, rows, unit, leg, labels):
    go_rows = [row for row in rows if row["identity"]["label"] in configured]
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
    print(json.dumps({"groups": [grouped[k] for k in sorted(grouped)]}))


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
    elif verb == "outputs":
        if len(sys.argv) != 4:
            raise SystemExit("usage: bazel-go-test-events.py outputs <leg output directory> <label>")
        if not (out / "bep.json").is_file():
            return
        _, rows = results(out)
        print_outputs(rows, sys.argv[3])
    elif verb == "groups":
        if len(sys.argv) < 6:
            raise SystemExit("usage: bazel-go-test-events.py groups <leg output directory> <unit> <leg> <label>...")
        if not (out / "bep.json").is_file():
            print(json.dumps({"groups": []}))
            return
        configured, rows = results(out)
        print_groups(configured, rows, sys.argv[3], sys.argv[4], sys.argv[5:])
    else:
        raise SystemExit("usage: bazel-go-test-events.py logs|events|outputs|groups <leg output directory> ...")

if __name__ == "__main__":
    main()
