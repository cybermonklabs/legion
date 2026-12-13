#!/usr/bin/env python3
"""One scratch-only prototype using the existing engine, store and native command.

SOURCE_STAGE selects untouched-preflight, namespace-mechanics or native in reviewed,
commit-bound source, never from operator input. Mechanics uses the action's private
host-server preparation receipt and a fixed, bounded identity/loopback payload;
its receipt-bound client selects host shutdown even when bazel run changes PATH.
The original native client and environment remain unchanged. Mechanics never
builds or invokes the native target or starts private Bazel. Checked diagnostic
and restoration reports, not workflow color, determine completeness.
No stage proves ownership. Original application output stays private.

Only --supervise runs privileged operations. launch carries the original identity
and environment privately before sudo; every Bazel call drops to that identity.
"""
import base64
import copy
import ctypes
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time
import traceback
from urllib.parse import unquote, urlparse

sys.dont_write_bytecode = True
from pi_netns_protocol import (CANARY_COMMAND, CANARY_ENTRYPOINT, CANARY_IDENTITY_FIELDS, CANARY_OWNER_LABEL,
                               CONTROLS, DNS_ERRORS, DNS_NAME, ENDPOINTS, LABEL, REF, SANDBOX_FLAGS, SANDBOX_LABELS, HeldProcess, Unsupported,
                               authorized_ref, baseline_state, bazel_client_identity, bazel_preparation_comparison, bazel_server_state,
                               canary_component_hashes, canary_configuration, canary_identity,
                               canary_runtime_changes, canary_start_error, canary_state,
                               check_links, check_routes, control_coverage,
                               dns_lookup, docker_bridge_interfaces, evidence_directory, firewall_configuration_bytes, firewall_rules,
                               firewall_state, hashed, hashed_leaves, changed_hash_leaves,
                               interface_changes, interface_projection, lifecycle_rows, live, loopback,
                               native_command, object_changes, predefined_bridge_replacement, preparation_binding,
                               original_environment, process, process_namespaces, read_bazel_preparation, require, route_changes,
                               service_receipt_projection, tcp,
                               tiny_contract, validate_bazel_preparation, validate_dns_control, validate_spawn_witness)
from pi_netns_systemd import (SERVICES, configuration_comparison, file_evidence, file_identity,
                              native_unit, service_projection)

HERE = Path(__file__).resolve().parent
SOURCE_STAGE = "native"
FAILURE_SOURCES = {__file__: "pi-netns-prototype.py",
                   require.__code__.co_filename: "pi_netns_protocol.py",
                   native_unit.__code__.co_filename: "pi_netns_systemd.py"}
CLONE_NEWNET = 0x40000000
INSPECTION_SECONDS = 20
DOCKER_DEFAULT_CONFIG = "/etc/docker/daemon.json"
CONTAINERD_DEFAULT_CONFIG = "/etc/containerd/config.toml"
LIBC = ctypes.CDLL(None, use_errno=True)
TCP_PROGRAM = r"""use strict;
use warnings;
use Socket qw(AF_INET AF_INET6 SOCK_STREAM IPPROTO_TCP inet_pton pack_sockaddr_in pack_sockaddr_in6);
use Errno qw(EPERM EACCES ENETUNREACH ECONNREFUSED EHOSTUNREACH);
@ARGV == 3 && $ARGV[0] =~ /\A[46]\z/ && $ARGV[2] =~ /\A[0-9]+\z/
    && $ARGV[2] > 0 && $ARGV[2] <= 65535 or die "invalid-input\n";
my ($family, $address, $port) = @ARGV;
my $af = $family == 4 ? AF_INET : AF_INET6;
my $packed = inet_pton($af, $address);
defined($packed) or die "invalid-address\n";
my $peer = $family == 4 ? pack_sockaddr_in($port, $packed) : pack_sockaddr_in6($port, $packed);
my @namespace = stat("/proc/self/ns/net");
@namespace && $namespace[1] > 0 or die "namespace-unavailable\n";
my ($connected, $error, $outcome) = (0, undef, "unknown");
my $socket;
if (socket($socket, $af, SOCK_STREAM, IPPROTO_TCP)) {
    my $completed = eval {
        local $SIG{ALRM} = sub { die "connect-timeout\n"; };
        alarm 5;
        if (connect($socket, $peer)) {
            ($connected, $error) = (1, 0);
        } else {
            $error = 0 + $!;
            $outcome = "rejected" if grep { $error == $_ } (EPERM, EACCES, ENETUNREACH, ECONNREFUSED, EHOSTUNREACH);
        }
        alarm 0;
        1;
    };
    alarm 0;
    ($connected, $error, $outcome) = (0, undef, "unknown") unless $completed;
    close($socket);
} else {
    $error = 0 + $!;
}
$outcome = "connected" if $connected;
printf qq({"family":%d,"netns":%d,"outcome":"%s","errno":%s}\n),
    $family, $namespace[1], $outcome, defined($error) ? $error : "null";
"""
DNS_PROGRAM = r"""use strict;
use warnings;
use Socket qw(SOCK_STREAM getaddrinfo EAI_AGAIN EAI_FAIL EAI_NONAME);
@ARGV == 1 && $ARGV[0] eq "example.com" or die "invalid-input\n";
my @namespace = stat("/proc/self/ns/net");
@namespace && $namespace[1] > 0 or die "namespace-unavailable\n";
my ($outcome, $error, $addresses) = ("unknown", "null", 0);
my $completed = eval {
    local $SIG{ALRM} = sub { die "resolver-timeout\n"; };
    alarm 5;
    my ($code, @results) = getaddrinfo($ARGV[0], undef, {socktype => SOCK_STREAM});
    if (!$code && @results) {
        ($outcome, $addresses) = ("resolved", scalar @results);
    } elsif ($code) {
        for my $entry ([EAI_AGAIN, "EAI_AGAIN"], [EAI_FAIL, "EAI_FAIL"], [EAI_NONAME, "EAI_NONAME"]) {
            if (0 + $code == $entry->[0]) {
                ($outcome, $error) = ("rejected", qq("$entry->[1]"));
            }
        }
    }
    alarm 0;
    1;
};
alarm 0;
($outcome, $error, $addresses) = ("unknown", "null", 0) unless $completed;
printf qq({"netns":%d,"outcome":"%s","error":%s,"addresses":%d}\n),
    $namespace[1], $outcome, $error, $addresses;
"""
LOOPBACK_PROGRAM = r"""use strict;
use warnings;
use Socket qw(AF_INET AF_INET6 SOCK_STREAM IPPROTO_TCP inet_pton pack_sockaddr_in pack_sockaddr_in6);
@ARGV == 0 or die "invalid-input\n";
my @rows;
for my $address ("127.0.0.1", "127.73.29.11", "::1") {
    my $af = $address eq "::1" ? AF_INET6 : AF_INET;
    my $peer = $af == AF_INET ? pack_sockaddr_in(0, inet_pton($af, $address))
        : pack_sockaddr_in6(0, inet_pton($af, $address));
    my ($listener, $client, $accepted);
    my $healthy = eval {
        local $SIG{ALRM} = sub { die "loopback-timeout\n"; };
        alarm 2;
        socket($listener, $af, SOCK_STREAM, IPPROTO_TCP) or die "listen-socket\n";
        bind($listener, $peer) or die "bind\n";
        listen($listener, 1) or die "listen\n";
        socket($client, $af, SOCK_STREAM, IPPROTO_TCP) or die "client-socket\n";
        connect($client, getsockname($listener)) or die "connect\n";
        defined(accept($accepted, $listener)) or die "accept\n";
        my $sent = send($client, "loopback", 0);
        defined($sent) && $sent == 8 or die "send\n";
        my $received = "";
        defined(recv($accepted, $received, 8, 0)) && $received eq "loopback" or die "receive\n";
        alarm 0;
        1;
    };
    alarm 0;
    for my $socket ($accepted, $client, $listener) {
        close($socket) if defined($socket);
    }
    push @rows, sprintf q({"address":"%s","healthy":%s}), $address, $healthy ? "true" : "false";
}
print "[", join(",", @rows), "]\n";
"""


def file_hash(path):
    digest = hashlib.sha256()
    size = 0
    with Path(path).open("rb") as source:
        while True:
            block = source.read(1024 * 1024)
            if not block:
                return digest.hexdigest(), size
            digest.update(block)
            size += len(block)


def preload_files(graph, execution_root, report, *, configuration_checksum=None, labels=(LABEL,)):
    """Hash Bazel 8's public TestRunner input mapping without traversing compile outputs.

    A Middleman's SymlinkTree and SourceSymlinkManifest declare its runfiles mapping.
    Their materialized manifests must match the configured fileContents byte for byte.
    MANIFEST is declaration evidence, not an additional native spawn input.
    """
    execution_root = Path(execution_root)

    def index(field):
        rows = graph.get(field, [])
        result = {row["id"]: row for row in rows}
        require(len(result) == len(rows), "duplicate-configured-input-id")
        return result

    artifacts, fragments = index("artifacts"), index("pathFragments")
    sets, targets, configurations = index("depSetOfFiles"), index("targets"), index("configuration")
    producers = {}
    for action in graph["actions"]:
        for number in action.get("outputIds", []):
            require(number not in producers, "ambiguous-configured-input-producer")
            producers[number] = action
    selected = [action for action in graph["actions"] if action["mnemonic"] == "TestRunner"
                and targets[action["targetId"]]["label"] in labels
                and not configurations[action["configurationId"]].get("isTool", False)
                and (configuration_checksum is None or
                     configurations[action["configurationId"]]["checksum"] == configuration_checksum)]
    require(bool(selected) and len({action["configurationId"] for action in selected}) == 1 and
            {targets[action["targetId"]]["label"] for action in selected} == set(labels),
            "ambiguous-configured-test-actions")
    require(not any(action.get("discoversInputs", False) for action in selected),
            "discovering-configured-test-inputs")
    paths, expanded_sets = {}, {}

    def fragment_path(number, active):
        require(number in fragments and number not in active, "invalid-configured-input-path")
        row = fragments[number]
        part = row["label"]
        require(isinstance(part, str) and part not in ("", ".", "..") and "/" not in part and "\0" not in part,
                "invalid-configured-input-path")
        parent = row.get("parentId", 0)
        return fragment_path(parent, active | {number}) + "/" + part if parent else part

    def artifact_path(number):
        require(number in artifacts, "missing-configured-input-artifact")
        if number not in paths:
            paths[number] = fragment_path(artifacts[number]["pathFragmentId"], set())
        return paths[number]

    def dep_set(number, active):
        require(number in sets and number not in active, "invalid-configured-input-depset")
        if number not in expanded_sets:
            row = sets[number]
            result = set(row.get("directArtifactIds", []))
            for child in row.get("transitiveDepSetIds", []):
                result.update(dep_set(child, active | {number}))
            for artifact in result:
                artifact_path(artifact)
            expanded_sets[number] = result
        return expanded_sets[number]

    declared_links = {execution_root / artifact_path(number): action["unresolvedSymlinkTarget"]
                      for number, action in producers.items() if action["mnemonic"] == "UnresolvedSymlink"}

    def inputs(action):
        result = set()
        for number in action.get("inputDepSetIds", []):
            result.update(dep_set(number, set()))
        return result

    def failed(path, operation, resource, error):
        report["failed_input"] = {
            "operation": operation, "resource": resource,
            "path_sha256": hashlib.sha256(os.fsencode(path)).hexdigest(),
            "errno": error.errno if type(error.errno) is int else None}

    def read_manifest(path):
        try:
            return path.read_bytes()
        except OSError as error:
            failed(path, "manifest-read", "runfiles-manifest", error)
            raise

    def unescape(value, target=False):
        escapes = {ord("b"): b"\\", ord("n"): b"\n"}
        if not target:
            escapes[ord("s")] = b" "
        result, position = bytearray(), 0
        while position < len(value):
            if value[position] == ord("\\"):
                position += 1
                require(position < len(value) and value[position] in escapes, "invalid-runfiles-manifest-escape")
                result.extend(escapes[value[position]])
            else:
                result.append(value[position])
            position += 1
        return bytes(result)

    mappings, manifests, runfiles = {}, {}, set()

    def add(logical, kind, path):
        value = (kind, path)
        require(logical not in mappings or mappings[logical] == value, "conflicting-configured-input-mapping")
        mappings[logical] = value

    def middleman(producer):
        members = inputs(producer)
        trees = [(member, producers[member]) for member in members if member in producers
                 and producers[member]["mnemonic"] == "SymlinkTree"]
        require(len(trees) == 1, "missing-configured-runfiles-tree")
        manifest_id, tree = trees[0]
        require(all(tree.get(key) == producer.get(key) for key in ("targetId", "configurationId")),
                "changed-configured-runfiles-owner")
        manifest_path = execution_root / artifact_path(manifest_id)
        require(manifest_path.name == "MANIFEST", "invalid-configured-runfiles-manifest")
        sources = [(member, producers[member]) for member in inputs(tree) if member in producers
                   and producers[member]["mnemonic"] == "SourceSymlinkManifest"]
        require(len(sources) == 1, "missing-configured-runfiles-source-manifest")
        source_id, source = sources[0]
        require(all(source.get(key) == tree.get(key) for key in ("targetId", "configurationId")),
                "changed-configured-runfiles-owner")
        raw = read_manifest(manifest_path)
        source_path = execution_root / artifact_path(source_id)
        require(read_manifest(source_path) == raw, "changed-configured-runfiles-manifest")
        require(source.get("fileContents", "").encode("latin-1") == raw, "changed-configured-runfiles-declaration")
        manifests[str(manifest_path)] = [hashed(str(manifest_path)), hashlib.sha256(raw).hexdigest(), len(raw)]
        root = artifact_path(manifest_id).rsplit("/", 1)[0]
        runfiles.add(root)
        symlinks = {}
        for member in inputs(source):
            link = producers.get(member, {})
            require(link.get("mnemonic") == "UnresolvedSymlink", "unsupported-runfiles-symlink-declaration")
            target, path = link["unresolvedSymlinkTarget"], execution_root / artifact_path(member)
            require(target not in symlinks or symlinks[target] == path, "ambiguous-runfiles-symlink-declaration")
            symlinks[target] = path
        tree_paths = {str(execution_root / artifact_path(member)) for member in members
                      if artifacts[member].get("isTreeArtifact", False)}
        require(not raw or raw.endswith(b"\n"), "incomplete-runfiles-manifest")
        seen = set()
        for line in raw.split(b"\n")[:-1]:
            escaped = line.startswith(b" ")
            relative, separator, target = (line[1:] if escaped else line).partition(b" ")
            require(bool(separator), "invalid-runfiles-manifest-entry")
            if escaped:
                relative, target = unescape(relative), unescape(target, target=True)
            relative, target = os.fsdecode(relative), os.fsdecode(target)
            require(relative and all(part not in ("", ".", "..") for part in relative.split("/"))
                    and not relative.startswith("/") and "\0" not in relative + target and relative not in seen,
                    "invalid-runfiles-manifest-path")
            seen.add(relative)
            logical = root + "/" + relative
            if not target:
                add(logical, "empty", None)
            elif target in symlinks:
                add(logical, "symlink", symlinks[target])
            else:
                require(Path(target).is_absolute(), "unsupported-relative-runfiles-target")
                add(logical, "runfiles-tree" if target in tree_paths else "file", Path(target))

    for action in selected:
        for number in sorted(inputs(action)):
            producer = producers.get(number, {})
            if producer.get("mnemonic") == "Middleman":
                middleman(producer)
            else:
                relative = artifact_path(number)
                kind = ("symlink" if producer.get("mnemonic") == "UnresolvedSymlink" else
                        "tree" if artifacts[number].get("isTreeArtifact", False) else "file")
                add(relative, kind, execution_root / relative)

    digest = hashlib.sha256()
    counts = {"files": 0, "bytes": 0, "empty_files": 0, "empty_directories": 0, "symlinks": 0}

    def record(logical, kind, *value):
        digest.update(json.dumps([logical, kind, *value], separators=(",", ":")).encode())

    def walk(logical, path, tree=False, active=frozenset()):
        try:
            if path.is_symlink() and not tree:
                record(logical, "followed-symlink", os.readlink(path))
            directory = path.is_dir()
            if directory:
                status = path.stat()
                identity = (status.st_dev, status.st_ino)
                require(identity not in active, "cyclic-declared-input-directory")
                children = sorted(path.iterdir())
            else:
                if path.exists():
                    require(stat.S_ISREG(path.stat().st_mode), "unsupported-declared-input-type")
                sha, length = file_hash(path)
        except OSError as error:
            failed(path, "file-hash", "declared-test-input", error)
            raise
        if directory:
            leaves = 0
            for child in children:
                leaves += walk(logical + "/" + child.name, child, tree, active | {identity})
            if not children and not tree:
                counts["empty_directories"] += 1
                record(logical, "directory")
            return leaves
        counts["files"] += 1
        counts["bytes"] += length
        record(logical, "file", sha, length)
        return 1

    for logical, (kind, path) in sorted(mappings.items()):
        if kind == "empty":
            counts["empty_files"] += 1
            record(logical, "empty")
        elif kind == "symlink":
            try:
                target = os.readlink(path)
            except OSError as error:
                failed(path, "symlink-read", "declared-test-input", error)
                raise
            require(target == declared_links[path], "changed-declared-input-symlink")
            counts["symlinks"] += 1
            record(logical, "symlink", target)
        else:
            if kind in ("tree", "runfiles-tree"):
                try:
                    require(stat.S_ISDIR(path.stat().st_mode), "invalid-declared-input-tree")
                except OSError as error:
                    failed(path, "directory-stat", "declared-test-input", error)
                    raise
            leaves = walk(logical, path, tree=kind in ("tree", "runfiles-tree"))
            if not leaves and kind == "tree":
                counts["empty_directories"] += 1
                record(logical, "directory")
    require(counts["files"] > 0, "missing-declared-input-bytes")
    return {**counts, "actions": len(selected), "runfiles_trees": len(runfiles), "manifests": len(manifests),
            "declared_bytes_sha256": digest.hexdigest(),
            "declarations_sha256": hashed([manifests[path] for path in sorted(manifests)])}


def failure_site(error):
    frames, omitted = [], 0
    trace = error.__traceback__
    while trace is not None:
        code = trace.tb_frame.f_code
        module = FAILURE_SOURCES.get(code.co_filename)
        if module is not None:
            if len(frames) == 8:
                frames.pop(0)
                omitted += 1
            frames.append({"module": module, "function": code.co_name, "line": trace.tb_lineno})
        trace = trace.tb_next
    number = error.errno if isinstance(error, OSError) else None
    return {"exception_class": type(error).__name__, "errno": number if type(number) is int else None,
            "frames": frames, "frames_truncated": omitted > 0, "omitted_own_frames": omitted}


def syscall(name, *args):
    require(getattr(LIBC, name)(*args) == 0, "namespace-syscall-unavailable")




def launch(words):
    require(os.environ.get("GITHUB_EVENT_NAME") == "workflow_dispatch" and authorized_ref(os.environ.get("GITHUB_REF")),
            "unauthorized-prototype-ref")
    require(not any(name in os.environ for name in ("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "ACTIONS_ID_TOKEN_REQUEST_URL")),
            "credential-carrier-present")
    root = Path(os.environ["GITHUB_WORKSPACE"]).resolve()
    require(Path.cwd().resolve() == root and os.getuid() != 0, "changed-native-identity")
    context = {"uid": os.getuid(), "gid": os.getgid(), "groups": os.getgroups(), "env": original_environment(),
               "cwd": str(Path.cwd()), "bazel": shutil.which("bazel"), "argv": words,
               "launcher": process(os.getpid())}
    bep = [word.partition("=")[2] for word in words if word.startswith("--build_event_json_file=")]
    require(len(bep) == 1 and Path(bep[0]).is_absolute(), "unsafe-native-evidence")
    out = Path(bep[0]).parent
    plan = json.loads((Path(os.environ["RUNNER_TEMP"]) / "configured-plan/configured-plan.json").read_text())
    selected = json.loads((out / "selection.json").read_text())
    require(out == evidence_directory(os.environ, plan, selected), "unsafe-native-evidence")
    receipt = Path(bep[0]).parent / ".host-bazel-preparation.json"
    context["host_bazel_preparation"] = read_bazel_preparation(receipt, os.getuid())
    scratch = Path(tempfile.mkdtemp(prefix="pi-netns-private-", dir=os.environ["RUNNER_TEMP"]))
    # Carry the environment over a private pipe, not sudo's filtered environment
    # and not a credential-bearing file. The source command never reads stdin.
    reader, writer = os.pipe()
    pid = os.fork()
    if pid == 0:
        os.close(reader)
        try:
            with os.fdopen(writer, "w") as target:
                json.dump(context, target)
            os._exit(0)
        except BaseException:
            os._exit(2)
    os.close(writer)
    os.dup2(reader, 0)
    os.close(reader)
    # sudo forwards cancellation to the supervisor, which restores before exit.
    os.execvp("sudo", ["sudo", "-n", "--", sys.executable, str(Path(__file__).resolve()), "--supervise", str(scratch)])


class Prototype:
    def __init__(self, directory):
        self.directory = Path(directory)
        self.context = json.load(sys.stdin)
        self.env = self.context["env"]
        self.uid, self.gid, self.groups = (self.context[k] for k in ("uid", "gid", "groups"))
        require(os.geteuid() == 0 and self.uid > 0, "privileged-supervisor-unavailable")
        require(self.directory.stat().st_uid == self.uid and self.directory.stat().st_mode & 0o777 == 0o700,
                "unsafe-private-context")
        self.root = Path(self.context["cwd"])
        self.words = self.context["argv"]
        self.bazel = self.context["bazel"]
        require(self.bazel is not None and Path(self.bazel).is_absolute(), "missing-native-bazel")
        self.host_rehearsal = False
        self.binding = None
        self.cancelled = None
        self.restoring = False
        self.restored = False
        self.mutated = False
        self.nsfd = None
        self.keeper = None
        self.keeper_pid = None
        self.keeper_pipe = None
        self.dropins = []
        self.created_dirs = []
        self.canaries = {}
        self.canary_components = {}
        self.canary_runtime = {}
        self.canary_intents = {}
        self.services_restored = False
        self.owned = {}
        self.observed = {}
        self.executable_hashes = {}
        self.sample_gaps = 0
        self.before = None
        self.image = None
        self.image_id = None
        self.image_was_present = True
        self.client = None
        self.server = None
        self.bazel_private_started = False
        self.events = []
        self.dns_baselines = {}
        self.firewall_snapshots = []
        self.interface_snapshots = {}
        self.route_snapshots = {}
        self.object_snapshots = {}
        self.baseline_docker_interfaces = None
        self.canary_activity_started = False
        self.report = {"schema": 1, "prototype_only": True, "ownership_proven": False,
                       "disposition": "incomplete", "restoration": "not-needed", "facts": self.events,
                       "sampling": "descendant-sampling-with-gaps-not-every-process",
                       "runner_lease": "unobserved-use-completed-hosted-run-as-independent-control-evidence",
                       "browser_container_confinement": {"observed": False, "uid": 1001,
                           "ipc_init_mounts": "unchanged-browser-contract-not-exercised",
                           "coverage": "unproved-by-pi-only-execution"}}
        self.out = None
        for number in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            signal.signal(number, self.cancel)

    def cancel(self, number, _frame):
        self.cancelled = self.cancelled or number

    def fact(self, kind, **fields):
        self.events.append({"kind": kind, "monotonic_ns": time.monotonic_ns(), **fields})
        self.save()

    @contextmanager
    def operation(self, name, **fields):
        row = {"phase": self.report.get("phase", "unobserved"), "operation": name,
               "started_ns": time.monotonic_ns(), "state": "started", **fields}
        self.report.setdefault("operations", []).append(row)
        self.save()
        try:
            yield
        except BaseException as error:
            row.update(state="failed", failure_site=failure_site(error))
            raise
        else:
            row["state"] = "completed"
        finally:
            row["finished_ns"] = time.monotonic_ns()
            row["duration_ns"] = row["finished_ns"] - row["started_ns"]
            if row["state"] == "failed":
                self.report.setdefault("first_failed_operation", row.copy())
            primary_failure = sys.exc_info()[0] is not None
            try:
                self.save()
            except BaseException as error:
                if not primary_failure:
                    raise
                self.report.setdefault("operation_publication_failures", []).append(failure_site(error))

    def save(self):
        if self.out is not None:
            path = self.out / "namespace-prototype.json"
            temporary = self.out / "namespace-prototype.json.new"
            temporary.write_text(json.dumps(self.report, indent=2) + "\n")
            os.chown(temporary, self.uid, self.gid)
            os.replace(temporary, path)

    def retain_firewall(self, raw, family, snapshot, *, phase=None):
        if phase is None:
            phase = "cleanup" if self.restoring else {
                "preflight": "baseline", "untouched-comparison": "untouched",
                "service-transition": "pre-transition", "confined-verification": "confined"}[self.report["phase"]]
        parsed = firewall_state(raw)
        metadata = {"snapshot": snapshot, "phase": phase, "family": family,
                    "bytes": len(raw), "sha256": hashed(raw)}
        self.firewall_snapshots.append(metadata | {"base64": base64.b64encode(raw).decode("ascii")})
        private = self.directory / "namespace-firewall-raw.json"
        with open(private, "w", opener=lambda path, flags: os.open(path, flags, 0o600)) as target:
            json.dump({"schema": 1, "prototype_only": True, "ownership_proven": False,
                       "encoding": "base64", "snapshots": self.firewall_snapshots}, target, indent=2)
            target.write("\n")
        self.report.setdefault("firewall_snapshots", []).append(metadata | {
            "configuration_sha256": hashed(parsed["configuration"]), "counters": parsed["counters"]})
        self.save()
        return parsed

    def publish_firewall_artifact(self):
        """Publish parser configuration and counters, never the original dumps.

        Deployment secret terms are outside this public-only repository check.
        Decoded records must be scanned because hex or JSON encoding hides names.
        """
        checks = {"state": "not-captured", "public_names": "not-run", "public_name_snapshots_checked": 0,
                  "private_terms": "not-checked-untrusted-workflow"}
        self.report["firewall_artifact"] = checks
        try:
            if self.out is not None:
                public = self.out / "namespace-firewall-config.json"
                public.unlink(missing_ok=True)
            if not self.firewall_snapshots:
                return True
            checks.update(state="withheld", reason="check-or-publication-error")
            require(self.out is not None, "missing-firewall-artifact-destination")
            require(not self.env.get("PRIVATE_NAME_TERMS"), "unexpected-private-terms")
            scanner_env = self.env | {
                "PRIVATE_NAME_PUBLIC_ONLY": "yes", "PRIVATE_NAME_RULES": "names",
                "PRIVATE_NAME_BARE_HOSTS": "yes"}
            deadline = time.monotonic() + INSPECTION_SECONDS
            snapshots = []
            for row in self.firewall_snapshots:
                parsed = firewall_state(base64.b64decode(row["base64"], validate=True))
                material = firewall_configuration_bytes(parsed["configuration"])
                require(b"\0" not in material, "unscannable-firewall-configuration")
                try:
                    material.decode("utf-8")
                except UnicodeDecodeError:
                    raise Unsupported("unscannable-firewall-configuration") from None
                with tempfile.TemporaryDirectory(prefix="firewall-scan-", dir=self.directory) as directory:
                    path = Path(directory) / "firewall.save"
                    path.write_bytes(material)
                    result = subprocess.run(
                        ["bash", str(HERE / "check-private-names.sh"), str(path)],
                        cwd=self.root, env=scanner_env | {"PRIVATE_NAME_SCAN_ROOT": directory},
                        stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                        timeout=max(0, deadline - time.monotonic()))
                    checks["public_names"] = "passed" if result.returncode == 0 else (
                        "refused" if result.returncode == 1 else "error")
                    checks["public_name_snapshots_checked"] += 1
                    require(result.returncode == 0, "public-name-check-refused-or-failed")
                snapshots.append({key: row[key] for key in ("snapshot", "phase", "family")} | parsed)
            payload = (json.dumps({
                "schema": 1, "prototype_only": True, "ownership_proven": False,
                "snapshots": snapshots}, indent=2) + "\n").encode("utf-8")
            temporary = self.out / "namespace-firewall-config.json.new"
            temporary.write_bytes(payload)
            os.chown(temporary, self.uid, self.gid)
            os.replace(temporary, public)
            checks.update(state="published", reason="public-names-checked", sha256=hashed(payload))
            return True
        except subprocess.TimeoutExpired:
            checks.update(state="withheld", public_names="timeout", reason="public-name-check-timeout")
        except Unsupported as error:
            checks.update(state="withheld", reason=str(error))
        except (OSError, ValueError):
            checks.update(state="withheld", reason="check-or-publication-error")
        return False


    def enter(self, user=False):
        if self.nsfd is not None:
            syscall("setns", self.nsfd, CLONE_NEWNET)
            os.close(self.nsfd)
        if user:
            os.setgroups(self.groups)
            os.setgid(self.gid)
            os.setuid(self.uid)
    def client_identity(self, pid):
        values = dict(line.split(":", 1) for line in Path(f"/proc/{pid}/status").read_text().splitlines() if ":" in line)
        groups = [int(value) for value in values["Groups"].split()]
        require([int(v) for v in values["Uid"].split()] == [self.uid] * 4 and
                [int(v) for v in values["Gid"].split()] == [self.gid] * 4 and sorted(groups) == sorted(self.groups),
                "changed-native-client-credentials")
        environment = dict(os.fsdecode(value).split("=", 1) for value in Path(f"/proc/{pid}/environ").read_bytes().split(b"\0") if value)
        cwd = os.readlink(f"/proc/{pid}/cwd")
        require(environment == self.env and cwd == str(self.root), "changed-native-client-environment")
        return {"uid": self.uid, "gid": self.gid, "groups": groups, "env_sha256": hashed(environment), "cwd_sha256": hashed(cwd)}

    def executable_hash(self, pid):
        path = Path(f"/proc/{pid}/exe")
        before = path.stat()
        key = (before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns, before.st_ctime_ns)
        if key not in self.executable_hashes:
            digest = file_hash(path)[0]
            after = path.stat()
            require(key == (after.st_dev, after.st_ino, after.st_size, after.st_mtime_ns, after.st_ctime_ns),
                    "executable-changed-during-observation")
            self.executable_hashes[key] = digest
        return self.executable_hashes[key]


    def run(self, argv, *, user=False, seconds=INSPECTION_SECONDS, native=False, payload=False, check=True):
        if self.cancelled and not self.restoring:
            raise Unsupported("cancelled")
        tracked = native or payload
        gate_r, gate_w = os.pipe() if tracked else (None, None)
        launched = [sys.executable, str(Path(__file__).resolve()), "--exec-gated", str(gate_r), *argv] if tracked else argv
        stream = "native" if native else "tiny"
        stdout_file = (self.directory / (stream + ".stdout")).open("wb") if tracked else None
        stderr_file = (self.directory / (stream + ".stderr")).open("wb") if tracked else None
        command = None
        held = None
        receipt = {"phase": self.report.get("phase", "unobserved"), "argv_sha256": hashed(argv),
                   "started_ns": time.monotonic_ns(), "user": user, "native": native}
        self.report.setdefault("command_receipts", []).append(receipt)
        self.save()
        try:
            command = subprocess.Popen(launched, cwd=self.root, env=self.env, preexec_fn=lambda: self.enter(user),
                                       pass_fds=tuple(fd for fd in (self.nsfd, gate_r) if fd is not None), stdin=subprocess.DEVNULL,
                                       stdout=stdout_file if tracked else subprocess.PIPE,
                                       stderr=stderr_file if tracked else subprocess.PIPE)
            if tracked:
                os.close(gate_r)
                gate_r = None
                # The already-execed gate waits until its pidfd and incarnation
                # are bound. It then execs exactly argv, with no env/cwd rebuild.
                held = HeldProcess(command.pid)
                self.client = command
                self.owned[command.pid] = held
                require(held.identity["netns"] == self.namespace,
                        "tiny-payload-not-confined" if payload else "native-client-not-confined")
                self.fact("native-client" if native else "tiny-payload-client",
                          **held.identity, **self.client_identity(command.pid))
                self.report["native_invoked" if native else "tiny_payload_invoked"] = True
                os.write(gate_w, b"go")
                os.close(gate_w)
                gate_w = None
                deadline = None if seconds is None else time.monotonic() + seconds
                while command.poll() is None:
                    if native:
                        self.observe()
                    if self.cancelled:
                        held.signal(self.cancelled)
                        raise Unsupported("cancelled")
                    if deadline is not None and time.monotonic() >= deadline:
                        raise Unsupported("tiny-payload-timeout" if payload else "native-command-timeout")
                    time.sleep(0.1)
                return command.returncode
            deadline = time.monotonic() + seconds
            while True:
                try:
                    stdout, stderr = command.communicate(timeout=min(0.1, max(0, deadline - time.monotonic())))
                    break
                except subprocess.TimeoutExpired:
                    cancelled = self.cancelled and not self.restoring
                    if cancelled or time.monotonic() >= deadline:
                        # An unreaped direct child's PID cannot have been reused.
                        command.kill()
                        command.communicate()
                        raise Unsupported("cancelled" if cancelled else "control-command-timeout") from None
            if command.returncode and check:
                if len(argv) == 3 and argv[:2] == ["docker", "start"] and argv[2] in self.canaries:
                    receipt["canary_start_error"] = canary_start_error(stderr)
                with (self.directory / "diagnostics").open("ab") as private:
                    private.write(stdout + b"\n" + stderr + b"\n")
                raise Unsupported("control-command-failed")
            return command.returncode, stdout
        finally:
            for descriptor in (gate_r, gate_w):
                if descriptor is not None:
                    os.close(descriptor)
            if command is not None and command.poll() is None:
                if held is not None:
                    held.stop()
                else:
                    command.kill()
                command.wait()
            if tracked and command is not None and command.returncode is not None:
                self.report["native_status" if native else "tiny_payload_status"] = command.returncode
                self.save()
            for target in (stdout_file, stderr_file):
                if target is not None:
                    target.close()
            receipt.update(finished_ns=time.monotonic_ns(), status=command.returncode if command is not None else None)
            receipt["duration_ns"] = receipt["finished_ns"] - receipt["started_ns"]
            primary_failure = sys.exc_info()[0] is not None
            try:
                self.save()
            except BaseException as error:
                if not primary_failure:
                    raise
                self.report.setdefault("command_publication_failures", []).append(failure_site(error))

    def text(self, argv, **kw):
        return self.run(argv, **kw)[1].decode().strip()

    def document(self, argv, **kw):
        return json.loads(self.text(argv, **kw))

    def system(self, *args):
        # systemd's manager stays on the host; only these units' netns placement changes.
        return self.text(["systemctl", *args])

    def unit(self, name):
        return native_unit(self.text, name)

    def docker(self, *args, **kw):
        return self.text(["docker", *args], **kw)

    def host_state(self):
        # Read the host by an explicit host nsfd: run() otherwise enters the private netns.
        fd = self.nsfd
        self.nsfd = None
        try:
            links = self.document(["ip", "-j", "address", "show"])
            stable = interface_projection(links)
            baseline = self.before["host"] if self.before is not None else {}
            self.interface_snapshots = {key: value for key, value in self.interface_snapshots.items()
                                        if key == baseline.get("interfaces")}
            self.route_snapshots = {key: value for key, value in self.route_snapshots.items()
                                    if key in (baseline.get("routes4"), baseline.get("routes6"))}
            state = {"interfaces": hashed(stable)}
            self.interface_snapshots[state["interfaces"]] = stable
            for family in (4, 6):
                routes = self.document(["ip", "-" + str(family), "-j", "route", "show", "table", "all"])
                digest = hashed(routes)
                self.route_snapshots[digest] = routes
                state["routes" + str(family)] = digest
            snapshot = self.firewall_snapshots[-1]["snapshot"] + 1 if self.firewall_snapshots else 1
            observations = {}
            for family, binary in ((4, "iptables-save"), (6, "ip6tables-save")):
                parsed = self.retain_firewall(self.run([binary])[1], family, snapshot)
                state["firewall" + str(family)] = hashed(parsed["configuration"])
                observations[str(family)] = parsed["counters"]
            return state | {"firewall_counters": observations}
        finally:
            self.nsfd = fd

    def objects(self):
        containers = sorted(self.docker("ps", "-aq", "--no-trunc").splitlines())
        networks = sorted(self.docker("network", "ls", "-q", "--no-trunc").splitlines())
        volumes = sorted(self.docker("volume", "ls", "-q").splitlines())
        metadata, containers_inspected = {}, []
        for cid in containers:
            row = self.document(["docker", "container", "inspect", cid])[0]
            require(row["Id"] == cid and row["State"]["Status"] in ("created", "exited") and
                    not row["State"]["Running"] and not row["State"]["Restarting"], "unrelated-live-container")
            require(row["HostConfig"]["RestartPolicy"]["Name"] in ("", "no"), "container-may-auto-restart")
            projected = {k: row[k] for k in ("Id", "Created", "Name", "Image", "Config", "HostConfig", "Mounts")} | {
                "status": row["State"]["Status"], "networks": row["NetworkSettings"]["Networks"]}
            metadata[cid] = hashed(projected)
            containers_inspected.append(projected)
        inspected_networks = self.document(["docker", "network", "inspect", *networks]) if networks else []
        inspected_volumes = self.document(["docker", "volume", "inspect", *volumes]) if volumes else []
        if self.baseline_docker_interfaces is None:
            self.baseline_docker_interfaces = docker_bridge_interfaces(inspected_networks)
        result = {"containers": containers, "container_config": metadata, "networks": networks, "volumes": volumes,
                  "network_config": hashed(inspected_networks), "volume_config": hashed(inspected_volumes)}
        baseline = self.before.get("objects") if self.before is not None else None
        self.object_snapshots = {key: value for key, value in self.object_snapshots.items() if key == hashed(baseline)}
        self.object_snapshots[hashed(result)] = copy.deepcopy({
            "container": containers_inspected, "network": inspected_networks, "volume": inspected_volumes,
            "container_inventory": containers, "network_inventory": networks, "volume_inventory": volumes})
        return result

    def images(self):
        ids = sorted(set(self.docker("image", "ls", "-aq", "--no-trunc").splitlines()))
        result = {}
        for identity in ids:
            row = self.document(["docker", "image", "inspect", identity])[0]
            result[identity] = hashed({k: row.get(k) for k in ("Id", "RepoTags", "RepoDigests", "Config", "RootFS", "Architecture", "Os")})
        return result

    def service_snapshot(self, name, unit, *, confined=False):
        require(unit["ActiveState"] == "active" and unit["SubState"] == "running", "inactive-existing-engine")
        pid = unit["MainPID"]
        held = HeldProcess(pid)
        try:
            expected_namespace = self.namespace if confined else self.host_ns
            expected_path = self.netpath if confined else ""
            require(held.identity["netns"] == expected_namespace and unit["NetworkNamespacePath"] == expected_path,
                    "existing-engine-not-confined" if confined else "existing-engine-not-restored")
            require(Path(os.readlink(f"/proc/{pid}/exe")).name ==
                    {"docker.service": "dockerd", "containerd.service": "containerd"}[name],
                    "unsupported-existing-service-executable")
            result = {"identity": held.identity, **service_projection(unit),
                      "exe": file_hash(Path(f"/proc/{pid}/exe"))[0],
                      "argv": hashed(Path(f"/proc/{pid}/cmdline").read_bytes())}
            equality = self.namespace_equality(held, expected_namespace)
            self.fact("service-namespace-equality", service=name, confined=confined, **equality)
            require(not confined or all(equality.values()), "existing-engine-namespace-mismatch")
            require(process(pid) == held.identity, "service-incarnation-changed")
            return result
        finally:
            held.close()

    def namespace_equality(self, held, network):
        observed = process_namespaces(held)
        return {"runner_mount_equal": observed["mnt"] == self.host_mount,
                "expected_network_equal": observed["net"][1] == network}

    def owned_service_override(self, name):
        require(self.keeper is not None and live(self.keeper.fd) and
                process(self.keeper_pid) == self.keeper.identity and
                self.netpath == f"/proc/{self.keeper_pid}/ns/net" and
                Path(self.netpath).stat().st_ino == self.namespace, "owned-namespace-changed")
        records = [(path, identity, digest) for path, identity, digest in self.dropins
                   if path.parent.name == name + ".d"]
        require(len(records) == 1, "missing-owned-dropin")
        path, identity, digest = records[0]
        body = ("[Service]\nNetworkNamespacePath=" + self.netpath + "\nPrivateMounts=no\n").encode()
        actual = path.lstat()
        require(stat.S_ISREG(actual.st_mode) and identity.st_uid == os.geteuid() and
                file_identity(actual) == file_identity(identity) and digest == hashed(body),
                "owned-dropin-changed")
        evidence = file_evidence(path)
        require(evidence["sha256"] == digest, "owned-dropin-changed")
        return {"file": evidence, "namespace_sha256": hashed(self.netpath)}

    def compare_service(self, name, before, after, *, confined=False):
        override = None
        if confined:
            try:
                override = self.owned_service_override(name)
            except (OSError, Unsupported):
                pass
        comparison = configuration_comparison(name, before, after, override=override, confined=confined)
        self.report.setdefault("service_comparisons", []).append({
            "service": name, "phase": "restoration" if getattr(self, "restoring", False) else
            self.report.get("phase", "unobserved"), **comparison})
        self.save()
        return comparison["matched"]

    def daemon_configurations(self, services):
        held = {}
        try:
            arguments = {}
            for name, service in services.items():
                pid = service["identity"]["pid"]
                held[name] = HeldProcess(pid, expected=service["identity"])
                raw = Path(f"/proc/{pid}/cmdline").read_bytes()
                require(hashed(raw) == service["argv"], "daemon-executable-changed")
                arguments[name] = raw.split(b"\0")[:-1]
            containerd_args = arguments["containerd.service"]
            require(not any(word in (b"--root", b"-r") or word.startswith(b"--root=") for word in containerd_args),
                    "unsupported-containerd-root-override")
            config = CONTAINERD_DEFAULT_CONFIG
            for i, word in enumerate(containerd_args):
                if word in (b"--config", b"-c"):
                    config = os.fsdecode(containerd_args[i + 1])
                elif word.startswith(b"--config="):
                    config = os.fsdecode(word.split(b"=", 1)[1])
            import tomllib
            parsed = tomllib.loads(Path(config).read_text()) if Path(config).exists() else {}
            require(not parsed.get("imports"), "unsupported-imported-containerd-config")
            containerd_store = Path(parsed.get("root", "/var/lib/containerd")).resolve()
            require(containerd_store.is_dir(), "missing-existing-store")
            docker_args = arguments["docker.service"]
            docker_config = DOCKER_DEFAULT_CONFIG
            for i, word in enumerate(docker_args):
                if word == b"--config-file":
                    docker_config = os.fsdecode(docker_args[i + 1])
                elif word.startswith(b"--config-file="):
                    docker_config = os.fsdecode(word.split(b"=", 1)[1])
            paths = {
                "docker.service": {"DockerDefaultConfiguration": DOCKER_DEFAULT_CONFIG,
                                   "DockerEffectiveConfiguration": docker_config},
                "containerd.service": {"ContainerdConfiguration": config},
            }
            files = {}
            for name, components in paths.items():
                services[name]["daemon_config"] = {}
                for component, path in components.items():
                    if path not in files:
                        present = Path(path).exists()
                        files[path] = {"path_sha256": hashed(path), "present": present,
                                       "sha256": file_hash(path)[0] if present else None}
                    services[name]["daemon_config"][component] = files[path]
            require(all(process(service["identity"]["pid"]) == held[name].identity
                        for name, service in services.items()), "service-incarnation-changed")
            return {row["path_sha256"]: row["sha256"] for row in files.values()}, containerd_store
        finally:
            for service in held.values():
                service.close()

    def snapshot(self, *, confined=False):
        units = {name: self.unit(name) for name in ("docker.service", "containerd.service", "docker.socket")}
        services = {name: self.service_snapshot(name, units[name], confined=confined) for name in SERVICES}
        info = self.document(["docker", "info", "--format", "{{json .}}"])
        store = Path(info["DockerRootDir"]).resolve()
        require(store.is_dir(), "missing-existing-store")
        settings, containerd_store = self.daemon_configurations(services)
        return {"services": services, "socket": {k: units["docker.socket"][k] for k in ("ActiveState", "SubState")},
                "socket_config": hashed(self.system("cat", "docker.socket")), "settings": settings,
                "store": {"docker": [store.stat().st_dev, store.stat().st_ino, hashed(str(store)), info["ID"]],
                          "containerd": [containerd_store.stat().st_dev, containerd_store.stat().st_ino, hashed(str(containerd_store))]},
                "objects": self.objects(), "images": self.images(), "host": self.host_state()}

    def runner(self):
        current = self.context["launcher"]["parent"]
        found = []
        for _ in range(64):
            if current <= 1:
                break
            row = process(current)
            name = Path(os.readlink(f"/proc/{current}/exe")).name
            if name in ("Runner.Worker", "Runner.Listener"):
                found.append({"role": name, **row})
                held = HeldProcess(current, expected=row)
                try:
                    equality = self.namespace_equality(held, self.host_ns)
                    self.fact("runner-namespace-equality", role=name, **equality)
                    require(all(equality.values()), "runner-namespace-mismatch")
                finally:
                    held.close()
            current = row["parent"]
        require({r["role"] for r in found} == {"Runner.Worker", "Runner.Listener"}, "runner-ancestry-unavailable")
        require(all(r["netns"] == self.host_ns for r in found), "runner-left-host-namespace")
        return found

    def preflight(self):
        require(authorized_ref(self.env.get("GITHUB_REF")) and self.env.get("GITHUB_EVENT_NAME") == "workflow_dispatch", "unauthorized-prototype-ref")
        bep = [word.partition("=")[2] for word in self.words if word.startswith("--build_event_json_file=")]
        require(len(bep) == 1 and Path(bep[0]).is_absolute(), "missing-native-evidence")
        self.out = Path(bep[0]).parent
        require(self.out.is_relative_to(Path(self.env["RUNNER_TEMP"]) / "bazel-test"), "unsafe-native-evidence")
        plan_path = Path(self.env["RUNNER_TEMP"]) / "configured-plan/configured-plan.json"
        plan = json.loads(plan_path.read_text())
        selection = json.loads((self.out / "selection.json").read_text())
        invocation = json.loads((self.out / "invocation.json").read_text())
        group = native_command(self.words, plan, selection, root=str(self.root), runner_temp=self.env["RUNNER_TEMP"])
        require(plan["namespace_prototype"]["ref"] == self.env["GITHUB_REF"] and
                self.out == evidence_directory(self.env, plan, selection), "wrong-native-source")
        self.labels = selection["labels"]
        self.native_group = group
        self.host_rehearsal = self.env["GITHUB_REF"] != REF
        self.workflow_path = invocation["workflow"]
        require(selection["selection"] == file_hash(plan_path)[0] == invocation["plan_sha256"] and
                plan["head"] == invocation["head"] == self.env["GITHUB_SHA"] and
                plan["run_id"] == invocation["run_id"] == self.env["GITHUB_RUN_ID"] and
                plan["run_attempt"] == invocation["run_attempt"] == self.env["GITHUB_RUN_ATTEMPT"], "wrong-run-identity")
        labels = Path(self.words[-1].partition("=")[2])
        require(labels.read_text() == "".join(label + "\n" for label in self.labels) and
                file_hash(labels)[0] == group["labels_sha256"], "changed-native-labels")
        self.selection_sha256 = selection["selection"]
        self.binding = preparation_binding(self.env, self.root, self.selection_sha256)
        self.host_ns = Path("/proc/self/ns/net").stat().st_ino
        mount = Path("/proc/self/ns/mnt").stat()
        self.host_mount = (mount.st_dev, mount.st_ino)
        self.runner_before = self.runner()
        self.fact("runner-control", phase="before", processes=self.runner_before)
        self.fact("source", head=self.env["GITHUB_SHA"], ref=self.env["GITHUB_REF"], run_id=int(self.env["GITHUB_RUN_ID"]),
                  attempt=int(self.env["GITHUB_RUN_ATTEMPT"]), selection_sha256=selection["selection"],
                  argv_sha256=hashed(self.words), env_sha256=hashed(self.env), cwd_sha256=hashed(str(self.root)),
                  uid=self.uid, gid=self.gid, groups=self.groups, controls=CONTROLS,
                  host_mount_namespace_sha256=hashed(list(self.host_mount)),
                  source_resolution=("native-case-and-resolver-reader-required" if self.host_rehearsal else
                                     "numeric-loopback-fixtures-no-demonstrated-localhost-lookup"),
                  fake_fixture_names_are_not_allowlisted=True)
        require(not self.env.get("DOCKER_HOST") and not self.env.get("DOCKER_CONTEXT"), "nondefault-existing-engine")
        endpoint = self.document(["docker", "context", "inspect"])[0]["Endpoints"]["docker"]["Host"]
        require(endpoint in ("unix:///var/run/docker.sock", "unix:///run/docker.sock"), "nonlocal-existing-engine")
        self.before = self.snapshot()
        for service in self.before["services"].values():
            require(service["identity"]["netns"] == self.host_ns, "existing-engine-not-host")
        for name in ("docker.service", "containerd.service"):
            unit = self.unit(name)
            require(unit["NetworkNamespacePath"] == "" and unit["PrivateNetwork"] is False and
                    unit["JoinsNamespaceOf"] == [], "existing-namespace-override")
        # Explicitly inspect all containerd namespaces, not only Docker's moby namespace.
        args = Path(f"/proc/{self.before['services']['docker.service']['identity']['pid']}/cmdline").read_bytes().split(b"\0")
        sockets = [os.fsdecode(a.split(b"=", 1)[1]) for a in args if a.startswith(b"--containerd=")]
        require(sockets == ["/run/containerd/containerd.sock"] or sockets == ["/var/run/containerd/containerd.sock"], "unsupported-engine-service-relationship")
        self.ctr = ["ctr", "--address", sockets[0]]
        containerd_pid = self.before["services"]["containerd.service"]["identity"]["pid"]
        socket_inodes = {line.split()[6] for line in Path("/proc/net/unix").read_text().splitlines()[1:]
                         if len(line.split()) >= 8 and line.split()[-1] in (sockets[0], str(Path(sockets[0]).resolve()))}
        descriptors = set()
        for path in Path(f"/proc/{containerd_pid}/fd").iterdir():
            try:
                descriptors.add(os.readlink(path))
            except FileNotFoundError:
                pass
        require(any("socket:[" + inode + "]" in descriptors for inode in socket_inodes),
                "containerd-mainpid-does-not-own-engine-socket")
        self.idle_engine()
        versions = self.document(["docker", "version", "--format", "{{json .}}"])
        docker_versions = {key.lower(): versions[key]["Version"] for key in ("Client", "Server")}
        containerd_versions = re.findall(r"^\s*Version:\s*(\S+)\s*$", self.text(self.ctr + ["version"]), re.M)
        require(len(containerd_versions) == 2 and
                all(re.fullmatch(r"v?[0-9]+(?:\.[0-9]+){1,3}(?:[-+~.][A-Za-z0-9.-]+)?", value)
                    for value in [*docker_versions.values(), *containerd_versions]), "unreadable-engine-versions")
        self.fact("existing-engine", docker_versions=docker_versions, containerd_versions=containerd_versions,
                  services=self.before["services"], store_sha256=hashed(self.before["store"]),
                  images_sha256=hashed(self.before["images"]), objects_sha256=hashed(self.before["objects"]),
                  host=self.before["host"], socket=self.before["socket"])

    def idle_engine(self):
        require(not self.docker("ps", "-q", "--no-trunc"), "unrelated-live-container")
        for namespace in self.text(self.ctr + ["namespaces", "list", "--quiet"]).splitlines():
            require(not self.text(self.ctr + ["--namespace", namespace, "tasks", "list", "--quiet"]), "unrelated-containerd-tasks")
        for path in Path("/proc").iterdir():
            if path.name.isdecimal():
                try:
                    require(not Path(os.readlink(path / "exe")).name.startswith("containerd-shim"), "unrelated-containerd-shim")
                except (FileNotFoundError, ProcessLookupError):
                    pass

    def prepare_image(self):
        output = self.directory / "judge-inputs"
        with self.operation("image-metadata"):
            expected = self.document(["bash", str(self.root / "packages/pi-legion/scripts/skill-scenarios/rig.sh"), "judge-inputs"], user=True)
            require(set(expected["images"]) == {"judge"} and
                    re.fullmatch(r"[^\s]+@sha256:[0-9a-f]{64}", expected["images"]["judge"]), "invalid-source-image")
            self.image = expected["images"]["judge"]
        with self.operation("image-presence"):
            self.image_was_present = self.run(["docker", "image", "inspect", self.image], check=False)[0] == 0
            self.fact("image-presence", initially_present=self.image_was_present, image_sha256=hashed(self.image))
        with self.operation("image-helper"):
            original_output = self.env.get("GITHUB_OUTPUT")
            self.env["GITHUB_OUTPUT"] = str(output)
            try:
                self.run(["bash", str(HERE / "pi-legion-runtime-inputs.sh")], user=True, seconds=300)
            finally:
                if original_output is None:
                    self.env.pop("GITHUB_OUTPUT", None)
                else:
                    self.env["GITHUB_OUTPUT"] = original_output
        with self.operation("image-identity"):
            values = dict(line.split("=", 1) for line in output.read_text().splitlines())
            require(json.loads(values["images"]) == expected["images"], "changed-source-image")
            image = self.document(["docker", "image", "inspect", self.image])[0]
            require(not image["Config"].get("Volumes"), "canary-image-creates-unowned-volumes")
            self.image_id = image["Id"]
            self.image_env = image["Config"].get("Env")
            self.preloaded_images = self.images()
            require(set(self.preloaded_images) == set(self.before["images"]) | {self.image_id}, "unrelated-preloaded-image")
            settings = json.loads(values["settings"])
            self.fact("prepared-image", initially_present=self.image_was_present, image_sha256=hashed(self.image),
                      image_id_sha256=hashed(self.image_id), metadata_sha256=hashed(image), settings_sha256=hashed(settings))
        return image, settings

    def preload(self):
        self.report["native_preload_invoked"] = True
        self.fact("preload-operation", operation="image-helper", state="started")
        image, settings = self.prepare_image()
        self.fact("preload-operation", operation="image-helper", state="completed")
        if getattr(self, "host_rehearsal", False):
            with self.operation("pretest-metadata"):
                self.capture_pretest_metadata()
        build = ["build", *self.words[1:]]
        for i, word in enumerate(build):
            for name in ("--build_event_json_file", "--execution_log_compact_file"):
                if word.startswith(name + "="):
                    build[i] = name + "=" + str(self.directory / name[2:])
        self.fact("preload-operation", operation="root-build", state="started")
        self.run([self.bazel, *build], user=True, seconds=300)
        self.fact("preload-operation", operation="root-build", state="completed")
        execution_root = Path(self.text([self.bazel, "info", "execution_root"], user=True))
        self.fact("preload-operation", operation="configured-input-query", state="started")
        graph = self.document([self.bazel, "aquery", *self.words[1:-4], "--include_file_write_contents",
                               "--include_artifacts", "--include_pruned_inputs=false", "--output=jsonproto",
                               "deps(set(" + " ".join(self.labels) + "))"], user=True, seconds=120)
        (self.directory / "configured-inputs.json").write_text(json.dumps(graph, sort_keys=True) + "\n")
        self.fact("preload-operation", operation="configured-input-query", state="completed")
        self.fact("preload-operation", operation="input-hash", state="started")
        inventory = preload_files(graph, execution_root, self.report, labels=self.labels)
        self.fact("preload-operation", operation="input-hash", state="completed")
        self.fact("preloaded", **inventory,
                  image_id_sha256=hashed(self.image_id), image_sha256=hashed(image), settings_sha256=hashed(settings))
        if SANDBOX_LABELS.intersection(self.labels):
            self.sandbox_before()
        self.old_server = HeldProcess(int(self.text([self.bazel, "info", "server_pid"], user=True)))
        self.fact("preload-operation", operation="bazel-shutdown", state="started")
        self.run([self.bazel, "shutdown"], user=True, seconds=30)
        require(not live(self.old_server.fd), "old-bazel-server-survived")
        self.old_server.close()
        self.fact("preload-operation", operation="bazel-shutdown", state="completed")
        self.outside_controls("before")
        self.dns("before")

    def capture_pretest_metadata(self):
        pretest = self.out / "pre-test"
        command = [sys.executable, "-B", str(HERE / "pi_netns_capture.py"),
                   "--expected", str(HERE / "own-servers-targets.json"),
                   "--root", str(self.root), "--out", str(pretest),
                   "--workflow", self.workflow_path, "--targets", str(self.out / "targets.txt"),
                   "--bazel", self.bazel]
        for flag in self.native_group.get("startup_flags", []):
            command.extend(["--startup-flag", flag])
        command.append("--")
        command.extend(self.native_group["flags"])
        self.run(command, user=True, seconds=120)
        metadata_path, aquery_path = pretest / "metadata.json", pretest / "aquery.json"
        require(metadata_path.is_file() and aquery_path.is_file(), "missing-pretest-metadata")
        self.fact("pretest-metadata", metadata_sha256=file_hash(metadata_path)[0],
                  aquery_sha256=file_hash(aquery_path)[0])

    def retain_restoration_classifier_inputs(self, after):
        before_host, after_host = self.before.get("host", {}), after.get("host", {})
        before_objects, after_objects = self.before.get("objects", {}), after.get("objects", {})
        require(all(key in before_host and key in after_host for key in ("interfaces", "routes4", "routes6")),
                "missing-restoration-classifier-inputs")
        before_raw = {
            "host": {
                "interfaces": self.interface_snapshots.get(before_host["interfaces"]),
                "routes4": self.route_snapshots.get(before_host["routes4"]),
                "routes6": self.route_snapshots.get(before_host["routes6"]),
            },
            "objects_projection": before_objects,
            "objects_raw": self.object_snapshots.get(hashed(before_objects)),
        }
        after_raw = {
            "host": {
                "interfaces": self.interface_snapshots.get(after_host["interfaces"]),
                "routes4": self.route_snapshots.get(after_host["routes4"]),
                "routes6": self.route_snapshots.get(after_host["routes6"]),
            },
            "objects_projection": after_objects,
            "objects_raw": self.object_snapshots.get(hashed(after_objects)),
        }
        require(all(value is not None for side in (before_raw, after_raw)
                    for value in (*side["host"].values(), side["objects_raw"])),
                "missing-restoration-classifier-inputs")
        document = {
            "schema": 1,
            "binding": preparation_binding(self.env, self.root, self.selection_sha256),
            "classifier_provenance": {
                "protocol_sha256": file_hash(Path(require.__code__.co_filename))[0],
                "systemd_sha256": file_hash(Path(native_unit.__code__.co_filename))[0],
                "supervisor_sha256": file_hash(Path(__file__))[0],
            },
            "strict_host_context": {
                "mutated": self.mutated,
                "canary_activity_started": self.canary_activity_started,
            },
            "before": before_raw,
            "after": after_raw,
        }
        encoded = (json.dumps(document, sort_keys=True, separators=(",", ":")) + "\n").encode("utf-8")
        require(len(encoded) <= 16 * 1024 * 1024, "oversized-restoration-classifier-inputs")
        path = self.directory / "restoration-classifier-inputs.json"
        descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
        with os.fdopen(descriptor, "wb") as output:
            output.write(encoded)
        if os.geteuid() == 0 and getattr(self, "uid", None) is not None:
            os.chown(path, self.uid, self.gid)
        self.report["restoration_classifier_input_sha256"] = hashed(encoded)

    def sandbox_before(self):
        directory = self.directory / "sandbox-baseline"
        directory.mkdir()
        self.run([self.bazel, "test", "--config=ci", *CONTROLS, *SANDBOX_FLAGS,
                  "--nozip_undeclared_test_outputs", "--build_event_json_file=" + str(directory / "bep.json"),
                  "--nobuild_event_json_file_path_conversion", "//.github/scripts:pi_netns_spawn_canary"],
                 user=True, seconds=120)
        events = [json.loads(line) for line in (directory / "bep.json").read_text().splitlines()]
        require(events and events[-1].get("lastMessage") is True and
                not any("aborted" in row for row in events), "incomplete-sandbox-baseline")
        results = [row["testResult"] for row in events if
                   row.get("id", {}).get("testResult", {}).get("label") == "//.github/scripts:pi_netns_spawn_canary"]
        require(len(results) == 1 and not results[0].get("cachedLocally", False) and
                not results[0].get("executionInfo", {}).get("cachedRemotely", False), "sandbox-baseline-not-executed")
        logs = [row["uri"] for row in results[0]["testActionOutput"] if row["name"] == "test.log"]
        require(len(logs) == 1 and urlparse(logs[0]).scheme == "file", "missing-sandbox-baseline")
        outputs = list(Path(unquote(urlparse(logs[0]).path)).parent.rglob("netns-spawn-canary.json"))
        require(len(outputs) == 1, "missing-sandbox-baseline")
        witness = json.loads(outputs[0].read_text())
        validate_spawn_witness(witness)
        require(witness["netns"] == self.host_ns and witness["mount_namespace_sha256"] != hashed(list(self.host_mount)) and
                witness["uid"] == self.uid and witness["gid"] == self.gid and
                sorted(witness["groups"]) == sorted(self.groups), "sandbox-baseline-wrong-placement")
        require([row["family"] for row in witness["canaries"]] == [4, 6] and
                baseline_state(witness["canaries"][0]) == "connected" and
                baseline_state(witness["canaries"][1]) in ("connected", "ipv6-unreachable-enetunreach") and
                all(row["netns"] == self.host_ns for row in witness["canaries"]), "sandbox-baseline-unknown")
        require(witness["dns"]["outcome"] == "resolved", "sandbox-dns-baseline-unknown")
        self.sandbox_baseline = witness
        self.fact("sandbox-baseline", **witness)

    def host_native_evidence(self, events):
        results = [(row["id"]["testResult"], row["testResult"]) for row in events
                   if "testResult" in row.get("id", {})]
        require(sorted(identity["label"] for identity, _ in results) == sorted(self.labels),
                "native-target-not-executed")
        for identity, result in results:
            label = identity["label"]
            require(not result.get("cachedLocally", False) and
                    not result.get("executionInfo", {}).get("cachedRemotely", False), "native-target-not-executed")
            logs = [row["uri"] for row in result["testActionOutput"] if row["name"] == "test.log"]
            require(len(logs) == 1 and urlparse(logs[0]).scheme == "file", "missing-native-log")
            directory = Path(unquote(urlparse(logs[0]).path)).parent
            paths = list(directory.rglob("netns-test-entry.json"))
            require(len(paths) == 1, "missing-actual-test-entry")
            entry = json.loads(paths[0].read_text())
            require(entry.get("label") == label and entry.get("prototype_only") is True and
                    entry.get("ownership_proven") is False and entry.get("netns") == self.namespace and
                    entry.get("uid") == self.uid and entry.get("gid") == self.gid and
                    sorted(entry.get("groups", [])) == sorted(self.groups), "changed-test-entry-identity")
            validate_spawn_witness(entry, native=True)
            sandbox = label in SANDBOX_LABELS
            require((entry["mount_namespace_sha256"] != hashed(list(self.host_mount))) == sandbox,
                    "changed-test-spawn-placement")
            before = self.sandbox_baseline["canaries"] if sandbox else [
                self.baselines[("local", family)] for family in (4, 6)]
            require([row["family"] for row in entry["canaries"]] == [4, 6], "missing-spawn-canary")
            for old, current in zip(before, entry["canaries"]):
                coverage = control_coverage(old, current)
                require(current.get("netns") == self.namespace and coverage != "unknown", "spawn-canary-not-refused")
                self.fact("outside-control-coverage", mode="linux-sandbox" if sandbox else "local-test",
                          label=label, family=current["family"], coverage=coverage,
                          positive_before_refused_during=coverage == "positive-before-refused-during")
            require(entry["dns"]["outcome"] == "rejected", "spawn-dns-not-refused")
            if sandbox:
                validate_dns_control(self.sandbox_baseline.get("dns"), self.host_ns)
                require(self.sandbox_baseline["dns"]["outcome"] == "resolved", "sandbox-dns-baseline-unknown")
            self.fact("actual-test-entry", **entry)
            records = []
            for path in directory.rglob("services-lifecycle*.jsonl"):
                for line in path.read_text().splitlines():
                    records.append(service_receipt_projection(json.loads(line), label))
            self.fact("native-services", label=label, records=records,
                      binding=preparation_binding(self.env, self.root, self.selection_sha256),
                      validation="existing-ownership-reader-required")
            self.fact("native-output-evidence", label=label, identity=identity,
                      test_xml_sha256=file_hash(directory / "test.xml")[0],
                      native_case_validation="existing-native-readers-required")
            if ":bun_test" in label:
                self.record_native_cases(directory, label)
        self.fact("native-descendant-samples", processes=list(self.observed.values()), every_process_observed=False,
                  observed_read_gaps=self.sample_gaps, unobserved_short_lived_processes="unknown")

    def quiesce_prepared_bazel(self):
        receipt = self.context["host_bazel_preparation"]
        binding = preparation_binding(self.env, self.root, self.selection_sha256)
        launcher_client = bazel_client_identity(self.bazel)
        self.fact("host-bazel-preparation-comparison",
                  **bazel_preparation_comparison(receipt, binding, launcher_client))
        prepared = receipt.get("client") if isinstance(receipt, dict) else None
        require(isinstance(prepared, dict) and set(prepared) == {"path", "path_sha256", "sha256"} and
                isinstance(prepared["path"], str) and Path(prepared["path"]).is_absolute(),
                "wrong-bazel-preparation-binding")
        prepared_client = bazel_client_identity(prepared["path"])
        held = HeldProcess(receipt["server"]["identity"]["pid"], receipt["server"]["identity"])
        try:
            observed = bazel_server_state(held, receipt["server"]["output_base"]["path"])
            validate_bazel_preparation(receipt, binding, prepared_client,
                                       self.uid, self.gid, self.groups, self.host_ns, observed)
            self.fact("host-bazel-preparation", receipt_sha256=hashed(receipt),
                      **held.identity, uid=self.uid, gid=self.gid, groups=sorted(self.groups),
                      executable_sha256=observed["exe"]["sha256"], argv_sha256=observed["argv_sha256"],
                      output_base_sha256=hashed(observed["output_base"]))
            # Only the receipt selects the client and queried server; bazel run
            # can change the launcher's PATH without changing shutdown authority.
            self.run([prepared_client["path"], "--output_base=" + observed["output_base"]["path"], "shutdown"],
                     user=True, seconds=30)
            held.wait(2)
            self.fact("host-bazel-shutdown", receipt_sha256=hashed(receipt), descriptor_exited=True,
                      **held.identity)
        finally:
            held.close()

    def keep_namespace(self):
        ready_r, ready_w = os.pipe()
        life_r, life_w = os.pipe()
        pid = os.fork()
        if pid == 0:
            try:
                os.close(ready_r)
                os.close(life_w)
                syscall("unshare", CLONE_NEWNET)
                os.write(ready_w, str(Path("/proc/self/ns/net").stat().st_ino).encode())
                os.close(ready_w)
                token = b""
                while token != b"release":
                    block = os.read(life_r, 7)
                    if block:
                        token += block
                    else:
                        # A killed supervisor cannot assert restoration by EOF.
                        time.sleep(1)
                os._exit(0)
            except BaseException:
                os._exit(2)
        os.close(ready_w)
        os.close(life_r)
        self.keeper_pipe = life_w
        self.keeper_pid = pid
        namespace = os.read(ready_r, 64)
        os.close(ready_r)
        require(namespace.isdigit(), "namespace-keeper-failed")
        self.keeper = HeldProcess(pid)
        self.namespace = int(namespace)
        require(self.namespace != self.host_ns and self.keeper.identity["netns"] == self.namespace, "namespace-not-fresh")
        self.netpath = f"/proc/{pid}/ns/net"
        self.nsfd = os.open(self.netpath, os.O_RDONLY)
        self.run(["ip", "link", "set", "lo", "up"])
        self.run(["ip", "-4", "address", "replace", "127.0.0.1/8", "dev", "lo"])
        self.run(["ip", "-6", "address", "replace", "::1/128", "dev", "lo"])
        self.fact("namespace-keeper", **self.keeper.identity)

    def transition(self):
        current = self.snapshot()
        service_configuration = [self.compare_service(name, old, current["services"][name])
                                 for name, old in self.before["services"].items()]
        for key in ("services", "socket", "socket_config", "settings", "store", "objects", "host"):
            if key in ("host", "objects"):
                matched = self.restoration_matches(key, self.before[key], current[key])
            elif key == "services":
                matched = all(service_configuration) and all(
                    all(current[key][name][field] == old[field] for field in ("identity", "exe", "argv"))
                    for name, old in self.before[key].items())
            else:
                matched = current[key] == self.before[key]
            require(matched, "existing-state-changed-before-transition")
        require(current["images"] == self.preloaded_images, "existing-images-changed-before-transition")
        self.idle_engine()
        self.mutated = True
        self.report["restoration"] = "required"
        self.save()
        # Stop activation BEFORE stopping either service. Both drop-ins exist before
        # any start, including a dependency start, can activate either daemon.
        self.system("stop", "docker.socket")
        self.system("stop", "docker.service")
        self.system("stop", "containerd.service")
        for name in ("containerd.service", "docker.service"):
            directory = Path("/run/systemd/system") / (name + ".d")
            if not directory.exists():
                directory.mkdir()
                self.created_dirs.append((directory, directory.lstat()))
            path = directory / (f"90-pi-netns-{self.directory.name}-net-{self.namespace}-pid-{self.keeper_pid}.conf")
            body = ("[Service]\nNetworkNamespacePath=" + self.netpath + "\nPrivateMounts=no\n").encode()
            with path.open("xb", buffering=0) as target:
                index = len(self.dropins)
                identity = os.fstat(target.fileno())
                require(identity.st_uid == 0 and stat.S_ISREG(identity.st_mode), "unsafe-owned-dropin")
                self.dropins.append((path, identity, hashed(b"")))
                written = 0
                while written < len(body):
                    count = target.write(body[written:])
                    require(count is not None and count > 0, "owned-dropin-write-incomplete")
                    written += count
                    self.dropins[index] = (path, identity, hashed(body[:written]))
        self.system("daemon-reload")
        self.system("start", "containerd.service")
        self.system("start", "docker.service")
        services = {name: self.service_snapshot(name, self.unit(name), confined=True) for name in SERVICES}
        self.daemon_configurations(services)
        matched = [self.compare_service(name, self.before["services"][name], actual, confined=True)
                   for name, actual in services.items()]
        for name, actual in services.items():
            require(actual["exe"] == self.before["services"][name]["exe"] and
                    actual["argv"] == self.before["services"][name]["argv"], "daemon-executable-changed")
        require(all(matched), "daemon-setting-changed")
        for name, actual in services.items():
            self.fact("confined-service", service=name, **actual["identity"])
        bridge = self.document(["docker", "network", "inspect", "bridge"])[0]
        self.bridge = bridge.get("Options", {}).get("com.docker.network.bridge.name", "docker0")
        require(self.bridge == "docker0", "unsupported-existing-bridge")
        self.subnets = [r["Subnet"] for r in bridge["IPAM"]["Config"] if r.get("Subnet")]
        require(bool(self.subnets), "missing-private-bridge")
        self.fact("private-service-networks", bridge=self.bridge,
                  subnet_sha256s=[hashed(subnet) for subnet in self.subnets],
                  network_id_sha256=hashed(bridge["Id"]), configuration_sha256=hashed(bridge))
        for family, binary in ((4, "iptables"), (6, "ip6tables")):
            for hook, rules in firewall_rules(family, self.bridge, self.subnets).items():
                chain = "PI_NETNS_" + hook
                self.run([binary, "-w", "-N", chain])
                for rule in rules:
                    self.run([binary, "-w", "-A", chain, *rule])
                self.run([binary, "-w", "-I", hook, "1", "-j", chain])
        self.network_state()
        controls = self.document([sys.executable, str(Path(__file__).resolve()), "--loopback"], user=True)
        require(controls == [{"address": address, "healthy": True}
                             for address in ("127.0.0.1", "127.73.29.11", "::1")], "local-loopback-unhealthy")
        self.fact("loopback", phase="during", controls=controls)
        self.outside_controls("during")
        self.dns("during")

    def start_private_bazel(self):
        self.bazel_private_started = True
        self.report["private_bazel_start_attempted"] = True
        server_pid = int(self.text([self.bazel, "info", "server_pid"], user=True))
        self.server = HeldProcess(server_pid)
        require(self.server.identity["netns"] == self.namespace and
                (server_pid, self.server.identity["start_ticks"]) !=
                (self.old_server.identity["pid"], self.old_server.identity["start_ticks"]), "bazel-server-not-fresh-confined")
        self.owned[server_pid] = self.server
        server_path = Path(f"/proc/{server_pid}")
        credentials = dict(line.split(":", 1) for line in (server_path / "status").read_text().splitlines() if ":" in line)
        groups = [int(value) for value in credentials["Groups"].split()]
        require(int(credentials["Uid"].split()[0]) == self.uid and int(credentials["Gid"].split()[0]) == self.gid and
                sorted(groups) == sorted(self.groups), "changed-bazel-server-credentials")
        self.fact("fresh-bazel-server", **self.server.identity, uid=self.uid, gid=self.gid, groups=groups,
                  env_sha256=hashed((server_path / "environ").read_bytes()),
                  cwd_sha256=hashed(os.readlink(server_path / "cwd")),
                  argv_sha256=hashed((server_path / "cmdline").read_bytes()))

    def network_state(self):
        require(live(self.keeper.fd) and process(self.keeper.identity["pid"])["netns"] == self.namespace, "lost-namespace-keeper")
        interfaces = check_links(self.document(["ip", "-d", "-j", "link", "show"]), self.bridge)
        for family in (4, 6):
            args = ["ip", "-" + str(family), "-j", "route", "show", "table", "all"]
            check_routes(self.document(args), self.subnets, interfaces)
        for binary in ("iptables", "ip6tables"):
            for hook in ("OUTPUT", "FORWARD"):
                rules = self.text([binary, "-w", "-S", hook]).splitlines()
                actual = [line for line in rules if line.startswith("-A ")]
                require(actual and actual[0] == f"-A {hook} -j PI_NETNS_{hook}", "firewall-precedence-changed")
                counters = self.text([binary, "-w", "-L", "PI_NETNS_" + hook, "-n", "-v", "-x"])
                rows = [line.split()[:2] for line in counters.splitlines()[2:]]
                require(all(len(r) == 2 and all(v.isdigit() for v in r) for r in rows), "unreadable-firewall-counters")
                self.fact("supplementary-counters", family=4 if binary == "iptables" else 6, hook=hook,
                          counters=[[int(v) for v in r] for r in rows], zero_does_not_prove_blocking=True)
        for family, binary in ((4, "iptables-save"), (6, "ip6tables-save")):
            raw = self.run([binary, "-c"])[1]
            phase = self.report.get("phase")
            capture = phase == "native-command" or (
                phase == "service-transition" and not any(
                    row["phase"] == "confined" and row["family"] == family for row in self.firewall_snapshots))
            parsed = (self.retain_firewall(raw, family, len(self.firewall_snapshots), phase="confined")
                      if capture else firewall_state(raw))
            self.fact("enforcement-counters", family=family, configuration_sha256=hashed(parsed["configuration"]),
                      counters=parsed["counters"], zero_does_not_prove_blocking=True)

    def outside_controls(self, phase):
        require(phase in ("before", "during"), "unsafe-outside-control-phase")
        if phase == "before":
            self.canary_activity_started = True
            self.baselines = {}
        for mode in ("local", "bridge", "host"):
            for family in (4, 6):
                with self.operation("outside-canary", mode=mode, family=family, control_phase=phase):
                    row = self.probe(mode, family, phase)
                    if phase == "before":
                        self.baselines[(mode, family)] = row
                        state = baseline_state(row)
                        self.fact("outside-baseline", mode=mode, family=family, state=state,
                                  counts_as_block=False, counts_as_proof=False)
                        require(state != "unknown", "outside-baseline-unknown")
                    else:
                        coverage = control_coverage(self.baselines[(mode, family)], row)
                        self.fact("outside-control-coverage", mode=mode, family=family, coverage=coverage,
                                  positive_before_refused_during=coverage == "positive-before-refused-during")
                        require(coverage != "unknown", "outside-control-unknown")

    def probe(self, mode, family, phase, *, resolver=False):
        require(mode in ("local", "bridge", "host") and family in (4, 6), "unsafe-canary-mode")
        if mode == "local":
            command = ["--dns"] if resolver else ["--tcp", str(family)]
            row = self.document([sys.executable, str(Path(__file__).resolve()), *command],
                                user=True, **({"seconds": 6} if resolver else {}))
        else:
            name = "pi-netns-" + self.directory.name + "-" + mode + "-" + ("dns" if resolver else str(family))
            argv = ["create", "--pull=never", "--name=" + name, "--network=" + mode,
                    "--cpus=0.25", "--memory=128m", "--user=0:0", "--read-only", "--cap-drop=ALL",
                    "--security-opt=no-new-privileges", "--pids-limit=32", "--label=" + CANARY_OWNER_LABEL + "=canary",
                    "--entrypoint=" + CANARY_ENTRYPOINT[0], self.image, *CANARY_COMMAND]
            self.canary_intents[name] = {"mode": mode, "id": None}
            with self.operation("canary-create", mode=mode, family=family):
                cid = self.docker(*argv)
                require(re.fullmatch(r"[0-9a-f]{64}", cid) is not None, "invalid-canary-id")
                self.canary_intents[name]["id"] = cid
                inspect = self.document(["docker", "inspect", cid])[0]
                self.bind_canary(cid, inspect, name)
                canary_configuration(inspect, self.image, self.image_id, self.image_env, mode, name)
            try:
                with self.operation("canary-start", mode=mode, family=family):
                    start_receipt_index = len(self.report.get("command_receipts", []))
                    try:
                        self.docker("start", cid)
                        inspect = self.document(["docker", "inspect", cid])[0]
                        held = HeldProcess(int(inspect["State"]["Pid"]))
                    except BaseException:
                        try:
                            self.canary_start_failure(cid, mode, family, start_receipt_index)
                        except BaseException as error:
                            self.report.setdefault("canary_diagnostic_failures", []).append(failure_site(error))
                        raise
                try:
                    with self.canary_shim(cid, inspect, held, mode, family):
                        with self.operation("canary-namespace", mode=mode, family=family):
                            namespace = held.identity["netns"]
                            if mode == "host":
                                require(namespace == (self.namespace if self.nsfd is not None else self.host_ns), "host-container-wrong-namespace")
                            else:
                                require(namespace != (self.namespace if self.nsfd is not None else self.host_ns), "bridge-container-wrong-namespace")
                                if self.nsfd is not None:
                                    networks = inspect["NetworkSettings"]["Networks"]
                                    require(set(networks) == {"bridge"}, "canary-outside-network")
                                    self.network_state()
                        with self.operation("canary-loopback", mode=mode, family=family):
                            healthy = json.loads(self.docker("exec", cid, *CANARY_ENTRYPOINT, "-e", LOOPBACK_PROGRAM, seconds=10))
                            require(healthy == [{"address": a, "healthy": True} for a in ("127.0.0.1", "127.73.29.11", "::1")],
                                    "container-loopback-unhealthy")
                            self.fact("dns-container-loopback" if resolver else "container-loopback",
                                      phase=phase, mode=mode, family=family, controls=healthy)
                        with self.operation("canary-dns" if resolver else "canary-outside", mode=mode, family=family):
                            command = [DNS_PROGRAM, DNS_NAME] if resolver else [TCP_PROGRAM, str(family), ENDPOINTS[family], "443"]
                            row = json.loads(self.docker("exec", cid, *CANARY_ENTRYPOINT, "-e", *command, seconds=10))
                            require(row["netns"] == namespace, "container-exec-wrong-namespace")
                            self.fact("dns-container-namespace" if resolver else "container-namespace", phase=phase, mode=mode, family=family,
                                      id_sha256=hashed(cid), image_id_sha256=hashed(self.image_id), **held.identity)
                finally:
                    held.close()
            finally:
                primary_failure = sys.exc_info()[0] is not None
                try:
                    with self.operation("canary-remove", mode=mode, family=family):
                        self.remove_canary(cid)
                except BaseException as error:
                    self.report.setdefault("canary_cleanup_failures", []).append(failure_site(error))
                    if not primary_failure:
                        raise
        if resolver:
            require(isinstance(row, dict) and set(row) == {"netns", "outcome", "error", "addresses"}, "unsafe-dns-control")
            validate_dns_control({"name": DNS_NAME, **row}, row["netns"])
            require(row["netns"] != (self.namespace if self.nsfd is not None else self.host_ns)
                    if mode == "bridge" else
                    row["netns"] == (self.namespace if self.nsfd is not None else self.host_ns), "unsafe-dns-control")
            return row
        require(set(row) == {"family", "netns", "outcome", "errno"} and row["family"] == family and
                type(row["netns"]) is int and row["outcome"] in ("connected", "rejected", "unknown") and
                (row["errno"] is None or type(row["errno"]) is int), "unsafe-outside-control")
        self.fact("outside-control", phase=phase, mode=mode, family=family,
                  outcome=row["outcome"], errno=row["errno"], netns=row.get("netns"))
        return row

    @contextmanager
    def canary_shim(self, cid, inspection, container, mode, family):
        if self.nsfd is None:
            yield
            return
        shim = None
        try:
            with self.operation("canary-shim-discovery", mode=mode, family=family):
                self.check_canary(cid, inspection, "shim-discovery")
                require(inspection["State"].get("Running") is True and
                        type(inspection["State"].get("Pid")) is int and
                        inspection["State"]["Pid"] == container.identity["pid"], "canary-process-unavailable")
                require(type(container.identity["parent"]) is int and container.identity["parent"] > 1,
                        "canary-shim-unavailable")
                # The container init's subreaper parent is its shim; the pidfd is
                # trusted only after the child's unchanged parent is observed again.
                shim = HeldProcess(container.identity["parent"])
                path = Path(f"/proc/{shim.identity['pid']}")
                executable = os.readlink(path / "exe")
                raw = (path / "cmdline").read_bytes()
                words = raw.split(b"\0")
                require(words[-1:] == [b""] and len(words) == 8 and
                        Path(executable).name == "containerd-shim-runc-v2" and
                        Path(os.fsdecode(words[0])).name == "containerd-shim-runc-v2",
                        "unsupported-canary-shim")
                values = dict(zip(words[1:-1:2], words[2:-1:2]))
                require(set(values) == {b"-namespace", b"-id", b"-address"} and
                        values[b"-namespace"] == b"moby" and values[b"-id"] == cid.encode("ascii"),
                        "ambiguous-canary-shim")
                require(Path(os.fsdecode(values[b"-address"])).resolve() == Path(self.ctr[2]).resolve(),
                        "unsupported-canary-shim")

            def verify():
                require(live(container.fd) and process(container.identity["pid"]) == container.identity,
                        "canary-parent-changed")
                current = self.document(["docker", "inspect", cid])[0]
                self.check_canary(cid, current, "shim-relationship")
                require(current["State"].get("Running") is True and
                        type(current["State"].get("Pid")) is int and
                        current["State"]["Pid"] == container.identity["pid"], "canary-process-changed")
                require(os.readlink(path / "exe") == executable and (path / "cmdline").read_bytes() == raw,
                        "canary-shim-executable-changed")
                equality = self.namespace_equality(shim, self.namespace)
                self.fact("canary-shim-namespace-equality", id_sha256=hashed(cid), **equality)
                require(all(equality.values()), "canary-shim-namespace-mismatch")
                require(live(container.fd) and process(container.identity["pid"]) == container.identity,
                        "canary-parent-changed")

            with self.operation("canary-shim-relationship", mode=mode, family=family):
                verify()
            yield
            with self.operation("canary-shim-revalidation", mode=mode, family=family):
                verify()
        finally:
            if shim is not None:
                shim.close()

    def canary_start_failure(self, cid, mode, family, start_index):
        diagnostic = {"mode": mode, "family": family, "id_sha256": hashed(cid),
                      "command_receipt_index": None, "inspection_receipt_index": None,
                      "state": canary_state(None),
                      "error": canary_start_error(None) | {"source": "unknown"}}
        self.report.setdefault("canary_start_failures", []).append(diagnostic)
        receipts = self.report.get("command_receipts", [])
        start = receipts[start_index] if start_index < len(receipts) else None
        if start is not None and start["argv_sha256"] == hashed(["docker", "start", cid]):
            diagnostic["command_receipt_index"] = start_index
            error = start.get("canary_start_error", canary_start_error(None))
            if error["classification"] != "unknown":
                diagnostic["error"] = error | {"source": "stderr"}
        inspection_index = len(receipts)
        try:
            row = self.document(["docker", "inspect", cid])[0]
            require(row["Id"] == cid, "canary-diagnostic-identity-changed")
            state = row.get("State")
            diagnostic["state"] = canary_state(state)
            if (diagnostic["command_receipt_index"] is not None and start.get("status") not in (0, None)
                    and diagnostic["error"]["classification"] == "unknown" and isinstance(state, dict)):
                error = canary_start_error(state.get("Error"))
                if error["classification"] != "unknown":
                    diagnostic["error"] = error | {"source": "state-error"}
        except BaseException as error:
            diagnostic["inspection_failure"] = failure_site(error)
        finally:
            receipts = self.report.get("command_receipts", [])
            if (inspection_index < len(receipts) and
                    receipts[inspection_index]["argv_sha256"] == hashed(["docker", "inspect", cid])):
                diagnostic["inspection_receipt_index"] = inspection_index
            self.save()

    def bind_canary(self, cid, row, name):
        intent = self.canary_intents.get(name, {})
        require(intent.get("id") == cid, "unknown-canary")
        require(cid not in self.canaries and isinstance(row, dict), "canary-created-id-changed")
        observed = hashed({key: row.get(key) for key in CANARY_IDENTITY_FIELDS})
        if intent.get("identity_sha256") is None:
            intent["identity_sha256"] = observed
        require(observed == intent["identity_sha256"], "canary-identity-changed")
        require(row.get("Id") == cid and row.get("Name") == "/" + name, "canary-created-id-changed")
        self.canaries[cid] = canary_identity(row)
        self.canary_components[cid] = canary_component_hashes(row)
        self.canary_runtime[cid] = copy.deepcopy(row.get("HostConfig"))

    def check_canary(self, cid, row, observation):
        require(cid in self.canaries, "unknown-canary")
        after, before = canary_component_hashes(row), self.canary_components[cid]
        actual = hashed({key: row.get(key) for key in CANARY_IDENTITY_FIELDS})
        self.report.setdefault("canary_runtime_observations", []).append({
            "id_sha256": hashed(cid), "identity_sha256": self.canaries[cid], "observation": observation,
            "HostConfig": canary_runtime_changes(self.canary_runtime[cid], row.get("HostConfig"))})
        if actual != self.canaries[cid]:
            self.report.setdefault("canary_identity_mismatches", []).append({
                "id_sha256": hashed(cid), "before_sha256": self.canaries[cid], "after_sha256": actual,
                "components": {key: {"before_sha256": before[key], "after_sha256": after[key],
                                     "changed": before[key] != after[key]} for key in CANARY_IDENTITY_FIELDS}})
        try:
            self.save()
        except BaseException as error:
            self.report.setdefault("canary_diagnostic_failures", []).append(failure_site(error))
        require(actual == self.canaries[cid], "canary-identity-changed")

    def remove_canary(self, cid):
        require(cid in self.canaries, "unknown-canary")
        status, raw = self.run(["docker", "inspect", cid], check=False)
        if status:
            require(cid not in self.docker("ps", "-aq", "--no-trunc").splitlines(), "canary-inspection-unavailable")
        else:
            row = json.loads(raw)[0]
            self.check_canary(cid, row, "removal")
            self.docker("rm", "--force", "--volumes", cid)
        del self.canaries[cid]
        del self.canary_components[cid]
        del self.canary_runtime[cid]
        for name, intent in list(self.canary_intents.items()):
            if intent["id"] == cid:
                del self.canary_intents[name]

    def dns(self, phase):
        require(phase in ("before", "during", "after"), "unsafe-dns-phase")
        if phase == "before":
            self.dns_baselines = {}
        qualified = []
        if phase == "during":
            with self.operation("dns-counter-boundary", edge="before"):
                self.network_state()
        for mode in ("local", "bridge", "host"):
            with self.operation("outside-dns", mode=mode, control_phase=phase):
                try:
                    row = self.probe(mode, 4, phase, resolver=True)
                except Unsupported as error:
                    if str(error) != "control-command-timeout":
                        raise
                    row = {"netns": None, "outcome": "unknown", "error": None, "addresses": 0}
                self.fact("outside-dns-control", phase=phase, mode=mode, name=DNS_NAME, **row)
                resolved = row["outcome"] == "resolved" and row["error"] is None and row["addresses"] > 0
                if phase == "before":
                    self.dns_baselines[mode] = resolved
                qualified.append(resolved if phase != "during" else
                                 self.dns_baselines.get(mode) is True and row["outcome"] == "rejected"
                                 and row["error"] in DNS_ERRORS and row["addresses"] == 0)
        if phase == "during":
            with self.operation("dns-counter-boundary", edge="after"):
                self.network_state()
        for database in ("ahostsv4", "ahostsv6"):
            try:
                status, raw = self.run(["getent", database, "localhost"], user=True, seconds=6, check=False)
                self.fact("resolver-control", phase=phase, database=database, name="localhost", status=status,
                          output_sha256=hashed(raw), lines=len(raw.splitlines()), required_by_inspected_source=False)
            except Unsupported:
                self.fact("resolver-control", phase=phase, database=database, name="localhost", status=None,
                          outcome="unknown", required_by_inspected_source=False)
        require(all(qualified), "outside-dns-not-proven")

    def tiny_payload(self):
        contract = tiny_contract(self.uid, self.gid, self.groups, self.root, self.env, self.namespace)
        digest = hashed(contract)
        self.report["tiny_payload"] = {"contract_sha256": digest, "source_sha256": file_hash(__file__)[0],
                                       "status": None, "witness": None}
        status = None
        try:
            status = self.run([sys.executable, str(Path(__file__).resolve()), "--tiny-payload", digest],
                              user=True, payload=True, seconds=10)
        finally:
            self.report["tiny_payload"]["status"] = self.report.get("tiny_payload_status", status)
        require(status == 0, "tiny-payload-failed")
        witness = json.loads((self.directory / "tiny.stdout").read_text())
        require(set(witness) == set(contract) | {"schema", "prototype_only", "contract_sha256",
                                                "pid", "parent", "start_ticks", "loopback"} and
                witness["schema"] == 1 and witness["prototype_only"] is True and
                witness["contract_sha256"] == digest and
                all(witness[key] == value for key, value in contract.items()) and
                all(witness[key] == self.owned[self.client.pid].identity[key]
                    for key in ("pid", "parent", "start_ticks", "netns")) and
                witness["loopback"] == [{"address": address, "healthy": True}
                                        for address in ("127.0.0.1", "127.73.29.11", "::1")],
                "changed-tiny-payload-witness")
        require(not live(self.owned[self.client.pid].fd), "tiny-payload-survived")
        self.report["tiny_payload"]["witness"] = witness
        self.fact("tiny-payload-completed", contract_sha256=digest, native_invoked=False, ownership_proven=False)

    def confined_state(self):
        current = self.snapshot(confined=True)
        matched = [self.compare_service(name, old, current["services"][name], confined=True)
                   for name, old in self.before["services"].items()]
        for key in ("settings", "store", "objects"):
            require(self.restoration_matches(key, self.before[key], current[key]) if key == "objects" else
                    current[key] == self.before[key], "existing-state-changed-during-mechanics")
        require(current["images"] == self.preloaded_images, "existing-images-changed-during-mechanics")
        for name, old in self.before["services"].items():
            actual = current["services"][name]
            require(actual["exe"] == old["exe"] and actual["argv"] == old["argv"],
                    "daemon-executable-changed")
        require(all(matched), "daemon-setting-changed")
        require(self.runner() == self.runner_before, "runner-control-identity-changed")
        self.fact("confined-engine-state", services=current["services"],
                  store_sha256=hashed(current["store"]), images_sha256=hashed(current["images"]),
                  objects_sha256=hashed(current["objects"]), settings_sha256=hashed(current["settings"]))

    def observe(self):
        # Sampling corroborates entry/inheritance. Missed short-lived children
        # remain gaps; only descriptor-bound ancestry grants cleanup ownership.
        for pid, held in list(self.owned.items()):
            if not live(held.fd) and held is not self.server and (self.client is None or pid != self.client.pid):
                held.close()
                del self.owned[pid]
        candidates = {}
        for path in Path("/proc").iterdir():
            if path.name.isdecimal():
                try:
                    row = process(int(path.name))
                    candidates[row["pid"]] = row
                except (OSError, Unsupported, ValueError):
                    self.sample_gaps += 1
        roots = {pid for pid, held in self.owned.items() if live(held.fd)}
        changed = True
        while changed:
            changed = False
            for pid, row in candidates.items():
                if pid in roots or row["parent"] not in roots:
                    continue
                held = None
                try:
                    held = HeldProcess(pid, row)
                    parent = self.owned[row["parent"]]
                    actual_parent = process(row["parent"])
                    require(live(parent.fd) and all(actual_parent[k] == parent.identity[k]
                                                   for k in ("pid", "start_ticks", "netns")), "parent-incarnation-changed")
                except (OSError, Unsupported):
                    if held is not None:
                        held.close()
                    self.sample_gaps += 1
                    continue
                self.owned[pid] = held
                require(held.identity["netns"] == self.namespace, "native-descendant-left-namespace")
                roots.add(pid)
                changed = True
        for pid in roots:
            try:
                row = process(pid)
                require(all(row[k] == self.owned[pid].identity[k] for k in ("pid", "start_ticks", "netns")),
                        "native-process-identity-changed")
                row["exe_sha256"] = self.executable_hash(pid)
                self.observed[(pid, row["start_ticks"])] = row
            except (FileNotFoundError, ProcessLookupError):
                self.sample_gaps += 1
            except Unsupported as error:
                if str(error) != "process-exited":
                    raise
                self.sample_gaps += 1

    def native_evidence(self):
        self.report["native_evidence_read"] = True
        events = [json.loads(line) for line in (self.out / "bep.json").read_text().splitlines()]
        require(events and events[-1].get("lastMessage") is True and not any("aborted" in e for e in events), "incomplete-native-bep")
        if getattr(self, "host_rehearsal", False):
            self.host_native_evidence(events)
            return
        results = [e["testResult"] for e in events if e.get("id", {}).get("testResult", {}).get("label") == LABEL]
        require(len(results) == 1 and results[0].get("cachedLocally", False) is False and
                results[0].get("executionInfo", {}).get("cachedRemotely", False) is False, "native-target-not-executed")
        logs = [o["uri"] for o in results[0]["testActionOutput"] if o["name"] == "test.log"]
        require(len(logs) == 1 and urlparse(logs[0]).scheme == "file", "missing-native-log")
        directory = Path(unquote(urlparse(logs[0]).path)).parent
        entries = list(directory.rglob("netns-test-entry.json"))
        require(len(entries) == 1, "missing-actual-test-entry")
        entry = json.loads(entries[0].read_text())
        require(entry["netns"] == self.namespace and entry["uid"] == self.uid and entry["gid"] == self.gid and
                sorted(entry["groups"]) == sorted(self.groups), "changed-test-entry-identity")
        fields = set(entry)
        if "dns" in fields:
            validate_spawn_witness(entry, native=True)
            require(entry["dns"]["outcome"] == "rejected", "spawn-dns-not-refused")
            fields.remove("dns")
        require(fields in (
                    {"prototype_only", "ownership_proven", "pid", "start_ticks", "netns", "uid", "gid", "groups",
                     "argv_sha256", "env_sha256", "cwd_sha256"},
                    {"prototype_only", "ownership_proven", "pid", "start_ticks", "netns", "uid", "gid", "groups",
                     "argv_sha256", "env_sha256", "cwd_sha256", "label", "mount_namespace_sha256", "canaries"}) and
                entry["prototype_only"] is True and entry["ownership_proven"] is False and
                all(type(entry[k]) is int for k in ("pid", "start_ticks", "netns", "uid", "gid")) and
                all(type(g) is int for g in entry["groups"]) and
                all(re.fullmatch("[0-9a-f]{64}", entry[k]) for k in ("argv_sha256", "env_sha256", "cwd_sha256")),
                "unsafe-test-entry-receipt")
        self.fact("actual-test-entry", **entry)
        rows = []
        for path in directory.rglob("services-lifecycle.jsonl"):
            rows.extend(json.loads(line) for line in path.read_text().splitlines())
        self.fact("native-services", services=lifecycle_rows(rows, self.observed, self.namespace))
        self.record_native_cases(directory)
        self.fact("native-descendant-samples", processes=list(self.observed.values()), every_process_observed=False,
                  observed_read_gaps=self.sample_gaps, unobserved_short_lived_processes="unknown")

    def record_native_cases(self, directory, label=LABEL):
        from bun_test_record import read_report
        package = label.removeprefix("//").split(":", 1)[0]
        cases, failures, reason = read_report(directory / "test.xml", package + "/test.xml")
        require(reason is None and bool(cases), "missing-native-cases")
        require(all(row["status"] in ("pass", "fail", "skip", "todo") for row in cases), "filtered-native-case")
        safe_cases = [{"ordinal": i, "case_sha256": hashed([row["file"], row["name"], row["line"]]),
                       "status": row["status"], "seconds": row["seconds"]} for i, row in enumerate(cases)]
        fields = {"label": label} if label != LABEL else {}
        self.fact("native-cases", **fields, count=len(cases), passed=sum(r["status"] == "pass" for r in cases),
                  failed=sum(r["status"] == "fail" for r in cases), skipped=sum(r["status"] == "skip" for r in cases),
                  todo=sum(r["status"] == "todo" for r in cases), cases=safe_cases,
                  hook_failures=len(failures), cases_sha256=hashed(cases), report_sha256=file_hash(directory / "test.xml")[0])

    def untouched_service_incarnations(self, after):
        for name, old in self.before["services"].items():
            actual = after["services"][name]["identity"]
            expected = old["identity"]
            matched = all(actual[key] == expected[key] for key in ("pid", "parent", "start_ticks", "netns"))
            self.fact("untouched-service-incarnation", service=name, matched=matched,
                      before=expected, after=actual)
            require(matched, "untouched-service-incarnation-changed")

    def restoration_comparisons(self, after):
        def services():
            matched = {name: self.compare_service(name, old, after["services"][name])
                       for name, old in self.before["services"].items()}
            for name, old in self.before["services"].items():
                actual = after["services"][name]
                yield old["identity"]["netns"], actual["identity"]["netns"], "service-placement-not-restored"
                yield True, matched[name], "service-config-not-restored"
        yield "services", services()
        for key in ("socket", "socket_config", "settings", "store", "objects", "images", "host"):
            yield key, ((self.before[key], after[key], "existing-state-not-restored"),)
        yield "runner", ((self.runner_before, self.runner(), "runner-control-identity-changed"),)

    def restoration_matches(self, category, before, after, *, strict_host=False):
        ignored = set()
        if category == "host" and "firewall_counters" in before and "firewall_counters" in after:
            ignored.add("firewall_counters")
            for family in (4, 6):
                key = str(family)
                configuration_equal = before.get("firewall" + key) == after.get("firewall" + key)
                counters_moved = before["firewall_counters"][key] != after["firewall_counters"][key]
                self.fact("firewall-comparison", family=family,
                          configuration_equal=configuration_equal, counters_moved=counters_moved,
                          outcome=("config-equal/counters-moved" if counters_moved else
                                   "config-equal/counters-unchanged") if configuration_equal else "configuration-changed",
                          before_counters=before["firewall_counters"][key],
                          after_counters=after["firewall_counters"][key])
        if category == "host":
            strict = strict_host or not self.canary_activity_started
            owned = self.baseline_docker_interfaces or frozenset()
            for component in ("interfaces", "routes4", "routes6"):
                if (component in before) == (component in after) and before.get(component) == after.get(component):
                    continue
                cache = self.interface_snapshots if component == "interfaces" else self.route_snapshots
                old, new = cache.get(before.get(component)), cache.get(after.get(component))
                available = old is not None and new is not None
                comparison = {"matched": False, "changed_leaves": []}
                if component == "interfaces":
                    if available:
                        comparison = interface_changes(old, new, owned, strict=strict)
                    kind, fields = "interface-comparison", {}
                else:
                    comparison["model_supported"] = False
                    comparison["defaults_equal"] = False
                    if available:
                        comparison = route_changes(old, new, owned, strict=strict)
                    kind, fields = "route-comparison", {"family": int(component[-1])}
                comparison["matched"] = comparison["matched"] and not strict
                self.fact(kind, strict=strict, projection_available=available, **fields, **comparison)
                if comparison["matched"]:
                    ignored.add(component)
        matched = ({key: value for key, value in before.items() if key not in ignored} ==
                   {key: value for key, value in after.items() if key not in ignored}) if category == "host" else before == after
        if matched:
            return True
        if category == "objects":
            cache = self.object_snapshots
            old, new = cache.get(hashed(before)), cache.get(hashed(after))
            bridge = predefined_bridge_replacement(before, after, old, new) if self.mutated and not strict_host else None
            old_leaves, new_leaves = {}, {}
            schema = dict.fromkeys(("containers", "container_config", "networks", "network_config", "volumes", "volume_config"))
            hashed_leaves(before, (), schema, old_leaves)
            hashed_leaves(after, (), schema, new_leaves)
            self.fact("object-comparison", matched=bridge is not None,
                      projection_available=old is not None and new is not None, predefined_bridge=bridge,
                      changed_leaves=object_changes(old, new) if old is not None and new is not None else [],
                      component_changes=changed_hash_leaves(old_leaves, new_leaves))
            if bridge is not None:
                return True
        difference = {"category": category, "before_sha256": hashed(before), "after_sha256": hashed(after)}
        if category == "host":
            difference["host_component"] = next(
                (key for key in ("interfaces", "routes4", "routes6", "firewall4", "firewall6")
                 if key not in ignored and ((key in before) != (key in after) or before.get(key) != after.get(key))), "other")
        self.report.setdefault("restoration_difference", difference)
        return False

    def cleanup(self):
        if self.restored:
            return
        self.restoring = True
        errors = []
        def attempt(operation, name="cleanup-operation"):
            try:
                with self.operation(name):
                    operation()
            except BaseException as error:
                errors.append("restoration-operation-failed")
                self.report.setdefault("cleanup_failures", []).append(failure_site(error))
                with (self.directory / "restoration-diagnostics").open("a") as private:
                    traceback.print_exc(file=private)
        cleanup_rows = []
        def stop_owned(held, role):
            held.stop()
            require(held.fd is not None and not live(held.fd), "owned-exit-observation-unavailable")
            require(len(cleanup_rows) < 8192, "too-many-owned-cleanup-observations")
            cleanup_rows.append({**held.identity, "role": role, "pidfd_observed_exited": True,
                                 "observation_ns": time.monotonic_ns()})
        # Engine confinement is retained until all owned clients/tests/canaries end.
        for held in reversed(list(self.owned.values())):
            if held is not self.server:
                role = "native-client" if self.client is not None and held.identity["pid"] == self.client.pid else "descriptor-bound-descendant"
                attempt(lambda held=held, role=role: stop_owned(held, role))
        if self.nsfd is not None and self.bazel_private_started:
            attempt(lambda: self.run([self.bazel, "shutdown"], user=True, seconds=30))
            if self.server is not None:
                attempt(lambda: stop_owned(self.server, "bazel-server"))
        if cleanup_rows:
            self.fact("owned-process-cleanup", rows=cleanup_rows, limit=8192, labels=self.labels,
                      binding=self.binding)
        for name, intent in list(self.canary_intents.items()):
            def recover(name=name, intent=intent):
                status, raw = self.run(["docker", "container", "inspect", name], check=False)
                require(status == 0, "canary-recovery-unavailable")
                row = json.loads(raw)[0]
                cid = intent["id"]
                require(cid is not None, "unknown-canary-recovery")
                if cid in self.canaries:
                    self.check_canary(cid, row, "recovery")
                else:
                    self.bind_canary(cid, row, name)
                    canary_configuration(row, self.image, self.image_id, self.image_env, intent["mode"], name)
                self.canary_intents.pop(name, None)
            attempt(recover, "canary-recovery")
        for cid in list(self.canaries):
            attempt(lambda cid=cid: self.remove_canary(cid), "canary-cleanup")
        owned_cleanup_proven = not errors
        self.report["owned_cleanup_proven"] = owned_cleanup_proven
        # An unproven owned client or canary keeps the engine confined and the
        # keeper held; restoring services would unconfine work still running.
        if self.mutated and owned_cleanup_proven:
            attempt(lambda: self.system("stop", "docker.socket"))
            attempt(lambda: self.system("stop", "docker.service"))
            attempt(lambda: self.system("stop", "containerd.service"))
            for path, identity, digest in reversed(self.dropins):
                def remove(path=path, identity=identity, digest=digest):
                    try:
                        actual = path.lstat()
                    except FileNotFoundError:
                        return
                    require(stat.S_ISREG(actual.st_mode) and
                            all(getattr(actual, key) == getattr(identity, key)
                                for key in ("st_dev", "st_ino", "st_uid", "st_gid", "st_mode")) and
                            file_hash(path)[0] == digest, "owned-dropin-changed")
                    path.unlink()
                attempt(remove)
            for directory, identity in reversed(self.created_dirs):
                def remove_directory(directory=directory, identity=identity):
                    try:
                        actual = directory.lstat()
                    except FileNotFoundError:
                        return
                    require(stat.S_ISDIR(actual.st_mode) and
                            all(getattr(actual, key) == getattr(identity, key)
                                for key in ("st_dev", "st_ino", "st_uid", "st_gid", "st_mode")),
                            "owned-directory-changed")
                    directory.rmdir()
                attempt(remove_directory)
            attempt(lambda: self.system("daemon-reload"))
            attempt(lambda: self.system("start", "containerd.service"))
            attempt(lambda: self.system("start", "docker.service"))
            if self.before["socket"]["ActiveState"] != "active":
                attempt(lambda: self.system("stop", "docker.socket"))
        if self.before is not None and owned_cleanup_proven:
            if self.dns_baselines and not errors:
                def restored_dns():
                    private = self.nsfd
                    self.nsfd = None
                    try:
                        self.dns("after")
                    finally:
                        self.nsfd = private
                attempt(restored_dns, "restored-dns")
            def restore_image():
                if self.image is not None and not self.image_was_present:
                    for name in ("docker.service", "containerd.service"):
                        unit = self.unit(name)
                        require(unit["ActiveState"] == "active" and unit["NetworkNamespacePath"] == "" and
                                process(int(unit["MainPID"]))["netns"] == self.host_ns, "unplanned-socket-activation-refused")
                    status, raw = self.run(["docker", "image", "inspect", self.image], check=False)
                    if status == 0:
                        identity = json.loads(raw)[0]["Id"]
                        require(self.image_id is None or identity == self.image_id, "preloaded-image-identity-changed")
                        self.docker("image", "rm", self.image)
            attempt(restore_image, "image-cleanup")
            after = None
            def verify():
                nonlocal after
                after = self.snapshot()
                self.after = after
                for category, pairs in self.restoration_comparisons(after):
                    for old, actual, code in pairs:
                        require(self.restoration_matches(category, old, actual), code)
                    if category == "services":
                        self.services_restored = True
                for name, service in after["services"].items():
                    self.fact("restored-service-placement", service=name,
                              before=self.before["services"][name]["identity"], after=service["identity"])
                self.fact("runner-control", phase="after", processes=self.runner())
                self.fact("exact-restoration", matched=True, host=after["host"], store_sha256=hashed(after["store"]),
                          images_sha256=hashed(after["images"]), objects_sha256=hashed(after["objects"]), runner=self.runner_before)
            attempt(verify, "restoration-verification")
            if self.host_rehearsal and after is not None:
                attempt(lambda: self.retain_restoration_classifier_inputs(after), "restoration-classifier-inputs")
        release = owned_cleanup_proven and (not self.mutated or self.services_restored)
        keeper_created = self.keeper_pid is not None
        if release and self.nsfd is not None:
            def no_leftovers():
                checked, gone, private = 0, 0, []
                try:
                    for path in Path("/proc").iterdir():
                        if path.name.isdecimal() and int(path.name) != self.keeper_pid:
                            try:
                                namespace = (path / "ns/net").stat().st_ino
                            except (FileNotFoundError, ProcessLookupError):
                                gone += 1
                                continue
                            checked += 1
                            if namespace == self.namespace:
                                private.append({"pid": int(path.name), "netns": namespace})
                            require(namespace != self.namespace, "private-process-remains")
                finally:
                    self.fact("namespace-membership-scan", namespace=self.namespace, checked_pid_count=checked,
                              disappeared_during_read=gone, private_processes=private,
                              keeper=self.keeper.identity if self.keeper is not None else None)
            attempt(no_leftovers)
            release = not errors
        if release:
            if self.keeper_pipe is not None:
                os.write(self.keeper_pipe, b"release")
                os.close(self.keeper_pipe)
                self.keeper_pipe = None
            if self.keeper_pid is not None:
                attempt(lambda: os.waitpid(self.keeper_pid, 0))
                self.keeper_pid = None
                if self.keeper is not None:
                    self.keeper.close()
            if self.nsfd is not None:
                os.close(self.nsfd)
                self.nsfd = None
            for held in self.owned.values():
                held.close()
        self.report["keeper_release"] = ("not-created" if not keeper_created else
                                         "released-last" if release else "retained-restoration-unproven")
        self.restored = not errors
        self.report["restoration"] = "verified" if not errors else "failed-or-unknown"
        self.save()
        require(not errors, "restoration-failed")

    def execute(self):
        status = 2
        diagnostic_ready = False
        self.report.update(source_stage=SOURCE_STAGE, native_invoked=False, ownership_proven=False,
                           native_preload_invoked=False, private_bazel_start_attempted=False,
                           native_evidence_read=False, tiny_payload_invoked=False)
        diagnostic = SOURCE_STAGE != "native"
        mechanics = SOURCE_STAGE == "namespace-mechanics"
        if diagnostic:
            self.report["diagnostic"] = {"stage": SOURCE_STAGE, "result": "incomplete", "complete": False}
        try:
            require(SOURCE_STAGE in ("untouched-preflight", "namespace-mechanics", "native"), "unsupported-source-stage")
            self.report["phase"] = "preflight"
            with self.operation("preflight"):
                self.preflight()
            self.report["phase"] = "untouched-comparison"
            with self.operation("untouched-comparison"):
                after = self.snapshot()
                for category, pairs in self.restoration_comparisons(after):
                    for old, actual, code in pairs:
                        require(self.restoration_matches(category, old, actual, strict_host=True), code)
                if diagnostic:
                    self.untouched_service_incarnations(after)
                self.fact("untouched-comparison", matched=True)
            if diagnostic:
                self.report["phase"] = "image-preparation"
                self.prepare_image()
                self.report["phase"] = "baseline-canaries"
                with self.operation("local-loopback"):
                    controls = self.document([sys.executable, str(Path(__file__).resolve()), "--loopback"], user=True)
                    require(controls == [{"address": address, "healthy": True}
                                         for address in ("127.0.0.1", "127.73.29.11", "::1")], "local-loopback-unhealthy")
                    self.fact("loopback", phase="before", controls=controls)
                self.outside_controls("before")
                with self.operation("resolver-controls"):
                    self.dns("before")
                if mechanics:
                    self.report["phase"] = "host-bazel-shutdown"
                    with self.operation("host-bazel-shutdown"):
                        self.quiesce_prepared_bazel()
                else:
                    diagnostic_ready = True
                    status = 0
            else:
                self.report["phase"] = "preload"
                with self.operation("preload"):
                    self.preload()
            if not diagnostic or mechanics:
                self.report["phase"] = "namespace-creation"
                with self.operation("namespace-creation"):
                    self.keep_namespace()
                self.report["phase"] = "service-transition"
                with self.operation("service-transition"):
                    self.transition()
                if mechanics:
                    self.report["phase"] = "tiny-payload"
                    with self.operation("tiny-payload"):
                        self.tiny_payload()
                        self.network_state()
                    self.report["phase"] = "confined-verification"
                    with self.operation("confined-verification"):
                        self.confined_state()
                    diagnostic_ready = True
                    status = 0
                else:
                    self.report["phase"] = "private-bazel-start"
                    with self.operation("private-bazel-start"):
                        self.start_private_bazel()
                    self.report["phase"] = "native-command"
                    with self.operation("native-command"):
                        status = self.run([self.bazel, *self.words], user=True, native=True, seconds=None)
                        self.observe()
                        self.network_state()
                        require(self.restoration_matches("objects", self.before["objects"], self.objects()),
                                "unexpected-native-docker-objects")
                        require(self.runner() == self.runner_before, "runner-control-identity-changed")
                        self.native_evidence()
                    self.report["disposition"] = "native-completed-prototype-only" if status == 0 else "native-failed"
        except BaseException as error:
            self.report["failure_state"] = {
                "phase": self.report.get("phase", "unobserved"),
                "preload_operations": {row["operation"]: row["state"] for row in self.events
                                       if row["kind"] == "preload-operation"},
                "services_transition_started": self.mutated,
                "keeper_forked": self.keeper_pid is not None,
                "private_bazel_start_attempted": self.bazel_private_started}
            self.report["failure_site"] = failure_site(error)
            with (self.directory / "failure").open("a") as private:
                traceback.print_exc(file=private)
            self.report["disposition"] = "unsupported-or-incomplete"
            self.report["failure_class"] = type(error).__name__ if isinstance(error, (Unsupported, OSError, ValueError, KeyError)) else "internal-error"
            if isinstance(error, Unsupported):
                self.report["failure_code"] = str(error)
            status = 2
        finally:
            self.report["execution_status"] = status
            self.report["phase"] = "cleanup"
            try:
                with self.operation("cleanup"):
                    self.cleanup()
                if SOURCE_STAGE == "untouched-preflight" and diagnostic_ready:
                    with self.operation("final-service-incarnations"):
                        self.untouched_service_incarnations(self.after)
            except BaseException as error:
                self.report["cleanup_failure"] = failure_site(error)
                self.report["disposition"] = "restoration-failed"
                status = 2
            self.report["phase"] = "firewall-publication"
            try:
                with self.operation("firewall-publication"):
                    published = self.publish_firewall_artifact()
                    require(published and (not diagnostic or
                            self.report.get("firewall_artifact", {}).get("state") == "published"),
                            "firewall-artifact-publication-refused")
            except BaseException as error:
                self.report["publication_failure"] = failure_site(error)
                status = 2
                disposition = self.report.get("disposition")
                if disposition not in ("native-failed", "restoration-failed"):
                    self.report["disposition"] = "unsupported-or-incomplete"
                if disposition != "native-failed":
                    self.report.setdefault("failure_code", "firewall-artifact-publication-refused")
            status = 128 + self.cancelled if self.cancelled else status
            if diagnostic:
                complete = diagnostic_ready and status == 0 and self.report.get("restoration") == "verified"
                self.report["diagnostic"].update(result="passed" if complete else "failed", complete=complete)
                if complete:
                    self.report["disposition"] = "diagnostic-completed-prototype-only"
                elif self.report.get("disposition") not in ("restoration-failed", "unsupported-or-incomplete"):
                    self.report["disposition"] = "unsupported-or-incomplete"
            self.report["supervisor_status"] = status
            self.save()
            # A nonempty directory retains native streams and diagnostics privately
            # on this ephemeral runner, never in the artifact directory.
            if not any(self.directory.iterdir()):
                self.directory.rmdir()
        return status


def main():
    if sys.argv[1:2] == ["--exec-gated"]:
        descriptor = int(sys.argv[2])
        require(os.read(descriptor, 2) == b"go", "native-launch-not-acknowledged")
        os.close(descriptor)
        os.execvpe(sys.argv[3], sys.argv[3:], original_environment())
    if sys.argv[1:2] == ["--tcp"]:
        print(json.dumps(tcp(int(sys.argv[2])) | {"netns": Path("/proc/self/ns/net").stat().st_ino}))
        return 0
    if sys.argv[1:] == ["--loopback"]:
        print(json.dumps(loopback()))
        return 0
    if sys.argv[1:] == ["--dns"]:
        print(json.dumps(dns_lookup()))
        return 0
    if sys.argv[1:2] == ["--tiny-payload"]:
        require(len(sys.argv) == 3, "invalid-tiny-payload-contract")
        contract = tiny_contract(os.getuid(), os.getgid(), os.getgroups(), Path.cwd(),
                                 original_environment(), Path("/proc/self/ns/net").stat().st_ino)
        require(sys.argv[2] == hashed(contract), "changed-tiny-payload-contract")
        print(json.dumps(contract | process(os.getpid()) | {
            "schema": 1, "prototype_only": True, "contract_sha256": hashed(contract), "loopback": loopback()}))
        return 0
    if sys.argv[1:2] == ["--supervise"]:
        return Prototype(sys.argv[2]).execute()
    launch(sys.argv[1:])
    return 2


if __name__ == "__main__":
    try:
        sys.exit(main())
    except BaseException as error:
        if isinstance(error, SystemExit):
            raise
        print("namespace prototype unsupported or incomplete; no ownership check proven", file=sys.stderr)
        sys.exit(2)
