"""Exercise seed decisions without running any tests in the census (milliseconds)."""

import contextlib
import io
import json
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace

from casecap.seed import read_registration, seed


class SeedTest(unittest.TestCase):
    def test_seed_buckets_and_clamp(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            census = root / "census"
            observations = root / "observations"
            names = [
                "TestNoEvidence",
                "TestNineteen",
                "TestAt30",
                "TestRounded",
                "TestClamped",
            ]
            census.write_text(
                json.dumps(["//x:y", "go", 100, [[name] for name in names]]) + "\n"
            )
            observations.write_text(
                "".join(
                    json.dumps(["//x:y", "go", [name], i, seconds]) + "\n"
                    for name, count, seconds in [
                        ("TestNineteen", 19, 1),
                        ("TestAt30", 20, 30),
                        ("TestRounded", 20, 30.1),
                        ("TestClamped", 20, 60),
                    ]
                    for i in range(count)
                )
            )
            with contextlib.redirect_stdout(io.StringIO()) as summary:
                seed(
                    SimpleNamespace(
                        census=[census],
                        observations=[observations],
                        bun_native=None,
                        output=root / "out",
                    )
                )
            self.assertIn(
                "low-evidence=2, measured-slow=2, measured-default=1, clamped=1",
                summary.getvalue(),
            )
            self.assertEqual(
                (root / "out/fragments/x/y.tsv").read_text(),
                '["TestClamped"]\t100\n["TestNineteen"]\t100\n["TestNoEvidence"]\t100\n["TestRounded"]\t61\n',
            )

    def test_seed_keeps_tighter_bun_native_bounds(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            census, limits = root / "census", root / "native"
            target = "//web:tests"
            cases = [
                ["web/rows.test.ts", name]
                for name in ("short", "fraction", "legacy", "ceiling")
            ]
            census.write_text(json.dumps([target, "bun", 300, cases]) + "\n")
            args = SimpleNamespace(
                census=[census], observations=[], bun_native=limits, output=root / "out"
            )
            rows = [
                json.dumps([target, case, limit]) + "\n"
                for case, limit in zip(
                    cases, (5_000, 60_999, 150_000, 400_000), strict=True
                )
            ]
            limits.write_text("".join(rows[:-1]))
            with self.assertRaisesRegex(ValueError, "missing prior native timeout"):
                seed(args)
            limits.write_text("".join(rows))
            with contextlib.redirect_stdout(io.StringIO()) as summary:
                seed(args)
            self.assertIn("native-default=2", summary.getvalue())
            self.assertEqual(
                (root / "out/fragments/web/tests.tsv").read_text(),
                '["web/rows.test.ts","ceiling"]\t300\n["web/rows.test.ts","legacy"]\t150\n',
            )

    def test_probe_rejects_executed_or_truncated_report(self):
        with TemporaryDirectory() as temp:
            xml = Path(temp) / "probe.xml"
            row = '<testcase name="parameter 42" file="a.test.ts" line="42" time="0"><skipped /></testcase>'

            def report(case, tests):
                return f'<testsuites name="bun test" tests="{tests}" failures="0"><testsuite name="a.test.ts" tests="1">{case}</testsuite></testsuites>'

            xml.write_text(report(row, 1))
            self.assertEqual(
                read_registration(xml, "p"), [(["p/a.test.ts", "parameter 42"], 42)]
            )
            xml.write_text(report(row, 2))
            with self.assertRaisesRegex(ValueError, "truncated"):
                read_registration(xml, "p")
            xml.write_text(report(row.replace('time="0"', 'time="1"'), 1))
            with self.assertRaisesRegex(ValueError, "executed a case"):
                read_registration(xml, "p")
