#!/usr/bin/env python3
import ast
import contextlib
from datetime import datetime, timezone
from decimal import Decimal
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


SOURCE = "9aa625b6c96cfc5e0fd6d6d4f5a149c4c7f84fa1"
TARGET = "//tools/moves/registry:gazelle_cache"
MNEMONIC = "RegistryGazelleCache"
INPUTS = "tools/moves/registry/inputs.bzl"
RESOURCE_FUNCTION = "_gazelle_cache_resources"
PROFILE_PROGRESS_PREFIX = "Filling the disk cache and vendor directory of the head's //:gazelle build for "
QUALIFIED = "externally-correlated-current-first-fill-sampled-only"
CLOCK_ALLOWANCE_NS = 100000000
LIMITS = [
    "External correlation qualifies current action identity and sampled scope, not complete true peaks or terminal CPU ownership.",
    "Observer final_accounted_seconds remains null; Bazel action user/system CPU is a separate standard action statistic.",
    "RSS/PSS are sums of readable selected members in non-atomic scans; complete-member samples are not complete-run peaks.",
    "Short-lived children, final-exit CPU increments, unread processes and intersample memory peaks can be absent.",
    "Own CPU highwaters are lower bounds; overlapping waited-inclusive estimates and optional eight-second windows are never added to them.",
    "Reservation is unchanged scheduling metadata, not an applied CPU or memory limit: four CPUs, 1478 decimal MB.",
    "The 100 ms time allowance covers clock pairing and millisecond rounding, not a sampling interval or an invented execution timestamp.",
    "Command lines and artifact correlation are not hostile-process attestation. No historical peak or whole-job RSS is substituted.",
    "First-fill order is supplied by the route's fresh output directory and unchanged sequencing; these artifacts cannot prove an action never ran before observation began.",
]


def require(condition, message):
    if not condition:
        raise ValueError(message)


def normalize_label(label):
    if isinstance(label, str) and label.startswith(("@//", "@@//")):
        return label[label.index("//"):]
    return label


def field(value, camel, snake=None, default=None):
    snake = snake or re.sub(r"(?<!^)(?=[A-Z])", "_", camel).lower()
    if camel in value and snake != camel and snake in value:
        require(value[camel] == value[snake], "conflicting protobuf field spellings: " + camel)
    return value.get(camel, value.get(snake, default))


def integer(value, name, minimum=0):
    require(not isinstance(value, bool) and isinstance(value, (str, int)), name + " must be an integer")
    require(re.fullmatch(r"-?[0-9]+", str(value)) is not None, name + " must be an integer")
    result = int(value)
    require(result >= minimum, name + " is below its permitted minimum")
    return result


def number(value, name):
    require(not isinstance(value, bool) and isinstance(value, (int, float)), name + " must be numeric")
    result = Decimal(str(value))
    require(result.is_finite() and result >= 0, name + " must be finite and nonnegative")
    return result


def duration_ns(value, name):
    if isinstance(value, str):
        require(re.fullmatch(r"[0-9]+(?:\.[0-9]{1,9})?s", value) is not None,
                name + " must be a nonnegative protobuf duration")
        return int(Decimal(value[:-1]) * 1000000000)
    require(isinstance(value, dict), name + " must be a protobuf duration")
    nanos = integer(value.get("nanos", 0), name + ".nanos")
    require(nanos < 1000000000, name + ".nanos is out of range")
    return integer(value.get("seconds", 0), name + ".seconds") * 1000000000 + nanos


def timestamp_ns(value, name):
    if isinstance(value, dict):
        seconds = integer(value.get("seconds", 0), name + ".seconds")
        nanos = integer(value.get("nanos", 0), name + ".nanos")
        require(nanos < 1000000000, name + ".nanos is out of range")
        return seconds * 1000000000 + nanos
    require(isinstance(value, str), name + " must be a protobuf timestamp")
    match = re.fullmatch(r"([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]{1,9}))?(Z|[+-][0-9]{2}:[0-9]{2})", value)
    require(match is not None, name + " must be an RFC3339 timestamp")
    base = datetime.fromisoformat(match[1] + ("+00:00" if match[3] == "Z" else match[3]))
    delta = base.astimezone(timezone.utc) - datetime(1970, 1, 1, tzinfo=timezone.utc)
    return (delta.days * 86400 + delta.seconds) * 1000000000 + int((match[2] or "").ljust(9, "0"))


def write_once(path, value):
    path = Path(path)
    require(not path.exists() and not path.is_symlink(), "refusing to replace artifact: " + str(path))
    temporary = None
    try:
        with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, prefix="." + path.name + ".", delete=False) as stream:
            temporary = Path(stream.name)
            json.dump(value, stream, indent=2, sort_keys=True, allow_nan=False)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.link(temporary, path)
    finally:
        if temporary is not None:
            temporary.unlink()


def checkout_source(checkout):
    head = subprocess.run(["git", "--no-optional-locks", "-C", str(checkout), "rev-parse", "HEAD"],
                          check=True, capture_output=True, text=True).stdout.strip()
    status = subprocess.run(["git", "--no-optional-locks", "-C", str(checkout), "status", "--porcelain=v1",
                             "--untracked-files=all", "-z"], check=True, capture_output=True).stdout
    return {"head": head, "clean": not status}


def source_reservation(text):
    tree = ast.parse(text, filename=INPUTS)
    functions = [node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == RESOURCE_FUNCTION]
    require(len(functions) == 1, "source must define exactly one " + RESOURCE_FUNCTION)
    body = functions[0].body
    require(len(body) == 1 and isinstance(body[0], ast.Return), "resource function must return one literal reservation")
    value = ast.literal_eval(body[0].value)
    require(isinstance(value, dict) and set(value) == {"cpu", "memory"}, "unexpected resource reservation fields")
    require(type(value["cpu"]) in (int, float) and type(value["memory"]) in (int, float)
            and value == {"cpu": 4, "memory": 1478}, "source reservation must remain cpu=4 memory=1478")
    actions = []
    for node in ast.walk(tree):
        if not isinstance(node, ast.Call) or not isinstance(node.func, ast.Attribute) or node.func.attr != "run":
            continue
        keywords = {item.arg: item.value for item in node.keywords}
        mnemonic = keywords.get("mnemonic")
        if isinstance(mnemonic, ast.Constant) and mnemonic.value == MNEMONIC:
            actions.append(keywords)
    require(len(actions) == 1, "source must declare exactly one RegistryGazelleCache run action")
    resource = actions[0].get("resource_set")
    require(isinstance(resource, ast.Name) and resource.id == RESOURCE_FUNCTION,
            "RegistryGazelleCache action does not use the source reservation function")
    return {"cpu": value["cpu"], "memory_MB": value["memory"], "memory_bytes": value["memory"] * 1000000}


def command_args(value):
    require(isinstance(value, list) and len(value) == 7 and all(
        isinstance(arg, str) and arg and "\0" not in arg for arg in value),
        "fill argv must contain exactly seven nonempty strings")
    require(Path(value[0]).name == "gazellefill", "argv[0] must be the fill executable, not a wrapper")
    require(all(not arg.startswith("-") for arg in value[1:]), "fill's six arguments must be positional")
    return value


def query_action(query):
    require(isinstance(query, dict), "aquery jsonproto must contain an object")
    actions = [item for item in query.get("actions", []) if item.get("mnemonic") == MNEMONIC]
    require(len(actions) == 1, "aquery must contain exactly one RegistryGazelleCache action")
    action = actions[0]
    target_id = field(action, "targetId")
    targets = [item for item in query.get("targets", []) if str(item.get("id")) == str(target_id)]
    require(len(targets) == 1 and normalize_label(targets[0].get("label")) == TARGET,
            "aquery action must belong to " + TARGET)
    args = command_args(action.get("arguments"))
    requirements = field(action, "executionInfo", default=[])
    require(isinstance(requirements, list) and all(isinstance(item, dict) and isinstance(item.get("key"), str)
            for item in requirements), "invalid aquery executionInfo")
    forbidden = [item["key"] for item in requirements if item["key"] in {"local", "no-sandbox", "requires-network"}]
    require(not forbidden, "action requests forbidden execution requirements: " + repr(forbidden))
    return {"command_args": args, "target_label": TARGET, "mnemonic": MNEMONIC,
            "action_key": field(action, "actionKey"), "configuration_id": field(action, "configurationId"),
            "aquery_target_label": targets[0]["label"], "execution_info": requirements}


def make_spec(checkout, aquery_path, output):
    checkout, aquery_path, output = Path(checkout).resolve(), Path(aquery_path).resolve(), Path(output)
    require(not output.exists() and not output.is_symlink(), "refusing to replace artifact: " + str(output))
    identity = checkout_source(checkout)
    require(identity.get("head") == SOURCE and identity.get("clean") is True,
            "spec requires the clean exact checkout source " + SOURCE)
    source = (checkout / INPUTS).read_bytes()
    reservation = source_reservation(source.decode("utf-8"))
    raw_query = aquery_path.read_bytes()
    action = query_action(json.loads(raw_query))
    spec = {"schema_version": 1, "source": SOURCE, "command_args": action["command_args"],
            "target_label": TARGET, "mnemonic": MNEMONIC, "reservation": reservation,
            "provenance": {"checkout": str(checkout), "checkout_source": identity,
                "reservation_source": INPUTS, "reservation_function": RESOURCE_FUNCTION,
                "reservation_source_sha256": hashlib.sha256(source).hexdigest(),
                "aquery_path": str(aquery_path), "aquery_sha256": hashlib.sha256(raw_query).hexdigest(),
                "aquery_format": "jsonproto", "aquery_expression": "mnemonic('RegistryGazelleCache', " + TARGET + ")",
                "action": action, "bazel_version": "8.9.0"}}
    write_once(output, spec)
    print(json.dumps(spec, sort_keys=True))
    return 0


class DigestReader(io.RawIOBase):
    def __init__(self, stream):
        self.stream, self.digest, self.count = stream, hashlib.sha256(), 0

    def readable(self):
        return True

    def readinto(self, buffer):
        count = self.stream.readinto(buffer)
        if count:
            self.digest.update(memoryview(buffer)[:count])
            self.count += count
        return count


@contextlib.contextmanager
def artifact_stream(path, report, compressed=False):
    path = Path(path)
    with path.open("rb") as raw:
        before = os.fstat(raw.fileno())
        reader = DigestReader(raw)
        try:
            with io.BufferedReader(reader) as buffered:
                binary = gzip.GzipFile(fileobj=buffered) if compressed else buffered
                with io.TextIOWrapper(binary, encoding="utf-8") as text:
                    yield text
            after = os.fstat(raw.fileno())
            require((before.st_size, before.st_mtime_ns) == (after.st_size, after.st_mtime_ns),
                    "artifact changed while reading: " + str(path))
        finally:
            report["artifacts"][str(path)] = {"bytes": before.st_size, "bytes_read": reader.count,
                "sha256": reader.digest.hexdigest(), "digest_complete": reader.count == before.st_size}


def reject_constant(value):
    raise ValueError("non-finite JSON constant: " + value)


def json_objects(stream, chunk_size=65536):
    tokens = re.compile(r'[{}"\\]')
    parts, depth, quoted, escaped = [], 0, False, False
    while True:
        chunk = stream.read(chunk_size)
        if not chunk:
            require(depth == 0, "truncated concatenated JSON object")
            return
        position = 0
        if escaped:
            position, escaped = 1, False
        start = 0 if depth else None
        while position < len(chunk):
            if depth == 0:
                while position < len(chunk) and chunk[position] in " \t\r\n":
                    position += 1
                if position == len(chunk):
                    break
                require(chunk[position] == "{", "concatenated JSON log must contain objects, not arrays or trailing text")
                start, depth, quoted = position, 1, False
                position += 1
            token = tokens.search(chunk, position)
            if token is None:
                position = len(chunk)
                break
            character, position = token.group(), token.end()
            if quoted:
                if character == "\\":
                    if position == len(chunk):
                        escaped = True
                    else:
                        position += 1
                elif character == '"':
                    quoted = False
            elif character == '"':
                quoted = True
            elif character == "{":
                depth += 1
            elif character == "}":
                depth -= 1
                if depth == 0:
                    parts.append(chunk[start:position])
                    value = json.loads("".join(parts), parse_constant=reject_constant)
                    require(isinstance(value, dict), "JSON log record must be an object")
                    parts.clear()
                    start = None
                    yield value
        if depth:
            parts.append(chunk[start:])


def read_object(path, report, compressed=False):
    with artifact_stream(path, report, compressed) as stream:
        value = json.load(stream, parse_constant=reject_constant)
    require(isinstance(value, dict), str(path) + " must contain a JSON object")
    return value


def read_text(path, report):
    with artifact_stream(path, report) as stream:
        return stream.read()


def validate_spec(spec, query, query_digest):
    require(spec.get("schema_version") == 1 and spec.get("source") == SOURCE,
            "current spec lacks the exact source identity")
    require(spec.get("mnemonic") == MNEMONIC and normalize_label(spec.get("target_label")) == TARGET,
            "current spec has the wrong action identity")
    require(spec.get("reservation") == {"cpu": 4, "memory_MB": 1478, "memory_bytes": 1478000000},
            "current spec changed the source reservation")
    require(command_args(spec.get("command_args")) == query["command_args"], "spec argv differs from current aquery")
    provenance = spec.get("provenance", {})
    require(provenance.get("aquery_sha256") == query_digest, "current aquery bytes differ from the spec provenance")
    require(provenance.get("action") == query, "spec action differs from current aquery")
    require(provenance.get("checkout_source", {}).get("head") == SOURCE
            and provenance["checkout_source"].get("clean") is True,
            "spec lacks exact clean-checkout provenance")
    require(provenance.get("reservation_source") == INPUTS
            and provenance.get("reservation_function") == RESOURCE_FUNCTION
            and re.fullmatch(r"[0-9a-f]{64}", provenance.get("reservation_source_sha256", "")) is not None,
            "spec lacks reservation source provenance")
    return spec


def read_spawn(path, report, spec):
    selected, count, records = None, 0, 0
    with artifact_stream(path, report) as stream:
        for spawn in json_objects(stream):
            records += 1
            if spawn.get("mnemonic") != MNEMONIC:
                continue
            count += 1
            if count == 1:
                selected = {key: field(spawn, key) for key in (
                    "mnemonic", "commandArgs", "targetLabel", "runner", "cacheHit", "status", "exitCode", "metrics")}
    report["execution_log"] = {"total_records": records, "fill_spawn_records": count, "spawn": selected}
    require(count == 1, "execution log must contain exactly one RegistryGazelleCache spawn")
    require(normalize_label(selected["targetLabel"]) == TARGET, "executed spawn has the wrong target")
    require(selected["commandArgs"] == spec["command_args"], "executed spawn argv differs from current spec")
    require(selected["runner"] == "linux-sandbox", "fill spawn was not actually run by linux-sandbox")
    require(selected["cacheHit"] is False, "fill spawn is cached or lacks explicit cache-hit evidence")
    require(selected["status"] == "" and integer(selected["exitCode"], "spawn exitCode") == 0,
            "fill spawn did not succeed")
    return selected


def bep_time(value, modern, legacy):
    time = field(value, modern)
    return timestamp_ns(time, modern) if time is not None else integer(field(value, legacy), legacy) * 1000000


def read_bep(path, report):
    started, finished, metrics, commits = [], [], [], []
    with artifact_stream(path, report) as stream:
        for event in json_objects(stream):
            if "started" in event:
                started.append(event["started"])
            if "finished" in event:
                finished.append(event["finished"])
            if "buildMetrics" in event or "build_metrics" in event:
                summary = field(field(event, "buildMetrics"), "actionSummary", default={})
                metrics.extend(item for item in field(summary, "actionData", default=[]) if item.get("mnemonic") == MNEMONIC)
            if "buildMetadata" in event or "build_metadata" in event:
                metadata = field(event, "buildMetadata").get("metadata", {})
                if "COMMIT_SHA" in metadata:
                    commits.append(metadata["COMMIT_SHA"])
            completed_id = field(event.get("id", {}), "targetCompleted", default={})
            if normalize_label(completed_id.get("label")) == TARGET and "completed" in event:
                require(event["completed"].get("success") is True, "BEP fill target did not complete successfully")
    report["bep"] = {"started": started, "finished": finished, "mnemonic_action_data": metrics, "source_metadata": commits}
    require(len(started) == len(finished) == len(metrics) == 1, "BEP needs one current build start, finish and fill mnemonic metric")
    start, finish, action = started[0], finished[0], metrics[0]
    require(start.get("command") == "build" and start.get("uuid"), "BEP does not identify one build invocation")
    require(field(start, "buildToolVersion") == "8.9.0", "BEP build must use pinned Bazel 8.9.0")
    exit_code = field(finish, "exitCode")
    success = (integer(exit_code.get("code", 0), "BEP build exit") == 0 if isinstance(exit_code, dict)
               else field(finish, "overallSuccess") is True)
    require(success, "current BEP build did not succeed")
    require(commits == [SOURCE], "BEP lacks the unique current COMMIT_SHA source metadata")
    require(integer(field(action, "actionsExecuted"), "BEP mnemonic actionsExecuted") == 1,
            "BEP mnemonic must report exactly one executed fill action")
    user = duration_ns(field(action, "userTime"), "BEP action userTime")
    system = duration_ns(field(action, "systemTime"), "BEP action systemTime")
    start_ns, finish_ns = bep_time(start, "startTime", "startTimeMillis"), bep_time(finish, "finishTime", "finishTimeMillis")
    require(finish_ns > start_ns, "BEP build timestamps are not ordered")
    return {"uuid": start["uuid"], "start_ns": start_ns, "finish_ns": finish_ns, "action": action,
            "user_cpu_seconds": user / 1e9, "system_cpu_seconds": system / 1e9}


def read_profile(path, report, bep):
    data = read_object(path, report, compressed=True)
    metadata = data.get("otherData", {})
    require(metadata.get("build_id") == bep["uuid"], "profile build_id differs from current BEP invocation")
    version = metadata.get("bazel_version")
    require(isinstance(version, str) and re.search(r"(?:^| )8\.9\.0$", version) is not None,
            "profile does not identify pinned Bazel 8.9.0")
    matches = []
    for event in data.get("traceEvents", []):
        if event.get("ph") != "X" or event.get("cat") != "action processing":
            continue
        args = event.get("args") or {}
        if args.get("mnemonic") == MNEMONIC or MNEMONIC in event.get("name", ""):
            matches.append(event)
    report["profile"] = {"metadata": metadata, "fill_action_events": matches}
    require(len(matches) == 1, "profile must contain exactly one executed fill action-processing event")
    event = matches[0]
    args = event.get("args") or {}
    require(args.get("mnemonic") == MNEMONIC, "profile fill action has the wrong mnemonic")
    name = event.get("name", "")
    progress_target = None
    if isinstance(name, str) and name.startswith(PROFILE_PROGRESS_PREFIX):
        progress_target = normalize_label(name[len(PROFILE_PROGRESS_PREFIX):])
        require(progress_target == TARGET, "profile source-owned progress message has a wrong or ambiguous target suffix")
    if "target" in args:
        require(normalize_label(args["target"]) == TARGET, "profile fill action has the wrong explicit target")
        target_source = "args.target"
    else:
        require(progress_target == TARGET, "profile fill action lacks an exact target or source-owned progress message")
        target_source = "source-owned-progress-message"
    report["profile"]["target_binding"] = {"target_label": TARGET, "source": target_source}
    require(number(event.get("dur"), "profile action duration") > 0, "profile fill action has no positive duration")
    number(event.get("ts"), "profile action timestamp")
    return event


def matches_seed(argv, declared):
    return (isinstance(argv, list) and len(argv) == 7 and argv[1:] == declared[1:]
            and isinstance(argv[0], str) and (argv[0] == declared[0] or argv[0].endswith("/" + declared[0].lstrip("/"))))


def process_identity(row):
    return (integer(row.get("pid"), "process pid", 1), integer(row.get("startticks"), "process startticks"))


def read_observer(path, report, spec, summary, ready):
    require(summary.get("status") == "scope-qualified-sampled-observation", "observer did not qualify its local sampled scope")
    require(not summary.get("failures") and not summary.get("incomplete_reasons") and not summary.get("runtime_error"),
            "observer has failures, incomplete reasons or a runtime error")
    for key, expected in (("source", SOURCE), ("target_label", TARGET), ("mnemonic", MNEMONIC)):
        actual = normalize_label(summary.get(key)) if key == "target_label" else summary.get(key)
        require(actual == expected, "observer summary has wrong " + key)
    require(summary.get("raw_jsonl") == "fill-resources.raw.jsonl", "observer summary names a different raw stream")
    cpu = summary.get("cpu", {})
    require(cpu.get("final_accounted_seconds", "missing") is None and cpu.get("terminal_accounting_complete") is False,
            "observer cannot claim terminal CPU ownership")
    require(summary.get("external_correlation", {}).get("status") == "required-not-performed",
            "local observer summary must not claim external correlation")
    seeds, observations = summary.get("seed_identities", []), summary.get("seed_observations", [])
    require(len(seeds) == len(observations) == 1 and observations[0].get("identity") == seeds[0],
            "observer must identify one unique seed")
    seed, observation = tuple(seeds[0]), observations[0]
    require(matches_seed(observation.get("argv"), spec["command_args"]), "observer seed argv differs from current spec")
    require(observation.get("wrapper_identities") or (
        observation.get("pid_namespace") and observation["pid_namespace"] != summary.get("method", {}).get("host_pid_namespace")),
        "seed lacks observed sandbox ancestry or a distinct PID namespace")
    stop = summary.get("scope_at_stop", {})
    require(stop.get("status") == "no-live-tracked-identity-observed" and not stop.get("live_member_identities")
            and not stop.get("unreadable_identities") and stop.get("terminal_exits_observed") is False,
            "observer stop scope is incomplete or claims terminal exits")
    require(ready.get("status") == "ready" and ready.get("raw_jsonl") == "fill-resources.raw.jsonl", "observer lacks readiness evidence")
    own, inclusive, seed_cpu, found_seeds = {}, {}, {}, set()
    memory = {key: {"sampled_peak_bytes": None, "complete_member_sampled_peak_bytes": None,
        "complete_samples": 0, "partial_samples": 0, "observed_member_reads": 0, "missing_member_reads": 0}
        for key in ("rss", "pss")}
    samples, active, stops, clock_offsets, first, last, last_live = 0, 0, 0, [], None, None, None
    previous_end, method, stop_record = None, None, None
    with artifact_stream(path, report) as stream:
        for index, record in enumerate(json_objects(stream)):
            if index == 0:
                require(record.get("type") == "method" and record.get("schema_version") == 1, "raw observer stream lacks its method record")
                method = record
                require(method == summary.get("method") and method.get("spec") == spec, "raw method, summary method and current spec differ")
                require(method.get("reservation") == spec["reservation"], "raw method changed the reservation")
                require(ready.get("observer_identity") == method.get("observer_identity"), "ready observer identity differs from raw method")
                tick = integer(method.get("clock_ticks_per_second"), "observer clock ticks", 1)
                start_mono = integer(method.get("observer_start_monotonic_ns"), "observer start monotonic")
                boundary = number(method.get("observer_start_boot_ticks"), "observer start boot ticks")
                require(integer(seed[1], "seed startticks") > boundary, "seed was not born strictly after observer boundary")
                require(integer(ready.get("ready_monotonic_ns"), "observer ready time") >= start_mono, "ready time predates observer start")
                continue
            require(record.get("type") == "sample", "observer raw stream has an error or unknown record")
            require(stops == 0, "observer raw stream has records after its stop scan")
            samples += 1
            begin = integer(record.get("scan_start_monotonic_ns"), "scan begin")
            end = integer(record.get("scan_end_monotonic_ns"), "scan end")
            wall = integer(record.get("wall_time_ns"), "sample realtime")
            require(start_mono <= begin <= end and (previous_end is None or begin >= previous_end), "observer scans are not time ordered")
            previous_end = end
            clock_offsets.append(wall - begin)
            processes = record.get("processes")
            require(isinstance(processes, list), "observer sample lacks process rows")
            selected = [row for row in processes if row.get("role") == "action"]
            require(len({process_identity(row) for row in selected}) == len(selected), "duplicate identity in a raw sample")
            active += bool(selected)
            for row in processes:
                key = process_identity(row)
                if matches_seed(row.get("argv"), spec["command_args"]) and row.get("role") == "action":
                    found_seeds.add(key)
                if key == seed and row.get("role") == "action":
                    mono = integer(row.get("stat_read_monotonic_ns"), "seed stat observation time")
                    require(begin <= mono <= end, "seed stat observation lies outside its scan")
                    moment = {"monotonic_ns": mono, "realtime_ns": wall + mono - begin}
                    if first is None:
                        first = moment
                    last = moment
                    if row.get("state") not in {"Z", "X", "x"} and row.get("memory_identity_recheck") != "unreadable-or-changed":
                        require(matches_seed(row.get("argv"), spec["command_args"]), "live seed argv changed")
                        last_live = moment
            for row in selected:
                key = process_identity(row)
                require(key != tuple(method["observer_identity"]), "observer included itself in action resources")
                own_ticks = integer(row.get("utime_ticks"), "utime") + integer(row.get("stime_ticks"), "stime")
                inclusive_ticks = own_ticks + integer(row.get("cutime_ticks"), "cutime") + integer(row.get("cstime_ticks"), "cstime")
                own[key] = max(own.get(key, 0), own_ticks)
                inclusive[key] = max(inclusive.get(key, 0), inclusive_ticks)
                if key == seed:
                    seed_cpu[key] = max(seed_cpu.get(key, 0), inclusive_ticks)
            aggregate = record.get("aggregate", {})
            require(aggregate.get("members") == len(selected), "raw aggregate member count differs from process rows")
            for key, value in (("own_highwater_ticks", sum(own.values())),
                               ("inclusive_overlapping_highwater_ticks", sum(inclusive.values())),
                               ("action_seed_inclusive_highwater_ticks", sum(seed_cpu.values()))):
                require(aggregate.get(key) == value, "raw CPU aggregate differs from selected process rows: " + key)
            for kind, values in memory.items():
                present = [integer(row[kind + "_bytes"], kind + " bytes") for row in selected if row.get(kind + "_bytes") is not None]
                missing, total = len(selected) - len(present), sum(present) if present else None
                require(aggregate.get(kind + "_observed_bytes") == total
                        and aggregate.get(kind + "_missing_members") == missing, "raw memory aggregate differs from process rows: " + kind)
                values["observed_member_reads"] += len(present)
                values["missing_member_reads"] += missing
                if selected:
                    values["partial_samples" if missing else "complete_samples"] += 1
                    if not missing:
                        prior = values["complete_member_sampled_peak_bytes"]
                        values["complete_member_sampled_peak_bytes"] = max(prior or 0, total)
                if total is not None:
                    values["sampled_peak_bytes"] = max(values["sampled_peak_bytes"] or 0, total)
            if record.get("stop_sample") is True:
                stops += 1
                stop_record = record.get("scope_at_stop")
    require(method is not None and first is not None and last_live is not None, "raw observer stream lacks a live current seed observation")
    require(found_seeds == {seed}, "raw observer stream does not contain one unique exact-argv selected seed")
    require(samples == summary.get("scan_count") and active == summary.get("active_samples"), "observer summary sample counts differ from raw stream")
    require(stops == 1 and stop_record == stop, "observer summary stop scope differs from raw stop scan")
    require(observation.get("first_observed_monotonic_ns") == first["monotonic_ns"], "seed first observation differs between raw and summary")
    identities = [item for item in summary.get("identity_observations", []) if item.get("identity") == list(seed)]
    require(len(identities) == 1 and identities[0].get("first_observed_monotonic_ns") == first["monotonic_ns"]
            and identities[0].get("last_observed_monotonic_ns") == last["monotonic_ns"], "seed lifetime differs between raw and summary")
    require(max(clock_offsets) - min(clock_offsets) <= CLOCK_ALLOWANCE_NS,
            "observer realtime/monotonic offset changed beyond the documented time allowance")
    for kind, values in memory.items():
        actual = summary.get("memory", {}).get(kind, {})
        require(all(actual.get(key) == value for key, value in values.items()), "observer summary memory differs from raw samples: " + kind)
        for unit, divisor in (("MiB", 1048576), ("MB", 1000000)):
            key = "sampled_peak_" + unit
            if key in actual:
                peak = values["sampled_peak_bytes"]
                require(actual[key] == (None if peak is None else peak / divisor),
                        "observer summary memory unit conversion differs from raw samples: " + key)
    require((memory["rss"]["sampled_peak_bytes"] or 0) > 0, "no positive current sampled RSS")
    for name, values in (("own_highwater_seconds_lower_bound", own),
                         ("inclusive_overlapping_highwater_seconds_estimate", inclusive),
                         ("action_seed_inclusive_highwater_seconds_estimate", seed_cpu)):
        actual = number(cpu.get(name), name)
        require(abs(actual - Decimal(sum(values.values())) / tick) <= Decimal("0.000000001"),
                "observer CPU summary differs from raw highwaters: " + name)
    report["observer"] = {"local_status": summary["status"], "seed_identity": list(seed),
        "seed_observation": observation, "samples": samples, "active_samples": active,
        "first_seed_observation": first, "last_seed_observation": last, "last_live_seed_observation": last_live,
        "observed_live_seed_span_seconds": (last_live["monotonic_ns"] - first["monotonic_ns"]) / 1e9,
        "clock_offset_spread_ns": max(clock_offsets) - min(clock_offsets), "scope_at_stop": stop}
    return {"first": first["realtime_ns"], "last_live": last_live["realtime_ns"],
            "observer_start_realtime_ns_estimate": method["observer_start_monotonic_ns"] + clock_offsets[0]}


def correlate_times(report, spawn, bep, observed):
    windows, gaps = [], []
    metrics = spawn.get("metrics") or {}
    start = field(metrics, "startTime")
    wall = field(metrics, "executionWallTime")
    start_ns = timestamp_ns(start, "spawn startTime") if start is not None else None
    wall_ns = duration_ns(wall, "spawn executionWallTime") if wall is not None else None
    if start_ns is not None and wall_ns is not None and wall_ns > 0:
        windows.append({"source": "execution-log startTime + executionWallTime", "start_ns": start_ns,
                        "end_ns": start_ns + wall_ns})
    else:
        gaps.append("Execution log has no positive startTime + executionWallTime pair; the BEP action envelope is the pinned-schema equivalent when present.")
    action = bep["action"]
    first, last = field(action, "firstStartedMs"), field(action, "lastEndedMs")
    first_ns = integer(first, "firstStartedMs") * 1000000 if first is not None else None
    last_ns = integer(last, "lastEndedMs") * 1000000 if last is not None else None
    if first_ns is not None and last_ns is not None and last_ns > first_ns > 0:
        windows.append({"source": "BEP one-action firstStartedMs + lastEndedMs", "start_ns": first_ns,
                        "end_ns": last_ns})
    else:
        gaps.append("BEP mnemonic lacks a positive action-time envelope; execution-log start plus wall is sufficient when present.")
    report["time_correlation"] = {"windows": windows, "nonblocking_schema_gaps": gaps,
        "execution_start_ns": start_ns, "execution_wall_ns": wall_ns,
        "clock_allowance_ns": CLOCK_ALLOWANCE_NS, "profile_time_origin_used_as_execution_start": False}
    require(windows, "missing current execution-time correlation: neither spawn start+wall nor BEP action envelope exists")
    if start_ns is not None:
        require(bep["start_ns"] - CLOCK_ALLOWANCE_NS <= start_ns <= observed["first"] + CLOCK_ALLOWANCE_NS,
                "execution-log startTime is outside the current build or after the observed seed")
    for window in windows:
        require(bep["start_ns"] - CLOCK_ALLOWANCE_NS <= window["start_ns"] < window["end_ns"] <= bep["finish_ns"] + CLOCK_ALLOWANCE_NS,
                window["source"] + " lies outside the current BEP build")
        require(window["start_ns"] - CLOCK_ALLOWANCE_NS <= observed["first"] <= observed["last_live"] <= window["end_ns"] + CLOCK_ALLOWANCE_NS,
                "observed seed first time/lifetime lies outside " + window["source"])
        window["first_seed_delay_seconds"] = (observed["first"] - window["start_ns"]) / 1e9
        window["last_live_seed_to_end_seconds"] = (window["end_ns"] - observed["last_live"]) / 1e9
    require(observed["observer_start_realtime_ns_estimate"] <= bep["start_ns"] + CLOCK_ALLOWANCE_NS,
            "observer did not start before the current build")
    report["time_correlation"]["status"] = "current-execution-interval-matched"


def verify(fill_directory, observer_directory, bazel_exit, observer_exit):
    fill, observer = Path(fill_directory).resolve(), Path(observer_directory).resolve()
    require(observer.is_dir(), "observer directory does not exist")
    correlation, qualified = observer / "correlation.json", observer / "summary.json"
    for path in (correlation, qualified):
        require(not path.exists() and not path.is_symlink(), "refusing to replace artifact: " + str(path))
    report = {"schema_version": 1, "status": "not-qualified", "source": SOURCE, "target_label": TARGET,
        "mnemonic": MNEMONIC, "fill_directory": str(fill), "observer_directory": str(observer),
        "artifacts": {}, "gaps": [], "limits": LIMITS, "historical_peak_reused": False,
        "complete_true_peak": False, "terminal_cpu_ownership_complete": False}

    def attempt(name, function):
        try:
            return function()
        except (OSError, EOFError, ValueError, TypeError, KeyError, IndexError, AttributeError, OverflowError) as error:
            report["gaps"].append({"stage": name, "reason": str(error), "exception_type": type(error).__name__})
            return None

    def exits():
        bazel = integer(bazel_exit, "Bazel exit")
        sidecar = integer(observer_exit, "observer exit")
        require(bazel == integer(read_text(fill / "exit.txt", report).strip(), "exit.txt"), "Bazel argument and exit.txt disagree")
        if (observer / "observer.exit").exists():
            require(sidecar == integer(read_text(observer / "observer.exit", report).strip(), "observer.exit"), "observer argument and observer.exit disagree")
        require(bazel == sidecar == 0, "Bazel and observer must both exit successfully")
        return {"bazel": bazel, "observer": sidecar}

    report["exits"] = attempt("exits", exits)
    spec = attempt("spec", lambda: read_object(observer / "spec.json", report))
    query = attempt("aquery", lambda: query_action(read_object(fill / "aquery.json", report)))
    if spec is not None and query is not None:
        attempt("spec-provenance", lambda: validate_spec(spec, query, report["artifacts"][str(fill / "aquery.json")]["sha256"]))
    summary = attempt("observer-summary", lambda: read_object(observer / "fill-resources.summary.json", report))
    ready = attempt("observer-ready", lambda: read_object(observer / "ready.json", report))
    observed = None
    if spec is not None and summary is not None and ready is not None:
        observed = attempt("observer-raw-correlation", lambda: read_observer(observer / "fill-resources.raw.jsonl", report, spec, summary, ready))
    spawn = attempt("execution-log", lambda: read_spawn(fill / "exec.json", report, spec or {}))
    bep = attempt("BEP", lambda: read_bep(fill / "bep.json", report))
    profile = None
    if bep is not None:
        profile = attempt("profile", lambda: read_profile(fill / "profile.json.gz", report, bep))
    else:
        attempt("profile-unbound", lambda: read_object(fill / "profile.json.gz", report, compressed=True))
    evidence = attempt("route-evidence", lambda: read_object(fill / "evidence.json", report))
    if evidence is not None:
        attempt("route-evidence-consistency", lambda: require(not evidence.get("errors") and evidence.get("exit") == 0,
                "derived route evidence reports errors or a failed exit"))
    if spawn is not None and bep is not None and observed is not None:
        attempt("execution-time-correlation", lambda: correlate_times(report, spawn, bep, observed))
    if profile is not None and spec is not None and profile.get("out") is not None:
        attempt("profile-primary-output", lambda: require(profile["out"] in spec["command_args"][5:],
                "profile primary output differs from the fill's declared outputs"))
    if not report["gaps"]:
        report["status"] = QUALIFIED
        report["bazel_action"] = {"actions_executed": 1, "runner": "linux-sandbox", "cache_hit": False,
            "user_cpu_seconds": bep["user_cpu_seconds"], "system_cpu_seconds": bep["system_cpu_seconds"],
            "cpu_source": "current BEP buildMetrics.actionSummary.actionData for the unique mnemonic action",
            "cpu_scope": "Bazel standard spawned-action accounting, separate from observer terminal ownership",
            "profile_wall_seconds": float(number(profile["dur"], "profile duration") / 1000000),
            "resource_metrics_scope": "current action only; Bazel CPU is not observer terminal ownership",
            "execution_metrics": spawn.get("metrics") or {},
            "execution_metric_units": {"durations": "protobuf seconds", "startTime": "UTC timestamp",
                "memoryEstimateBytes": "bytes; estimate, not RSS/PSS peak",
                "memoryBytesLimit": "bytes; zero means unavailable in pinned spawn schema"}}
    write_once(correlation, report)
    if report["status"] == QUALIFIED:
        result = {"schema_version": 1, "status": QUALIFIED, "qualification": QUALIFIED,
            "source": SOURCE, "target_label": TARGET, "mnemonic": MNEMONIC,
            "reservation": spec["reservation"], "external_correlation": {"status": "qualified-sampled-only",
                "report": "correlation.json", "current_build_uuid": bep["uuid"]},
            "bazel_action": report["bazel_action"], "memory": summary["memory"], "cpu": summary["cpu"],
            "units": {"cpu": "CPU seconds; optional sampled windows in CPUs", "time": "seconds; raw clocks in nanoseconds",
                "memory": "bytes; MiB=1048576 bytes; reservation MB=1000000 bytes"},
            "complete_true_peak": False, "complete_true_memory_peak_bytes": None,
            "terminal_cpu_ownership_complete": False, "historical_peak_reused": False,
            "observer": report["observer"], "limits": LIMITS,
            "raw_observer_summary": "fill-resources.summary.json", "raw_observer_samples": "fill-resources.raw.jsonl",
            "correlation_report": "correlation.json"}
        write_once(qualified, result)
    print(json.dumps({"status": report["status"], "correlation_report": str(correlation), "gaps": report["gaps"]}, sort_keys=True))
    return 0 if report["status"] == QUALIFIED else 1


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    try:
        if len(argv) == 4 and argv[0] == "spec":
            return make_spec(*argv[1:])
        if len(argv) == 5 and argv[0] == "verify":
            return verify(*argv[1:])
        raise ValueError("usage: python3 fill-evidence.py spec CHECKOUT AQUERY_JSON OUTPUT_SPEC_JSON | verify FILL_DIR OBSERVER_DIR BAZEL_EXIT OBSERVER_EXIT")
    except (OSError, ValueError, TypeError, KeyError, IndexError, AttributeError, OverflowError, SyntaxError, subprocess.CalledProcessError) as error:
        print("fill-evidence: " + str(error), file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
