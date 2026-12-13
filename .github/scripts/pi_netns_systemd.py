"""Private native systemd values; public evidence contains names and hashes only.

The v255 serializers define the ten-field legacy command records:
https://github.com/systemd/systemd/blob/v255/src/core/dbus-execute.c#L1138-L1169
Only path and complete argv belong to configuration equality. Ignore-failure is
outside that projection; execution timestamps, PID and exit results are runtime.

EnvironmentFile loading uses safe_glob(path, 0), then reads each matching file:
https://github.com/systemd/systemd/blob/v255/src/core/execute.c#L736-L790
https://github.com/systemd/systemd/blob/v255/src/basic/glob-util.c#L22-L57
The reader supports absolute ASCII paths and POSIX * and ? components, including
explicit dotfiles, in C byte order. Brackets, escapes, braces, tilde, **, relevant
non-ASCII wildcard-directory entries and nonregular/unreadable files refuse.
Optional ENOENT is represented, not dropped. These are current filesystem reads,
not historical reads. Original file identities are observations, not fixed inputs;
the caller separately proves the owned override's recorded identity and body.
"""
import copy
import errno
import fnmatch
import hashlib
import json
import os
from pathlib import Path
import re
import stat

from pi_netns_protocol import Unsupported, hashed, require

SERVICES = ("docker.service", "containerd.service")
DAEMON_CONFIG_COMPONENTS = {
    "docker.service": ("DockerDefaultConfiguration", "DockerEffectiveConfiguration"),
    "containerd.service": ("ContainerdConfiguration",),
}
UNIT_INTERFACE = "org.freedesktop.systemd1.Unit"
SERVICE_INTERFACE = "org.freedesktop.systemd1.Service"
COMMANDS = ("ExecStart", "ExecStartPre", "ExecStartPost", "ExecReload")
UNIT_FIXED = {"FragmentPath": "s", "DropInPaths": "as", "JoinsNamespaceOf": "as"}
SERVICE_FIXED = {**dict.fromkeys(COMMANDS, "a(sasbttttuii)"), "Environment": "as",
                 "EnvironmentFiles": "a(sb)", "User": "s", "Group": "s", "Slice": "s",
                 "Delegate": "b", "PrivateNetwork": "b", "PrivateMounts": "b", "NetworkNamespacePath": "s"}
COMMAND_RUNTIME_FIELDS = ("StartTimestamp", "StartTimestampMonotonic", "ExitTimestamp", "ExitTimestampMonotonic",
                          "PID", "Code", "Status")
FIXED_PROPERTIES = (*UNIT_FIXED, *SERVICE_FIXED)
UNIT_RUNTIME = {"LoadState": "s", "NeedDaemonReload": "b", "ActiveState": "s", "SubState": "s",
                "InvocationID": "ay"}
for _timestamp in ("StateChange", "InactiveExit", "ActiveEnter", "ActiveExit", "InactiveEnter"):
    UNIT_RUNTIME[_timestamp + "Timestamp"] = "t"
    UNIT_RUNTIME[_timestamp + "TimestampMonotonic"] = "t"
SERVICE_RUNTIME = {"MainPID": "u", "ControlPID": "u", "ExecMainPID": "u", "ExecMainCode": "i",
                   "ExecMainStatus": "i", "Result": "s"}
for _timestamp in ("ExecMainStart", "ExecMainExit"):
    SERVICE_RUNTIME[_timestamp + "Timestamp"] = "t"
    SERVICE_RUNTIME[_timestamp + "TimestampMonotonic"] = "t"


def valid_string(value):
    if not isinstance(value, str) or "\0" in value:
        return False
    try:
        value.encode("utf-8")
    except UnicodeError:
        return False
    return True


def valid_value(signature, value):
    if signature == "s":
        return valid_string(value)
    if signature == "b":
        return type(value) is bool
    if signature in ("u", "i", "t", "y"):
        low, high = {"u": (0, 2**32), "i": (-2**31, 2**31), "t": (0, 2**64), "y": (0, 256)}[signature]
        return type(value) is int and low <= value < high
    if signature in ("as", "ay"):
        return isinstance(value, list) and all(valid_value(signature[1:], row) for row in value)
    if signature == "a(sb)":
        return isinstance(value, list) and all(
            isinstance(row, list) and len(row) == 2 and valid_string(row[0]) and type(row[1]) is bool
            for row in value)
    if signature == "a(sasbttttuii)":
        fields = ("s", "as", "b", "t", "t", "t", "t", "u", "i", "i")
        return isinstance(value, list) and all(
            isinstance(row, list) and len(row) == len(fields) and
            all(valid_value(field, item) for field, item in zip(fields, row)) for row in value)
    return False


def property_map(reply):
    require(isinstance(reply, dict) and set(reply) == {"type", "data"} and reply.get("type") == "a{sv}" and
            isinstance(reply.get("data"), list) and len(reply["data"]) == 1 and
            isinstance(reply["data"][0], dict), "unsupported-native-unit-data")
    return reply["data"][0]


def checked_properties(properties, signatures, required):
    require(isinstance(properties, dict) and all(
        isinstance(name, str) and re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", name) and
        isinstance(value, dict) and set(value) == {"type", "data"} and
        isinstance(value["type"], str) and bool(value["type"])
        for name, value in properties.items()), "unsupported-native-unit-data")
    require(all(name in properties for name in required), "missing-native-unit-property")
    result = {}
    for name, signature in signatures.items():
        if name in properties:
            variant = properties[name]
            require(variant["type"] == signature and valid_value(signature, variant["data"]),
                    "unsupported-native-unit-property")
            result[name] = variant["data"]
    return result


def decode_properties(unit, service=None):
    required = ("LoadState", "NeedDaemonReload", "ActiveState", "SubState")
    unit_signatures = UNIT_RUNTIME | (UNIT_FIXED if service is not None else {})
    values = checked_properties(unit, unit_signatures, (*required, *(UNIT_FIXED if service is not None else ())))
    runtime = {"Unit." + name: hashed(values[name]) for name in UNIT_RUNTIME if name in values}
    outside = {"Unit": sorted(set(unit) - set(unit_signatures))}
    if service is not None:
        execution = checked_properties(service, SERVICE_FIXED | SERVICE_RUNTIME, (*SERVICE_FIXED, "MainPID"))
        runtime.update({"Service." + name: hashed(execution[name]) for name in SERVICE_RUNTIME if name in execution})
        for name in COMMANDS:
            records = execution[name]
            runtime.update({"Service." + name + "." + field: hashed([row[index] for row in records])
                            for index, field in enumerate(COMMAND_RUNTIME_FIELDS, 3)})
            execution[name] = [[row[0], row[1]] for row in records]
        outside["Service"] = sorted(set(service) - set(SERVICE_FIXED) - set(SERVICE_RUNTIME))
        values.update(execution)
    require(values["LoadState"] == "loaded" and values["NeedDaemonReload"] is False, "unit-pending-reload")
    return values | {"runtime": runtime, "outside_set": outside}


def native_unit(text, name):
    require(name in (*SERVICES, "docker.socket"), "unsupported-native-unit")
    prefix = ["busctl", "--system", "--json=short", "call", "org.freedesktop.systemd1"]

    def unique_object(pairs):
        result = {}
        for key, value in pairs:
            require(key not in result, "duplicate-native-unit-field")
            result[key] = value
        return result

    def document(argv):
        return json.loads(text(argv), object_pairs_hook=unique_object)

    try:
        resolved = document(prefix + ["/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager", "GetUnit", "s", name])
        require(isinstance(resolved, dict) and set(resolved) == {"type", "data"} and resolved.get("type") == "o" and
                isinstance(resolved.get("data"), list) and len(resolved["data"]) == 1 and
                isinstance(resolved["data"][0], str) and
                re.fullmatch(r"/org/freedesktop/systemd1/unit/[A-Za-z0-9_]+", resolved["data"][0]),
                "unsupported-native-unit-path")
        path = resolved["data"][0]
        unit = property_map(document(prefix + [path, "org.freedesktop.DBus.Properties", "GetAll", "s", UNIT_INTERFACE]))
        service = property_map(document(prefix + [path, "org.freedesktop.DBus.Properties", "GetAll", "s", SERVICE_INTERFACE])) if name in SERVICES else None
        return decode_properties(unit, service)
    except (OSError, ValueError, TypeError, KeyError) as error:
        raise Unsupported("native-unit-reader-unavailable") from error


def file_identity(info):
    return [getattr(info, key) for key in ("st_dev", "st_ino", "st_uid", "st_gid", "st_mode")]


def file_stamp(info):
    return file_identity(info) + [info.st_size, info.st_mtime_ns, info.st_ctime_ns]


def file_evidence(path, *, optional=False):
    requested = os.fspath(path)
    path = Path(path)
    link = None
    try:
        link = path.lstat()
        descriptor = os.open(path, os.O_RDONLY | os.O_NONBLOCK | os.O_CLOEXEC)
        try:
            before = os.fstat(descriptor)
            require(stat.S_ISREG(before.st_mode), "unsupported-service-file")
            digest = hashlib.sha256()
            while True:
                block = os.read(descriptor, 1024 * 1024)
                if not block:
                    break
                digest.update(block)
            require(file_stamp(before) == file_stamp(os.fstat(descriptor)) and
                    file_stamp(link) == file_stamp(path.lstat()) and
                    file_stamp(before) == file_stamp(path.stat()), "service-file-changed-during-read")
            return {"path_sha256": hashed(requested), "present": True, "sha256": digest.hexdigest(),
                    "identity_sha256": hashed([file_identity(link), file_identity(before), str(path.resolve(strict=True))])}
        finally:
            os.close(descriptor)
    except FileNotFoundError:
        require(optional, "missing-service-file")
        identity = None
        if link is not None:
            require(stat.S_ISLNK(link.st_mode), "service-file-changed-during-read")
            try:
                require(file_stamp(link) == file_stamp(path.lstat()), "service-file-changed-during-read")
                identity = hashed([file_identity(link), os.readlink(path)])
            except OSError as error:
                raise Unsupported("unreadable-service-file") from error
        return {"path_sha256": hashed(requested), "present": False, "sha256": None,
                "identity_sha256": identity, "error_sha256": hashed(errno.ENOENT)}
    except OSError as error:
        raise Unsupported("unreadable-service-file") from error


def environment_members(pattern):
    require(valid_string(pattern) and pattern.isascii() and pattern.startswith("/") and
            not any(character in pattern for character in "\\[]{}~") and "**" not in pattern and
            all(component not in ("", ".", "..") for component in pattern.split("/")[1:]),
            "unsupported-environment-file-pattern")
    paths = [Path("/")]
    components = pattern.split("/")[1:]
    try:
        for index, component in enumerate(components):
            matches = []
            for base in paths:
                if "*" in component or "?" in component:
                    try:
                        with os.scandir(base) as entries:
                            eligible = [entry.name for entry in entries
                                        if not entry.name.startswith(".") or component.startswith(".")]
                    except FileNotFoundError:
                        continue
                    require(all(name.isascii() for name in eligible), "unsupported-environment-file-pattern")
                    candidates = [base / name for name in eligible if fnmatch.fnmatchcase(name, component)]
                else:
                    candidates = [base / component]
                for path in candidates:
                    try:
                        info = path.lstat() if index == len(components) - 1 else path.stat()
                    except FileNotFoundError:
                        continue
                    if index == len(components) - 1 or stat.S_ISDIR(info.st_mode):
                        matches.append(path)
            paths = matches
        return sorted(paths, key=os.fsencode)
    except OSError as error:
        raise Unsupported("unreadable-environment-file-membership") from error


def environment_evidence(declarations):
    result = []
    for pattern, ignore_errors in declarations:
        members = environment_members(pattern)
        require(members or ignore_errors, "missing-environment-file")
        result.append({"declaration_sha256": hashed([pattern, ignore_errors]), "present": bool(members),
                       "members": [file_evidence(path, optional=ignore_errors) for path in members],
                       "outcome_sha256": hashed("matched" if members else "optional-missing")})
        require(members == environment_members(pattern), "environment-file-membership-changed")
    return result


def service_projection(unit):
    require(all(name in unit for name in FIXED_PROPERTIES), "missing-native-unit-property")
    fragment = unit["FragmentPath"]
    require(fragment.startswith("/") and all(path.startswith("/") for path in unit["DropInPaths"]),
            "unsupported-service-file-path")
    files = {"FragmentPath": [file_evidence(fragment)],
             "DropInPaths": [file_evidence(path) for path in unit["DropInPaths"]],
             "EnvironmentFiles": environment_evidence(unit["EnvironmentFiles"])}
    properties = {name: {"present": True, "sha256": hashed(unit[name])} for name in FIXED_PROPERTIES}
    properties["DropInPaths"]["sha256"] = hashed([hashed(path) for path in unit["DropInPaths"]])
    return {"configuration": {"properties": properties, "files": files},
            "runtime": unit["runtime"], "outside_set": unit["outside_set"]}


def file_inputs(value):
    if isinstance(value, list):
        return [file_inputs(item) for item in value]
    if isinstance(value, dict):
        return {key: file_inputs(item) for key, item in value.items() if key != "identity_sha256"}
    return value


def diagnostic_hash(value):
    if value is None:
        return None
    return value if isinstance(value, str) and re.fullmatch(r"[0-9a-f]{64}", value) else hashed(value)


def comparison_leaf(property_name, scope, before, after, expected, **fields):
    file_scope = scope in ("file", "file-membership", "environment-declaration")
    observed, wanted = (file_inputs(after), file_inputs(expected)) if file_scope else (after, expected)
    result = {"property": property_name, "scope": scope, **fields, "equal": observed == wanted}
    for phase, value in (("before", before), ("after", after), ("expected", expected)):
        present = value is not None
        if isinstance(value, dict):
            present = value.get("present", present)
        result[phase + "_present"] = present
        result[phase + "_sha256"] = (
            diagnostic_hash(value.get("sha256")) if scope == "property" and isinstance(value, dict) else
            diagnostic_hash(value) if scope in ("runtime-only", "file-identity-only", "executable-bytes", "actual-process-argv") else
            hashed(file_inputs(value) if file_scope else value) if value is not None else None)
        if scope == "file":
            for field in ("path_sha256", "sha256", "identity_sha256", "error_sha256"):
                result[phase + "_" + ("content_sha256" if field == "sha256" else field)] = (
                    diagnostic_hash(value.get(field)) if isinstance(value, dict) else None)
    return result


def configuration_comparison(service, before, after, *, override=None, confined=False):
    old = before.get("configuration", {})
    actual = after.get("configuration", {})
    expected = copy.deepcopy(old)
    old_properties, new_properties = old.get("properties", {}), actual.get("properties", {})
    old_files, new_files = old.get("files", {}), actual.get("files", {})
    expected_properties, expected_files = expected.setdefault("properties", {}), expected.setdefault("files", {})
    owned_proven = False
    if confined and override is not None:
        owned = override["file"]
        originals = old_files.get("DropInPaths", [])
        current = new_files.get("DropInPaths", [])
        positions = [i for i, row in enumerate(current) if row.get("path_sha256") == owned["path_sha256"]]
        position = positions[0] if len(positions) == 1 else len(originals)
        owned_proven = len(positions) == 1 and current[position] == owned
        expected_files["DropInPaths"] = originals[:position] + [owned] + originals[position:]
        expected_properties["DropInPaths"] = {"present": True, "sha256": hashed(
            [row["path_sha256"] for row in expected_files["DropInPaths"]])}
        expected_properties["NetworkNamespacePath"] = {"present": True, "sha256": override["namespace_sha256"]}
        expected_properties["PrivateMounts"] = {"present": True, "sha256": hashed(False)}
    leaves = []
    identities = []
    for name in FIXED_PROPERTIES:
        leaves.append(comparison_leaf(name, "property", old_properties.get(name), new_properties.get(name),
                                      expected_properties.get(name), expected_delta=confined and name in
                                      ("DropInPaths", "NetworkNamespacePath", "PrivateMounts")))
    for name in ("FragmentPath", "DropInPaths", "EnvironmentFiles"):
        original, current, wanted = old_files.get(name), new_files.get(name), expected_files.get(name)
        leaves.append(comparison_leaf(name, "file-membership", original, current, wanted))
        original, current, wanted = original or [], current or [], wanted or []
        for index in range(max(len(original), len(current), len(wanted))):
            prior = original[index] if index < len(original) else None
            observed = current[index] if index < len(current) else None
            desired = wanted[index] if index < len(wanted) else None
            leaves.append(comparison_leaf(name, "environment-declaration" if name == "EnvironmentFiles" else "file",
                                          prior, observed, desired, ordinal=index))
            if name != "EnvironmentFiles":
                identities.append(comparison_leaf(name, "file-identity-only",
                    prior.get("identity_sha256") if prior else None,
                    observed.get("identity_sha256") if observed else None,
                    prior.get("identity_sha256") if prior else None, ordinal=index))
            if name == "EnvironmentFiles":
                prior_members = prior.get("members", []) if prior else []
                observed_members = observed.get("members", []) if observed else []
                desired_members = desired.get("members", []) if desired else []
                for member in range(max(len(prior_members), len(observed_members), len(desired_members))):
                    leaves.append(comparison_leaf(name, "file",
                        prior_members[member] if member < len(prior_members) else None,
                        observed_members[member] if member < len(observed_members) else None,
                        desired_members[member] if member < len(desired_members) else None,
                        declaration=index, ordinal=member))
                    identities.append(comparison_leaf(name, "file-identity-only",
                        prior_members[member].get("identity_sha256") if member < len(prior_members) else None,
                        observed_members[member].get("identity_sha256") if member < len(observed_members) else None,
                        prior_members[member].get("identity_sha256") if member < len(prior_members) else None,
                        declaration=index, ordinal=member))
    for name, key, scope in (("DaemonExecutable", "exe", "executable-bytes"),
                             ("ActualProcessArgv", "argv", "actual-process-argv")):
        leaves.append(comparison_leaf(name, scope, before.get(key), after.get(key), before.get(key)))
    old_daemon = before.get("daemon_config") if isinstance(before.get("daemon_config"), dict) else {}
    new_daemon = after.get("daemon_config") if isinstance(after.get("daemon_config"), dict) else {}
    for name in DAEMON_CONFIG_COMPONENTS[service]:
        prior, observed = old_daemon.get(name), new_daemon.get(name)
        leaves.append(comparison_leaf(name, "file", prior, observed, prior))
        identities.append(comparison_leaf(name, "file-identity-only",
            prior.get("identity_sha256") if prior else None,
            observed.get("identity_sha256") if observed else None,
            prior.get("identity_sha256") if prior else None))
    runtime = []
    for name in sorted(set(before.get("runtime", {})) | set(after.get("runtime", {}))):
        runtime.append(comparison_leaf(name, "runtime-only", before.get("runtime", {}).get(name),
                                       after.get("runtime", {}).get(name), before.get("runtime", {}).get(name)))
    outside = {phase: state.get("outside_set", {}) for phase, state in (("before", before), ("after", after))}
    complete = (set(old_properties) == set(new_properties) == set(FIXED_PROPERTIES) and
                set(old_files) == set(new_files) == {"FragmentPath", "DropInPaths", "EnvironmentFiles"} and
                all(isinstance(state.get("exe"), str) and isinstance(state.get("argv"), str) and
                    isinstance(state.get("daemon_config"), dict) and
                    set(state["daemon_config"]) == set(DAEMON_CONFIG_COMPONENTS[service]) and
                    all(isinstance(row, dict) and {"path_sha256", "present", "sha256"} <= set(row)
                        for row in state["daemon_config"].values())
                    for state in (before, after)))
    return {"matched": complete and file_inputs(actual) == file_inputs(expected) and
                       all(row["equal"] for row in leaves) and (not confined or owned_proven),
            "fixed_leaves": leaves, "file_identity_diagnostics": identities, "runtime_diagnostics": runtime,
            "outside_set_names": outside, "owned_override_proven": owned_proven if confined else None}
