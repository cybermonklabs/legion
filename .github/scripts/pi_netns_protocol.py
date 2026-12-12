"""Scratch-only namespace evidence; no ownership check is proven by this module.

All public records are built here from typed fields. Command output, environment,
paths and exceptions stay private. PID/start ticks follow process-tree.sh; pidfds
close the check-to-signal race rather than replacing the incarnation check.
"""
import errno
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import select
import signal
import socket
import time

REF = "refs/heads/scratch/infra-8856-netns-prototype-85b8b356"
LABEL = "//packages/pi-envoy:bun_test"
CONTROLS = ["--nocache_test_results", "--noremote_accept_cached",
            "--noremote_upload_local_results", "--remote_download_outputs=all"]
ENDPOINTS = {4: "1.1.1.1", 6: "2606:4700:4700::1111"}
REJECT_ERRNOS = {errno.ENETUNREACH, errno.EHOSTUNREACH, errno.EACCES, errno.EPERM, errno.ECONNREFUSED}


class Unsupported(RuntimeError):
    """The caller supplies a source-owned code, never exception/command text."""


def require(condition, code):
    if not condition:
        raise Unsupported(code)


def hashed(value):
    raw = value if isinstance(value, bytes) else json.dumps(value, sort_keys=True, separators=(",", ":")).encode()
    return hashlib.sha256(raw).hexdigest()


def process(pid):
    path = Path(f"/proc/{pid}")
    fields = (path / "stat").read_text().rsplit(") ", 1)[1].split()
    require(fields[0] != "Z", "process-exited")
    return {"pid": int(pid), "parent": int(fields[1]), "start_ticks": int(fields[19]),
            "netns": (path / "ns/net").stat().st_ino}


def live(fd):
    poller = select.poll()
    poller.register(fd, select.POLLIN)
    events = poller.poll(0)
    require(not any(mask & (select.POLLERR | select.POLLNVAL) for _, mask in events), "pidfd-unreadable")
    return not any(mask & (select.POLLIN | select.POLLHUP) for _, mask in events)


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


def control_pass(before, during):
    # A missing route in the baseline, a failed launch and a timeout are unknown.
    return (before.get("outcome") == "connected" and before.get("errno") == 0
            and during.get("outcome") == "rejected" and during.get("errno") in REJECT_ERRNOS
            and before.get("family") == during.get("family"))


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


def canary_identity(row, image, image_id, image_env, mode, name):
    config, host = row["Config"], row["HostConfig"]
    require(row["Image"] == image_id and config["Image"] == image and row["Name"] == "/" + name and
            config.get("Entrypoint") == ["python3"] and config.get("Cmd") == ["-c", "import time; time.sleep(120)"] and
            config.get("User") == "0:0" and config.get("Env") == image_env and
            (config.get("Labels") or {}).get("org.legion.namespace-prototype") == "canary" and
            not row["Mounts"] and host["NetworkMode"] == mode and host["NanoCpus"] == 250000000 and
            host["Memory"] == 134217728 and host["ReadonlyRootfs"] is True and host.get("PidsLimit") == 32 and
            host.get("Privileged") is False and not host.get("Binds") and not host.get("Devices") and
            not host.get("CapAdd") and host.get("CapDrop") == ["ALL"] and not host.get("PidMode") and
            host.get("SecurityOpt") == ["no-new-privileges"], "changed-proof-canary")
    require(isinstance(row["Id"], str) and len(row["Id"]) == 64 and all(c in "0123456789abcdef" for c in row["Id"]),
            "invalid-canary-id")
    return hashed({k: row[k] for k in ("Id", "Created", "Image", "Config", "HostConfig")})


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
