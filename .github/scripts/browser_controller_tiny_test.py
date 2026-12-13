import copy
from contextlib import ExitStack
import errno
import ipaddress
import json
import os
from pathlib import Path
import tempfile
import unittest
import shlex
import socket
import socketserver
import threading
import time
from unittest import mock

import yaml

import browser_controller_tiny as tiny


def topology_fixture():
    job_id, service_id, network_id = "a" * 64, "b" * 64, "c" * 64
    def container(identity, address, pid):
        return {"Id": identity, "Image": tiny.IMAGE_CONFIG,
                "State": {"Running": True, "Pid": pid},
                "Config": {"Image": tiny.IMAGE, "User": "1001", "Entrypoint": ["tail"],
                           "Cmd": ["-f", "/dev/null"], "WorkingDir": "/__w/legion/legion"},
                "HostConfig": {"Privileged": False, "PidMode": "", "IpcMode": "host", "Init": True,
                               "NetworkMode": "fixture"},
                "Mounts": [{"Source": "/home/runner/work", "Destination": "/__w", "RW": True}],
                "NetworkSettings": {"Networks": {"fixture": {"NetworkID": network_id,
                    "IPAddress": address, "IPPrefixLen": 16, "GlobalIPv6Address": "",
                    "GlobalIPv6PrefixLen": 0, "MacAddress": "02:42:ac:12:00:02"}}}}
    job = container(job_id, "172.18.0.2", 250)
    service = container(service_id, "172.18.0.3", 260)
    service["Config"].update(User="", Entrypoint=["/usr/bin/python3"])
    service["HostConfig"].update(Privileged=True, PidMode="host", IpcMode="private", Init=False)
    service["Mounts"] = [{"Source": "/home/runner/work/legion/legion", "Destination": "/source", "RW": False}]
    network = {"Id": network_id, "Driver": "bridge", "EnableIPv6": False,
               "Options": {}, "IPAM": {"Config": [{"Subnet": "172.18.0.0/16", "Gateway": "172.18.0.1"}]},
               "Containers": {job_id: {}, service_id: {}}}
    return job, service, network


class IdentityControls(unittest.TestCase):
    def test_wrong_source_run_ref_or_replayed_nonce_is_refused(self):
        expected = {"head": "1" * 40, "ref": tiny.probe.REF, "run_id": "123", "run_attempt": "1",
                    "event": "workflow_dispatch", "check_run_id": "456",
                    "sources": {"controller": "2" * 64, "probe": "3" * 64}}
        request = {**expected, "nonce": "4" * 64}
        tiny.check_binding(request, expected)
        for key, value in (("head", "5" * 40), ("ref", "refs/heads/main"), ("run_id", "124"),
                           ("run_attempt", "2"), ("check_run_id", "457"), ("sources", {}), ("event", "pull_request")):
            with self.subTest(key=key), self.assertRaises(tiny.Refusal):
                tiny.check_binding({**request, key: value}, expected)
        with self.assertRaises(tiny.Refusal):
            tiny.check_binding(request, {**expected, "nonce": "6" * 64})

    def test_topology_binds_two_distinct_containers_and_original_job_options(self):
        job, service, network = topology_fixture()
        result = tiny.topology(job, service, network, "/home/runner/work/legion/legion")
        self.assertEqual(result["subnets"], {4: ["172.18.0.0/16"], 6: []})
        self.assertEqual(result["job_addresses"], {4: "172.18.0.2", 6: None})
        for change in (lambda j, s, n: j["HostConfig"].update(Privileged=True),
                       lambda j, s, n: j["Config"].update(User="0"),
                       lambda j, s, n: j["HostConfig"].update(IpcMode="private"),
                       lambda j, s, n: j["HostConfig"].update(Init=False),
                       lambda j, s, n: s["HostConfig"].update(PidMode=""),
                       lambda j, s, n: s["HostConfig"].update(Privileged=False),
                       lambda j, s, n: s["Mounts"][0].update(RW=True),
                       lambda j, s, n: n["Containers"].update({"d" * 64: {}}),
                       lambda j, s, n: j["NetworkSettings"]["Networks"]["fixture"].update(IPAddress="192.0.2.2")):
            j, s, n = copy.deepcopy((job, service, network))
            change(j, s, n)
            with self.assertRaises(tiny.Refusal):
                tiny.topology(j, s, n, "/home/runner/work/legion/legion")

    def test_unrouted_ipv6_never_counts_as_blocking(self):
        before = {4: {"outcome": "connected"}, 6: {"outcome": "unrouted", "errno": errno.ENETUNREACH}}
        during = {4: {"outcome": "refused"}, 6: {"outcome": "unrouted", "errno": errno.ENETUNREACH}}
        after = copy.deepcopy(before)
        result = tiny.canary_verdict(before, during, after)
        self.assertTrue(result["ipv4_transition"])
        self.assertFalse(result["ipv6_blocking_observed"])
        during[4]["outcome"] = "timeout"
        self.assertFalse(tiny.canary_verdict(before, during, after)["ipv4_transition"])


class RuleControls(unittest.TestCase):
    def setUp(self):
        self.scope = {"bridge": "br-cccccccccccc", "veth": "veth0123", "job_addresses": {4: "172.18.0.2", 6: None},
                      "subnets": {4: ["172.18.0.0/16"], 6: []}}
        self.rules = tiny.rule_spec(self.scope, "1" * 64)

    def test_only_own_network_is_returned_and_existing_outside_tcp_is_rejected(self):
        for family, spec in self.rules.items():
            self.assertIn("--physdev-in", spec["jump"])
            self.assertEqual(spec["jump"][spec["jump"].index("--physdev-in") + 1], "veth0123")
            self.assertNotIn("OUTPUT", spec["jump"])
            self.assertNotIn("ESTABLISHED", json.dumps(spec))
            for destination in ("1.1.1.1", "10.0.0.1", "192.168.0.1") if family == 4 else ("2606:4700:4700::1111", "fd00::1"):
                outcome = None
                for rule in spec["rules"]:
                    if "-d" in rule and ipaddress.ip_address(destination) not in ipaddress.ip_network(rule[rule.index("-d") + 1]):
                        continue
                    outcome = rule[rule.index("-j") + 1]
                    break
                self.assertEqual(outcome, "REJECT")
            self.assertEqual(spec["rules"][-1], ["-j", "DROP"])
        self.assertEqual(self.rules[4]["rules"][0], ["-d", "172.18.0.0/16", "-j", "RETURN"])
        self.assertEqual(self.rules[6]["rules"][0], ["-p", "tcp", "-j", "REJECT", "--reject-with", "tcp-reset"])

    def test_wrong_family_or_broad_subnet_cannot_create_a_rule(self):
        for subnet in ("0.0.0.0/0", "::/0", "10.0.0.0/8"):
            scope = copy.deepcopy(self.scope)
            scope["subnets"][4] = [subnet]
            with self.assertRaises(tiny.Refusal):
                tiny.rule_spec(scope, "1" * 64)

    def test_cleanup_refuses_changed_owned_rules_before_any_delete(self):
        calls = []
        def firewall(family, arguments, check=True):
            calls.append((family, arguments))
            if arguments[:1] == ["-S"]:
                return "-N " + arguments[1] + "\n-A " + arguments[1] + " -j ACCEPT\n"
            return ""
        owned = tiny.OwnedRules(self.rules, firewall)
        owned.created = {4, 6}
        owned.attached = {4, 6}
        with self.assertRaises(tiny.Refusal):
            owned.remove()
        self.assertTrue(all(arguments[0] == "-S" for _, arguments in calls))
        self.assertEqual(owned.attached, {4, 6})

    def test_partial_install_failure_remembers_only_successful_ownership(self):
        def firewall(family, arguments, check=True):
            if family == 6 and arguments[0] == "-N":
                raise tiny.Refusal("fixture-collision")
            return ""
        owned = tiny.OwnedRules(self.rules, firewall)
        with self.assertRaises(tiny.Refusal):
            owned.install()
        self.assertEqual(owned.created, {4})
        self.assertEqual(owned.attached, {4})

    def test_successful_cleanup_removes_only_exact_owned_forward_jumps(self):
        chains, jumps, commands = {}, set(), []
        def firewall(family, arguments, check=True):
            commands.append((family, arguments))
            operation, chain = arguments[:2]
            key = family, chain
            if operation == "-N":
                chains[key] = []
            elif operation == "-A":
                chains[key].append(arguments[2:])
            elif operation == "-I":
                self.assertEqual(arguments[1:3], ["FORWARD", "1"])
                jumps.add((family, tuple(arguments[3:])))
            elif operation == "-C":
                self.assertIn((family, tuple(arguments[2:])), jumps)
            elif operation == "-S":
                return "\n".join(["-N " + chain, *[shlex.join(["-A", chain, *rule]) for rule in chains[key]]])
            elif operation == "-L":
                return "Chain " + chain + " (1 references)\nnum pkts bytes target\n" + "\n".join(
                    str(index + 1) + " 2 80 " + rule[rule.index("-j") + 1] for index, rule in enumerate(chains[key]))
            elif operation == "-D":
                self.assertEqual(chain, "FORWARD")
                jumps.remove((family, tuple(arguments[2:])))
            elif operation == "-F":
                chains[key] = []
            elif operation == "-X":
                self.assertEqual(chains.pop(key), [])
            else:
                self.fail("unexpected firewall operation")
            return ""
        owned = tiny.OwnedRules(self.rules, firewall)
        owned.install()
        owned.remove()
        self.assertEqual((chains, jumps, owned.created, owned.attached), ({}, set(), set(), set()))
        self.assertTrue(all("OUTPUT" not in arguments for _, arguments in commands))


class BootstrapControls(unittest.TestCase):
    def test_mismatched_existing_source_never_executes_or_waits_for_replacement(self):
        root = Path(__file__).resolve().parents[2]
        workflow = yaml.safe_load((root / ".github/workflows/dispatch-browser.yaml").read_text())
        command = shlex.split(workflow["jobs"]["alone"]["services"]["tiny-controller"]["command"])
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary)
            (source / "browser_container_probe.py").write_text("raise AssertionError('unbound source executed')\n")
            with mock.patch("pathlib.Path", return_value=source), mock.patch("time.sleep", side_effect=AssertionError("mismatch retried")):
                with self.assertRaises(SystemExit) as refused:
                    exec(compile(command[4], "<documented-service-command>", "exec"), {})
            self.assertEqual(str(refused.exception), "browser-controller-tiny: source binding refused")


class MailboxControls(unittest.TestCase):
    def test_symlink_or_replaced_mailbox_refuses_without_writing_elsewhere(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            target = root / "outside"
            target.mkdir()
            (root / "channel").symlink_to(target, target_is_directory=True)
            with self.assertRaises(tiny.Refusal):
                tiny.Mailbox(root / "channel", os.geteuid())
            self.assertEqual(list(target.iterdir()), [])

    def test_exclusive_messages_do_not_overwrite_prior_signals(self):
        with tempfile.TemporaryDirectory() as temporary:
            box = tiny.Mailbox(Path(temporary), os.geteuid())
            try:
                box.write("stop.json", {"nonce": "1" * 64})
                with self.assertRaises(FileExistsError):
                    box.write("stop.json", {"nonce": "2" * 64})
                self.assertEqual(box.read("stop.json"), {"nonce": "1" * 64})
            finally:
                box.close()


class UnixHTTPServer:
    def __init__(self, path, identity):
        self.requests, self.errors = [], []
        owner = self
        class Handler(socketserver.BaseRequestHandler):
            def handle(self):
                try:
                    self.request.settimeout(2)
                    request = b""
                    while b"\r\n\r\n" not in request and len(request) < 4096:
                        part = self.request.recv(4096 - len(request))
                        if not part:
                            break
                        request += part
                    owner.requests.append(request)
                    accepted = request.startswith(b"GET /identity HTTP/1.1\r\n")
                    body = json.dumps({"server": identity} if accepted else {"error": "wrong-endpoint"}).encode()
                    status = b"200 OK" if accepted else b"404 Not Found"
                    self.request.sendall(b"HTTP/1.1 " + status + b"\r\nContent-Length: "
                                         + str(len(body)).encode() + b"\r\nConnection: close\r\n\r\n" + body)
                except Exception as error:
                    owner.errors.append(error)
        self.server = socketserver.UnixStreamServer(str(path), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, kind, value, traceback):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(2)
        if kind is None and (self.thread.is_alive() or self.errors):
            raise AssertionError("Unix HTTP fixture did not finish cleanly")


class RootedSocketControls(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.base = Path(temporary.name)
        self.root = self.base / "root"
        (self.root / "var").mkdir(parents=True)
        (self.root / "run").mkdir()

    def resolve(self):
        endpoint, evidence = tiny.docker_surface(tiny.Diagnostics(), root_path=self.root)
        if endpoint is not None:
            self.addCleanup(endpoint.close)
        return endpoint, evidence

    def test_relative_link_reaches_a_real_unix_http_server_with_hashed_inventory(self):
        (self.root / "var/run").symlink_to("../run")
        with UnixHTTPServer(self.root / "run/docker.sock", "inside") as server:
            endpoint, evidence = self.resolve()
            self.assertIsNotNone(endpoint)
            self.assertEqual(tiny.probe.docker_get(endpoint, "/identity"), {"server": "inside"})
            self.assertEqual(len(server.requests), 1)
            self.assertTrue(evidence["available"])
            self.assertEqual(evidence["outcome"], "socket")
            self.assertEqual(len(evidence["links"]), 1)
            link = evidence["links"][0]
            self.assertEqual(link["path_sha256"], tiny.probe.hashed("/var/run"))
            self.assertEqual(link["target_sha256"], tiny.probe.hashed("../run"))
            self.assertEqual(link["relation"], "relative")
            self.assertEqual(link["target_path_sha256"], tiny.probe.hashed("/run"))
            target = (self.root / "run").stat()
            self.assertEqual(link["target_identity_sha256"],
                             tiny.probe.hashed([target.st_dev, target.st_ino, tiny.stat.S_IFDIR]))
            self.assertRegex(link["identity_sha256"], r"^[0-9a-f]{64}$")
            self.assertRegex(evidence["socket"]["identity_sha256"], r"^[0-9a-f]{64}$")
            encoded = json.dumps(evidence)
            for value in (str(self.base), "../run", "/var/run", "/run/docker.sock"):
                self.assertNotIn(value, encoded)

    def test_final_socket_link_records_the_selected_target_identity(self):
        (self.root / "var/run").symlink_to("../run")
        (self.root / "run/docker.sock").symlink_to("selected.sock")
        with UnixHTTPServer(self.root / "run/selected.sock", "inside"):
            endpoint, evidence = self.resolve()
            self.assertIsNotNone(endpoint)
            self.assertEqual(tiny.probe.docker_get(endpoint, "/identity"), {"server": "inside"})
            self.assertEqual(len(evidence["links"]), 2)
            link = evidence["links"][1]
            self.assertEqual(link["path_sha256"], tiny.probe.hashed("/run/docker.sock"))
            self.assertEqual(link["target_sha256"], tiny.probe.hashed("selected.sock"))
            self.assertEqual(link["target_identity_sha256"], evidence["socket"]["identity_sha256"])
            self.assertEqual(link["target_path_sha256"], tiny.probe.hashed("/run/selected.sock"))

    def test_absolute_link_uses_fd_root_despite_a_conflicting_process_root_socket(self):
        outside = self.base / "outside"
        outside.mkdir()
        inside = self.root / str(outside).lstrip("/")
        inside.mkdir(parents=True)
        (self.root / "var/run").symlink_to(outside)
        with UnixHTTPServer(inside / "docker.sock", "inside") as selected, \
                UnixHTTPServer(outside / "docker.sock", "outside") as rejected:
            endpoint, evidence = self.resolve()
            self.assertIsNotNone(endpoint)
            self.assertEqual(tiny.probe.docker_get(endpoint, "/identity"), {"server": "inside"})
            self.assertEqual(len(selected.requests), 1)
            self.assertEqual(rejected.requests, [])
            self.assertEqual(evidence["links"][0]["relation"], "absolute")
            self.assertEqual(evidence["links"][0]["target_sha256"], tiny.probe.hashed(str(outside)))
            self.assertNotIn(str(outside), json.dumps(evidence))

    def test_parent_traversal_clamps_at_root_instead_of_connecting_outside(self):
        outside = self.base / "run"
        outside.mkdir()
        (self.root / "var/run").symlink_to("../../run")
        with UnixHTTPServer(self.root / "run/docker.sock", "inside") as selected, \
                UnixHTTPServer(outside / "docker.sock", "outside") as rejected:
            endpoint, evidence = self.resolve()
            self.assertIsNotNone(endpoint)
            self.assertEqual(tiny.probe.docker_get(endpoint, "/identity"), {"server": "inside"})
            self.assertEqual(len(selected.requests), 1)
            self.assertEqual(rejected.requests, [])
            self.assertEqual(evidence["parent_clamps"], 1)

    def test_link_cycle_stops_with_errno_and_bounded_hashed_inventory(self):
        (self.root / "var/run").symlink_to("run")
        endpoint, evidence = self.resolve()
        self.assertIsNone(endpoint)
        self.assertIsNone(evidence["present"])
        self.assertEqual(evidence["outcome"], "error")
        self.assertEqual(evidence["failure"]["errno"], errno.ELOOP)
        self.assertEqual(evidence["failure"]["stage"], "docker-socket-link-bound")
        self.assertEqual(evidence["failure"]["source_path"], "/proc/1/root/var/run/docker.sock")
        self.assertEqual(len(evidence["links"]), 41)
        self.assertNotIn(str(self.base), json.dumps(evidence))

    def test_forty_links_reach_the_selected_socket(self):
        (self.root / "var/run").symlink_to("link0")
        for index in range(39):
            target = "link" + str(index + 1) if index < 38 else "../run"
            (self.root / "var" / ("link" + str(index))).symlink_to(target)
        with UnixHTTPServer(self.root / "run/docker.sock", "inside"):
            endpoint, evidence = self.resolve()
            self.assertIsNotNone(endpoint)
            self.assertEqual(tiny.probe.docker_get(endpoint, "/identity"), {"server": "inside"})
            self.assertEqual(len(evidence["links"]), 40)

    def test_forty_first_link_is_observed_but_not_followed(self):
        (self.root / "var/run").symlink_to("link0")
        for index in range(40):
            target = "link" + str(index + 1) if index < 39 else "../run"
            (self.root / "var" / ("link" + str(index))).symlink_to(target)
        with UnixHTTPServer(self.root / "run/docker.sock", "inside") as server:
            endpoint, evidence = self.resolve()
            self.assertIsNone(endpoint)
            self.assertEqual(evidence["failure"]["errno"], errno.ELOOP)
            self.assertEqual(len(evidence["links"]), 41)
            self.assertFalse(evidence["links"][-1]["followed"])
            self.assertIsNone(evidence["links"][-1]["target_identity_sha256"])
            self.assertEqual(server.requests, [])

    def test_missing_and_non_socket_endpoints_are_distinct_and_never_used(self):
        (self.root / "var/run").symlink_to("../run")
        with mock.patch.object(tiny.probe, "docker_get", side_effect=AssertionError("invalid endpoint used")):
            endpoint, missing = self.resolve()
            self.assertIsNone(endpoint)
            self.assertFalse(missing["present"])
            self.assertEqual(missing["outcome"], "absent")
            self.assertEqual(missing["failure"]["errno"], errno.ENOENT)
            self.assertEqual(missing["failure"]["stage"], "docker-socket-component-open")
            self.assertEqual(len(missing["links"]), 1)
            (self.root / "run/docker.sock").write_text("not a socket")
            endpoint, regular = self.resolve()
            self.assertIsNone(endpoint)
            self.assertTrue(regular["present"])
            self.assertFalse(regular["is_socket"])
            self.assertEqual(regular["outcome"], "non-socket")
            (self.root / "run/docker.sock").unlink()
            (self.root / "run/docker.sock").mkdir()
            endpoint, directory = self.resolve()
            self.assertIsNone(endpoint)
            self.assertTrue(directory["present"])
            self.assertFalse(directory["is_socket"])
            self.assertEqual(directory["outcome"], "non-socket")
            (self.root / "var/run").unlink()
            (self.root / "var/run").write_text("not a directory")
            endpoint, intermediate = self.resolve()
            self.assertIsNone(endpoint)
            self.assertIsNone(intermediate["present"])
            self.assertEqual(intermediate["outcome"], "error")
            self.assertEqual(intermediate["failure"]["errno"], errno.ENOTDIR)

    def test_missing_root_does_not_claim_the_socket_is_absent(self):
        endpoint, evidence = tiny.docker_surface(tiny.Diagnostics(), root_path=self.base / "missing-root")
        self.assertIsNone(endpoint)
        self.assertIsNone(evidence["present"])
        self.assertEqual(evidence["outcome"], "error")
        self.assertEqual(evidence["failure"]["errno"], errno.ENOENT)
        self.assertEqual(evidence["failure"]["stage"], "docker-root-open")
        self.assertEqual(evidence["failure"]["source_path"], "/proc/1/root")
        self.assertNotIn(str(self.base), json.dumps(evidence))

    def test_socket_and_root_remain_pinned_after_paths_are_replaced(self):
        link = self.root / "var/run"
        link.symlink_to("../run")
        original = self.root / "run/docker.sock"
        outside = self.base / "outside"
        outside.mkdir()
        with UnixHTTPServer(original, "selected") as selected, \
                UnixHTTPServer(outside / "docker.sock", "outside") as rejected:
            endpoint, evidence = self.resolve()
            self.assertIsNotNone(endpoint)
            original.rename(self.root / "run/retained.sock")
            link.unlink()
            link.symlink_to(outside)
            with UnixHTTPServer(original, "replacement") as replacement:
                self.root.rename(self.base / "moved-root")
                self.assertEqual(tiny.probe.docker_get(endpoint, "/identity"), {"server": "selected"})
                self.assertEqual(len(selected.requests), 1)
                self.assertEqual(rejected.requests, [])
                self.assertEqual(replacement.requests, [])
                self.assertTrue(evidence["available"])

    def test_owned_descriptors_close_after_success_absence_cycle_and_readlink_error(self):
        link = self.root / "var/run"
        link.symlink_to("../run")
        opened = set()
        real_open, real_close, real_readlink = os.open, os.close, os.readlink
        def track_open(*args, **kwargs):
            descriptor = real_open(*args, **kwargs)
            opened.add(descriptor)
            return descriptor
        def track_close(descriptor):
            real_close(descriptor)
            opened.discard(descriptor)
        with UnixHTTPServer(self.root / "run/docker.sock", "inside"), \
                mock.patch.object(tiny.os, "open", side_effect=track_open), \
                mock.patch.object(tiny.os, "close", side_effect=track_close):
            endpoint, evidence = self.resolve()
            self.assertIsNotNone(endpoint)
            self.assertEqual(len(opened), 1)
            descriptors = tuple(opened)
            endpoint.close()
            endpoint.close()
            self.assertEqual(opened, set())
            for descriptor in descriptors:
                with self.assertRaises(OSError) as closed:
                    os.fstat(descriptor)
                self.assertEqual(closed.exception.errno, errno.EBADF)
            with self.assertRaises(OSError) as closed:
                str(endpoint)
            self.assertEqual(closed.exception.errno, errno.EBADF)
            (self.root / "run/docker.sock").unlink()
            for target in ("../missing", "run"):
                link.unlink()
                link.symlink_to(target)
                endpoint, evidence = self.resolve()
                self.assertIsNone(endpoint)
                self.assertEqual(opened, set())
            link.unlink()
            link.symlink_to("../run")
            def unsupported(path, *args, **kwargs):
                if path == "":
                    raise OSError(errno.EOPNOTSUPP, "unsupported fixture readlinkat")
                return real_readlink(path, *args, **kwargs)
            with mock.patch.object(tiny.os, "readlink", side_effect=unsupported):
                endpoint, evidence = self.resolve()
            self.assertIsNone(endpoint)
            self.assertIsNone(evidence["present"])
            self.assertEqual(evidence["failure"]["errno"], errno.EOPNOTSUPP)
            self.assertEqual(evidence["failure"]["stage"], "docker-socket-link-read")
            self.assertEqual(len(evidence["links"]), 1)
            self.assertIsNone(evidence["links"][0]["target_sha256"])
            self.assertIsNone(evidence["links"][0]["relation"])
            self.assertEqual(opened, set())

    def test_pid1_preflight_refusal_closes_an_already_resolved_socket(self):
        (self.root / "var/run").symlink_to("../run")
        diagnostic, facts, resolved = tiny.Diagnostics(), {}, []
        surface = tiny.docker_surface
        def resolve(current):
            endpoint, evidence = surface(current, root_path=self.root)
            resolved.append(endpoint)
            return endpoint, evidence
        namespace_file = mock.mock_open()
        namespace_file.return_value.fileno.return_value = 17
        libc = mock.Mock()
        libc.setns.return_value = -1
        with UnixHTTPServer(self.root / "run/docker.sock", "inside") as server, \
                mock.patch.object(tiny, "docker_surface", side_effect=resolve), \
                mock.patch("builtins.open", namespace_file), \
                mock.patch.object(tiny.ctypes, "CDLL", return_value=libc), \
                mock.patch.object(tiny.ctypes, "get_errno", return_value=errno.EPERM), \
                mock.patch.object(tiny, "namespace", side_effect=lambda pid, kind="net": [5, 8 if pid == "self" else 9]), \
                mock.patch.object(tiny, "firewall", side_effect=AssertionError("unentered namespace read")), \
                mock.patch.object(tiny.OwnedRules, "install", side_effect=AssertionError("unentered namespace mutated")):
            with self.assertRaises(OSError) as refused:
                tiny.read_only_preflight(diagnostic, facts, {"host_init_relation_verified": True})
            self.assertEqual(diagnostic.describe(refused.exception)["stage"], "pid1-network-entry")
            self.assertTrue(facts["docker_socket"]["available"])
            self.assertEqual(len(resolved), 1)
            with self.assertRaises(OSError) as closed:
                str(resolved[0])
            self.assertEqual(closed.exception.errno, errno.EBADF)
            self.assertEqual(server.requests, [])
            self.assertNotIn("forward_before", facts)


class DiagnosticControls(unittest.TestCase):
    def test_failure_retains_stage_errno_and_source_template_not_host_values(self):
        diagnostic = tiny.Diagnostics()
        def denied():
            raise PermissionError(errno.EACCES, "private credential", "/private/host/path")
        with self.assertRaises(PermissionError) as refused:
            diagnostic.run("pid1-network-open", "pid1-net", denied)
        observed = diagnostic.describe(refused.exception)
        self.assertEqual(observed["stage"], "pid1-network-open")
        self.assertEqual(observed["exception"], "PermissionError")
        self.assertEqual(observed["errno"], errno.EACCES)
        self.assertEqual(observed["source_path"], "/proc/1/ns/net")
        self.assertNotIn("private", json.dumps(observed))

    def test_matching_pid_namespace_without_init_evidence_is_not_host_placement(self):
        texts = {
            "/proc/self/status": "CapEff:\t0000000000200000\nCapPrm:\t0000000000200000\nSeccomp:\t2\nNSpid:\t7\n",
            "/proc/1/status": "Name:\tpython3\nPPid:\t0\nNSpid:\t1\n",
            "/proc/1/comm": "python3\n",
        }
        def read_text(path, *args, **kwargs):
            return texts[str(path)]
        with mock.patch.object(Path, "read_text", read_text), \
                mock.patch.object(tiny.os, "readlink", return_value="/private/python3"), \
                mock.patch.object(tiny, "namespace", return_value=[19, 23]), \
                mock.patch.object(tiny.os, "getpid", return_value=7), \
                mock.patch.object(tiny.os, "geteuid", return_value=0), \
                mock.patch.object(tiny, "runner_identity", side_effect=tiny.Refusal("runner-identity-unavailable")):
            observed, runner = tiny.self_observation(tiny.Diagnostics())
        self.assertTrue(observed["pid_namespace_equal"])
        self.assertFalse(observed["host_init_relation_verified"])
        self.assertEqual(observed["capabilities"]["CapEff"]["value"], 2097152)
        self.assertEqual(observed["capabilities"]["Seccomp"]["value"], 2)
        self.assertIsNone(runner)
        self.assertNotIn("/private/python3", json.dumps(observed))
        self.assertNotIn("[19, 23]", json.dumps(observed))

    def test_missing_socket_still_reads_pid1_forwarding_without_api_or_mutation(self):
        diagnostic, facts, operations = tiny.Diagnostics(), {}, []
        entered = [False]
        namespace_file = mock.mock_open()
        namespace_file.return_value.fileno.return_value = 17
        libc = mock.Mock()
        def setns(*arguments):
            entered[0] = True
            return 0
        libc.setns.side_effect = setns
        def ns(pid, kind="net"):
            return [5, 9] if pid == 1 or entered[0] else [5, 8]
        def forward(family, arguments, check=True):
            operations.append((family, arguments))
            if arguments == ["-S", "FORWARD"]:
                return "-P FORWARD DROP\n-A FORWARD -i private-bridge -j private-chain\n"
            if arguments == ["-L", "FORWARD", "-n", "-v", "-x", "--line-numbers"]:
                return "Chain FORWARD (policy DROP 0 packets, 0 bytes)\nnum pkts bytes target\n1 13 170 private-chain all -- * * 0.0.0.0/0 0.0.0.0/0\n"
            self.fail("preflight attempted a mutation")
        surface = tiny.docker_surface
        with tempfile.TemporaryDirectory() as temporary, \
                mock.patch.object(tiny, "docker_surface", side_effect=lambda current: surface(current, root_path=temporary)), \
                mock.patch("builtins.open", namespace_file), \
                mock.patch.object(tiny.ctypes, "CDLL", return_value=libc), \
                mock.patch.object(tiny, "namespace", side_effect=ns), \
                mock.patch.object(tiny, "firewall", side_effect=forward), \
                mock.patch.object(tiny.probe, "docker_get", side_effect=AssertionError("absent socket used")), \
                mock.patch.object(tiny.OwnedRules, "install", side_effect=AssertionError("preflight installed rules")):
            with self.assertRaises(tiny.Refusal) as refused:
                tiny.read_only_preflight(diagnostic, facts, {"host_init_relation_verified": True})
        self.assertTrue(entered[0])
        self.assertFalse(facts["docker_socket"]["present"])
        self.assertEqual(facts["docker_socket"]["failure"]["errno"], errno.ENOENT)
        self.assertEqual(diagnostic.describe(refused.exception)["stage"], "job-identity")
        self.assertEqual(facts["forward_before"][4]["counters"][0]["packets"], 13)
        self.assertEqual({family for family, _ in operations}, {4, 6})
        self.assertNotIn("private-chain", json.dumps(facts))
        self.assertNotIn("private-bridge", json.dumps(facts))

    def test_unenterable_pid1_network_stops_before_forward_reads_or_rules(self):
        diagnostic, facts = tiny.Diagnostics(), {}
        namespace_file = mock.mock_open()
        namespace_file.return_value.fileno.return_value = 17
        libc = mock.Mock()
        libc.setns.return_value = -1
        surface = tiny.docker_surface
        with tempfile.TemporaryDirectory() as temporary, \
                mock.patch.object(tiny, "docker_surface", side_effect=lambda current: surface(current, root_path=temporary)), \
                mock.patch("builtins.open", namespace_file), \
                mock.patch.object(tiny.ctypes, "CDLL", return_value=libc), \
                mock.patch.object(tiny.ctypes, "get_errno", return_value=errno.EPERM), \
                mock.patch.object(tiny, "namespace", side_effect=lambda pid, kind="net": [5, 8 if pid == "self" else 9]), \
                mock.patch.object(tiny, "firewall", side_effect=AssertionError("unentered namespace read")), \
                mock.patch.object(tiny.OwnedRules, "install", side_effect=AssertionError("unentered namespace mutated")):
            with self.assertRaises(OSError) as refused:
                tiny.read_only_preflight(diagnostic, facts, {"host_init_relation_verified": False})
        failure = diagnostic.describe(refused.exception)
        self.assertEqual(failure["stage"], "pid1-network-entry")
        self.assertEqual(failure["errno"], errno.EPERM)
        self.assertEqual(failure["source_path"], "/proc/1/ns/net")
        self.assertNotIn("forward_before", facts)

    def test_public_rule_projection_hides_addresses_interfaces_and_chain_names(self):
        rules = tiny.rule_spec({"bridge": "private-bridge", "veth": "private-veth",
                                "job_addresses": {4: "192.0.2.17", 6: None},
                                "subnets": {4: ["192.0.2.0/24"], 6: []}}, "1" * 64)
        for specification in rules.values():
            specification.update(references=1, counters=[
                {"index": index + 1, "packets": 3, "bytes": 180, "target": rule[rule.index("-j") + 1]}
                for index, rule in enumerate(specification["rules"])])
        projected = tiny.public_rules(rules)
        self.assertEqual(projected[4]["counters"][0]["packets"], 3)
        self.assertEqual(projected[4]["counters"][1]["target_sha256"], tiny.probe.hashed("REJECT"))
        encoded = json.dumps(projected)
        for value in ("private-bridge", "private-veth", "192.0.2.17", "192.0.2.0/24", "BCT4_"):
            self.assertNotIn(value, encoded)

    def test_unavailable_controller_identity_uses_no_api_or_alternate_surface(self):
        diagnostic = tiny.Diagnostics()
        paths = []
        def missing_identity(path, *args, **kwargs):
            paths.append(str(path))
            return ""
        with mock.patch.object(Path, "read_text", missing_identity), \
                mock.patch.object(tiny.probe, "docker_get", side_effect=AssertionError("unidentified API lookup")), \
                mock.patch.object(tiny.OwnedRules, "install", side_effect=AssertionError("unidentified rule mutation")):
            with self.assertRaises(tiny.Refusal) as refused:
                tiny.controller_identity(diagnostic)
        self.assertEqual(paths, ["/proc/self/mountinfo", "/proc/self/cgroup"])
        self.assertEqual(diagnostic.describe(refused.exception)["stage"], "controller-container-identity")

    def test_uncertain_attach_is_not_reported_as_no_rules_installed(self):
        rules = tiny.rule_spec({"bridge": "br-fixture", "veth": "veth-fixture",
                                "job_addresses": {4: "192.0.2.17", 6: None},
                                "subnets": {4: ["192.0.2.0/24"], 6: []}}, "2" * 64)
        def uncertain(family, arguments, check=True):
            if arguments[0] == "-I":
                raise TimeoutError(errno.ETIMEDOUT, "private command line")
            return ""
        owned = tiny.OwnedRules(rules, uncertain)
        self.assertEqual(tiny.rule_state(owned)["rules_installed"], False)
        with self.assertRaises(TimeoutError):
            owned.install()
        observed = tiny.rule_state(owned)
        self.assertIsNone(observed["rules_installed"])
        self.assertTrue(observed["installation_uncertain"])
        self.assertTrue(observed["rule_mutation_attempted"])

    def test_forward_equality_requires_both_independently_available_families(self):
        before = {4: {"available": True, "configuration_sha256": "1" * 64},
                  6: {"available": True, "configuration_sha256": "2" * 64}}
        self.assertTrue(tiny.same_forward_configuration(before, copy.deepcopy(before)))
        for after in ({}, {4: before[4]}, {4: before[4], 6: {"available": False}},
                      {4: before[4], 6: {"available": True, "configuration_sha256": "3" * 64}}):
            self.assertFalse(tiny.same_forward_configuration(before, after))


class BridgeDiagnosticControls(unittest.TestCase):
    def test_absent_and_disabled_settings_reach_independent_rule_prerequisites(self):
        real_read = Path.read_text
        for values in ((None, None), ("0", "0"), (None, "1"), ("1", None)):
            with self.subTest(values=values), tempfile.TemporaryDirectory() as temporary:
                paths = {family: Path(temporary) / str(family) for family in (4, 6)}
                for family, value in zip((4, 6), values):
                    if value is not None:
                        paths[family].write_text(value + "\n")
                reads, verified, facts = [], [], {}
                def read_setting(path, *args, **kwargs):
                    family = {tiny.SOURCE_PATHS["bridge4"]: 4, tiny.SOURCE_PATHS["bridge6"]: 6}[str(path)]
                    reads.append(family)
                    return real_read(paths[family], *args, **kwargs)
                def verify_identity():
                    job, controller, network = topology_fixture()
                    scope = tiny.topology(job, controller, network, "/home/runner/work/legion/legion")
                    scope["veth"] = "veth-fixture"
                    verified.append(scope)
                with mock.patch.object(Path, "read_text", read_setting):
                    tiny.rule_preflight(tiny.Diagnostics(), facts, verify_identity)
                self.assertEqual(reads, [4, 6])
                self.assertEqual(len(verified), 1)
                self.assertEqual(set(tiny.rule_spec(verified[0], "1" * 64)), {4, 6})
                for family, value in zip((4, 6), values):
                    observed = facts["bridge_filtering"][family]
                    self.assertEqual(observed["present"], value is not None)
                    self.assertEqual(observed["value"], int(value) if value is not None else None)
                    self.assertEqual(observed["source_path"], tiny.SOURCE_PATHS["bridge" + str(family)])
                    if value is None:
                        self.assertEqual(observed["failure"]["errno"], errno.ENOENT)

    def test_unknown_read_and_value_still_record_both_without_host_value_leaks(self):
        reads, facts = [], {}
        def read_setting(path, *args, **kwargs):
            reads.append(str(path))
            if str(path) == tiny.SOURCE_PATHS["bridge4"]:
                raise PermissionError(errno.EACCES, "private resolver credential", "/private/host/path")
            return "private-unrecognized-value\n"
        with mock.patch.object(Path, "read_text", read_setting):
            tiny.rule_preflight(tiny.Diagnostics(), facts, lambda: None)
        self.assertEqual(reads, [tiny.SOURCE_PATHS["bridge4"], tiny.SOURCE_PATHS["bridge6"]])
        self.assertIsNone(facts["bridge_filtering"][4]["present"])
        self.assertEqual(facts["bridge_filtering"][4]["failure"]["errno"], errno.EACCES)
        self.assertTrue(facts["bridge_filtering"][6]["present"])
        self.assertIsNone(facts["bridge_filtering"][6]["value"])
        self.assertRegex(facts["bridge_filtering"][6]["value_sha256"], r"^[0-9a-f]{64}$")
        self.assertNotIn("private", json.dumps(facts))

    def test_diagnostic_changes_do_not_bypass_original_job_identity_refusal(self):
        facts = {}
        def verify_identity():
            job, controller, network = topology_fixture()
            job["Config"]["User"] = "0"
            tiny.topology(job, controller, network, "/home/runner/work/legion/legion")
        with mock.patch.object(Path, "read_text", side_effect=FileNotFoundError(errno.ENOENT, "absent")):
            with self.assertRaises(tiny.Refusal):
                tiny.rule_preflight(tiny.Diagnostics(), facts, verify_identity)
        self.assertEqual(set(facts["bridge_filtering"]), {4, 6})
        self.assertTrue(all(row["present"] is False for row in facts["bridge_filtering"].values()))


class CounterWindowControls(unittest.TestCase):
    def rules(self, packets, octets):
        return {"4": {"chain_sha256": "1" * 64, "jump_sha256": "2" * 64, "rules_sha256": "3" * 64,
                      "references": 1, "counters": [
                          {"index": 1, "packets": 90, "bytes": 3600, "target_sha256": tiny.probe.hashed("RETURN")},
                          {"index": 2, "packets": packets, "bytes": octets, "target_sha256": tiny.probe.hashed("REJECT")},
                          {"index": 3, "packets": 12, "bytes": 480, "target_sha256": tiny.probe.hashed("DROP")}]}}

    def test_positive_probe_increment_and_monotonic_pre_removal_counter_are_required(self):
        proof = tiny.ipv4_counter_proof(self.rules(7, 280), self.rules(8, 320), self.rules(8, 320))
        self.assertTrue(proof["counted"])
        self.assertEqual(proof["probe_window"]["packets_delta"], 1)
        self.assertEqual(proof["probe_window"]["bytes_delta"], 40)
        self.assertEqual(proof["post_probe"]["packets_delta"], 0)
        self.assertTrue(proof["post_probe"]["monotonic"])

    def test_unchanged_positive_counter_and_later_increment_cannot_prove_the_probe(self):
        proof = tiny.ipv4_counter_proof(self.rules(7, 280), self.rules(7, 280), self.rules(90, 3600))
        self.assertFalse(proof["counted"])
        self.assertFalse(proof["probe_window"]["incremented"])
        self.assertEqual(proof["probe_window"]["packets_delta"], 0)
        self.assertTrue(proof["post_probe"]["incremented"])

    def test_missing_counter_in_any_phase_cannot_be_counted(self):
        for phase in range(3):
            for missing in (None, {}, {"4": {}}, {"4": {**self.rules(1, 40)["4"], "counters": []}}):
                with self.subTest(phase=phase, missing=missing):
                    observations = [self.rules(7, 280), self.rules(8, 320), self.rules(8, 320)]
                    observations[phase] = missing
                    self.assertFalse(tiny.ipv4_counter_proof(*observations)["counted"])

    def test_changed_rule_identity_counter_reset_or_wrong_target_refuses_proof(self):
        changes = [
            lambda row: row.update(chain_sha256="4" * 64),
            lambda row: row.update(jump_sha256="4" * 64),
            lambda row: row.update(rules_sha256="4" * 64),
            lambda row: row.update(references=0),
            lambda row: row["counters"][1].update(index=4),
            lambda row: row["counters"][1].update(packets=0, bytes=0),
            lambda row: row["counters"][1].update(target_sha256=tiny.probe.hashed("DROP")),
            lambda row: row["counters"].append(copy.deepcopy(row["counters"][1])),
        ]
        for change in changes:
            during = self.rules(8, 320)
            change(during["4"])
            with self.subTest(change=change):
                self.assertFalse(tiny.ipv4_counter_proof(self.rules(7, 280), during, self.rules(8, 320))["counted"])
        self.assertFalse(tiny.ipv4_counter_proof(self.rules(7, 280), self.rules(8, 320), self.rules(0, 0))["counted"])


class LookupChildControls(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)

    def record_child(self, name, port):
        (self.root / "child.json").write_text(json.dumps({"pid": os.getpid(), "name": name, "port": port}))

    def assert_reaped(self, result):
        child = json.loads((self.root / "child.json").read_text())
        self.assertNotEqual(child["pid"], os.getpid())
        self.assertEqual(child["name"], "example.com")
        self.assertEqual(child["port"], 443)
        self.assertTrue(result["child_reaped"])
        with self.assertRaises(ChildProcessError):
            os.waitpid(child["pid"], os.WNOHANG)

    def test_success_uses_an_owned_child_and_real_unix_socket_numeric_resolver(self):
        path = self.root / "resolver.sock"
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as listener:
            listener.bind(str(path))
            listener.listen(1)
            def resolve(name, port, **kwargs):
                self.record_child(name, port)
                with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
                    client.settimeout(2)
                    client.connect(str(path))
                    client.sendall(name.encode())
                    accepted, _ = listener.accept()
                    with accepted:
                        if accepted.recv(1024) != b"example.com":
                            raise ValueError("wrong fixed lookup name")
                        accepted.sendall(b"127.0.0.1")
                    address = client.recv(64).decode()
                return socket.getaddrinfo(address, port, flags=socket.AI_NUMERICHOST, **kwargs)
            result = tiny.outside_name_lookup(resolve=resolve, seconds=2)
        self.assertEqual(result["outcome"], "success")
        self.assertEqual(result["result_count"], 1)
        self.assertRegex(result["answers_sha256"], r"^[0-9a-f]{64}$")
        self.assertNotIn("127.0.0.1", json.dumps(result))
        self.assertNotIn("example.com", json.dumps(result))
        self.assert_reaped(result)

    def test_real_resolver_failure_keeps_only_exception_errno_and_reaps(self):
        def resolve(name, port, **kwargs):
            self.record_child(name, port)
            return socket.getaddrinfo("not-a-numeric-address", port, flags=socket.AI_NUMERICHOST, **kwargs)
        result = tiny.outside_name_lookup(resolve=resolve)
        self.assertEqual(result["outcome"], "failure")
        self.assertEqual(result["exception"], "gaierror")
        self.assertEqual(result["errno"], socket.EAI_NONAME)
        self.assertNotIn("not-a-numeric-address", json.dumps(result))
        self.assert_reaped(result)

    def test_lookup_blocked_in_a_real_socket_is_killed_and_reaped_at_the_bound(self):
        def resolve(name, port, **kwargs):
            self.record_child(name, port)
            left, right = socket.socketpair()
            with left, right:
                left.settimeout(5)
                left.recv(1)
            raise AssertionError("blocked fixture unexpectedly returned")
        started = time.monotonic()
        result = tiny.outside_name_lookup(resolve=resolve, seconds=0.2)
        self.assertLess(time.monotonic() - started, 2)
        self.assertEqual(result["outcome"], "timeout")
        self.assert_reaped(result)

    def test_child_exit_without_a_result_is_failure_not_a_lookup_success(self):
        def resolve(name, port, **kwargs):
            self.record_child(name, port)
            os._exit(7)
        result = tiny.outside_name_lookup(resolve=resolve)
        self.assertEqual(result["outcome"], "failure")
        self.assertEqual(result["exception"], "ChildProcessError")
        self.assert_reaped(result)

    def test_fork_failure_closes_actual_pipe_descriptors_without_a_lookup(self):
        descriptors = []
        real_pipe = os.pipe
        def pipe():
            result = real_pipe()
            descriptors.extend(result)
            return result
        with mock.patch.object(tiny.os, "pipe", side_effect=pipe), \
                mock.patch.object(tiny.os, "fork", side_effect=BlockingIOError(errno.EAGAIN, "private failure")):
            result = tiny.outside_name_lookup(resolve=lambda *args, **kwargs: self.fail("lookup after failed fork"))
        self.assertEqual(result["outcome"], "failure")
        self.assertEqual(result["errno"], errno.EAGAIN)
        self.assertFalse(result["child_reaped"])
        self.assertNotIn("private", json.dumps(result))
        for descriptor in descriptors:
            with self.assertRaises(OSError) as closed:
                os.fstat(descriptor)
            self.assertEqual(closed.exception.errno, errno.EBADF)


class DNSFirewall:
    def __init__(self, fail=None):
        self.chains = {4: {"OUTPUT": [], "FORWARD": []}, 6: {"OUTPUT": [], "FORWARD": []}}
        self.counters, self.fail = {}, fail

    def __call__(self, family, arguments, check=True):
        operation = arguments[0]
        chains = self.chains[family]
        if arguments == ["-S"]:
            return "\n".join(shlex.join(["-N", name]) for name in chains)
        chain = arguments[1]
        if operation == "-N":
            if chain in chains:
                raise tiny.Refusal("collision")
            chains[chain] = []
        elif operation == "-A":
            chains[chain].append(arguments[2:])
        elif operation == "-I":
            chains[chain].insert(int(arguments[2]) - 1, arguments[3:])
        elif operation == "-C":
            if arguments[2:] not in chains[chain]:
                raise tiny.Refusal("missing-jump")
        elif operation == "-S":
            rows = [["-N", chain]]
            for rule in chains[chain]:
                printed = list(rule)
                if "--ctorigdst" in printed:
                    index = printed.index("--ctorigdst") + 1
                    address = ipaddress.ip_address(printed[index])
                    printed[index] += "/" + str(address.max_prefixlen)
                    index = printed.index("--ctdir")
                    printed = [*printed[:index], *printed[index + 2:], *printed[index:index + 2]]
                rows.append(["-A", chain, *printed])
            return "\n".join(shlex.join(row) for row in rows)
        elif operation == "-L":
            references = sum(rule[-1] == chain for rules in chains.values() for rule in rules)
            return "Chain " + chain + " (" + str(references) + " references)\nnum pkts bytes target\n" + "\n".join(
                f"{index} {self.counters.get((family, chain, index), 0)} "
                f"{self.counters.get((family, chain, index), 0) * 60} {rule[rule.index('-j') + 1]}"
                for index, rule in enumerate(chains[chain], 1))
        elif operation == "-D":
            chains[chain].remove(arguments[2:])
        elif operation == "-F":
            chains[chain].clear()
        elif operation == "-X":
            if chains[chain]:
                raise AssertionError("nonempty-chain")
            del chains[chain]
        else:
            raise AssertionError("unexpected-operation")
        if self.fail is not None and self.fail(family, arguments):
            self.fail = None
            raise TimeoutError("accepted-operation-result-lost")
        return ""

    def packet(self, family, destination, port, protocol, *, original_destination=None, original_port=None):
        original_destination = original_destination or destination
        original_port = port if original_port is None else original_port
        for jump in self.chains[family]["OUTPUT"]:
            chain = jump[-1]
            for index, rule in enumerate(self.chains[family][chain], 1):
                if "-p" in rule and protocol != rule[rule.index("-p") + 1]:
                    continue
                if "--ctorigdst" in rule and original_destination != rule[rule.index("--ctorigdst") + 1]:
                    continue
                if "--ctorigdstport" in rule and original_port != int(rule[rule.index("--ctorigdstport") + 1]):
                    continue
                if "-d" in rule and ipaddress.ip_address(destination) not in ipaddress.ip_network(rule[rule.index("-d") + 1]):
                    continue
                if "--dport" in rule and port != int(rule[rule.index("--dport") + 1]):
                    continue
                self.counters[family, chain, index] = self.counters.get((family, chain, index), 0) + 1
                return rule[rule.index("-j") + 1]
        return "ACCEPT"


class DNSRuleControls(unittest.TestCase):
    def setUp(self):
        self.servers = ["127.0.0.11", "192.0.2.53", "2001:db8::53"]
        self.rules = tiny.dns_rule_spec(self.servers, "a" * 64)
        self.firewall = DNSFirewall()
        self.owned = tiny.OwnedRules(self.rules, self.firewall)

    def test_every_nameserver_rejects_both_transports_including_embedded_resolver_dnat(self):
        self.owned.install()
        for address in self.servers:
            family = ipaddress.ip_address(address).version
            for protocol in ("udp", "tcp"):
                self.assertEqual(self.firewall.packet(family, address, 53, protocol), "REJECT")
                if address == "127.0.0.11":
                    self.assertEqual(self.firewall.packet(4, address, 41023, protocol, original_port=53), "REJECT")
        self.owned.remove()
        self.assertEqual(self.firewall.packet(4, "127.0.0.11", 53, "udp"), "ACCEPT")
        self.assertEqual(self.firewall.chains, {4: {"OUTPUT": [], "FORWARD": []}, 6: {"OUTPUT": [], "FORWARD": []}})

    def test_unrelated_loopback_and_non_dns_traffic_stay_open(self):
        self.owned.install()
        for family, address in ((4, "127.0.0.1"), (4, "127.0.0.2"), (6, "::1")):
            for protocol in ("udp", "tcp"):
                for port in (53, 8000):
                    self.assertEqual(self.firewall.packet(family, address, port, protocol), "ACCEPT")
        for address in self.servers:
            self.assertEqual(self.firewall.packet(ipaddress.ip_address(address).version, address, 443, "tcp"), "ACCEPT")

    def test_partial_create_append_and_uncertain_attach_cleanup_restore_only_owned_state(self):
        for operation in ("-N", "-A", "-I"):
            with self.subTest(operation=operation):
                firewall = DNSFirewall(fail=lambda family, args: args[0] == operation)
                firewall.chains[4]["OUTPUT"].append(["-j", "ACCEPT"])
                before = copy.deepcopy(firewall.chains)
                owned = tiny.OwnedRules(self.rules, firewall)
                with self.assertRaises(TimeoutError):
                    owned.install()
                owned.remove()
                self.assertEqual(firewall.chains, before)
                self.assertFalse(owned.created or owned.attached or owned.attachment_pending)

    def test_foreign_rule_change_prevents_cleanup_deletion(self):
        self.owned.install()
        chain = self.rules[4]["chain"]
        self.firewall.chains[4][chain].append(["-j", "ACCEPT"])
        before = copy.deepcopy(self.firewall.chains)
        with self.assertRaises(tiny.Refusal):
            self.owned.remove()
        self.assertEqual(self.firewall.chains, before)

    def test_preexisting_nonce_chain_is_not_adopted_or_deleted(self):
        self.firewall.chains[4][self.rules[4]["chain"]] = []
        before = copy.deepcopy(self.firewall.chains)
        with self.assertRaises(tiny.Refusal):
            self.owned.install()
        self.owned.remove()
        self.assertEqual(self.firewall.chains, before)

    def test_resolver_parser_rejects_missing_or_invalid_servers_and_omits_other_contents(self):
        self.assertEqual(tiny.nameservers("search private.example\nnameserver 192.0.2.53 # private\n"
                                        "nameserver 2001:db8::53\nnameserver 192.0.2.53\n"),
                         ["192.0.2.53", "2001:db8::53"])
        for text in ("", "search private.example", "nameserver not-an-address", "nameserver 192.0.2.53 extra"):
            with self.subTest(text=text), self.assertRaises(tiny.Refusal):
                tiny.nameservers(text)
        for addresses in ([], ["not-an-address"], ["0.0.0.0"], ["224.0.0.53"]):
            with self.subTest(addresses=addresses), self.assertRaises((tiny.Refusal, ValueError)):
                tiny.dns_rule_spec(addresses, "a" * 64)


class DNSCounterControls(unittest.TestCase):
    def setUp(self):
        self.firewall = DNSFirewall()
        self.owned = tiny.OwnedRules(tiny.dns_rule_spec(["127.0.0.11"], "a" * 64), self.firewall)
        self.owned.install()

    def snapshot(self):
        return json.loads(json.dumps(tiny.public_rules(self.owned.snapshot())))

    def test_lookup_increment_is_attributed_to_its_own_window_not_hosts_or_later_packets(self):
        before = self.snapshot()
        self.assertTrue(tiny.dns_counter_window(before, self.snapshot())["unchanged"])
        self.firewall.packet(4, "127.0.0.11", 41023, "udp", original_port=53)
        during = self.snapshot()
        proof = tiny.dns_counter_proof(before, during, self.snapshot())
        self.assertTrue(proof["counted"])
        self.assertEqual(proof["lookup_window"]["packets_delta"], 1)
        self.assertFalse(tiny.dns_counter_proof(before, before, during)["counted"])
        self.assertFalse(tiny.dns_counter_proof(during, during, during)["counted"])

    def test_missing_replaced_reset_or_wrong_target_counter_never_proves_dns(self):
        before = self.snapshot()
        self.firewall.packet(4, "127.0.0.11", 53, "udp")
        during = self.snapshot()
        changes = [
            lambda row: row.clear(),
            lambda row: row["4"].update(references=0),
            lambda row: row["4"].update(rules_sha256="b" * 64),
            lambda row: row["4"]["counters"].pop(),
            lambda row: row["4"]["counters"][0].update(target_sha256=tiny.probe.hashed("ACCEPT")),
            lambda row: row["4"]["counters"][0].update(packets=-1),
            lambda row: row["4"]["counters"][0].update(index=7),
        ]
        for change in changes:
            broken = copy.deepcopy(during)
            change(broken)
            self.assertFalse(tiny.dns_counter_proof(before, broken, during)["counted"])
        self.assertFalse(tiny.dns_counter_proof(before, during, before)["counted"])

    def test_lookup_classifier_rejects_timeout_child_failure_and_still_successful_lookup(self):
        success = {"name_sha256": tiny.probe.hashed(tiny.OUTSIDE_NAME), "outcome": "success",
                   "child_reaped": True, "exception": None, "errno": 0, "result_count": 1}
        denied = {**success, "outcome": "failure", "exception": "gaierror",
                  "errno": socket.EAI_AGAIN, "result_count": None}
        self.assertTrue(tiny.lookup_transition(success, denied, success))
        for broken in (success, {**denied, "outcome": "timeout"}, {**denied, "exception": "ChildProcessError"},
                       {**denied, "child_reaped": False}, {**denied, "errno": errno.EACCES}, {}):
            self.assertFalse(tiny.lookup_transition(success, broken, success))
        self.assertFalse(tiny.lookup_transition({**success, "result_count": 0}, denied, success))
        self.assertFalse(tiny.lookup_transition(success, denied, {**success, "child_reaped": False}))


class HostsProvenanceControls(unittest.TestCase):
    def test_files_first_matching_entries_and_actual_lookup_answers_are_required(self):
        hosts = "127.0.0.1 localhost\n::1 localhost\n192.0.2.9 job-fixture\n192.0.2.20 private-name\n"
        expected, evidence = tiny.hosts_configuration(hosts, "hosts: files dns\npasswd: private\n", "job-fixture")
        self.assertEqual(expected, {"localhost": ["127.0.0.1", "::1"], "hostname": ["192.0.2.9"]})
        self.assertTrue(evidence["files_first"])
        self.assertNotIn("private", json.dumps(evidence))
        self.assertNotIn("192.0.2.9", json.dumps(evidence))
        def numeric(name, port, **kwargs):
            address = "127.0.0.1" if name == "localhost" else "192.0.2.9"
            return socket.getaddrinfo(address, port, flags=socket.AI_NUMERICHOST, **kwargs)
        result = tiny.hosts_resolution(hosts, "hosts: files dns\n", "job-fixture", resolve=numeric)
        self.assertTrue(result["proven"])
        self.assertTrue(all(row["lookup"]["child_reaped"] for row in result["names"].values()))
        def wrong(name, port, **kwargs):
            return socket.getaddrinfo("192.0.2.99", port, flags=socket.AI_NUMERICHOST, **kwargs)
        self.assertFalse(tiny.hosts_resolution(hosts, "hosts: files dns\n", "job-fixture", resolve=wrong)["proven"])
        for text, policy in ((hosts, "hosts: dns files\n"), (hosts, "hosts: files [SUCCESS=continue] dns\n"),
                             (hosts.replace("job-fixture", "other"), "hosts: files dns\n"),
                             (hosts + "192.0.2.1 example.com\n", "hosts: files dns\n")):
            with self.assertRaises(tiny.Refusal):
                tiny.hosts_configuration(text, policy, "job-fixture")


class JobNamespaceControls(unittest.TestCase):
    def test_namespace_descriptor_is_closed_on_identity_refusal(self):
        descriptors = []
        real_open = os.open
        def opened(*args, **kwargs):
            descriptor = real_open(*args, **kwargs)
            descriptors.append(descriptor)
            return descriptor
        identity = tiny.process_identity(os.getpid())
        with mock.patch.object(tiny.os, "open", side_effect=opened):
            with self.assertRaises(tiny.Refusal):
                tiny.JobNetwork(os.getpid(), identity, [0, 0])
        self.assertEqual(len(descriptors), 1)
        with self.assertRaises(OSError):
            os.fstat(descriptors[0])

    def test_pid_reuse_or_namespace_change_refuses_before_any_command(self):
        identity, expected = tiny.process_identity(os.getpid()), tiny.namespace("self")
        network = tiny.JobNetwork(os.getpid(), identity, expected)
        descriptor = network.fd
        try:
            with mock.patch.object(tiny, "process_identity", return_value={**identity, "start_ticks": -1}), \
                    mock.patch.object(tiny, "host", side_effect=AssertionError("reused PID entered")):
                with self.assertRaises(tiny.Refusal):
                    network.run(["/usr/sbin/iptables", "-S"])
            with mock.patch.object(tiny, "namespace", return_value=[0, 0]), \
                    mock.patch.object(tiny, "host", side_effect=AssertionError("changed namespace entered")):
                with self.assertRaises(tiny.Refusal):
                    network.run(["/usr/sbin/iptables", "-S"])
        finally:
            network.close()
        with self.assertRaises(OSError):
            os.fstat(descriptor)

    def test_exact_configuration_ignores_only_timestamps_and_chain_counters(self):
        before = "# Generated at before\n*filter\n:OUTPUT ACCEPT [3:180]\n-A OUTPUT -j ACCEPT\nCOMMIT\n"
        after = "# Generated at after\n*filter\n:OUTPUT ACCEPT [7:420]\n-A OUTPUT -j ACCEPT\nCOMMIT\n"
        self.assertEqual(tiny.firewall_configuration(before), tiny.firewall_configuration(after))
        for changed in (after.replace("ACCEPT", "DROP", 1), after.replace("-j ACCEPT", "-j DROP"),
                        after + "*nat\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n"):
            self.assertNotEqual(tiny.firewall_configuration(before), tiny.firewall_configuration(changed))


class DNSLookupLifecycleControls(unittest.TestCase):
    def test_actual_helper_lifecycle_accepts_only_a_real_resolution_failure_between_successes(self):
        def numeric(name, port, **kwargs):
            return socket.getaddrinfo("192.0.2.10", port, flags=socket.AI_NUMERICHOST, **kwargs)
        def invalid(name, port, **kwargs):
            return socket.getaddrinfo("not-numeric", port, flags=socket.AI_NUMERICHOST, **kwargs)
        before = tiny.outside_name_lookup(resolve=numeric)
        during = tiny.outside_name_lookup(resolve=invalid)
        after = tiny.outside_name_lookup(resolve=numeric)
        self.assertTrue(tiny.lookup_transition(before, during, after))
        self.assertFalse(tiny.lookup_transition(before, tiny.outside_name_lookup(resolve=numeric), after))
        def crashed(name, port, **kwargs):
            os._exit(3)
        self.assertFalse(tiny.lookup_transition(before, tiny.outside_name_lookup(resolve=crashed), after))

    def test_helper_closes_pipe_descriptors_after_success_failure_and_timeout(self):
        for outcome in ("success", "failure", "timeout"):
            with self.subTest(outcome=outcome):
                descriptors = []
                real_pipe = os.pipe
                def pipe():
                    result = real_pipe()
                    descriptors.extend(result)
                    return result
                def resolve(name, port, **kwargs):
                    if outcome == "timeout":
                        time.sleep(2)
                    address = "not-numeric" if outcome == "failure" else "192.0.2.10"
                    return socket.getaddrinfo(address, port, flags=socket.AI_NUMERICHOST, **kwargs)
                with mock.patch.object(tiny.os, "pipe", side_effect=pipe):
                    result = tiny.outside_name_lookup(resolve=resolve, seconds=0.2 if outcome == "timeout" else 2)
                self.assertEqual(result["outcome"], outcome)
                self.assertTrue(result["child_reaped"])
                for descriptor in descriptors:
                    with self.assertRaises(OSError) as closed:
                        os.fstat(descriptor)
                    self.assertEqual(closed.exception.errno, errno.EBADF)


class JobFirewallDiffControls(unittest.TestCase):
    NAT_BASELINE = (
        "# Generated at before\n"
        "*nat\n"
        ":PREROUTING ACCEPT [0:0]\n"
        ":INPUT ACCEPT [0:0]\n"
        ":OUTPUT ACCEPT [2:120]\n"
        ":POSTROUTING ACCEPT [2:120]\n"
        ":DOCKER_OUTPUT - [0:0]\n"
        "-A OUTPUT -d 127.0.0.11/32 -j DOCKER_OUTPUT\n"
        "-A DOCKER_OUTPUT -d 127.0.0.11/32 -p udp --dport 53 -j DNAT --to-destination 127.0.0.11:41023\n"
        "COMMIT\n"
    )
    EMPTY_FILTER = (
        "*filter\n"
        ":INPUT ACCEPT [0:0]\n"
        ":FORWARD ACCEPT [0:0]\n"
        ":OUTPUT ACCEPT [0:0]\n"
        "COMMIT\n"
    )

    def snapshot(self, ipv4, ipv6=""):
        identity, expected = tiny.process_identity(os.getpid()), tiny.namespace("self")
        network = tiny.JobNetwork(os.getpid(), identity, expected)
        self.addCleanup(network.close)
        outputs = {"/usr/sbin/iptables-save": ipv4, "/usr/sbin/ip6tables-save": ipv6}
        with mock.patch.object(network, "run", side_effect=lambda arguments: outputs[arguments[0]]):
            return network.configuration()

    def restoration(self, baseline, current, *, baseline6="", current6="", backend="nf_tables",
                    created=frozenset((4,)), delete=None, revalidate=None):
        identity, expected = tiny.process_identity(os.getpid()), tiny.namespace("self")
        network = tiny.JobNetwork(os.getpid(), identity, expected)
        self.addCleanup(network.close)
        diagnostic, commands = tiny.Diagnostics(), []
        outputs = {4: current, 6: current6}
        def command(arguments, netpid=1, *, netfd=None):
            self.assertEqual(netfd, network.fd)
            current_namespace = os.fstat(netfd)
            self.assertEqual([current_namespace.st_dev, current_namespace.st_ino], expected)
            commands.append(list(arguments))
            executable = arguments[0]
            family = 6 if executable in ("/usr/sbin/ip6tables", "/usr/sbin/ip6tables-save") else 4
            if arguments[1:] == ["--version"]:
                selected = backend[family] if isinstance(backend, dict) else backend
                return Path(executable).name + " v1.8.10 (" + selected + ")\n"
            if executable in ("/usr/sbin/iptables-save", "/usr/sbin/ip6tables-save"):
                return outputs[family]
            if executable == "/usr/sbin/nft":
                self.assertEqual(arguments[1:3], ["delete", "table"])
                self.assertEqual(arguments[-1], "filter")
                family = 4 if arguments[3] == "ip" else 6
                if delete is not None:
                    delete(outputs, family)
                else:
                    self.assertIn(self.EMPTY_FILTER, outputs[family])
                    outputs[family] = outputs[family].replace(self.EMPTY_FILTER, "")
                return ""
            self.fail("unexpected job-network command")
        facts = {"job_firewall_before": self.snapshot(baseline, baseline6), "job_firewall_backend": {}}
        with mock.patch.object(tiny, "host", side_effect=command):
            for family in (4, 6):
                selected, evidence = diagnostic.optional("job-firewall-backend-ipv" + str(family),
                                                         "job-firewall", network.backend, family)
                facts["job_firewall_backend"][family] = {**evidence, "backend": selected}
            try:
                diagnostic.run("job-firewall-restoration", "job-firewall", tiny.restore_job_firewall,
                               diagnostic, facts, network, created, revalidate or (lambda: None))
            except Exception as error:
                facts["job_firewall_after_failure"] = diagnostic.describe(error)
        return facts, commands

    def test_nf_tables_deletes_only_new_empty_filter_and_requires_exact_restoration(self):
        for baseline in ("", self.NAT_BASELINE):
            with self.subTest(baseline=bool(baseline)):
                revalidate = mock.Mock()
                facts, commands = self.restoration(baseline, baseline + self.EMPTY_FILTER, revalidate=revalidate)
                self.assertEqual(commands[:2], [["/usr/sbin/iptables", "--version"], ["/usr/sbin/ip6tables", "--version"]])
                self.assertEqual([row for row in commands if row[0] == "/usr/sbin/nft"],
                                 [["/usr/sbin/nft", "delete", "table", "ip", "filter"]])
                self.assertGreaterEqual(revalidate.call_count, 3)
                self.assertTrue(facts["job_firewall_cleanup_diff"][4]["only_empty_builtin_accept_added"])
                self.assertTrue(facts["job_firewall_configuration_unchanged"])
                self.assertTrue(facts["job_firewall_restoration_verified"])
                self.assertEqual(facts["job_firewall_after"], facts["job_firewall_before"])
                cleanup = facts["job_firewall_table_cleanup"][4]
                self.assertTrue(cleanup["deletion_attempted"] and cleanup["exact"] and cleanup["restored"])
                self.assertFalse(cleanup["deletion_refused"])
                self.assertIsNone(cleanup["equivalence"])

    def test_nf_tables_deletion_refusal_names_only_the_narrow_equivalence_and_sanitizes_failure(self):
        for error in (PermissionError(errno.EPERM, "private stderr", "/private/host/value"),
                      FileNotFoundError(errno.ENOENT, "private nft path", "/private/nft"),
                      tiny.Refusal("private stderr from nft")):
            with self.subTest(exception=type(error).__name__):
                def denied(outputs, family):
                    raise error
                facts, commands = self.restoration(self.NAT_BASELINE, self.NAT_BASELINE + self.EMPTY_FILTER, delete=denied)
                self.assertTrue(facts["job_firewall_restoration_verified"])
                self.assertFalse(facts["job_firewall_configuration_unchanged"])
                cleanup = facts["job_firewall_table_cleanup"][4]
                self.assertTrue(cleanup["deletion_attempted"] and cleanup["deletion_refused"] and cleanup["restored"])
                self.assertFalse(cleanup["exact"])
                self.assertEqual(cleanup["equivalence"], "absent-to-empty-filter-builtin-accept")
                self.assertEqual(cleanup["failure"], {
                    "stage": "job-filter-delete-ipv4", "exception": type(error).__name__,
                    "errno": getattr(error, "errno", None), "source_path": tiny.SOURCE_PATHS["job-nft"]})
                self.assertNotIn("private", json.dumps(facts))
                self.assertEqual(len([row for row in commands if row[0] == "/usr/sbin/nft"]), 1)

    def test_legacy_names_equivalence_without_running_nft(self):
        facts, commands = self.restoration(self.NAT_BASELINE, self.NAT_BASELINE + self.EMPTY_FILTER, backend="legacy")
        self.assertTrue(facts["job_firewall_restoration_verified"])
        self.assertFalse(facts["job_firewall_configuration_unchanged"])
        self.assertFalse(any(row[0] == "/usr/sbin/nft" for row in commands))
        cleanup = facts["job_firewall_table_cleanup"][4]
        self.assertEqual(cleanup["equivalence"], "absent-to-empty-filter-builtin-accept")
        self.assertFalse(cleanup["deletion_attempted"] or cleanup["deletion_refused"] or cleanup["exact"])

    def test_both_families_use_their_recorded_backend_and_namespace(self):
        facts, commands = self.restoration("", self.EMPTY_FILTER, current6=self.EMPTY_FILTER,
                                           backend={4: "nf_tables", 6: "legacy"}, created={4, 6})
        self.assertTrue(facts["job_firewall_restoration_verified"])
        self.assertTrue(facts["job_firewall_table_cleanup"][4]["exact"])
        self.assertEqual(facts["job_firewall_table_cleanup"][6]["equivalence"], "absent-to-empty-filter-builtin-accept")
        self.assertEqual([row for row in commands if row[0] == "/usr/sbin/nft"],
                         [["/usr/sbin/nft", "delete", "table", "ip", "filter"]])
        facts, commands = self.restoration("", self.EMPTY_FILTER, current6=self.EMPTY_FILTER, created={4, 6})
        self.assertTrue(facts["job_firewall_configuration_unchanged"])
        self.assertTrue(facts["job_firewall_restoration_verified"])
        self.assertEqual([row for row in commands if row[0] == "/usr/sbin/nft"],
                         [["/usr/sbin/nft", "delete", "table", "ip", "filter"],
                          ["/usr/sbin/nft", "delete", "table", "ip6", "filter"]])

    def test_preexisting_filter_is_never_deleted_or_granted_equivalence(self):
        for backend in ("nf_tables", "legacy"):
            for current, restored in ((self.EMPTY_FILTER, True),
                                      (self.EMPTY_FILTER.replace(":OUTPUT ACCEPT", ":OUTPUT DROP"), False),
                                      ("", False)):
                with self.subTest(backend=backend, current=current):
                    facts, commands = self.restoration(self.EMPTY_FILTER, current, backend=backend)
                    self.assertEqual(facts["job_firewall_restoration_verified"], restored)
                    self.assertFalse(any(row[0] == "/usr/sbin/nft" for row in commands))
                    self.assertIsNone(facts["job_firewall_table_cleanup"][4]["equivalence"])

    def test_unknown_backend_and_unowned_materialization_never_delete_or_restore(self):
        for backend, created in (("unknown", {4}), ("nf_tables", set()), ("legacy", set())):
            with self.subTest(backend=backend, created=created):
                facts, commands = self.restoration("", self.EMPTY_FILTER, backend=backend, created=created)
                self.assertFalse(facts["job_firewall_restoration_verified"])
                self.assertFalse(any(row[0] == "/usr/sbin/nft" for row in commands))
                self.assertIsNone(facts["job_firewall_table_cleanup"][4]["equivalence"])
                if backend == "unknown":
                    observed = facts["job_firewall_backend"][4]
                    self.assertFalse(observed["available"])
                    self.assertIsNone(observed["backend"])
                    self.assertEqual(observed["failure"]["stage"], "job-firewall-backend-ipv4")

    def test_every_other_configuration_difference_refuses_deletion_and_equivalence(self):
        invalid = {
            "existing-rule": self.NAT_BASELINE.replace("41023", "41024") + self.EMPTY_FILTER,
            "existing-policy": self.NAT_BASELINE.replace(":OUTPUT ACCEPT", ":OUTPUT DROP") + self.EMPTY_FILTER,
            "existing-order": self.NAT_BASELINE.replace(
                ":INPUT ACCEPT [0:0]\n:OUTPUT ACCEPT [2:120]\n",
                ":OUTPUT ACCEPT [2:120]\n:INPUT ACCEPT [0:0]\n") + self.EMPTY_FILTER,
            "added-rule": self.NAT_BASELINE + self.EMPTY_FILTER.replace("COMMIT", "-A OUTPUT -j ACCEPT\nCOMMIT"),
            "added-user-chain": self.NAT_BASELINE + self.EMPTY_FILTER.replace("COMMIT", ":foreign - [0:0]\nCOMMIT"),
            "drop-policy": self.NAT_BASELINE + self.EMPTY_FILTER.replace(":INPUT ACCEPT", ":INPUT DROP"),
            "missing-builtin": self.NAT_BASELINE + self.EMPTY_FILTER.replace(":FORWARD ACCEPT [0:0]\n", ""),
            "extra-builtin": self.NAT_BASELINE + self.EMPTY_FILTER.replace("COMMIT", ":PREROUTING ACCEPT [0:0]\nCOMMIT"),
            "another-table": self.NAT_BASELINE + self.EMPTY_FILTER + "*mangle\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n",
            "unknown-table": self.NAT_BASELINE + self.EMPTY_FILTER + "*private_table\nCOMMIT\n",
            "unknown-policy": self.NAT_BASELINE + self.EMPTY_FILTER.replace(":INPUT ACCEPT", ":INPUT UNKNOWN"),
            "unparsed-line": self.NAT_BASELINE + self.EMPTY_FILTER.replace("COMMIT", "private output\nCOMMIT"),
            "missing-commit": self.NAT_BASELINE + self.EMPTY_FILTER.replace("COMMIT\n", ""),
            "missing-counter": self.NAT_BASELINE + self.EMPTY_FILTER.replace(":INPUT ACCEPT [0:0]", ":INPUT ACCEPT"),
            "duplicate-chain": self.NAT_BASELINE + self.EMPTY_FILTER.replace("COMMIT", ":INPUT ACCEPT [0:0]\nCOMMIT"),
            "duplicate-table": self.NAT_BASELINE + self.EMPTY_FILTER + self.EMPTY_FILTER,
            "truncated-tables": self.NAT_BASELINE + self.EMPTY_FILTER + "".join(
                f"*custom_{index}\nCOMMIT\n" for index in range(20)),
            "truncated-chains": self.NAT_BASELINE + self.EMPTY_FILTER.replace(
                "COMMIT", "".join(f":USER_{index} - [0:0]\n" for index in range(70)) + "COMMIT"),
        }
        for backend in ("nf_tables", "legacy"):
            for label, current in invalid.items():
                with self.subTest(backend=backend, difference=label):
                    facts, commands = self.restoration(self.NAT_BASELINE, current, backend=backend)
                    self.assertFalse(facts["job_firewall_restoration_verified"])
                    self.assertFalse(any(row[0] == "/usr/sbin/nft" for row in commands))
                    self.assertIsNone(facts["job_firewall_table_cleanup"][4]["equivalence"])

    def test_other_family_difference_blocks_an_otherwise_eligible_deletion(self):
        facts, commands = self.restoration("", self.EMPTY_FILTER,
                                           baseline6=self.EMPTY_FILTER,
                                           current6=self.EMPTY_FILTER.replace(":OUTPUT ACCEPT", ":OUTPUT DROP"))
        self.assertFalse(facts["job_firewall_restoration_verified"])
        self.assertFalse(any(row[0] == "/usr/sbin/nft" for row in commands))

    def test_successful_delete_must_remove_the_table_and_refusal_must_leave_only_the_admitted_shape(self):
        def no_effect(outputs, family):
            return None
        def refused_with_foreign_rule(outputs, family):
            outputs[family] = outputs[family].replace("COMMIT", "-A OUTPUT -j DROP\nCOMMIT")
            raise PermissionError(errno.EPERM, "private stderr")
        for operation in (no_effect, refused_with_foreign_rule):
            with self.subTest(operation=operation.__name__):
                facts, commands = self.restoration("", self.EMPTY_FILTER, delete=operation)
                self.assertFalse(facts["job_firewall_restoration_verified"])
                self.assertFalse(facts["job_firewall_configuration_unchanged"])
                self.assertIsNone(facts["job_firewall_table_cleanup"][4]["equivalence"])
                self.assertEqual(len([row for row in commands if row[0] == "/usr/sbin/nft"]), 1)

    def test_changed_namespace_incarnation_or_revalidation_refuses_before_delete(self):
        for change in ("namespace", "incarnation", "topology"):
            with self.subTest(change=change):
                revalidations = [0]
                def revalidate():
                    revalidations[0] += 1
                    if revalidations[0] != 2:
                        return
                    if change == "topology":
                        raise tiny.Refusal("docker-identity-changed")
                    if change == "namespace":
                        patch = mock.patch.object(tiny, "namespace", return_value=[0, 0])
                    else:
                        patch = mock.patch.object(tiny, "process_identity", return_value={"pid": os.getpid(), "start_ticks": -1})
                    patch.start()
                    self.addCleanup(patch.stop)
                facts, commands = self.restoration("", self.EMPTY_FILTER, revalidate=revalidate)
                self.assertNotIn("job_firewall_restoration_verified", facts)
                self.assertIn("job_firewall_after_failure", facts)
                self.assertFalse(any(row[0] == "/usr/sbin/nft" for row in commands))
                self.doCleanups()

    def test_identity_refusal_from_delete_is_not_a_deletion_refusal_equivalence(self):
        def identity_changed(outputs, family):
            raise tiny.JobNetworkRefusal("job-netns-or-incarnation-changed")
        facts, commands = self.restoration("", self.EMPTY_FILTER, delete=identity_changed)
        self.assertNotIn("job_firewall_restoration_verified", facts)
        self.assertFalse(facts["job_firewall_table_cleanup"][4]["deletion_refused"])
        self.assertIsNone(facts["job_firewall_table_cleanup"][4]["equivalence"])

    def test_missing_snapshot_or_parse_evidence_is_not_restoration_even_when_hashes_match(self):
        for missing in ("family", "structure", "complete"):
            with self.subTest(missing=missing):
                baseline = self.snapshot(self.NAT_BASELINE)
                after = copy.deepcopy(baseline)
                if missing == "family":
                    del baseline[6]
                elif missing == "structure":
                    del baseline[4]["structure"]
                else:
                    del baseline[4]["structure"]["complete"]
                network = mock.Mock()
                network.configuration.return_value = after
                facts = {"job_firewall_before": baseline, "job_firewall_backend": {
                    family: {"available": True, "backend": "legacy"} for family in (4, 6)}}
                tiny.restore_job_firewall(tiny.Diagnostics(), facts, network, {4}, lambda: None)
                self.assertFalse(facts["job_firewall_restoration_verified"])
                network.run.assert_not_called()

    def test_finish_requires_verified_restoration_even_when_all_canaries_pass(self):
        for restored in (True, False):
            with self.subTest(restored=restored):
                binding = {"run_id": "123", "run_attempt": "1"}
                done = {"job_firewall_configuration_unchanged": False,
                        "job_firewall_restoration_verified": restored, "native_finished": True, "native_start": {},
                        "cleanup_complete": True, "runner_unchanged": True, "failure": None}
                box = mock.Mock()
                box.wait.return_value = done
                success = {"outcome": "success", "child_reaped": True, "exception": None, "errno": 0,
                           "result_count": 1, "name_sha256": tiny.probe.hashed(tiny.OUTSIDE_NAME)}
                failure = {"outcome": "failure", "child_reaped": True, "exception": "gaierror",
                           "errno": socket.EAI_AGAIN, "name_sha256": tiny.probe.hashed(tiny.OUTSIDE_NAME)}
                report = {"begin_complete": True, "native_step_admitted": True, "before": {
                    4: {"outcome": "connected"}, 6: {"outcome": "unrouted"}}, "during": {
                    4: {"outcome": "refused"}, 6: {"outcome": "unrouted"}},
                    "outside_name_lookup_before": success, "outside_name_lookup": failure,
                    "hosts_during": {"proven": True}, "hosts_dns_window": {"unchanged": True}}
                report["controller_native_ready"] = {"native_start": {}}
                with mock.patch.object(tiny, "loopback", return_value={}), \
                        mock.patch.object(tiny, "canaries", return_value={
                            4: {"outcome": "connected"}, 6: {"outcome": "unrouted"}}), \
                        mock.patch.object(tiny, "outside_name_lookup", return_value=success), \
                        mock.patch.object(tiny, "ipv4_counter_proof", return_value={"counted": True}), \
                        mock.patch.object(tiny, "dns_counter_proof", return_value={"counted": True}), \
                        mock.patch.object(tiny, "native_counter_windows", return_value={"available": True}):
                    tiny.collect_done(box, binding, report)
                self.assertEqual(report["dns_confinement_proven"], restored)
                self.assertEqual(report["complete"], restored)
                self.assertTrue(report["ipv4_transition"])
                self.assertTrue(report["ipv4_reject_counter_observed"])

    def test_equal_configurations_report_unchanged_structure_and_exact_equality(self):
        before = self.snapshot(self.NAT_BASELINE)
        after = self.snapshot(self.NAT_BASELINE.replace("before", "after").replace("[2:120]", "[9:540]"))
        self.assertTrue(tiny.same_forward_configuration(before, after))
        diff = tiny.firewall_diff(before, after)
        self.assertTrue(diff[4]["available"] and diff[6]["available"])
        self.assertTrue(diff[4]["configuration_equal"] and diff[4]["structure_equal"])
        self.assertEqual(diff[4]["tables_before"], ["nat"])
        self.assertEqual(diff[4]["tables_after"], ["nat"])
        self.assertEqual(diff[4]["added_tables"], [])
        self.assertEqual(diff[4]["removed_tables"], [])
        self.assertFalse(diff[4]["any_policy_changed"])
        self.assertFalse(diff[4]["any_rules_changed"])
        self.assertFalse(diff[4]["any_user_chain_added_or_removed"])
        self.assertFalse(diff[4]["only_empty_builtin_accept_added"])
        self.assertEqual(diff[4]["tables"]["nat"]["status"], "unchanged")
        self.assertEqual(diff[4]["tables"]["nat"]["before_rule_count"], 2)
        self.assertEqual(diff[4]["tables"]["nat"]["after_rule_count"], 2)
        self.assertTrue(diff[6]["configuration_equal"] and diff[6]["structure_equal"])
        self.assertEqual(diff[6]["tables_before"], [])
        self.assertEqual(diff[6]["tables_after"], [])

    def test_materialized_empty_filter_table_is_classified_without_relaxing_equality(self):
        for label, baseline, after_text, expected_before in (
                ("empty-baseline", "", self.EMPTY_FILTER, []),
                ("nat-baseline", self.NAT_BASELINE, self.NAT_BASELINE + self.EMPTY_FILTER, ["nat"])):
            with self.subTest(label=label):
                before = self.snapshot(baseline)
                after = self.snapshot(after_text)
                self.assertFalse(tiny.same_forward_configuration(before, after))
                diff = tiny.firewall_diff(before, after)
                row = diff[4]
                self.assertFalse(row["configuration_equal"])
                self.assertFalse(row["structure_equal"])
                self.assertEqual(row["tables_before"], expected_before)
                self.assertEqual(row["tables_after"], sorted([*expected_before, "filter"]))
                self.assertEqual(row["added_tables"], ["filter"])
                self.assertEqual(row["removed_tables"], [])
                self.assertFalse(row["any_policy_changed"])
                self.assertFalse(row["any_rules_changed"])
                self.assertFalse(row["any_user_chain_added_or_removed"])
                self.assertTrue(row["only_empty_builtin_accept_added"])
                added = row["tables"]["filter"]
                self.assertEqual(added["status"], "added")
                self.assertEqual(added["before_rule_count"], 0)
                self.assertEqual(added["after_rule_count"], 0)
                self.assertEqual(added["added_chains"], ["builtin:FORWARD", "builtin:INPUT", "builtin:OUTPUT"])
                for name in ("INPUT", "FORWARD", "OUTPUT"):
                    chain = added["chains"]["builtin:" + name]
                    self.assertEqual(chain["kind"], "builtin")
                    self.assertEqual(chain["name"], name)
                    self.assertIsNone(chain["before_policy"])
                    self.assertEqual(chain["after_policy"], "ACCEPT")
                    self.assertEqual(chain["after_rule_count"], 0)
                    self.assertEqual(chain["after_rules_sha256"], tiny.probe.hashed([]))
                if expected_before:
                    self.assertEqual(row["tables"]["nat"]["status"], "unchanged")

    def test_policy_change_and_non_accept_materialized_chain_fail_empty_materialization_check(self):
        before = self.snapshot(self.EMPTY_FILTER)
        after = self.snapshot(self.EMPTY_FILTER.replace(":OUTPUT ACCEPT", ":OUTPUT DROP"))
        self.assertFalse(tiny.same_forward_configuration(before, after))
        diff = tiny.firewall_diff(before, after)[4]
        self.assertTrue(diff["any_policy_changed"])
        self.assertFalse(diff["any_rules_changed"])
        self.assertFalse(diff["only_empty_builtin_accept_added"])
        self.assertEqual(diff["tables"]["filter"]["changed_chains"], ["builtin:OUTPUT"])
        output = diff["tables"]["filter"]["chains"]["builtin:OUTPUT"]
        self.assertEqual(output["before_policy"], "ACCEPT")
        self.assertEqual(output["after_policy"], "DROP")
        self.assertTrue(output["policy_changed"])
        self.assertFalse(output["rules_changed"])
        materialized_drop = tiny.firewall_diff(
            self.snapshot(""), self.snapshot(self.EMPTY_FILTER.replace(":OUTPUT ACCEPT", ":OUTPUT DROP")))[4]
        self.assertFalse(materialized_drop["only_empty_builtin_accept_added"])

    def test_surviving_rule_user_chain_or_mutated_rule_hash_is_flagged(self):
        surviving_rule = self.EMPTY_FILTER.replace(
            "COMMIT\n", "-A OUTPUT -m comment --comment bcd:1111 -j BCD4_1111\nCOMMIT\n")
        diff = tiny.firewall_diff(self.snapshot(self.NAT_BASELINE), self.snapshot(self.NAT_BASELINE + surviving_rule))[4]
        self.assertTrue(diff["any_rules_changed"])
        self.assertFalse(diff["only_empty_builtin_accept_added"])
        output = diff["tables"]["filter"]["chains"]["builtin:OUTPUT"]
        self.assertEqual(output["after_rule_count"], 1)
        self.assertEqual(output["rule_count_delta"], 1)
        self.assertTrue(output["rules_changed"])
        self.assertNotEqual(output["after_rules_sha256"], tiny.probe.hashed([]))

        surviving_chain = self.EMPTY_FILTER.replace("COMMIT\n", ":BCD4_surviving - [0:0]\nCOMMIT\n")
        chain_diff = tiny.firewall_diff(self.snapshot(""), self.snapshot(surviving_chain))[4]
        self.assertTrue(chain_diff["any_user_chain_added_or_removed"])
        self.assertFalse(chain_diff["only_empty_builtin_accept_added"])
        user_key = "user:" + tiny.probe.hashed("BCD4_surviving")
        self.assertIn(user_key, chain_diff["tables"]["filter"]["added_chains"])
        self.assertEqual(chain_diff["tables"]["filter"]["chains"][user_key]["kind"], "user")
        self.assertIsNone(chain_diff["tables"]["filter"]["chains"][user_key]["name"])
        self.assertEqual(chain_diff["tables"]["filter"]["chains"][user_key]["after_policy"], "-")

        mutated_nat = self.NAT_BASELINE.replace("127.0.0.11:41023", "127.0.0.11:41024")
        nat_diff = tiny.firewall_diff(self.snapshot(self.NAT_BASELINE), self.snapshot(mutated_nat))[4]
        self.assertTrue(nat_diff["any_rules_changed"])
        self.assertFalse(nat_diff["only_empty_builtin_accept_added"])
        docker_key = "user:" + tiny.probe.hashed("DOCKER_OUTPUT")
        docker_chain = nat_diff["tables"]["nat"]["chains"][docker_key]
        self.assertEqual(docker_chain["rule_count_delta"], 0)
        self.assertTrue(docker_chain["rules_changed"])
        self.assertNotEqual(docker_chain["before_rules_sha256"], docker_chain["after_rules_sha256"])

    def test_structural_diff_hides_private_values_bounds_size_and_handles_missing_snapshots(self):
        private = (
            "*private_table\n"
            ":INPUT PRIVATE_POL [0:0]\n"
            ":PRIVATE_CHAIN_99 - [0:0]\n"
            "-A PRIVATE_CHAIN_99 -i veth-private99 -d 192.0.2.77/32 -m comment --comment private-secret -j DROP\n"
            "COMMIT\n"
        )
        private6 = (
            "*filter\n"
            ":BCD6_deadbeef - [0:0]\n"
            "-A BCD6_deadbeef -d 2001:db8::99/128 -j REJECT\n"
            "COMMIT\n"
        )
        before = self.snapshot(self.NAT_BASELINE)
        after = self.snapshot(self.NAT_BASELINE + private, private6)
        diff = tiny.firewall_diff(before, after)
        encoded = json.dumps({"before": before, "after": after, "diff": diff})
        for secret in ("127.0.0.11", "41023", "DOCKER_OUTPUT", "private_table", "PRIVATE_POL",
                       "PRIVATE_CHAIN_99", "veth-private99", "192.0.2.77", "private-secret",
                       "BCD6_deadbeef", "2001:db8::99"):
            self.assertNotIn(secret, encoded)
        self.assertFalse(diff[4]["available"])
        self.assertEqual(tiny.firewall_diff({}, after), {4: {"available": False}, 6: {"available": False}})

        many_tables = "".join(f"*custom_{index}\n:INPUT ACCEPT [0:0]\nCOMMIT\n" for index in range(20))
        many_chains = "*filter\n" + "".join(f":USER_{index} - [0:0]\n" for index in range(70)) + "COMMIT\n"
        bounded = self.snapshot(many_tables, many_chains)
        self.assertTrue(bounded[4]["structure"]["tables_truncated"])
        self.assertEqual(len(bounded[4]["structure"]["tables"]), tiny.MAX_FIREWALL_TABLES)
        self.assertTrue(bounded[6]["structure"]["tables"]["filter"]["chains_truncated"])
        self.assertEqual(len(bounded[6]["structure"]["tables"]["filter"]["chains"]), tiny.MAX_FIREWALL_CHAINS)
        self.assertFalse(tiny.firewall_diff(self.snapshot("", ""), bounded)[6]["available"])


class NativeWindowControls(unittest.TestCase):
    def setUp(self):
        self.binding = {"head": "1" * 40, "ref": tiny.probe.REF, "run_id": "123", "run_attempt": "1",
                        "event": "workflow_dispatch", "check_run_id": "456", "nonce": "4" * 64,
                        "sources": {"controller": "2" * 64, "probe": "3" * 64}}
        scope = {"bridge": "br-fixture", "veth": "veth-fixture", "job_addresses": {4: "172.18.0.2", 6: None},
                 "subnets": {4: ["172.18.0.0/16"], 6: []}}
        self.ip_firewall, self.dns_firewall = DNSFirewall(), DNSFirewall()
        self.ip = tiny.OwnedRules(tiny.rule_spec(scope, "a" * 64), self.ip_firewall)
        self.dns = tiny.OwnedRules(tiny.dns_rule_spec(["127.0.0.11"], "a" * 64), self.dns_firewall)
        self.ip.install()
        self.dns.install()
        self.addCleanup(self.ip.remove)
        self.addCleanup(self.dns.remove)

    def snapshot(self):
        return {"ip": tiny.public_rules(self.ip.snapshot()), "dns": tiny.public_rules(self.dns.snapshot())}

    def ip_packets(self, count):
        key = (4, self.ip.specifications[4]["chain"], 2)
        self.ip_firewall.counters[key] = self.ip_firewall.counters.get(key, 0) + count

    def dns_packets(self, count):
        for _ in range(count):
            self.assertEqual(self.dns_firewall.packet(4, "127.0.0.11", 41023, "udp", original_port=53), "REJECT")

    def exercise_interval(self, mode="success", *, socket_sampler=None, sample_seconds=None, sleep_step=None):
        facts, messages, clock = {}, {}, [200.0]
        stop_at = [None]
        socket_sampler = mock.Mock() if socket_sampler is None else socket_sampler
        def end_native():
            if mode == "cancelled":
                tiny.interrupted(15, None)
            elif mode == "timeout":
                clock[0] = 900 - tiny.FINISH_SECONDS - tiny.CLEANUP_SECONDS
            else:
                messages["finish.json"] = {**self.binding, "native_outcome": mode}
        def sleep(seconds):
            clock[0] += seconds if sleep_step is None else sleep_step
            if stop_at[0] is not None and clock[0] >= stop_at[0]:
                stop_at[0] = None
                end_native()
        box = mock.Mock()
        box.read.side_effect = lambda name: messages.get(name)
        def write(name, value):
            messages[name] = json.loads(json.dumps(value))
            if name == "active.json":
                self.ip_packets(1)
                messages["sample.json"] = self.binding
            elif name == "sampled.json":
                messages["hosts.json"] = self.binding
            elif name == "hosts-sampled.json":
                self.dns_packets(1)
                messages["dns.json"] = self.binding
            elif name == "dns-sampled.json":
                messages["native-start.json"] = self.binding
                if mode == "insufficient":
                    clock[0] = 286
            elif name == "native-ready.json":
                self.ip_packets(2)
                self.dns_packets(3)
                messages["native.json"] = self.binding
                if sample_seconds is None:
                    clock[0] += tiny.NATIVE_SECONDS
                    end_native()
                else:
                    stop_at[0] = clock[0] + sample_seconds
        box.write.side_effect = write
        self.ip_packets(10)
        with mock.patch.object(tiny.time, "monotonic", side_effect=lambda: clock[0]), \
                mock.patch.object(tiny.time, "sleep", side_effect=sleep), \
                mock.patch.object(tiny, "STOPPED", False):
            try:
                tiny.observe_native_interval(tiny.Diagnostics(), facts, box, self.binding, self.ip, self.dns,
                                             lambda: None, 900, "mailbox", socket_sampler)
            except tiny.Refusal:
                if mode not in ("cancelled", "timeout", "insufficient"):
                    raise
        return facts, messages

    def test_insufficient_time_after_controls_publishes_no_native_permission(self):
        facts, messages = self.exercise_interval("insufficient")
        self.assertIn("lookup_dns_rules", facts)
        self.assertNotIn("native-ready.json", messages)
        self.assertNotIn("native.json", messages)
        self.assertNotIn("native_finished", facts)

    def test_full_native_interval_excludes_before_controls_and_after_traffic_per_rule(self):
        facts, messages = self.exercise_interval()
        self.ip_packets(20)
        self.dns_packets(20)
        window = facts["native_window"]
        self.assertTrue(window["available"])
        self.assertEqual((window["ip"]["packets_delta"], window["dns"]["packets_delta"]), (2, 3))
        self.assertEqual([(row["family"], row["packets_delta"]) for row in window["ip"]["rules"]], [(4, 2), (6, 0)])
        self.assertEqual([row["packets_delta"] for row in window["dns"]["rules"]], [3, 0])
        self.assertEqual(window["ip"]["rules"][0]["start"]["packets"], 11)
        self.assertEqual(window["dns"]["rules"][0]["start"]["packets"], 1)
        self.assertGreaterEqual(facts["native_end_observation_begin"], facts["native_start_observation_end"] + 360)
        self.assertTrue(facts["native_finished"])
        self.assertIn("native-ready.json", messages)
        self.assertFalse(self.ip_firewall.chains[4]["OUTPUT"])

    def test_socket_samples_stay_inside_native_counters_through_finish_cancel_and_timeout(self):
        for mode in ("success", "failure", "cancelled", "timeout", "insufficient"):
            with self.subTest(mode=mode):
                proc = SocketProcFixture(self)
                proc.table("udp", [proc.row("udp", 701)])
                proc.process(101, "node", fds={3: "socket:[701]"})
                sampler = proc.sampler()
                facts, _ = self.exercise_interval(mode, socket_sampler=sampler, sample_seconds=3)
                samples = facts["native_socket_samples"]
                if mode == "insufficient":
                    self.assertEqual(samples["status"], "not-started")
                    self.assertEqual(samples["samples"], [])
                    proc.network.verify.assert_not_called()
                else:
                    self.assertGreaterEqual(len(samples["samples"]), 2)
                    for row in samples["samples"]:
                        self.assertEqual(row["programs"], [{"program": "node", "processes": 1, "sockets": 1}])
                        self.assertGreaterEqual(row["started"], facts["native_start_observation_end"])
                        self.assertLessEqual(row["ended"], facts["native_end_observation_begin"])
                    self.assertTrue(facts["native_window"]["available"])
                    self.assertIn("native_end", facts)
                    self.assertEqual(facts.get("native_finished", False), mode in ("success", "failure"))
                    if mode == "timeout":
                        self.assertEqual(samples["status"], "partial")
                        self.assertGreater(samples["last_sample_to_finish_seconds"], 1)
                with mock.patch.object(sampler, "_sample", side_effect=AssertionError("sampled after native end")):
                    sampler.poll()

    def test_sampler_failures_preserve_full_interval_end_counters_and_rule_cleanup(self):
        for phase in ("start", "poll", "finish"):
            for mode in ("success", "failure", "cancelled", "timeout"):
                with self.subTest(phase=phase, mode=mode):
                    if not self.ip.created:
                        self.ip.install()
                        self.dns.install()
                    proc = SocketProcFixture(self)
                    proc.table("udp", [proc.row("udp", 701)])
                    proc.process(101, "node", fds={3: "socket:[701]"})
                    sampler = proc.sampler()
                    original = getattr(sampler, phase)
                    def fail_observer(*args, **kwargs):
                        original(*args, **kwargs)
                        raise RuntimeError("private-sampler-detail /private/process")
                    with mock.patch.object(sampler, phase, side_effect=fail_observer) as failed:
                        facts, _ = self.exercise_interval(mode, socket_sampler=sampler,
                                                          sample_seconds=360, sleep_step=1)
                    failed.assert_called_once()
                    self.assertGreaterEqual(facts["native_end_observation_begin"],
                                            facts["native_start_observation_end"] + 360)
                    self.assertTrue(facts["native_window"]["available"])
                    self.assertEqual(facts["native_window"]["ip"]["packets_delta"], 2)
                    self.assertEqual(facts["native_window"]["dns"]["packets_delta"], 3)
                    samples = facts["native_socket_samples"]
                    self.assertEqual(samples["lifecycle_failures"][phase], 1)
                    self.assertEqual(samples["status"], "partial" if phase == "poll" else "unavailable")
                    self.assertNotIn("private-sampler-detail", json.dumps(samples))
                    self.assertNotIn("/private/process", json.dumps(samples))
                    self.assertEqual(facts.get("native_finished", False), mode in ("success", "failure"))
                    if mode in ("success", "failure"):
                        self.assertEqual(facts["native_outcome"], mode)
                    self.assertEqual(self.ip.attached, {4, 6})
                    self.assertEqual(self.dns.attached, {4})
                    self.dns.remove()
                    self.ip.remove()
                    empty = {4: {"OUTPUT": [], "FORWARD": []}, 6: {"OUTPUT": [], "FORWARD": []}}
                    self.assertEqual(self.ip_firewall.chains, empty)
                    self.assertEqual(self.dns_firewall.chains, empty)

    def test_observer_guards_do_not_swallow_core_owned_counter_failures(self):
        proc = SocketProcFixture(self)
        sampler = proc.sampler()
        actual = self.ip.snapshot
        calls = [0]
        def snapshot():
            calls[0] += 1
            if calls[0] == 4:
                raise tiny.Refusal("core-owned-counter-fixture")
            return actual()
        with mock.patch.object(self.ip, "snapshot", side_effect=snapshot), \
                mock.patch.object(sampler, "poll", side_effect=RuntimeError("private observer failure")):
            with self.assertRaisesRegex(tiny.Refusal, "core-owned-counter-fixture"):
                self.exercise_interval(socket_sampler=sampler, sample_seconds=360, sleep_step=1)
        self.assertEqual(calls[0], 4)
        self.assertEqual(self.ip.attached, {4, 6})
        self.assertEqual(self.dns.attached, {4})

    def test_cancellation_and_service_deadline_keep_end_counters_without_claiming_native_completion(self):
        for mode in ("cancelled", "timeout"):
            with self.subTest(mode=mode):
                facts, _ = self.exercise_interval(mode)
                self.assertTrue(facts["native_window"]["available"])
                self.assertNotIn("native_finished", facts)
                self.assertIn("native_end", facts)

    def test_missing_replaced_wrong_typed_and_reset_native_rules_cannot_be_zero(self):
        start = self.snapshot()
        self.ip_packets(2)
        self.dns_packets(3)
        end = self.snapshot()
        mutations = [
            lambda row: row.clear(),
            lambda row: row["ip"].pop(6),
            lambda row: row["dns"][4].update(chain_sha256="b" * 64),
            lambda row: row["ip"][4].update(jump_sha256="b" * 64),
            lambda row: row["ip"][4].update(rules_sha256="b" * 64),
            lambda row: row["dns"][4].update(references=True),
            lambda row: row["dns"][4]["counters"].pop(),
            lambda row: row["dns"][4]["counters"][0].update(packets=True),
            lambda row: row["ip"][4]["counters"][1].update(index=8),
            lambda row: row["ip"][4]["counters"][1].update(target_sha256=tiny.probe.hashed("RETURN")),
        ]
        for mutate in mutations:
            broken = copy.deepcopy(end)
            mutate(broken)
            with self.subTest(mutate=mutate):
                observed = tiny.native_counter_windows(start, broken)
                self.assertFalse(observed["available"])
                unavailable = [observed[kind] for kind in ("ip", "dns") if not observed[kind]["available"]]
                self.assertTrue(unavailable)
                self.assertTrue(all(row["packets_delta"] is None and row["bytes_delta"] is None for row in unavailable))
        reset = tiny.native_counter_windows(end, start)
        self.assertFalse(reset["available"])
        self.assertFalse(reset["ip"]["monotonic"])
        self.assertFalse(reset["dns"]["monotonic"])

    def test_zero_native_packets_require_two_real_matching_snapshots(self):
        start = self.snapshot()
        result = tiny.native_counter_windows(start, copy.deepcopy(start))
        self.assertTrue(result["available"])
        self.assertTrue(all(result[kind]["unchanged"] for kind in ("ip", "dns")))
        self.assertFalse(tiny.native_counter_windows(start, {})["available"])


class NativeAdmissionControls(unittest.TestCase):
    def setUp(self):
        self.binding = {"head": "1" * 40, "ref": tiny.probe.REF, "run_id": "123", "run_attempt": "1",
                        "event": "workflow_dispatch", "check_run_id": "456", "nonce": "4" * 64,
                        "sources": {"controller": "2" * 64, "probe": "3" * 64}}
        self.ready = {**self.binding, "budget": {"service_deadline": 900}}
        self.report = {**self.binding, "begin_complete": True, "native_step_admitted": False,
                       "controller_native_ready": self.ready}

    def test_matching_begin_admits_only_once_before_the_fixed_native_command(self):
        box = mock.Mock()
        box.read.side_effect = lambda name: self.ready if name == "native-ready.json" else None
        with mock.patch.object(tiny, "bound_report", return_value=(Path("checkout"), self.binding, self.report)), \
                mock.patch.object(tiny, "Mailbox", return_value=box), \
                mock.patch.object(tiny.time, "monotonic", return_value=285), \
                mock.patch.object(tiny, "write_report") as write:
            tiny.admit_native(Path("plan.json"), Path("report.json"))
            with self.assertRaisesRegex(tiny.Refusal, "native-begin-missing-or-replayed"):
                tiny.admit_native(Path("plan.json"), Path("report.json"))
        box.write.assert_called_once_with("native.json", self.binding)
        self.assertTrue(self.report["native_step_admitted"])
        write.assert_called_once_with(Path("report.json"), self.report)

    def test_remaining_time_refusal_sends_no_native_admission(self):
        box = mock.Mock()
        box.read.side_effect = lambda name: self.ready if name == "native-ready.json" else None
        with mock.patch.object(tiny, "bound_report", return_value=(Path("checkout"), self.binding, self.report)), \
                mock.patch.object(tiny, "Mailbox", return_value=box), \
                mock.patch.object(tiny.time, "monotonic", return_value=286), \
                mock.patch.object(tiny, "write_report") as write:
            with self.assertRaisesRegex(tiny.Refusal, "insufficient-native-time"):
                tiny.admit_native(Path("plan.json"), Path("report.json"))
        box.write.assert_not_called()
        write.assert_not_called()
        self.assertFalse(self.report["native_step_admitted"])
        box.close.assert_called_once_with()

    def test_full_native_limit_and_both_reserves_are_admitted_at_the_boundary(self):
        with mock.patch.object(tiny, "STOPPED", False):
            budget = tiny.native_budget(900, now=285)
            self.assertEqual(budget["remaining_seconds"], 615)
            self.assertEqual(budget["native_seconds"], 360)
            for deadline in (None, True, float("inf"), float("nan")):
                with self.subTest(deadline=deadline), self.assertRaises(tiny.Refusal):
                    tiny.native_budget(deadline, now=0)
            with self.assertRaises(tiny.Refusal):
                tiny.native_budget(900, now=285.001)

    def test_changed_source_ready_binding_stop_and_replay_refuse_admission(self):
        for mode in ("source", "rule-window", "stopped", "replayed"):
            with self.subTest(mode=mode):
                ready = copy.deepcopy(self.ready)
                report = copy.deepcopy(self.report)
                if mode == "source":
                    ready["sources"]["controller"] = "5" * 64
                elif mode == "rule-window":
                    ready["native_start"] = {}
                elif mode == "replayed":
                    report["native_step_admitted"] = True
                box = mock.Mock()
                box.read.side_effect = lambda name: ready if name == "native-ready.json" else (
                    self.binding if name == "stop.json" and mode == "stopped" else None)
                with mock.patch.object(tiny, "bound_report", return_value=(Path("checkout"), self.binding, report)), \
                        mock.patch.object(tiny, "Mailbox", return_value=box), \
                        mock.patch.object(tiny.time, "monotonic", return_value=200), \
                        mock.patch.object(tiny, "write_report") as write:
                    with self.assertRaises(tiny.Refusal):
                        tiny.admit_native(Path("plan.json"), Path("report.json"))
                box.write.assert_not_called()
                write.assert_not_called()

    def test_saved_report_from_another_source_is_refused_before_mailbox_access(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            report = {**self.report, "sources": {"controller": "f" * 64, "probe": "3" * 64}}
            path = root / "report.json"
            path.write_text(json.dumps(report))
            with mock.patch.object(tiny, "admitted", return_value=(root, {}, self.binding)), \
                    mock.patch.object(tiny, "Mailbox") as box:
                with self.assertRaisesRegex(tiny.Refusal, "binding-mismatch"):
                    tiny.admit_native(root / "plan.json", path)
            box.assert_not_called()

    def test_fixed_native_command_is_not_invoked_after_gate_refusal_and_preserves_native_failure(self):
        wrapper = Path(__file__).with_name("browser-controller-tiny.sh")
        for gate_status, native_status in ((7, 0), (0, 9), (0, 0)):
            with self.subTest(gate_status=gate_status, native_status=native_status), tempfile.TemporaryDirectory() as temporary:
                root = Path(temporary)
                scripts, binaries = root / ".github/scripts", root / "bin"
                scripts.mkdir(parents=True)
                binaries.mkdir()
                python = binaries / "python3"
                python.write_text('#!/bin/sh\nprintf "%s\\n" "$3" >> "$TRACE"\n'
                                  'if [ "$3" = admit-native ]; then exit "$GATE_STATUS"; fi\n')
                python.chmod(0o755)
                native = scripts / "dispatch-browser-shard-by-name.sh"
                native.write_text('#!/bin/sh\nprintf "native:%s\\n" "$*" >> "$TRACE"\nexit "$NATIVE_STATUS"\n')
                native.chmod(0o755)
                trace = root / "trace"
                environment = {**os.environ, "PATH": str(binaries) + ":" + os.environ["PATH"], "TRACE": str(trace),
                               "GATE_STATUS": str(gate_status), "NATIVE_STATUS": str(native_status)}
                observed = tiny.subprocess.run(["sh", str(wrapper), "run", "plan.json", "report.json"],
                                               cwd=root, env=environment, capture_output=True, text=True, timeout=5)
                self.assertEqual(observed.returncode, gate_status or native_status)
                calls = trace.read_text().splitlines()
                self.assertEqual(calls, ["admit-native", "stop"] if gate_status else [
                    "admit-native", "native:run dispatch-browser chromium-alone 1"])
                refused = tiny.subprocess.run(["sh", str(wrapper), "arbitrary-target", "plan.json", "report.json"],
                                              cwd=root, env=environment, capture_output=True, text=True, timeout=5)
                self.assertEqual(refused.returncode, 2)
                self.assertEqual(trace.read_text().splitlines().count("native:run dispatch-browser chromium-alone 1"),
                                 0 if gate_status else 1)

    def test_native_outcome_does_not_become_controller_or_cleanup_success(self):
        for native_outcome, cleanup in (("failure", True), ("cancelled", True), ("success", False)):
            with self.subTest(native_outcome=native_outcome, cleanup=cleanup):
                success = {"outcome": "success", "child_reaped": True, "exception": None, "errno": 0,
                           "result_count": 1, "name_sha256": tiny.probe.hashed(tiny.OUTSIDE_NAME)}
                failure = {**success, "outcome": "failure", "exception": "gaierror", "errno": socket.EAI_AGAIN}
                report = {**self.report, "native_step_admitted": True, "complete": False,
                          "controller_native_ready": {"native_start": {}},
                          "before": {"4": {"outcome": "connected"}, "6": {"outcome": "unrouted"}},
                          "during": {"4": {"outcome": "refused"}, "6": {"outcome": "unrouted"}},
                          "outside_name_lookup_before": success, "outside_name_lookup": failure,
                          "hosts_during": {"proven": True}, "hosts_dns_window": {"unchanged": True}}
                box = mock.Mock()
                box.read.return_value = None
                box.wait.return_value = {"cleanup_complete": cleanup, "native_finished": True, "native_start": {},
                                         "job_firewall_restoration_verified": cleanup,
                                         "native_socket_samples": {"status": "unavailable"},
                                         "runner_unchanged": True, "failure": None}
                with mock.patch.object(tiny, "bound_report", return_value=(Path("checkout"), self.binding, report)), \
                        mock.patch.object(tiny, "Mailbox", return_value=box), \
                        mock.patch.object(tiny, "write_report") as write, \
                        mock.patch.object(tiny, "loopback", return_value={}), \
                        mock.patch.object(tiny, "outside_name_lookup", return_value=success), \
                        mock.patch.object(tiny, "ipv4_counter_proof", return_value={"counted": True}), \
                        mock.patch.object(tiny, "dns_counter_proof", return_value={"counted": True}), \
                        mock.patch.object(tiny, "native_counter_windows", return_value={"available": True}), \
                        mock.patch.object(tiny, "canaries", return_value={
                            4: {"outcome": "connected"}, 6: {"outcome": "unrouted"}}) as canaries:
                    if cleanup:
                        tiny.finish(Path("plan.json"), Path("report.json"), native_outcome)
                    else:
                        with self.assertRaisesRegex(tiny.Refusal, "controller-restoration-incomplete"):
                            tiny.finish(Path("plan.json"), Path("report.json"), native_outcome)
                self.assertEqual(write.call_args.args[1]["native_outcome"], native_outcome)
                self.assertEqual(report["cleanup_status"], "success" if cleanup else "failure")
                self.assertEqual(report["controller_status"], "success" if cleanup else "failure")
                self.assertEqual(report["complete"], cleanup)
                self.assertEqual(report["socket_sampler_status"], "unavailable")
                self.assertEqual(box.write.call_args.args[0], "finish.json")
                if not cleanup:
                    canaries.assert_not_called()
                box.close.assert_called_once_with()


class NativeServiceCleanupControls(unittest.TestCase):
    def test_native_failure_cancellation_and_timeout_restore_both_owned_rule_sets(self):
        job, controller, network = topology_fixture()
        workspace = "/home/runner/work/legion/legion"
        scope = tiny.topology(job, controller, network, workspace)
        scope["veth"] = "veth-fixture"
        local = {"namespace": [5, 9], "ipv4": scope["job_addresses"][4], "ipv6": [], "index": 2, "iflink": 3}
        peers = [{"ifindex": 3, "ifname": scope["veth"], "link_index": 2, "master": scope["bridge"],
                  "linkinfo": {"info_kind": "veth"}}]
        addresses = [{"ifname": "eth0", "ifindex": 2, "addr_info": [{"family": "inet", "local": local["ipv4"]}]}]
        runner, process = {"fixture": True}, {"pid": scope["job_pid"], "start_ticks": 17}
        forward = {family: {"available": True, "configuration_sha256": str(family) * 64} for family in (4, 6)}
        binding = {"head": "1" * 40, "ref": tiny.probe.REF, "event": "workflow_dispatch",
                   "run_id": "123", "run_attempt": "1", "check_run_id": "456",
                   "sources": {"controller": "2" * 64, "probe": "3" * 64}}
        request = {**binding, "nonce": "4" * 64, "plan": {}, "job_id": job["Id"], "local": local,
                   "nameservers_sha256": tiny.probe.hashed(["127.0.0.11"])}
        configuration = tiny.JobNetwork.configuration
        def network_output(arguments):
            if arguments == ["/usr/bin/stat", "-Lc", "%d:%i", "/proc/self/ns/net"]:
                return "5:9"
            self.assertIn(arguments, (["/usr/sbin/iptables-save"], ["/usr/sbin/ip6tables-save"]))
            return ""
        def host(arguments, **kwargs):
            if "address" in arguments:
                return json.dumps(addresses)
            return json.dumps([] if "route" in arguments else peers)
        for outcome in ("failure", "cancelled", "timeout"):
            with self.subTest(outcome=outcome):
                ip_firewall, dns_firewall = DNSFirewall(), DNSFirewall()
                ip_before, dns_before = copy.deepcopy(ip_firewall.chains), copy.deepcopy(dns_firewall.chains)
                box, socket_surface, job_network = mock.Mock(), mock.Mock(), mock.Mock()
                box.wait.return_value = request
                box.read.return_value = None
                job_network.firewall.side_effect = dns_firewall
                job_network.backend.return_value = "nf_tables"
                job_network.run.side_effect = network_output
                job_network.configuration.side_effect = lambda: configuration(job_network)
                diagnostic = tiny.Diagnostics()
                actual_run = diagnostic.run
                source_stat = mock.Mock()
                def run(stage, path, action, *args, **kwargs):
                    supplied = {
                        "controller-self": ({"host_init_relation_verified": True}, runner), "source-run-binding": binding,
                        "signal-mailbox-open": box, "source-bind-identity": source_stat,
                        "host-source-bind-identity": source_stat, "source-bind-equality": None,
                        "evidence-mailbox-open": box,
                    }
                    return supplied[stage] if stage in supplied else actual_run(stage, path, action, *args, **kwargs)
                diagnostic.run = run
                def observe(diagnostic, facts, channel, bound, owned, dns_owned, verify, deadline, path, socket_sampler):
                    self.assertEqual(owned.attached, {4, 6})
                    self.assertEqual(dns_owned.attached, {4})
                    self.assertEqual(deadline, 900)
                    if outcome == "cancelled":
                        tiny.interrupted(15, None)
                    if outcome == "timeout":
                        raise TimeoutError("native-fixture-timeout")
                    raise tiny.Refusal("native-fixture-" + outcome)
                observation = mock.Mock(side_effect=observe)
                patches = (
                    mock.patch.object(tiny, "Diagnostics", return_value=diagnostic),
                    mock.patch.dict(tiny.os.environ, {"TINY_HOST_WORKSPACE": workspace}),
                    mock.patch.object(Path, "read_text", return_value="nameserver 127.0.0.11\n"),
                    mock.patch.object(tiny, "docker_surface", return_value=(socket_surface, {"available": True})),
                    mock.patch.object(tiny, "enter_pid1_network", return_value=([5, 8], [5, 7])),
                    mock.patch.object(tiny, "controller_identity", return_value=controller["Id"]),
                    mock.patch.object(tiny.probe, "admission"),
                    mock.patch.object(tiny.probe, "docker_get", side_effect=lambda surface, path: {
                        "/containers/" + controller["Id"] + "/json": controller,
                        "/containers/" + job["Id"] + "/json": job, "/networks/" + network["Id"]: network}[path]),
                    mock.patch.object(tiny, "namespace", side_effect=lambda pid: local["namespace"] if pid == scope["job_pid"] else [5, 7]),
                    mock.patch.object(tiny, "process_identity", return_value=process),
                    mock.patch.object(tiny, "runner_identity", return_value=runner),
                    mock.patch.object(tiny, "host", side_effect=host),
                    mock.patch.object(tiny, "rule_preflight"),
                    mock.patch.object(tiny, "JobNetwork", return_value=job_network),
                    mock.patch.object(tiny, "firewall", side_effect=ip_firewall),
                    mock.patch.object(tiny, "observe_native_interval", observation),
                    mock.patch.object(tiny, "forward_observation", return_value=forward),
                    mock.patch.object(tiny.time, "monotonic", return_value=200),
                    mock.patch.object(tiny.os.path, "samestat", return_value=True),
                    mock.patch.object(tiny, "STOPPED", False),
                    mock.patch("builtins.print"),
                )
                with ExitStack() as stack:
                    for patcher in patches:
                        stack.enter_context(patcher)
                    self.assertEqual(tiny.service(0, binding["sources"]), 1)
                observation.assert_called_once()
                self.assertEqual(ip_firewall.chains, ip_before)
                self.assertEqual(dns_firewall.chains, dns_before)
                done = next(call.args[1] for call in box.write.call_args_list if call.args[0] == "done.json")
                self.assertTrue(done["cleanup_complete"], done)
                self.assertTrue(done["job_firewall_restoration_verified"])
                self.assertTrue(done["job_firewall_configuration_unchanged"])
                for family in (4, 6):
                    restored = done["job_firewall_table_cleanup"][family]
                    self.assertTrue(restored["exact"] and restored["restored"])
                    self.assertIsNone(restored["equivalence"])
                self.assertEqual(done["failure"]["exception"], "TimeoutError" if outcome == "timeout" else "Refusal")
                self.assertFalse(done["native_finished"])
                job_network.close.assert_called_once_with()
                socket_surface.close.assert_called_once_with()


class SocketProcFixture:
    def __init__(self, test):
        temporary = tempfile.TemporaryDirectory()
        test.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name) / "proc"
        self.root.mkdir()
        self.markers = Path(temporary.name) / "namespaces"
        self.markers.mkdir()
        self.job_id, self.other_id = "a" * 64, "b" * 64
        self.servers = ["192.0.2.53", "2001:db8::53"]
        self.process(100, "init")
        current = (self.root / "100/ns/net").stat()
        self.network = mock.Mock(pid=100, process={"pid": 100, "start_ticks": 11},
                                 expected=[current.st_dev, current.st_ino])
        for table in ("tcp", "udp", "tcp6", "udp6"):
            self.table(table, [])

    def identity(self, pid, ticks=11):
        fields = ["S"] + ["0"] * 19
        fields[19] = str(ticks)
        (self.root / str(pid) / "stat").write_text(f"{pid} (fixture) " + " ".join(fields) + "\n")

    def process(self, pid, name, *, container=None, net="job", pid_space="job", suffix="", fds=None):
        path = self.root / str(pid)
        (path / "ns").mkdir(parents=True)
        (path / "fd").mkdir()
        self.identity(pid)
        (path / "comm").write_bytes((name.encode() if isinstance(name, str) else name) + b"\n")
        (path / "cgroup").write_text("0::/system.slice/docker-" + (container or self.job_id) + ".scope" + suffix + "\n")
        for kind, label in (("net", net), ("pid", pid_space)):
            marker = self.markers / (kind + "-" + label)
            marker.touch(exist_ok=True)
            os.link(marker, path / "ns" / kind)
        for fd, target in (fds or {}).items():
            (path / "fd" / str(fd)).symlink_to(target)
        return path

    def table(self, name, rows):
        path = self.root / "100/net"
        path.mkdir(exist_ok=True)
        header = "sl local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n"
        (path / name).write_text(header + "".join(rows))

    def row(self, table, inode, remote=None, port=53):
        family = 6 if table.endswith("6") else 4
        address = ipaddress.ip_address(remote or self.servers[family == 6])
        packed = address.packed
        encoded = "".join(f"{int.from_bytes(packed[index:index + 4], tiny.sys.byteorder):08X}"
                          for index in range(0, len(packed), 4))
        local = "0" * (32 if family == 6 else 8)
        return f"0: {local}:C001 {encoded}:{port:04X} 01 00000000:00000000 00:00000000 00000000 1001 0 {inode}\n"

    def sampler(self):
        return tiny.NameserverSocketSampler(self.network, self.job_id, self.servers, proc=self.root)

    def sample(self, sampler=None):
        sampler = self.sampler() if sampler is None else sampler
        sampler.start(10)
        with mock.patch.object(tiny.time, "monotonic", return_value=10), mock.patch.object(tiny, "STOPPED", False):
            sampler.poll()
        return sampler.finish(10.5)


class NameserverSocketSamplerControls(unittest.TestCase):
    def test_tcp_udp_ipv4_ipv6_and_shared_fds_join_only_job_processes(self):
        proc = SocketProcFixture(self)
        proc.table("tcp", [proc.row("tcp", 701)])
        proc.table("udp", [proc.row("udp", 702)])
        proc.table("tcp6", [proc.row("tcp6", 703, "::ffff:192.0.2.53")])
        proc.table("udp6", [proc.row("udp6", 704)])
        proc.process(101, "node", fds={3: "socket:[701]", 4: "socket:[701]", 5: "socket:[702]", 6: "/private/file"})
        proc.process(102, "node", suffix="/child", fds={3: "socket:[701]"})
        proc.process(103, "chrome", fds={3: "socket:[703]", 4: "socket:[704]"})
        proc.process(104, "foreign-job", container=proc.other_id, fds={3: "socket:[701]"})
        proc.process(105, "foreign-net", net="other", fds={3: "socket:[701]"})
        proc.process(106, "nested-node", pid_space="child", suffix="/nested", fds={3: "socket:[701]"})
        outside = proc.process(107, "other-root", fds={3: "socket:[701]"})
        (outside / "cgroup").write_text("0::/different.slice/docker-" + proc.job_id + ".scope\n")
        report = proc.sample()
        row = report["samples"][0]
        self.assertEqual(report["status"], "available")
        self.assertEqual(row["programs"], [{"program": "chrome", "processes": 1, "sockets": 2},
                                           {"program": "nested-node", "processes": 1, "sockets": 1},
                                           {"program": "node", "processes": 2, "sockets": 2}])
        self.assertEqual(row["coverage"]["table_reads"], 8)
        self.assertEqual(row["coverage"]["matching_sockets"], 4)
        self.assertEqual(row["coverage"]["attributed_sockets"], 4)
        self.assertEqual(row["coverage"]["processes_excluded"], 3)
        self.assertEqual(row["coverage"]["unattributed_sockets"], 0)

    def test_unconnected_udp_foreign_destinations_and_other_ports_are_not_attributed(self):
        proc = SocketProcFixture(self)
        proc.table("udp", [proc.row("udp", 701, "0.0.0.0", 0), proc.row("udp", 702, "192.0.2.99"),
                           proc.row("udp", 703, port=443)])
        proc.process(101, "node", fds={3: "socket:[701]", 4: "socket:[702]", 5: "socket:[703]"})
        row = proc.sample()["samples"][0]
        self.assertTrue(row["scope_verified"])
        self.assertEqual(row["coverage"]["table_reads"], 8)
        self.assertEqual(row["coverage"]["matching_sockets"], 0)
        self.assertEqual(row["programs"], [])

    def test_missing_or_wrong_job_scope_never_falls_back_to_host_processes(self):
        for fault in ("root-cgroup", "foreign-cgroup", "malformed-cgroup", "job-reused", "job-net-changed"):
            with self.subTest(fault=fault):
                proc = SocketProcFixture(self)
                proc.table("udp", [proc.row("udp", 701)])
                proc.process(101, "node", fds={3: "socket:[701]"})
                if fault == "root-cgroup":
                    (proc.root / "100/cgroup").write_text("0::/\n")
                elif fault == "foreign-cgroup":
                    (proc.root / "100/cgroup").write_text("0::/docker/" + proc.other_id + "\n")
                elif fault == "malformed-cgroup":
                    (proc.root / "100/cgroup").write_text("private unsupported scope\n")
                elif fault == "job-reused":
                    proc.identity(100, 12)
                else:
                    proc.network.expected = [0, 0]
                row = proc.sample()["samples"][0]
                self.assertEqual(row["status"], "unavailable")
                self.assertFalse(row["scope_verified"])
                self.assertEqual(row["programs"], [])
                self.assertEqual(row["coverage"]["processes_scanned"], 0)

    def test_owner_incarnation_namespace_cgroup_and_socket_races_discard_attribution(self):
        for fault in ("reused", "gone", "namespace", "cgroup", "fd-gone", "socket-gone"):
            with self.subTest(fault=fault):
                proc = SocketProcFixture(self)
                proc.table("udp", [proc.row("udp", 701)])
                owner = proc.process(101, "node", fds={3: "socket:[701]"})
                actual_readlink = tiny.os.readlink
                changed = [False]
                def readlink(path, **kwargs):
                    value = actual_readlink(path, **kwargs)
                    if value == "socket:[701]" and not changed[0]:
                        changed[0] = True
                        if fault == "reused":
                            proc.identity(101, 12)
                        elif fault == "gone":
                            (owner / "stat").unlink()
                        elif fault == "namespace":
                            (owner / "ns/net").unlink()
                            (owner / "ns/net").write_text("different namespace")
                        elif fault == "cgroup":
                            (owner / "cgroup").write_text("0::/docker/" + proc.other_id + "\n")
                        elif fault == "fd-gone":
                            raise FileNotFoundError(errno.ENOENT, "private descriptor")
                        else:
                            proc.table("udp", [])
                    return value
                with mock.patch.object(tiny.os, "readlink", side_effect=readlink):
                    row = proc.sample()["samples"][0]
                self.assertTrue(changed[0])
                self.assertEqual(row["programs"], [])
                self.assertGreater(row["issues"]["races"], 0)
                self.assertNotEqual(row["status"], "available")

    def test_missing_or_malformed_tables_and_permissions_are_not_empty_complete_scans(self):
        for fault in ("missing", "malformed", "permission"):
            with self.subTest(fault=fault):
                proc = SocketProcFixture(self)
                proc.table("udp", [proc.row("udp", 701)])
                proc.process(101, "node", fds={3: "socket:[701]"})
                if fault == "missing":
                    (proc.root / "100/net/tcp6").unlink()
                elif fault == "malformed":
                    (proc.root / "100/net/tcp6").write_text("private malformed table\n")
                actual_open = tiny.os.open
                def open_file(path, flags, *args, **kwargs):
                    if fault == "permission" and path == "fd":
                        raise PermissionError(errno.EACCES, "private permission", "/private/process")
                    return actual_open(path, flags, *args, **kwargs)
                with mock.patch.object(tiny.os, "open", side_effect=open_file):
                    report = proc.sample()
                row = report["samples"][0]
                self.assertEqual(row["status"], "partial")
                if fault == "permission":
                    self.assertEqual(row["programs"], [])
                    self.assertGreater(row["issues"]["permission"], 0)
                    self.assertEqual(row["coverage"]["unattributed_sockets"], 1)
                else:
                    self.assertEqual(row["programs"], [{"program": "node", "processes": 1, "sockets": 1}])
                    self.assertEqual(row["coverage"]["table_reads"], 6)
                self.assertNotIn("private", json.dumps(report))

    def test_program_names_are_not_stripped_and_unrepresentable_names_remain_unknown(self):
        for name, expected, partial in ((" node ", " node ", False), ("λ-client", "λ-client", False),
                                        ("123456789abcdef", "123456789abcdef", True),
                                        (b"\xff", None, True), ("bad\nname", None, True)):
            with self.subTest(name=name):
                proc = SocketProcFixture(self)
                proc.table("udp", [proc.row("udp", 701)])
                proc.process(101, name, fds={3: "socket:[701]"})
                row = proc.sample()["samples"][0]
                self.assertEqual(row["programs"], [] if expected is None else [
                    {"program": expected, "processes": 1, "sockets": 1}])
                self.assertEqual(row["status"], "partial" if partial else "available")
                if expected is None:
                    self.assertEqual(row["coverage"]["unattributed_sockets"], 1)
                if expected == "123456789abcdef":
                    self.assertEqual(row["coverage"]["names_at_kernel_limit"], 1)

    def test_read_process_descriptor_table_and_program_bounds_are_explicit(self):
        cases = (("SOCKET_MAX_PROCESSES", 1), ("SOCKET_MAX_PROCESS_FDS", 1), ("SOCKET_MAX_FDS", 1),
                 ("SOCKET_TABLE_BYTES", 16), ("SOCKET_MAX_TABLE_ROWS", 0), ("SOCKET_MAX_PROGRAMS", 1))
        for bound, value in cases:
            with self.subTest(bound=bound):
                proc = SocketProcFixture(self)
                proc.table("udp", [proc.row("udp", 701), proc.row("udp", 702)])
                proc.process(101, "node", fds={3: "socket:[701]", 4: "socket:[702]"})
                proc.process(102, "chrome", fds={3: "socket:[702]"})
                with mock.patch.object(tiny, bound, value):
                    row = proc.sample()["samples"][0]
                self.assertNotEqual(row["status"], "available")
                if bound == "SOCKET_MAX_PROGRAMS":
                    self.assertEqual(len(row["programs"]), 1)
                    self.assertEqual(row["coverage"]["programs_omitted"], 1)
                else:
                    self.assertGreater(row["issues"]["bounds"], 0)

    def test_report_growth_cadence_gaps_and_post_finish_reads_are_bounded(self):
        proc = SocketProcFixture(self)
        proc.table("udp", [proc.row("udp", 701)])
        proc.process(101, "node", fds={3: "socket:[701]"})
        sampler = proc.sampler()
        sampler.start(10)
        clock = [10]
        with mock.patch.object(tiny.time, "monotonic", side_effect=lambda: clock[0]), \
                mock.patch.object(tiny, "SOCKET_MAX_SAMPLES", 2):
            sampler.poll()
            clock[0] = 10.5
            sampler.poll()
            self.assertEqual(len(sampler.samples), 1)
            clock[0] = 13
            sampler.poll()
            clock[0] = 14
            sampler.poll()
            report = sampler.finish(14.5)
            with mock.patch.object(sampler, "_sample", side_effect=AssertionError("sampler read after finish")):
                clock[0] = 20
                sampler.poll()
        self.assertEqual(report["status"], "partial")
        self.assertEqual(len(report["samples"]), 2)
        self.assertEqual(report["samples_omitted"], 1)
        self.assertEqual(report["missed_intervals"], 2)
        self.assertEqual(report["maximum_start_gap_seconds"], 3)
        with mock.patch.object(tiny, "SOCKET_REPORT_BYTES", 1):
            bounded = proc.sample()
        self.assertEqual(bounded["samples"], [])
        self.assertEqual(bounded["samples_omitted"], 1)
        self.assertEqual(bounded["status"], "unavailable")

    def test_deadline_interrupt_unknown_scope_and_program_only_public_shape(self):
        proc = SocketProcFixture(self)
        proc.table("udp", [proc.row("udp", 701)])
        proc.process(101, "node", fds={3: "socket:[701]"})
        sampler = proc.sampler()
        with mock.patch.object(tiny, "SOCKET_SAMPLE_SECONDS", 0):
            bounded = proc.sample(sampler)
        self.assertEqual(bounded["samples"][0]["status"], "unavailable")
        self.assertGreater(bounded["samples"][0]["issues"]["bounds"], 0)
        sampler = proc.sampler()
        sampler.start(10)
        with mock.patch.object(tiny.time, "monotonic", return_value=10), mock.patch.object(tiny, "STOPPED", True):
            sampler.poll()
        self.assertEqual(sampler.finish(11)["status"], "unavailable")
        report = proc.sample()
        forbidden = {"pid", "inode", "address", "cgroup", "argv", "cmdline", "environ", "environment", "fd", "exception"}
        def check(value):
            if isinstance(value, dict):
                self.assertFalse(forbidden & value.keys())
                for child in value.values():
                    check(child)
            elif isinstance(value, list):
                for child in value:
                    check(child)
        check(report)
        public = json.dumps(report)
        for private in (proc.job_id, proc.servers[0], proc.servers[1], "socket:[701]", "/system.slice/", "/private/"):
            self.assertNotIn(private, public)
        self.assertEqual(report["samples"][0]["programs"], [{"program": "node", "processes": 1, "sockets": 1}])

    def test_zero_inode_and_socket_appearing_during_scan_are_partial_not_negative_proof(self):
        proc = SocketProcFixture(self)
        proc.table("udp", [proc.row("udp", 0)])
        row = proc.sample()["samples"][0]
        self.assertEqual(row["status"], "partial")
        self.assertEqual(row["coverage"]["zero_inode_rows"], 2)
        self.assertEqual(row["programs"], [])
        proc.table("udp", [])
        sampler = proc.sampler()
        actual = sampler._tables
        reads = [0]
        def tables(directory, row, deadline):
            value = actual(directory, row, deadline)
            reads[0] += 1
            if reads[0] == 1:
                proc.table("udp", [proc.row("udp", 701)])
            return value
        with mock.patch.object(sampler, "_tables", side_effect=tables):
            row = proc.sample(sampler)["samples"][0]
        self.assertEqual(row["status"], "partial")
        self.assertEqual(row["programs"], [])
        self.assertGreater(row["issues"]["races"], 0)

    def test_all_owned_descriptors_close_after_read_failure_and_success(self):
        for denied in (False, True):
            with self.subTest(denied=denied):
                proc = SocketProcFixture(self)
                proc.table("udp", [proc.row("udp", 701)])
                proc.process(101, "node", fds={3: "socket:[701]"})
                opened = set()
                actual_open, actual_close = tiny.os.open, tiny.os.close
                def open_file(path, flags, *args, **kwargs):
                    if denied and path == "comm":
                        raise PermissionError(errno.EACCES, "private program path")
                    descriptor = actual_open(path, flags, *args, **kwargs)
                    opened.add(descriptor)
                    return descriptor
                def close_file(descriptor):
                    self.assertIn(descriptor, opened)
                    opened.remove(descriptor)
                    actual_close(descriptor)
                with mock.patch.object(tiny.os, "open", side_effect=open_file), \
                        mock.patch.object(tiny.os, "close", side_effect=close_file):
                    row = proc.sample()["samples"][0]
                self.assertEqual(opened, set())
                self.assertEqual(row["status"], "partial" if denied else "available")
                if denied:
                    self.assertEqual(row["coverage"]["names_unavailable"], 1)
                    self.assertEqual(row["programs"], [])
                else:
                    self.assertEqual(row["programs"], [{"program": "node", "processes": 1, "sockets": 1}])


class SocketReportEnvelopeControls(unittest.TestCase):
    def full_observations(self):
        proc = SocketProcFixture(self)
        proc.table("udp", [proc.row("udp", 701)])
        for index in range(tiny.SOCKET_MAX_PROGRAMS):
            proc.process(101 + index, "λ" * 6 + f"{index:02d}", fds={3: "socket:[701]"})
        row = proc.sample()["samples"][0]
        sampler = proc.sampler()
        sampler.start(10)
        for index in range(tiny.SOCKET_MAX_SAMPLES):
            sample = {**row, "started": 10.0 + index, "ended": 10.0 + index}
            size = len(tiny.message_bytes(sample))
            if sampler.used_bytes + size > tiny.SOCKET_REPORT_BYTES:
                break
            sampler.samples.append(sample)
            sampler.used_bytes += size
        sampler.omitted = tiny.SOCKET_MAX_SAMPLES - len(sampler.samples)
        self.assertLessEqual(sampler.used_bytes, tiny.SOCKET_REPORT_BYTES)
        self.assertTrue(sampler.samples)
        observations = sampler.finish(10.0 + tiny.SOCKET_MAX_SAMPLES)
        observations["lifecycle_failures"] = dict.fromkeys(("start", "poll", "finish"), 0)
        return observations

    def core(self):
        return {"head": "1" * 40, "run_id": "123", "run_attempt": "1", "nonce": "2" * 64,
                "native_outcome": "failure", "cleanup_complete": True,
                "native_window": {"ip": {"packets_delta": 2}, "dns": {"packets_delta": 3}},
                "native_start_observation_end": 10.0, "native_end_observation_begin": 410.0,
                "padding": ""}

    def roundtrip(self, document):
        with tempfile.TemporaryDirectory() as temporary:
            box = tiny.Mailbox(Path(temporary), os.geteuid())
            try:
                box.write("done.json", document)
                return box.read("done.json")
            finally:
                box.close()

    def test_full_bounded_observations_fit_at_the_exact_existing_mailbox_boundary(self):
        document = {**self.core(), "native_socket_samples": self.full_observations()}
        remaining = tiny.MAILBOX_BYTES - len(tiny.message_bytes(document))
        self.assertGreater(remaining, 0)
        document["padding"] = "x" * remaining
        self.assertEqual(len(tiny.message_bytes(document)), tiny.MAILBOX_BYTES)
        fitted = tiny.bounded_native_socket_report(document)
        self.assertEqual(fitted, document)
        self.assertEqual(self.roundtrip(fitted), document)

    def test_existing_report_pressure_discards_only_optional_observations_with_typed_unavailability(self):
        core = self.core()
        core["padding"] = "x" * (tiny.MAILBOX_BYTES - 512 - len(tiny.message_bytes(core)))
        observations = self.full_observations()
        document = {**core, "native_socket_samples": observations}
        self.assertGreater(len(tiny.message_bytes(document)), tiny.MAILBOX_BYTES)
        fitted = tiny.bounded_native_socket_report(document)
        self.assertLessEqual(len(tiny.message_bytes(fitted)), tiny.MAILBOX_BYTES)
        self.assertEqual({key: value for key, value in fitted.items() if key != "native_socket_samples"}, core)
        reduced = fitted["native_socket_samples"]
        self.assertEqual(reduced["status"], "unavailable")
        self.assertEqual(reduced["reason"], "mailbox-bound")
        self.assertEqual(reduced["samples"], [])
        self.assertEqual(reduced["samples_omitted"], len(observations["samples"]) + observations["samples_omitted"])
        self.assertEqual(self.roundtrip(fitted), fitted)

    def test_unserializable_observations_do_not_replace_core_native_or_cleanup_evidence(self):
        core = self.core()
        document = {**core, "native_socket_samples": {"status": "available", "samples": [object()]}}
        fitted = tiny.bounded_native_socket_report(document)
        self.assertEqual({key: value for key, value in fitted.items() if key != "native_socket_samples"}, core)
        self.assertEqual(fitted["native_socket_samples"]["status"], "unavailable")
        self.assertEqual(fitted["native_socket_samples"]["reason"], "serialization")
        self.assertIsNone(fitted["native_socket_samples"]["samples_omitted"])
        self.assertEqual(self.roundtrip(fitted), fitted)

    def test_core_report_that_already_exceeds_the_cap_still_refuses_instead_of_dropping_core_fields(self):
        core = self.core()
        core["padding"] = "x" * tiny.MAILBOX_BYTES
        fitted = tiny.bounded_native_socket_report({**core, "native_socket_samples": self.full_observations()})
        self.assertEqual({key: value for key, value in fitted.items() if key != "native_socket_samples"}, core)
        with self.assertRaisesRegex(tiny.Refusal, "oversized-message"):
            self.roundtrip(fitted)


if __name__ == "__main__":
    unittest.main()
