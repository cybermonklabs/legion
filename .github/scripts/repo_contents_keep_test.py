"""Tests for .github/scripts/repo-contents-keep.py.

Each case lays out an output base and a repo contents cache as Bazel 8.9.0 does
(LocalRepoContentsCache.moveToCache: <cache>/<hash>/<UUID>/ with <UUID>.recorded_inputs,
and external/<name> a link to <cache>/<hash>/<UUID>), runs the script, and reads what is left.
"""
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
KEEP = ROOT / '.github/scripts/repo-contents-keep.py'
TOOLS = 'gazelle++non_module_deps+bazel_gazelle_go_repository_tools'
ZIG = 'hermetic_cc_toolchain++toolchains+zig_config'
NATS = 'gazelle++go_deps+com_github_nats_io_nats_server_v2'


class Layout:
    def __init__(self, root):
        self.base = root / 'output_base'
        self.cache = root / 'contents'
        (self.base / 'external').mkdir(parents=True)
        self.cache.mkdir()

    def cached(self, name, entry_hash, uuid, relative=False):
        contents = self.cache / entry_hash / uuid
        contents.mkdir(parents=True)
        (contents / 'BUILD.bazel').write_text(name)
        (self.cache / entry_hash / (uuid + '.recorded_inputs')).write_text(entry_hash)
        link = self.base / 'external' / name
        link.symlink_to(os.path.relpath(contents, link.parent) if relative else contents)
        return contents

    def fetched(self, name):
        path = self.base / 'external' / name
        path.mkdir()
        (path / 'BUILD.bazel').write_text(name)

    def left(self):
        return sorted(str(p.relative_to(self.cache)) for p in self.cache.rglob('*'))

    def run(self):
        return subprocess.run([sys.executable, '-I', str(KEEP), str(self.base), str(self.cache)],
                              capture_output=True, text=True, check=False)


class RepoContentsKeepTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.layout = Layout(Path(tmp.name))

    def test_keeps_the_go_chain_and_drops_every_other_entry(self):
        layout = self.layout
        layout.cached(TOOLS, 'h1', 'u1')
        layout.cached(ZIG, 'h2', 'u2', relative=True)
        layout.cached(NATS, 'h3', 'u3')
        layout.cached('rules_go++go_sdk+main___download_0_linux_amd64', 'h4', 'u4')
        # A second, older copy of the Go module under the same hash, which no link names.
        (layout.cache / 'h3' / 'old').mkdir()
        (layout.cache / 'h3' / 'old.recorded_inputs').write_text('h3')
        (layout.cache / 'gc_lock').write_text('')
        (layout.cache / '_trash' / 'x').mkdir(parents=True)
        layout.fetched('+_repo_rules19+bun_checkout')
        layout.fetched('gazelle++go_deps+bazel_gazelle_go_repository_config')

        result = layout.run()

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(layout.left(), [
            'h1', 'h1/u1', 'h1/u1.recorded_inputs', 'h1/u1/BUILD.bazel',
            'h2', 'h2/u2', 'h2/u2.recorded_inputs', 'h2/u2/BUILD.bazel',
            'h3', 'h3/u3', 'h3/u3.recorded_inputs', 'h3/u3/BUILD.bazel',
        ])
        self.assertIn('kept 3 repositories (1 go_deps', result.stdout)
        self.assertIn('gazelle++go_deps+bazel_gazelle_go_repository_config', result.stdout)
        # The output base is left as it was.
        self.assertTrue((layout.base / 'external' / '+_repo_rules19+bun_checkout').is_dir())

    def test_refuses_without_zig_in_the_cache_and_changes_nothing(self):
        layout = self.layout
        layout.cached(TOOLS, 'h1', 'u1')
        layout.cached(NATS, 'h3', 'u3')
        layout.cached('rules_go++go_sdk+main___download_0_linux_amd64', 'h4', 'u4')
        layout.fetched(ZIG)
        before = layout.left()

        result = layout.run()

        self.assertEqual(result.returncode, 1)
        self.assertIn(ZIG, result.stderr)
        self.assertEqual(layout.left(), before)

    def test_refuses_without_any_go_module_in_the_cache(self):
        layout = self.layout
        layout.cached(TOOLS, 'h1', 'u1')
        layout.cached(ZIG, 'h2', 'u2')
        layout.fetched(NATS)

        result = layout.run()

        self.assertEqual(result.returncode, 1)
        self.assertIn('any go_deps repository', result.stderr)
        self.assertEqual(len(layout.left()), 8)

    def test_a_link_whose_recorded_inputs_are_gone_is_not_an_entry(self):
        layout = self.layout
        layout.cached(TOOLS, 'h1', 'u1')
        layout.cached(ZIG, 'h2', 'u2')
        layout.cached(NATS, 'h3', 'u3')
        (layout.cache / 'h1' / 'u1.recorded_inputs').unlink()

        result = layout.run()

        self.assertEqual(result.returncode, 1)
        self.assertIn(TOOLS, result.stderr)


if __name__ == '__main__':
    unittest.main()
