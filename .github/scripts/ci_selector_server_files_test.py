"""Each file of the servers that the Bun tests declare has a row in SERVER_FILES or an exclusion here, and each row names
a file of the tree.

A test that is split in numbered parts has no row: when the parts are cut anew, its files can move to another number.
"""
import fnmatch
import os
import runpy
import unittest
from pathlib import Path

SCRIPT = Path(__file__).absolute().with_name('ci-required.py')
ROOT = SCRIPT.parents[2]
SELECTOR = runpy.run_path(str(SCRIPT))
ENVOY, DISPATCH = SELECTOR['ENVOY'], SELECTOR['DISPATCH']
NAMED = {file for tests in SELECTOR['SERVER_FILES'].values() for files in tests.values() for file in files}
READ_BY_NUMBERED_PARTS_ALONE = {f'{DISPATCH}/pmdoc/testdata/{name}.json' for name in (
    'block-id-corpus', 'directive-like-text', 'paragraph-line-verdicts', 'span-escape')}
UNREAD_BY_THE_DECLARING_PACKAGE = {
    ENVOY + '/internal/prtext/testdata/github-addresses.json',
    DISPATCH + '/pmdoc/schema/block-node-types.json',
    DISPATCH + '/pmdoc/testdata/typed-block-id-spellings.json',
    DISPATCH + '/refs/testdata/github-repository-names.json',
    DISPATCH + '/text/testdata/dispatch-href-references.json',
}


class ServerFilesTest(unittest.TestCase):
    def test_each_server_file_that_the_selector_names_for_a_bun_test_is_in_the_tree(self):
        for file in sorted(NAMED):
            with self.subTest(file=file):
                held = [found for place in SELECTOR['places'](file) for found in ROOT.glob(place)]
                self.assertTrue(held, 'the tree holds no such file')

    @unittest.skipUnless('TEST_SRCDIR' in os.environ, 'a checkout also holds the files that no Bun test declares')
    def test_each_server_file_that_a_bun_test_declares_has_a_row_or_is_excluded(self):
        declared = {SELECTOR['table_name'](path.relative_to(ROOT).as_posix())
                    for tree in (ENVOY, SELECTOR['DISPATCH_MODULE'])
                    for path in (ROOT / tree).rglob('*') if path.is_file()}
        self.assertTrue(declared, 'the test holds no file of the servers')
        unnamed = {file for file in declared if not any(fnmatch.fnmatchcase(file, name) for name in NAMED)}
        self.assertEqual(sorted(READ_BY_NUMBERED_PARTS_ALONE | UNREAD_BY_THE_DECLARING_PACKAGE), sorted(unnamed))


if __name__ == '__main__':
    unittest.main()
