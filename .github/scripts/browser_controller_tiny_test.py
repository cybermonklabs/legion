import copy
import errno
import ipaddress
import json
import os
from pathlib import Path
import tempfile
import unittest
import shlex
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
        with mock.patch.object(Path, "lstat", side_effect=FileNotFoundError(errno.ENOENT, "private")), \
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
        with mock.patch.object(Path, "lstat", side_effect=FileNotFoundError(errno.ENOENT, "private")), \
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


if __name__ == "__main__":
    unittest.main()
