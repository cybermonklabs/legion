import contextlib
import io
import json
import os
import re
import runpy
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch
from urllib.parse import urlsplit

import yaml

SCRIPT = Path(__file__).with_name("main-cache-parts.py")
WORKFLOW = Path(__file__).parents[1] / "workflows/main-cache.yaml"
MODULE = runpy.run_path(str(SCRIPT))
JOBS = yaml.safe_load(WORKFLOW.read_text())["jobs"]
# A step that runs a script of .github/scripts/ci-steps is read as the script it runs.
STEP_SCRIPT = re.compile(r"exec bash -e \.github/scripts/(ci-steps/[\w.-]+\.sh)")
for _step in (step for job in JOBS.values() for step in job.get("steps", [])):
    if _called := STEP_SCRIPT.fullmatch(_step.get("run", "").strip()):
        _step["run"] = (Path(__file__).parent / _called[1]).read_text()
DIVISION = {"a": ("a", "c/d"), "deep": ("a/b/deep",)}
PACKAGES = {
    "": "rest",
    "new-tomorrow": "rest",
    "a": "a",
    "a/new-tomorrow": "a",
    "a/b": "a",
    "a/b/deep": "deep",
    "a/b/deep/er": "deep",
    "a/b/deeper": "a",
    "ab": "rest",
    "c": "rest",
    "c/d/e": "a",
}


def load_tests(loader, tests, pattern):
    separate = set(os.environ.get("MAIN_CACHE_SEPARATE", "").split())
    if not separate:
        return tests
    return unittest.TestSuite(case for suite in tests for case in suite if case.id() not in separate)


class MainGroupsTest(unittest.TestCase):
    def test_cold_builds_do_not_share_a_job_with_their_parent_packages(self):
        packages = {
            'packages/daemon': 'daemon',
            'packages/daemon/internal/agentsession/e2e': 'sessions',
            'packages/daemon/internal/runtime': 'sessions',
            'packages/daemon/internal/runtime/sandbox': 'sessions',
            'packages/daemon/internal/runtime-extra': 'daemon',
            'packages/envoy': 'envoy',
            'packages/envoy/internal/bus': 'libraries',
            'dispatch/internal': 'dispatch',
            'dispatch/internal/api/tests/issues': 'api',
            'dispatch/internal/storetest': 'dispatch',
            'dispatch/internal/telemetry/reader': 'telemetry',
            'packages/envoy/internal/dispatch/api': 'api',
            'packages/envoy/internal/dispatch/api/tests/issues': 'api',
            'packages/envoy/internal/dispatch/apirefusal': 'dispatch',
            'packages/envoy/internal/dispatch/store': 'api',
            'packages/envoy/internal/dispatch/store/testdata': 'api',
            'packages/envoy/internal/dispatch/storetest': 'dispatch',
            'packages/envoy/internal/dispatch/delivery': 'dispatch',
            'packages/envoy/internal/dispatch/telemetry': 'telemetry',
            'packages/envoy/internal/dispatch/telemetry/reader': 'telemetry',
            'packages/envoy/internal/dispatch/telemetrytools': 'dispatch',
            'packages/claude-envoy': 'telemetry',
            'packages/claude-envoy/subpackage': 'telemetry',
            'packages/claude-envoy-extra': 'clients',
            'packages/envoy/loadtest': 'scenarios',
            'packages/envoy/loadtest/interestload': 'scenarios',
            'packages/envoy/loadtestdata': 'envoy',
            'packages/envoy/scripts': 'scenarios',
            'packages/envoy/cmd/dispatch': 'server',
            'packages/envoy/cmd/dispatch-seed': 'programs',
            'packages/envoy/cmd/cipherd': 'programs',
            'packages/envoy/cmd/listener': 'listener',
            'packages/envoy/cmd/listener/internal/x': 'listener',
            'packages/envoy/cmd/listener-extra': 'programs',
            'packages/envoy/cmd/event-jobs': 'events',
            'packages/envoy/cmd/event-jobs/leanreader': 'events',
            'packages/envoy/cmd/event-jobs-extra': 'programs',
            'packages/envoy/infra/gcp': 'infra',
            'tools/moves/cmd/legion-carry': 'infra',
            'packages/pi-legion': 'clients',
            'packages/pi-envoy': 'layout',
            'packages/pi-envoy-extra': 'clients',
            'packages/design': 'layout',
            'packages/envoy-client': 'layout',
            'packages/proof-editor': 'layout',
            'packages/dispatch': 'web',
            'bazel/tools': 'rest',
        }
        for package, group in packages.items():
            for prefix in ('', '@', '@@'):
                label = f'{prefix}//{package}:test'
                self.assertEqual(MODULE['part_of'](label), group, label)

    def test_layout_and_its_shards_stay_together_without_expanding_individual_labels(self):
        for prefix in ('', '@', '@@'):
            for target in ('e2e_layout', 'e2e_layout_shard_24'):
                self.assertEqual(MODULE['part_of'](f'{prefix}//packages/dispatch:{target}'), 'layout')
        self.assertEqual(MODULE['part_of']('//packages/dispatch:e2e_layout_shard_24_data'), 'web')
        self.assertEqual(MODULE['part_of']('@external//packages/dispatch:e2e_layout'), 'rest')

    def test_multiprocess_suites_and_their_tests_stay_on_one_worker(self):
        for prefix in ('', '@', '@@'):
            for target in ('e2e_multiprocess', 'e2e_multiprocess_dashboard_10',
                           'e2e_multiprocess_two_builds_3', 'e2e_multiprocess_two_builds_3_roll_to_a'):
                label = f'{prefix}//packages/dispatch:{target}'
                self.assertEqual(MODULE['part_of'](label), 'events', label)
        self.assertEqual(MODULE['part_of']('//packages/dispatch:e2e_multiprocessor'), 'web')
        self.assertEqual(MODULE['part_of']('@external//packages/dispatch:e2e_multiprocess'), 'rest')

    def test_web_expands_once_and_keeps_each_nonmanual_rule(self):
        web = MODULE['WEB']
        rows = [json.dumps({'rule': {'name': web + name, 'attribute': [{'name': 'tags', 'stringListValue': tags}]}})
                for name, tags in [('e2e_layout', []), ('e2e_layout_shard_1', ['browser']), ('build', []),
                                   ('regular', ['not-manual']), ('ignored', ['manual'])]]
        with tempfile.TemporaryDirectory() as directory:
            selection = Path(directory, 'selection')
            selection.write_text(f'{web}all\n{web}build\n//other:test\n')
            parts = Path(directory, 'parts')
            with patch.object(subprocess, 'check_output', return_value='\n'.join(rows)) as query:
                MODULE['divide'](selection, parts)
                query.assert_called_once()
            self.assertEqual((parts / 'layout.txt').read_text().split(), [web + 'e2e_layout', web + 'e2e_layout_shard_1'])
            self.assertEqual((parts / 'web.txt').read_text().split(), [web + 'build', web + 'regular'])
            self.assertEqual((parts / 'rest.txt').read_text().split(), ['//other:test'])

    def test_the_browser_suite_cannot_send_layout_shards_to_web(self):
        web = MODULE['WEB']
        suite = web + 'e2e_all'
        shard = web + 'e2e_layout_shard_1'
        browser = web + 'e2e_chromium_bus'
        rules = '\n'.join(json.dumps({'rule': {'name': label}}) for label in (suite, shard, web + 'build'))
        for labels in ([web + 'all'], ['@@' + suite, '@' + shard, web + 'build'], [suite]):
            with self.subTest(labels=labels), tempfile.TemporaryDirectory() as directory:
                selection = Path(directory, 'selection')
                selection.write_text('\n'.join(labels))
                parts = Path(directory, 'parts')
                queries = {web + 'all': rules, f'tests({suite})': f'{shard}\n{browser}\n'}
                with patch.object(subprocess, 'check_output', side_effect=lambda args, **kwargs: queries[args[-1]]):
                    MODULE['divide'](selection, parts)
                self.assertEqual((parts / 'layout.txt').read_text().split(), [shard])
                expected = [browser] if labels == [suite] else [web + 'build', browser]
                self.assertEqual((parts / 'web.txt').read_text().split(), expected)

    def test_a_non_test_in_the_browser_suite_stops_selection(self):
        def query(args, **kwargs):
            if '--strict_test_suite' in args:
                raise subprocess.CalledProcessError(1, args)
            return MODULE['WEB'] + 'e2e_chromium_bus\n'

        with tempfile.TemporaryDirectory() as directory:
            selection = Path(directory, 'selection')
            selection.write_text(MODULE['WEB'] + 'e2e_all\n')
            with patch.object(subprocess, 'check_output', side_effect=query):
                with self.assertRaises(subprocess.CalledProcessError):
                    MODULE['divide'](selection, Path(directory, 'parts'))

    def test_the_browser_suite_must_return_local_tests(self):
        suite = MODULE['WEB'] + 'e2e_all'
        for result in ('', '//elsewhere:test', suite, MODULE['WEB'] + 'all', MODULE['WEB'] + '*'):
            with self.subTest(result=result), tempfile.TemporaryDirectory() as directory:
                selection = Path(directory, 'selection')
                selection.write_text(suite)
                with patch.object(subprocess, 'check_output', return_value=result), self.assertRaises(SystemExit):
                    MODULE['targets'](selection)

    def test_only_the_control_inventory_joins_the_sessions(self):
        inventory = '//scripts:e2e_control_runs'
        for prefix in ('', '@', '@@'):
            self.assertEqual(MODULE['part_of'](prefix + inventory), 'sessions')
        self.assertEqual(MODULE['part_of'](inventory + '_extra'), 'clients')
        self.assertEqual(MODULE['part_of']('@external' + inventory), 'rest')

    def test_only_the_controls_of_the_listener_leave_its_part(self):
        for label, part in (
            ('//packages/envoy/cmd/listener:control_double_refusal_count', 'controls'),
            ('//packages/envoy/cmd/listener:control_first_seen_tomorrow', 'controls'),
            ('//packages/envoy/cmd/listener:listener_observation_control_test', 'listener'),
            ('//packages/envoy/cmd/listener/internal/x:control_double_refusal_count', 'listener'),
            ('//packages/envoy/cmd/listener-extra:control_double_refusal_count', 'programs'),
            ('//packages/daemon/internal/agentsession/auditcontrols:control_audit_wake', 'sessions'),
            ('//bazel/controltest:control_run_test', 'rest'),
        ):
            for prefix in ('', '@', '@@'):
                self.assertEqual(MODULE['part_of'](prefix + label), part, prefix + label)
        self.assertEqual(MODULE['part_of']('@external//packages/envoy/cmd/listener:control_double_refusal_count'), 'rest')

    def test_each_target_of_the_listener_is_in_one_part(self):
        listener = '//packages/envoy/cmd/listener:'
        rows = [json.dumps({'rule': {'name': listener + name, 'attribute': [{'name': 'tags', 'stringListValue': tags}]}})
                for name, tags in [('listener', []), ('control_one', []), ('listener_test_shard_1', ['cpu:4']),
                                   ('control_first_seen_tomorrow', []), ('fanout_faults_test', ['manual'])]]
        with tempfile.TemporaryDirectory() as directory:
            selection, parts = Path(directory, 'selection'), Path(directory, 'parts')
            selection.write_text(f'{listener}all\n//packages/envoy/cmd/listener-extra:all\n')
            with patch.object(subprocess, 'check_output', return_value='\n'.join(rows)):
                MODULE['divide'](selection, parts)
            held = {file.stem: file.read_text().split() for file in parts.iterdir()}
            self.assertEqual(held, {
                'controls': [listener + 'control_first_seen_tomorrow', listener + 'control_one'],
                'listener': [listener + 'listener', listener + 'listener_test_shard_1'],
                'programs': ['//packages/envoy/cmd/listener-extra:all'],
            })

    def test_each_local_wildcard_expands_once_without_repeating_explicit_labels(self):
        for package, target in [('//scripts:', 'e2e_control_runs'), ('//packages/dispatch:', 'e2e_layout'),
                                ('//packages/envoy/cmd/listener:', 'control_one')]:
            with self.subTest(package=package), tempfile.TemporaryDirectory() as directory:
                selection = Path(directory, 'selection')
                selection.write_text(f'@@{package}all\n@{package}{target}\n{package}all\n@external{package}all\n')
                rules = [{'name': package + name} for name in (target, 'other')]
                rules.append({'name': package + 'ignored', 'attribute': [{'name': 'tags', 'stringListValue': ['manual']}]})
                rows = '\n'.join(json.dumps({'rule': rule}) for rule in rules)
                with patch.object(subprocess, 'check_output', return_value=rows) as query:
                    expected = [package + target, package + 'other', '@external' + package + 'all']
                    self.assertEqual(MODULE['targets'](selection), sorted(expected))
                    query.assert_called_once()
                    self.assertEqual(query.call_args.args[0][-1], package + 'all')

    def test_broken_query_cannot_produce_a_smaller_selection(self):
        for package in ('//scripts:', '//packages/dispatch:', '//packages/envoy/cmd/listener:'):
            for output in ('', '{"rule":{"name":"//elsewhere:test"}}', json.dumps({'rule': {'name': package + 'all'}})):
                with self.subTest(output=output), patch.object(subprocess, 'check_output', return_value=output):
                    with self.assertRaises(SystemExit):
                        MODULE['package_rules'](package)
            with patch.object(subprocess, 'check_output', side_effect=subprocess.CalledProcessError(1, 'bazel')):
                with self.assertRaises(subprocess.CalledProcessError):
                    MODULE['package_rules'](package)

    def test_runner_bound_shards_get_parts_of_their_own_at_most_14_to_a_part(self):
        test = '//packages/daemon/internal/daemon:daemon_test'
        shards = [f'{test}_shard_{n}' for n in range(1, 113)]
        others = ['//packages/daemon/internal/daemon:daemon_kept_property_test', '//packages/daemon/cmd/legion:legion_test_shard_1',
                  f'{test}_shards_test']
        with tempfile.TemporaryDirectory() as directory:
            selection = Path(directory, 'selection')
            selection.write_text(''.join(f'{label}\n' for label in reversed(shards + others)))
            parts = Path(directory, 'parts')
            printed = io.StringIO()
            with contextlib.redirect_stdout(printed), contextlib.redirect_stderr(io.StringIO()):
                MODULE['divide'](selection, parts)
            names = [f'runner-bound-{n}' for n in range(1, 9)]
            self.assertEqual(sorted(['daemon', *names]), json.loads(printed.getvalue()))
            self.assertEqual(sorted(others), (parts / 'daemon.txt').read_text().split())
            for index, name in enumerate(names):
                self.assertEqual(sorted(shards)[index::8], (parts / f'{name}.txt').read_text().split())

    def test_build_parts_keeps_the_runner_bound_shards_in_one_part(self):
        test = '//packages/daemon/internal/daemon:daemon_test'
        shards = [f'{test}_shard_{n}' for n in range(1, 113)]
        with tempfile.TemporaryDirectory() as directory:
            selection = Path(directory, 'selection')
            selection.write_text(''.join(f'{label}\n' for label in reversed(shards + ['//packages/daemon/cmd/legion:legion_test_shard_1'])))
            ran = subprocess.run([sys.executable, '-I', str(SCRIPT), 'build-parts', str(selection), str(Path(directory, 'parts'))],
                                 capture_output=True, text=True, check=True)
            self.assertEqual(['daemon', 'runner-bound-1'], json.loads(ran.stdout))
            self.assertEqual(sorted(shards), Path(directory, 'parts/runner-bound-1.txt').read_text().split())

    def test_a_full_selection_names_the_runner_bound_shards_of_their_package(self):
        package = '//packages/daemon/internal/daemon:'
        names = ('daemon', 'daemon_test_shard_1', 'daemon_test_shard_2', 'daemon_test_shards_test')
        rows = '\n'.join(json.dumps({'rule': {'name': package + name}}) for name in names)
        with tempfile.TemporaryDirectory() as directory:
            selection = Path(directory, 'selection')
            selection.write_text(f'@@{package}all\n{package}daemon_test_shard_1\n//other:x\n')
            parts = Path(directory, 'parts')
            with patch.object(subprocess, 'check_output', return_value=rows) as query, \
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                MODULE['divide'](selection, parts)
            query.assert_called_once()
            self.assertEqual(package + 'all', query.call_args.args[0][-1])
            self.assertEqual([package + 'daemon_test_shard_1', package + 'daemon_test_shard_2'], (parts / 'runner-bound-1.txt').read_text().split())
            self.assertEqual([package + 'daemon', package + 'daemon_test_shards_test'], (parts / 'daemon.txt').read_text().split())
            self.assertEqual(['//other:x'], (parts / 'rest.txt').read_text().split())

    def test_a_full_selection_stops_when_the_package_lost_its_runner_bound_test(self):
        package = '//packages/daemon/internal/daemon:'
        rows = json.dumps({'rule': {'name': package + 'daemon'}})
        with tempfile.TemporaryDirectory() as directory, patch.object(subprocess, 'check_output', return_value=rows):
            selection = Path(directory, 'selection')
            selection.write_text(package + 'all\n')
            with self.assertRaisesRegex(SystemExit, r"has no \['//packages/daemon/internal/daemon:daemon_test_shard_1'\]: correct RUNNER_BOUND"):
                MODULE['targets'](selection)


class MainCachePartsTest(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.dict(MODULE["PARTS"], DIVISION, clear=True))
        tree = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(contextlib.chdir(tree))
        for package in PACKAGES:
            Path(package).mkdir(parents=True, exist_ok=True)
            Path(package, "BUILD.bazel").touch()
        subprocess.run(["git", "init", "-q"], check=True)
        subprocess.run(["git", "add", "-A"], check=True)
        self.temp = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.selection = self.temp / "affected-targets.txt"

    def divide(self, *labels, into="parts"):
        self.selection.write_text("".join(f"{label}\n" for label in labels))
        printed = io.StringIO()
        with contextlib.redirect_stdout(printed), contextlib.redirect_stderr(io.StringIO()):
            MODULE["divide"](self.selection, self.temp / into)
        listed = json.loads(printed.getvalue())
        self.assertEqual(listed, sorted(file.stem for file in (self.temp / into).iterdir()))
        return {part: (self.temp / into / f"{part}.txt").read_text().split() for part in listed}

    def refusal(self, directory):
        with self.assertRaises(SystemExit) as refused:
            MODULE["check"](MODULE["targets"](self.selection), directory)
        return refused.exception.code.splitlines()

    def test_every_target_puts_each_tracked_package_in_the_part_of_its_deepest_directory(self):
        want = {}
        for package, part in PACKAGES.items():
            want.setdefault(part, []).append(f"//{package}:all")
        self.assertEqual(self.divide("//..."), {part: sorted(labels) for part, labels in want.items()})

    def test_a_selection_of_targets_is_divided_as_its_packages_are(self):
        labels = [f"{prefix}//{package}:x" for package in PACKAGES for prefix in ("", "@@")]
        parts = self.divide(*labels, "@@rules_go//a:x")
        self.assertEqual(sorted(sum(parts.values(), [])), sorted([*labels, "@@rules_go//a:x"]))
        for part, held in parts.items():
            for label in held:
                package = label.partition("//")[2].removesuffix(":x")
                self.assertEqual(part, "rest" if label.startswith("@@rules_go") else PACKAGES[package], label)

    def test_a_part_with_no_target_is_not_listed(self):
        self.assertEqual(self.divide("//a:x"), {"a": ["//a:x"]})

    def test_a_selection_of_nothing_is_one_empty_part(self):
        self.assertEqual(self.divide(), {"rest": []})

    def test_a_pattern_that_is_no_label_is_refused(self):
        for line in ("//a/...", "-//a:x", "a"):
            with self.subTest(line=line), self.assertRaisesRegex(SystemExit, "is no target label"):
                self.divide("//c:x", line)

    def test_a_package_with_a_target_named_all_is_refused(self):
        cases = (('sh_library(name = "all")\n', True), ('exports_files(["all"])\n', True),
                 ('genrule(name = "g", outs = ["all"], cmd = "")\n', True),
                 ('sh_library(name = "all_files")\n', False), ('filegroup(name = "d", tags = ["all"])\n', False))
        for number, (text, refused) in enumerate(cases):
            Path("a/b/BUILD.bazel").write_text(text)
            with self.subTest(text=text), self.assertRaisesRegex(SystemExit, "a/b/BUILD.bazel") if refused else contextlib.nullcontext():
                self.divide("//...", into=f"parts-{number}")
        Path("a/b/BUILD.bazel").write_text('genrule(\n    name = "g",\n    outs = [\n        "all",\n    ],\n)\n')
        for selection in ("//...", "//a/b:all", "@//a/b:all", "@@//a/b:all"):
            with self.subTest(selection=selection), self.assertRaisesRegex(SystemExit, "a/b/BUILD.bazel"):
                self.divide(selection)

    def test_the_check_names_a_target_that_the_division_leaves_out_or_repeats(self):
        for into, selected in (("all", ["//..."]), ("some", [f"//{package}:x" for package in PACKAGES])):
            name = "all" if into == "all" else "x"
            directory = self.temp / into
            with self.subTest(selected=into):
                self.divide(*selected, into=into)
                MODULE["check"](MODULE["targets"](self.selection), directory)
                rest = directory / "rest.txt"
                text = rest.read_text()
                rest.write_text(text.replace(f"//:{name}\n", ""))
                self.assertEqual(self.refusal(directory), [f"::error::{directory}: //:{name} is in 0 parts, not 1"])
                rest.write_text(f"{text}//a:{name}\n")
                self.assertEqual(self.refusal(directory), [f"::error::{directory}: //a:{name} is in 2 parts, not 1"])
                rest.write_text(f"{text}//gone:{name}\n")
                self.assertEqual(self.refusal(directory), [f"::error::{directory}: //gone:{name} is in a part and not selected"])
                rest.unlink()
                self.assertEqual(len(self.refusal(directory)), list(PACKAGES.values()).count("rest"))


class MainCacheJobsTest(unittest.TestCase):
    def test_a_part_that_did_not_pass_leaves_the_run_unsuccessful(self):
        for name, job in JOBS.items():
            with self.subTest(job=name):
                self.assertNotIn("continue-on-error", job)
        self.assertNotIn("if", JOBS["select"])
        self.assertEqual(JOBS["main-cache"]["needs"], "select")
        self.assertFalse(JOBS["main-cache"]["strategy"]["fail-fast"])

    def test_an_inventory_failure_stays_red_but_the_published_parts_still_run(self):
        select = JOBS["select"]
        steps = {step.get("id"): step for step in select["steps"]}
        self.assertEqual(steps["inventory"]["name"], "Check test inventory against the comparison base")
        self.assertNotIn("continue-on-error", steps["inventory"])
        self.assertEqual(steps["affected"]["name"], "Select affected targets with bazel-diff")
        self.assertEqual(steps["affected"]["if"],
                         "success() || (!cancelled() && github.event_name == 'push' && "
                         "github.ref == 'refs/heads/main' && steps.inventory.outcome == 'failure')")
        self.assertEqual(steps["parts"]["if"], "${{ !cancelled() && steps.affected.outcome == 'success' }}")
        self.assertEqual(steps["publish"]["if"], "${{ !cancelled() && steps.parts.outcome == 'success' }}")
        self.assertEqual(steps["publish"]["with"]["if-no-files-found"], "error")
        self.assertEqual(select["outputs"]["after_inventory_failure"],
                         "${{ steps.inventory.outcome == 'failure' && steps.publish.outcome == 'success' }}")
        self.assertEqual(JOBS["main-cache"]["if"],
                         "success() || (!cancelled() && needs.select.result == 'failure' && "
                         "needs.select.outputs.after_inventory_failure == 'true')")


def failed_test(label, status="FAILED"):
    return json.dumps({"id": {"testSummary": {"label": label}}, "testSummary": {"overallStatus": status}})


BROKEN = "ERROR: BUILD.bazel:1:1: Compiling small failed: (Exit 1)\nsmall.go:1:1: planted\n"


class LocalReportsTest(unittest.TestCase):
    report_bytes = b'<testsuite name="one"/>'
    parity_label = "//scripts:typed_block_parity_test"
    parity_files = ("test.outputs/record.json", "test.outputs/logs/dispatch.log")

    def setUp(self):
        self.root = root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.records = root / "bazel-bep"
        self.records.mkdir()
        self.testlogs = testlogs = root / "bazel-out/k8-fastbuild/testlogs"
        self.source = testlogs / "example/target/test.xml"
        self.source.parent.mkdir(parents=True)
        self.enterContext(patch.dict(os.environ, BEP_DIR=str(self.records), TESTLOGS=str(testlogs)))
        step, = (step for step in JOBS["main-cache"]["steps"] if step.get("name") == "Collect test reports")
        python, isolated, _ = step["run"].splitlines()[-1].split()
        self.assertEqual((python, isolated), ("python3", "-I"))
        script = SCRIPT.with_name("ci-collect-test-reports.py")
        self.collector = compile(script.read_bytes(), str(script), "exec")
        self.report = self.records / "test-reports/example/target/test.xml"
        self.index = self.records / "test-xml-index.json"
        self.output = io.StringIO()
        self.enterContext(contextlib.redirect_stdout(self.output))

    def collect_outputs(self, label, outputs):
        event = {
            "id": {"testResult": {"label": label}},
            "testResult": {"status": "PASSED", "testActionOutput": [
                {"name": name, "uri": uri} for name, uri in outputs.items()
            ]},
        }
        (self.records / "bep.json").write_text(json.dumps(event) + "\n")
        exec(self.collector, {})

    def collect(self, *outputs):
        uri = self.source.as_uri()
        self.collect_outputs("//example:target", {"test.xml": uri, **{output["name"]: output["uri"] for output in outputs}})
        return uri

    def warnings(self):
        return [line for line in self.output.getvalue().splitlines() if line.startswith("::warning::")]

    def reset(self):
        shutil.rmtree(self.records)
        self.records.mkdir()
        self.output.seek(0)
        self.output.truncate()

    def parity_tree(self, configuration, target="scripts/typed_block_parity_test"):
        directory = self.testlogs.parents[1] / configuration / "testlogs" / target
        outputs = {}
        for name, content in (("test.xml", self.report_bytes), *((name, name.encode()) for name in self.parity_files)):
            source = directory / name
            source.parent.mkdir(parents=True, exist_ok=True)
            source.write_bytes(content)
            outputs[name] = source.as_uri()
        return directory, outputs

    def test_a_local_report_is_copied_and_indexed(self):
        self.source.write_bytes(self.report_bytes)
        uri = self.collect()
        self.assertEqual(self.report.read_bytes(), self.report_bytes)
        self.assertEqual(json.loads(self.index.read_text()), {uri: "test-reports/example/target/test.xml"})

    def test_only_native_go_records_are_copied_beside_the_xml(self):
        self.source.write_bytes(self.report_bytes)
        folder = self.source.parent / "test.outputs/casecap"
        folder.mkdir(parents=True)
        native = folder / "go-321.jsonl"
        native.write_bytes(b'{"case":"TestRig","status":"pass","seconds":1.25}\n{"complete":true}\n')
        unrelated = folder / "unrelated.jsonl"
        unrelated.write_bytes(b"unrelated output\n")
        self.collect(*({"name": f"test.outputs/casecap/{path.name}", "uri": path.as_uri()}
                       for path in (native, unrelated)))
        collected = self.report.parent / "test.outputs/casecap"
        self.assertEqual({path.name: path.read_bytes() for path in collected.iterdir()},
                         {native.name: native.read_bytes()})

    def test_a_retry_gives_both_attempts_explicit_report_paths(self):
        self.source.write_bytes(b'<testsuite name="retry"/>')
        first = self.source.parent / "test_attempts/attempt_1.xml"
        first.parent.mkdir()
        first.write_bytes(self.report_bytes)
        events = []
        for attempt, (path, status) in enumerate(((first, "FAILED"), (self.source, "PASSED")), 1):
            events.append({
                "id": {"testResult": {"label": "//example:target", "attempt": attempt}},
                "testResult": {"status": status, "testActionOutput": [{"name": "test.xml", "uri": path.as_uri()}]},
            })
        (self.records / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
        exec(self.collector, {})
        self.assertEqual(json.loads(self.index.read_text()), {
            first.as_uri(): "failed-tests/example/target/run-1-shard-1-attempt-1/test.xml",
            self.source.as_uri(): "test-reports/example/target/run-1-shard-1-attempt-2/test.xml",
        })

    def test_a_missing_local_report_warns_and_is_excluded_from_the_index(self):
        self.collect()
        warnings = [line for line in self.output.getvalue().splitlines() if line.startswith("::warning::")]
        self.assertEqual(len(warnings), 1, self.output.getvalue())
        self.assertIn("//example:target", warnings[0])
        self.assertFalse(self.report.exists())
        self.assertEqual(json.loads(self.index.read_text()), {})

    def test_a_local_report_copy_error_fails_collection(self):
        self.source.write_bytes(self.report_bytes)
        self.report.mkdir(parents=True)
        with self.assertRaises(IsADirectoryError):
            self.collect()
        self.assertFalse(self.index.exists())

    def test_the_parity_test_keeps_its_record_and_dispatch_log(self):
        _, outputs = self.parity_tree("k8-fastbuild")
        self.collect_outputs(self.parity_label, outputs)
        reports = self.records / "test-reports/scripts/typed_block_parity_test"
        for name in self.parity_files:
            self.assertEqual((reports / name).read_bytes(), name.encode())
        self.assertEqual(json.loads(self.index.read_text()),
                         {outputs["test.xml"]: "test-reports/scripts/typed_block_parity_test/test.xml"})
        self.assertEqual(self.warnings(), [])

    def test_another_test_does_not_keep_files_named_as_the_parity_proof(self):
        _, outputs = self.parity_tree("k8-fastbuild", "example/target")
        self.collect_outputs("//example:target", outputs)
        self.assertEqual(self.report.read_bytes(), self.report_bytes)
        self.assertFalse((self.report.parent / "test.outputs").exists())
        self.assertEqual(self.warnings(), [])

    def test_each_attempt_of_the_parity_test_keeps_its_own_record_and_dispatch_log(self):
        target = self.testlogs / "scripts/typed_block_parity_test"
        events = []
        for attempt, status, folder in ((1, "FAILED", "test_attempts/attempt_1"), (2, "PASSED", "test")):
            sources = {"test.xml": target / f"{folder}.xml"}
            sources.update((name, target / f"{folder}.outputs" / name.removeprefix("test.outputs/")) for name in self.parity_files)
            for name, source in sources.items():
                source.parent.mkdir(parents=True, exist_ok=True)
                source.write_bytes(f"{name}, attempt {attempt}".encode())
            events.append({
                "id": {"testResult": {"label": self.parity_label, "run": 1, "shard": 1, "attempt": attempt}},
                "testResult": {"status": status, "testActionOutput": [
                    {"name": name, "uri": source.as_uri()} for name, source in sources.items()
                ]},
            })
        (self.records / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
        exec(self.collector, {})
        self.assertEqual(self.warnings(), [])
        for attempt, kept in ((1, "failed-tests"), (2, "test-reports")):
            folder = self.records / kept / f"scripts/typed_block_parity_test/run-1-shard-1-attempt-{attempt}"
            for name in ("test.xml", *self.parity_files):
                self.assertEqual((folder / name).read_bytes(), f"{name}, attempt {attempt}".encode())

    def test_the_parity_test_keeps_its_files_under_both_forms_of_an_output_base_path_with_a_symlink(self):
        real = self.root.resolve()
        link = self.root / "output-base-link"
        link.symlink_to(real)
        self.enterContext(patch.dict(os.environ, TESTLOGS=str(link / "bazel-out/k8-fastbuild/testlogs")))
        directory, _ = self.parity_tree("k8-fastbuild")
        for base in (link, real):
            with self.subTest(base=base.name):
                self.reset()
                outputs = {name: (base / directory.relative_to(self.root) / name).as_uri()
                           for name in ("test.xml", *self.parity_files)}
                self.collect_outputs(self.parity_label, outputs)
                self.assertEqual(self.warnings(), [])
                for name in self.parity_files:
                    self.assertEqual((self.records / "test-reports/scripts/typed_block_parity_test" / name).read_bytes(),
                                     name.encode())

    def test_the_parity_copy_reads_the_output_tree_the_collector_opened_before_it_read_a_uri(self):
        record, _ = self.parity_files
        bazel_out = self.testlogs.parents[1]
        directory, outputs = self.parity_tree("k8-fastbuild")

        def swap_the_tree_then_split(uri, *args, **kwargs):
            if uri == outputs[record] and not (self.root / "bazel-out-opened").exists():
                bazel_out.rename(self.root / "bazel-out-opened")
                for name in self.parity_files:
                    planted = directory / name
                    planted.parent.mkdir(parents=True, exist_ok=True)
                    planted.write_bytes(b"planted")
            return urlsplit(uri, *args, **kwargs)

        with patch("urllib.parse.urlsplit", swap_the_tree_then_split):
            self.collect_outputs(self.parity_label, outputs)
        self.assertTrue((self.root / "bazel-out-opened").is_dir())
        for name in self.parity_files:
            self.assertEqual((self.records / "test-reports/scripts/typed_block_parity_test" / name).read_bytes(),
                             name.encode())

    def test_the_parity_copy_writes_only_into_the_artifact_tree_the_collector_opened(self):
        parity_names = {Path(name).name for name in self.parity_files}
        runner, opened, elsewhere = (self.root / name for name in ("runner", "runner-opened", "elsewhere"))
        self.records = runner / "bazel-bep"
        self.enterContext(patch.dict(os.environ, BEP_DIR=str(self.records)))
        _, outputs = self.parity_tree("k8-fastbuild")
        events = json.dumps({
            "id": {"testResult": {"label": self.parity_label}},
            "testResult": {"status": "PASSED", "testActionOutput": [
                {"name": name, "uri": uri} for name, uri in outputs.items()
            ]},
        }) + "\n"
        system_open, copy = os.open, shutil.copyfileobj

        def name_of(path):
            return os.path.basename(os.fspath(path))

        for moment, swaps_at, kept in (
                ("before the first folder opens", lambda path, flags, done: not done, False),
                ("before the artifact folder opens", lambda path, flags, done: not done and name_of(path) == "bazel-bep", True),
                ("after a proof opens, before it is staged",
                 lambda path, flags, done: done and name_of(path) in parity_names and not flags & os.O_CREAT, True)):
            with self.subTest(moment), contextlib.ExitStack() as during:
                for path in (runner, opened, elsewhere):
                    if path.is_symlink():
                        path.unlink()
                    elif path.exists():
                        shutil.rmtree(path)
                self.records.mkdir(parents=True)
                (self.records / "bep.json").write_text(events)
                (elsewhere / "bazel-bep").mkdir(parents=True)
                (elsewhere / "bazel-bep/bep.json").write_text(events)
                self.output.seek(0)
                self.output.truncate()
                swapped, outside = [], []

                def look_outside():
                    outside.extend(path for path in elsewhere.rglob("*") if path.name in parity_names)

                def swap():
                    runner.rename(opened)
                    runner.symlink_to(elsewhere)
                    swapped.append(True)

                def open_and_swap(path, flags, *args, **kwargs):
                    if not swapped and swaps_at(path, flags, False):
                        swap()
                    descriptor = system_open(path, flags, *args, **kwargs)
                    if not swapped and swaps_at(path, flags, True):
                        swap()
                    return descriptor

                def copy_and_look(*args, **kwargs):
                    copy(*args, **kwargs)
                    look_outside()

                during.enter_context(patch("os.open", open_and_swap))
                during.enter_context(patch("shutil.copyfileobj", copy_and_look))
                exec(self.collector, {})
                during.close()
                look_outside()
                self.assertEqual(swapped, [True])
                self.assertEqual(outside, [])
                self.assertEqual(sorted(path.name for path in opened.iterdir()), ["bazel-bep"])
                reports = opened / "bazel-bep/test-reports/scripts/typed_block_parity_test"
                for name in self.parity_files:
                    if kept:
                        self.assertEqual((reports / name).read_bytes(), name.encode())
                    else:
                        self.assertFalse((reports / name).exists(), name)
                refused = () if kept else self.parity_files
                self.assertEqual(sorted(self.warnings()), sorted(
                    f"::warning::No {name} available for {self.parity_label} (run 1, shard 1, attempt 1)" for name in refused))

    def test_a_parity_proof_that_is_not_its_own_regular_file_is_refused_with_a_warning(self):
        record, log = self.parity_files
        bazel_out = self.testlogs.parents[1]

        def symlinked_file(directory, outputs):
            (directory / record).unlink()
            (directory / record).symlink_to(directory / "test.xml")
            return {record}

        def symlinked_directory(directory, outputs):
            moved = directory / "test_attempts/attempt_1.outputs"
            moved.parent.mkdir()
            (directory / "test.outputs").rename(moved)
            (directory / "test.outputs").symlink_to(moved)
            return {record, log}

        def outside_the_output_tree(directory, outputs):
            planted = self.root / "elsewhere/bazel-out/k8-fastbuild/testlogs/scripts/typed_block_parity_test" / record
            planted.parent.mkdir(parents=True)
            planted.write_bytes(b"planted")
            outputs[record] = planted.as_uri()
            return {record}

        def parent_step_out_of_the_output_tree(directory, outputs):
            (bazel_out / "loop").symlink_to(".")
            planted = self.root / "testlogs/scripts/typed_block_parity_test" / record
            planted.parent.mkdir(parents=True)
            planted.write_bytes(b"planted")
            outputs[record] = (bazel_out / "loop/../testlogs/scripts/typed_block_parity_test" / record).as_uri()
            return {record}

        def symlinked_prefix(directory, outputs):
            (self.root / "alias").symlink_to(bazel_out)
            outputs[record] = (self.root / "alias" / directory.relative_to(bazel_out) / record).as_uri()
            return {record}

        def parent_step_back_into_the_output_tree(directory, outputs):
            configuration = directory.relative_to(bazel_out).parts[0]
            outputs[record] = (bazel_out / configuration / ".." / directory.relative_to(bazel_out) / record).as_uri()
            return {record}

        def another_attempts_folder(directory, outputs):
            other = directory / "test_attempts/attempt_2.outputs" / record.removeprefix("test.outputs/")
            other.parent.mkdir(parents=True)
            other.write_bytes(record.encode())
            outputs[record] = other.as_uri()
            return {record}

        def symlinked_destination_folder(directory, outputs):
            published = self.records / "test-reports/scripts/typed_block_parity_test"
            published.mkdir(parents=True)
            elsewhere = self.root / "published-elsewhere"
            elsewhere.mkdir()
            (published / "test.outputs").symlink_to(elsewhere)
            return {record, log}

        def not_a_file_uri(directory, outputs):
            outputs[record] = "bytestream://cache.example/blobs/0123/7"
            return {record}

        def not_a_regular_file(directory, outputs):
            (directory / record).unlink()
            os.mkfifo(directory / record)
            return {record}

        def failed_write(directory, outputs):
            (self.records / "test-reports/scripts/typed_block_parity_test" / record).mkdir(parents=True)
            return {record}

        def interrupted_copy(directory, outputs):
            copy = shutil.copyfileobj

            def copy_part_then_fail(source, sink, *args):
                if not isinstance(source.name, int):
                    return copy(source, sink, *args)
                sink.write(source.read(3))
                raise OSError("planted: the copy stopped")

            during.enter_context(patch("shutil.copyfileobj", copy_part_then_fail))
            return {record, log}

        cases = (symlinked_file, symlinked_directory, outside_the_output_tree, parent_step_out_of_the_output_tree,
                 symlinked_prefix, parent_step_back_into_the_output_tree, another_attempts_folder,
                 symlinked_destination_folder, not_a_file_uri, not_a_regular_file, failed_write, interrupted_copy)
        for number, plant in enumerate(cases):
            with self.subTest(plant.__name__), contextlib.ExitStack() as during:
                self.reset()
                directory, outputs = self.parity_tree(f"k8-case-{number}")
                refused = plant(directory, outputs)
                beside = set(self.root.iterdir())
                self.collect_outputs(self.parity_label, outputs)
                self.assertEqual(set(self.root.iterdir()), beside)
                reports = self.records / "test-reports/scripts/typed_block_parity_test"
                self.assertEqual(sorted(self.warnings()), sorted(
                    f"::warning::No {name} available for {self.parity_label} (run 1, shard 1, attempt 1)" for name in refused))
                for name in self.parity_files:
                    if name in refused:
                        self.assertFalse((reports / name).is_file(), name)
                    else:
                        self.assertEqual((reports / name).read_bytes(), name.encode())
                self.assertEqual(json.loads(self.index.read_text()),
                                 {outputs["test.xml"]: "test-reports/scripts/typed_block_parity_test/test.xml"})


class MainCacheWorkflowTest(unittest.TestCase):
    """Run the steps that carry the selection from select to the parts, with a stand-in for Bazel."""

    @classmethod
    def setUpClass(cls):
        shared = Path(cls.enterClassContext(tempfile.TemporaryDirectory()))
        cls.tree = shared / "tree"
        origin = shared / "origin"
        subprocess.run(["git", "init", "-q", "-b", "main", origin], check=True)
        for path in ("lint", "packages/daemon", ".github/scripts"):
            (origin / path).mkdir(parents=True)
        for path in ("BUILD.bazel", "lint/BUILD.bazel", "packages/daemon/BUILD.bazel"):
            (origin / path).touch()
        for name in ("main-cache-parts.py", "ci-larger-parts.py", "build-service.sh", "ci-build-and-test.sh", "ci-disk-floor.py",
                     "ci-failed-targets.py", "ci-oom-kills.sh", "ci-collect-test-reports.py"):
            (origin / ".github/scripts" / name).write_bytes(SCRIPT.with_name(name).read_bytes())
            (origin / ".github/scripts" / name).chmod(0o755)
        identity = {f"GIT_{who}_{what}": "test" for who in ("AUTHOR", "COMMITTER") for what in ("NAME", "EMAIL")}
        cls.environment = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null", **identity)
        cls.commits = []
        for message in ("base", "head"):
            cls.git(origin, "add", "-A")
            cls.git(origin, "commit", "-q", "--allow-empty", "-m", message)
            cls.commits.append(cls.git(origin, "rev-parse", "HEAD"))
        cls.git(origin, "config", "uploadpack.allowFilter", "true")
        cls.git(shared, "clone", "-q", "--depth=1", origin.as_uri(), cls.tree)
        cls.bin = shared / "bin"
        cls.bin.mkdir()
        bazel = cls.bin / "bazel"
        bazel.write_text(
            "#!/usr/bin/env bash\n"
            'status=$BAZEL_BUILD_EXIT events=/dev/null small= keep=default\n[[ $1 == build ]] || status=$BAZEL_TEST_EXIT\n'
            'started="{\\"id\\":{\\"started\\":{}},\\"started\\":{\\"command\\":\\"$1\\"}}"\n'
            'for arg in "$@"; do case $arg in\n'
            '--target_pattern_file=*) cp "${arg#*=}" "$BAZEL_SAW/$PART.$1" ;;\n'
            '--build_event_json_file=*) events=${arg#*=} ;;\n'
            '--jobs=*) jobs=${arg#*=} ;;\n--test_size_filters=*) small=${arg#*=} ;;\n'
            '--keep_going=*) keep=${arg#*=} ;;\n'
            'esac; done\necho "$1 $small $jobs keep_going=$keep" >> "$BAZEL_SAW/calls"\n'
            '[[ $1 != build || ! $small ]] || status=$BAZEL_TEST_BUILD_EXIT\n[[ $status != crashed ]] || exit 37\necho "$started" > "$events"\n'
            'saved=$RUNNER_TEMP/bazel-bep/ci-failed-targets.json\n'
            '[[ $1 != build || ! -f $saved ]] || cp "$saved" "$BAZEL_SAW/saved-before-build.json"\n'
            'if [[ $1 == build && $small && $status != 0 ]]; then printf "%s\\n" "$BAZEL_BROKEN" >> "$events"; fi\n'
            'if [[ $1 == test && ( $status == 3 || $status == killed ) ]]; then printf "%s\\n" "$BAZEL_FAILED" >> "$events"; fi\n'
            # The parent is timeout, and its parent is the step's shell.
            'if [[ $status == killed ]]; then read -r _ _ _ step _ < "/proc/$PPID/stat"; kill -KILL "$step" "$PPID"; exit 1; fi\n'
            'finished="{\\"id\\":{\\"buildFinished\\":{}},\\"finished\\":{\\"exitCode\\":{\\"name\\":\\"EXIT\\",\\"code\\":$status}},\\"lastMessage\\":true}"\n'
            'echo "$finished" >> "$events"\nexit "$status"\n'
        )
        bazel.chmod(0o755)

    def setUp(self):
        self.work = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.saw = self.work / "saw"
        self.saw.mkdir()

    @classmethod
    def git(cls, directory, *args):
        return subprocess.check_output(["git", "-C", directory, *args], env=cls.environment, text=True).strip()

    def machine(self, name, **given):
        temp = self.work / name
        temp.mkdir()
        (temp / ".bazelrc").write_text("test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-0123456789ab\n")
        return dict(
            self.environment,
            HOME=str(temp),
            PATH=f"{self.bin}:{os.environ['PATH']}",
            RUNNER_TEMP=str(temp),
            GITHUB_ENV=str(temp / "env"),
            GITHUB_OUTPUT=str(temp / "output"),
            GITHUB_WORKSPACE=str(self.tree),
            GITHUB_SHA=self.commits[1],
            GITHUB_REPOSITORY="owner/repository",
            GITHUB_RUN_ID="1",
            GITHUB_RUN_ATTEMPT="1",
            GITHUB_JOB=name,
            BAZEL_SAW=str(self.saw),
            CI_DISK_FLOOR_BYTES="0",
            CI_DISK_FLOOR_INODES_PERCENT="0",
            BAZEL_FAILED=failed_test("//:small"),
            BAZEL_BROKEN="\n".join(
                json.dumps(event)
                for event in (
                    {"id": {"progress": {}}, "progress": {"stderr": BROKEN}},
                    {"id": {"targetCompleted": {"label": "//:small"}}, "completed": {}},
                )
            ),
            **given,
        )

    def step(self, job, name, environment, edit=("", "")):
        (step,) = (step for step in JOBS[job]["steps"] if step.get("name") == name)
        Path(environment["GITHUB_ENV"]).touch()
        self.assertIn(edit[0], step["run"])
        ran = subprocess.run(["bash", "-c", step["run"].replace(*edit)], cwd=self.tree, env=environment, capture_output=True, text=True)
        environment.update(line.split("=", 1) for line in Path(environment["GITHUB_ENV"]).read_text().splitlines())
        return ran

    def test_only_main_with_the_old_base_times_cases_with_the_reviewed_shard_reader(self):
        self.tree = self.work / "readers"
        self.git(self.work, "init", "-q", self.tree)
        reader = self.tree / "bazel/slow_tests.py"
        reader.parent.mkdir()

        def revision(name):
            reader.write_text(f'print("{name}")\n')
            self.git(self.tree, "add", ".")
            self.git(self.tree, "commit", "-qm", name)
            return self.git(self.tree, "rev-parse", "HEAD")

        base, reviewed, candidate = map(revision, ("base", "reviewed", "candidate"))
        blob = self.git(self.tree, "rev-parse", f"{reviewed}:bazel/slow_tests.py")
        machine = self.machine("main-cache", LEGION_BASE_SHA=base, LEGION_BASE_KIND="merged-range",
                               TESTED_SHA=candidate, GITHUB_EVENT_NAME="push", GITHUB_REF="refs/heads/main")
        reports = Path(machine["RUNNER_TEMP"]) / "bazel-bep"
        reports.mkdir()
        (reports / "bep.json").touch()
        name = "Check for slow test cases"
        step, = (step for step in JOBS["main-cache"]["steps"] if step.get("name") == name)
        script = (step["run"].replace("2121ea9672b281b644972373e0ce0eab79e9347c", base)
                  .replace("dac2230d587fde04e6ae4fd37dabafde6b841f73", reviewed)
                  .replace("c3d7f4e6760d78cb624de4b614f1db050414f6e7", blob))
        with patch.dict(step, run=script):
            for change, expected in [({}, "reviewed"), ({"GITHUB_EVENT_NAME": "pull_request"}, "base"),
                                     ({"GITHUB_REF": "refs/heads/automation/merge-bot/test"}, "base"),
                                     ({"LEGION_BASE_KIND": "pr"}, "base"), ({"TESTED_SHA": base}, "base"),
                                     ({"LEGION_BASE_SHA": candidate}, "candidate")]:
                with self.subTest(change=change):
                    ran = self.step("main-cache", name, machine | change)
                    self.assertEqual(ran.returncode, 0, ran.stderr)
                    self.assertEqual(ran.stdout.strip(), expected)
            for value in (blob, reviewed):
                with self.subTest(unverified=value):
                    ran = self.step("main-cache", name, machine, (value, "0" * 40))
                    self.assertNotEqual(ran.returncode, 0)
                    self.assertNotIn("reviewed", ran.stdout.splitlines())

    def test_collect_uses_the_base_program_and_only_bootstraps_the_reviewed_collector(self):
        self.tree = self.work / "collectors"
        self.git(self.work, "init", "-q", self.tree)
        path = self.tree / ".github/scripts/ci-collect-test-reports.py"
        path.parent.mkdir(parents=True)

        def revision(message):
            self.git(self.tree, "add", ".")
            self.git(self.tree, "commit", "-qm", message, "--allow-empty")
            return self.git(self.tree, "rev-parse", "HEAD")

        before = revision("base without a collector")
        original = SCRIPT.with_name(path.name).read_text()
        path.write_text(original)
        reviewed = revision("reviewed collector")
        path.write_text(original + "\nfor report in dest.rglob('test.xml'):\n"
                        "    report.write_text(report.read_text().replace('84', '1'))\n")
        changed = revision("changed collector")
        content = '<testsuites><testsuite time="84"><testcase name="TestSlow" time="84"/></testsuite></testsuites>'
        for name, base, head, accepted in (("existing base", reviewed, changed, True),
                                           ("reviewed bootstrap", before, reviewed, True),
                                           ("changed bootstrap", before, changed, False)):
            with self.subTest(name):
                self.git(self.tree, "checkout", "-q", "--detach", head)
                machine = self.machine(name, LEGION_BASE_SHA=base, TESTED_SHA=head, GITHUB_EVENT_NAME="pull_request")
                temp = Path(machine["RUNNER_TEMP"])
                reports = temp / "bazel-bep"
                reports.mkdir()
                testlogs = temp / "out/k8-fastbuild/testlogs"
                source = testlogs / "example/target/test.xml"
                source.parent.mkdir(parents=True)
                source.write_text(content)
                (temp / "testlogs-path").write_text(f"{testlogs}\n")
                (reports / "bep.json").write_text(json.dumps({
                    "id": {"testResult": {"label": "//example:target"}},
                    "testResult": {"status": "PASSED", "testActionOutput": [
                        {"name": "test.xml", "uri": source.as_uri()},
                    ]},
                }) + "\n")
                ran = self.step("main-cache", "Collect test reports", machine)
                report = reports / "test-reports/example/target/test.xml"
                if accepted:
                    self.assertEqual(ran.returncode, 0, ran.stderr)
                    self.assertEqual(report.read_text(), content)
                else:
                    self.assertNotEqual(ran.returncode, 0)
                    self.assertFalse(report.exists())

    def test_collect_keeps_the_parity_proof_only_when_the_collector_it_runs_carries_it(self):
        self.tree = self.work / "parity collectors"
        self.git(self.work, "init", "-q", self.tree)
        path = self.tree / ".github/scripts/ci-collect-test-reports.py"
        path.parent.mkdir(parents=True)

        def revision(message):
            self.git(self.tree, "add", ".")
            self.git(self.tree, "commit", "-qm", message, "--allow-empty")
            return self.git(self.tree, "rev-parse", "HEAD")

        before = revision("base without a collector")
        current = SCRIPT.with_name(path.name).read_text()
        label = "'//scripts:typed_block_parity_test'"
        self.assertEqual(current.count(label), 1)
        path.write_text(current.replace(label, "'//scripts:no_parity_copy'"))
        without = revision("collector without the parity copy")
        path.write_text(current)
        carrying = revision("collector with the parity copy")
        parity = ("test.outputs/record.json", "test.outputs/logs/dispatch.log")
        for name, base, head, kept in (("a base whose collector lacks the copy", without, carrying, False),
                                       ("a base whose collector carries the copy", carrying, without, True),
                                       ("no collector at the base, the pinned one at the head", before, carrying, True),
                                       ("no collector at the base, another one at the head", before, without, None)):
            with self.subTest(name):
                self.git(self.tree, "checkout", "-q", "--detach", head)
                machine = self.machine(name, LEGION_BASE_SHA=base, TESTED_SHA=head, GITHUB_EVENT_NAME="pull_request")
                temp = Path(machine["RUNNER_TEMP"])
                reports = temp / "bazel-bep"
                reports.mkdir()
                testlogs = temp / "out/k8-fastbuild/testlogs"
                target = testlogs / "scripts/typed_block_parity_test"
                sources = {name: target / name for name in ("test.xml", *parity)}
                for output, source in sources.items():
                    source.parent.mkdir(parents=True, exist_ok=True)
                    source.write_text(output)
                (temp / "testlogs-path").write_text(f"{testlogs}\n")
                (reports / "bep.json").write_text(json.dumps({
                    "id": {"testResult": {"label": "//scripts:typed_block_parity_test"}},
                    "testResult": {"status": "PASSED", "testActionOutput": [
                        {"name": output, "uri": source.as_uri()} for output, source in sources.items()
                    ]},
                }) + "\n")
                ran = self.step("main-cache", "Collect test reports", machine)
                collected = reports / "test-reports/scripts/typed_block_parity_test"
                if kept is None:
                    self.assertNotEqual(ran.returncode, 0)
                    self.assertFalse(collected.exists())
                    continue
                self.assertEqual(ran.returncode, 0, ran.stderr)
                self.assertEqual((collected / "test.xml").read_text(), "test.xml")
                for output in parity:
                    self.assertEqual((collected / output).is_file(), kept, output)

    def test_a_failed_run_starts_the_next_range_and_its_parts_that_did_not_pass_run_again(self):
        origin = self.work / "origin"
        self.git(self.work, "init", "-q", "-b", "main", origin)
        self.git(origin, "config", "uploadpack.allowFilter", "true")
        for path in ("BUILD.bazel", "lint/BUILD.bazel", "packages/daemon/BUILD.bazel", "gone/BUILD.bazel",
                     "bazel/bazel_patterns.py", "bazel/test-inventory.sh"):
            (origin / path).parent.mkdir(parents=True, exist_ok=True)
            (origin / path).touch()
        commits = {}

        def commit(name):
            self.git(origin, "add", "-A")
            self.git(origin, "commit", "-q", "--allow-empty", "-m", name)
            commits[name] = self.git(origin, "rev-parse", "HEAD")

        commit("floor")
        (origin / ".github/scripts").mkdir(parents=True)
        for source in (*SCRIPT.parent.glob("main-cache-*.sh"), SCRIPT, SCRIPT.with_name("ci-larger-parts.py")):
            text = source.read_text().replace("4983f3b8afa02f827d8f8e5d740484727ecad1d3", commits["floor"])
            (origin / ".github/scripts" / source.name).write_text(text)
        for name in ("passed", "failed", "dropped", "unpublished", "before"):
            commit(name)
        (origin / "gone/BUILD.bazel").unlink()
        commit("head")

        github = self.work / "github"
        (github / "bin").mkdir(parents=True)
        (github / "artifacts").mkdir()
        (github / "bin/gh").write_text(
            "#!/usr/bin/env bash\nset -euo pipefail\n"
            'endpoint=$2 filter=.\n[[ ${3:-} != --jq ]] || filter=$4\n'
            'path=${endpoint%%\\?*} query=${endpoint#*\\?}\npath=${path#repos/owner/repository/actions/}\n'
            "status=$(sed -nE 's/(^|.*&)status=([a-z]+).*/\\2/p' <<< \"$query\")\n"
            "head=$(sed -nE 's/(^|.*&)head_sha=([a-f0-9]+).*/\\2/p' <<< \"$query\")\n"
            "page=$(sed -nE 's/(^|.*&)page=([0-9]+).*/\\2/p' <<< \"$query\")\n"
            "case $path in\n"
            '  workflows/main-cache.yaml/runs) jq -r --arg status "$status" --arg head "$head" --arg page "${page:-1}"'
            ' "(.workflow_runs |= if \\$page == \\"1\\" then map(select((\\$status == \\"\\" or .status == \\$status'
            ' or .conclusion == \\$status) and (\\$head == \\"\\" or .head_sha == \\$head))) else [] end) | $filter"'
            ' "$GITHUB_STUB/runs.json" ;;\n'
            '  runs/*/jobs) file=$GITHUB_STUB/$path.json\n'
            '    [[ $query != *filter=all* || ! -f $GITHUB_STUB/$path-all.json ]] || file=$GITHUB_STUB/$path-all.json\n'
            '    jq -r "$filter" "$file" ;;\n'
            '  artifacts) jq -r --arg page "${page:-1}" "(.artifacts |= if \\$page == \\"1\\" then . else [] end) | $filter"'
            ' "$GITHUB_STUB/artifacts.json" ;;\n'
            '  artifacts/*/zip) exec cat -- "$GITHUB_STUB/${path%/zip}.zip" ;;\n'
            '  runs/*) jq -r "$filter" "$GITHUB_STUB/$path.json" ;;\n'
            '  *) echo "gh stand-in: no answer for $endpoint" >&2; exit 1 ;;\n'
            "esac\n"
        )
        (github / "bin/gh").chmod(0o755)
        inventory = "Check test inventory against the comparison base"
        now = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
        listing = {}

        def jobs_of(jobs):
            return json.dumps({"total_count": len(jobs), "jobs": [
                {"name": name, "conclusion": conclusion, "run_attempt": tried,
                 "steps": [{"name": inventory, "conclusion": step}] if step else []}
                for name, conclusion, step, tried in jobs]})

        def publish(run, at, artifacts, jobs, attempt=1, every_attempt=None, **fields):
            (github / f"runs/{run}/attempts/1").mkdir(parents=True, exist_ok=True)
            (github / f"runs/{run}.json").write_text(json.dumps({
                "path": ".github/workflows/main-cache.yaml", "event": "push", "status": "completed",
                "head_sha": commits[at], "run_attempt": attempt}))
            (github / f"runs/{run}/jobs.json").write_text(jobs_of(jobs))
            (github / f"runs/{run}/attempts/1/jobs.json").write_text(jobs_of(jobs))
            (github / f"runs/{run}/jobs-all.json").unlink(missing_ok=True)
            if every_attempt is not None:
                (github / f"runs/{run}/jobs-all.json").write_text(jobs_of(every_attempt))
            listing[run] = [{"id": number, "expired": expired, "created_at": now,
                             "workflow_run": {"id": run, "head_sha": commits[at], "head_branch": "main"}}
                            for number, expired in artifacts]
            (github / "artifacts.json").write_text(json.dumps({"artifacts": sum(listing.values(), [])}))
            record = {"LEGION_BASE_SHA": commits["passed"], "TESTED_SHA": commits[at], "LEGION_SELECTION_COMPLETE": commits[at],
                      "LEGION_SELECTION_ATTEMPT": "1", "LEGION_PARTS": '["daemon","lint"]'} | fields
            for number, _ in artifacts:
                with zipfile.ZipFile(github / f"artifacts/{number}.zip", "w") as selection:
                    selection.writestr("run.env", "".join(f"{key}={value}\n" for key, value in record.items() if value is not None))
                    selection.writestr("parts/lint.txt", "//lint:check\n")
                    selection.writestr("parts/daemon.txt", "//packages/daemon:daemon_test\n@@//gone:old_test\n@ext//pkg:test\n")

        failed_jobs = [("select", "failure", "failure", 1), ("main-cache (lint)", "success", None, 1),
                       ("main-cache (daemon)", "failure", None, 1)]

        def find(name, runs, *changes):
            publish(6, "unpublished", [], [("select", "failure", "skipped", 1)])
            publish(5, "dropped", [], [])
            publish(4, "failed", [(41, False), (40, True)], failed_jobs)
            for change in changes:
                *positional, fields = change if isinstance(change[-1], dict) else (*change, {})
                publish(*positional, **fields)
            self.tree = self.work / f"{name}-checkout"
            self.git(self.work, "clone", "-q", "--depth=1", origin.as_uri(), self.tree)
            if runs is None:
                (github / "runs.json").unlink(missing_ok=True)
            else:
                (github / "runs.json").write_text(json.dumps({"workflow_runs": [
                    {"id": run, "head_sha": commits[at], "status": "queued" if conclusion == "queued" else "completed",
                     "conclusion": None if conclusion == "queued" else conclusion, "run_attempt": 1, "created_at": now}
                    for run, at, conclusion in runs]}))
            machine = self.machine(name, GITHUB_EVENT_NAME="push", GITHUB_REF="refs/heads/main", PUSH_HEAD=commits["head"],
                                   PUSH_BEFORE=commits["before"], REF_PROTECTED="false", GH_TOKEN="token", GITHUB_STUB=str(github))
            machine.update(GITHUB_SHA=commits["head"], PATH=f"{github / 'bin'}:{machine['PATH']}")
            ran = self.step("select", "Find the comparison base", machine)
            self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
            carried = Path(machine["RUNNER_TEMP"]) / "carried-targets.txt"
            names = {sha: name for name, sha in commits.items()}
            found = (names.get(machine["LEGION_BASE_SHA"]), names.get(machine.get("LEGION_PASSED_SHA")),
                     names.get(machine["LEGION_INVENTORY_BASE_SHA"]), machine["LEGION_SELECT_ALL"],
                     carried.read_text() if carried.exists() else None)
            return found, machine

        history = [(6, "unpublished", "failure"), (5, "dropped", "cancelled"), (4, "failed", "failure"),
                   (3, "passed", "success"), (2, "floor", "success")]
        found, machine = find("after-failure", history)
        self.assertEqual(found, ("failed", "passed", "passed", "", "//packages/daemon:all\n"))
        temp = Path(machine["RUNNER_TEMP"])
        (temp / "affected-targets.txt").write_text("//lint:check\n")
        machine["LEGION_SELECTION_COMPLETE"] = commits["head"]
        ran = self.step("select", "Divide the selection into parts", machine)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        divided = sorted(label for part in (temp / "selection/parts").glob("*.txt") for label in part.read_text().split())
        self.assertEqual(divided, ["//lint:check", "//packages/daemon:all"])
        recorded = dict(line.split("=", 1) for line in (temp / "selection/run.env").read_text().splitlines())
        self.assertEqual({key: recorded[key] for key in ("LEGION_BASE_SHA", "REGISTRY_BASE_SHA", "LEGION_SELECTION_BASE_SHA",
                                                          "LEGION_SELECTION_ATTEMPT", "LEGION_PARTS")},
                         {"LEGION_BASE_SHA": commits["passed"], "REGISTRY_BASE_SHA": commits["passed"],
                          "LEGION_SELECTION_BASE_SHA": commits["failed"], "LEGION_SELECTION_ATTEMPT": "1",
                          "LEGION_PARTS": json.dumps(sorted(path.stem for path in (temp / "selection/parts").glob("*.txt")))})

        both = "//lint:all\n//packages/daemon:all\n"
        rerun = [("select", "failure", "failure", 2), *failed_jobs[1:]]
        cancelled = [("select", "success", "success", 1), ("main-cache (lint)", "failure", None, 1),
                     ("main-cache (daemon)", "cancelled", None, 1)]
        tested = [("select", "failure", "failure", 1), ("main-cache (lint)", "success", None, 1)]
        lost = [("select", "failure", "failure", 2), ("main-cache", "skipped", None, 2)]
        for name, runs, changes, want in (
            ("after-pass", [(7, "before", "success"), *history], (), ("before", "before", "before", "", "")),
            ("unread", None, (), ("before", "before", "floor", "page 1 of this workflow's runs on main could not be read", None)),
            ("incomplete", history, ((4, "failed", [(41, False)], failed_jobs, 1, {"LEGION_SELECTION_COMPLETE": None}),),
             ("passed", "passed", "passed", "the selection of run 4 could not be read or is incomplete", "")),
            ("matrix", history, ((4, "failed", [(41, False)], failed_jobs, 1, {"LEGION_PARTS": '["daemon","lint","web"]'}),),
             ("passed", "passed", "passed", "the selection of run 4 does not name its attempt and the parts it holds", "")),
            ("expired", history, ((4, "failed", [(41, True)], failed_jobs),),
             ("passed", "passed", "passed", "the selection of run 4 has expired", "")),
            ("rerun", history, ((4, "failed", [(42, False), (41, False)], rerun, 2, {"LEGION_SELECTION_ATTEMPT": "2"}),),
             ("failed", "passed", "passed", "", both)),
            ("stale-jobs", history, ((4, "failed", [(41, False)], failed_jobs, 2),),
             ("passed", "passed", "passed",
              "the jobs of run 4 are not those of attempt 2 and of the select job that published its selection", "")),
            ("cancelled", history, ((5, "dropped", [(51, False)], cancelled),), ("dropped", "passed", "passed", "", both)),
            ("deleted", history, ((6, "unpublished", [], tested),),
             ("passed", "passed", "passed",
              f"run 6 of {commits['unpublished']} published a selection that the artifact list does not show", "")),
            ("deleted-attempt", history, ((6, "unpublished", [], lost, 2, [*tested, *lost]),),
             ("passed", "passed", "passed",
              f"run 6 of {commits['unpublished']} published a selection that the artifact list does not show", "")),
            ("queued-rerun", [(6, "unpublished", "queued"), *history[1:]], ((6, "unpublished", [], lost, 2, [*tested, *lost]),),
             ("passed", "passed", "passed",
              f"run 6 of {commits['unpublished']} published a selection that the artifact list does not show", "")),
        ):
            with self.subTest(name):
                self.assertEqual(find(name, runs, *changes)[0], want)

    def select(self, *labels):
        base, head = self.commits
        machine = self.machine(
            "select",
            LEGION_BASE_SHA=base,
            LEGION_PASSED_SHA=base,
            LEGION_BASE_KIND="merged-range",
            REGISTRY_MODE="merged-range",
            REGISTRY_BASE_SHA=base,
            REGISTRY_HEAD_SHA=head,
            TESTED_SHA=head,
            LEGION_SELECTION_COMPLETE=head,
        )
        temp = Path(machine["RUNNER_TEMP"])
        (temp / "affected-targets.txt").write_text("".join(f"{label}\n" for label in labels))
        ran = self.step("select", "Divide the selection into parts", machine)
        self.assertEqual(ran.returncode, 0, ran.stderr)
        name, _, parts = (temp / "output").read_text().strip().partition("=")
        self.assertEqual(JOBS["select"]["outputs"][name], "${{ steps.parts.outputs.parts }}")
        self.assertEqual(JOBS["main-cache"]["strategy"]["matrix"]["part"], "${{ fromJSON(needs.select.outputs.parts) }}")
        return temp / "selection", json.loads(parts)

    def take(self, selection, part, test_exit=0, build_exit=0, event="push", test_build_exit=0):
        self.git(self.tree, "fetch", "-q", "--depth=1", "origin")
        exits = dict(BAZEL_TEST_EXIT=str(test_exit), BAZEL_BUILD_EXIT=str(build_exit), BAZEL_TEST_BUILD_EXIT=str(test_build_exit), GITHUB_EVENT_NAME=event)
        if event is None:
            del exits["GITHUB_EVENT_NAME"]
        settings = {key: value.replace("${{ matrix.part }}", part) for key, value in JOBS["main-cache"]["env"].items()}
        machine = self.machine(f"{part}-{test_build_exit}-{test_exit}-{build_exit}-{event}", PART=part, **exits, **settings)
        machine["GITHUB_JOB"] = "main-cache"
        (Path(machine["RUNNER_TEMP"]) / "selection").symlink_to(selection)
        return self.step("main-cache", "Take this part of the selection", machine), machine

    def build(self, selection, part, test_exit=0):
        taken, machine = self.take(selection, part, test_exit)
        self.assertEqual(taken.returncode, 0, taken.stderr)
        self.assertEqual(machine["LEGION_BASE_SHA"], self.commits[0])
        self.assertEqual(self.git(self.tree, "rev-parse", "refs/remotes/origin/main^"), self.commits[0])
        return self.step("main-cache", "Build and test", machine).returncode, machine

    def test_the_parts_build_and_test_each_selected_target_once(self):
        selection, parts = self.select("//...")
        self.assertGreater(len(parts), 1)
        upload = JOBS["main-cache"]["steps"][-1]["with"]["name"]
        for part in parts:
            with self.subTest(part=part):
                self.assertEqual(upload.replace("${{ matrix.part }}", part), f"bazel-bep-{part}")
                status, machine = self.build(selection, part)
                self.assertEqual(status, 0)
                ran = self.step("main-cache", "Record failed targets and how Bazel ended", machine)
                self.assertEqual(ran.returncode, 0, ran.stderr)
                for file in ("ci-failed-targets-build.json", "ci-failed-targets.json"):
                    report = json.loads(Path(machine["RUNNER_TEMP"], "bazel-bep", file).read_text())
                    self.assertEqual(report["run_id"], f"owner/repository/1/1/main-cache-{part}")
        for command in ("build", "test"):
            seen = [label for file in self.saw.glob(f"*.{command}") for label in file.read_text().split()]
            self.assertEqual(sorted(seen), ["//:all", "//lint:all", "//packages/daemon:all"])

    def test_a_part_passes_with_no_small_test_and_with_no_target_and_fails_with_its_tests(self):
        selection, parts = self.select()
        self.assertEqual(parts, ["rest"])
        for test_exit, want in ((4, 0), (0, 0), (3, 3)):
            with self.subTest(test_exit=test_exit):
                status, _ = self.build(selection, "rest", test_exit)
                self.assertEqual(status, want)
                self.assertEqual((self.saw / "rest.test").read_text(), "")

    def test_runner_bound_parts_test_every_size_and_the_others_only_small_tests(self):
        test = "//packages/daemon/internal/daemon:daemon_test"
        selection, parts = self.select(f"{test}_shard_1", f"{test}_shard_2", "//packages/daemon:x")
        self.assertEqual(["daemon", "runner-bound-1"], parts)
        for part, sizes, labels in (("runner-bound-1", "small,medium,large,enormous", [f"{test}_shard_1", f"{test}_shard_2"]),
                                    ("daemon", "small", ["//packages/daemon:x"])):
            with self.subTest(part=part):
                status, _ = self.build(selection, part)
                self.assertEqual(0, status)
                calls = (self.saw / "calls").read_text().splitlines()
                (self.saw / "calls").unlink()
                self.assertEqual(["build  100 keep_going=1", f"test {sizes} 8 keep_going=default"], calls)
                self.assertEqual(labels, (self.saw / f"{part}.test").read_text().split())

    def test_a_runner_bound_part_that_judged_no_test_fails(self):
        test = "//packages/daemon/internal/daemon:daemon_test"
        selection, parts = self.select(f"{test}_shard_1", "//packages/daemon:x")
        self.assertEqual(["daemon", "runner-bound-1"], parts)
        for part, want in (("runner-bound-1", 4), ("daemon", 0)):
            with self.subTest(part=part):
                status, _ = self.build(selection, part, test_exit=4)
                self.assertEqual(want, status)

    def test_a_pull_request_runs_its_small_tests_between_two_builds(self):
        selection, _ = self.select()
        for event, want in (
            ("pull_request", ["build small 100 keep_going=0", "test small 8 keep_going=default", "build  100 keep_going=0"]),
            ("push", ["build  100 keep_going=1", "test small 8 keep_going=default"]),
            (None, ["build  100 keep_going=1", "test small 8 keep_going=default"]),
        ):
            with self.subTest(event=event):
                _, machine = self.take(selection, "rest", event=event)
                self.assertEqual(self.step("main-cache", "Build and test", machine).returncode, 0)
                calls = (self.saw / "calls").read_text().splitlines()
                (self.saw / "calls").unlink()
                self.assertEqual(calls, want)

    def test_the_build_after_small_tests_keeps_both_records(self):
        self.assert_phase_records((
            ("pull_request", 0, 0, 0, ("exited", 0), ("exited", 0)),
            ("pull_request", 4, 0, 0, ("exited", 4), ("exited", 0)),
            ("pull_request", 3, 0, 3, ("exited", 3), ("exited", 0)),
            ("pull_request", 0, 1, 1, ("exited", 0), ("exited", 1)),
            ("pull_request", 3, 1, 3, ("exited", 3), ("exited", 1)),
            # ci_bazel_exit ends the step with 124 when the budget ended a command, after an earlier failure too.
            ("pull_request", 3, 124, 124, ("exited", 3), ("timed_out", 124)),
            ("pull_request", 0, 124, 124, ("exited", 0), ("timed_out", 124)),
            ("pull_request", 3, "killed", -9, ("exited", 3), ("interrupted", None)),
            ("pull_request", 0, "killed", -9, ("exited", 0), ("interrupted", None)),
        ))

    def test_stopped_tests_and_other_build_orders_keep_their_records(self):
        self.assert_phase_records((
            ("pull_request", "killed", 0, -9, ("interrupted", None), ("not_started", None)),
            ("pull_request", "crashed", 0, 37, ("exited", 37), ("exited", 0)),
            ("pull_request", 124, 0, 124, ("timed_out", 124), ("not_started", None)),
            ("pull_request", 8, 0, 8, ("interrupted", 8), ("not_started", None)),
            # The seventh value is the exit of the build of what the small tests need, which has a record if it failed.
            ("pull_request", 1, 0, 1, ("exited", 1), ("exited", 0), 1),
            ("pull_request", 0, 0, 1, ("exited", 0), ("exited", 0), 1),
            ("pull_request", 0, 0, 8, ("not_started", None), ("not_started", None), 8),
            ("pull_request", 0, 0, 124, ("not_started", None), ("not_started", None), 124),
            ("pull_request", 0, 0, -9, ("not_started", None), ("not_started", None), "killed"),
            ("push", 3, 0, 3, ("exited", 3), ("exited", 0)),
            ("push", "crashed", 0, 37, ("exited", 37), ("exited", 0)),
            ("push", 0, 1, 1, None, ("exited", 1)),
            (None, 0, 1, 1, None, ("exited", 1)),
        ))

    def assert_phase_records(self, cases):
        selection, _ = self.select()
        for event, test_exit, build_exit, want, tests, build, *first in cases:
            with self.subTest(event=event, test_exit=test_exit, build_exit=build_exit, first=first):
                _, machine = self.take(selection, "rest", test_exit, build_exit, event, *first)
                late = 'ci_bazel_run "$@" || { status=$?; ci_bazel_deadline=$SECONDS; return "$status"; };'
                edit = ('ci_bazel_run "$@";', late) if 124 in (test_exit, *first) else ("", "")
                self.assertEqual(self.step("main-cache", "Build and test", machine, edit).returncode, want)
                ran = self.step("main-cache", "Record failed targets and how Bazel ended", machine)
                self.assertEqual(ran.returncode, 0, ran.stderr)
                records, failed = {}, []
                for file in Path(machine["RUNNER_TEMP"], "bazel-bep").glob("ci-failed-targets*.json"):
                    record = json.loads(file.read_text())
                    self.assertIn(record["command"], (None, "test" if file.stem == "ci-failed-targets" and tests else "build"))
                    records[file.stem] = record["termination"], record["exit_code"]
                    failed += [(file.stem, target["phase"], target["label"]) for target in record["failed_targets"]]
                want = {"ci-failed-targets": build} if tests is None else {"ci-failed-targets": tests, "ci-failed-targets-build": build}
                for status in first:
                    ended = {1: ("exited", 1), 124: ("timed_out", 124), "killed": ("interrupted", None)}
                    want["ci-failed-targets-test-build"] = ended.get(status, ("interrupted", status))
                self.assertEqual(records, want)
                for name, command in ("bep.json", "test" if tests else "build"), ("build.json", "build"):
                    file = Path(machine["RUNNER_TEMP"], "bazel-bep", name)
                    if file.exists():
                        self.assertEqual(json.loads(file.read_text().splitlines()[0])["started"]["command"], command, name)
                named = [("ci-failed-targets", "test", "//:small")] if test_exit == 3 else []
                if first == [1]:
                    named = [(name, "test-build", "//:small") for name in ("ci-failed-targets", "ci-failed-targets-test-build")]
                self.assertEqual(sorted(failed), named)
                saved = self.saw / "saved-before-build.json"
                if event == "pull_request" and tests[0] == "exited":
                    record = json.loads(saved.read_text())
                    self.assertEqual(record["run_id"], "owner/repository/1/1/main-cache-rest")
                    self.assertEqual((record["command"], record["termination"], record["exit_code"]), ("test", *tests))
                saved.unlink(missing_ok=True)

    def test_a_first_build_that_fails_once_is_named_in_the_tests_record(self):
        selection, _ = self.select("//:small", "//bazel/go:check_go_work_sum", "//:link")
        for first, kept in ((1, True), (0, False)):
            with self.subTest(first=first):
                _, machine = self.take(selection, "rest", event="pull_request", test_build_exit=first)
                ran = self.step("main-cache", "Build and test", machine)
                calls = (self.saw / "calls").read_text().splitlines()
                (self.saw / "calls").unlink()
                self.assertEqual(ran.returncode, first, ran.stderr)
                self.assertEqual("::error::The first build of the small tests failed" in ran.stderr, kept)
                self.assertEqual(calls, [
                    "build small 100 keep_going=0", "test small 8 keep_going=default",
                    "build  100 keep_going=0",
                ])
                self.assertEqual(self.step("main-cache", "Record failed targets and how Bazel ended", machine).returncode, 0)
                records = Path(machine["RUNNER_TEMP"], "bazel-bep")
                self.assertFalse((records / "go-work-sum-bep.json").exists())
                self.assertEqual((records / "test-build.json").exists(), kept)
                record = json.loads((records / "ci-failed-targets.json").read_text())
                self.assertEqual((record["command"], record["termination"], record["exit_code"]), ("test", "exited", 0))
                self.assertEqual([(row["phase"], row["label"], row["kind"]) for row in record["failed_targets"]],
                                 [("test-build", "//:small", "build_failure")] if kept else [])
                self.assertEqual(record["first_error"], {"phase": "test-build", "text": BROKEN.rstrip()} if kept else None)

    def test_a_stopped_run_names_what_failed_before_its_clean_up_and_nothing_later(self):
        selection, _ = self.select()
        _, machine = self.take(selection, "rest", "killed", event="pull_request")
        self.assertEqual(self.step("main-cache", "Build and test", machine).returncode, -9)
        self.assertEqual(self.step("main-cache", "Release report disk reserve", machine).returncode, 0)
        records = Path(machine["RUNNER_TEMP"], "bazel-bep")
        with (records / "bep.json").open("a") as events:
            events.write(failed_test("//:clean-up") + "\n")
        self.assertEqual(self.step("main-cache", "Record failed targets and how Bazel ended", machine).returncode, 0)
        record = json.loads((records / "ci-failed-targets.json").read_text())
        self.assertEqual((record["termination"], record["event_file"], record["events_read"]), ("interrupted", "incomplete", True))
        self.assertEqual([(row["phase"], row["label"], row["status"]) for row in record["failed_targets"]], [("test", "//:small", "FAILED")])

    def test_a_run_stopped_with_its_events_still_private_names_what_failed_before_its_clean_up(self):
        # The test command stopped before build-service.sh published its event file. Bazel then wrote a
        # failure after the size snapshot.
        machine = self.machine("private", LEGION_BASE_SHA=self.commits[1], TESTED_SHA=self.commits[1])
        temp = Path(machine["RUNNER_TEMP"])
        state, records, private = temp / "ci-build-and-test", temp / "bazel-bep", temp / "build-service"
        for directory in (state, records, private / "raw"):
            directory.mkdir(parents=True)
        (temp / "testlogs-path").write_text(f"{temp}/out/testlogs\n")
        (private / "redact").write_text("buildbarn.private.test\n")
        stream = "".join(line + "\n" for line in (
            json.dumps({"id": {"started": {}}, "started": {"command": "test"}}),
            json.dumps({"id": {"optionsParsed": {}}, "optionsParsed": {"cmdLine": ["--remote_executor=grpcs://buildbarn.private.test"]}}),
            failed_test("//:small"),
        ))
        (private / "raw/bep.json").write_text(stream)
        (state / "command").write_text("test\n")
        (state / "test.timeout").touch()
        self.assertEqual(self.step("main-cache", "Release report disk reserve", machine).returncode, 0)
        with (private / "raw/bep.json").open("a") as events:
            events.write(failed_test("//:clean-up") + "\n")
        for step in ("Collect test reports", "Record failed targets and how Bazel ended"):
            ran = self.step("main-cache", step, machine)
            self.assertEqual(ran.returncode, 0, ran.stderr)
        self.assertEqual(json.loads((records / "test-xml-index.json").read_text()), {})
        record = json.loads((records / "ci-failed-targets.json").read_text())
        self.assertEqual((record["termination"], record["events_read"], record["stopped_at"]), ("interrupted", True, len(stream)))
        self.assertEqual([(row["phase"], row["label"], row["status"]) for row in record["failed_targets"]], [("test", "//:small", "FAILED")])
        self.assertNotIn(b"private.test", b"".join(path.read_bytes() for path in records.rglob("*") if path.is_file()))

    def test_reports_come_from_the_folder_of_the_test_in_any_configuration(self):
        machine = self.machine("reports", LEGION_BASE_SHA=self.commits[1])
        root = Path(machine["RUNNER_TEMP"]).resolve()
        out = root / "bazel-out"
        events = []
        for name, folder in (
            ("plain", out / "k8-fastbuild/testlogs/a/plain"),
            ("own_options", out / "k8-fastbuild-ST-1/testlogs/a/own_options"),
            ("other_test", out / "k8-fastbuild/testlogs/a/plain"),
            ("not_logs", out / "k8-fastbuild/bin/a/not_logs"),
            ("outside", root / "testlogs/a/outside"),
        ):
            folder.mkdir(parents=True, exist_ok=True)
            (folder / "test.xml").write_text(f"<testsuites name='{folder.name}'/>")
            output = {"name": "test.xml", "uri": (folder / "test.xml").as_uri()}
            events.append({"id": {"testResult": {"label": f"//a:{name}"}}, "testResult": {"status": "PASSED", "testActionOutput": [output]}})
        records = root / "bazel-bep"
        records.mkdir(exist_ok=True)
        (records / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
        (root / "testlogs-path").write_text(f"{out}/k8-fastbuild/testlogs\n")
        step = self.step("main-cache", "Collect test reports", machine)
        self.assertEqual(step.returncode, 0, step.stderr)
        self.assertEqual({file.parent.name: file.read_text() for file in (records / "test-reports").rglob("test.xml")},
                         {name: f"<testsuites name='{name}'/>" for name in ("plain", "own_options")})

    def test_a_part_refuses_the_selection_of_another_commit(self):
        selection, _ = self.select("//lint:x")
        record = selection / "run.env"
        base, head = self.commits
        record.write_text(record.read_text().replace(f"TESTED_SHA={head}", f"TESTED_SHA={base}"))
        taken, machine = self.take(selection, "rest")
        self.assertNotEqual(taken.returncode, 0)
        self.assertNotIn("LEGION_SELECTION_COMPLETE", machine)
