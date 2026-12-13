#!/usr/bin/env python3
"""The unchanged UID1001 browser job cannot apply host forwarding rules itself."""
import argparse
import errno
import ctypes
from collections import deque
import fcntl
import hashlib
import ipaddress
import json
import math
import os
from pathlib import Path
import re
import secrets
import select
import shlex
import signal
import socket
import stat
import struct
import subprocess
import sys
import time

import browser_container_probe as probe

sys.dont_write_bytecode = True
IMAGE = "ghcr.io/cybermonklabs/legion/ci@sha256:06d9a460628aa0c9d86f42a2cfc3e12c8198a11d7ad68862e932d0ab0b630073"
IMAGE_CONFIG = "sha256:58dd673541e1bf1a72734c488b0824d25ed336335283ac00097ef94f001d7b86"
HEX64 = re.compile(r"[0-9a-f]{64}")
INTERFACE = re.compile(r"[A-Za-z0-9_.-]{1,15}")
OUTSIDE_NAME = "example.com"
SERVICE_SECONDS = 900
OBSERVATION_SECONDS = 90
NATIVE_SECONDS = 360
HANDOFF_SECONDS = 15
FINISH_SECONDS = 60
CLEANUP_SECONDS = 180
SOCKET_SAMPLE_PERIOD = 1.0
SOCKET_SAMPLE_SECONDS = 0.1
SOCKET_MAX_PROCESSES = 2048
SOCKET_MAX_PROCESS_FDS = 2048
SOCKET_MAX_FDS = 8192
SOCKET_TABLE_BYTES = 262144
SOCKET_MAX_TABLE_ROWS = 2048
SOCKET_MAX_PROGRAMS = 32
SOCKET_MAX_SAMPLES = 400
SOCKET_REPORT_BYTES = 262144
MAILBOX_BYTES = 1048576
SOCKET_DIRECTORY_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_CLOEXEC | os.O_NOFOLLOW
MESSAGES = {"begin.json", "active.json", "sample.json", "sampled.json", "hosts.json", "hosts-sampled.json",
            "dns.json", "dns-sampled.json", "native-start.json", "native-ready.json", "native.json",
            "finish.json", "stop.json", "done.json"}
STOPPED = False


class Refusal(Exception):
    pass


class JobNetworkRefusal(Refusal):
    pass


def require(condition, reason):
    if not condition:
        raise Refusal(reason)


SOURCE_PATHS = {
    "controller": "/source/.github/scripts/browser_controller_tiny.py",
    "binding": "/source/.github/scripts/browser_controller_tiny.py (bound startup metadata)",
    "self-status": "/proc/self/status",
    "self-pid": "/proc/self/ns/pid",
    "self-net": "/proc/self/ns/net",
    "pid1-status": "/proc/1/status",
    "pid1-comm": "/proc/1/comm",
    "pid1-exe": "/proc/1/exe",
    "pid1-pid": "/proc/1/ns/pid",
    "pid1-net": "/proc/1/ns/net",
    "namespace-executable": "/usr/bin/nsenter",
    "self-mountinfo": "/proc/self/mountinfo",
    "self-cgroup": "/proc/self/cgroup",
    "docker-root": "/proc/1/root",
    "docker-socket": "/proc/1/root/var/run/docker.sock",
    "source-bind": "/source",
    "host-source-bind": "/proc/1/root/<bound-host-workspace>",
    "mailbox": "/source/.browser-controller-tiny-<run>-<attempt>/<message>.json",
    "host-mailbox": "/proc/1/root/<bound-host-workspace>/.browser-controller-tiny-<run>-<attempt>/<message>.json",
    "runner-process": "/proc/<observed-runner-or-ancestor-pid>/{comm,stat,ns/pid,ns/net}",
    "job-process": "/proc/<observed-job-pid>/{stat,ns/net}",
    "job-resolver": "/proc/<observed-job-pid>/root/etc/resolv.conf",
    "job-net": "/proc/<observed-job-pid>/ns/net",
    "job-firewall": "/usr/sbin/{iptables,ip6tables,-save} (job network namespace only)",
    "job-nft": "/usr/sbin/nft (job network namespace only)",
    "host-ip": "/usr/sbin/ip",
    "forward4": "/usr/sbin/iptables (filter/FORWARD or owned chain)",
    "forward6": "/usr/sbin/ip6tables (filter/FORWARD or owned chain)",
    "forward-both": "/usr/sbin/{iptables,ip6tables} (filter/FORWARD or owned chain)",
    "bridge4": "/proc/1/root/proc/sys/net/bridge/bridge-nf-call-iptables",
    "bridge6": "/proc/1/root/proc/sys/net/bridge/bridge-nf-call-ip6tables",
}


class Diagnostics:
    def __init__(self):
        self.stage, self.path = "controller-start", SOURCE_PATHS["controller"]
        self.stages, self.errors = {}, {}

    def describe(self, error):
        if error in self.errors:
            return dict(self.errors[error])
        cause, number = error, getattr(error, "errno", None)
        while number is None and cause.__cause__ is not None:
            cause = cause.__cause__
            number = getattr(cause, "errno", None)
        filename = getattr(cause, "filename", None)
        source_path = filename if filename in SOURCE_PATHS.values() else self.path
        return {"stage": self.stage, "exception": type(error).__name__,
                "errno": number, "source_path": source_path}

    def run(self, stage, path, operation, *arguments, **keywords):
        require(path in SOURCE_PATHS, "unknown-source-owned-path")
        self.stage, self.path = stage, SOURCE_PATHS[path]
        try:
            value = operation(*arguments, **keywords)
        except Exception as error:
            failure = self.describe(error)
            self.errors[error] = failure
            self.stages[stage] = {"available": False, **failure}
            raise
        self.stages[stage] = {"available": True, "source_path": SOURCE_PATHS[path]}
        return value

    def optional(self, stage, path, operation, *arguments, **keywords):
        try:
            value = self.run(stage, path, operation, *arguments, **keywords)
        except Exception as error:
            return None, {"available": False, "failure": self.describe(error)}
        return value, {"available": True, "sha256": probe.hashed(value)}


def self_observation(diagnostic):
    result = {"effective_uid_is_root": os.geteuid() == 0, "self_is_pid1": os.getpid() == 1}
    status, result["status"] = diagnostic.optional("controller-self-status", "self-status", Path("/proc/self/status").read_text)
    result["capabilities"] = probe.capabilities(status or "")
    self_pid, result["self_pid_namespace"] = diagnostic.optional(
        "controller-self-pid-namespace", "self-pid", namespace, "self", "pid")
    pid1_pid, result["pid1_pid_namespace"] = diagnostic.optional(
        "controller-pid1-pid-namespace", "pid1-pid", namespace, 1, "pid")
    pid1_status, result["pid1_status"] = diagnostic.optional("controller-pid1-status", "pid1-status", Path("/proc/1/status").read_text)
    comm, result["pid1_comm"] = diagnostic.optional("controller-pid1-process", "pid1-comm", Path("/proc/1/comm").read_text)
    executable, result["pid1_executable"] = diagnostic.optional("controller-pid1-executable", "pid1-exe", os.readlink, "/proc/1/exe")
    runner, result["runner_processes"] = diagnostic.optional("controller-self-runner", "runner-process", runner_identity)
    fields = dict(line.split(":", 1) for line in (pid1_status or "").splitlines() if ":" in line)
    result["pid_namespace_equal"] = self_pid is not None and self_pid == pid1_pid
    result["pid1_init_signature_observed"] = (comm is not None and comm.strip() == "systemd"
        and executable is not None and Path(executable).name == "systemd"
        and fields.get("PPid", "").strip() == "0" and fields.get("NSpid", "").split() == ["1"])
    result["host_init_relation_verified"] = bool(result["pid_namespace_equal"] and not result["self_is_pid1"]
        and result["pid1_init_signature_observed"] and runner is not None
        and all(row["pid_namespace"] == pid1_pid and row["pid1_ancestor"] for row in runner.values()))
    return result, runner


def object_identity(current):
    return probe.hashed([current.st_dev, current.st_ino, stat.S_IFMT(current.st_mode)])


class RootedSocket:
    def __init__(self, descriptor):
        self.descriptor = descriptor

    def __str__(self):
        if self.descriptor is None:
            raise OSError(errno.EBADF, "rooted socket closed")
        # A pathname reconnect could follow a replaced link or socket.
        return "/proc/self/fd/" + str(self.descriptor)

    def close(self):
        descriptor, self.descriptor = self.descriptor, None
        if descriptor is not None:
            os.close(descriptor)


def docker_surface(diagnostic, *, root_path=SOURCE_PATHS["docker-root"]):
    evidence = {"available": False, "present": None, "is_socket": None, "outcome": "error",
                "links": [], "parent_clamps": 0, "transport": "/proc/self/fd/<pinned-socket-fd>"}
    directories, names = [], []
    opened, terminal, terminal_name = None, None, None
    def refuse(number):
        raise OSError(number, "rooted socket resolution refused")
    try:
        directories.append(diagnostic.run("docker-root-open", "docker-root",
                                          lambda: os.open(root_path, os.O_PATH | os.O_DIRECTORY | os.O_CLOEXEC)))
        evidence["root_identity_sha256"] = object_identity(
            diagnostic.run("docker-root-identity", "docker-root", os.fstat, directories[0]))
        pending = deque("var/run/docker.sock".split("/"))
        while pending:
            component = pending.popleft()
            if isinstance(component, dict):
                component["target_identity_sha256"] = object_identity(diagnostic.run(
                    "docker-socket-link-target-identity", "docker-socket", os.fstat,
                    terminal if terminal is not None else directories[-1]))
                component["target_path_sha256"] = probe.hashed("/" + "/".join(
                    names + ([terminal_name] if terminal is not None else [])))
                continue
            if terminal is not None:
                diagnostic.run("docker-socket-component-open", "docker-socket", refuse, errno.ENOTDIR)
            if component in ("", "."):
                continue
            if component == "..":
                if len(directories) > 1:
                    os.close(directories.pop())
                    names.pop()
                else:
                    evidence["parent_clamps"] += 1
                continue
            opened = diagnostic.run("docker-socket-component-open", "docker-socket", os.open, component,
                                    os.O_PATH | os.O_NOFOLLOW | os.O_CLOEXEC, dir_fd=directories[-1])
            current = diagnostic.run("docker-socket-component-identity", "docker-socket", os.fstat, opened)
            if stat.S_ISLNK(current.st_mode):
                link = {"path_sha256": probe.hashed("/" + "/".join([*names, component])),
                        "identity_sha256": object_identity(current), "target_sha256": None, "relation": None,
                        "followed": False, "target_identity_sha256": None, "target_path_sha256": None}
                evidence["links"].append(link)
                target = diagnostic.run("docker-socket-link-read", "docker-socket", os.readlink, "", dir_fd=opened)
                link.update(target_sha256=probe.hashed(target), relation="absolute" if target.startswith("/") else "relative")
                os.close(opened)
                opened = None
                # Linux follows at most 40 links in one lookup.
                if len(evidence["links"]) > 40:
                    diagnostic.run("docker-socket-link-bound", "docker-socket", refuse, errno.ELOOP)
                if target.startswith("/"):
                    while len(directories) > 1:
                        os.close(directories.pop())
                    names.clear()
                link["followed"] = True
                # Reopening a link target by name could observe a replacement.
                pending.extendleft(reversed([*target.split("/"), link]))
            elif stat.S_ISDIR(current.st_mode):
                directories.append(opened)
                opened = None
                names.append(component)
            else:
                terminal, opened, terminal_name = opened, None, component
        current = diagnostic.run("docker-socket-final-identity", "docker-socket", os.fstat,
                                 terminal if terminal is not None else directories[-1])
        is_socket = stat.S_ISSOCK(current.st_mode)
        evidence.update(available=is_socket, present=True, is_socket=is_socket,
                        outcome="socket" if is_socket else "non-socket")
        if not is_socket:
            return None, evidence
        evidence["socket"] = {"identity_sha256": object_identity(current),
                              "path_sha256": probe.hashed("/" + "/".join([*names, terminal_name]))}
        endpoint, terminal = RootedSocket(terminal), None
        return endpoint, evidence
    except Exception as error:
        failure = diagnostic.describe(error)
        evidence["failure"] = failure
        if failure["stage"] == "docker-socket-component-open" and failure["errno"] == errno.ENOENT:
            evidence.update(present=False, outcome="absent")
        return None, evidence
    finally:
        if opened is not None:
            os.close(opened)
        if terminal is not None:
            os.close(terminal)
        while directories:
            os.close(directories.pop())


def enter_pid1_network(diagnostic):
    before = diagnostic.run("controller-network-before", "self-net", namespace, "self")
    target = diagnostic.run("pid1-network-identity", "pid1-net", namespace, 1)
    descriptor = diagnostic.run("pid1-network-open", "pid1-net", open, "/proc/1/ns/net", "rb")
    with descriptor:
        def enter():
            libc = ctypes.CDLL(None, use_errno=True)
            ctypes.set_errno(0)
            if libc.setns(ctypes.c_int(descriptor.fileno()), ctypes.c_int(0x40000000)) != 0:
                raise OSError(ctypes.get_errno(), "PID1 network entry refused")
        diagnostic.run("pid1-network-entry", "pid1-net", enter)
    diagnostic.run("pid1-network-equality", "self-net",
                   lambda: require(namespace("self") == target == namespace(1), "pid1-network-not-equal"))
    return before, target


def forward_observation(diagnostic, phase="before"):
    result = {}
    for family in (4, 6):
        key = "forward" + str(family)
        configuration, evidence = diagnostic.optional("forward-configuration-" + phase + "-ipv" + str(family), key, firewall, family, ["-S", "FORWARD"])
        if configuration is None:
            result[family] = evidence
            continue
        listing, counters = diagnostic.optional("forward-counters-" + phase + "-ipv" + str(family), key, firewall, family,
                                               ["-L", "FORWARD", "-n", "-v", "-x", "--line-numbers"])
        if listing is None:
            result[family] = {**counters, "configuration_sha256": probe.hashed(configuration)}
            continue
        rows = []
        for line in listing.splitlines():
            values = line.split()
            if values and values[0].isdigit():
                diagnostic.run("forward-counter-projection-" + phase + "-ipv" + str(family), key,
                               lambda: require(len(values) >= 4 and values[1].isdigit() and values[2].isdigit(), "invalid-forward-counter"))
                rows.append({"index": int(values[0]), "packets": int(values[1]), "bytes": int(values[2]),
                             "target_sha256": probe.hashed(values[3])})
        result[family] = {"available": True, "configuration_sha256": probe.hashed(configuration),
                          "listing_sha256": probe.hashed(listing), "counters": rows}
    return result


def read_only_preflight(diagnostic, facts, self_evidence):
    docker_socket, facts["docker_socket"] = docker_surface(diagnostic)
    try:
        before, target = enter_pid1_network(diagnostic)
        facts["pid1_network_entered"] = True
        facts["network_namespaces"] = {"controller_before_sha256": probe.hashed(before),
                                       "controller_during_sha256": probe.hashed(namespace("self")),
                                       "pid1_sha256": probe.hashed(target)}
        facts["forward_before"] = forward_observation(diagnostic)
        diagnostic.run("forward-preflight", "forward-both",
                       lambda: require(all(row.get("available") is True for row in facts["forward_before"].values()), "forward-preflight-unavailable"))
        diagnostic.run("host-init-relation", "pid1-pid",
                       lambda: require(self_evidence["host_init_relation_verified"], "host-init-relation-unavailable"))
        facts["controller_host_netns_equal"] = True
        diagnostic.run("controller-network-placement", "self-net",
                       lambda: require(before != target, "controller-network-not-distinct"))
        diagnostic.run("job-identity", "docker-socket",
                       lambda: require(docker_socket is not None, "job-identity-unavailable-without-docker-api"))
        return docker_socket, before
    except BaseException:
        if docker_socket is not None:
            docker_socket.close()
        raise


def rule_preflight(diagnostic, facts, verify_identity):
    facts["bridge_filtering"] = {}
    for family in (4, 6):
        key = "bridge" + str(family)
        value, observation = diagnostic.optional(
            "bridge-filter-read-ipv" + str(family), key, Path(SOURCE_PATHS[key]).read_text)
        row = {"available": observation["available"], "present": None, "value": None,
               "enabled": None, "source_path": SOURCE_PATHS[key]}
        if value is None:
            row["failure"] = observation["failure"]
            if row["failure"]["errno"] == errno.ENOENT:
                row["present"] = False
        else:
            value = value.strip()
            row.update(present=True, value_sha256=probe.hashed(value))
            if value in ("0", "1"):
                row.update(value=int(value), enabled=value == "1")
        facts["bridge_filtering"][family] = row
    verify_identity()


def public_rules(snapshot):
    return {family: {"chain_sha256": probe.hashed(row["chain"]), "jump_sha256": probe.hashed(row["jump"]),
                     "rules_sha256": probe.hashed(row["rules"]), "references": row["references"],
                     "counters": [{"index": counter["index"], "packets": counter["packets"], "bytes": counter["bytes"],
                                   "target_sha256": probe.hashed(counter["target"])} for counter in row["counters"]]}
            for family, row in snapshot.items()}


def ipv4_counter_proof(before, during, after):
    target = probe.hashed("REJECT")
    def observe(snapshot):
        if not isinstance(snapshot, dict) or not isinstance(snapshot.get("4"), dict):
            return None
        family = snapshot["4"]
        hashes = tuple(family.get(key) for key in ("chain_sha256", "jump_sha256", "rules_sha256"))
        if family.get("references") != 1 or any(not isinstance(value, str) or not HEX64.fullmatch(value) for value in hashes):
            return None
        rows = family.get("counters")
        if not isinstance(rows, list) or any(not isinstance(row, dict) for row in rows):
            return None
        rejected = [row for row in rows if row.get("target_sha256") == target]
        if len(rejected) != 1:
            return None
        row = rejected[0]
        if (type(row.get("index")) is not int or row["index"] <= 0
                or any(type(row.get(key)) is not int or row[key] < 0 for key in ("packets", "bytes"))):
            return None
        return (*hashes, row["index"]), row["packets"], row["bytes"]
    def change(left, right):
        result = {"available": False, "packets_delta": None, "bytes_delta": None,
                  "monotonic": False, "incremented": False}
        if left is None or right is None or left[0] != right[0]:
            return result
        packets, octets = right[1] - left[1], right[2] - left[2]
        result.update(available=True, packets_delta=packets, bytes_delta=octets,
                      monotonic=packets >= 0 and octets >= 0, incremented=packets > 0 and octets > 0)
        return result
    initial, sampled, final = (observe(snapshot) for snapshot in (before, during, after))
    window, post_probe = change(initial, sampled), change(sampled, final)
    return {"probe_window": window, "post_probe": post_probe,
            "counted": window["incremented"] and post_probe["monotonic"]}


def source_hashes():
    root = Path(__file__).parent
    return {"controller": hashlib.sha256((root / "browser_controller_tiny.py").read_bytes()).hexdigest(),
            "probe": hashlib.sha256((root / "browser_container_probe.py").read_bytes()).hexdigest()}


def check_binding(document, expected):
    require(isinstance(document, dict), "invalid-binding")
    require(all(document.get(key) == value for key, value in expected.items()), "binding-mismatch")
    require(isinstance(document.get("nonce"), str) and HEX64.fullmatch(document["nonce"]), "invalid-nonce")


def environment_binding(environment, sources):
    result = {"head": environment.get("GITHUB_SHA"), "ref": environment.get("GITHUB_REF"),
              "event": environment.get("GITHUB_EVENT_NAME"), "run_id": environment.get("GITHUB_RUN_ID"),
              "run_attempt": environment.get("GITHUB_RUN_ATTEMPT"), "sources": sources,
              "check_run_id": environment.get("TINY_CHECK_RUN_ID")}
    require(isinstance(result["head"], str) and probe.SHA.fullmatch(result["head"]), "invalid-head")
    require(result["ref"] == probe.REF and result["event"] == "workflow_dispatch", "wrong-experiment")
    require(all(isinstance(result[key], str) and probe.POSITIVE.fullmatch(result[key])
                for key in ("run_id", "run_attempt", "check_run_id")), "invalid-run")
    require(environment.get("GITHUB_REPOSITORY") == "cybermonklabs/legion", "wrong-repository")
    return result


def message_bytes(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":")).encode() + b"\n"


def bounded_native_socket_report(value):
    if "native_socket_samples" not in value:
        return value
    samples = value["native_socket_samples"]
    core = {key: item for key, item in value.items() if key != "native_socket_samples"}
    budget = MAILBOX_BYTES - len(message_bytes(core)) - len(b'"native_socket_samples":') - int(bool(core))
    reason = "mailbox-bound"
    try:
        if len(message_bytes(samples)) - 1 <= budget:
            return value
    except Exception:
        reason = "serialization"
    omitted, failures = None, dict.fromkeys(("start", "poll", "finish"), 0)
    if isinstance(samples, dict):
        rows, previous = samples.get("samples"), samples.get("samples_omitted")
        if isinstance(rows, list) and type(previous) is int and previous >= 0:
            omitted = len(rows) + previous
        recorded = samples.get("lifecycle_failures", {})
        if isinstance(recorded, dict):
            failures.update({key: recorded[key] for key in failures
                             if type(recorded.get(key)) is int and recorded[key] >= 0})
    reduced = unavailable_socket_samples(value.get("native_start_observation_end"),
                                         value.get("native_end_observation_begin"), failures, reason, omitted)
    return {**value, "native_socket_samples": reduced}


class Mailbox:
    def __init__(self, path, uid):
        self.path, self.uid = Path(path), uid
        try:
            self.fd = os.open(self.path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        except OSError as error:
            raise Refusal("mailbox-unavailable") from error
        info = os.fstat(self.fd)
        if info.st_uid != uid or info.st_mode & 0o077:
            os.close(self.fd)
            raise Refusal("mailbox-owner-or-mode")
        self.identity = info.st_dev, info.st_ino

    def close(self):
        os.close(self.fd)

    def current(self):
        info = self.path.lstat()
        require((info.st_dev, info.st_ino) == self.identity and stat.S_ISDIR(info.st_mode)
                and info.st_uid == self.uid and not info.st_mode & 0o077, "mailbox-replaced")

    def read(self, name):
        require(name in MESSAGES, "invalid-message-name")
        self.current()
        try:
            fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=self.fd)
        except FileNotFoundError:
            return None
        try:
            info = os.fstat(fd)
            if info.st_nlink != 1:
                return None
            require(stat.S_ISREG(info.st_mode) and info.st_uid == self.uid
                    and not info.st_mode & 0o077 and 0 < info.st_size <= MAILBOX_BYTES, "invalid-message-file")
            with os.fdopen(fd, "rb", closefd=False) as stream:
                raw = stream.read(MAILBOX_BYTES + 1)
            require(len(raw) <= MAILBOX_BYTES, "oversized-message")
            return json.loads(raw)
        finally:
            os.close(fd)

    def write(self, name, value):
        require(name in MESSAGES, "invalid-message-name")
        self.current()
        raw = message_bytes(value)
        require(len(raw) <= MAILBOX_BYTES, "oversized-message")
        temporary = ".message-" + secrets.token_hex(16)
        fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=self.fd)
        try:
            if os.geteuid() == 0:
                os.fchown(fd, self.uid, -1)
            with os.fdopen(fd, "wb", closefd=False) as stream:
                stream.write(raw)
                stream.flush()
                os.fsync(fd)
            os.link(temporary, name, src_dir_fd=self.fd, dst_dir_fd=self.fd, follow_symlinks=False)
        finally:
            os.close(fd)
            os.unlink(temporary, dir_fd=self.fd)

    def wait(self, name, expected, deadline):
        while time.monotonic() < deadline and not STOPPED:
            document = self.read(name)
            if document is not None:
                check_binding(document, expected)
                return document
            time.sleep(0.05)
        raise Refusal("signal-deadline")


def topology(job, service, network, workspace):
    job_id, service_id = job.get("Id"), service.get("Id")
    require(all(isinstance(value, str) and HEX64.fullmatch(value) for value in (job_id, service_id))
            and job_id != service_id, "container-identity-ambiguous")
    for container in (job, service):
        require(container.get("State", {}).get("Running") is True
                and isinstance(container["State"].get("Pid"), int) and container["State"]["Pid"] > 1
                and container.get("Image") == IMAGE_CONFIG
                and container.get("Config", {}).get("Image") == IMAGE, "container-image-or-state")
        require(len(container.get("NetworkSettings", {}).get("Networks", {})) == 1, "multiple-networks")
    host, configuration = job["HostConfig"], job["Config"]
    require(configuration.get("User") == "1001" and host.get("IpcMode") == "host" and host.get("Init") is True
            and host.get("Privileged") is False and host.get("PidMode", "") == ""
            and configuration.get("Entrypoint") == ["tail"] and configuration.get("Cmd") == ["-f", "/dev/null"],
            "original-job-environment-changed")
    require(service["HostConfig"].get("Privileged") is True and service["HostConfig"].get("PidMode") == "host"
            and service["Config"].get("User", "") in ("", "0")
            and service["Config"].get("Entrypoint") == ["/usr/bin/python3"], "service-options-not-accepted")
    binds = [mount for mount in service.get("Mounts", []) if mount.get("Destination") == "/source"]
    require(len(binds) == 1 and binds[0].get("Source") == workspace and binds[0].get("RW") is False,
            "controller-source-bind-mismatch")
    require(Path(workspace).is_absolute() and ".." not in Path(workspace).parts, "invalid-host-workspace")
    mapped = []
    for mount in job.get("Mounts", []):
        source, destination = mount.get("Source", ""), mount.get("Destination", "")
        if source and (workspace == source or workspace.startswith(source.rstrip("/") + "/")):
            mapped.append((len(source), destination.rstrip("/") + workspace[len(source):]))
    require(mapped and max(mapped)[1] == configuration.get("WorkingDir"), "job-source-bind-mismatch")
    job_net = next(iter(job["NetworkSettings"]["Networks"].values()))
    service_net = next(iter(service["NetworkSettings"]["Networks"].values()))
    network_id = network.get("Id")
    require(isinstance(network_id, str) and HEX64.fullmatch(network_id)
            and network_id == job_net.get("NetworkID") == service_net.get("NetworkID")
            and set(network.get("Containers", {})) == {job_id, service_id}
            and network.get("Driver") == "bridge", "docker-network-identity-ambiguous")
    subnets = {4: [], 6: []}
    for row in network.get("IPAM", {}).get("Config", []):
        if row.get("Subnet"):
            subnet = ipaddress.ip_network(row["Subnet"], strict=True)
            require(subnet.prefixlen > 0, "unbounded-docker-network")
            subnets[subnet.version].append(str(subnet))
    addresses = {4: str(ipaddress.IPv4Address(job_net["IPAddress"])),
                 6: str(ipaddress.IPv6Address(job_net["GlobalIPv6Address"])) if job_net.get("GlobalIPv6Address") else None}
    require(len(subnets[4]) == 1 and ipaddress.ip_address(addresses[4]) in ipaddress.ip_network(subnets[4][0]),
            "job-ipv4-outside-network")
    require(not addresses[6] or any(ipaddress.ip_address(addresses[6]) in ipaddress.ip_network(prefix)
                                  for prefix in subnets[6]), "job-ipv6-outside-network")
    require(not subnets[6] or network.get("EnableIPv6") is True, "ipv6-network-contradiction")
    bridge = network.get("Options", {}).get("com.docker.network.bridge.name", "br-" + network_id[:12])
    require(INTERFACE.fullmatch(bridge), "invalid-bridge")
    return {"job_id": job_id, "service_id": service_id, "network_id": network_id,
            "job_pid": job["State"]["Pid"], "service_pid": service["State"]["Pid"],
            "job_addresses": addresses, "subnets": subnets, "bridge": bridge,
            "ipv6_enabled": network.get("EnableIPv6") is True, "host_workspace": workspace,
            "job_workdir": configuration["WorkingDir"]}


def rule_spec(scope, nonce):
    require(isinstance(nonce, str) and HEX64.fullmatch(nonce), "invalid-rule-identity")
    require(all(INTERFACE.fullmatch(scope[key]) for key in ("bridge", "veth")), "invalid-interface")
    result = {}
    for family in (4, 6):
        chain = "BCT" + str(family) + "_" + nonce[:20]
        jump = ["-i", scope["bridge"], "-m", "physdev", "--physdev-in", scope["veth"]]
        if family == 4:
            address = ipaddress.ip_address(scope["job_addresses"][4])
            require(address.version == 4, "invalid-job-source")
            jump += ["-s", str(address) + "/32"]
        jump += ["-m", "comment", "--comment", "bct:" + nonce[:24], "-j", chain]
        rules = []
        for value in scope["subnets"][family]:
            subnet = ipaddress.ip_network(value, strict=True)
            require(subnet.version == family and subnet.prefixlen > 0, "invalid-network-exception")
            address = scope["job_addresses"][family]
            require(address is None or ipaddress.ip_address(address) in subnet, "unrelated-network-exception")
            rules.append(["-d", str(subnet), "-j", "RETURN"])
        rules += [["-p", "tcp", "-j", "REJECT", "--reject-with", "tcp-reset"], ["-j", "DROP"]]
        result[family] = {"chain": chain, "jump": jump, "rules": rules}
    return result


def host(arguments, netpid=1, *, netfd=None):
    require(isinstance(netpid, int) and netpid > 0, "invalid-namespace-pid")
    require(netfd is None or type(netfd) is int and netfd >= 0, "invalid-namespace-fd")
    target = "/proc/" + str(netpid) + "/ns/net" if netfd is None else "/proc/self/fd/" + str(netfd)
    result = subprocess.run(["/usr/bin/nsenter", "--target", "1", "--mount", "--net=" + target,
                             "--", *arguments], stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=5, check=False,
                            pass_fds=() if netfd is None else (netfd,))
    require(result.returncode == 0 and len(result.stdout) <= 1048576, "host-tool-unavailable-" + Path(arguments[0]).name)
    return result.stdout.decode("utf-8", errors="strict")


def firewall(family, arguments, check=True):
    return host(["/usr/sbin/iptables" if family == 4 else "/usr/sbin/ip6tables", "-w", "2", "-t", "filter", *arguments])


class OwnedRules:
    def __init__(self, specifications, execute=firewall):
        self.specifications, self.execute = specifications, execute
        self.created, self.attached = set(), set()
        self.appended = {4: [], 6: []}
        self.ever_attached, self.attachment_pending = set(), set()
        self.mutation_attempted = False

    def same_chain(self, family, left, right):
        if self.specifications[family].get("hook") != "OUTPUT":
            return left == right
        def normalize(rows):
            result = []
            for row in rows:
                require(len(row) >= 2 and len(row) % 2 == 0, "invalid-owned-dns-rule")
                options = []
                for key, value in zip(row[2::2], row[3::2]):
                    if key == "--ctorigdst":
                        address = ipaddress.ip_network(value, strict=True)
                        require(address.prefixlen == address.max_prefixlen, "broadened-owned-dns-rule")
                        value = str(address.network_address)
                    options.append((key, value))
                result.append((row[:2], sorted(options)))
            return result
        return normalize(left) == normalize(right)

    def install(self):
        for family, specification in self.specifications.items():
            chain = specification["chain"]
            if specification.get("hook") == "OUTPUT":
                existing = [shlex.split(line) for line in self.execute(family, ["-S"]).splitlines() if line]
                require(["-N", chain] not in existing, "owned-dns-chain-collision")
            self.mutation_attempted = True
            try:
                self.execute(family, ["-N", chain])
            except Exception:
                if specification.get("hook") == "OUTPUT":
                    current = [shlex.split(line) for line in self.execute(family, ["-S"]).splitlines() if line]
                    if ["-N", chain] in current:
                        self.created.add(family)
                raise
            self.created.add(family)
            for rule in specification["rules"]:
                try:
                    self.execute(family, ["-A", chain, *rule])
                except Exception:
                    lines = [shlex.split(line) for line in self.execute(family, ["-S", chain]).splitlines() if line]
                    previous = [["-N", chain], *[["-A", chain, *value] for value in self.appended[family]]]
                    require(self.same_chain(family, lines, previous)
                            or self.same_chain(family, lines, [*previous, ["-A", chain, *rule]]), "owned-chain-changed")
                    if not self.same_chain(family, lines, previous):
                        self.appended[family].append(rule)
                    raise
                self.appended[family].append(rule)
            self.attachment_pending.add(family)
            self.execute(family, ["-I", specification.get("hook", "FORWARD"), "1", *specification["jump"]])
            self.attached.add(family)
            self.attachment_pending.remove(family)
            self.ever_attached.add(family)

    def verify(self, family):
        specification = self.specifications[family]
        chain = specification["chain"]
        lines = [shlex.split(line) for line in self.execute(family, ["-S", chain]).splitlines() if line]
        expected = [["-N", chain], *[["-A", chain, *rule] for rule in self.appended[family]]]
        require(self.same_chain(family, lines, expected), "owned-chain-changed")
        if family in self.attached:
            self.execute(family, ["-C", specification.get("hook", "FORWARD"), *specification["jump"]])

    def snapshot(self):
        self.reconcile()
        result = {}
        for family in sorted(self.created):
            self.verify(family)
            specification = self.specifications[family]
            lines = self.execute(family, ["-L", specification["chain"], "-n", "-v", "-x", "--line-numbers"]).splitlines()
            references = re.fullmatch(r"Chain " + re.escape(specification["chain"]) + r" \(([0-9]+) references\)", lines[0]) if lines else None
            require(references is not None and int(references[1]) == int(family in self.attached), "owned-chain-references-changed")
            counters = []
            for line in lines[1:]:
                fields = line.split()
                if fields and fields[0].isdigit():
                    require(len(fields) >= 4 and fields[1].isdigit() and fields[2].isdigit(), "invalid-owned-counter")
                    counters.append({"index": int(fields[0]), "packets": int(fields[1]), "bytes": int(fields[2]), "target": fields[3]})
            require([row["target"] for row in counters] == [rule[rule.index("-j") + 1] for rule in self.appended[family]], "owned-counter-shape")
            result[family] = {**specification, "references": int(references[1]), "counters": counters}
        return result

    def reconcile(self):
        for family in sorted(self.attachment_pending):
            specification = self.specifications[family]
            hook = specification.get("hook", "FORWARD")
            lines = [shlex.split(line) for line in self.execute(family, ["-S", hook]).splitlines() if line]
            matches = lines.count(["-A", hook, *specification["jump"]])
            require(matches in (0, 1), "owned-jump-ambiguous")
            if matches:
                self.attached.add(family)
                self.ever_attached.add(family)
        self.attachment_pending.clear()

    def remove(self):
        self.reconcile()
        for family in sorted(self.created):
            self.verify(family)
        self.snapshot()
        for family in sorted(self.created, reverse=True):
            specification = self.specifications[family]
            if family in self.attached:
                self.execute(family, ["-D", specification.get("hook", "FORWARD"), *specification["jump"]])
                self.attached.remove(family)
            self.execute(family, ["-F", specification["chain"]])
            self.appended[family] = []
            self.execute(family, ["-X", specification["chain"]])
            self.created.remove(family)


def process_stat_identity(pid, text):
    return {"pid": pid, "start_ticks": int(text[text.rindex(")") + 2:].split()[19])}


def process_identity(pid):
    return process_stat_identity(pid, Path("/proc/" + str(pid) + "/stat").read_text())


def namespace(pid, kind="net"):
    require(kind in ("pid", "net"), "invalid-namespace-kind")
    current = os.stat("/proc/" + str(pid) + "/ns/" + kind)
    return [current.st_dev, current.st_ino]


def has_pid1_ancestor(pid):
    seen = set()
    for _ in range(32):
        if pid == 1:
            return True
        if pid <= 1 or pid in seen:
            return False
        seen.add(pid)
        text = Path("/proc/" + str(pid) + "/stat").read_text()
        pid = int(text[text.rindex(")") + 2:].split()[1])
    return False


def runner_identity():
    result = {}
    for path in Path("/proc").iterdir():
        if not path.name.isdigit():
            continue
        try:
            name = (path / "comm").read_text().strip()
            if name in ("Runner.Worker", "Runner.Listener"):
                require(name not in result and namespace(int(path.name)) == namespace(1), "runner-identity-ambiguous")
                result[name] = {**process_identity(int(path.name)),
                                "pid_namespace": namespace(int(path.name), "pid"),
                                "pid1_ancestor": has_pid1_ancestor(int(path.name))}
        except (FileNotFoundError, ProcessLookupError):
            continue
    require(set(result) == {"Runner.Worker", "Runner.Listener"}, "runner-identity-unavailable")
    return result


def local_network():
    interfaces = [(index, name) for index, name in socket.if_nameindex() if name != "lo"]
    require(len(interfaces) == 1, "job-interface-ambiguous")
    index, name = interfaces[0]
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as connection:
        address = socket.inet_ntoa(fcntl.ioctl(connection.fileno(), 0x8915, struct.pack("256s", name.encode()))[20:24])
    ipv6 = [str(ipaddress.IPv6Address(int(fields[0], 16))) for line in Path("/proc/net/if_inet6").read_text().splitlines()
            if (fields := line.split()) and fields[-1] == name]
    return {"namespace": namespace("self"), "index": index, "iflink": int((Path("/sys/class/net") / name / "iflink").read_text()),
            "ipv4": address, "ipv6": ipv6}


def nameservers(text):
    result = []
    for line in text.splitlines():
        fields = line.split("#", 1)[0].split(";", 1)[0].split()
        if not fields or fields[0] != "nameserver":
            continue
        require(len(fields) == 2, "invalid-nameserver")
        try:
            address = ipaddress.ip_address(fields[1])
        except ValueError as error:
            raise Refusal("invalid-nameserver") from error
        require(not address.is_unspecified and not address.is_multicast and "%" not in str(address), "invalid-nameserver")
        if str(address) not in result:
            result.append(str(address))
    require(result, "missing-nameserver")
    return result


def dns_rule_spec(servers, nonce):
    require(isinstance(nonce, str) and HEX64.fullmatch(nonce), "invalid-rule-identity")
    require(servers, "missing-nameserver")
    addresses = nameservers("\n".join("nameserver " + address for address in servers))
    if "127.0.0.11" not in addresses:
        addresses.insert(0, "127.0.0.11")
    result = {}
    for address in addresses:
        family = ipaddress.ip_address(address).version
        if family not in result:
            chain = "BCD" + str(family) + "_" + nonce[:20]
            result[family] = {"chain": chain, "hook": "OUTPUT",
                              "jump": ["-m", "comment", "--comment", "bcd:" + nonce[:24], "-j", chain], "rules": []}
        for protocol in ("udp", "tcp"):
            # Docker DNAT changes the embedded resolver's port before filter/OUTPUT.
            result[family]["rules"].append([
                "-p", protocol, "-m", "conntrack", "--ctdir", "ORIGINAL", "--ctorigdst", address,
                "--ctorigdstport", "53", "-j", "REJECT", "--reject-with",
                "tcp-reset" if protocol == "tcp" else "icmp-port-unreachable" if family == 4 else "icmp6-port-unreachable"])
    return result


class JobNetwork:
    def __init__(self, pid, process, expected):
        self.pid, self.process, self.expected, self.fd = pid, process, expected, None
        try:
            self.fd = os.open("/proc/" + str(pid) + "/ns/net", os.O_RDONLY | os.O_CLOEXEC)
            self.verify()
        except BaseException:
            self.close()
            raise

    def verify(self):
        if self.fd is None:
            raise JobNetworkRefusal("job-netns-closed")
        current = os.fstat(self.fd)
        if not ([current.st_dev, current.st_ino] == self.expected == namespace(self.pid)
                and process_identity(self.pid) == self.process):
            raise JobNetworkRefusal("job-netns-or-incarnation-changed")

    def run(self, arguments):
        self.verify()
        result = host(arguments, netfd=self.fd)
        self.verify()
        return result

    def firewall(self, family, arguments, check=True):
        return self.run(["/usr/sbin/iptables" if family == 4 else "/usr/sbin/ip6tables",
                         "-w", "2", "-t", "filter", *arguments])

    def backend(self, family):
        executable = "/usr/sbin/iptables" if family == 4 else "/usr/sbin/ip6tables"
        version = self.run([executable, "--version"])
        match = re.fullmatch(re.escape(Path(executable).name) + r" v[0-9]+(?:\.[0-9]+)+ \((nf_tables|legacy)\)", version.strip())
        require(match is not None, "job-firewall-backend-unavailable")
        return match[1]

    def configuration(self):
        result = {}
        for family in (4, 6):
            lines = firewall_configuration(
                self.run(["/usr/sbin/iptables-save" if family == 4 else "/usr/sbin/ip6tables-save"]))
            result[family] = {"available": True, "configuration_sha256": probe.hashed(lines),
                              "structure": firewall_structure(lines)}
        return result

    def close(self):
        descriptor, self.fd = self.fd, None
        if descriptor is not None:
            os.close(descriptor)


def unavailable_socket_samples(started, ended, failures, reason, omitted=None):
    return {"status": "unavailable", "started": started, "ended": ended, "samples": [],
            "samples_omitted": omitted, "lifecycle_failures": dict(failures), "reason": reason}


class SocketSampleRefusal(Exception):
    pass


def nameserver_socket_rows(raw, family, servers):
    lines = raw.decode("ascii").splitlines()
    if (not lines or lines[0].split()[:4] not in (["sl", "local_address", "rem_address", "st"],
                                                ["sl", "local_address", "remote_address", "st"])
            or "inode" not in lines[0].split()):
        raise SocketSampleRefusal("invalid")
    if len(lines) - 1 > SOCKET_MAX_TABLE_ROWS:
        raise SocketSampleRefusal("bounds")
    result, zero = {}, 0
    for line in lines[1:]:
        fields = line.split()
        if (len(fields) < 10 or not fields[0].endswith(":") or not fields[0][:-1].isdigit()
                or not fields[9].isdigit() or re.fullmatch("[0-9A-Fa-f]{2}", fields[3]) is None):
            raise SocketSampleRefusal("invalid")
        endpoints = []
        for value in fields[1:3]:
            address, port = value.split(":")
            if not re.fullmatch("[0-9A-Fa-f]{" + str(8 if family == 4 else 32) + "}", address) or not re.fullmatch("[0-9A-Fa-f]{4}", port):
                raise SocketSampleRefusal("invalid")
            packed = bytes.fromhex(address)
            if sys.byteorder == "little":
                packed = b"".join(packed[index:index + 4][::-1] for index in range(0, len(packed), 4))
            decoded = ipaddress.ip_address(packed)
            if family == 6 and decoded.ipv4_mapped is not None:
                decoded = decoded.ipv4_mapped
            endpoints.append((str(decoded), int(port, 16)))
        if endpoints[1][0] not in servers or endpoints[1][1] != 53:
            continue
        inode = int(fields[9])
        if inode == 0:
            zero += 1
        elif inode in result and result[inode] != tuple(endpoints):
            raise SocketSampleRefusal("races")
        else:
            result[inode] = tuple(endpoints)
    return result, len(lines) - 1, zero


def socket_cgroups(raw):
    text = raw.decode("utf-8")
    groups = {}
    for line in text.splitlines():
        hierarchy, controllers, path = line.split(":", 2)
        key = hierarchy, tuple(sorted(controllers.split(",")))
        if not hierarchy.isascii() or not hierarchy.isdigit() or not path.startswith("/") or key in groups:
            raise SocketSampleRefusal("invalid")
        groups[key] = path.rstrip("/") or "/"
    if not groups:
        raise SocketSampleRefusal("scope")
    return probe.container_identity("", text), groups


class NameserverSocketSampler:
    def __init__(self, network, job_id, servers, *, proc=Path("/proc")):
        self.network, self.job_id, self.servers, self.proc = network, job_id, set(servers), Path(proc)
        self.scope = None
        self.started, self.ended, self.due = None, None, None
        self.samples, self.used_bytes, self.omitted, self.missed = [], 0, 0, 0
        self.storage_full = False

    def start(self, now):
        require(self.started is None, "socket-sampler-replayed")
        self.started, self.due = now, now

    def _guard(self, deadline):
        if STOPPED:
            raise SocketSampleRefusal("interrupted")
        if time.monotonic() >= deadline:
            raise SocketSampleRefusal("bounds")

    def _read(self, directory, name, limit, deadline):
        self._guard(deadline)
        descriptor = os.open(name, os.O_RDONLY | os.O_CLOEXEC | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)
        try:
            if not stat.S_ISREG(os.fstat(descriptor).st_mode):
                raise SocketSampleRefusal("invalid")
            with os.fdopen(descriptor, "rb", closefd=False) as stream:
                raw = stream.read(limit + 1)
            if len(raw) > limit:
                raise SocketSampleRefusal("bounds")
            return raw
        finally:
            os.close(descriptor)

    def _metadata(self, directory, pid, deadline):
        text = self._read(directory, "stat", 4096, deadline).decode("utf-8")
        identity = process_stat_identity(pid, text)
        if text.split(" ", 1)[0] != str(pid) or identity["start_ticks"] <= 0 or text[text.rindex(")") + 2:].split()[0] == "Z":
            raise SocketSampleRefusal("races")
        spaces = []
        for kind in ("net", "pid"):
            self._guard(deadline)
            current = os.stat("ns/" + kind, dir_fd=directory)
            spaces.append((current.st_dev, current.st_ino))
        container, groups = socket_cgroups(self._read(directory, "cgroup", 16384, deadline))
        return identity, tuple(spaces), container, groups

    def _anchor(self, directory, deadline):
        current = self._metadata(directory, self.network.pid, deadline)
        if (current[0] != self.network.process or current[1][0] != tuple(self.network.expected)
                or current[2] != self.job_id or not HEX64.fullmatch(self.job_id)):
            raise SocketSampleRefusal("scope")
        rooted = {key: path for key, path in current[3].items()
                  if probe.container_identity("", key[0] + ":" + ",".join(key[1]) + ":" + path) == self.job_id}
        if not rooted or self.scope is not None and (current[1], rooted) != self.scope:
            raise SocketSampleRefusal("scope")
        self.scope = current[1], rooted
        return current

    def _member(self, metadata):
        spaces, groups = self.scope
        if metadata[1][0] != spaces[0] or metadata[2] is not None and metadata[2] != self.job_id:
            return False
        if metadata[2] is None:
            raise SocketSampleRefusal("scope")
        return all(key in metadata[3] and (metadata[3][key] == path or metadata[3][key].startswith(path + "/"))
                   for key, path in groups.items())

    def _issue(self, row, error):
        if isinstance(error, SocketSampleRefusal):
            kind = error.args[0]
        elif isinstance(error, PermissionError):
            kind = "permission"
        elif isinstance(error, (FileNotFoundError, ProcessLookupError)):
            kind = "races"
        elif isinstance(error, (ValueError, UnicodeError, IndexError)):
            kind = "invalid"
        else:
            kind = "unavailable"
        row["issues"][kind] += 1

    def _tables(self, directory, row, deadline):
        result = {}
        for table, family in (("tcp", 4), ("udp", 4), ("tcp6", 6), ("udp6", 6)):
            try:
                raw = self._read(directory, "net/" + table, SOCKET_TABLE_BYTES, deadline)
                sockets, count, zero = nameserver_socket_rows(raw, family, self.servers)
                row["coverage"]["table_reads"] += 1
                row["coverage"]["table_rows"] += count
                row["coverage"]["zero_inode_rows"] += zero
                for inode, endpoints in sockets.items():
                    value = table, endpoints
                    if inode in result and result[inode] != value:
                        raise SocketSampleRefusal("races")
                    result[inode] = value
            except Exception as error:
                self._issue(row, error)
        return result

    def _holders(self, root, targets, row, deadline):
        pending = []
        with os.scandir(root) as entries:
            count = 0
            for entry in entries:
                self._guard(deadline)
                if not entry.name.isascii() or not entry.name.isdigit():
                    continue
                count += 1
                if count > SOCKET_MAX_PROCESSES:
                    raise SocketSampleRefusal("bounds")
                row["coverage"]["processes_scanned"] += 1
                directory = None
                try:
                    directory = os.open(entry.name, SOCKET_DIRECTORY_FLAGS, dir_fd=root)
                    before = self._metadata(directory, int(entry.name), deadline)
                    if not self._member(before):
                        row["coverage"]["processes_excluded"] += 1
                        continue
                    row["coverage"]["processes_scoped"] += 1
                    held = set()
                    descriptors = os.open("fd", SOCKET_DIRECTORY_FLAGS, dir_fd=directory)
                    try:
                        with os.scandir(descriptors) as links:
                            process_fds = 0
                            for link in links:
                                self._guard(deadline)
                                if process_fds >= SOCKET_MAX_PROCESS_FDS or row["coverage"]["fds_read"] >= SOCKET_MAX_FDS:
                                    raise SocketSampleRefusal("bounds")
                                process_fds += 1
                                row["coverage"]["fds_read"] += 1
                                try:
                                    target = os.readlink(link.name, dir_fd=descriptors)
                                    match = re.fullmatch(r"socket:\[([0-9]+)\]", target)
                                    if match is not None and int(match[1]) in targets:
                                        held.add(int(match[1]))
                                except OSError as error:
                                    self._issue(row, error)
                    finally:
                        os.close(descriptors)
                    if not held:
                        continue
                    try:
                        raw = self._read(directory, "comm", 16, deadline)
                        name = raw[:-1].decode("utf-8") if raw.endswith(b"\n") else ""
                        if not name or not name.isprintable():
                            raise SocketSampleRefusal("invalid")
                        if self._read(directory, "comm", 16, deadline) != raw or self._metadata(directory, int(entry.name), deadline) != before:
                            raise SocketSampleRefusal("races")
                    except Exception:
                        row["coverage"]["names_unavailable"] += 1
                        raise
                    if len(raw) == 16:
                        row["coverage"]["names_at_kernel_limit"] += 1
                    pending.append((name, held))
                except Exception as error:
                    self._issue(row, error)
                    if isinstance(error, SocketSampleRefusal) and error.args[0] in ("bounds", "interrupted"):
                        break
                finally:
                    if directory is not None:
                        os.close(directory)
        return pending

    def _sample(self):
        started = time.monotonic()
        deadline = started + SOCKET_SAMPLE_SECONDS
        row = {"started": started, "ended": None, "status": "unavailable", "scope_verified": False, "programs": [],
               "coverage": dict.fromkeys(("table_reads", "table_rows", "zero_inode_rows", "processes_scanned",
                                         "processes_excluded", "processes_scoped", "fds_read", "names_unavailable",
                                         "names_at_kernel_limit", "matching_sockets", "stable_sockets",
                                         "attributed_sockets", "unattributed_sockets", "programs_omitted"), 0),
               "issues": dict.fromkeys(("scope", "permission", "races", "invalid", "bounds", "interrupted", "unavailable"), 0)}
        root, directory = None, None
        try:
            self.network.verify()
            root = os.open(self.proc, SOCKET_DIRECTORY_FLAGS)
            directory = os.open(str(self.network.pid), SOCKET_DIRECTORY_FLAGS, dir_fd=root)
            anchor = self._anchor(directory, deadline)
            targets = self._tables(directory, row, deadline)
            row["coverage"]["matching_sockets"] = len(targets)
            pending = self._holders(root, targets, row, deadline) if targets else []
            final = self._tables(directory, row, deadline)
            stable = {inode for inode, value in targets.items() if final.get(inode) == value}
            row["coverage"]["stable_sockets"] = len(stable)
            if targets != final:
                row["issues"]["races"] += 1
            if self._anchor(directory, deadline) != anchor:
                raise SocketSampleRefusal("scope")
            self.network.verify()
            groups, attributed, omitted = {}, set(), set()
            for name, held in pending:
                held &= stable
                if not held:
                    continue
                attributed |= held
                if name not in groups and len(groups) >= SOCKET_MAX_PROGRAMS:
                    omitted.add(name)
                    continue
                group = groups.setdefault(name, [0, set()])
                group[0] += 1
                group[1] |= held
            row["programs"] = [{"program": name, "processes": count, "sockets": len(held)}
                               for name, (count, held) in sorted(groups.items())]
            row["coverage"]["programs_omitted"] = len(omitted)
            row["scope_verified"] = True
            row["coverage"]["attributed_sockets"] = len(attributed)
            row["coverage"]["unattributed_sockets"] = len(stable - attributed)
            partial = (any(row["issues"].values()) or row["coverage"]["table_reads"] != 8
                       or any(row["coverage"][key] for key in ("zero_inode_rows", "names_at_kernel_limit",
                                                             "unattributed_sockets", "programs_omitted")))
            row["status"] = "partial" if partial else "available"
        except Exception as error:
            self._issue(row, error)
        finally:
            if directory is not None:
                os.close(directory)
            if root is not None:
                os.close(root)
            row["ended"] = time.monotonic()
        return row

    def poll(self):
        now = time.monotonic()
        if self.started is None or self.ended is not None or now < self.due or STOPPED:
            return
        self.missed += max(0, int((now - self.due) // SOCKET_SAMPLE_PERIOD))
        self.due = now + SOCKET_SAMPLE_PERIOD
        if self.storage_full or len(self.samples) >= SOCKET_MAX_SAMPLES:
            self.omitted += 1
            return
        row = self._sample()
        size = len(message_bytes(row))
        if self.used_bytes + size > SOCKET_REPORT_BYTES:
            self.storage_full = True
            self.omitted += 1
            return
        self.used_bytes += size
        self.samples.append(row)

    def finish(self, now):
        self.ended = now
        first_gap = self.samples[0]["started"] - self.started if self.samples else None
        last_gap = now - self.samples[-1]["ended"] if self.samples else None
        status = "not-started" if self.started is None else "unavailable"
        if any(row["scope_verified"] and row["coverage"]["table_reads"] for row in self.samples):
            status = "partial" if (self.omitted or self.missed or first_gap >= SOCKET_SAMPLE_PERIOD
                                    or last_gap >= SOCKET_SAMPLE_PERIOD
                                    or any(row["status"] != "available" for row in self.samples)) else "available"
        return {"status": status, "program_name_source": "proc-comm", "period_seconds": SOCKET_SAMPLE_PERIOD,
                "started": self.started, "ended": now, "samples_omitted": self.omitted, "missed_intervals": self.missed,
                "first_sample_delay_seconds": first_gap, "last_sample_to_finish_seconds": last_gap,
                "maximum_start_gap_seconds": max((right["started"] - left["started"] for left, right in
                                                  zip(self.samples, self.samples[1:])), default=None),
                "limitations": ["connected-socket-snapshots-not-packets", "short-lived-and-unconnected-udp-may-be-missed",
                                "proc-comm-may-be-kernel-truncated", "process-fd-and-table-reads-are-not-atomic"],
                "samples": self.samples}


def firewall_configuration(text):
    lines = []
    for line in text.splitlines():
        if line.startswith("#"):
            continue
        if line.startswith(":"):
            line = re.sub(r" \[[0-9]+:[0-9]+\]$", " [0:0]", line)
        lines.append(line)
    return lines


FIREWALL_TABLES = frozenset(("filter", "nat", "mangle", "raw", "security"))
FIREWALL_CHAINS = frozenset(("PREROUTING", "INPUT", "FORWARD", "OUTPUT", "POSTROUTING"))
FIREWALL_POLICIES = frozenset(("ACCEPT", "DROP", "-"))
MAX_FIREWALL_TABLES = 16
MAX_FIREWALL_CHAINS = 64


def firewall_structure(lines):
    tables, current, unparsed_lines, without_filter = {}, None, 0, []
    for line in lines:
        if line.startswith("*"):
            name = line[1:].strip()
            known = name in FIREWALL_TABLES
            key = name if known else "other:" + probe.hashed(name)
            if current is not None or key in tables or line != "*" + name:
                unparsed_lines += 1
            current = tables.setdefault(key, {"table": name if known else None, "table_sha256": probe.hashed(name),
                                              "chains": {}, "commit_count": 0, "unparsed_lines": 0})
            if name != "filter":
                without_filter.append(line)
            continue
        if current is None or current["table"] != "filter":
            without_filter.append(line)
        if not line:
            continue
        if current is None:
            unparsed_lines += 1
            continue
        if line == "COMMIT":
            current["commit_count"] += 1
            current = None
            continue
        if line.startswith(":"):
            declaration = re.fullmatch(r":(\S+) (\S+) \[[0-9]+:[0-9]+\]", line)
            if declaration is not None:
                chain_name, policy = declaration.groups()
                is_builtin = chain_name in FIREWALL_CHAINS and policy != "-"
                chain_key = "builtin:" + chain_name if is_builtin else "user:" + probe.hashed(chain_name)
                if chain_key in current["chains"] or policy not in FIREWALL_POLICIES or not is_builtin and policy != "-":
                    current["unparsed_lines"] += 1
                entry = current["chains"].setdefault(chain_key, {
                    "kind": "builtin" if is_builtin else "user",
                    "name": chain_name if is_builtin else None,
                    "name_sha256": probe.hashed(chain_name),
                    "policy": None, "policy_sha256": None, "rules": []})
                entry["policy"] = policy if policy in FIREWALL_POLICIES else None
                entry["policy_sha256"] = probe.hashed(policy)
            else:
                current["unparsed_lines"] += 1
            continue
        if line.startswith("-A "):
            parts = line.split(None, 2)
            if len(parts) >= 2:
                chain_name = parts[1]
                builtin_key = "builtin:" + chain_name
                user_key = "user:" + probe.hashed(chain_name)
                if builtin_key not in current["chains"] and user_key not in current["chains"]:
                    current["unparsed_lines"] += 1
                if builtin_key in current["chains"]:
                    chain_key, is_builtin = builtin_key, True
                elif user_key in current["chains"]:
                    chain_key, is_builtin = user_key, False
                elif chain_name in FIREWALL_CHAINS:
                    chain_key, is_builtin = builtin_key, True
                else:
                    chain_key, is_builtin = user_key, False
                entry = current["chains"].setdefault(chain_key, {
                    "kind": "builtin" if is_builtin else "user",
                    "name": chain_name if is_builtin else None,
                    "name_sha256": probe.hashed(chain_name),
                    "policy": None, "policy_sha256": None, "rules": []})
                entry["rules"].append(line)
            else:
                current["unparsed_lines"] += 1
            continue
        current["unparsed_lines"] += 1
    if current is not None:
        unparsed_lines += 1
    projected = {}
    for key in sorted(tables)[:MAX_FIREWALL_TABLES]:
        table = tables[key]
        chains = {}
        for chain_key in sorted(table["chains"])[:MAX_FIREWALL_CHAINS]:
            row = table["chains"][chain_key]
            chains[chain_key] = {
                "kind": row["kind"], "name": row["name"], "name_sha256": row["name_sha256"],
                "policy": row["policy"], "policy_sha256": row["policy_sha256"],
                "rule_count": len(row["rules"]), "rules_sha256": probe.hashed(row["rules"])}
        projected[key] = {
            "table": table["table"], "table_sha256": table["table_sha256"],
            "commit_count": table["commit_count"], "unparsed_lines": table["unparsed_lines"],
            "chain_count": len(table["chains"]), "chains_truncated": len(table["chains"]) > MAX_FIREWALL_CHAINS,
            "chains": chains}
    complete = (unparsed_lines == 0 and len(tables) <= MAX_FIREWALL_TABLES
                and all(table["table"] in FIREWALL_TABLES and table["commit_count"] == 1
                        and table["unparsed_lines"] == 0 and not table["chains_truncated"]
                        for table in projected.values()))
    return {"table_count": len(tables), "tables_truncated": len(tables) > MAX_FIREWALL_TABLES,
            "unparsed_lines": unparsed_lines, "tables": projected, "complete": complete,
            "configuration_without_filter_sha256": probe.hashed(without_filter)}


def firewall_diff(before, after):
    result = {}
    for family in (4, 6):
        left = before.get(family, before.get(str(family))) if isinstance(before, dict) else None
        right = after.get(family, after.get(str(family))) if isinstance(after, dict) else None
        if (not isinstance(left, dict) or not isinstance(right, dict)
                or left.get("available") is not True or right.get("available") is not True
                or not isinstance(left.get("structure"), dict) or not isinstance(right.get("structure"), dict)
                or left["structure"].get("complete") is not True or right["structure"].get("complete") is not True):
            result[family] = {"available": False}
            continue
        left_structure, right_structure = left["structure"], right["structure"]
        left_tables, right_tables = left_structure["tables"], right_structure["tables"]
        tables_before, tables_after = sorted(left_tables), sorted(right_tables)
        added_tables = sorted(set(tables_after) - set(tables_before))
        removed_tables = sorted(set(tables_before) - set(tables_after))
        tables = {}
        any_policy_changed = False
        any_rules_changed = False
        any_user_chain_added_or_removed = False
        has_added_chain = False
        all_added_empty_builtin_accept = True
        any_removed_or_changed_chain = False
        any_commit_or_unparsed_changed = (
            left_structure["unparsed_lines"] != 0 or right_structure["unparsed_lines"] != 0
            or left_structure["tables_truncated"] or right_structure["tables_truncated"])
        for tkey in sorted(set(tables_before) | set(tables_after)):
            lt, rt = left_tables.get(tkey), right_tables.get(tkey)
            if lt is not None and (lt["unparsed_lines"] != 0 or lt["chains_truncated"]):
                any_commit_or_unparsed_changed = True
            if rt is not None and (rt["unparsed_lines"] != 0 or rt["chains_truncated"]):
                any_commit_or_unparsed_changed = True
            if lt is not None and rt is not None and lt["commit_count"] != rt["commit_count"]:
                any_commit_or_unparsed_changed = True
            if lt is None and rt is not None and rt["commit_count"] != 1:
                any_commit_or_unparsed_changed = True
            l_chains = lt["chains"] if lt is not None else {}
            r_chains = rt["chains"] if rt is not None else {}
            added_chains = sorted(set(r_chains) - set(l_chains))
            removed_chains = sorted(set(l_chains) - set(r_chains))
            changed_chains = []
            chains = {}
            for ckey in sorted(set(l_chains) | set(r_chains)):
                lc, rc = l_chains.get(ckey), r_chains.get(ckey)
                if lc is None:
                    status = "added"
                    policy_changed = False
                    rules_changed = rc["rule_count"] > 0
                    has_added_chain = True
                    if rc["kind"] == "user":
                        any_user_chain_added_or_removed = True
                    if not (rc["kind"] == "builtin" and rc["policy"] == "ACCEPT" and rc["rule_count"] == 0):
                        all_added_empty_builtin_accept = False
                elif rc is None:
                    status = "removed"
                    policy_changed = False
                    rules_changed = lc["rule_count"] > 0
                    any_removed_or_changed_chain = True
                    if lc["kind"] == "user":
                        any_user_chain_added_or_removed = True
                elif lc == rc:
                    status = "unchanged"
                    policy_changed = False
                    rules_changed = False
                else:
                    status = "changed"
                    policy_changed = lc["policy_sha256"] != rc["policy_sha256"]
                    rules_changed = lc["rules_sha256"] != rc["rules_sha256"] or lc["rule_count"] != rc["rule_count"]
                    changed_chains.append(ckey)
                    any_removed_or_changed_chain = True
                if policy_changed:
                    any_policy_changed = True
                if rules_changed:
                    any_rules_changed = True
                active = rc if rc is not None else lc
                chains[ckey] = {
                    "status": status, "kind": active["kind"], "name": active["name"],
                    "name_sha256": active["name_sha256"],
                    "before_policy": lc["policy"] if lc is not None else None,
                    "after_policy": rc["policy"] if rc is not None else None,
                    "before_policy_sha256": lc["policy_sha256"] if lc is not None else None,
                    "after_policy_sha256": rc["policy_sha256"] if rc is not None else None,
                    "before_rule_count": lc["rule_count"] if lc is not None else 0,
                    "after_rule_count": rc["rule_count"] if rc is not None else 0,
                    "rule_count_delta": (rc["rule_count"] if rc is not None else 0) - (lc["rule_count"] if lc is not None else 0),
                    "before_rules_sha256": lc["rules_sha256"] if lc is not None else None,
                    "after_rules_sha256": rc["rules_sha256"] if rc is not None else None,
                    "policy_changed": policy_changed, "rules_changed": rules_changed}
            source = rt if rt is not None else lt
            tables[tkey] = {
                "status": "added" if lt is None else "removed" if rt is None else "unchanged" if lt == rt else "changed",
                "table": source["table"], "table_sha256": source["table_sha256"],
                "before_rule_count": sum(row["rule_count"] for row in l_chains.values()),
                "after_rule_count": sum(row["rule_count"] for row in r_chains.values()),
                "added_chains": added_chains, "removed_chains": removed_chains,
                "changed_chains": changed_chains, "chains": chains}
        only_empty = bool(
            added_tables == ["filter"] and not removed_tables and not any_removed_or_changed_chain
            and not any_commit_or_unparsed_changed and has_added_chain and all_added_empty_builtin_accept
            and set(right_tables["filter"]["chains"]) == {"builtin:INPUT", "builtin:FORWARD", "builtin:OUTPUT"}
            and right_structure["configuration_without_filter_sha256"] == left.get("configuration_sha256"))
        result[family] = {
            "available": True,
            "configuration_equal": left.get("configuration_sha256") == right.get("configuration_sha256"),
            "structure_equal": left_structure == right_structure,
            "tables_before": tables_before, "tables_after": tables_after,
            "added_tables": added_tables, "removed_tables": removed_tables,
            "any_policy_changed": any_policy_changed, "any_rules_changed": any_rules_changed,
            "any_user_chain_added_or_removed": any_user_chain_added_or_removed,
            "only_empty_builtin_accept_added": only_empty,
            "tables": tables}
    return result


def reject_counters(snapshot, *, dns=False):
    if not isinstance(snapshot, dict) or not snapshot or any(key not in (4, 6, "4", "6") for key in snapshot):
        return None
    families = {str(key): value for key, value in snapshot.items()}
    if len(families) != len(snapshot):
        return None
    identities, values = [], []
    for family, row in sorted(families.items()):
        if not isinstance(row, dict) or type(row.get("references")) is not int or row["references"] != 1:
            return None
        hashes = {key: row.get(key) for key in ("chain_sha256", "jump_sha256", "rules_sha256")}
        if any(not isinstance(value, str) or not HEX64.fullmatch(value) for value in hashes.values()):
            return None
        counters = row.get("counters")
        if not isinstance(counters, list) or not counters:
            return None
        identities.append((family, hashes, len(counters)))
        rejected = 0
        for index, counter in enumerate(counters, 1):
            if (not isinstance(counter, dict) or type(counter.get("index")) is not int or counter["index"] != index
                    or counter.get("target_sha256") not in tuple(probe.hashed(target) for target in ("REJECT", "RETURN", "DROP"))
                    or any(type(counter.get(key)) is not int or counter[key] < 0 for key in ("packets", "bytes"))):
                return None
            if counter["target_sha256"] != probe.hashed("REJECT"):
                if dns:
                    return None
                continue
            rejected += 1
            values.append(({"family": int(family), **hashes, "index": index,
                            "target_sha256": counter["target_sha256"]}, counter["packets"], counter["bytes"]))
        if not rejected:
            return None
    return identities, values


def reject_counter_window(before, after, *, dns=False):
    result = {"available": False, "packets_delta": None, "bytes_delta": None,
              "monotonic": False, "incremented": False, "unchanged": False, "rules": []}
    left, right = reject_counters(before, dns=dns), reject_counters(after, dns=dns)
    if left is None or right is None or left[0] != right[0] or [row[0] for row in left[1]] != [row[0] for row in right[1]]:
        return result
    rows = [{**a[0], "start": {"packets": a[1], "bytes": a[2]}, "end": {"packets": b[1], "bytes": b[2]},
             "packets_delta": b[1] - a[1], "bytes_delta": b[2] - a[2],
             "monotonic": b[1] >= a[1] and b[2] >= a[2]} for a, b in zip(left[1], right[1])]
    packets, octets = sum(row["packets_delta"] for row in rows), sum(row["bytes_delta"] for row in rows)
    monotonic = all(row["monotonic"] for row in rows)
    result.update(available=True, packets_delta=packets, bytes_delta=octets, monotonic=monotonic,
                  incremented=monotonic and packets > 0 and octets > 0,
                  unchanged=monotonic and packets == 0 and octets == 0, rules=rows)
    return result


def dns_counter_window(before, after):
    return reject_counter_window(before, after, dns=True)


def native_counter_windows(start, end):
    result = {}
    for kind in ("ip", "dns"):
        before, after = start.get(kind), end.get(kind)
        if kind == "ip" and (not isinstance(before, dict) or set(map(str, before)) != {"4", "6"}
                             or not isinstance(after, dict) or set(map(str, after)) != {"4", "6"}):
            before = None
        result[kind] = reject_counter_window(before, after, dns=kind == "dns")
    result["available"] = all(row["available"] and row["monotonic"] for row in result.values())
    return result


def native_budget(deadline, *, now=None):
    require(type(deadline) in (int, float) and math.isfinite(deadline), "invalid-service-deadline")
    now = time.monotonic() if now is None else now
    remaining = deadline - now
    required = NATIVE_SECONDS + HANDOFF_SECONDS + FINISH_SECONDS + CLEANUP_SECONDS
    require(remaining >= required and not STOPPED, "insufficient-native-time")
    return {"service_deadline": deadline, "remaining_seconds": remaining, "native_seconds": NATIVE_SECONDS,
            "handoff_seconds": HANDOFF_SECONDS, "finish_seconds": FINISH_SECONDS, "cleanup_seconds": CLEANUP_SECONDS}


def dns_counter_proof(before, during, after):
    window, post = dns_counter_window(before, during), dns_counter_window(during, after)
    return {"lookup_window": window, "post_lookup": post, "counted": window["incremented"] and post["monotonic"]}


def lookup_transition(before, during, after):
    def success(row):
        return (isinstance(row, dict) and row.get("outcome") == "success" and row.get("child_reaped") is True
                and row.get("exception") is None and row.get("errno") == 0
                and type(row.get("result_count")) is int and row["result_count"] > 0)
    return bool(success(before) and success(after) and isinstance(during, dict)
                and all(row.get("name_sha256") == probe.hashed(OUTSIDE_NAME) for row in (before, during, after))
                and during.get("outcome") == "failure" and during.get("child_reaped") is True
                and during.get("exception") == "gaierror"
                and during.get("errno") in (socket.EAI_AGAIN, socket.EAI_NONAME, socket.EAI_FAIL))


def hosts_configuration(hosts, policy, hostname):
    require(isinstance(hostname, str) and hostname and hostname.lower() not in ("localhost", OUTSIDE_NAME), "invalid-job-hostname")
    selections = [line.split("#", 1)[0].split(":", 1)[1].split() for line in policy.splitlines()
                  if line.split("#", 1)[0].split(":", 1)[0].strip() == "hosts" and ":" in line]
    require(len(selections) == 1 and selections[0] and selections[0][0] == "files"
            and (len(selections[0]) == 1 or not selections[0][1].startswith("[")), "hosts-files-precedence-unproven")
    expected = {"localhost": [], "hostname": []}
    for line in hosts.splitlines():
        fields = line.split("#", 1)[0].split()
        if len(fields) < 2:
            continue
        aliases = [value.lower().rstrip(".") for value in fields[1:]]
        require(OUTSIDE_NAME not in aliases, "outside-name-in-hosts")
        for label, name in (("localhost", "localhost"), ("hostname", hostname.lower().rstrip("."))):
            if name in aliases:
                address = str(ipaddress.ip_address(fields[0]))
                if address not in expected[label]:
                    expected[label].append(address)
    require(all(expected.values()), "missing-local-hosts-entry")
    return expected, {"files_first": True, "hosts_selection_sha256": probe.hashed(selections[0]),
                      "selected_entries_sha256": probe.hashed(expected), "hostname_sha256": probe.hashed(hostname)}


def hosts_resolution(hosts, policy, hostname, *, resolve=socket.getaddrinfo):
    expected, evidence = hosts_configuration(hosts, policy, hostname)
    names = {}
    for label, name in (("localhost", "localhost"), ("hostname", hostname)):
        names[label] = {"hosts_addresses_sha256": probe.hashed(expected[label]),
                        "lookup": outside_name_lookup(name=name, expected_addresses=expected[label], resolve=resolve)}
    return {**evidence, "names": names,
            "proven": all(row["lookup"]["outcome"] == "success" and row["lookup"]["child_reaped"]
                          and row["lookup"].get("addresses_match_hosts") is True for row in names.values())}


def outside_name_lookup(*, name=OUTSIDE_NAME, expected_addresses=None, resolve=socket.getaddrinfo, seconds=2):
    result = {"name_sha256": probe.hashed(name), "outcome": "failure", "exception": None,
              "errno": None, "result_count": None, "answers_sha256": None, "child_reaped": False}
    read_fd, write_fd, pid = None, None, None
    reaped = False
    deadline = time.monotonic() + seconds
    try:
        read_fd, write_fd = os.pipe()
        pid = os.fork()
        if pid == 0:
            exit_code = 1
            try:
                os.close(read_fd)
                try:
                    answers = resolve(name, 443, type=socket.SOCK_STREAM)
                    payload = {"outcome": "success" if answers else "failure", "exception": None, "errno": 0,
                               "result_count": len(answers), "answers_sha256": probe.hashed(answers)}
                    if expected_addresses is not None:
                        addresses = {str(ipaddress.ip_address(answer[4][0])) for answer in answers}
                        payload["addresses_match_hosts"] = bool(addresses and addresses <= set(expected_addresses))
                except Exception as error:
                    payload = {"outcome": "failure", "exception": type(error).__name__,
                               "errno": getattr(error, "errno", None)}
                raw = json.dumps(payload).encode()
                require(len(raw) <= 4096 and os.write(write_fd, raw) == len(raw), "lookup-observation-unavailable")
                os.close(write_fd)
                exit_code = 0
            finally:
                os._exit(exit_code)
        os.close(write_fd)
        write_fd = None
        ready, _, _ = select.select([read_fd], [], [], max(0, deadline - time.monotonic()))
        if ready:
            raw = os.read(read_fd, 4097)
            while time.monotonic() < deadline:
                waited, status = os.waitpid(pid, os.WNOHANG)
                if waited == pid:
                    reaped = True
                    break
                time.sleep(min(0.01, max(0, deadline - time.monotonic())))
            if reaped:
                if not os.WIFEXITED(status) or os.WEXITSTATUS(status) != 0 or not raw or len(raw) > 4096:
                    raise ChildProcessError("lookup child result unavailable")
                result.update(json.loads(raw))
        if not reaped:
            result.update(outcome="timeout", exception="TimeoutError", errno=errno.ETIMEDOUT)
    except Exception as error:
        result.update(outcome="failure", exception=type(error).__name__, errno=getattr(error, "errno", None))
    finally:
        try:
            if pid is not None and pid > 0 and not reaped:
                try:
                    os.kill(pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                os.waitpid(pid, 0)
                reaped = True
        finally:
            try:
                if read_fd is not None:
                    os.close(read_fd)
            finally:
                if write_fd is not None:
                    os.close(write_fd)
    result["child_reaped"] = reaped
    return result


def canaries(phase):
    return {family: {**probe.tcp(family), "phase": phase} for family in (4, 6)}


def loopback():
    result = {}
    for family, address in ((4, "127.0.0.1"), (6, "::1")):
        with socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6, socket.SOCK_STREAM) as listener:
            listener.settimeout(2)
            listener.bind((address, 0))
            listener.listen(1)
            with socket.create_connection((address, listener.getsockname()[1]), timeout=2):
                accepted, _ = listener.accept()
                accepted.close()
        result[family] = {"outcome": "connected", "address_sha256": probe.hashed(address)}
    return result


def canary_verdict(before, during, after):
    outcomes = lambda family: [value.get(family, value.get(str(family), {})).get("outcome") for value in (before, during, after)]
    return {"ipv4_transition": outcomes(4) == ["connected", "refused", "connected"],
            "ipv6_blocking_observed": outcomes(6) == ["connected", "refused", "connected"]}


def admitted(plan_path):
    root = Path(__file__).resolve().parents[2]
    head = subprocess.run(["git", "-C", str(root), "rev-parse", "--verify", "HEAD^{commit}"],
                          capture_output=True, text=True, timeout=5, check=True).stdout.strip()
    plan = json.loads(plan_path.read_bytes())
    probe.admission(plan, os.environ, head, os.geteuid())
    binding = environment_binding(os.environ, source_hashes())
    return root, plan, binding


def channel_name(binding):
    return ".browser-controller-tiny-" + binding["run_id"] + "-" + binding["run_attempt"]


def request_stop(box, binding):
    existing = box.read("stop.json")
    if existing is None:
        try:
            box.write("stop.json", binding)
        except FileExistsError:
            check_binding(box.read("stop.json"), binding)
    else:
        check_binding(existing, binding)


def write_report(path, report):
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_name(path.name + ".new")
    with temporary.open("x") as output:
        json.dump(report, output, sort_keys=True)
        output.write("\n")
    temporary.replace(path)


def begin(plan_path, output):
    root, plan, binding = admitted(plan_path)
    job_id = probe.container_identity(Path("/proc/self/mountinfo").read_text(), Path("/proc/self/cgroup").read_text())
    require(job_id is not None and job_id == os.environ.get("TINY_JOB_CONTAINER_ID"), "job-container-identity-mismatch")
    binding = {**binding, "nonce": secrets.token_hex(32)}
    path = root / channel_name(binding)
    path.mkdir(mode=0o700)
    box = Mailbox(path, 1001)
    report = {"schema": 2, "kind": "browser-controller-tiny", **binding, "native_invoked": None,
              "native_outcome": "unavailable", "native_step_admitted": False, "begin_complete": False,
              "confinement_proven": False, "dns_confinement_proven": False,
              "ipv6_limitation": "An unrouted IPv6 canary does not prove IPv6 blocking.",
              "job_container_sha256": probe.hashed(job_id), "later_step": False, "complete": False,
              "rules_installed": None, "cleanup_complete": False, "runner_unchanged": False}
    try:
        report["loopback_before"] = loopback()
        before = canaries("before")
        report["before"] = before
        require(before[4]["outcome"] == "connected", "ipv4-before-not-connected")
        report["outside_name_lookup_before"] = outside_name_lookup()
        initial_lookup = report["outside_name_lookup_before"]
        require(initial_lookup["outcome"] == "success" and initial_lookup["child_reaped"], "outside-name-before-not-resolved")
        resolver = nameservers(Path("/etc/resolv.conf").read_text())
        hosts_configuration(Path("/etc/hosts").read_text(), Path("/etc/nsswitch.conf").read_text(), socket.gethostname())
        box.write("begin.json", {**binding, "plan": plan, "job_id": job_id, "local": local_network(),
                                 "nameservers_sha256": probe.hashed(resolver)})
        active = box.wait("active.json", binding, time.monotonic() + 30)
        report["controller_active"] = active
        report["rules_installed"] = active.get("rules_installed")
        require(active.get("active") is True, "controller-not-active")
        report["loopback_during"] = loopback()
        during = canaries("during")
        report["during"] = during
        box.write("sample.json", binding)
        report["controller_sample"] = box.wait("sampled.json", binding, time.monotonic() + 8)
        report["ipv4_rule_counter"] = ipv4_counter_proof(
            active.get("rules"), report["controller_sample"].get("rules"), None)
        require(during[4]["outcome"] == "refused" and report["ipv4_rule_counter"]["probe_window"]["incremented"],
                "ipv4-canary-not-refused-and-counted")
        report["hosts_during"] = hosts_resolution(
            Path("/etc/hosts").read_text(), Path("/etc/nsswitch.conf").read_text(), socket.gethostname())
        box.write("hosts.json", binding)
        report["controller_hosts_sample"] = box.wait("hosts-sampled.json", binding, time.monotonic() + 8)
        report["hosts_dns_window"] = dns_counter_window(
            report["controller_sample"].get("dns_rules"), report["controller_hosts_sample"].get("dns_rules"))
        require(report["hosts_during"]["proven"] and report["hosts_dns_window"]["unchanged"], "hosts-provenance-unproven")
        # DNS can use TCP; its packets must not prove the IP canary's refusal.
        report["outside_name_lookup"] = outside_name_lookup()
        box.write("dns.json", binding)
        report["controller_dns_sample"] = box.wait("dns-sampled.json", binding, time.monotonic() + 8)
        report["dns_rule_counter"] = dns_counter_proof(
            report["controller_hosts_sample"].get("dns_rules"), report["controller_dns_sample"].get("dns_rules"), None)
        require(report["outside_name_lookup"]["outcome"] == "failure"
                and report["outside_name_lookup"]["exception"] == "gaierror"
                and report["outside_name_lookup"]["errno"] in (socket.EAI_AGAIN, socket.EAI_NONAME, socket.EAI_FAIL)
                and report["outside_name_lookup"]["child_reaped"]
                and report["dns_rule_counter"]["lookup_window"]["incremented"], "outside-name-not-refused-and-counted")
        box.write("native-start.json", binding)
        report["controller_native_ready"] = box.wait(
            "native-ready.json", binding, time.monotonic() + OBSERVATION_SECONDS)
        ready = report["controller_native_ready"]
        native_budget(ready.get("budget", {}).get("service_deadline"))
        require(native_counter_windows(ready.get("native_start", {}), ready.get("native_start", {}))["available"],
                "native-start-counters-unavailable")
        report["begin_complete"] = True
    except Exception as error:
        report["begin_failure"] = Diagnostics().describe(error)
        raise
    finally:
        try:
            if not report["begin_complete"] and box.read("begin.json") is not None:
                request_stop(box, binding)
                collect_done(box, binding, report)
        finally:
            box.close()
            write_report(output, report)


def collect_done(box, binding, report):
    done = box.wait("done.json", binding, time.monotonic() + FINISH_SECONDS + CLEANUP_SECONDS)
    report["controller_done"] = done
    report.update({key: done.get(key) for key in ("rules_installed", "cleanup_complete", "runner_unchanged")})
    report["cleanup_status"] = "success" if done.get("cleanup_complete") is True else "failure"
    report["socket_sampler_status"] = done.get("native_socket_samples", {}).get("status", "unavailable")
    report["native_window"] = native_counter_windows(done.get("native_start", {}), done.get("native_end", {}))
    expected_start = report.get("controller_native_ready", {}).get("native_start")
    report["native_start_matches"] = expected_start is not None and expected_start == done.get("native_start")
    report["controller_status"] = "failure"
    require(done.get("cleanup_complete") is True, "controller-restoration-incomplete")
    after = canaries("after")
    report["after"] = after
    report["loopback_after"] = loopback()
    report["outside_name_lookup_after"] = outside_name_lookup()
    if "before" in report and "during" in report:
        report.update(canary_verdict(report["before"], report["during"], after))
    report["ipv4_rule_counter"] = ipv4_counter_proof(
        report.get("controller_active", {}).get("rules"),
        report.get("controller_sample", {}).get("rules"), done.get("final_rules"))
    report["ipv4_reject_counter_observed"] = report["ipv4_rule_counter"]["counted"]
    report["dns_rule_counter"] = dns_counter_proof(
        report.get("controller_hosts_sample", {}).get("dns_rules"),
        report.get("controller_dns_sample", {}).get("dns_rules"), done.get("final_dns_rules"))
    report["outside_name_transition"] = lookup_transition(
        report.get("outside_name_lookup_before"), report.get("outside_name_lookup"), report["outside_name_lookup_after"])
    report["dns_confinement_proven"] = bool(
        report["outside_name_transition"] and report["dns_rule_counter"]["counted"]
        and report.get("hosts_during", {}).get("proven") and report.get("hosts_dns_window", {}).get("unchanged")
        and done.get("job_firewall_restoration_verified") is True
        and done.get("cleanup_complete") and done.get("failure") is None)
    report["complete"] = bool(report.get("ipv4_transition") and report["ipv4_reject_counter_observed"]
                              and report["dns_confinement_proven"] and report["native_window"]["available"]
                              and report["native_start_matches"]
                              and report.get("begin_complete") is True and report.get("native_step_admitted") is True
                              and done.get("native_finished") is True
                              and done.get("cleanup_complete") and done.get("runner_unchanged")
                              and done.get("failure") is None)
    report["controller_status"] = "success" if report["complete"] else "failure"


def bound_report(plan_path, output):
    root, _, expected = admitted(plan_path)
    report = json.loads(output.read_bytes())
    check_binding(report, expected)
    job_id = probe.container_identity(Path("/proc/self/mountinfo").read_text(), Path("/proc/self/cgroup").read_text())
    require(job_id is not None and job_id == os.environ.get("TINY_JOB_CONTAINER_ID")
            and report.get("job_container_sha256") == probe.hashed(job_id), "runner-job-container-changed")
    return root, {**expected, "nonce": report["nonce"]}, report


def admit_native(plan_path, output):
    root, binding, report = bound_report(plan_path, output)
    box = Mailbox(root / channel_name(binding), 1001)
    try:
        require(report.get("begin_complete") is True and report.get("native_step_admitted") is False,
                "native-begin-missing-or-replayed")
        require(box.read("stop.json") is None and box.read("done.json") is None, "controller-already-stopped")
        ready = box.read("native-ready.json")
        check_binding(ready, binding)
        require(ready == report.get("controller_native_ready"), "native-ready-changed")
        report["native_admission_budget"] = native_budget(ready.get("budget", {}).get("service_deadline"))
        box.write("native.json", binding)
        report["native_step_admitted"] = True
        write_report(output, report)
    finally:
        box.close()


def finish(plan_path, output, native_outcome):
    require(native_outcome in ("success", "failure", "cancelled", "skipped"), "invalid-native-outcome")
    root, binding, report = bound_report(plan_path, output)
    report["native_outcome"] = native_outcome
    box = Mailbox(root / channel_name(binding), 1001)
    try:
        if box.read("done.json") is None:
            if report.get("begin_complete") is True:
                box.write("finish.json", {**binding, "native_outcome": native_outcome})
            else:
                request_stop(box, binding)
        collect_done(box, binding, report)
    finally:
        box.close()
        write_report(output, report)
    require(report["complete"], "native-controller-observations-incomplete")


def stop_client(plan_path):
    root, _, expected = admitted(plan_path)
    path = root / channel_name(expected)
    if not path.exists():
        return
    box = Mailbox(path, 1001)
    try:
        request = box.read("begin.json")
        if request is not None:
            check_binding(request, expected)
            request_stop(box, {**expected, "nonce": request["nonce"]})
    finally:
        box.close()


def later(plan_path, output):
    _, _, report = bound_report(plan_path, output)
    report["later_step"] = True
    report["same_job_check_run"] = True
    write_report(output, report)
    require(report.get("complete") is True, "tiny-observations-incomplete")


def controller_identity(diagnostic):
    mounts = diagnostic.run("controller-container-mounts", "self-mountinfo", Path("/proc/self/mountinfo").read_text)
    groups = diagnostic.run("controller-container-cgroups", "self-cgroup", Path("/proc/self/cgroup").read_text)
    identity = probe.container_identity(mounts, groups)
    diagnostic.run("controller-container-identity", "self-mountinfo",
                   lambda: require(identity is not None, "controller-container-identity-unavailable"))
    return identity


def rule_state(owned):
    return {"rule_mutation_attempted": owned.mutation_attempted if owned is not None else False,
            "rules_installed": (True if owned.ever_attached else None if owned.attachment_pending else False) if owned is not None else False,
            "installation_uncertain": bool(owned.attachment_pending) if owned is not None else False}


def same_forward_configuration(before, after):
    return (set(before) == {4, 6} and set(after) == {4, 6}
            and all(before[family].get("available") is True and after[family].get("available") is True
                    and before[family]["configuration_sha256"] == after[family]["configuration_sha256"] for family in (4, 6)))


def restore_job_firewall(diagnostic, facts, network, created_families, verify_identity):
    verify_identity()
    network.verify()
    before = facts.get("job_firewall_before", {})
    after = diagnostic.run("job-firewall-after", "job-firewall", network.configuration)
    difference = diagnostic.run("job-firewall-diff", "job-firewall", firewall_diff, before, after)
    facts["job_firewall_cleanup_diff"] = difference
    cleanup = {family: {"deletion_attempted": False, "deletion_refused": False,
                        "equivalence": None} for family in (4, 6)}
    facts["job_firewall_table_cleanup"] = cleanup
    backends = facts.get("job_firewall_backend", {})
    admitted = all(backends.get(family, {}).get("available") is True
                   and backends[family].get("backend") in ("nf_tables", "legacy")
                   and difference[family].get("available") is True
                   and (difference[family]["configuration_equal"]
                        or family in created_families and difference[family]["only_empty_builtin_accept_added"])
                   for family in (4, 6))
    if admitted:
        for family in (4, 6):
            if difference[family]["configuration_equal"] or backends[family]["backend"] == "legacy":
                continue
            verify_identity()
            current = diagnostic.run("job-firewall-pre-delete-ipv" + str(family), "job-firewall", network.configuration)
            diagnostic.run("job-filter-delete-admission-ipv" + str(family), "job-firewall",
                           lambda: require(same_forward_configuration(after, current), "job-firewall-changed-before-delete"))
            cleanup[family]["deletion_attempted"] = True
            try:
                diagnostic.run("job-filter-delete-ipv" + str(family), "job-nft", network.run,
                               ["/usr/sbin/nft", "delete", "table", "ip" if family == 4 else "ip6", "filter"])
            except JobNetworkRefusal:
                raise
            except Exception as error:
                failure = diagnostic.describe(error)
                network.verify()
                verify_identity()
                cleanup[family].update(deletion_refused=True, failure=failure)
            after = diagnostic.run("job-firewall-post-delete-ipv" + str(family), "job-firewall", network.configuration)
    verify_identity()
    network.verify()
    facts["job_firewall_after"] = after
    facts["job_firewall_diff"] = diagnostic.run("job-firewall-diff", "job-firewall", firewall_diff, before, after)
    facts["job_firewall_configuration_unchanged"] = same_forward_configuration(before, after)
    for family, row in cleanup.items():
        final = facts["job_firewall_diff"][family]
        exact = final.get("available") is True and final["configuration_equal"]
        equivalent = (admitted and family in created_families
                      and final.get("available") is True and final["only_empty_builtin_accept_added"]
                      and (backends[family]["backend"] == "legacy" or row["deletion_refused"]))
        if equivalent:
            row["equivalence"] = "absent-to-empty-filter-builtin-accept"
        row["exact"], row["restored"] = exact, bool(admitted and (exact or equivalent))
    facts["job_firewall_restoration_verified"] = all(row["restored"] for row in cleanup.values())


def observe_native_interval(diagnostic, facts, box, binding, owned, dns_owned, revalidate, deadline, channel_path, socket_sampler):
    active_deadline = min(deadline - FINISH_SECONDS - CLEANUP_SECONDS, time.monotonic() + OBSERVATION_SECONDS)
    def snapshot(phase):
        return {"ip": public_rules(diagnostic.run(phase + "-ip-counters", "forward-both", owned.snapshot)),
                "dns": public_rules(diagnostic.run(phase + "-dns-counters", "job-firewall", dns_owned.snapshot))}
    controls = snapshot("active")
    facts["active_rules"], facts["active_dns_rules"] = controls["ip"], controls["dns"]
    diagnostic.run("signal-active", channel_path, box.write, "active.json",
                   {**facts, **binding, "active": True, "rules": facts["active_rules"]})
    sampled, hosts_sampled, dns_sampled = False, False, False
    socket_failures = dict.fromkeys(("start", "poll", "finish"), 0)
    sampling_active = False
    try:
        while time.monotonic() < active_deadline and not STOPPED:
            stop = diagnostic.run("signal-stop-read", channel_path, box.read, "stop.json")
            if stop is not None:
                check_binding(stop, binding)
                raise Refusal("controller-stopped")
            if not sampled:
                sample = box.read("sample.json")
                if sample is not None:
                    check_binding(sample, binding)
                    revalidate()
                    sampled_rules = snapshot("sample")
                    facts["sampled_rules"], facts["sampled_dns_rules"] = sampled_rules["ip"], sampled_rules["dns"]
                    box.write("sampled.json", {**binding, **rule_state(owned),
                                               "rules": facts["sampled_rules"], "dns_rules": facts["sampled_dns_rules"]})
                    sampled = True
            for message, response, ready, recorded in (
                    ("hosts.json", "hosts-sampled.json", sampled and not hosts_sampled, "hosts_dns_rules"),
                    ("dns.json", "dns-sampled.json", hosts_sampled and not dns_sampled, "lookup_dns_rules")):
                if not ready:
                    continue
                sample = box.read(message)
                if sample is None:
                    continue
                check_binding(sample, binding)
                revalidate()
                facts[recorded] = public_rules(diagnostic.run(recorded + "-observation", "job-firewall", dns_owned.snapshot))
                box.write(response, {**binding, "dns_rules": facts[recorded]})
                if message == "hosts.json":
                    hosts_sampled = True
                else:
                    dns_sampled = True
            if dns_sampled and "native_start" not in facts:
                request = box.read("native-start.json")
                if request is not None:
                    check_binding(request, binding)
                    revalidate()
                    facts["native_start_observation_begin"] = time.monotonic()
                    facts["native_start"] = snapshot("native-start")
                    facts["native_start_observation_end"] = time.monotonic()
                    require(native_counter_windows(facts["native_start"], facts["native_start"])["available"],
                            "native-start-counters-unavailable")
                    facts["native_budget"] = native_budget(deadline)
                    try:
                        socket_sampler.start(facts["native_start_observation_end"])
                        sampling_active = True
                    except Exception:
                        socket_failures["start"] += 1
                    box.write("native-ready.json", {**binding, "native_start": facts["native_start"],
                                                    "budget": facts["native_budget"]})
                    active_deadline = deadline - FINISH_SECONDS - CLEANUP_SECONDS
            if "native_start" in facts:
                admitted = box.read("native.json")
                if admitted is not None:
                    check_binding(admitted, binding)
                    facts["native_step_admitted"] = True
                finished = box.read("finish.json")
                if finished is not None:
                    check_binding(finished, binding)
                    require(finished.get("native_outcome") in ("success", "failure", "cancelled", "skipped"),
                            "invalid-native-outcome")
                    facts["native_outcome"] = finished["native_outcome"]
                    facts["native_finished"] = facts.get("native_step_admitted") is True
                    return
                if sampling_active:
                    try:
                        socket_sampler.poll()
                    except Exception:
                        socket_failures["poll"] += 1
                        sampling_active = False
            time.sleep(0.05)
        raise Refusal("controller-active-deadline-or-signal")
    finally:
        ended = time.monotonic()
        try:
            observations = socket_sampler.finish(ended)
            require(isinstance(observations, dict) and observations.get("status") in
                    ("not-started", "available", "partial", "unavailable")
                    and isinstance(observations.get("samples"), list), "invalid-socket-observations")
        except Exception:
            socket_failures["finish"] += 1
            observations = unavailable_socket_samples(facts.get("native_start_observation_end"), ended,
                                                       socket_failures, "observer-failure")
        else:
            observations["lifecycle_failures"] = socket_failures
            if any(socket_failures.values()):
                observations["status"] = "partial" if observations["samples"] else "unavailable"
        facts["native_socket_samples"] = observations
        if "native_start" in facts:
            revalidate()
            facts["native_end_observation_begin"] = time.monotonic()
            facts["native_end"] = snapshot("native-end")
            facts["native_end_observation_end"] = time.monotonic()
            facts["native_window"] = native_counter_windows(facts["native_start"], facts["native_end"])
            require(facts["native_window"]["available"], "native-end-counters-unavailable")


def service(started, sources):
    diagnostic = Diagnostics()
    box, owned, binding, baseline_runner, verify_identity, docker_socket = None, None, None, None, None, None
    dns_owned, job_network = None, None
    channel_path = "mailbox"
    removed = False
    facts = {"schema": 2, "native_invoked": None, "native_step_admitted": False,
             "native_finished": False, "native_outcome": "unavailable", "cleanup_complete": False, "restoration_verified": False,
             "runner_unchanged": False, "dns_confinement_proven": False, "host_output_touched": False,
             "failure": None, "sources": sources, **rule_state(None)}
    try:
        facts["controller_self"], baseline_runner = diagnostic.run(
            "controller-self", "self-status", self_observation, diagnostic)
        environment = {key: os.environ.get("TINY_" + key.removeprefix("GITHUB_"), "")
                       for key in ("GITHUB_SHA", "GITHUB_REF", "GITHUB_EVENT_NAME", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_REPOSITORY")}
        environment["TINY_CHECK_RUN_ID"] = os.environ.get("TINY_CHECK_RUN_ID", "")
        expected = diagnostic.run("source-run-binding", "binding", environment_binding, environment, sources)
        facts.update(expected)
        workspace = os.environ.get("TINY_HOST_WORKSPACE", "")
        diagnostic.run("source-bind-admission", "host-source-bind",
                       lambda: require(Path(workspace).is_absolute() and ".." not in Path(workspace).parts, "host-bind-path-unavailable"))
        path = Path("/source") / channel_name(expected)
        deadline = started + SERVICE_SECONDS
        def open_mailbox():
            while not path.exists() and time.monotonic() < deadline - FINISH_SECONDS - CLEANUP_SECONDS and not STOPPED:
                time.sleep(0.05)
            return Mailbox(path, 1001)
        box = diagnostic.run("signal-mailbox-open", "mailbox", open_mailbox)
        request = diagnostic.run("signal-begin", "mailbox", box.wait, "begin.json", expected,
                                 deadline - FINISH_SECONDS - CLEANUP_SECONDS)
        binding = {**expected, "nonce": request["nonce"]}
        facts.update(binding)
        admission_environment = {**environment, "LEGION_BROWSER_CONTAINER_PROBE": "true",
                                 "PROBE_PROJECT": "chromium-alone", "GITHUB_JOB": "alone"}
        diagnostic.run("job-plan-admission", "mailbox", probe.admission, request.get("plan"), admission_environment, expected["head"], 1001)
        diagnostic.run("job-container-handle", "mailbox",
                       lambda: require(HEX64.fullmatch(request.get("job_id", "")), "invalid-job-container-id"))
        try:
            host_source = Path("/proc/1/root") / workspace.lstrip("/")
            source_stat = diagnostic.run("source-bind-identity", "source-bind", Path("/source").stat)
            host_stat = diagnostic.run("host-source-bind-identity", "host-source-bind", host_source.stat)
            diagnostic.run("source-bind-equality", "host-source-bind",
                           lambda: require(os.path.samestat(source_stat, host_stat), "host-source-bind-not-equal"))
            writable = diagnostic.run("evidence-mailbox-open", "host-mailbox", Mailbox, host_source / channel_name(expected), 1001)
            if writable.identity != box.identity:
                writable.close()
                diagnostic.run("evidence-mailbox-identity", "host-mailbox",
                               lambda: require(False, "host-mailbox-not-equal"))
            box.close()
            box, channel_path = writable, "host-mailbox"
            facts["evidence_channel"] = {"available": True}
        except Exception as error:
            facts["evidence_channel"] = {"available": False, "failure": diagnostic.describe(error)}
        docker_socket, own_before = read_only_preflight(diagnostic, facts, facts["controller_self"])
        own_id = controller_identity(diagnostic)
        def inspect(identity, stage):
            return diagnostic.run(stage, "docker-socket", probe.docker_get, docker_socket, "/containers/" + identity + "/json")
        controller = inspect(own_id, "docker-controller-inspect")
        observed_options = {key: controller.get("HostConfig", {}).get(key) for key in ("Privileged", "PidMode")}
        facts["service_options_observed"] = {"sha256": probe.hashed(observed_options),
                                             "privileged_enabled": observed_options["Privileged"] is True,
                                             "pid_mode_is_host": observed_options["PidMode"] == "host"}
        controller_networks = controller.get("NetworkSettings", {}).get("Networks", {})
        diagnostic.run("docker-controller-network", "docker-socket",
                       lambda: require(len(controller_networks) == 1, "controller-network-ambiguous"))
        network_id = next(iter(controller_networks.values())).get("NetworkID", "")
        diagnostic.run("docker-network-handle", "docker-socket",
                       lambda: require(HEX64.fullmatch(network_id), "invalid-controller-network"))
        job = inspect(request["job_id"], "docker-job-inspect")
        network = diagnostic.run("docker-network-inspect", "docker-socket", probe.docker_get, docker_socket, "/networks/" + network_id)
        scope = diagnostic.run("docker-job-topology", "docker-socket", topology, job, controller, network, workspace)
        local = request.get("local", {})
        actual_job_namespace = diagnostic.run("job-network-namespace", "job-process", namespace, scope["job_pid"])
        diagnostic.run("job-network-identity", "job-process",
                       lambda: require(local.get("namespace") == actual_job_namespace
                           and local.get("ipv4") == scope["job_addresses"][4]
                           and actual_job_namespace != namespace(1)
                           and own_before != actual_job_namespace, "job-network-not-distinct"))
        facts["job_host_netns_distinct"] = True
        facts["network_namespaces"]["job_sha256"] = probe.hashed(actual_job_namespace)
        job_process = diagnostic.run("job-process-identity", "job-process", process_identity, scope["job_pid"])
        links = json.loads(diagnostic.run("host-link-read", "host-ip", host, ["/usr/sbin/ip", "-j", "-d", "link", "show"]))
        peers = [row for row in links if row.get("ifindex") == local.get("iflink")]
        diagnostic.run("job-veth-identity", "host-ip",
                       lambda: require(len(peers) == 1 and peers[0].get("link_index") == local.get("index")
                           and peers[0].get("master") == scope["bridge"]
                           and peers[0].get("linkinfo", {}).get("info_kind") == "veth", "job-veth-identity-unavailable"))
        scope["veth"] = peers[0]["ifname"]
        diagnostic.run("job-veth-name", "host-ip",
                       lambda: require(INTERFACE.fullmatch(scope["veth"]), "invalid-job-veth"))
        job_addresses = json.loads(diagnostic.run("job-address-read", "host-ip", host,
                                  ["/usr/sbin/ip", "-j", "address", "show"], netpid=scope["job_pid"]))
        job_interfaces = [row for row in job_addresses if row.get("ifname") != "lo"]
        diagnostic.run("job-ipv4-identity", "host-ip",
                       lambda: require(len(job_interfaces) == 1 and job_interfaces[0].get("ifindex") == local.get("index")
                           and {row["local"] for row in job_interfaces[0].get("addr_info", []) if row.get("family") == "inet"}
                           == {scope["job_addresses"][4]}, "job-kernel-address-mismatch"))
        kernel_ipv6 = {str(ipaddress.IPv6Address(row["local"])) for row in job_interfaces[0].get("addr_info", [])
                       if row.get("family") == "inet6"}
        diagnostic.run("job-ipv6-identity", "host-ip",
                       lambda: require(kernel_ipv6 == set(local.get("ipv6", [])) and (scope["job_addresses"][6] is None
                           or scope["job_addresses"][6] in kernel_ipv6), "job-kernel-ipv6-mismatch"))
        facts["job_routing"] = {}
        for family in (4, 6):
            routes = json.loads(diagnostic.run("job-routing-ipv" + str(family), "host-ip", host,
                                ["/usr/sbin/ip", "-j", "-" + str(family), "route", "show"], netpid=scope["job_pid"]))
            facts["job_routing"][family] = {"default_route": any(row.get("dst") == "default" for row in routes),
                                            "routes_sha256": probe.hashed(routes)}
        def revalidate():
            diagnostic.run("revalidate-job-process", "job-process",
                           lambda: require(namespace("self") == namespace(1) and namespace(scope["job_pid"]) == local["namespace"]
                               and process_identity(scope["job_pid"]) == job_process, "namespace-or-job-identity-changed"))
            current_network = diagnostic.run("revalidate-docker-network", "docker-socket", probe.docker_get, docker_socket, "/networks/" + network_id)
            current = diagnostic.run("revalidate-docker-topology", "docker-socket", topology,
                                     inspect(scope["job_id"], "revalidate-docker-job"),
                                     inspect(own_id, "revalidate-docker-controller"), current_network, workspace)
            diagnostic.run("revalidate-docker-equality", "docker-socket",
                           lambda: require(all(current[key] == scope[key] for key in current), "docker-identity-changed"))
            current_link = json.loads(diagnostic.run("revalidate-job-veth", "host-ip", host,
                                      ["/usr/sbin/ip", "-j", "-d", "link", "show", "dev", scope["veth"]]))
            diagnostic.run("revalidate-veth-equality", "host-ip",
                           lambda: require(current_link == peers, "veth-identity-changed"))
            current_runner = diagnostic.run("revalidate-runner", "runner-process", runner_identity)
            diagnostic.run("revalidate-runner-equality", "runner-process",
                           lambda: require(current_runner == baseline_runner, "runner-identity-changed"))
        verify_identity = revalidate
        rule_preflight(diagnostic, facts, revalidate)
        job_network = diagnostic.run("job-network-open", "job-net", JobNetwork,
                                     scope["job_pid"], job_process, actual_job_namespace)
        entered = diagnostic.run("job-network-entry", "job-net", job_network.run,
                                 ["/usr/bin/stat", "-Lc", "%d:%i", "/proc/self/ns/net"])
        diagnostic.run("job-network-entry-equality", "job-net",
                       lambda: require(entered.strip() == ":".join(str(value) for value in actual_job_namespace),
                                       "job-network-entry-mismatch"))
        facts["job_network_entered"] = True
        facts["job_firewall_backend"] = {}
        for family in (4, 6):
            backend, evidence = diagnostic.optional("job-firewall-backend-ipv" + str(family),
                                                    "job-firewall", job_network.backend, family)
            facts["job_firewall_backend"][family] = {**evidence, "backend": backend}
        diagnostic.run("job-firewall-backend-admission", "job-firewall",
                       lambda: require(all(row["available"] is True for row in facts["job_firewall_backend"].values()),
                                       "job-firewall-backend-unavailable"))
        job_network.verify()
        resolver_text = diagnostic.run("job-resolver-read", "job-resolver",
                                       Path("/proc/" + str(scope["job_pid"]) + "/root/etc/resolv.conf").read_text)
        servers = diagnostic.run("job-resolver-nameservers", "job-resolver", nameservers, resolver_text)
        job_network.verify()
        diagnostic.run("job-resolver-equality", "job-resolver",
                       lambda: require(probe.hashed(servers) == request.get("nameservers_sha256"), "job-resolver-mismatch"))
        facts["nameservers"] = [{"address_sha256": probe.hashed(address),
                                 "family": ipaddress.ip_address(address).version,
                                 "docker_embedded": address == "127.0.0.11"} for address in servers]
        facts["dns_destinations"] = [{"address_sha256": probe.hashed(address),
                                      "family": ipaddress.ip_address(address).version,
                                      "docker_embedded": address == "127.0.0.11",
                                      "configured": address in servers}
                                     for address in dict.fromkeys(["127.0.0.11", *servers])]
        facts["job_firewall_before"] = diagnostic.run(
            "job-firewall-before", "job-firewall", job_network.configuration)
        actions = {"-N": "create", "-A": "append", "-I": "attach", "-C": "check", "-S": "read",
                   "-L": "counters", "-D": "detach", "-F": "flush", "-X": "remove"}
        def execute(family, arguments, check=True):
            return diagnostic.run("owned-rule-" + actions[arguments[0]] + "-ipv" + str(family),
                                  "forward" + str(family), firewall, family, arguments, check=check)
        owned = OwnedRules(rule_spec(scope, probe.hashed(binding)), execute)
        def execute_dns(family, arguments, check=True):
            return diagnostic.run("dns-rule-" + actions[arguments[0]] + "-ipv" + str(family),
                                  "job-firewall", job_network.firewall, family, arguments, check=check)
        dns_owned = OwnedRules(dns_rule_spec(servers, probe.hashed(binding)), execute_dns)
        facts.update({"accepted_options_verified": True, "scope_sha256": probe.hashed(scope),
                      "job_container_sha256": probe.hashed(scope["job_id"]),
                      "controller_container_sha256": probe.hashed(own_id), "network_sha256": probe.hashed(network_id),
                      "job_kernel_addresses_sha256": probe.hashed(job_interfaces[0]["addr_info"]),
                      "job_address_present": {family: address is not None for family, address in scope["job_addresses"].items()},
                      "job_addresses_sha256": probe.hashed(scope["job_addresses"]), "ipv6_enabled": scope["ipv6_enabled"]})
        diagnostic.run("rule-installation-admission", channel_path,
                       lambda: require(box.read("stop.json") is None and not STOPPED, "stopped-before-install"))
        diagnostic.run("rule-time-admission", channel_path, native_budget, deadline)
        diagnostic.run("rule-installation", "forward-both", owned.install)
        diagnostic.run("dns-rule-installation", "job-firewall", dns_owned.install)
        facts["dns_rule_state"] = rule_state(dns_owned)
        facts.update(rule_state(owned))
        facts["ipv6_enforced_by_job_veth"] = 6 in owned.attached
        observe_native_interval(diagnostic, facts, box, binding, owned, dns_owned, revalidate, deadline, channel_path,
                                NameserverSocketSampler(job_network, scope["job_id"], servers))
    except Exception as error:
        facts["failure"] = diagnostic.describe(error)
    finally:
        facts.update(rule_state(owned))
        facts["dns_rule_state"] = rule_state(dns_owned)
        dns_removed = dns_owned is not None and not dns_owned.created
        dns_created_families = set(dns_owned.created) if dns_owned is not None else set()
        try:
            if dns_owned is not None and dns_owned.created:
                verify_identity()
                facts["final_dns_rules"] = public_rules(diagnostic.run(
                    "cleanup-dns-rule-observation", "job-firewall", dns_owned.snapshot))
                diagnostic.run("dns-rule-cleanup", "job-firewall", dns_owned.remove)
                dns_removed = not dns_owned.created and not dns_owned.attached and not dns_owned.attachment_pending
        except Exception as error:
            facts["dns_cleanup_failure"] = diagnostic.describe(error)
        if job_network is not None:
            try:
                diagnostic.run("job-firewall-restoration", "job-firewall", restore_job_firewall,
                               diagnostic, facts, job_network, dns_created_families if dns_removed else set(), verify_identity)
            except Exception as error:
                facts["job_firewall_after_failure"] = diagnostic.describe(error)
            finally:
                try:
                    diagnostic.run("job-network-close", "job-net", job_network.close)
                except Exception as error:
                    facts["job_network_close_failure"] = diagnostic.describe(error)
        try:
            if owned is not None and owned.created:
                verify_identity()
                facts["final_rules"] = public_rules(diagnostic.run("cleanup-rule-observation", "forward-both", owned.snapshot))
                diagnostic.run("owned-rule-cleanup", "forward-both", owned.remove)
                removed = not owned.created and not owned.attached and not owned.attachment_pending
        except Exception as error:
            facts["cleanup_failure"] = diagnostic.describe(error)
        if facts.get("pid1_network_entered") is True:
            try:
                facts["forward_after"] = forward_observation(diagnostic, "after")
                facts["forward_configuration_unchanged"] = same_forward_configuration(facts.get("forward_before", {}), facts["forward_after"])
            except Exception as error:
                facts["forward_after_failure"] = diagnostic.describe(error)
        if baseline_runner is not None:
            try:
                current_runner = diagnostic.run("runner-after", "runner-process", runner_identity)
                facts["runner_after_sha256"] = probe.hashed(current_runner)
                facts["runner_unchanged"] = current_runner == baseline_runner
            except Exception as error:
                facts["runner_after_failure"] = diagnostic.describe(error)
        if docker_socket is not None:
            try:
                diagnostic.run("docker-socket-close", "docker-socket", docker_socket.close)
            except Exception as error:
                facts["docker_socket_close_failure"] = diagnostic.describe(error)
        facts["cleanup_complete"] = bool(removed and dns_removed and facts.get("forward_configuration_unchanged") is True
                                         and facts.get("job_firewall_restoration_verified") is True)
        facts["restoration_verified"] = facts["cleanup_complete"]
        facts["stages"] = dict(diagnostic.stages)
        if box is not None:
            try:
                if binding is not None:
                    document = bounded_native_socket_report({**facts, **binding})
                    if "native_socket_samples" in document:
                        facts["native_socket_samples"] = document["native_socket_samples"]
                    diagnostic.run("signal-done", channel_path, box.write, "done.json", document)
            except Exception as error:
                facts["report_delivery_failure"] = diagnostic.describe(error)
            finally:
                try:
                    diagnostic.run("signal-mailbox-close", channel_path, box.close)
                except Exception as error:
                    facts["mailbox_close_failure"] = diagnostic.describe(error)
        facts["stages"] = dict(diagnostic.stages)
        print(json.dumps({"kind": "browser-controller-tiny-lifecycle", **facts}), flush=True)
    return int(facts["failure"] is not None or not facts["cleanup_complete"])


def interrupted(signum, frame):
    global STOPPED
    STOPPED = True


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("begin", "admit-native", "finish", "stop", "later"))
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--out", type=Path)
    parser.add_argument("--native-outcome")
    arguments = parser.parse_args()
    try:
        require(arguments.mode == "stop" or arguments.out is not None, "missing-report-path")
        if arguments.mode == "begin":
            begin(arguments.plan, arguments.out)
        elif arguments.mode == "admit-native":
            admit_native(arguments.plan, arguments.out)
        elif arguments.mode == "finish":
            finish(arguments.plan, arguments.out, arguments.native_outcome)
        elif arguments.mode == "stop":
            stop_client(arguments.plan)
        else:
            later(arguments.plan, arguments.out)
    except Exception as error:
        diagnostic = Diagnostics()
        diagnostic.stage = "client-" + arguments.mode
        diagnostic.path = SOURCE_PATHS["mailbox"]
        print(json.dumps({"kind": "browser-controller-tiny-refusal", "rules_installed": None,
                          "cleanup_complete": False, **diagnostic.describe(error)}), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    for event in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(event, interrupted)
    sys.exit(main())
