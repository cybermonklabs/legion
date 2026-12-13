import copy
import errno
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

import browser_container_probe as probe


class AdmissionControls(unittest.TestCase):
    def setUp(self):
        self.environment = {"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": probe.REF,
                            "LEGION_BROWSER_CONTAINER_PROBE": "true", "PROBE_PROJECT": "chromium-alone",
                            "GITHUB_JOB": "alone", "GITHUB_SHA": "1" * 40, "GITHUB_RUN_ID": "123", "GITHUB_RUN_ATTEMPT": "1"}
        self.plan = {"head": "1" * 40, "event": "workflow_dispatch", "run_id": "123", "run_attempt": "1",
                     "scope": "browser-container-probe", "selection_complete": True,
                     "outputs": {"browser_container_probe": "true"}, "requested": {"dispatch-browser": {"alone": [1]}},
                     "entries": [{"selected": True, "caller": "dispatch-browser", "unit": "alone", "leg": 1,
                                  "job": "alone", "workflow": ".github/workflows/dispatch-browser.yaml",
                                  "architecture": "x86-64", "matrix": {"project": "chromium-alone"}, "deadline_minutes": 18}]}

    def test_binding_refuses_other_source_run_uid_executor_or_extra_leg(self):
        result = probe.admission(self.plan, self.environment, "1" * 40, 1001)
        self.assertEqual((result["run_id"], result["effective_uid"], result["leg"]), ("123", 1001, 1))
        for field, value in (("GITHUB_SHA", "2" * 40), ("GITHUB_REF", "refs/heads/main"),
                             ("GITHUB_EVENT_NAME", "pull_request"), ("GITHUB_RUN_ATTEMPT", "2"),
                             ("LEGION_BROWSER_CONTAINER_PROBE", "false"), ("PROBE_PROJECT", "firefox-alone")):
            with self.subTest(field=field), self.assertRaises(ValueError):
                probe.admission(self.plan, {**self.environment, field: value}, "1" * 40, 1001)
        with self.assertRaises(ValueError):
            probe.admission(self.plan, self.environment, "1" * 40, 0)
        for change in (lambda p: p["entries"].append(copy.deepcopy(p["entries"][0])),
                       lambda p: p["entries"][0].update(deadline_minutes=19),
                       lambda p: p.update(selection_complete=False), lambda p: p.update(entries=[None]),
                       lambda p: p.update(outputs=None)):
            changed = copy.deepcopy(self.plan)
            change(changed)
            with self.assertRaises(ValueError):
                probe.admission(changed, self.environment, "1" * 40, 1001)

    def test_rejected_admission_runs_no_probe(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            plan = root / "plan.json"
            plan.write_text(json.dumps(self.plan))
            with mock.patch.dict(os.environ, self.environment, clear=True), mock.patch.object(os, "geteuid", return_value=0), \
                    mock.patch.object(probe.subprocess, "run", return_value=mock.Mock(stdout="1" * 40)), \
                    mock.patch.object(probe, "observe") as observe, \
                    mock.patch("sys.argv", ["probe", "--plan", str(plan), "--out", str(root / "report.json")]):
                self.assertEqual(probe.main(), 2)
                observe.assert_not_called()
                self.assertFalse((root / "report.json").exists())


class NamespaceControls(unittest.TestCase):
    def test_real_child_is_reaped_and_parent_identity_stays_unchanged(self):
        before = {name: probe.namespace_identity(name) for name in ("user", "net")}
        with mock.patch.object(probe, "namespace_child", return_value={"available": True, "steps": []}):
            observed = probe.namespace_probe("network")
        self.assertTrue(observed["child_reaped"])
        self.assertTrue(observed["parent_namespaces_unchanged"])
        self.assertEqual(before, {name: probe.namespace_identity(name) for name in before})

    def test_failed_child_is_unavailable_not_namespace_success(self):
        with mock.patch.object(probe, "namespace_child", side_effect=lambda _: os._exit(7)):
            observed = probe.namespace_probe("network")
        self.assertFalse(observed["available"])
        self.assertTrue(observed["child_reaped"])
        self.assertTrue(observed["parent_namespaces_unchanged"])

    def test_user_namespace_refusal_prevents_claiming_network_creation(self):
        libc = mock.Mock()
        libc.unshare.return_value = -1
        with mock.patch.object(probe.ctypes, "CDLL", return_value=libc), \
                mock.patch.object(probe.ctypes, "get_errno", return_value=errno.EPERM):
            observed = probe.namespace_child("user-then-network")
        self.assertEqual(observed["steps"], [{"namespace": "user", "created": False, "errno": errno.EPERM}])
        self.assertFalse(observed["user_namespace_changed"])
        self.assertFalse(observed["network_namespace_changed"])


class DockerControls(unittest.TestCase):
    def test_own_proc_evidence_requires_one_unambiguous_identity(self):
        first, second = "a" * 64, "b" * 64
        mount = "1 2 0:1 /var/lib/docker/containers/" + first + "/hostname /etc/hostname rw - ext4 /dev/x rw\n"
        self.assertEqual(probe.container_identity(mount, "0::/\n"), first)
        self.assertIsNone(probe.container_identity(mount, "0::/docker/" + second + "\n"))
        self.assertIsNone(probe.container_identity("", "0::/\n"))

    def test_attachment_requires_matching_live_container_and_hashes_private_values(self):
        identity = "a" * 64
        document = {"Id": identity, "State": {"Running": True}, "Config": {"Hostname": "fixture-container"},
                    "HostConfig": {"NetworkMode": "fixture-network", "IpcMode": "host", "Init": True},
                    "NetworkSettings": {"Networks": {"fixture-network": {"NetworkID": "b" * 64,
                        "EndpointID": "c" * 64, "IPAddress": "192.0.2.25", "GlobalIPv6Address": "2001:db8::25"}}}}
        projected = probe.attachment_projection(document, identity, "fixture-container")
        self.assertTrue(projected["ipc_host"] and projected["init_enabled"])
        for private in (identity, "fixture-network", "192.0.2.25", "2001:db8::25", "fixture-container"):
            self.assertNotIn(private, json.dumps(projected))
        for change in (lambda d: d.update(Id="d" * 64), lambda d: d["State"].update(Running=False),
                       lambda d: d["Config"].update(Hostname="another-container")):
            changed = copy.deepcopy(document)
            change(changed)
            with self.assertRaises(ValueError):
                probe.attachment_projection(changed, identity, "fixture-container")

    def test_mounted_socket_without_api_access_is_not_usable(self):
        fake = mock.Mock()
        fake.stat.return_value.st_mode = 0o140660
        with mock.patch.object(probe.os, "access", return_value=True), \
                mock.patch.object(probe, "docker_get", side_effect=PermissionError(errno.EACCES, "private path")):
            observed = probe.docker_observation(fake)
        self.assertTrue(observed["socket_present"] and observed["socket_is_socket"] and observed["uid_accessible"])
        self.assertFalse(observed["api_usable"])
        self.assertFalse(observed["attachment"]["available"])
        self.assertEqual(observed["errno"], errno.EACCES)
        self.assertNotIn("private path", json.dumps(observed))


class ObservationControls(unittest.TestCase):
    def test_status_projects_only_fixed_numeric_capability_and_seccomp_fields(self):
        text = "Name:\tfixture\nCapEff:\t0000000000000400\nSeccomp:\t2\nCapBnd:\tmalformed\n"
        fields = probe.capabilities(text)
        self.assertEqual(fields["CapEff"], {"available": True, "value": 1024})
        self.assertEqual(fields["Seccomp"], {"available": True, "value": 2})
        self.assertFalse(fields["CapBnd"]["available"])
        self.assertNotIn("fixture", json.dumps(fields))

    def test_canary_distinguishes_unrouted_refusal_timeout_and_unknown(self):
        for error, expected in ((OSError(errno.ENETUNREACH, "private"), "unrouted"),
                                (PermissionError(errno.EACCES, "private"), "refused"),
                                (TimeoutError("private"), "timeout"), (OSError(errno.EIO, "private"), "unavailable")):
            with self.subTest(expected=expected), mock.patch.object(probe.socket, "socket") as factory:
                factory.return_value.__enter__.return_value.connect.side_effect = error
                result = probe.tcp(6)
            self.assertEqual(result["outcome"], expected)
            self.assertEqual(result["phase"], "before-restriction")
            self.assertNotIn("private", json.dumps(result))

    def test_unavailable_capability_read_cannot_be_observationally_complete(self):
        original = Path.read_text
        def status_failure(path, *args, **kwargs):
            if path == Path("/proc/self/status"):
                raise PermissionError(errno.EACCES, "private")
            return original(path, *args, **kwargs)
        with mock.patch.object(Path, "read_text", status_failure), \
                mock.patch.object(probe, "docker_observation", return_value={"attachment": {"available": True}}), \
                mock.patch.object(probe, "local_attachment", return_value={"available": True}), \
                mock.patch.object(probe, "namespace_probe", return_value={"available": True, "child_reaped": True, "parent_namespaces_unchanged": True}), \
                mock.patch.object(probe, "tcp", return_value={"outcome": "connected"}):
            result = probe.observe({})
        self.assertFalse(result["observationally_complete"])
        self.assertFalse(result["confinement_proven"] or result["native_invoked"] or result["restriction_applied"])
        self.assertNotIn("private", json.dumps(result))


if __name__ == "__main__":
    unittest.main()
