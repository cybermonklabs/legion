"""Scratch-only namespace evidence; no ownership check is proven by this module.

The public firewall companion contains only parser configuration records and
separate numeric counters. Original firewall-save bytes remain private.
PID/start ticks follow process-tree.sh; pidfds close the check-to-signal race.
Unrouted IPv6 is a runner fact, not a proven block. Configuration equality excludes
only recognized save timestamps and standard chain/rule packet and byte counters.
Container canaries use the pinned image's Perl/Socket support, not a host tool.
Startup diagnostics expose only recognized rules and typed state observations.
Removal binds the created Id, Created, Image, full Config, name and owner label.
HostConfig is runtime state: diagnostics expose schema paths and value hashes,
with dynamic map keys hashed and array elements identified only by index.
Host interface and route projections remain in memory, never in artifacts.
Interface names are public; all other interface and route values are hashes.
Only baseline engine bridge metadata with an explicit interface name proves
Docker ownership. Untouched networking remains exact; canary restoration keeps
interface and route identities, all baseline routes and exact default routes.
Unknown route structures cannot receive a Docker-owned-state exception.
The host Bazel receipt comes only from the action's existing preparation query.
It binds source/run/attempt/selection and the queried server incarnation, client,
executable, argv and output-base inode; its resolved client path selects host
shutdown without depending on the launcher's PATH. Launcher identity comparisons
are observations, not shutdown authority. The receipt stays private and proves
no native execution. Mechanics uses only a fixed identity/loopback payload.
Raw mount-namespace identities stay private; placement evidence contains equality
booleans and identity hashes. Original object projections stay private. Only the predefined
bridge's Id, Created and their derived sort effect may differ after a transition;
every other object field remains exact. Diagnostics hash values and dynamic keys.
"""
import errno
import hashlib
import ipaddress
import json
import os
import importlib.util
from pathlib import Path
import select
import re
import shutil
import signal
import socket
import stat
import time
import sys
import subprocess

REF = "refs/heads/scratch/infra-8856-netns-prototype-85b8b356"
LABEL = "//packages/pi-envoy:bun_test"
CONTROLS = ["--nocache_test_results", "--noremote_accept_cached",
            "--noremote_upload_local_results", "--remote_download_outputs=all"]
ENDPOINTS = {4: "1.1.1.1", 6: "2606:4700:4700::1111"}
DNS_NAME = "example.com"
DNS_ERRORS = ("EAI_AGAIN", "EAI_FAIL", "EAI_NONAME")
HOST_PREFIX = "refs/heads/scratch/infra-8856-own-servers-"
HOST_TARGETS = {
    "docs-site": ("//docs/site:build",),
    "envoy-go-skips": ("//packages/envoy/scripts:database_skips_test",),
    "envoy-go-natslive-plain": ("//packages/envoy/scripts:callout_check_stack_test",),
    "daemon-go-legs": ("//scripts:stage1_skeleton_test",),
    "sessions-script": ("//scripts/sessions:bun_test",),
    "envoy-client": ("//packages/envoy-client:bun_test", "//packages/envoy-client:bun_test_long"),
    "envoy-session-stall": tuple("//packages/envoy-client:bun_test_" + name for name in (
        "ci_report", "ci_result_refusal_log", "ci_results", "comment_mention", "design_gate_advice",
        "dispatch_keyed_resend", "moved_approval_advice", "result_role", "retired_document_read", "typed_block_insert")),
    "pi-envoy": (LABEL,),
    "pi-legion": ("//packages/pi-legion:bun_test", "//packages/pi-legion:bun_test_score"),
    "dispatch-browser-multiprocess": ("//packages/dispatch:e2e_multiprocess",),
    "dispatch-browser-embedder": ("//packages/dispatch:e2e_embedder",),
    "dispatch-browser-pr-ask-card": ("//packages/dispatch:e2e_ask_card",),
}
SANDBOX_LABELS = frozenset(("//scripts/sessions:bun_test", "//packages/envoy-client:bun_test_long"))
SANDBOX_FLAGS = ["--test_strategy=linux-sandbox", "--spawn_strategy=linux-sandbox"]
BROWSER_SOURCES = {
    "//packages/dispatch:e2e_multiprocess": "dispatch-browser-multiprocess",
    "//packages/dispatch:e2e_embedder": "dispatch-browser-embedder",
    "//packages/dispatch:e2e_ask_card": "dispatch-browser-pr-ask-card",
}
REJECT_ERRNOS = {errno.ENETUNREACH, errno.EHOSTUNREACH, errno.EACCES, errno.EPERM, errno.ECONNREFUSED}
CANARY_ENTRYPOINT = ("/usr/bin/perl",)
CANARY_COMMAND = ("-e", "sleep 120")
CANARY_IDENTITY_FIELDS = ("Id", "Created", "Image", "Config", "Name")
CANARY_OWNER_LABEL = "org.legion.namespace-prototype"
CANARY_RUNTIME_SCHEMA = dict.fromkeys((
    "AutoRemove", "Binds", "BlkioDeviceReadBps", "BlkioDeviceReadIOps", "BlkioDeviceWriteBps",
    "BlkioDeviceWriteIOps", "BlkioWeight", "BlkioWeightDevice", "CapAdd", "CapDrop", "Cgroup",
    "CgroupParent", "CgroupnsMode", "ConsoleSize", "ContainerIDFile", "CpuCount", "CpuPercent",
    "CpuPeriod", "CpuQuota", "CpuRealtimePeriod", "CpuRealtimeRuntime", "CpuShares", "CpusetCpus",
    "CpusetMems", "DeviceCgroupRules", "DeviceRequests", "Devices", "Dns", "DnsOptions", "DnsSearch",
    "ExtraHosts", "GroupAdd", "Init", "IOMaximumBandwidth", "IOMaximumIOps", "IpcMode", "Isolation",
    "KernelMemory", "KernelMemoryTCP", "Links", "LogConfig", "MaskedPaths", "Memory",
    "MemoryReservation", "MemorySwap", "MemorySwappiness", "Mounts", "NanoCpus", "NetworkMode",
    "OomKillDisable", "OomScoreAdj", "PidMode", "PidsLimit", "PortBindings", "Privileged",
    "PublishAllPorts", "ReadonlyPaths", "ReadonlyRootfs", "RestartPolicy", "Runtime", "SecurityOpt",
    "ShmSize", "StorageOpt", "Sysctls", "Tmpfs", "UTSMode", "Ulimits", "UsernsMode", "VolumeDriver",
    "VolumesFrom"))
CANARY_RUNTIME_SCHEMA.update({
    "RestartPolicy": dict.fromkeys(("Name", "MaximumRetryCount")),
    "LogConfig": dict.fromkeys(("Type", "Config")),
    "Devices": dict.fromkeys(("PathOnHost", "PathInContainer", "CgroupPermissions")),
    "DeviceRequests": dict.fromkeys(("Driver", "Count", "DeviceIDs", "Capabilities", "Options")),
    "Ulimits": dict.fromkeys(("Name", "Soft", "Hard")),
    "Mounts": {
        **dict.fromkeys(("Type", "Source", "Target", "ReadOnly", "Consistency")),
        "BindOptions": dict.fromkeys(("Propagation", "NonRecursive", "CreateMountpoint",
                                     "ReadOnlyNonRecursive", "ReadOnlyForceRecursive")),
        "VolumeOptions": dict.fromkeys(("NoCopy", "Labels", "Subpath", "DriverConfig")),
        "TmpfsOptions": dict.fromkeys(("SizeBytes", "Mode", "Options"))},
    **{key: dict.fromkeys(("Path", "Rate")) for key in (
        "BlkioDeviceReadBps", "BlkioDeviceReadIOps", "BlkioDeviceWriteBps", "BlkioDeviceWriteIOps")},
    "BlkioWeightDevice": dict.fromkeys(("Path", "Weight")),
})
OBJECT_SCHEMAS = {
    "container": {
        **dict.fromkeys(("Id", "Created", "Name", "Image", "status")),
        "Config": {
            **dict.fromkeys(("Hostname", "Domainname", "User", "AttachStdin", "AttachStdout", "AttachStderr",
                             "ExposedPorts", "Tty", "OpenStdin", "StdinOnce", "Env", "Cmd", "Healthcheck",
                             "ArgsEscaped", "Image", "Volumes", "WorkingDir", "Entrypoint", "NetworkDisabled",
                             "MacAddress", "OnBuild", "Labels", "StopSignal", "StopTimeout", "Shell")),
            "Healthcheck": dict.fromkeys(("Test", "Interval", "Timeout", "StartPeriod", "StartInterval", "Retries"))},
        "HostConfig": CANARY_RUNTIME_SCHEMA,
        "Mounts": dict.fromkeys(("Type", "Name", "Source", "Destination", "Driver", "Mode", "RW", "Propagation")),
        "networks": None},
    "network": {
        **dict.fromkeys(("Name", "Id", "Created", "Scope", "Driver", "EnableIPv4", "EnableIPv6", "Internal",
                         "Attachable", "Ingress", "ConfigOnly", "Containers", "Options", "Labels",
                         "Peers", "Services", "Status")),
        "IPAM": {"Driver": None, "Options": None,
                 "Config": dict.fromkeys(("Subnet", "IPRange", "Gateway", "AuxiliaryAddresses"))},
        "ConfigFrom": {"Network": None}},
    "volume": dict.fromkeys(("Name", "Driver", "Mountpoint", "CreatedAt", "Status", "Labels", "Scope",
                             "Options", "UsageData")),
}
CANARY_START_ERROR_RULES = (
    ("executable-not-found", "oci-exec-path-missing-v1",
     rb'(?:\A|: )exec: "(?:python3|/usr/bin/perl)": executable file not found in \$PATH(?:: unknown)?(?=\r?\n|\Z)'),
    ("executable-not-found", "oci-exec-absolute-missing-v1",
     rb'(?:\A|: )exec: "/usr/bin/perl": stat /usr/bin/perl: no such file or directory(?:: unknown)?(?=\r?\n|\Z)'),
    ("executable-permission-denied", "oci-exec-permission-denied-v1",
     rb'(?:\A|: )exec: "(?:python3|/usr/bin/perl)": permission denied(?:: unknown)?(?=\r?\n|\Z)'),
)
SAVE_TIMESTAMP = re.compile(
    rb"(# (?:Generated by (?:iptables|ip6tables|xtables)-save "
    rb"v[0-9][0-9A-Za-z.+~_-]*(?: \((?:nf_tables|legacy)\))? on|Completed on)) "
    rb"(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun) (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) "
    rb"(?: [1-9]|[12][0-9]|3[01]) (?:[01][0-9]|2[0-3]):[0-5][0-9]:(?:[0-5][0-9]|60) "
    rb"[0-9]{4}\n")
SAVE_TABLE = re.compile(rb"\*[a-z][a-z0-9_]*\n")
SAVE_CHAIN_COUNTER = re.compile(rb"(:([A-Za-z0-9_.:+-]+) (?:ACCEPT|DROP|-) \[)([0-9]+):([0-9]+)(\]\n)")
SAVE_RULE_COUNTER = re.compile(rb"(\[)([0-9]+):([0-9]+)(\] -A ([A-Za-z0-9_.:+-]+)(?: [^\r\n\x00]*)?\n)")
INTERFACE_IDENTITY_FIELDS = ("ifindex", "ifname", "master")
INTERFACE_STATE_FIELDS = ("flags", "mtu", "address", "addresses")
ROUTE_IDENTITY_FIELDS = ("dst", "gateway", "dev", "table")
ROUTE_STATE_TYPES = {"type": str, "protocol": str, "scope": str, "prefsrc": str,
                     "src": str, "metric": int, "flags": list, "pref": str, "tos": int,
                     "expires": int}
DEFAULT_DESTINATIONS = ("default", "0.0.0.0/0", "::/0")


class Unsupported(RuntimeError):
    """The caller supplies a source-owned code, never exception/command text."""


def require(condition, code):
    if not condition:
        raise Unsupported(code)


def authorized_ref(reference):
    return reference == REF or (
        isinstance(reference, str) and reference.startswith(HOST_PREFIX) and
        reference.removeprefix(HOST_PREFIX) in HOST_TARGETS)


def configured_entry(plan, selection):
    authority = plan.get("namespace_prototype", {})
    reference = authority.get("ref")
    require(authorized_ref(reference) and reference != REF, "unauthorized-host-source")
    source = reference.removeprefix(HOST_PREFIX)
    labels = list(HOST_TARGETS[source])
    require(authority.get("prototype_only") is True and authority.get("ownership_proven") is False and
            authority.get("prototype_labels") == labels and authority.get("execution_controls") == CONTROLS,
            "wrong-host-authority")
    chosen = [row for row in plan["entries"] if row.get("selected") is True]
    require(len(chosen) == 1 and selection.get("selected") is True and
            selection.get("entry") == chosen[0].get("entry") and selection.get("labels") == labels,
            "wrong-native-selection")
    entry = chosen[0]
    original = authority.get("original_configured_unit")
    require(isinstance(original, dict) and original.get("selected") is True and
            {key: value for key, value in entry.items() if key != "groups"} ==
            {key: value for key, value in original.items() if key != "groups"} and
            len(entry.get("groups", [])) == len(original.get("groups", [])) == 1,
            "changed-native-executor")
    original_group, group = original["groups"][0], entry["groups"][0]
    require(original_group.get("configuration") == group.get("configuration") == source and
            group.get("command") == original_group.get("command") == "test" and
            group.get("execution") == original_group.get("execution") == "bazel" and
            group.get("startup_flags") == original_group.get("startup_flags") and
            group.get("run_under") == original_group.get("run_under") and group.get("count") == len(labels),
            "changed-native-command")
    expected_flags = original_group["flags"] + CONTROLS
    if SANDBOX_LABELS.intersection(labels):
        expected_flags += SANDBOX_FLAGS
    require(group.get("flags") == expected_flags and
            isinstance(authority.get("original_labels"), list) and
            all(label in authority["original_labels"] for label in labels), "changed-native-command")
    return entry, group


def evidence_directory(env, plan, selection):
    if plan.get("namespace_prototype", {}).get("ref") == REF:
        require(selection.get("labels") == [LABEL], "wrong-native-selection")
        return Path(env["RUNNER_TEMP"]) / "bazel-test/pi-envoy-pi-envoy-1"
    entry, _ = configured_entry(plan, selection)
    require(all(isinstance(entry.get(key), str) and re.fullmatch(r"[a-zA-Z0-9_.-]+", entry[key])
                for key in ("caller", "unit")) and type(entry.get("leg")) is int and entry["leg"] > 0,
            "unsafe-native-entry")
    return Path(env["RUNNER_TEMP"]) / f"bazel-test/{entry['caller']}-{entry['unit']}-{entry['leg']}"


def hashed(value):
    raw = value if isinstance(value, bytes) else json.dumps(value, sort_keys=True, separators=(",", ":")).encode()
    return hashlib.sha256(raw).hexdigest()


def interface_projection(links):
    return [{key: row.get(key) for key in ("ifindex", "ifname", "flags", "mtu", "master", "address")}
            | {"addresses": [{key: address.get(key) for key in ("family", "local", "prefixlen", "scope", "label")}
                              for address in row.get("addr_info", [])]} for row in links]


def docker_bridge_interfaces(networks):
    owned = set()
    for row in networks:
        options = row.get("Options")
        if row.get("Driver") == "bridge" and isinstance(options, dict):
            name = options.get("com.docker.network.bridge.name")
            if isinstance(name, str) and name:
                owned.add(name)
    return frozenset(owned)


def interface_changes(before, after, docker_owned, *, strict):
    old = {row["ifname"]: row for row in before}
    new = {row["ifname"]: row for row in after}
    if len(old) != len(before) or len(new) != len(after) or any(not isinstance(name, str) for name in old.keys() | new.keys()):
        return {"matched": False, "changed_leaves": []}
    changes = []
    for name in sorted(old.keys() | new.keys()):
        if name not in old or name not in new:
            changes.append({
                "interface": name, "field": "presence", "diagnostic_only": False,
                "before_present": name in old, "after_present": name in new,
                "before_sha256": hashed(old[name]) if name in old else None,
                "after_sha256": hashed(new[name]) if name in new else None})
            continue
        for field in (*INTERFACE_IDENTITY_FIELDS, *INTERFACE_STATE_FIELDS):
            before_hash, after_hash = hashed(old[name][field]), hashed(new[name][field])
            if before_hash != after_hash:
                changes.append({
                    "interface": name, "field": field,
                    "diagnostic_only": not strict and name in docker_owned and field in INTERFACE_STATE_FIELDS,
                    "before_present": True, "after_present": True,
                    "before_sha256": before_hash, "after_sha256": after_hash})
    return {"matched": all(row["diagnostic_only"] for row in changes), "changed_leaves": changes}


def route_changes(before, after, docker_owned, *, strict):
    def supported(row):
        if not isinstance(row, dict) or row.keys() - {*ROUTE_IDENTITY_FIELDS, *ROUTE_STATE_TYPES}:
            return False
        if not isinstance(row.get("dst"), str) or not row["dst"] or not isinstance(row.get("dev"), str) or not row["dev"]:
            return False
        if "gateway" in row and (not isinstance(row["gateway"], str) or not row["gateway"]):
            return False
        if "table" in row and type(row["table"]) not in (str, int):
            return False
        for field, kind in ROUTE_STATE_TYPES.items():
            if field in row and type(row[field]) is not kind:
                return False
        return all(isinstance(flag, str) for flag in row.get("flags", []))

    if not isinstance(before, list) or not isinstance(after, list) or not all(supported(row) for row in (*before, *after)):
        return {"matched": False, "model_supported": False, "defaults_equal": False, "changed_leaves": []}
    groups = {}
    for side, routes in enumerate((before, after)):
        for row in routes:
            identity = hashed([(field in row, row.get(field)) for field in ROUTE_IDENTITY_FIELDS])
            groups.setdefault(identity, ([], []))[side].append(row)
    changes = []
    for identity, (old, new) in sorted(groups.items()):
        unmatched = []
        occurrence = 0
        for row in old:
            if row in new:
                new.remove(row)
                occurrence += 1
            else:
                unmatched.append(row)
        old, new = sorted(unmatched, key=hashed), sorted(new, key=hashed)
        for index in range(max(len(old), len(new))):
            previous = old[index] if index < len(old) else None
            current = new[index] if index < len(new) else None
            row = current if current is not None else previous
            diagnostic = not strict and row["dev"] in docker_owned and row["dst"] not in DEFAULT_DESTINATIONS
            common = {"route_identity_sha256": identity, "occurrence": occurrence + index}
            if previous is None or current is None:
                changes.append(common | {
                    "field": "presence", "diagnostic_only": diagnostic and previous is None,
                    "before_present": previous is not None, "after_present": current is not None,
                    "before_sha256": hashed(previous) if previous is not None else None,
                    "after_sha256": hashed(current) if current is not None else None})
                continue
            for field in ROUTE_STATE_TYPES:
                if (field in previous) != (field in current) or previous.get(field) != current.get(field):
                    changes.append(common | {
                        "field": field, "diagnostic_only": diagnostic,
                        "before_present": field in previous, "after_present": field in current,
                        "before_sha256": hashed(previous[field]) if field in previous else None,
                        "after_sha256": hashed(current[field]) if field in current else None})
    defaults_equal = ([row for row in before if row["dst"] in DEFAULT_DESTINATIONS] ==
                      [row for row in after if row["dst"] in DEFAULT_DESTINATIONS])
    return {"matched": defaults_equal and all(row["diagnostic_only"] for row in changes),
            "model_supported": True, "defaults_equal": defaults_equal, "changed_leaves": changes}


def firewall_state(raw):
    """Return ordered configuration records and numeric counter observations.

    Counter records retain their kind, position and all bytes around the two
    decimal fields. Unknown shapes remain raw hex records, including comments.
    """
    configuration, counters = [], []
    chains = None
    for index, line in enumerate(raw.splitlines(keepends=True)):
        stamp = SAVE_TIMESTAMP.fullmatch(line)
        chain = SAVE_CHAIN_COUNTER.fullmatch(line) if chains is not None else None
        rule = SAVE_RULE_COUNTER.fullmatch(line) if chains is not None else None
        match, kind = None, None
        if chain and chain[2] not in chains:
            chains.add(chain[2])
            match, kind = (chain[1], chain[3], chain[4], chain[5]), "chain"
        elif rule and rule[5] in chains:
            match, kind = (rule[1], rule[2], rule[3], rule[4]), "rule"
        if match and all(re.fullmatch(rb"0|[1-9][0-9]{0,19}", value) and
                         int(value) <= 18446744073709551615 for value in match[1:3]):
            configuration.append([kind + "-counter", match[0].hex(), match[3].hex()])
            counters.append({"record": index, "kind": kind, "packets": int(match[1]), "bytes": int(match[2])})
        else:
            configuration.append(["timestamp", stamp[1].decode("ascii")] if stamp else ["raw", line.hex()])
        if SAVE_TABLE.fullmatch(line):
            chains = set()
        elif line == b"COMMIT\n":
            chains = None
    return {"configuration": configuration, "counters": counters}


def firewall_configuration_bytes(configuration):
    """Expose every configuration byte to the name checker, not its hex encoding."""
    material = bytearray()
    for record in configuration:
        if record[0] == "raw":
            material.extend(bytes.fromhex(record[1]))
        elif record[0] == "timestamp":
            material.extend(record[1].encode("ascii") + b"\n")
        else:
            require(record[0] in ("chain-counter", "rule-counter"), "unknown-firewall-configuration-record")
            material.extend(bytes.fromhex(record[1]) + b"0:0" + bytes.fromhex(record[2]))
    return bytes(material)


def checked_firewall_artifact(directory, head, run_id, attempt):
    """Select only configuration bytes checked for this source/run/attempt."""
    directory = Path(directory)
    try:
        report = json.loads((directory / "namespace-prototype.json").read_text())
        if not (isinstance(report, dict) and report.get("schema") == 1 and
                report.get("prototype_only") is True and report.get("ownership_proven") is False):
            return None
        facts, checks = report.get("facts"), report.get("firewall_artifact")
        if not isinstance(facts, list) or not isinstance(checks, dict):
            return None
        sources = [row for row in facts if isinstance(row, dict) and row.get("kind") == "source"]
        if len(sources) != 1:
            return None
        source = sources[0]
        if not (source.get("head") == head and type(source.get("run_id")) is int and
                type(source.get("attempt")) is int and str(source["run_id"]) == run_id and
                str(source["attempt"]) == attempt):
            return None
        count, digest = checks.get("public_name_snapshots_checked"), checks.get("sha256")
        if not (checks.get("state") == "published" and checks.get("public_names") == "passed" and
                checks.get("reason") == "public-names-checked" and type(count) is int and count > 0 and
                checks.get("private_terms") == "not-checked-untrusted-workflow" and
                isinstance(digest, str) and re.fullmatch("[0-9a-f]{64}", digest)):
            return None
        path = directory / "namespace-firewall-config.json"
        with path.open("rb") as material:
            if hashlib.file_digest(material, "sha256").hexdigest() != digest:
                return None
        return path
    except (OSError, ValueError):
        return None


def process(pid):
    path = Path(f"/proc/{pid}")
    fields = (path / "stat").read_text().rsplit(") ", 1)[1].split()
    require(fields[0] != "Z", "process-exited")
    return {"pid": int(pid), "parent": int(fields[1]), "start_ticks": int(fields[19]),
            "netns": (path / "ns/net").stat().st_ino}


def process_namespaces(held):
    require(live(held.fd) and process(held.identity["pid"]) == held.identity, "process-incarnation-changed")
    result = {}
    for kind in ("mnt", "net"):
        path = Path(f"/proc/{held.identity['pid']}/ns/{kind}")
        descriptor = os.open(path, os.O_RDONLY | os.O_CLOEXEC)
        try:
            info = os.fstat(descriptor)
            result[kind] = (info.st_dev, info.st_ino)
            current = path.stat()
            require(result[kind] == (current.st_dev, current.st_ino), "process-namespace-changed")
        finally:
            os.close(descriptor)
    require(process(held.identity["pid"]) == held.identity and live(held.fd), "process-incarnation-changed")
    return result


def live(fd):
    poller = select.poll()
    poller.register(fd, select.POLLIN)
    events = poller.poll(0)
    require(not any(mask & (select.POLLERR | select.POLLNVAL) for _, mask in events), "pidfd-unreadable")
    return not any(mask & (select.POLLIN | select.POLLHUP) for _, mask in events)


def preparation_binding(env, root, selection):
    reference = env.get("GITHUB_REF")
    require(env.get("GITHUB_EVENT_NAME") == "workflow_dispatch" and authorized_ref(reference),
            "unauthorized-prototype-ref")
    return {"head": env["GITHUB_SHA"], "run_id": env["GITHUB_RUN_ID"],
            "run_attempt": env["GITHUB_RUN_ATTEMPT"], "ref": reference,
            "cwd_sha256": hashed(str(root)), "selection_sha256": selection}


def bazel_client_identity(bazel):
    path = Path(bazel).resolve()
    with path.open("rb") as source:
        digest = hashlib.file_digest(source, "sha256").hexdigest()
    return {"path": str(path), "path_sha256": hashed(str(path)), "sha256": digest}


def bazel_server_state(held, output_base):
    base = Path(output_base)
    require(base.is_absolute() and str(base.resolve()) == output_base and base.is_dir(),
            "unsafe-prepared-output-base")
    directory = base.stat()
    path = Path(f"/proc/{held.identity['pid']}")
    credentials = dict(line.split(":", 1) for line in (path / "status").read_text().splitlines() if ":" in line)
    argv = (path / "cmdline").read_bytes()
    require(argv.endswith(b"\0") and argv.split(b"\0").count(os.fsencode("--output_base=" + output_base)) == 1,
            "prepared-server-output-base-mismatch")
    executable = path / "exe"
    before = executable.stat()
    with executable.open("rb") as source:
        digest = hashlib.file_digest(source, "sha256").hexdigest()
    after = executable.stat()
    require((before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns, before.st_ctime_ns) ==
            (after.st_dev, after.st_ino, after.st_size, after.st_mtime_ns, after.st_ctime_ns),
            "prepared-server-executable-changed")
    result = {
        "identity": held.identity,
        "uids": [int(value) for value in credentials["Uid"].split()],
        "gids": [int(value) for value in credentials["Gid"].split()],
        "groups": sorted(int(value) for value in credentials["Groups"].split()),
        "exe": {"dev": before.st_dev, "ino": before.st_ino,
                "path_sha256": hashed(os.readlink(executable)), "sha256": digest},
        "argv_sha256": hashed(argv),
        "output_base": {"path": output_base, "dev": directory.st_dev, "ino": directory.st_ino,
                        "uid": directory.st_uid}}
    require(process(held.identity["pid"]) == held.identity and live(held.fd),
            "prepared-server-incarnation-changed")
    return result


def bazel_preparation_comparison(receipt, binding, launcher_client):
    """Keep launcher differences observable without granting shutdown authority."""
    is_object = isinstance(receipt, dict)
    row = receipt if is_object else {}
    prepared_binding, prepared_client = row.get("binding"), row.get("client")
    binding_fields = ("head", "run_id", "run_attempt", "ref", "cwd_sha256", "selection_sha256")
    result = {
        "receipt_is_object": is_object,
        "receipt_keys_equal": is_object and set(row) == {"schema", "binding", "client", "server"},
        "schema_equal": row.get("schema") == 1,
        "binding_keys_equal": isinstance(prepared_binding, dict) and set(prepared_binding) == set(binding_fields),
        "client_keys_equal": isinstance(prepared_client, dict) and
                             set(prepared_client) == {"path", "path_sha256", "sha256"},
        "binding_equal": prepared_binding == binding,
        "client_equal": prepared_client == launcher_client,
        "launcher_observation_only": True}
    for name, client in (("prepared", prepared_client), ("launcher", launcher_client)):
        for field in ("path_sha256", "sha256"):
            value = client.get(field) if isinstance(client, dict) else None
            result[f"{name}_client_{field}"] = (
                value if isinstance(value, str) and re.fullmatch(r"[0-9a-f]{64}", value) else None)
    if not result["binding_equal"]:
        result["binding_fields_equal"] = {
            field: isinstance(prepared_binding, dict) and prepared_binding.get(field) == binding[field]
            for field in binding_fields}
    return result


def validate_bazel_preparation(receipt, binding, client, uid, gid, groups, namespace, observed):
    require(isinstance(receipt, dict) and set(receipt) == {"schema", "binding", "client", "server"} and
            receipt["schema"] == 1 and receipt["binding"] == binding and
            isinstance(client, dict) and set(client) == {"path", "path_sha256", "sha256"} and
            isinstance(client["path"], str) and Path(client["path"]).is_absolute() and receipt["client"] == client,
            "wrong-bazel-preparation-binding")
    server = receipt["server"]
    require(server == observed and server["identity"]["netns"] == namespace and
            server["uids"] == [uid] * 4 and server["gids"] == [gid] * 4 and
            sorted(server["groups"]) == sorted(groups) and server["output_base"]["uid"] == uid,
            "prepared-bazel-server-changed")


def write_bazel_preparation(info, out, plan_path):
    """Consume the action's one query; never discover or start a server here."""
    values = {}
    for line in info.splitlines():
        key, separator, value = line.partition(": ")
        require(separator and key not in values, "invalid-bazel-preparation-query")
        values[key] = value
    require(set(values) == {"bazel-bin", "server_pid", "output_base"} and
            values["server_pid"].isdecimal(), "invalid-bazel-preparation-query")
    require(Path(values["bazel-bin"]).is_absolute(), "unsafe-prepared-bazel-bin")
    root = Path.cwd().resolve()
    require(str(root) == os.environ["GITHUB_WORKSPACE"], "wrong-bazel-preparation-location")
    selection = json.loads((out / "selection.json").read_text())
    raw_plan = plan_path.read_bytes()
    plan = json.loads(raw_plan)
    binding = preparation_binding(os.environ, root, hashed(raw_plan))
    authority = plan.get("namespace_prototype", {})
    require(out == evidence_directory(os.environ, plan, selection), "wrong-bazel-preparation-location")
    require(plan.get("scope") == "namespace-prototype" and authority.get("prototype_only") is True and
            authority.get("ownership_proven") is False and authority.get("ref") == binding["ref"] and
            plan.get("outputs", {}).get("namespace_prototype") == "true" and
            plan.get("head") == binding["head"] and plan.get("run_id") == binding["run_id"] and
            plan.get("run_attempt") == binding["run_attempt"] and
            selection.get("selection") == binding["selection_sha256"] and selection.get("selected") is True,
            "wrong-bazel-preparation-authority")
    bazel = shutil.which("bazel")
    require(bazel is not None, "missing-native-bazel")
    held = HeldProcess(int(values["server_pid"]))
    try:
        server = bazel_server_state(held, values["output_base"])
        receipt = {"schema": 1, "binding": binding, "client": bazel_client_identity(bazel), "server": server}
        validate_bazel_preparation(receipt, binding, receipt["client"], os.getuid(), os.getgid(), os.getgroups(),
                                   Path("/proc/self/ns/net").stat().st_ino, server)
        destination = out / ".host-bazel-preparation.json"
        with open(destination, "x", opener=lambda path, flags: os.open(path, flags, 0o600)) as target:
            json.dump(receipt, target)
    finally:
        held.close()
    return values["bazel-bin"]


def read_bazel_preparation(path, uid):
    descriptor = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(descriptor) as source:
        identity = os.fstat(source.fileno())
        require(stat.S_ISREG(identity.st_mode) and identity.st_uid == uid and
                stat.S_IMODE(identity.st_mode) == 0o600, "unsafe-bazel-preparation-receipt")
        receipt = json.load(source)
        require(path.lstat() == os.fstat(source.fileno()), "bazel-preparation-receipt-changed")
        path.unlink()
    return receipt


def tiny_contract(uid, gid, groups, cwd, environment, namespace):
    return {"payload": "identity-loopback", "uid": uid, "gid": gid, "groups": sorted(groups),
            "cwd_sha256": hashed(str(cwd)), "env_sha256": hashed(environment), "netns": namespace,
            "native_invoked": False, "ownership_proven": False}


class HeldProcess:
    def __init__(self, pid, expected=None):
        require(type(pid) is int and pid > 1 and pid != os.getpid(), "unsafe-process-id")
        self.fd = os.pidfd_open(pid, 0)
        try:
            self.identity = process(pid)
            require(live(self.fd), "process-exited")
            if expected is not None:
                require(self.identity == expected, "process-incarnation-changed")
        except BaseException:
            os.close(self.fd)
            raise

    def signal(self, number):
        if live(self.fd):
            try:
                actual = process(self.identity["pid"])
            except (OSError, Unsupported):
                if not live(self.fd):
                    return
                raise
            require(all(actual[k] == self.identity[k] for k in ("pid", "start_ticks", "netns")),
                    "process-incarnation-changed")
            try:
                signal.pidfd_send_signal(self.fd, number, None, 0)
            except ProcessLookupError:
                pass

    def wait(self, seconds):
        deadline = time.monotonic() + seconds
        poller = select.poll()
        poller.register(self.fd, select.POLLIN)
        while live(self.fd):
            remaining = deadline - time.monotonic()
            require(remaining > 0, "old-bazel-server-survived")
            poller.poll(max(1, int(remaining * 1000)))

    def stop(self):
        if self.fd is None:
            return
        self.signal(signal.SIGTERM)
        deadline = time.monotonic() + 10
        while live(self.fd) and time.monotonic() < deadline:
            time.sleep(0.025)
        if live(self.fd):
            self.signal(signal.SIGKILL)
        deadline = time.monotonic() + 2
        while live(self.fd) and time.monotonic() < deadline:
            time.sleep(0.025)
        require(not live(self.fd), "owned-process-did-not-exit")

    def close(self):
        if self.fd is not None:
            os.close(self.fd)
            self.fd = None


def tcp(family):
    with socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6, socket.SOCK_STREAM) as connection:
        connection.settimeout(5)
        try:
            connection.connect((ENDPOINTS[family], 443))
            return {"family": family, "outcome": "connected", "errno": 0}
        except OSError as error:
            outcome = "rejected" if error.errno in REJECT_ERRNOS else "unknown"
            return {"family": family, "outcome": outcome, "errno": error.errno}


def baseline_state(row):
    if row.get("family") in (4, 6) and row.get("outcome") == "connected" and row.get("errno") == 0:
        return "connected"
    if row.get("family") == 6 and row.get("outcome") == "rejected" and row.get("errno") == errno.ENETUNREACH:
        return "ipv6-unreachable-enetunreach"
    return "unknown"


def control_pass(before, during):
    # An unreachable baseline cannot show that the restriction caused a refusal.
    return (baseline_state(before) == "connected"
            and during.get("outcome") == "rejected" and during.get("errno") in REJECT_ERRNOS
            and before.get("family") == during.get("family"))


def control_coverage(before, during):
    if control_pass(before, during):
        return "positive-before-refused-during"
    if (baseline_state(before) == "ipv6-unreachable-enetunreach" and during.get("family") == 6
            and during.get("outcome") == "rejected" and during.get("errno") in REJECT_ERRNOS):
        return "unproven-ipv6-baseline-unreachable"
    return "unknown"


def loopback():
    result = []
    for address in ("127.0.0.1", "127.73.29.11", "::1"):
        family = socket.AF_INET6 if ":" in address else socket.AF_INET
        with socket.socket(family, socket.SOCK_STREAM) as listener:
            listener.bind((address, 0))
            listener.listen(1)
            with socket.socket(family, socket.SOCK_STREAM) as client:
                client.settimeout(2)
                client.connect(listener.getsockname())
                accepted, _ = listener.accept()
                with accepted:
                    client.sendall(b"loopback")
                    require(accepted.recv(8) == b"loopback", "loopback-unhealthy")
        result.append({"address": address, "healthy": True})
    return result


def check_links(links, bridge):
    allowed = {"lo", bridge}
    indices = {row["ifindex"]: row["ifname"] for row in links}
    for row in links:
        if row["ifname"] in allowed:
            continue
        master = row.get("master")
        if isinstance(master, int):
            master = indices.get(master)
        require(row.get("linkinfo", {}).get("info_kind") == "veth" and master == bridge, "outside-interface")
    return set(indices.values())


def check_routes(routes, subnets, interfaces=("lo", "docker0")):
    networks = [ipaddress.ip_network(value, strict=True) for value in subnets]
    private = [ipaddress.ip_network(value) for value in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7")]
    require(all(any(net.version == base.version and net.subnet_of(base) for base in private) for net in networks),
            "nonprivate-docker-subnet")
    for row in routes:
        destination = row.get("dst", "default")
        require(destination != "default", "default-route")
        network = ipaddress.ip_network(destination, strict=False)
        kernel_multicast = (network == ipaddress.ip_network("ff00::/8") and row.get("type") == "multicast"
                            and row.get("dev") in interfaces)
        require(network.is_loopback or (network.is_link_local and row.get("dev") in interfaces) or kernel_multicast or
                any(network.version == own.version and network.subnet_of(own) for own in networks),
                "outside-route")


def firewall_rules(family, bridge, subnets):
    loop = "127.0.0.0/8" if family == 4 else "::1/128"
    networks = [str(ipaddress.ip_network(value)) for value in subnets if ipaddress.ip_network(value).version == family]
    output = [["-o", "lo", "-d", loop, "-j", "ACCEPT"]]
    forward = []
    for network in networks:
        output.append(["-o", bridge, "-d", network, "-j", "ACCEPT"])
        forward.append(["-i", bridge, "-o", bridge, "-s", network, "-d", network, "-j", "ACCEPT"])
    reject = ["-j", "REJECT", "--reject-with", "icmp-admin-prohibited" if family == 4 else "icmp6-adm-prohibited"]
    return {"OUTPUT": output + [reject], "FORWARD": forward + [reject]}


def canary_start_error(raw):
    if isinstance(raw, str):
        raw = raw.encode("utf-8", errors="replace")
    if isinstance(raw, bytes):
        for classification, rule, pattern in CANARY_START_ERROR_RULES:
            if re.search(pattern, raw):
                return {"classification": classification, "rule": rule}
    return {"classification": "unknown", "rule": "unrecognized"}


def canary_state(state):
    state = state if isinstance(state, dict) else {}
    status = state.get("Status")
    result = {"Status": status if status in (
        "created", "restarting", "running", "removing", "paused", "exited", "dead") else "unknown"}
    for key in ("Running", "OOMKilled", "Dead"):
        result[key] = state.get(key) if type(state.get(key)) is bool else None
    for key in ("Pid", "ExitCode"):
        value = state.get(key)
        result[key] = value if type(value) is int and (key != "Pid" or value >= 0) else None
    return result


def canary_component_hashes(row):
    require(isinstance(row, dict), "invalid-canary-inspection")
    return {key: hashed(row.get(key)) for key in CANARY_IDENTITY_FIELDS}


def canary_identity(row):
    require(isinstance(row, dict) and isinstance(row.get("Config"), dict), "invalid-canary-inspection")
    require(isinstance(row.get("Id"), str) and re.fullmatch(r"[0-9a-f]{64}", row["Id"]) is not None,
            "invalid-canary-id")
    require(isinstance(row.get("Created"), str) and bool(row["Created"]) and
            isinstance(row.get("Image"), str) and bool(row["Image"]) and
            isinstance(row.get("Name"), str) and row["Name"].startswith("/") and len(row["Name"]) > 1 and
            isinstance(row["Config"].get("Labels"), dict) and
            row["Config"]["Labels"].get(CANARY_OWNER_LABEL) == "canary", "unowned-canary")
    return hashed({key: row[key] for key in CANARY_IDENTITY_FIELDS})


def canary_configuration(row, image, image_id, image_env, mode, name):
    canary_identity(row)
    require(isinstance(row.get("HostConfig"), dict), "invalid-canary-inspection")
    config, host = row["Config"], row["HostConfig"]
    require(row["Image"] == image_id and config["Image"] == image and row["Name"] == "/" + name and
            config.get("Entrypoint") == list(CANARY_ENTRYPOINT) and config.get("Cmd") == list(CANARY_COMMAND) and
            config.get("User") == "0:0" and config.get("Env") == image_env and
            not row["Mounts"] and host["NetworkMode"] == mode and host["NanoCpus"] == 250000000 and
            host["Memory"] == 134217728 and host["ReadonlyRootfs"] is True and host.get("PidsLimit") == 32 and
            host.get("Privileged") is False and not host.get("Binds") and not host.get("Devices") and
            not host.get("CapAdd") and host.get("CapDrop") == ["ALL"] and not host.get("PidMode") and
            host.get("SecurityOpt") == ["no-new-privileges"], "changed-proof-canary")


def hashed_leaves(value, path, schema, result):
    if isinstance(value, dict) and value:
        for key, child in value.items():
            known = isinstance(schema, dict) and key in schema
            segment = ("field", key) if known else ("key_sha256", hashed(key))
            hashed_leaves(child, path + (segment,), schema[key] if known else None, result)
    elif isinstance(value, list) and value:
        for index, child in enumerate(value):
            hashed_leaves(child, path + (("index", index),), schema, result)
    else:
        result[path] = hashed(value)


def changed_hash_leaves(old, new):
    return [{"path": [{kind: value} for kind, value in path],
             "before_present": path in old, "after_present": path in new,
             "before_sha256": old.get(path), "after_sha256": new.get(path)}
            for path in sorted(old.keys() | new.keys())
            if (path in old) != (path in new) or old.get(path) != new.get(path)]


def object_changes(before, after):
    changed = []
    for kind in OBJECT_SCHEMAS:
        identity_key = "Name" if kind == "volume" else "Id"
        old, new = {}, {}
        for snapshot, result in ((before, old), (after, new)):
            for index, identity in enumerate(snapshot[kind + "_inventory"]):
                leaves = result.setdefault(hashed(identity), {})
                hashed_leaves(index, (("field", "inventory-order"), ("index", index)), None, leaves)
            occurrences = {}
            for index, row in enumerate(snapshot[kind]):
                identity = hashed(row.get(identity_key)) if isinstance(row, dict) else hashed(None)
                occurrence = occurrences.get(identity, 0)
                occurrences[identity] = occurrence + 1
                leaves = result.setdefault(identity, {})
                root = (("field", "inspection"), ("index", occurrence))
                hashed_leaves(index, root + (("field", "inspection-order"),), None, leaves)
                hashed_leaves(row, root, OBJECT_SCHEMAS[kind], leaves)
        for identity in sorted(old.keys() | new.keys()):
            for leaf in changed_hash_leaves(old.get(identity, {}), new.get(identity, {})):
                changed.append({"object_kind": kind, "id_sha256": identity, **leaf})
    return changed


def predefined_bridge_replacement(before, after, previous, current):
    if not all(isinstance(value, dict) for value in (before, after, previous, current)):
        return None
    public_keys = {"containers", "container_config", "networks", "network_config", "volumes", "volume_config"}
    private_keys = {"container", "network", "volume", "container_inventory", "network_inventory", "volume_inventory"}
    network_keys = {"networks", "network_config"}
    if (not public_keys <= before.keys() or before.keys() != after.keys() or
            not private_keys <= previous.keys() or previous.keys() != current.keys() or
            any(before[key] != after[key] for key in before if key not in network_keys) or
            any(previous[key] != current[key] for key in previous if key not in ("network", "network_inventory"))):
        return None
    pairs = []
    for projection, snapshot in ((before, previous), (after, current)):
        inventory, rows = snapshot["network_inventory"], snapshot["network"]
        if (not isinstance(inventory, list) or not isinstance(rows, list) or
                not all(isinstance(identity, str) and re.fullmatch(r"[0-9a-f]{64}", identity) for identity in inventory) or
                not all(isinstance(row, dict) and isinstance(row.get("Id"), str) and
                        re.fullmatch(r"[0-9a-f]{64}", row["Id"]) for row in rows)):
            return None
        if (inventory != sorted(inventory) or len(set(inventory)) != len(inventory) or
                [row["Id"] for row in rows] != inventory or projection["networks"] != inventory or
                projection["network_config"] != hashed(rows)):
            return None
        bridge = [row for row in rows if row.get("Name") == "bridge"]
        if (len(bridge) != 1 or bridge[0].get("Driver") != "bridge" or
                not isinstance(bridge[0].get("Created"), str) or not bridge[0]["Created"]):
            return None
        pairs.append(bridge[0])
    old, new = pairs
    old_ids, new_ids = set(previous["network_inventory"]), set(current["network_inventory"])
    if old_ids - new_ids != {old["Id"]} or new_ids - old_ids != {new["Id"]}:
        return None
    if ([row for row in previous["network"] if row["Id"] != old["Id"]] !=
            [row for row in current["network"] if row["Id"] != new["Id"]] or
            {key: value for key, value in old.items() if key not in ("Id", "Created")} !=
            {key: value for key, value in new.items() if key not in ("Id", "Created")}):
        return None
    # Daemon startup recreates only the predefined bridge; its new Id also
    # determines its position in the inventory passed to Docker inspection.
    # https://github.com/moby/moby/blob/v28.0.4/daemon/daemon_unix.go#L888-L903
    return {"matched": True, "name_sha256": hashed(old["Name"]),
            "before_id_sha256": hashed(old["Id"]), "after_id_sha256": hashed(new["Id"]),
            "derived_order_changed": previous["network_inventory"].index(old["Id"]) !=
                                     current["network_inventory"].index(new["Id"]),
            "fields": [{"property": field, "before_present": True, "after_present": True,
                        "before_sha256": hashed(old[field]), "after_sha256": hashed(new[field]),
                        "equal": old[field] == new[field]} for field in ("Id", "Created")]}


def canary_runtime_changes(before, after):
    old, new = {}, {}
    root = (("field", "HostConfig"),)
    hashed_leaves(before, root, CANARY_RUNTIME_SCHEMA, old)
    hashed_leaves(after, root, CANARY_RUNTIME_SCHEMA, new)
    before_hash, after_hash = hashed(before), hashed(after)
    return {"before_sha256": before_hash, "after_sha256": after_hash,
            "changed": before_hash != after_hash, "changed_leaves": changed_hash_leaves(old, new)}


def native_command(words, plan, selection, *, root=None, runner_temp=None):
    r = plan.get("namespace_prototype")
    require(isinstance(r, dict) and r.get("prototype_only") is True and r.get("ownership_proven") is False,
            "missing-prototype-authority")
    require(authorized_ref(r.get("ref")) and plan.get("scope") == "namespace-prototype" and
            plan.get("event") == "workflow_dispatch" and plan.get("selection_complete") is True and
            plan.get("outputs", {}).get("planner_failed") == "false" and
            plan.get("outputs", {}).get("namespace_prototype") == "true", "wrong-prototype-authority")
    if r["ref"] != REF:
        _, group = configured_entry(plan, selection)
        root = root or os.environ["GITHUB_WORKSPACE"]
        runner_temp = runner_temp or os.environ["RUNNER_TEMP"]
        prefix = [*group["startup_flags"], "test", "--config=ci", *group["flags"]]
        if group.get("run_under"):
            cpu = str(Path(runner_temp) / "go-test-events/cpu")
            prefix += ["--run_under=" + str(Path(root) / group["run_under"]) + " --bazel",
                       "--test_env=GO_CPU_DIR=" + cpu, "--test_env=GITHUB_JOB", "--test_env=GITHUB_ACTION",
                       "--sandbox_writable_path=" + cpu]
        prefix.append("--nozip_undeclared_test_outputs")
        require(words[:len(prefix)] == prefix and len(words) == len(prefix) + 4 and
                words[-4].startswith("--build_event_json_file=") and
                words[-3] == "--nobuild_event_json_file_path_conversion" and
                words[-2].startswith("--execution_log_compact_file=") and
                words[-1].startswith("--target_pattern_file="), "changed-native-command")
        return group
    require(selection.get("selected") is True and selection.get("labels") == [LABEL], "wrong-native-selection")
    chosen = [e for e in plan["entries"] if e["selected"]]
    require(len(chosen) == 1 and chosen[0]["entry"] == "pi-envoy-1", "wrong-native-selection")
    g = chosen[0]["groups"][0]
    require(g["startup_flags"] == [] and g["flags"] == CONTROLS and not g.get("run_under") and
            g["command"] == "test" and g["execution"] == "bazel" and g["count"] == 1,
            "changed-native-command")
    require(words[:2] == ["test", "--config=ci"] and words[2:6] == CONTROLS and
            words[6:7] == ["--nozip_undeclared_test_outputs"] and len(words) == 11 and
            words[7].startswith("--build_event_json_file=") and
            words[8] == "--nobuild_event_json_file_path_conversion" and
            words[9].startswith("--execution_log_compact_file=") and
            words[10].startswith("--target_pattern_file="), "changed-native-command")
    return g


def lifecycle_rows(rows, observed, namespace):
    groups = {}
    for row in rows:
        require(row.get("label") == LABEL and row.get("service") == "nats" and
                type(row.get("pid")) is int and str(row.get("start_ticks", "")).isdigit(), "invalid-service-receipt")
        key = (row["pid"], int(row["start_ticks"]))
        groups.setdefault(key, []).append(row)
    require(len(groups) == 2, "missing-native-services")
    topology = set()
    result = []
    for key, parts in groups.items():
        require([r.get("part") for r in parts] == ["launch", "healthy", "stop"], "incomplete-service-lifecycle")
        first, healthy, stopped = parts
        stable = ("pid", "start_ticks", "incarnation", "sha256", "state_root", "mode", "fixture")
        require(all(all(r.get(k) == first.get(k) for k in stable) for r in parts), "changed-service-identity")
        require(healthy.get("readiness") == stopped.get("readiness") == "passed" and
                stopped.get("exit_code") == 0 and stopped.get("wrapper_exit_code") in (0, 143), "failed-service-lifecycle")
        require(key in observed and observed[key]["netns"] == namespace and
                observed[key]["exe_sha256"] == first["sha256"], "missing-service-process-witness")
        for endpoint in ("client", "monitor"):
            value = healthy.get(endpoint, "")
            host, _, port = value.rpartition(":")
            address = ipaddress.ip_address(host)
            require(address.version == 4 and address.is_loopback and port.isdigit() and 0 < int(port) < 65536 and
                    stopped.get(endpoint) == value, "nonprivate-service-endpoint")
        topology.add((first.get("mode"), first.get("fixture") is not None))
        result.append({"pid": key[0], "start_ticks": key[1], "netns": namespace,
                       "mode": first["mode"], "exe_sha256": first["sha256"], "complete": True})
    require(topology == {("core", False), ("jetstream", True)}, "changed-native-topology")
    return result


def validate_spawn_witness(row, *, native=False):
    fields = {"pid", "start_ticks", "netns", "uid", "gid", "groups", "mount_namespace_sha256", "canaries", "dns"}
    if native and isinstance(row, dict) and "binding" in row:
        fields.add("binding")
    if native:
        fields |= {"prototype_only", "ownership_proven", "label", "argv_sha256", "env_sha256", "cwd_sha256"}
    else:
        fields.add("parent")
    require(isinstance(row, dict) and set(row) == fields and
            all(type(row.get(key)) is int and row[key] >= 0 for key in ("pid", "start_ticks", "netns", "uid", "gid")) and
            row["pid"] > 0 and row["start_ticks"] > 0 and row["netns"] > 0 and
            isinstance(row["groups"], list) and all(type(group) is int and group >= 0 for group in row["groups"]),
            "unsafe-spawn-witness")
    for key in ("mount_namespace_sha256", *(("argv_sha256", "env_sha256", "cwd_sha256") if native else ())):
        require(isinstance(row[key], str) and re.fullmatch(r"[0-9a-f]{64}", row[key]), "unsafe-spawn-witness")
    require(isinstance(row["canaries"], list) and len(row["canaries"]) == 2, "unsafe-spawn-witness")
    for family, canary in zip((4, 6), row["canaries"]):
        require(isinstance(canary, dict) and set(canary) == {"family", "netns", "outcome", "errno"} and
                type(canary["family"]) is int and canary["family"] == family and
                type(canary["netns"]) is int and canary["netns"] == row["netns"] and
                canary["outcome"] in ("connected", "rejected", "unknown") and
                (canary["errno"] is None or type(canary["errno"]) is int), "unsafe-spawn-witness")
    validate_dns_control(row["dns"], row["netns"])
    if native:
        require(row["prototype_only"] is True and row["ownership_proven"] is False and
                row["label"] in {label for labels in HOST_TARGETS.values() for label in labels}, "unsafe-spawn-witness")
        if "binding" in row:
            binding = row["binding"]
            require(isinstance(binding, dict), "unsafe-spawn-witness")
            validate_provider_binding(row, {"TEST_TARGET": row["label"], "GITHUB_SHA": binding.get("head"),
                "GITHUB_RUN_ID": binding.get("run_id"), "GITHUB_RUN_ATTEMPT": binding.get("run_attempt")})
    else:
        require(type(row["parent"]) is int and row["parent"] > 0, "unsafe-spawn-witness")


def service_receipt_projection(row, label):
    if row.get("resource_kind") == "container":
        return container_receipt_projection(row, label)
    require(row.get("label") == label and row.get("service") in ("postgres", "nats", "seaweedfs") and
            row.get("part") in ("launch", "healthy", "stop") and type(row.get("pid")) is int and row["pid"] > 0 and
            str(row.get("start_ticks", "")).isdecimal() and isinstance(row.get("sha256"), str) and
            re.fullmatch(r"[0-9a-f]{64}", row["sha256"]), "unsafe-service-receipt")
    result = {key: row[key] for key in ("label", "service", "part", "pid", "sha256")}
    result["start_ticks"] = int(row["start_ticks"])
    for key, choices in (("mode", ("core", "jetstream")), ("readiness", ("pending", "passed", "not-ready"))):
        if key in row:
            require(row[key] in choices, "unsafe-service-receipt")
            result[key] = row[key]
    for key in ("exit_code", "wrapper_exit_code"):
        if key in row:
            require(row[key] is None or type(row[key]) is int, "unsafe-service-receipt")
            result[key] = row[key]
    result["record_sha256"] = hashed(row)
    for key in ("exe", "executable", "state_root", "endpoint", "client", "monitor", "fixture", "settings", "incarnation"):
        if key in row:
            result[key + "_sha256"] = hashed(row[key])
    return result


def original_environment():
    # Python can coerce locale variables before the native command sees them.
    result = {}
    for entry in Path("/proc/self/environ").read_bytes().split(b"\0"):
        if entry:
            name, value = os.fsdecode(entry).split("=", 1)
            require(name not in result, "duplicate-native-environment-name")
            result[name] = value
    return result


def validate_provider_binding(entry, environment):
    label = environment.get("TEST_TARGET")
    binding = entry.get("binding", {})
    require(label in BROWSER_SOURCES and entry.get("label") == label and isinstance(binding, dict) and
            set(binding) == {"head", "run_id", "run_attempt", "ref", "cwd_sha256", "selection_sha256"} and
            binding["ref"] == HOST_PREFIX + BROWSER_SOURCES[label] and
            isinstance(binding["head"], str) and re.fullmatch(r"[0-9a-f]{40}", binding["head"]) and
            binding["head"] == environment.get("GITHUB_SHA") and
            binding["run_id"] == environment.get("GITHUB_RUN_ID") and
            binding["run_attempt"] == environment.get("GITHUB_RUN_ATTEMPT") and
            all(isinstance(binding[key], str) and binding[key].isdecimal() and int(binding[key]) > 0
                for key in ("run_id", "run_attempt")) and
            all(isinstance(binding[key], str) and re.fullmatch(r"[0-9a-f]{64}", binding[key])
                for key in ("cwd_sha256", "selection_sha256")), "wrong-provider-source-binding")
    return binding


def browser_entry_binding(environment, label):
    root = Path(environment["GITHUB_WORKSPACE"])
    plan_path = Path(environment["RUNNER_TEMP"]) / "configured-plan/configured-plan.json"
    raw = plan_path.read_bytes()
    plan = json.loads(raw)
    source = BROWSER_SOURCES[label]
    original = plan["namespace_prototype"]["original_configured_unit"]
    out = Path(environment["RUNNER_TEMP"]) / f"bazel-test/{original['caller']}-{original['unit']}-{original['leg']}"
    selection = json.loads((out / "selection.json").read_text())
    configured_entry(plan, selection)
    require(plan["namespace_prototype"]["ref"] == HOST_PREFIX + source and
            label in selection["labels"] and selection["selection"] == hashed(raw), "wrong-provider-source-binding")
    binding = preparation_binding(environment | {"GITHUB_REF": HOST_PREFIX + source,
        "GITHUB_EVENT_NAME": plan["event"]}, root, hashed(raw))
    require(plan["head"] == binding["head"] and plan["run_id"] == binding["run_id"] and
            plan["run_attempt"] == binding["run_attempt"], "wrong-provider-source-binding")
    return validate_provider_binding({"label": label, "binding": binding}, environment)


def provider_context(environment):
    path = Path(environment["TEST_UNDECLARED_OUTPUTS_DIR"]) / "netns-test-entry.json"
    require(path.stat().st_size <= 16384, "oversized-provider-context")
    entry = json.loads(path.read_text())
    validate_spawn_witness(entry, native=True)
    validate_provider_binding(entry, environment)
    namespace = Path("/proc/self/ns/net").stat().st_ino
    dropins = list(Path("/run/systemd/system/docker.service.d").glob("90-pi-netns-pi-netns-private-*-net-*-pid-*.conf"))
    require(entry["netns"] == namespace and len(dropins) == 1 and namespace_dropin(dropins[0], namespace),
            "provider-not-in-approved-namespace")
    return entry


def local_docker(arguments):
    done = subprocess.run(["docker", *arguments], capture_output=True, timeout=5)
    require(done.returncode == 0 and len(done.stdout) <= 1048576, "provider-docker-observation-unavailable")
    return done.stdout


def kernel_start_ticks(pid):
    return int(Path(f"/proc/{pid}/stat").read_text().rsplit(") ", 1)[1].split()[19])


def container_snapshot(container, image, *, healthy):
    rows = json.loads(local_docker(["inspect", "--type=container", container]))
    require(isinstance(rows, list) and len(rows) == 1, "ambiguous-provider-container")
    row = rows[0]
    cid, state = row["Id"], row["State"]
    require(isinstance(cid, str) and re.fullmatch(r"[0-9a-f]{64}", cid) and
            row["Name"] == "/" + container and row["Config"]["Image"] == image and
            state["Running"] is True and type(state["Pid"]) is int and state["Pid"] > 0 and
            re.fullmatch(r"sha256:[0-9a-f]{64}", row["Image"]), "changed-provider-container")
    pid = state["Pid"]
    ticks = kernel_start_ticks(pid)
    namespace = local_docker(["exec", cid, "readlink", "/proc/self/ns/net"]).decode().strip()
    match = re.fullmatch(r"net:\[([1-9][0-9]*)\]", namespace)
    require(match is not None, "unreadable-provider-container-namespace")
    digest = local_docker(["exec", cid, "sh", "-c",
                          "sha256sum /proc/1/exe" if healthy else 'sha256sum "$(command -v postgres)"']).decode().split()
    require(len(digest) == 2 and re.fullmatch(r"[0-9a-f]{64}", digest[0]) and
            kernel_start_ticks(pid) == ticks, "changed-provider-container-process")
    mode = row["HostConfig"]["NetworkMode"]
    require(mode in ("default", "bridge", "host", "none"), "unsupported-provider-container-network")
    return {"container_id": cid, "image_id": row["Image"], "pid": pid, "start_ticks": ticks,
            "netns": int(match[1]), "mode": mode, "executable_sha256": digest[0],
            "created_at": row["Created"], "started_at": state["StartedAt"],
            "config_sha256": hashed(row["Config"]), "host_config_sha256": hashed(row["HostConfig"]),
            "mounts_sha256": hashed(row["Mounts"])}


def container_terminal_events(raw, cid):
    require(len(raw) <= 1048576, "oversized-provider-container-events")
    events = {}
    for line in raw.splitlines():
        require(len(line) <= 65536, "oversized-provider-container-event")
        row = json.loads(line)
        require(row.get("Type") == "container" and row.get("Actor", {}).get("ID") == cid,
                "wrong-provider-container-event")
        action = row.get("Action")
        if action not in ("die", "destroy"):
            continue
        require(action not in events and type(row.get("timeNano")) is int and row["timeNano"] > 0,
                "ambiguous-provider-container-event")
        events[action] = row
    require(set(events) == {"die", "destroy"}, "missing-provider-container-stop-events")
    exit_code = events["die"]["Actor"].get("Attributes", {}).get("exitCode")
    require(isinstance(exit_code, str) and exit_code.isdecimal() and 0 <= int(exit_code) <= 255 and
            events["destroy"]["timeNano"] >= events["die"]["timeNano"], "unsafe-provider-container-exit")
    return int(exit_code), events["die"]["timeNano"], events["destroy"]["timeNano"]


def postgres_lifecycle(phase, container, image, state_root, settings):
    require(phase in ("launch", "healthy", "remove") and len(settings) <= 16384 and
            re.fullmatch(r"[^\s]+@sha256:[0-9a-f]{64}", image), "invalid-postgres-lifecycle-arguments")
    entry = provider_context(os.environ)
    path = Path(os.environ["TEST_UNDECLARED_OUTPUTS_DIR"]) / ("services-lifecycle-postgres-" + hashed(container) + ".jsonl")
    previous = []
    if path.exists():
        require(not path.is_symlink() and path.stat().st_uid == os.getuid() and path.stat().st_size <= 65536,
                "unsafe-provider-receipt-file")
        previous = [json.loads(line) for line in path.read_text().splitlines()]
    require(len(previous) <= 3 and all(row["binding"] == entry["binding"] and row["label"] == entry["label"]
                                      for row in previous), "changed-provider-receipt-binding")
    base = {"resource_kind": "container", "service": "postgres", "label": entry["label"], "binding": entry["binding"],
            "source_image_sha256": hashed(image), "state_root_sha256": hashed(state_root),
            "endpoint_sha256": hashed(str(Path(state_root) / ".s.PGSQL.5432")),
            "native_settings_sha256": hashed(json.loads(settings)), "invocation_netns": entry["netns"]}
    require(not previous or all(previous[0].get(key) == value for key, value in base.items()),
            "changed-provider-launch-inputs")
    if phase in ("launch", "healthy"):
        snapshot = container_snapshot(container, image, healthy=phase == "healthy")
        require((snapshot["netns"] == entry["netns"]) == (snapshot["mode"] == "host"),
                "changed-provider-container-placement")
        if phase == "launch":
            require(not previous, "duplicate-provider-launch")
            rows = [base | snapshot | {"event": event, "part": "launch", "readiness": "pending",
                    "exit_code": None, "daemon_event_time_ns": None, "removed": False,
                    "original_process_exited": None, "observation_ns": time.monotonic_ns()} for event in ("create", "start")]
        else:
            require(len(previous) == 2 and previous[0]["event"] == "create" and previous[1]["event"] == "start" and
                    all(snapshot[key] == previous[0][key] for key in snapshot) and
                    Path(state_root, ".s.PGSQL.5432").is_socket(), "changed-provider-readiness-identity")
            rows = [base | snapshot | {"event": "readiness", "part": "healthy", "readiness": "passed",
                    "exit_code": None, "daemon_event_time_ns": None, "removed": False,
                    "original_process_exited": None, "observation_ns": time.monotonic_ns()}]
    else:
        require([row["event"] for row in previous] in (["create", "start"], ["create", "start", "readiness"]),
                "missing-provider-launch")
        first = previous[0]
        raw = local_docker(["events", "--since", first["created_at"], "--until", str(int(time.time()) + 1),
                            "--filter", "type=container", "--filter", "container=" + first["container_id"],
                            "--format", "{{json .}}"])
        exit_code, stopped, removed = container_terminal_events(raw, first["container_id"])
        try:
            exited = kernel_start_ticks(first["pid"]) != first["start_ticks"]
        except (FileNotFoundError, ProcessLookupError):
            exited = True
        require(exited, "provider-container-process-survived")
        rows = [first | {"event": event, "part": "stop", "readiness": "passed" if len(previous) == 3 else "not-ready",
                "exit_code": exit_code, "daemon_event_time_ns": stamp, "removed": event == "remove",
                "original_process_exited": True, "observation_ns": time.monotonic_ns()}
                for event, stamp in (("stop", stopped), ("remove", removed))]
    flags = os.O_WRONLY | os.O_APPEND | os.O_CREAT | os.O_NOFOLLOW
    descriptor = os.open(path, flags, 0o600)
    with os.fdopen(descriptor, "a") as output:
        for row in rows:
            container_receipt_projection(row, entry["label"])
            encoded = json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n"
            require(len(encoded.encode()) <= 16384, "oversized-provider-receipt")
            output.write(encoded)


def container_receipt_projection(row, label):
    fields = {"resource_kind", "service", "label", "binding", "container_id", "image_id", "pid", "start_ticks",
              "netns", "mode", "executable_sha256", "created_at", "started_at", "config_sha256",
              "host_config_sha256", "mounts_sha256", "source_image_sha256", "state_root_sha256",
              "endpoint_sha256", "native_settings_sha256", "invocation_netns", "event", "part", "readiness",
              "exit_code", "daemon_event_time_ns", "removed", "original_process_exited", "observation_ns"}
    require(set(row) == fields and row["label"] == label and row["resource_kind"] == "container" and
            row["service"] == "postgres" and row["event"] in ("create", "start", "readiness", "stop", "remove") and
            row["part"] in ("launch", "healthy", "stop") and row["readiness"] in ("pending", "passed", "not-ready") and
            row["mode"] in ("default", "bridge", "host", "none") and
            all(type(row[key]) is int and row[key] > 0 for key in ("pid", "start_ticks", "netns", "invocation_netns", "observation_ns")) and
            re.fullmatch(r"[0-9a-f]{64}", row["container_id"]) and
            re.fullmatch(r"sha256:[0-9a-f]{64}", row["image_id"]) and
            type(row["removed"]) is bool and (row["original_process_exited"] is None or row["original_process_exited"] is True) and
            (row["exit_code"] is None or type(row["exit_code"]) is int and 0 <= row["exit_code"] <= 255) and
            (row["daemon_event_time_ns"] is None or type(row["daemon_event_time_ns"]) is int and row["daemon_event_time_ns"] > 0),
            "unsafe-provider-container-receipt")
    for key in ("executable_sha256", "config_sha256", "host_config_sha256", "mounts_sha256", "source_image_sha256",
                "state_root_sha256", "endpoint_sha256", "native_settings_sha256"):
        require(isinstance(row[key], str) and re.fullmatch(r"[0-9a-f]{64}", row[key]), "unsafe-provider-container-receipt")
    for key in ("created_at", "started_at"):
        require(isinstance(row[key], str) and re.fullmatch(r"[0-9T:.Z+-]{20,40}", row[key]), "unsafe-provider-container-receipt")
    binding = row["binding"]
    validate_provider_binding({"label": label, "binding": binding}, {
        "TEST_TARGET": label, "GITHUB_SHA": binding["head"], "GITHUB_RUN_ID": binding["run_id"],
        "GITHUB_RUN_ATTEMPT": binding["run_attempt"]})
    return row | {"record_sha256": hashed(row)}



def dns_lookup():
    row = {"netns": Path("/proc/self/ns/net").stat().st_ino,
           "outcome": "unknown", "error": None, "addresses": 0}
    try:
        addresses = socket.getaddrinfo(DNS_NAME, None, type=socket.SOCK_STREAM)
        if addresses:
            row.update(outcome="resolved", addresses=len(addresses))
    except socket.gaierror as error:
        for name in DNS_ERRORS:
            if error.errno == getattr(socket, name):
                row.update(outcome="rejected", error=name)
                break
    return row


def validate_dns_control(row, namespace):
    require(isinstance(row, dict) and set(row) == {"name", "netns", "outcome", "error", "addresses"} and
            row["name"] == DNS_NAME and type(row["netns"]) is int and row["netns"] > 0 and row["netns"] == namespace and
            type(row["addresses"]) is int and (
                row["outcome"] == "resolved" and row["error"] is None and row["addresses"] > 0 or
                row["outcome"] == "rejected" and row["error"] in DNS_ERRORS and row["addresses"] == 0 or
                row["outcome"] == "unknown" and row["error"] is None and row["addresses"] == 0),
            "unsafe-dns-control")


def dns_canary():
    namespace = Path("/proc/self/ns/net").stat().st_ino
    unknown = {"name": DNS_NAME, "netns": namespace, "outcome": "unknown", "error": None, "addresses": 0}
    try:
        command = subprocess.run([sys.executable, "-B", str(Path(__file__).resolve()), "--dns-probe"],
                                 stdin=subprocess.DEVNULL, capture_output=True, timeout=6, check=False)
        if command.returncode != 0 or len(command.stdout) > 4096:
            return unknown
        row = {"name": DNS_NAME, **json.loads(command.stdout)}
        validate_dns_control(row, namespace)
        return row
    except (Unsupported, OSError, ValueError, TypeError, subprocess.TimeoutExpired):
        return unknown


def spawn_witness():
    mount = Path("/proc/self/ns/mnt").stat()
    return process(os.getpid()) | {
        "mount_namespace_sha256": hashed([mount.st_dev, mount.st_ino]),
        "uid": os.getuid(), "gid": os.getgid(), "groups": sorted(os.getgroups()),
        "canaries": [tcp(family) | {"netns": Path("/proc/self/ns/net").stat().st_ino} for family in (4, 6)],
        "dns": dns_canary()}


def namespace_dropin(path, namespace):
    match = re.fullmatch(r"90-pi-netns-pi-netns-private-[A-Za-z0-9_-]+-net-([1-9][0-9]*)-pid-([1-9][0-9]*)\.conf", path.name)
    if not match or int(match[1]) != namespace or path.is_symlink():
        return False
    status = path.stat()
    return (stat.S_ISREG(status.st_mode) and status.st_uid == 0 and
            path.read_text() == "[Service]\nNetworkNamespacePath=/proc/" + match[2] + "/ns/net\nPrivateMounts=no\n")


def file_sha256_or_none(path):
    if not path.is_file():
        return None
    return hashlib.sha256(path.read_bytes()).hexdigest()


def observed_coordinate(environment, name):
    value = environment.get(name)
    if value is None:
        return None
    require(isinstance(value, str) and value.isdecimal(), "invalid-bazel-coordinate")
    return value


def run_recorded_bun(words, directory, label, witness, test_entry_sha256, environment):
    require(directory == "." or (bool(directory) and not directory.startswith("/") and
            all(part not in ("", ".", "..") for part in directory.split("/"))), "unsafe-bun-report-directory")
    here = Path(__file__).resolve().parent
    capture_path = here / "own-servers-capture.py"
    capture_sha256 = hashlib.sha256(capture_path.read_bytes()).hexdigest()
    require(capture_sha256 == "f06285a8275b46f0f7b79cb1d50f8cd65fe1f36a54cefc089ee05403abd0b222",
            "frozen-capture-library-hash-mismatch")
    spec = importlib.util.spec_from_file_location("own_servers_frozen_capture", capture_path)
    capture = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(capture)
    if str(here) not in sys.path:
        sys.path.insert(0, str(here))
    import bun_test_record
    import bun_test_run
    recorder_sha256 = hashlib.sha256((here / "bun_test_run.py").read_bytes()).hexdigest()
    helper_sha256 = hashlib.sha256((here / "bun_test_record.py").read_bytes()).hexdigest()
    source_sha256 = hashlib.sha256(Path(__file__).resolve().read_bytes()).hexdigest()
    base = Path(environment["TEST_UNDECLARED_OUTPUTS_DIR"]) / "bun"
    report = (base / "test.xml") if directory == "." else (base / directory / "test.xml")
    coordinates = {
        "run_number": observed_coordinate(environment, "TEST_RUN_NUMBER"),
        "shard_index": observed_coordinate(environment, "TEST_SHARD_INDEX"),
        "total_shards": observed_coordinate(environment, "TEST_TOTAL_SHARDS"),
        "test_attempt": observed_coordinate(environment, "TEST_ATTEMPT"),
    }
    started_ns = time.time_ns()
    status, executed = bun_test_run.record_run(
        words, report, enforce_completeness=False, allow_resolved_bun=True, env=environment)
    ended_ns = time.time_ns()
    require(executed is not None, "bun-recorder-refused-invocation")
    xml_out = environment.get("XML_OUTPUT_FILE")
    if report.is_file() and xml_out:
        shutil.copyfile(report, xml_out)
    marker = {
        "schema": 1,
        "producer": {
            "name": "infra-8856-host-ownership",
            "version": 1,
            "source_path": ".github/scripts/pi_netns_protocol.py",
            "source_sha256": source_sha256,
            "frozen_library_path": ".github/scripts/own-servers-capture.py",
            "frozen_library_sha256": capture_sha256,
        },
        "label": label,
        "test_entry_sha256": test_entry_sha256,
        "netns": witness["netns"],
        "coordinates": coordinates,
        "started_ns": started_ns,
        "ended_ns": ended_ns,
        "native_argv": capture.argument_records(words),
        "executed_argv": capture.argument_records(executed),
        "report_sha256": file_sha256_or_none(report),
        "raw_marker_sha256": file_sha256_or_none(bun_test_record.beside(report, bun_test_record.MARKER)),
        "exit_sha256": file_sha256_or_none(bun_test_record.beside(report, bun_test_record.EXIT)),
        "pattern_sha256": file_sha256_or_none(bun_test_record.beside(report, bun_test_record.PATTERN)),
        "recorder_sha256": recorder_sha256,
        "helper_sha256": helper_sha256,
    }
    ownership_path = bun_test_record.beside(report, ".ownership.json")
    descriptor = os.open(ownership_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(descriptor, "w") as output:
        json.dump(marker, output, indent=2, sort_keys=True)
        output.write("\n")
    return status


def exec_test(words, *, bun_junit=None):
    require(bool(words), "missing-native-test-command")
    environment = original_environment()
    label = environment.get("TEST_TARGET", "")
    known = {target for targets in HOST_TARGETS.values() for target in targets}
    dropins = list(Path("/run/systemd/system/docker.service.d").glob("90-pi-netns-pi-netns-private-*-net-*-pid-*.conf"))
    if label in known and dropins:
        namespace = Path("/proc/self/ns/net").stat().st_ino
        require(len(dropins) == 1 and namespace_dropin(dropins[0], namespace), "test-entry-not-confined")
        witness = spawn_witness()
        validate_spawn_witness(witness)
        require(all(row["outcome"] == "rejected" and row["errno"] in REJECT_ERRNOS
                    for row in witness["canaries"]), "test-entry-outside-reachable-or-unknown")
        require(witness["dns"]["outcome"] == "rejected", "test-entry-dns-reachable-or-unknown")
        witness.pop("parent")
        witness.update(prototype_only=True, ownership_proven=False, label=label,
                       argv_sha256=hashlib.sha256(b"".join(os.fsencode(word) + b"\0" for word in words)).hexdigest(),
                       env_sha256=hashed(environment), cwd_sha256=hashed(str(Path.cwd())))
        if label in BROWSER_SOURCES:
            witness["binding"] = browser_entry_binding(environment, label)
        destination = Path(environment["TEST_UNDECLARED_OUTPUTS_DIR"]) / "netns-test-entry.json"
        encoded = json.dumps(witness).encode()
        descriptor = os.open(destination, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(descriptor, "wb") as output:
            output.write(encoded)
        if bun_junit is not None:
            return run_recorded_bun(words, bun_junit, label, witness, hashed(encoded), environment)
    if bun_junit is not None:
        words = [*words, "--reporter=junit", "--reporter-outfile=" + environment["XML_OUTPUT_FILE"]]
    os.execvpe(words[0], words, environment)


def protocol_main(words):
    if words[:1] == ["--exec-test"]:
        rest = words[1:]
        if rest[:1] == ["--bun-junit"]:
            require(len(rest) >= 4 and rest[2] == "--", "invalid-bun-junit-arguments")
            return exec_test(rest[3:], bun_junit=rest[1])
        return exec_test(rest)
    elif words == ["--dns-probe"]:
        print(json.dumps(dns_lookup()))
        return 0
    elif words == ["--spawn-canary"]:
        witness = spawn_witness()
        destination = Path(os.environ["TEST_UNDECLARED_OUTPUTS_DIR"]) / "netns-spawn-canary.json"
        with destination.open("x") as output:
            json.dump(witness, output)
        return 0
    elif words[:1] == ["--postgres-lifecycle"]:
        require(len(words) == 6, "invalid-postgres-lifecycle-arguments")
        postgres_lifecycle(*words[1:])
        return 0
    else:
        raise Unsupported("invalid-entry-operation")
    return 2


if __name__ == "__main__":
    try:
        sys.exit(protocol_main(sys.argv[1:]))
    except (Unsupported, OSError, ValueError, KeyError, subprocess.TimeoutExpired):
        print("namespace entry evidence unavailable", file=sys.stderr)
        sys.exit(2)
