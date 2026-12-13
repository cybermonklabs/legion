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
Mount-namespace identities stay private; placement evidence contains equality
booleans only. Original object projections stay private. Only the predefined
bridge's Id, Created and their derived sort effect may differ after a transition;
every other object field remains exact. Diagnostics hash values and dynamic keys.
"""
import errno
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import select
import re
import shutil
import signal
import socket
import stat
import time

REF = "refs/heads/scratch/infra-8856-netns-prototype-85b8b356"
LABEL = "//packages/pi-envoy:bun_test"
CONTROLS = ["--nocache_test_results", "--noremote_accept_cached",
            "--noremote_upload_local_results", "--remote_download_outputs=all"]
ENDPOINTS = {4: "1.1.1.1", 6: "2606:4700:4700::1111"}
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
    require(env.get("GITHUB_EVENT_NAME") == "workflow_dispatch" and env.get("GITHUB_REF") == REF,
            "unauthorized-prototype-ref")
    return {"head": env["GITHUB_SHA"], "run_id": env["GITHUB_RUN_ID"],
            "run_attempt": env["GITHUB_RUN_ATTEMPT"], "ref": REF,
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
    require(str(root) == os.environ["GITHUB_WORKSPACE"] and
            out == Path(os.environ["RUNNER_TEMP"]) / "bazel-test/pi-envoy-pi-envoy-1",
            "wrong-bazel-preparation-location")
    selection = json.loads((out / "selection.json").read_text())
    raw_plan = plan_path.read_bytes()
    plan = json.loads(raw_plan)
    binding = preparation_binding(os.environ, root, hashed(raw_plan))
    authority = plan.get("namespace_prototype", {})
    require(plan.get("scope") == "namespace-prototype" and authority.get("prototype_only") is True and
            authority.get("ownership_proven") is False and authority.get("ref") == REF and
            plan.get("outputs", {}).get("namespace_prototype") == "true" and
            plan.get("head") == binding["head"] and plan.get("run_id") == binding["run_id"] and
            plan.get("run_attempt") == binding["run_attempt"] and
            selection.get("selection") == binding["selection_sha256"] and
            selection.get("selected") is True and selection.get("labels") == [LABEL],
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


def native_command(words, plan, selection):
    r = plan.get("namespace_prototype")
    require(isinstance(r, dict) and r.get("prototype_only") is True and r.get("ownership_proven") is False,
            "missing-prototype-authority")
    require(r.get("ref") == REF and plan.get("scope") == "namespace-prototype" and
            plan.get("event") == "workflow_dispatch" and plan.get("selection_complete") is True and
            plan.get("outputs", {}).get("planner_failed") == "false" and
            plan.get("outputs", {}).get("namespace_prototype") == "true", "wrong-prototype-authority")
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
