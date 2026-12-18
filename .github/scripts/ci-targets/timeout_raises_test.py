"""Tests of timeout_raises.py over fixture answers of `bazel query 'tests(//...)'` and a scratch
checkout. Run from its directory: python3 -m unittest -v timeout_raises_test"""

import contextlib
import io
import json
import shutil
import tempfile
import textwrap
import unittest
from pathlib import Path

import timeout_raises


def rule(label, timeout=None, size=None, tags=(), location=None, stack=(), kind="sh_test"):
    attrs = [{"name": "tags", "type": "STRING_LIST", "stringListValue": list(tags)}]
    if timeout is not None:
        attrs.append({"name": "timeout", "type": "STRING", "stringValue": timeout, "explicitlySpecified": True})
    if size is not None:
        attrs.append({"name": "size", "type": "STRING", "stringValue": size, "explicitlySpecified": True})
    record = {"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attrs}}
    if location:
        record["rule"]["location"] = location
    if stack:
        record["rule"]["instantiationStack"] = list(stack)
    return json.dumps(record)


class Check(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.root)
        self.write("a/BUILD.bazel", """\
            sh_test(
                name = "plain_test",
                srcs = ["plain.sh"],
            )

            sh_test(
                name = "raised_test",
                timeout = "long",
                srcs = ["raised.sh"],
            )

            sh_test(
                name = "reasoned_test",
                timeout = "long",  # it starts a cluster: 400 s in CI's runs
                srcs = ["reasoned.sh"],
            )

            sh_test(
                name = "above_test",
                # It starts a cluster: 400 s in CI's runs.
                timeout = "eternal",
                srcs = ["above.sh"],
            )

            family_targets()
            """)
        self.write("a/family.bzl", """\
            def family_targets():
                harness_test(
                    name = "family_test",
                    timeout = "moderate",  # 100 s: it builds the CLI
                    src = "family.sh",
                )
                harness_test(
                    name = "bare_family_test",
                    timeout = "moderate",
                    src = "bare.sh",
                )
            """)
        self.write("bazel/sh/defs.bzl", """\
            def deadline_test(name, timeout = None, **kwargs):
                sh_test(
                    name = name,
                    timeout = timeout,
                    **kwargs
                )
            """)
        self.base = self.root / "base.jsonl"

    def write(self, path, text):
        (self.root / path).parent.mkdir(parents=True, exist_ok=True)
        (self.root / path).write_text(textwrap.dedent(text))

    def where(self, line):
        return f"{self.root}/a/BUILD.bazel:{line}:1"

    def run_check(self, base, head):
        self.base.write_text("\n".join(base) + "\n")
        (self.root / "head.jsonl").write_text("\n".join(head) + "\n")
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            status = timeout_raises.main(["--base", str(self.base), "--head", str(self.root / "head.jsonl"),
                                          "--root", str(self.root)])
        return status, out.getvalue(), err.getvalue()

    def test_an_unchanged_or_lowered_timeout_passes(self):
        status, out, _ = self.run_check(
            [rule("//a:plain_test", "short"), rule("//a:raised_test", "eternal")],
            [rule("//a:plain_test", "short", location=self.where(1)), rule("//a:raised_test", "long", location=self.where(6))])
        self.assertEqual(status, 0, out)
        self.assertIn("2 tests at the head, 2 at the base: 0 raise(s), 0 without a reason", out)

    def test_a_raise_without_a_reason_fails_by_name_at_its_line(self):
        status, out, _ = self.run_check(
            [rule("//a:raised_test", "moderate")],
            [rule("//a:raised_test", "long", location=self.where(6))])
        self.assertEqual(status, 1)
        self.assertIn("::error file=a/BUILD.bazel,line=8:://a:raised_test: its timeout rises from moderate to long "
                      "at a/BUILD.bazel:8, which says no reason", out)

    def test_a_reason_on_the_line_or_above_it_passes(self):
        status, out, _ = self.run_check(
            [rule("//a:reasoned_test", "moderate"), rule("//a:above_test", "long")],
            [rule("//a:reasoned_test", "long", location=self.where(12)),
             rule("//a:above_test", "eternal", location=self.where(18))])
        self.assertEqual(status, 0, out)
        self.assertIn("//a:reasoned_test: its timeout rises from moderate to long, with its reason at a/BUILD.bazel:14", out)
        self.assertIn("//a:above_test: its timeout rises from long to eternal, with its reason at a/BUILD.bazel:21", out)

    def test_a_new_test_above_short_needs_a_reason(self):
        status, out, _ = self.run_check(
            [],
            [rule("//a:raised_test", "long", location=self.where(6)), rule("//a:plain_test", "short", location=self.where(1))])
        self.assertEqual(status, 1)
        self.assertIn("//a:raised_test: its timeout rises from short to long", out)
        self.assertNotIn("//a:plain_test:", out)

    def test_a_manual_test_is_left_alone(self):
        status, out, _ = self.run_check(
            [rule("//a:raised_test", "short", tags=["manual"])],
            [rule("//a:raised_test", "eternal", tags=["manual"], location=self.where(6))])
        self.assertEqual(status, 0, out)

    def test_a_manual_test_made_public_counts_from_short(self):
        status, out, _ = self.run_check(
            [rule("//a:raised_test", "eternal", tags=["manual"])],
            [rule("//a:raised_test", "long", location=self.where(6))])
        self.assertEqual(status, 1)
        self.assertIn("rises from short to long", out)

    def test_the_setter_in_a_bzl_call_is_found_through_the_stack(self):
        family = [self.where(23), "a/family.bzl:2:17: family_targets", "bazel/sh/defs.bzl:2:12: deadline_test"]
        bare = [self.where(23), "a/family.bzl:7:17: family_targets", "bazel/sh/defs.bzl:2:12: deadline_test"]
        status, out, _ = self.run_check(
            [rule("//a:family_test", "short"), rule("//a:bare_family_test", "short")],
            [rule("//a:family_test", "moderate", location=self.where(23), stack=family),
             rule("//a:bare_family_test", "moderate", location=self.where(23), stack=bare)])
        self.assertEqual(status, 1)
        self.assertIn("//a:family_test: its timeout rises from short to moderate, with its reason at a/family.bzl:4", out)
        self.assertIn("::error file=a/family.bzl,line=9:://a:bare_family_test", out)

    def test_a_raise_no_line_sets_fails_and_the_macros_under_bazel_set_none(self):
        stack = [self.where(1), "bazel/sh/defs.bzl:2:12: deadline_test"]
        status, out, _ = self.run_check(
            [rule("//a:plain_test", size="small")],
            [rule("//a:plain_test", size="medium", location=self.where(1), stack=stack)])
        self.assertEqual(status, 1)
        self.assertIn("//a:plain_test: its timeout rises from short to moderate, and no `timeout =` line", out)

    def test_a_rule_with_neither_a_timeout_nor_a_size_is_moderate(self):
        status, out, _ = self.run_check(
            [rule("//a:plain_test", "short")],
            [rule("//a:plain_test", location=self.where(1))])
        self.assertEqual(status, 1)
        self.assertIn("rises from short to moderate", out)

    def test_a_build_file_under_bazel_is_read(self):
        self.write("bazel/sh/BUILD.bazel", """\
            sh_test(
                name = "deadline_test",
                timeout = "moderate",  # it waits out two deadlines
            )
            """)
        status, out, _ = self.run_check(
            [rule("//bazel/sh:deadline_test", "short")],
            [rule("//bazel/sh:deadline_test", "moderate", location=f"{self.root}/bazel/sh/BUILD.bazel:1:1")])
        self.assertEqual(status, 0, out)

    def test_no_base_is_unknown_and_passes(self):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            status = timeout_raises.main(["--base", str(self.root / "missing.jsonl"), "--head", str(self.base),
                                          "--root", str(self.root)])
        self.assertEqual(status, 0)
        self.assertIn("UNKNOWN: no answer of the base's tests", out.getvalue())

    def test_a_head_with_no_test_is_unknown_and_fails(self):
        status, _, err = self.run_check([rule("//a:plain_test", "short")], [rule("//a:lib", kind="sh_library")])
        self.assertEqual(status, 2)
        self.assertIn("UNKNOWN: the head's answer holds no test", err)

    def test_a_cut_answer_is_refused(self):
        status, _, err = self.run_check(['{"type": "RULE"'], [rule("//a:plain_test", "short")])
        self.assertEqual(status, 2)
        self.assertIn("line 1 is no JSON", err)

    def test_a_bracket_inside_a_string_does_not_end_the_call(self):
        self.write("b/BUILD.bazel", '''\
            sh_test(
                name = "string_test",
                before = """
            echo )
            """,
                timeout = "long",  # it starts a cluster
            )
            ''')
        status, out, _ = self.run_check(
            [rule("//b:string_test", "short")],
            [rule("//b:string_test", "long", location=f"{self.root}/b/BUILD.bazel:1:1")])
        self.assertEqual(status, 0, out)
        self.assertIn("with its reason at b/BUILD.bazel:6", out)

    def test_a_timeout_inside_a_nested_call_is_not_the_setter(self):
        self.write("b/BUILD.bazel", """\
            sh_test(
                name = "nested_test",
                config = struct(
                    timeout = "short",  # an unrelated reason
                ),
                timeout = "long",
            )
            """)
        status, out, _ = self.run_check(
            [rule("//b:nested_test", "short")],
            [rule("//b:nested_test", "long", location=f"{self.root}/b/BUILD.bazel:1:1")])
        self.assertEqual(status, 1)
        self.assertIn("::error file=b/BUILD.bazel,line=6:://b:nested_test", out)

    def test_a_hash_inside_a_string_is_no_reason(self):
        self.write("b/BUILD.bazel", """\
            sh_test(
                name = "hash_test",
                timeout = "long", tags = ["#not-a-comment"],
            )
            """)
        status, out, _ = self.run_check(
            [rule("//b:hash_test", "short")],
            [rule("//b:hash_test", "long", location=f"{self.root}/b/BUILD.bazel:1:1")])
        self.assertEqual(status, 1)
        self.assertIn("::error file=b/BUILD.bazel,line=3:://b:hash_test", out)

    def test_a_comment_after_a_one_line_call_is_its_reason(self):
        self.write("b/BUILD.bazel", """\
            harness_test(name = "one_line_test", timeout = "long")  # load needs 400 seconds
            """)
        status, out, _ = self.run_check(
            [rule("//b:one_line_test", "short")],
            [rule("//b:one_line_test", "long", location=f"{self.root}/b/BUILD.bazel:1:1")])
        self.assertEqual(status, 0, out)
        self.assertIn("with its reason at b/BUILD.bazel:1", out)

    def test_a_bare_hash_is_no_reason(self):
        self.write("b/BUILD.bazel", """\
            sh_test(
                name = "bare_test",
                #
                timeout = "long",  #
            )
            """)
        status, out, _ = self.run_check(
            [rule("//b:bare_test", "short")],
            [rule("//b:bare_test", "long", location=f"{self.root}/b/BUILD.bazel:1:1")])
        self.assertEqual(status, 1)
        self.assertIn("::error file=b/BUILD.bazel,line=4:://b:bare_test", out)


if __name__ == "__main__":
    unittest.main()
