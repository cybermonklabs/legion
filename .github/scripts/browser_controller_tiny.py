#!/usr/bin/env python3
"""The unchanged UID1001 browser job cannot apply host forwarding rules itself."""
import argparse
import ctypes
import fcntl
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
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
MESSAGES = {"begin.json", "active.json", "sample.json", "sampled.json", "stop.json", "done.json"}
STOPPED = False


class Refusal(Exception):
    pass


def require(condition, reason):
    if not condition:
        raise Refusal(reason)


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
                    and not info.st_mode & 0o077 and 0 < info.st_size <= 1048576, "invalid-message-file")
            with os.fdopen(fd, "rb", closefd=False) as stream:
                raw = stream.read(1048577)
            require(len(raw) <= 1048576, "oversized-message")
            return json.loads(raw)
        finally:
            os.close(fd)

    def write(self, name, value):
        require(name in MESSAGES, "invalid-message-name")
        self.current()
        raw = json.dumps(value, sort_keys=True, separators=(",", ":")).encode() + b"\n"
        require(len(raw) <= 1048576, "oversized-message")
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


def host(arguments, netpid=1):
    require(isinstance(netpid, int) and netpid > 0, "invalid-namespace-pid")
    result = subprocess.run(["/usr/bin/nsenter", "--target", "1", "--mount", "--net=/proc/" + str(netpid) + "/ns/net",
                             "--", *arguments], stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=5, check=False)
    require(result.returncode == 0 and len(result.stdout) <= 1048576, "host-tool-unavailable-" + Path(arguments[0]).name)
    return result.stdout.decode("utf-8", errors="strict")


def firewall(family, arguments, check=True):
    return host(["/usr/sbin/iptables" if family == 4 else "/usr/sbin/ip6tables", "-w", "2", "-t", "filter", *arguments])


class OwnedRules:
    def __init__(self, specifications, execute=firewall):
        self.specifications, self.execute = specifications, execute
        self.created, self.attached = set(), set()
        self.appended = {4: [], 6: []}

    def install(self):
        for family, specification in self.specifications.items():
            chain = specification["chain"]
            self.execute(family, ["-N", chain])
            self.created.add(family)
            for rule in specification["rules"]:
                self.execute(family, ["-A", chain, *rule])
                self.appended[family].append(rule)
            self.execute(family, ["-I", "FORWARD", "1", *specification["jump"]])
            self.attached.add(family)

    def verify(self, family):
        specification = self.specifications[family]
        chain = specification["chain"]
        lines = [shlex.split(line) for line in self.execute(family, ["-S", chain]).splitlines() if line]
        expected = [["-N", chain], *[["-A", chain, *rule] for rule in self.appended[family]]]
        require(lines == expected, "owned-chain-changed")
        if family in self.attached:
            self.execute(family, ["-C", "FORWARD", *specification["jump"]])

    def snapshot(self):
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

    def remove(self):
        for family in sorted(self.created):
            self.verify(family)
        self.snapshot()
        for family in sorted(self.created, reverse=True):
            specification = self.specifications[family]
            if family in self.attached:
                self.execute(family, ["-D", "FORWARD", *specification["jump"]])
                self.attached.remove(family)
            self.execute(family, ["-F", specification["chain"]])
            self.appended[family] = []
            self.execute(family, ["-X", specification["chain"]])
        self.created.clear()


def process_identity(pid):
    text = Path("/proc/" + str(pid) + "/stat").read_text()
    return {"pid": pid, "start_ticks": int(text[text.rindex(")") + 2:].split()[19])}


def namespace(pid):
    current = os.stat("/proc/" + str(pid) + "/ns/net")
    return [current.st_dev, current.st_ino]


def runner_identity():
    result = {}
    for path in Path("/proc").iterdir():
        if not path.name.isdigit():
            continue
        try:
            name = (path / "comm").read_text().strip()
            if name in ("Runner.Worker", "Runner.Listener"):
                require(name not in result and namespace(int(path.name)) == namespace(1), "runner-identity-ambiguous")
                result[name] = process_identity(int(path.name))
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
        result[family] = {"outcome": "connected", "address": address}
    return result


def canary_verdict(before, during, after):
    return {"ipv4_transition": [value[4]["outcome"] for value in (before, during, after)] == ["connected", "refused", "connected"],
            "ipv6_blocking_observed": [value[6]["outcome"] for value in (before, during, after)] == ["connected", "refused", "connected"]}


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


def client(plan_path, output):
    root, plan, binding = admitted(plan_path)
    job_id = probe.container_identity(Path("/proc/self/mountinfo").read_text(), Path("/proc/self/cgroup").read_text())
    require(job_id is not None and job_id == os.environ.get("TINY_JOB_CONTAINER_ID"), "job-container-identity-mismatch")
    binding = {**binding, "nonce": secrets.token_hex(32)}
    path = root / channel_name(binding)
    path.mkdir(mode=0o700)
    box = Mailbox(path, 1001)
    report = {"schema": 1, "kind": "browser-controller-tiny", **binding, "native_invoked": False,
              "confinement_proven": False, "dns_confinement_proven": False,
              "dns_limitation": "Docker embedded-DNS daemon-host egress is not covered by forwarded-only rules.",
              "job_container_sha256": probe.hashed(job_id), "later_step": False, "complete": False}
    try:
        report["loopback_before"] = loopback()
        before = canaries("before")
        report["before"] = before
        require(before[4]["outcome"] == "connected", "ipv4-before-not-connected")
        box.write("begin.json", {**binding, "plan": plan, "job_id": job_id, "local": local_network()})
        active = box.wait("active.json", binding, time.monotonic() + 30)
        report["controller_active"] = active
        require(active.get("active") is True, "controller-not-active")
        report["loopback_during"] = loopback()
        during = canaries("during")
        report["during"] = during
        box.write("sample.json", binding)
        report["controller_sample"] = box.wait("sampled.json", binding, time.monotonic() + 8)
    finally:
        try:
            request_stop(box, binding)
            done = box.wait("done.json", binding, time.monotonic() + 12)
            report["controller_done"] = done
            after = canaries("after")
            report["after"] = after
            report["loopback_after"] = loopback()
            if "before" in report and "during" in report:
                report.update(canary_verdict(report["before"], report["during"], after))
            counters = report.get("controller_sample", {}).get("rules", {}).get("4", {}).get("counters", [])
            report["ipv4_reject_counter_observed"] = any(row["target"] == "REJECT" and row["packets"] > 0 for row in counters)
            report["complete"] = bool(report.get("ipv4_transition") and report["ipv4_reject_counter_observed"]
                                      and done.get("cleanup_complete") and done.get("runner_unchanged")
                                      and done.get("failure") is None)
        finally:
            box.close()
            write_report(output, report)
    require(report["complete"], "tiny-observations-incomplete")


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
    _, _, binding = admitted(plan_path)
    report = json.loads(output.read_bytes())
    check_binding(report, binding)
    job_id = probe.container_identity(Path("/proc/self/mountinfo").read_text(), Path("/proc/self/cgroup").read_text())
    require(job_id is not None and job_id == os.environ.get("TINY_JOB_CONTAINER_ID")
            and report.get("job_container_sha256") == probe.hashed(job_id), "runner-job-container-changed")
    report["later_step"] = True
    report["same_job_check_run"] = True
    write_report(output, report)
    require(report.get("complete") is True, "tiny-observations-incomplete")


def service(started, sources):
    environment = {key: os.environ.get("TINY_" + key.removeprefix("GITHUB_"), "")
                   for key in ("GITHUB_SHA", "GITHUB_REF", "GITHUB_EVENT_NAME", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_REPOSITORY")}
    environment["TINY_CHECK_RUN_ID"] = os.environ.get("TINY_CHECK_RUN_ID", "")
    expected = environment_binding(environment, sources)
    workspace = os.environ.get("TINY_HOST_WORKSPACE", "")
    require(os.geteuid() == 0 and os.getpid() != 1, "host-pid-or-root-unavailable")
    require(Path(workspace).is_absolute() and ".." not in Path(workspace).parts, "host-bind-path-unavailable")
    path = Path("/source") / channel_name(expected)
    deadline = started + 900
    while not path.exists() and time.monotonic() < deadline - 45 and not STOPPED:
        time.sleep(0.05)
    box = Mailbox(path, 1001)
    owned = None
    binding = None
    verify_identity = None
    facts = {"schema": 1, "native_invoked": False, "cleanup_complete": False, "runner_unchanged": False,
             "dns_confinement_proven": False, "failure": None}
    try:
        request = box.wait("begin.json", expected, deadline - 45)
        binding = {**expected, "nonce": request["nonce"]}
        admission_environment = {**environment, "LEGION_BROWSER_CONTAINER_PROBE": "true",
                                 "PROBE_PROJECT": "chromium-alone", "GITHUB_JOB": "alone"}
        probe.admission(request.get("plan"), admission_environment, expected["head"], 1001)
        require(HEX64.fullmatch(request.get("job_id", "")), "invalid-job-container-id")
        own_id = probe.container_identity(Path("/proc/self/mountinfo").read_text(), Path("/proc/self/cgroup").read_text())
        require(own_id is not None, "controller-container-identity-unavailable")
        docker_socket = Path("/proc/1/root/var/run/docker.sock")
        def inspect(identity):
            return probe.docker_get(docker_socket, "/containers/" + identity + "/json")
        job, controller = inspect(request["job_id"]), inspect(own_id)
        facts["service_options_observed"] = {key: controller.get("HostConfig", {}).get(key) for key in ("Privileged", "PidMode")}
        controller_networks = controller.get("NetworkSettings", {}).get("Networks", {})
        require(len(controller_networks) == 1, "controller-network-ambiguous")
        network_id = next(iter(controller_networks.values())).get("NetworkID", "")
        require(HEX64.fullmatch(network_id), "invalid-controller-network")
        network = probe.docker_get(docker_socket, "/networks/" + network_id)
        scope = topology(job, controller, network, workspace)
        host_source = Path("/proc/1/root") / workspace.lstrip("/")
        require(os.path.samestat(Path("/source").stat(), host_source.stat()), "host-source-bind-not-equal")
        writable = Mailbox(host_source / channel_name(expected), 1001)
        require(writable.identity == box.identity, "host-mailbox-not-equal")
        box.close()
        box = writable
        local = request.get("local", {})
        require(local.get("namespace") == namespace(scope["job_pid"])
                and local.get("ipv4") == scope["job_addresses"][4]
                and local.get("namespace") != namespace(1), "job-host-network-not-distinct")
        own_before = namespace("self")
        facts["network_namespaces"] = {"controller_before": own_before, "host": namespace(1), "job": local["namespace"]}
        require(own_before != namespace(1) and own_before != local["namespace"], "controller-network-not-distinct")
        with open("/proc/1/ns/net", "rb") as descriptor:
            libc = ctypes.CDLL(None, use_errno=True)
            require(libc.setns(ctypes.c_int(descriptor.fileno()), ctypes.c_int(0x40000000)) == 0, "host-network-entry-refused")
        require(namespace("self") == namespace(1), "controller-host-network-not-equal")
        baseline_runner = runner_identity()
        job_process = process_identity(scope["job_pid"])
        links = json.loads(host(["/usr/sbin/ip", "-j", "-d", "link", "show"]))
        peers = [row for row in links if row.get("ifindex") == local.get("iflink")]
        require(len(peers) == 1 and peers[0].get("link_index") == local.get("index")
                and peers[0].get("master") == scope["bridge"]
                and peers[0].get("linkinfo", {}).get("info_kind") == "veth", "job-veth-identity-unavailable")
        scope["veth"] = peers[0]["ifname"]
        require(INTERFACE.fullmatch(scope["veth"]), "invalid-job-veth")
        job_addresses = json.loads(host(["/usr/sbin/ip", "-j", "address", "show"], netpid=scope["job_pid"]))
        job_interfaces = [row for row in job_addresses if row.get("ifname") != "lo"]
        require(len(job_interfaces) == 1 and job_interfaces[0].get("ifindex") == local.get("index")
                and {row["local"] for row in job_interfaces[0].get("addr_info", []) if row.get("family") == "inet"}
                == {scope["job_addresses"][4]}, "job-kernel-address-mismatch")
        kernel_ipv6 = {str(ipaddress.IPv6Address(row["local"])) for row in job_interfaces[0].get("addr_info", [])
                       if row.get("family") == "inet6"}
        require(kernel_ipv6 == set(local.get("ipv6", [])) and (scope["job_addresses"][6] is None
                or scope["job_addresses"][6] in kernel_ipv6), "job-kernel-ipv6-mismatch")
        routing = {}
        for family in (4, 6):
            routes = json.loads(host(["/usr/sbin/ip", "-j", "-" + str(family), "route", "show"], netpid=scope["job_pid"]))
            routing[family] = {"default_route": any(row.get("dst") == "default" for row in routes),
                               "routes": [{key: row.get(key) for key in ("dst", "gateway", "dev", "type")} for row in routes]}
        bridge_sysctls = {}
        for family, name in ((4, "bridge-nf-call-iptables"), (6, "bridge-nf-call-ip6tables")):
            value = (Path("/proc/1/root/proc/sys/net/bridge") / name).read_text().strip()
            require(value == "1", "bridge-filtering-unavailable-ipv" + str(family))
            bridge_sysctls[family] = int(value)
            host(["/usr/sbin/iptables" if family == 4 else "/usr/sbin/ip6tables", "--version"])
        def revalidate():
            require(namespace("self") == namespace(1) and namespace(scope["job_pid"]) == local["namespace"]
                    and process_identity(scope["job_pid"]) == job_process, "namespace-or-job-identity-changed")
            current_network = probe.docker_get(docker_socket, "/networks/" + network_id)
            current = topology(inspect(scope["job_id"]), inspect(own_id), current_network, workspace)
            require(all(current[key] == scope[key] for key in current), "docker-identity-changed")
            current_link = json.loads(host(["/usr/sbin/ip", "-j", "-d", "link", "show", "dev", scope["veth"]]))
            require(current_link == peers and runner_identity() == baseline_runner, "veth-or-runner-identity-changed")
        verify_identity = revalidate
        revalidate()
        tag = probe.hashed(binding)
        owned = OwnedRules(rule_spec(scope, tag))
        facts.update(binding)
        facts.update({"accepted_options": {"privileged": True, "pid_mode": "host", "requested": "--privileged --pid=host"},
                      "controller_host_netns_equal": True, "job_host_netns_distinct": True,
                      "network_namespaces": {"controller_before": own_before, "controller_during": namespace("self"),
                                             "host": namespace(1), "job": local["namespace"]},
                      "job_routing": routing,
                      "runner": baseline_runner, "scope": {key: value for key, value in scope.items()
                          if key not in ("job_id", "service_id", "network_id")},
                      "job_container_sha256": probe.hashed(scope["job_id"]),
                      "controller_container_sha256": probe.hashed(own_id), "network_sha256": probe.hashed(network_id),
                      "bridge_filtering": bridge_sysctls,
                      "job_kernel_addresses": [{key: row.get(key) for key in ("family", "local", "prefixlen", "scope")}
                                               for row in job_interfaces[0]["addr_info"]],
                      "host_output_touched": False})
        require(box.read("stop.json") is None and time.monotonic() < deadline - 35 and not STOPPED, "stopped-before-install")
        owned.install()
        facts["ipv6_enforced_by_job_veth"] = True
        active_deadline = min(deadline - 5, time.monotonic() + 30)
        box.write("active.json", {**binding, "active": True, **facts, "rules": owned.snapshot()})
        sampled = False
        while time.monotonic() < active_deadline and not STOPPED:
            stop = box.read("stop.json")
            if stop is not None:
                check_binding(stop, binding)
                break
            sample = box.read("sample.json")
            if sample is not None and not sampled:
                check_binding(sample, binding)
                revalidate()
                box.write("sampled.json", {**binding, "rules": owned.snapshot()})
                sampled = True
            time.sleep(0.05)
        else:
            raise Refusal("controller-active-deadline-or-signal")
        require(sampled, "missing-during-observation")
    except Exception as error:
        facts["failure"] = str(error) if isinstance(error, Refusal) else type(error).__name__
    finally:
        try:
            if owned is not None and owned.created:
                verify_identity()
                facts["final_rules"] = owned.snapshot()
                owned.remove()
                facts["cleanup_complete"] = not owned.created and not owned.attached
            if verify_identity is not None:
                verify_identity()
                facts["runner_unchanged"] = True
        except Exception as error:
            facts["cleanup_failure"] = str(error) if isinstance(error, Refusal) else type(error).__name__
        try:
            if binding is not None:
                box.write("done.json", {**facts, **binding})
        except Exception as error:
            facts["report_delivery_failure"] = str(error) if isinstance(error, Refusal) else type(error).__name__
        finally:
            box.close()
        print(json.dumps({"kind": "browser-controller-tiny-lifecycle", **facts}), flush=True)
    return int(facts["failure"] is not None or not facts["cleanup_complete"])


def interrupted(signum, frame):
    global STOPPED
    STOPPED = True


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("client", "stop", "later"))
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--out", type=Path)
    arguments = parser.parse_args()
    try:
        require(arguments.mode == "stop" or arguments.out is not None, "missing-report-path")
        if arguments.mode == "client":
            client(arguments.plan, arguments.out)
        elif arguments.mode == "stop":
            stop_client(arguments.plan)
        else:
            later(arguments.plan, arguments.out)
    except Exception as error:
        reason = str(error) if isinstance(error, Refusal) else type(error).__name__
        print("browser-controller-tiny: refused: " + reason, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    for event in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(event, interrupted)
    sys.exit(main())
