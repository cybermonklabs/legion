#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
python3 -I - "$script_dir/ci-disk-guard.py" <<'PY'
from functools import partial
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

observer = runpy.run_path(sys.argv.pop(1))


class DiskGuard(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.scratch = self.root / 'work' / 'temp'
        self.scratch.mkdir(parents=True)
        self.enterContext(patch.dict(os.environ, HOME=str(self.root), RUNNER_TEMP=str(self.scratch),
                                     GITHUB_RUN_ID='12', GITHUB_RUN_ATTEMPT='1', GITHUB_JOB='ci',
                                     GOCACHE='', GOMODCACHE='', GOROOT='', CI_SETUP_GOROOT=''))
        # Keep the real directory discovery, but don't scan unrelated runner caches in this test.
        engine = observer['observe'].__globals__
        self.enterContext(patch.dict(engine, directories=partial(engine['directories'],
                                                                 temporary_root=self.root / 'tmp')))


    def test_live_observer_replays_pressure_from_real_filesystem(self):
        store = self.scratch / 'bazel-remote'
        store.mkdir()
        (store / 'retained').write_bytes(b'x' * 4096)
        marker = self.scratch / 'ci-build-and-test' / 'build.exit'
        marker.parent.mkdir()
        engine = observer['observe'].__globals__
        measure = engine['measure']

        def record_exit_during_walk(scan, inodes, device, deadline):
            if scan.path == store and inodes:
                marker.write_text('0\n')
                at = time.time_ns()
                os.utime(marker, ns=(at, at))
            return measure(scan, inodes, device, deadline)

        self.enterContext(patch.dict(engine, measure=record_exit_during_walk))
        self.assertTrue(observer['reserve']())
        spool = observer['spool_path']()
        self.assertGreaterEqual(spool.stat().st_blocks * 512, spool.stat().st_size)
        self.assertEqual(observer['replay'](), '')
        fixture = subprocess.Popen(['/usr/bin/sleep', '20'])
        try:
            vfs = os.statvfs(self.root)
            # Force observation of the real filesystem without filling a shared runner.
            observer['observe'](fixture.pid, self.root, warn_bytes=vfs.f_blocks * vfs.f_frsize)
            self.assertIsNone(fixture.poll())
            text = observer['replay']()
            self.assertRegex(text, r'Runner disk pressure: [\d,]+ bytes and [\d,]+ inodes available')
            self.assertRegex(text, r'Sample: \d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}\+00:00')
            self.assertRegex(text, r'(?m)^.*2 inodes  Bazel local cache store \(proxy\).*'
                                   r'scan spans the successful build exit marker')
        finally:
            fixture.terminate()
            fixture.wait(timeout=2)
        os.environ['GITHUB_RUN_ATTEMPT'] = '2'
        self.assertEqual(observer['replay'](), '')

    def test_timing_does_not_discard_a_partial_row_that_fits(self):
        self.assertTrue(observer['reserve']())
        # A valid partial result with a long path fits on its own, but not with two timestamps.
        detail = 'at least 17 bytes (partial) ' + 'x' * 960
        engine = observer['observe'].__globals__
        scan = observer['Scan']('Long path fixture', self.scratch)
        with patch.dict(engine, plan=lambda _: ([scan], False),
                        measure=lambda *_: [17, detail, False, True]):
            fixture = subprocess.Popen(['/usr/bin/sleep', '20'])
            try:
                vfs = os.statvfs(self.root)
                observer['observe'](fixture.pid, self.root, warn_bytes=vfs.f_blocks * vfs.f_frsize)
            finally:
                fixture.terminate()
                fixture.wait(timeout=2)
        self.assertIn(detail + ' [scan time unavailable]', observer['replay']())

    def test_scans_the_output_bases_of_an_inventory_beside_build_and_test(self):
        beside = self.scratch / 'inventory-check.abcdefgh'
        (beside / 'output-bases' / '0123456789abcdef').mkdir(parents=True)
        (self.scratch / 'inventory-check.ijklmnop' / 'source').mkdir(parents=True)
        scans = list(observer['directories'](self.scratch, temporary_root=self.root / 'tmp'))
        own = [scan for scan in scans if scan.label.startswith('Inventory checker own output bases')]
        self.assertEqual(own, [observer['Scan'](f'Inventory checker own output bases in {beside / "output-bases"}',
                                                beside / 'output-bases')])
        self.assertEqual(len([scan for scan in scans if scan.label.startswith('Inventory checker private')]), 2)


unittest.main()
PY
