#!/usr/bin/env python3
"""Observe the existing browser job container without running a test or applying a restriction."""
import argparse
import ctypes
import errno
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import select
import signal
import socket
import stat
import subprocess
import sys

sys.dont_write_bytecode = True
REF = "refs/heads/scratch/infra-8856-browser-container-probe-2RnRMp"
SHA = re.compile(r"[0-9a-f]{40}")
POSITIVE = re.compile(r"[1-9][0-9]*")
CONTAINER_ID = re.compile(r"[0-9a-f]{64}")
ENDPOINTS = {4: "1.1.1.1", 6: "2606:4700:4700::1111"}
STATUS_FIELDS = ("CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb", "NoNewPrivs", "Seccomp", "Seccomp_filters")


def hashed(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def admission(plan, environment, head, uid):
    if (not isinstance(plan, dict) or not isinstance(plan.get("outputs"), dict)
            or not isinstance(plan.get("entries"), list)
            or not all(isinstance(entry, dict) for entry in plan["entries"])):
        raise ValueError("invalid-plan-shape")
    if uid != 1001:
        raise ValueError("wrong-effective-uid")
    if (environment.get("GITHUB_EVENT_NAME") != "workflow_dispatch" or environment.get("GITHUB_REF") != REF
            or environment.get("LEGION_BROWSER_CONTAINER_PROBE") != "true"
            or environment.get("PROBE_PROJECT") != "chromium-alone" or environment.get("GITHUB_JOB") != "alone"):
        raise ValueError("wrong-probe-admission")
    if not isinstance(head, str) or not SHA.fullmatch(head) or environment.get("GITHUB_SHA") != head:
        raise ValueError("wrong-source-head")
    for field in ("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"):
        if not POSITIVE.fullmatch(environment.get(field, "")):
            raise ValueError("wrong-run-identity")
    if (plan.get("head") != head or plan.get("event") != "workflow_dispatch"
            or plan.get("run_id") != environment["GITHUB_RUN_ID"]
            or plan.get("run_attempt") != environment["GITHUB_RUN_ATTEMPT"]
            or plan.get("scope") != "browser-container-probe" or plan.get("selection_complete") is not True
            or plan.get("placement_error") or plan.get("outputs", {}).get("browser_container_probe") != "true"):
        raise ValueError("wrong-plan-identity")
    selected = [entry for entry in plan.get("entries", []) if entry.get("selected") is True]
    if len(selected) != 1:
        raise ValueError("wrong-probe-population")
    entry = selected[0]
    expected = {"caller": "dispatch-browser", "unit": "alone", "leg": 1, "job": "alone",
                "workflow": ".github/workflows/dispatch-browser.yaml", "architecture": "x86-64",
                "matrix": {"project": "chromium-alone"}, "deadline_minutes": 18}
    if any(entry.get(key) != value for key, value in expected.items()):
        raise ValueError("wrong-probe-executor")
    if plan.get("requested") != {"dispatch-browser": {"alone": [1]}}:
        raise ValueError("wrong-probe-request")
    return {"head": head, "ref": REF, "event": "workflow_dispatch", "run_id": environment["GITHUB_RUN_ID"],
            "run_attempt": environment["GITHUB_RUN_ATTEMPT"], "caller": "dispatch-browser", "job": "alone",
            "project": "chromium-alone", "leg": 1, "effective_uid": uid, "effective_gid": os.getegid()}


def namespace_identity(kind):
    current = os.stat("/proc/self/ns/" + kind)
    return current.st_dev, current.st_ino


def namespace_child(mode):
    before = {name: namespace_identity(name) for name in ("user", "net")}
    libc = ctypes.CDLL(None, use_errno=True)
    steps = []
    for name, flag in (("user", 0x10000000), ("network", 0x40000000)):
        if mode != "user-then-network" and mode != name:
            continue
        ctypes.set_errno(0)
        result = libc.unshare(ctypes.c_int(flag))
        number = ctypes.get_errno() if result != 0 else 0
        steps.append({"namespace": name, "created": result == 0, "errno": number})
        if result != 0:
            break
    after = {name: namespace_identity(name) for name in before}
    return {"available": True, "steps": steps, "user_namespace_changed": before["user"] != after["user"],
            "network_namespace_changed": before["net"] != after["net"]}


def namespace_probe(mode, seconds=3):
    parent_identity = {name: namespace_identity(name) for name in ("user", "net")}
    read_fd, write_fd = os.pipe()
    pid = os.fork()
    if pid == 0:
        os.close(read_fd)
        try:
            payload = namespace_child(mode)
        except OSError as error:
            payload = {"available": False, "errno": error.errno}
        except Exception:
            payload = {"available": False, "error": "namespace-child-unavailable"}
        try:
            os.write(write_fd, json.dumps(payload).encode())
        finally:
            os.close(write_fd)
            os._exit(0)
    os.close(write_fd)
    reaped = False
    try:
        ready, _, _ = select.select([read_fd], [], [], seconds)
        if not ready:
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)
            reaped = True
            result = {"available": False, "error": "namespace-child-timeout"}
        else:
            raw = os.read(read_fd, 4097)
            _, status = os.waitpid(pid, 0)
            reaped = True
            if not os.WIFEXITED(status) or os.WEXITSTATUS(status) != 0 or len(raw) > 4096:
                result = {"available": False, "error": "namespace-child-failed"}
            else:
                result = json.loads(raw)
        result["parent_namespaces_unchanged"] = all(namespace_identity(name) == identity for name, identity in parent_identity.items())
        result["child_reaped"] = reaped
        return result
    finally:
        os.close(read_fd)
        if not reaped:
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)


def capabilities(text):
    rows = dict(line.split(":", 1) for line in text.splitlines() if ":" in line)
    result = {}
    for name in STATUS_FIELDS:
        value = rows.get(name, "").strip()
        if re.fullmatch(r"[0-9a-fA-F]+" if name.startswith("Cap") else r"[0-9]+", value):
            result[name] = {"available": True, "value": int(value, 16 if name.startswith("Cap") else 10)}
        else:
            result[name] = {"available": False}
    return result


class DockerConnection(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("localhost", timeout=2)
        self.path = str(path)

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.path)


def docker_get(path, endpoint, *, decode=True):
    connection = DockerConnection(path)
    try:
        connection.request("GET", endpoint)
        response = connection.getresponse()
        raw = response.read(1024 * 1024 + 1)
        if response.status != 200 or len(raw) > 1024 * 1024:
            raise ValueError("docker-response-unavailable")
        return json.loads(raw) if decode else raw
    finally:
        connection.close()


def container_identity(mountinfo, cgroups):
    mounted = set(re.findall(r"/containers/([0-9a-f]{64})/(?:hostname|hosts|resolv\.conf)(?:\s|$)", mountinfo))
    grouped = set(re.findall(r"(?:docker/|docker-)([0-9a-f]{64})(?:\.scope)?(?:/|\s|$)", cgroups))
    identities = mounted | grouped
    if len(identities) != 1 or (mounted and grouped and mounted != grouped):
        return None
    return next(iter(identities))


def attachment_projection(document, identity, hostname):
    if (document.get("Id") != identity or not CONTAINER_ID.fullmatch(identity)
            or document.get("State", {}).get("Running") is not True
            or document.get("Config", {}).get("Hostname") != hostname):
        raise ValueError("container-identity-mismatch")
    host = document.get("HostConfig", {})
    networks = document.get("NetworkSettings", {}).get("Networks")
    if not isinstance(networks, dict):
        raise ValueError("container-networks-unavailable")
    rows = []
    for name, network in sorted(networks.items()):
        if not isinstance(network, dict):
            raise ValueError("container-network-unavailable")
        rows.append({"name_sha256": hashed(name), "network_id_sha256": hashed(network.get("NetworkID")),
                     "endpoint_id_sha256": hashed(network.get("EndpointID")),
                     "ipv4_present": bool(network.get("IPAddress")), "ipv4_sha256": hashed(network.get("IPAddress")),
                     "ipv6_present": bool(network.get("GlobalIPv6Address")),
                     "ipv6_sha256": hashed(network.get("GlobalIPv6Address"))})
    return {"available": True, "identity_from_own_proc_files": True, "container_id_sha256": hashed(identity),
            "network_mode_sha256": hashed(host.get("NetworkMode")), "ipc_host": host.get("IpcMode") == "host",
            "init_enabled": host.get("Init") is True, "networks": rows}


def socket_mount(text, path):
    candidates = []
    for line in text.splitlines():
        fields = line.split()
        if len(fields) < 10 or "-" not in fields:
            continue
        mountpoint = fields[4]
        if path == mountpoint or path.startswith(mountpoint.rstrip("/") + "/"):
            candidates.append((mountpoint, fields[fields.index("-") + 1]))
    if not candidates:
        return {"available": False}
    mountpoint, filesystem = max(candidates, key=lambda row: len(row[0]))
    return {"available": True, "direct_socket_mount": path == mountpoint,
            "containing_mount_sha256": hashed(mountpoint), "filesystem_sha256": hashed(filesystem)}


def docker_observation(path=Path("/var/run/docker.sock")):
    result = {"socket_present": False, "socket_is_socket": False, "uid_accessible": False,
              "api_usable": False, "attachment": {"available": False, "reason": "docker-api-unavailable"}}
    try:
        result["socket_mount"] = socket_mount(Path("/proc/self/mountinfo").read_text(), str(path.resolve()))
    except OSError as error:
        result["socket_mount"] = {"available": False, "errno": error.errno}
    try:
        current = path.stat()
        result.update(socket_present=True, socket_is_socket=stat.S_ISSOCK(current.st_mode),
                      uid_accessible=os.access(path, os.R_OK | os.W_OK))
        if not result["socket_is_socket"]:
            return result
        result["api_usable"] = docker_get(path, "/_ping", decode=False).strip() == b"OK"
        if not result["api_usable"]:
            return result
        identity = container_identity(Path("/proc/self/mountinfo").read_text(), Path("/proc/self/cgroup").read_text())
        if identity is None:
            result["attachment"] = {"available": False, "reason": "container-identity-unavailable"}
        else:
            result["attachment"] = attachment_projection(docker_get(path, "/containers/" + identity + "/json"),
                                                           identity, socket.gethostname())
    except OSError as error:
        result["errno"] = error.errno
    except (ValueError, KeyError, TypeError, http.client.HTTPException):
        result["error"] = "docker-observation-unavailable"
    return result


def local_attachment():
    result = {"available": True, "docker_topology_inferred": False, "interfaces": []}
    try:
        result["network_namespace_sha256"] = hashed(namespace_identity("net"))
        for index, name in socket.if_nameindex():
            base = Path("/sys/class/net") / name
            row = {"index": index, "name_sha256": hashed(name), "loopback": name == "lo"}
            for field in ("iflink", "type"):
                try:
                    row[field] = int((base / field).read_text())
                except (OSError, ValueError):
                    row[field] = None
            result["interfaces"].append(row)
        result["ipv4_routes_sha256"] = hashed(Path("/proc/net/route").read_text())
        result["ipv6_routes_sha256"] = hashed(Path("/proc/net/ipv6_route").read_text())
    except OSError as error:
        result.update(available=False, errno=error.errno)
    return result


def tcp(family, seconds=3):
    try:
        with socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6, socket.SOCK_STREAM) as connection:
            connection.settimeout(seconds)
            connection.connect((ENDPOINTS[family], 443))
        return {"family": family, "phase": "before-restriction", "outcome": "connected", "errno": 0}
    except OSError as error:
        outcome = "unrouted" if error.errno == errno.ENETUNREACH else "timeout" if isinstance(error, TimeoutError) else "refused" if error.errno in (errno.EPERM, errno.EACCES, errno.ECONNREFUSED) else "unavailable"
        return {"family": family, "phase": "before-restriction", "outcome": outcome, "errno": error.errno}


def observe(identity):
    report = {"schema": 1, "kind": "browser-container-capability-probe", **identity,
              "native_invoked": False, "restriction_applied": False, "confinement_proven": False,
              "source_sha256": hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
              "workflow_sha256": hashlib.sha256((Path(__file__).resolve().parents[1] / "workflows/dispatch-browser.yaml").read_bytes()).hexdigest()}
    try:
        report["capabilities"] = capabilities(Path("/proc/self/status").read_text())
    except OSError as error:
        report["capabilities"] = {"available": False, "errno": error.errno}
    report["docker"] = docker_observation()
    report["local_attachment"] = local_attachment()
    report["namespaces"] = {mode: namespace_probe(mode) for mode in ("user", "network", "user-then-network")}
    report["canaries"] = [tcp(family) for family in (4, 6)]
    report["observationally_complete"] = (all(report["capabilities"].get(name, {}).get("available") for name in STATUS_FIELDS)
        and report["local_attachment"]["available"] and report["docker"]["attachment"]["available"]
        and all(row.get("available") and row.get("child_reaped") and row.get("parent_namespaces_unchanged") for row in report["namespaces"].values())
        and all(row["outcome"] not in ("timeout", "unavailable") for row in report["canaries"]))
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    try:
        root = Path(__file__).resolve().parents[2]
        actual = subprocess.run(["git", "-C", str(root), "rev-parse", "--verify", "HEAD^{commit}"],
                                capture_output=True, text=True, timeout=5, check=True).stdout.strip()
        identity = admission(json.loads(args.plan.read_text()), os.environ, actual, os.geteuid())
    except (OSError, ValueError, TypeError, subprocess.SubprocessError):
        print("browser-container-probe: admission refused; no active probe ran", file=sys.stderr)
        return 2
    try:
        if args.out.exists():
            raise ValueError("output-already-exists")
        report = observe(identity)
        args.out.parent.mkdir(parents=True, exist_ok=True)
        with args.out.open("x") as output:
            json.dump(report, output, sort_keys=True)
            output.write("\n")
    except Exception:
        print("browser-container-probe: observation unavailable", file=sys.stderr)
        return 1
    print("browser-container-probe: observations recorded; no native execution or confinement proven")
    return 0


if __name__ == "__main__":
    sys.exit(main())
