"""Run the inventory command against small saved rule graphs without starting Bazel."""

import json
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path


INNER = "//pkg:executable"
COLLECTOR = "//fixtures:executables"
CONSUMER = "//scenarios:scenario_test"
FIXTURE = "//pkg:fixture.json"


def rule(name, kind, *, inputs=(), **attributes):
    attrs = []
    if kind.endswith("_test"):
        attributes = {"size": "small", "timeout": "short", **attributes}
    for key, value in attributes.items():
        if isinstance(value, dict):
            field = "labelKeyedStringDictValue"
            value = [{"key": label, "value": text} for label, text in value.items()]
        else:
            field = "stringValue" if isinstance(value, str) else "stringListValue"
        attrs.append({"name": key, "explicitlySpecified": True, field: value})
    return {
        "type": "RULE",
        "rule": {
            "name": name,
            "ruleClass": kind,
            "ruleInput": list(inputs),
            "attribute": attrs,
        },
    }


class TestInventoryTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temporary = tempfile.TemporaryDirectory()
        cls.addClassCleanup(temporary.cleanup)
        cls.work = Path(temporary.name)
        source = Path(__file__).resolve().parent
        (cls.work / "bazel").mkdir()
        for name in ("test-inventory.sh", "bazel_patterns.py", "size_ratchet.py"):
            shutil.copyfile(source / name, cls.work / "bazel" / name)
        (cls.work / "bazel/test-size-exceptions.tsv").write_text("")
        (cls.work / ".bazelrc").write_text("test:ci --test_timeout=60,300,900,4200\n")
        (cls.work / "package.json").write_text('{"workspaces": []}\n')
        (cls.work / "bun.lock").write_text("{}\n")
        (cls.work / "pkg").mkdir()
        (cls.work / "pkg/BUILD.bazel").write_text("")
        (cls.work / "pkg/case_test.go").write_text("package fixture\n")
        (cls.work / "pkg/fixture.json").write_text("{}\n")
        subprocess.run(["git", "init", "--quiet", str(cls.work)], check=True)
        subprocess.run(["git", "-C", str(cls.work), "add", "."], check=True)

    def check_inventory(self, extra, *, inner_data=(), errors=()):
        rules = [
            rule(
                "//pkg:bun_test",
                "sh_test",
                inputs=["//:package.json", "//:bun.lock"],
                tags=["bun-runner"],
                data=["//:package.json", "//:bun.lock"],
            ),
            rule(
                INNER,
                "go_test_binary",
                inputs=["//pkg:case_test.go", *inner_data],
                tags=["ci-inner"],
                srcs=["//pkg:case_test.go"],
                data=list(inner_data),
            ),
            *extra,
        ]
        saved = self.work / "rules.jsonl"
        saved.write_text("".join(json.dumps(item) + "\n" for item in rules))
        env = os.environ | {
            "BAZEL": "/no-bazel-query-is-allowed",
            "LEGION_BASE_SHA": "",
            "CI_COMPARISON_KIND": "none",
            "GITHUB_ACTIONS": "false",
        }
        result = subprocess.run(
            ["bash", str(self.work / "bazel/test-inventory.sh"), "--rules", str(saved)],
            cwd=self.work,
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        output = result.stdout + result.stderr
        self.assertEqual(result.returncode, 1 if errors else 0, output)
        problems = [line for line in output.splitlines() if line.startswith("::error::")]
        self.assertEqual(len(problems), len(errors) + (1 if errors else 0), output)
        for error in errors:
            self.assertTrue(any(error in line for line in problems), (error, output))

    def collector(self, kind="rig_binaries"):
        return rule(COLLECTOR, kind, inputs=[INNER], binaries={INNER: "case.test"})

    def test_runnable_consumer_owns_collected_binary(self):
        for transitive in (False, True):
            with self.subTest(transitive=transitive):
                data = "//fixtures:group" if transitive else COLLECTOR
                extra = [
                    self.collector(),
                    rule(CONSUMER, "sh_test", inputs=[data], data=[data]),
                ]
                if transitive:
                    extra.append(rule(data, "filegroup", inputs=[COLLECTOR], srcs=[COLLECTOR]))
                self.check_inventory(extra)

    def test_unowned_binary_is_refused(self):
        self.check_inventory([], errors=(f"{INNER} is tagged ci-inner, and no test",))

    def test_collector_without_consumer_is_refused(self):
        self.check_inventory(
            [self.collector()], errors=(f"{INNER} is tagged ci-inner, and no test",)
        )

    def test_collector_with_only_nonrunnable_consumers_is_refused(self):
        for tags in (
            ["manual", "ci-inner"],
            ["manual", "ci-service-inner"],
            ["graph-audit"],
            ["ci-shared-image"],
            ["ci-excluded"],
        ):
            with self.subTest(tags=tags):
                self.check_inventory(
                    [
                        self.collector(),
                        rule(CONSUMER, "sh_test", inputs=[COLLECTOR], data=[COLLECTOR], tags=tags),
                    ],
                    errors=(f"{INNER} is tagged ci-inner, and no test",)
                    + ((f"{CONSUMER} is tagged ci-inner, and no test",) if "ci-inner" in tags else ()),
                )

    def test_unrelated_collector_does_not_own_binary(self):
        self.check_inventory(
            [
                rule(COLLECTOR, "rig_binaries", inputs=["//pkg:other"], binaries={"//pkg:other": "other.test"}),
                rule(CONSUMER, "sh_test", inputs=[COLLECTOR], data=[COLLECTOR]),
            ],
            errors=(f"{INNER} is tagged ci-inner, and no test",),
        )

    def test_arbitrary_binaries_attribute_does_not_own_binary(self):
        self.check_inventory(
            [
                self.collector("filegroup"),
                rule(CONSUMER, "sh_test", inputs=[COLLECTOR], data=[COLLECTOR]),
            ],
            errors=(f"{INNER} is tagged ci-inner, and no test",),
        )

    def test_direct_wrapper_must_carry_inner_data(self):
        for present in (False, True):
            with self.subTest(present=present):
                data = [INNER, FIXTURE] if present else [INNER]
                self.check_inventory(
                    [rule(CONSUMER, "sh_test", inputs=data, data=data)],
                    inner_data=[FIXTURE],
                    errors=() if present else (f"{INNER} sets data {FIXTURE} and its wrapper {CONSUMER} does not",),
                )

    def test_collector_does_not_hide_missing_direct_wrapper_data(self):
        self.check_inventory(
            [
                self.collector(),
                rule(CONSUMER, "sh_test", inputs=[COLLECTOR, INNER], data=[COLLECTOR, INNER]),
            ],
            inner_data=[FIXTURE],
            errors=(f"{INNER} sets data {FIXTURE} and its wrapper {CONSUMER} does not",),
        )
