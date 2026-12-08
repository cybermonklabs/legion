from pathlib import Path
import tempfile
import unittest

from bazel.repository_inputs import InputError, check


class RepositoryInputsTest(unittest.TestCase):
    def fixture(self, attrs, call, held):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        (root / 'bazel').mkdir()
        (root / 'MODULE.bazel').write_text('r = use_repo_rule("//bazel:rule.bzl", "r")\nr(name="r", ' + call + ')\n')
        (root / 'bazel/rule.bzl').write_text('r = repository_rule(implementation=_impl, attrs={' + attrs + '})\n')
        (root / 'bazel/BUILD.bazel').write_text('repository_inputs(name="repository_inputs")\n')
        (root / 'bazel/repository_inputs.bzl').write_text('REPOSITORY_INPUTS=' + repr({'r': held}) + '\n')
        return root

    def test_missing_default_lock_is_refused(self):
        root = self.fixture('"lock": attr.label(default=Label("//bazel:lock.json"))', '', [])
        with self.assertRaisesRegex(InputError, 'lock.json'):
            check(root)

    def test_explicit_label_and_label_list_are_held(self):
        root = self.fixture('"lock": attr.label(), "patches": attr.label_list(default=["//bazel:default.patch"])',
                            'lock="//bazel:lock.json", patches=["//bazel:change.patch", "@external//:patch"]',
                            ['//bazel:lock.json', '//bazel:change.patch'])
        self.assertEqual(check(root), (1, 2))
        (root / 'bazel/repository_inputs.bzl').write_text('REPOSITORY_INPUTS={"r":["//bazel:default.patch"]}\n')
        with self.assertRaisesRegex(InputError, 'change.patch.*lock.json'):
            check(root)

    def test_label_dictionary_keys_and_relative_defaults(self):
        attrs = '"files": attr.label_keyed_string_dict(default={":lock.json": "value"})'
        root = self.fixture(attrs, '', ['//bazel:lock.json'])
        self.assertEqual(check(root), (1, 1))
        root = self.fixture(attrs, 'files={"@//:root.json": "value", "@@//bazel:other.json": "value"}',
                            ['//:root.json', '//bazel:other.json'])
        self.assertEqual(check(root), (1, 2))

    def test_new_label_default_cannot_be_ignored(self):
        root = self.fixture('"lock": attr.label(default="//bazel:old.json")', '', ['//bazel:old.json'])
        self.assertEqual(check(root), (1, 1))
        (root / 'bazel/rule.bzl').write_text('r=repository_rule(implementation=_impl, attrs={"lock":attr.label(default="//bazel:old.json"), "new":attr.label(default="//bazel:new.json")})\n')
        with self.assertRaisesRegex(InputError, 'new.json'):
            check(root)

    def test_unknown_rule_declaration_is_not_a_clean_scan(self):
        root = self.fixture('', '', [])
        (root / 'bazel/rule.bzl').write_text('r=make_rule()\n')
        with self.assertRaisesRegex(InputError, 'not a repository_rule'):
            check(root)

    def test_empty_module_is_not_a_clean_scan(self):
        root = self.fixture('', '', [])
        (root / 'MODULE.bazel').write_text('module(name="empty")\n')
        with self.assertRaisesRegex(InputError, 'no use_repo_rule'):
            check(root)

    def test_a_repository_cannot_take_another_repositories_lock(self):
        root = self.fixture('"lock":attr.label()', '', [])
        (root / 'MODULE.bazel').write_text('r=use_repo_rule("//bazel:rule.bzl","r")\nr(name="first",lock="//:first.json")\nr(name="second",lock="//:second.json")\n')
        (root / 'bazel/repository_inputs.bzl').write_text('REPOSITORY_INPUTS={"first":["//:first.json","//:second.json"],"second":["//:second.json"]}\n')
        with self.assertRaisesRegex(InputError, 'first:.*unexpected.*second.json'):
            check(root)

    def test_repository_label_dependencies_include_their_own_inputs(self):
        root = self.fixture('"lock":attr.label()', '', [])
        (root / 'MODULE.bazel').write_text('r=use_repo_rule("//bazel:rule.bzl","r")\nr(name="provider",lock="//:provider.json")\nr(name="consumer",lock="@provider//:output")\n')
        (root / 'bazel/repository_inputs.bzl').write_text('REPOSITORY_INPUTS={"provider":["//:provider.json"],"consumer":["//:provider.json"]}\n')
        self.assertEqual(check(root), (2, 1))


if __name__ == '__main__':
    unittest.main()
