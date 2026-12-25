#!/usr/bin/env python3

import difflib
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import xml.etree.ElementTree as ET
from urllib.parse import unquote, urlsplit


OUT = Path(os.environ.get("REGISTRY_ROUTE_OUT", "/work/registry"))
PREFIX = "//tools/moves/registry:"
TARGETS = [PREFIX + name for name in ("registry_test", "registry_fold_test", "registry_format_test")]
PATCH_CASE = "TestDeclaredRegistryReadsPatchesBaseFromThePack"
FOLD_CASE = "TestDeclaredRegistryTidiesAFoldFromTheDeclaredModules"
FORMAT_CASE = "TestDeclaredRegistryRegeneratesABazelFormatMapOnTheHeadsModuleGraph"
ROUTING_CASE = "TestRegistryTargetsTestEveryMap"
ASKS_ID = "20261201120000-asks"
FOLD_ID = "20261222120000-fold"
SHAPE_ID = "20261223120000-shape"
UNKNOWN_TARGET = PREFIX + "not_a_registry_target"
DECLARED = "tools/moves/registry/declared_test.go"
MAPS = "tools/moves/registry/declared_maps_test.go"
FORMAT = "tools/moves/registry/bazelformat_test.go"
BUILD = "tools/moves/registry/BUILD.bazel"
PROJECTOR = "tools/moves/internal/registryinputs/main.go"
CONTROLS = ["missing-tool", "missing-cache", "unknown-module", "missing-repository", "missing-patches-base",
            "empty-fold-cache", "format-to-none", "fold-to-ordinary", "rename-to-fold", "unknown-target",
            "unfiltered-comparison"]


def require(condition, message):
    if not condition:
        raise ValueError(message)


def emit(message):
    print(message, flush=True)
    with (OUT / "summary.txt").open("a") as handle:
        handle.write(message + "\n")


def save(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def result(phase, classification, code, witness):
    with (OUT / "results.tsv").open("a") as handle:
        handle.write(f"{phase}\t{classification}\t{code}\t{witness.replace(chr(9), ' ').replace(chr(10), ' ')}\n")
    emit(f"{phase}: {classification}; exit={code}; {witness}")


def replace_once(text, old, new):
    require(text.count(old) == 1, f"plant anchor occurs {text.count(old)} times: {old!r}")
    return text.replace(old, new, 1)


def function_replace(text, function, old, new):
    start = text.index("func " + function + "(")
    end = text.find("\nfunc ", start + 1)
    if end < 0:
        end = len(text)
    return text[:start] + replace_once(text[start:end], old, new) + text[end:]


def changes(root, control):
    edits = {}
    if control == "missing-tool":
        text = (root / BUILD).read_text()
        text = replace_once(text, '        "@com_github_bazelbuild_buildtools//buildifier",\n', "")
        text = replace_once(text, '        "LEGION_REGISTRY_BUILDIFIER": "$(rlocationpath @com_github_bazelbuild_buildtools//buildifier)",\n', "")
        edits[BUILD] = text
    elif control == "missing-cache":
        text = (root / BUILD).read_text()
        for line in ['        "LEGION_REGISTRY_GAZELLE_CACHE": "$(rlocationpath :gazelle_cache_disk_cache)",\n',
                     '        "LEGION_REGISTRY_GAZELLE_VENDOR": "$(rlocationpath :gazelle_cache_vendor)",\n']:
            text = replace_once(text, line, "")
        edits[BUILD] = text
    elif control == "unknown-module":
        lock = json.loads((root / "MODULE.bazel.lock").read_text())
        require(not any("/modules/rules_perl/" in url for url in lock["registryFileHashes"]),
                "rules_perl is already a declared input")
        anchor = '\tfiles := headTree(t, runfile(t, "LEGION_REGISTRY_BAZEL_TREE"))\n'
        edits[FORMAT] = replace_once((root / FORMAT).read_text(), anchor,
                                    anchor + '\tfiles["MODULE.bazel"] += "\\nbazel_dep(name = \\"rules_perl\\", version = \\"0.4.1\\")\\n"\n')
    elif control == "missing-repository":
        text = (root / FORMAT).read_text()
        text = replace_once(text, '\t"encoding/json"\n', '\t"encoding/base64"\n\t"encoding/hex"\n\t"encoding/json"\n')
        text = replace_once(text, '\t"slices"\n', '\t"slices"\n\t"strings"\n')
        anchor = '\tfiles := headTree(t, runfile(t, "LEGION_REGISTRY_BAZEL_TREE"))\n'
        plant = '''\tvar lock struct {
\t\tRegistryFileHashes map[string]*string `json:"registryFileHashes"`
\t}
\tif err := json.Unmarshal([]byte(files["MODULE.bazel.lock"]), &lock); err != nil {
\t\tt.Fatal(err)
\t}
\tremoved := 0
\tfor url, sum := range lock.RegistryFileHashes {
\t\tif sum == nil || !strings.HasPrefix(url, "https://bcr.bazel.build/modules/gazelle/") || !strings.HasSuffix(url, "/source.json") {
\t\t\tcontinue
\t\t}
\t\traw, err := os.ReadFile(filepath.Join(cache, "content_addressable", "sha256", *sum, "file"))
\t\tif err != nil {
\t\t\tt.Fatal(err)
\t\t}
\t\tvar source struct { Integrity string `json:"integrity"` }
\t\tif err := json.Unmarshal(raw, &source); err != nil {
\t\t\tt.Fatal(err)
\t\t}
\t\tif !strings.HasPrefix(source.Integrity, "sha256-") {
\t\t\tt.Fatalf("plant prerequisite: gazelle archive has non-sha256 integrity %q", source.Integrity)
\t\t}
\t\tdigest, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(source.Integrity, "sha256-"))
\t\tif err != nil {
\t\t\tt.Fatal(err)
\t\t}
\t\tif err := os.Remove(filepath.Join(cache, "content_addressable", "sha256", hex.EncodeToString(digest), "file")); err != nil {
\t\t\tt.Fatal(err)
\t\t}
\t\tremoved++
\t\tt.Logf("removed gazelle archive %s from the fixture's copy of the declared repository cache", hex.EncodeToString(digest))
\t}
\tif removed != 1 {
\t\tt.Fatalf("plant prerequisite: removed %d gazelle archives, want one", removed)
\t}
'''
        edits[FORMAT] = replace_once(text, anchor, anchor + plant)
    elif control == "missing-patches-base":
        edits[PROJECTOR] = replace_once((root / PROJECTOR).read_text(),
                                       '\t\t\t\tif patchesBase != "" {\n\t\t\t\t\tcommits[patchesBase] = true\n\t\t\t\t}\n', "")
    elif control == "empty-fold-cache":
        anchor = '\treport, err := compareProjectedTargets(t, out, "head", target)\n'
        edits[MAPS] = function_replace((root / MAPS).read_text(), FOLD_CASE, anchor,
                                      '\tdeclaredGo(t, t.TempDir())\n' + anchor)
    elif control in ("format-to-none", "fold-to-ordinary", "rename-to-fold", "unfiltered-comparison"):
        text = (root / DECLARED).read_text()
        if control == "format-to-none":
            text = function_replace(text, "registryTargetOf", '\t\treturn registryFormatTarget\n', '\t\treturn ""\n')
        elif control == "fold-to-ordinary":
            text = function_replace(text, "registryTargetOf", '\t\treturn registryFoldTarget\n', '\t\treturn registryTestTarget\n')
        elif control == "rename-to-fold":
            text = function_replace(text, "registryTargetOf",
                                    '\tcase m.Kind == manifest.ModuleMerge:\n\t\treturn registryFoldTarget\n',
                                    '\tcase m.Kind == manifest.ModuleMerge:\n\t\treturn registryFoldTarget\n\tcase m.Kind == manifest.FileRename:\n\t\treturn registryFoldTarget\n')
        else:
            text = function_replace(text, "compareDeclared",
                                    '\t\t\t\tif target != "" && registryTargetOf(move.Manifest) != target {\n\t\t\t\t\tcontinue\n\t\t\t\t}\n', "")
            require(text.count("check.CheckUneditedPaths(") == (root / DECLARED).read_text().count("check.CheckUneditedPaths("),
                    "the plant must not change CheckUneditedPaths")
        edits[DECLARED] = text
    elif control != "unknown-target":
        raise ValueError(f"unknown control {control!r}")
    return edits


def plant(root, control):
    checkout = Path(os.environ["GITHUB_WORKSPACE"]).resolve()
    require(root.resolve() == checkout and (checkout / ".git").exists(),
            "plants require the disposable checked-out GitHub source tree")
    directory = OUT / control
    directory.mkdir(parents=True, exist_ok=True)
    edits = changes(root, control)
    records, patch = [], []
    for name, after in edits.items():
        before = (root / name).read_text()
        require(before != after, f"plant does not change {name}")
        backup = directory / "original" / name
        backup.parent.mkdir(parents=True, exist_ok=True)
        backup.write_text(before)
        records.append({"path": name, "before_sha256": hashlib.sha256(before.encode()).hexdigest(),
                        "after_sha256": hashlib.sha256(after.encode()).hexdigest()})
        patch.extend(difflib.unified_diff(before.splitlines(keepends=True), after.splitlines(keepends=True),
                                          fromfile="a/" + name, tofile="b/" + name))
    save(directory / "plant.json", {"control": control, "files": records, "restored": False,
                                   "runtime_only": control == "unknown-target"})
    (directory / "plant.diff").write_text("".join(patch))
    for name, after in edits.items():
        (root / name).write_text(after)
    emit(f"{control}: installed one isolated plant; original files retained")


def restore(root, control):
    path = OUT / control / "plant.json"
    if not path.exists():
        return
    record = json.loads(path.read_text())
    if record["restored"]:
        return
    for item in record["files"]:
        current = (root / item["path"]).read_bytes()
        require(hashlib.sha256(current).hexdigest() == item["after_sha256"],
                f"refusing to overwrite unexpected changes to planted {item['path']}")
    for item in record["files"]:
        backup = OUT / control / "original" / item["path"]
        before = backup.read_bytes()
        require(hashlib.sha256(before).hexdigest() == item["before_sha256"], f"corrupt original {backup}")
        (root / item["path"]).write_bytes(before)
    record["restored"] = True
    save(path, record)
    emit(f"{control}: restored only the planted files; full diff and run artifacts retained")


def source_status(root, phase, control=""):
    root = root.resolve()
    directory = OUT / phase
    directory.mkdir(parents=True, exist_ok=True)
    status = subprocess.run(["git", "status", "--porcelain=v1", "--untracked-files=all", "-z"],
                            cwd=root, capture_output=True, check=True).stdout
    destination = directory / "source-status"
    with destination.open("xb") as stream:
        stream.write(status)
    if not control:
        require(not status, f"unexpected source changes at {phase}; see {destination}")
        return
    record = json.loads((OUT / control / "plant.json").read_text())
    expected = {item["path"]: item for item in record["files"]}
    entries = status.split(b"\0")
    actual = {}
    for entry in entries:
        if not entry:
            continue
        require(entry.startswith(b" M "), f"unexpected index, rename or untracked state at {phase}: {entry!r}")
        name = os.fsdecode(entry[3:])
        require(name not in actual, f"duplicate status path {name}")
        actual[name] = hashlib.sha256((root / name).read_bytes()).hexdigest()
    require(set(actual) == set(expected), f"changed paths differ from exact {control} plant at {phase}")
    for name, item in expected.items():
        require(actual[name] == item["after_sha256"], f"unexpected modification to planted {name} at {phase}")


def gate(phase):
    directory = OUT / phase
    for label in [*TARGETS, "//bazel/tools:git", "//bazel/sh:test_path_ci"]:
        paths = (directory / ("deps-" + label.split(":")[1] + ".txt")).read_text().splitlines()
        require(paths, f"empty deps query for {label}")
        bad = [path for path in paths if "pulumi" in path.lower() or "/go/gcp/compute" in path]
        emit(f"GATE {phase} {label}: {len(paths)} labels, {len(bad)} forbidden")
        require(not bad, f"no builds permitted: {label} reaches {bad}")


def normalize(label):
    return label.lstrip("@")


def structure():
    rules = {}
    for line in (OUT / "query.jsonl").read_text().splitlines():
        item = json.loads(line)
        if "rule" in item:
            rule = item["rule"]
            rules[normalize(rule["name"])] = rule
    require(PREFIX + "registry_native_test" not in rules, "registry_native_test still exists")
    forbidden = set("external no-cache no-remote-cache no-remote-cache-upload no-sandbox local requires-network manual merge-group-excluded ci-excluded ci-step graph-audit ci-shared-image ci-inner ci-service-inner".split())
    patterns = {
        "bazel": r"registry_head_bazel[^/]*//:bazel$|//bazel/tools:bazel(?:isk)?$",
        "buildozer": r"com_github_bazelbuild_buildtools//buildozer(?::buildozer)?$",
        "buildifier": r"com_github_bazelbuild_buildtools//buildifier(?::buildifier)?$",
        "modules": r"registry_inputs[^/]*//:modules$",
        "head_modules": r"//tools/moves/registry:head_modules$",
        "fold_modules": r"//tools/moves/internal/registryinputs:(?:fixture_modules|testdata/fold/)",
        "head_bazel": r"registry_head_bazel[^/]*//",
        "gazelle_cache": r"//tools/moves/registry:gazelle_cache",
    }
    records = {}
    def attrs(rule):
        return {item["name"]: item for item in rule.get("attribute", [])}
    def values(attributes, key):
        return attributes.get(key, {}).get("stringListValue", [])
    def hits(labels, kind):
        return [label for label in labels if re.search(patterns[kind], label)]
    inner = values(attrs(rules.get(PREFIX + "registry_test_inner", {})), "data")
    for label in TARGETS:
        require(label in rules, f"missing {label}")
        rule = rules[label]
        a = attrs(rule)
        tags = values(a, "tags")
        data = values(a, "data") + inner
        deps = (OUT / "initial-gate" / ("deps-" + label.split(":")[1] + ".txt")).read_text().splitlines()
        require(rule["ruleClass"].endswith("_test"), f"{label} is not a public test rule")
        require(a.get("size", {}).get("stringValue") == "small", f"{label} is not small")
        deadlines = [int(tag.split(":", 1)[1]) for tag in tags if tag.startswith("deadline:")]
        require(deadlines == [30] if label == TARGETS[0] else len(deadlines) == 1 and 0 < deadlines[0] <= 60,
                f"{label} has wrong deadline tags {deadlines}")
        require(not forbidden.intersection(tags), f"{label} has forbidden tags {forbidden.intersection(tags)}")
        if label == TARGETS[0]:
            for kind in patterns:
                require(not hits(data, kind) and not hits(deps, kind), f"ordinary target reaches forbidden {kind}")
        elif label == TARGETS[1]:
            for kind in ("modules", "fold_modules"):
                require(hits(data, kind), f"fold target does not declare {kind}")
            for kind in ("bazel", "buildozer", "buildifier"):
                require(not hits(data, kind) and not hits(deps, kind), f"fold target declares {kind}")
        else:
            for kind in ("bazel", "buildozer", "buildifier", "modules", "head_modules"):
                require(hits(data, kind), f"formatter target does not declare {kind}")
            for suffix in ("tree.tar", "repository_cache", "repository-cache.txt"):
                require(any(re.search(r"registry_head_bazel[^/]*//:" + re.escape(suffix) + r"$", entry) for entry in data),
                        f"formatter target does not declare {suffix}")
            for suffix in ("disk_cache", "vendor"):
                require(any(entry.endswith(PREFIX + "gazelle_cache_" + suffix) for entry in data), f"missing fill output {suffix}")
            require(len([tag for tag in tags if re.fullmatch(r"cpu:[1-9][0-9]*", tag)]) == 1, "formatter needs one CPU resource tag")
            require(len([tag for tag in tags if re.fullmatch(r"resources:memory:[1-9][0-9]*", tag)]) == 1, "formatter needs one memory resource tag")
        records[label] = {"rule_class": rule["ruleClass"], "size": "small", "deadlines": deadlines,
                          "tags": tags, "data": data, "env": a.get("env", {}).get("stringDictValue", [])}
        emit(f"STRUCT {label}: size=small deadlines={deadlines} tags={tags}")
    records["peak_coverage"] = {"status": "current fill observer and cold/warm formatter records required",
                                "historical_peak_reused": False}
    save(OUT / "structure.json", records)
    result("structure", "PASS", 0, "v52 target sizes, deadlines, forbidden tags and declared tools/data")


def read_events(path):
    events, errors = [], []
    if not path.exists():
        return events, [f"missing {path.name}"]
    for number, line in enumerate(path.read_text().splitlines(), 1):
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError as error:
            errors.append(f"{path.name}:{number}: {error}")
    return events, errors


def profile_actions(path):
    if not path.exists():
        return [], [f"missing {path.name}"]
    try:
        opener = gzip.open if path.suffix == ".gz" else open
        with opener(path, "rt") as handle:
            data = json.load(handle)
        events = data.get("traceEvents", []) if isinstance(data, dict) else data
        actions = []
        for event in events:
            if event.get("ph") != "X":
                continue
            args = event.get("args") or {}
            text = event.get("name", "") + " " + json.dumps(args, sort_keys=True)
            if "RegistryGazelleCache" in text or ("registry" in text and (event.get("cat") in ("action processing", "local action execution") or args.get("mnemonic") == "TestRunner")):
                actions.append({"category": event.get("cat"), "name": event.get("name"),
                                "wall_seconds": event.get("dur", 0) / 1e6, "args": args})
        return actions, []
    except (OSError, ValueError) as error:
        return [], [str(error)]


def collect(phase, execution_root, started, ended, arguments):
    directory = OUT / phase
    events, errors = read_events(directory / "bep.json")
    actions, profile_errors = profile_actions(directory / "profile.json.gz")
    errors.extend(profile_errors)
    exit_code = None
    try:
        exit_code = int((directory / "exit.txt").read_text())
    except (OSError, ValueError) as error:
        errors.append(f"missing or invalid current Bazel exit: {error}")
    attempts, summaries, copied = [], [], {}
    finished = []
    for event in events:
        identity = event.get("id", {})
        if "testResult" in identity:
            entry = {"identity": identity["testResult"], **event.get("testResult", {})}
            attempts.append(entry)
            label = normalize(entry["identity"]["label"])
            output = directory / "testlogs" / label.removeprefix("//").replace(":", "/")
            declared = {}
            for artifact in entry.get("testActionOutput", []):
                name = artifact.get("name")
                if name not in ("test.log", "test.xml"):
                    continue
                parsed = urlsplit(artifact.get("uri", ""))
                if name in declared:
                    errors.append(f"{label}: duplicate current-attempt artifact {name}")
                    continue
                if parsed.scheme != "file" or parsed.netloc:
                    errors.append(f"{label}: current-attempt {name} has no local file URI")
                    continue
                source = Path(unquote(parsed.path))
                try:
                    output.mkdir(parents=True, exist_ok=True)
                    with source.open("rb") as original, (output / name).open("xb") as destination:
                        shutil.copyfileobj(original, destination)
                except OSError as error:
                    errors.append(f"{label}: cannot read current-attempt {name}: {error}")
                    continue
                declared[name] = {"uri": artifact["uri"], "sha256": hashlib.sha256((output / name).read_bytes()).hexdigest()}
            if set(declared) != {"test.log", "test.xml"}:
                errors.append(f"{label}: current attempt lacks readable log/XML artifacts")
            copied[label] = declared
            emit(f"BEP {phase} {label}: status={entry.get('status')} cachedLocally={entry.get('cachedLocally', False)} execution={entry.get('executionInfo', {})} attempt_ms={entry.get('testAttemptDurationMillis')}")
        if "testSummary" in identity:
            summaries.append({"identity": identity["testSummary"], **event.get("testSummary", {})})
        if "finished" in event:
            finished.append(event["finished"])
    for action in actions:
        emit(f"PROFILE {phase} {json.dumps(action, sort_keys=True)}")
    save(directory / "evidence.json", {"exit": exit_code,
                                      "command_wall_seconds": float(ended) - float(started),
                                      "attempts": attempts, "summaries": summaries, "actions": actions,
                                      "finished": finished, "copied_testlogs": copied, "errors": errors,
                                      "peak": "action-scoped observer record is separate; no historical peak reused"})


def uncached_attempts(evidence, labels):
    require(not evidence["errors"], f"incomplete BEP/profile: {evidence['errors']}")
    require(any(item.get("overallSuccess") for item in evidence["finished"]) or evidence["exit"] != 0,
            "successful command lacks successful buildFinished")
    attempts = evidence["attempts"]
    require(len(attempts) == len(labels), f"expected one uncached attempt per target, found {len(attempts)}")
    require(sorted(normalize(item["identity"]["label"]) for item in attempts) == sorted(labels), "attempt labels differ from requested labels")
    for attempt in attempts:
        require(not attempt.get("cachedLocally", False) and not attempt.get("cachedRemotely", False), "cached test attempt is not evidence")
        info = attempt.get("executionInfo", {})
        require(info.get("strategy") == "linux-sandbox",
                f"test did not execute under the required Linux sandbox strategy: {info}")
        require("testAttemptDurationMillis" in attempt or "testAttemptDuration" in attempt, "attempt duration is absent")
    return attempts


def log_for(phase, label):
    directory = OUT / phase / "testlogs" / label.removeprefix("//").replace(":", "/")
    require((directory / "test.log").is_file(), f"missing full test.log for {label}")
    require((directory / "test.xml").is_file(), f"missing test.xml for {label}")
    ET.parse(directory / "test.xml")
    return (directory / "test.log").read_text(errors="replace")


def check_fixture_log(log, assigned, map_id):
    for label in TARGETS:
        selected = [line for line in log.splitlines() if label + " selected registry maps " in line]
        expected = "[" + map_id + "]" if label == assigned else "[]"
        require(any(line.endswith("selected registry maps " + expected) for line in selected),
                f"fixture lacks selection assertion log for {label}: want {expected}")


def positive(phase, labels):
    evidence = json.loads((OUT / phase / "evidence.json").read_text())
    code = evidence["exit"]
    try:
        require(code == 0, f"unplanted Bazel exited {code}")
        attempts = uncached_attempts(evidence, labels)
        require(all(attempt.get("status") == "PASSED" for attempt in attempts), "unplanted attempt did not pass")
        expected = {TARGETS[0]: ["TestRegistryMoves", ROUTING_CASE, PATCH_CASE],
                    TARGETS[1]: ["TestRegistryMoves", FOLD_CASE, "TestDeclaredRegistryTidiesAFoldWithNoRequirementFromNoModules"],
                    TARGETS[2]: ["TestRegistryMoves", FORMAT_CASE]}
        fixtures = {TARGETS[0]: ASKS_ID, TARGETS[1]: FOLD_ID, TARGETS[2]: SHAPE_ID}
        for label in labels:
            log = log_for(phase, label)
            require(not re.search(r"--- (FAIL|SKIP):", log), f"{label} holds a FAIL or SKIP line")
            for case in expected[label]:
                require(re.search(r"--- PASS: " + re.escape(case) + r"(?:\s|$)", log), f"missing PASS: {case}")
            require(label + " checked registry maps " in log, f"TestRegistryMoves does not name its own label {label}")
            check_fixture_log(log, label, fixtures[label])
            if label == TARGETS[2]:
                require(re.search(r"the nested Bazel reused [1-9][0-9]* actions from its private copy of the declared Gazelle disk cache", log),
                        "formatter fixture lacks a genuine supplied-cache hit observation")
            require(any(action["category"] == "action processing" and action["args"].get("mnemonic") == "TestRunner" and action["name"] == "Testing " + label
                        for action in evidence["actions"]),
                    f"no TestRunner profile action wall time for {label}")
            for line in log.splitlines():
                if "--- PASS:" in line or "selected registry maps" in line or "checked registry maps" in line:
                    emit(f"{phase} {label} {line}")
        strategies = sorted({attempt["executionInfo"]["strategy"] for attempt in attempts})
        result(phase, "PASS", code, f"uncached execution with recorded strategies {strategies}; required PASS lines, labels and nonempty fixture routing")
    except (ValueError, OSError, ET.ParseError) as error:
        result(phase, "UNPLANTED_FAILURE", code, str(error))
        raise


def negative(phase, label, case):
    evidence = json.loads((OUT / phase / "evidence.json").read_text())
    code = evidence["exit"]
    classification = "PREREQUISITE_FAILURE"
    try:
        require(code != 0, "control unexpectedly passed")
        require(code == 3, f"Bazel exited {code}, not its test-failure exit 3")
        attempts = uncached_attempts(evidence, [label])
        require(attempts[0].get("status") in ("FAILED", "TIMEOUT"), "no failed test attempt")
        log = log_for(phase, label)
        require(not re.search(r"--- SKIP:", log), "control skipped")
        require("=== RUN   " + case in log, f"intended case {case} did not start")
        require("plant prerequisite:" not in log, "fault plant itself failed")
        require(not re.search(r"exec:.*(?:git|go).*executable file not found|missing declared inputs|Bazel did not declare|unsupported.*--shallow|unknown flag", log),
                "a prerequisite failed before the intended refusal")
        failed = re.search(r"--- FAIL: " + re.escape(case) + r"(?:\s|$)", log)
        require(failed or phase == "missing-cache", "intended case did not fail")
        witness = ""
        if phase == "missing-tool":
            witness = "REFUSED [no-bazel-tool]: buildifier:"
            require(witness in log and "declared comparison of the bazel_format map =" in log, "no intended missing-buildifier refusal")
        elif phase == "missing-cache":
            timed_out = re.search(r"panic: test timed out after (\d+)s", log)
            deadline = "ran past its deadline of 60 s (setup and cleanup included)"
            require((timed_out and int(timed_out.group(1)) <= 60) or deadline in log or
                    (failed and "declared comparison of the bazel_format map =" in log and "bazel_format: bazel " in log),
                    "cache-removal control did not fail in the fixture or at its unchanged deadline")
            witness = timed_out.group(0) if timed_out else deadline if deadline in log else "declared comparison of the bazel_format map =; bazel_format: bazel"
        elif phase in ("unknown-module", "missing-repository"):
            module = "rules_perl" if phase == "unknown-module" else "gazelle"
            require("declared comparison of the bazel_format map =" in log, "comparison boundary not reached")
            match = re.search(r"Failed to download repository @@" + module + r"[^\n]*download is disabled", log)
            require(match, f"no offline refusal naming {module}")
            witness = match.group(0)
        elif phase == "missing-patches-base":
            require("declared comparison of the patches map =" in log and "REFUSED [bad-move-map]:" in log,
                    "no patches comparison refusal")
            match = re.search(r"patches_base [0-9a-f]{40} is not a commit of main", log)
            require(match, "no missing patches_base refusal")
            witness = match.group(0)
        elif phase == "empty-fold-cache":
            require("declared comparison of the fold =" in log and "go mod tidy: exit status 1" in log,
                    "empty cache failed outside the declared fold comparison")
            witness = "golang.org/x/tools/go/packages: module lookup disabled by GOPROXY=off"
            require(witness in log, "no offline refusal naming the required module")
        elif phase == "format-to-none":
            witness = "map 20261223000000-file_rename-bazel-format-true is tested by none of"
            require(witness in log, "routing test did not name the unassigned formatter map")
        elif phase == "fold-to-ordinary":
            witness = "map 20261223000000-module_merge-bazel-format-false folds modules, and " + TARGETS[0] + " tests it in place of " + TARGETS[1]
            require(witness in log, "routing test did not name the misassigned fold map")
        elif phase == "rename-to-fold":
            witness = "map 20261223000000-file_rename-bazel-format-false runs no native tool, and " + TARGETS[1] + " tests it in place of " + TARGETS[0]
            require(witness in log, "routing test did not name the misassigned rename map")
        elif phase == "unknown-target":
            witness = 'Bazel runs "' + UNKNOWN_TARGET + '" (TEST_TARGET), which is none of '
            require(witness in log, "unknown TEST_TARGET was not refused at checkDeclared")
            command = (OUT / phase / "command.sh").read_text()
            require("--run_under=//bazel/sh:test_path_ci" in command, "normal CI policy wrapper was not retained")
        elif phase == "unfiltered-comparison":
            witness = "declared comparison under " + TARGETS[1]
            require(any(witness in line and "Moves:[" + ASKS_ID + "]" in line and "want no selected maps or problems" in line for line in log.splitlines()),
                    "nonempty fixture did not detect its map selected under the wrong target")
        classification = "INTENDED_REFUSAL"
        result(phase, classification, code, witness)
        save(OUT / phase / "verdict.json", {"classification": classification, "case": case, "label": label, "exit": code, "witness": witness})
    except (ValueError, OSError, ET.ParseError) as error:
        if code == 0:
            classification = "UNEXPECTED_PASS"
        result(phase, classification, code, str(error))
        save(OUT / phase / "verdict.json", {"classification": classification, "case": case, "label": label, "exit": code, "error": str(error)})
        raise


def inventory(directory):
    items = []
    for path in sorted(directory.rglob("*")):
        info = path.lstat()
        if stat.S_ISDIR(info.st_mode):
            continue
        record = {"path": path.relative_to(directory).as_posix(), "size": info.st_size, "allocated_bytes": info.st_blocks * 512}
        if path.is_symlink():
            record["symlink"] = os.readlink(path)
        elif path.is_file():
            with path.open("rb") as handle:
                record["sha256"] = hashlib.file_digest(handle, "sha256").hexdigest()
        items.append(record)
    return {"entries": items, "files": sum("sha256" in item for item in items),
            "symlinks": sum("symlink" in item for item in items),
            "apparent_bytes": sum(item["size"] for item in items),
            "allocated_bytes": sum(item["allocated_bytes"] for item in items)}


def fill(execution_root):
    evidence = json.loads((OUT / "fill" / "evidence.json").read_text())
    require(not evidence["errors"], f"fill profile incomplete: {evidence['errors']}")
    actions = [action for action in evidence["actions"] if "RegistryGazelleCache" in json.dumps(action) and action["category"] == "action processing"]
    require(actions, "fill action has no measured RegistryGazelleCache action in its profile; a cache hit is not fill timing")
    outputs = {}
    candidates = list(Path(execution_root).glob("bazel-out/*/bin/tools/moves/registry/gazelle_cache.disk-cache"))
    require(len(candidates) == 1, f"expected one filled disk-cache output, got {candidates}")
    for suffix in ("disk-cache", "vendor"):
        directory = candidates[0].with_name("gazelle_cache." + suffix)
        require(directory.is_dir(), f"missing fill output {directory}")
        outputs[suffix] = inventory(directory)
        require(outputs[suffix]["entries"], f"empty fill output {directory}")
        emit(f"FILL output={directory} files={outputs[suffix]['files']} symlinks={outputs[suffix]['symlinks']} apparent_bytes={outputs[suffix]['apparent_bytes']} allocated_bytes={outputs[suffix]['allocated_bytes']}")
    observation = OUT / "fill-observation" / "summary.json"
    observed = json.loads(observation.read_text()) if observation.is_file() else None
    save(OUT / "fill" / "outputs.json", {"actions": actions, "outputs": outputs,
                                         "resource_observation": observed})
    require(observed is not None, "output inventory retained, but current action-scoped fill observation is incomplete")
    result("fill", "PASS", 0, "RegistryGazelleCache action timing, output inventory and current sampled action-resource record")


def git_path(execution_root):
    candidates = [(Path(execution_root) / line.strip()).absolute() for line in (OUT / "git-files.txt").read_text().splitlines()
                  if line.strip().endswith("/bin/git")]
    require(len(candidates) == 1 and candidates[0].is_file(), f"normal //bazel/tools:git did not yield one Git binary: {candidates}")
    print(candidates[0].resolve(strict=True))


def provenance(head, base, main, checkout, git):
    paths = [BUILD, DECLARED, MAPS, FORMAT, "tools/moves/registry/report_test.go", PROJECTOR,
             "tools/moves/internal/registryinputs/BUILD.bazel", "tools/moves/registry/inputs.bzl",
             "tools/moves/internal/sealedbazel/sealedbazel.go", "tools/moves/internal/gazellefill/main.go",
             "tools/moves/README.md", "bazel/tools/alpine-tools.lock.json", ".github/ci-tools.yaml", ".bazelrc"]
    records = {name: hashlib.sha256((Path(checkout) / name).read_bytes()).hexdigest() for name in paths}
    save(OUT / "provenance.json", {"head": head, "actual_merge_base": base, "fetched_main": main, "checkout": checkout,
                                   "declared_git_target": "//bazel/tools:git", "declared_git": git,
                                   "source_hashes": records, "controls_reused": [],
                                   "peak_measurement": "current action-scoped fill observer and cold/warm formatter records"})
    readme = (Path(checkout) / "tools/moves/README.md").read_text()
    start = readme.index("## Make a move")
    end = readme.index("## Take `main` forward", start)
    (OUT / "readme-map-test.txt").write_text(readme[start:end])
    emit(f"PROVENANCE head={head} merge_base={base} fetched_main={main} checkout={checkout}")


def finish(phase, code, restore_code):
    rows = []
    result_path = OUT / "results.tsv"
    if result_path.exists():
        for line in result_path.read_text().splitlines()[1:]:
            values = line.split("\t", 3)
            rows.append(dict(zip(("phase", "classification", "exit", "witness"), values)))
    if int(code) != 0 and not any(row["phase"] == phase for row in rows):
        rows.append({"phase": phase, "classification": "PREREQUISITE_FAILURE", "exit": str(code),
                     "witness": "route stopped before the intended check verdict; see retained phase logs"})
        result(phase, "PREREQUISITE_FAILURE", code, rows[-1]["witness"])
    completed = [row["phase"] for row in rows if row["classification"] == "INTENDED_REFUSAL"]
    qualified = {row["phase"] for row in rows if row["classification"] == "PASS"}
    required = {"structure", "ordinary-fold", "fill", "cold", "warm"}
    failed_path = OUT / "failed-groups.txt"
    failures = failed_path.read_text().splitlines() if failed_path.exists() else []
    observation_path = OUT / "fill-observation" / "summary.json"
    observation = json.loads(observation_path.read_text()) if observation_path.exists() else None
    status = {"exit": int(code), "last_phase": phase, "restore_exit": int(restore_code),
              "route_complete": (int(code) == 0 and int(restore_code) == 0 and phase == "complete"
                                 and sorted(completed) == sorted(CONTROLS) and required <= qualified
                                 and not failures and observation is not None),
              "controls_completed": completed, "controls_not_completed": [name for name in CONTROLS if name not in completed],
              "required_phases_not_qualified": sorted(required - qualified), "failed_groups": failures,
              "fill_resource_observation": observation, "historical_peak_reused": False,
              "results": rows}
    save(OUT / "status.json", status)
    emit("FINAL " + json.dumps(status, sort_keys=True))
    artifacts = []
    for path in sorted(OUT.rglob("*")):
        if path.is_file() and path.name != "artifact-inventory.json":
            artifacts.append({"path": str(path.relative_to(OUT)), "bytes": path.stat().st_size})
    save(OUT / "artifact-inventory.json", artifacts)
    return status["route_complete"]


def preflight(root):
    for name in CONTROLS:
        edits = changes(root, name)
        print(f"{name}: {len(edits)} exact source-file plant(s)")
    require("compareProjectedTargets" in (root / "tools/moves/registry/report_test.go").read_text(), "R's target-aware helper is absent")
    print("Prepared source anchors only; no native check or negative control was executed.")


def main():
    mode, *args = sys.argv[1:]
    if mode == "plant":
        plant(Path(args[0]), args[1])
    elif mode == "restore":
        restore(Path(args[0]), args[1])
    elif mode == "gate":
        gate(args[0])
    elif mode == "structure":
        structure()
    elif mode == "collect":
        collect(args[0], args[1], args[2], args[3], args[4:])
    elif mode == "positive":
        positive(args[0], args[1:])
    elif mode == "negative":
        negative(*args)
    elif mode == "fill":
        fill(args[0])
    elif mode == "source-status":
        source_status(Path(args[0]), args[1], args[2] if len(args) > 2 else "")
    elif mode == "git-path":
        git_path(args[0])
    elif mode == "provenance":
        provenance(*args)
    elif mode == "finish":
        raise SystemExit(0 if finish(*args) else 1)
    elif mode == "preflight":
        preflight(Path(args[0]))
    else:
        raise ValueError(f"unknown command {mode!r}")


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, ET.ParseError) as error:
        print(f"registry-evidence: {error}", file=sys.stderr)
        raise SystemExit(1)
