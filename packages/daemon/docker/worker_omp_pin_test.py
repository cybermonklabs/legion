import json
import re
import unittest
from pathlib import Path

import yaml


ROOT = Path(__file__).resolve().parents[3]
MANIFEST = '.github/ci-tools.yaml'
DOCKERFILE = 'packages/daemon/docker/worker.Dockerfile'
ARGUMENT = 'OMP_SHA256'
SHA256 = re.compile(r'\A[0-9a-f]{64}\Z')
CLAUDE = '@anthropic-ai/claude-code'
CLAUDE_WORKER = 'packages/daemon/docker/claude-code'
TOOLS = 'bazel/tools/tools.MODULE.bazel'


class WorkerOmpPinTest(unittest.TestCase):
    def test_manifest_digest_matches_worker_dockerfile(self):
        manifest = yaml.load((ROOT / MANIFEST).read_text(), Loader=yaml.BaseLoader)
        rows = [row for row in manifest['no_second_source'] if row.get('name') == 'omp']
        self.assertEqual(len(rows), 1, f'{MANIFEST} must have exactly one no_second_source row named omp')
        manifest_digest = rows[0].get('digest', '')
        self.assertRegex(manifest_digest, SHA256, f'{MANIFEST} omp digest must be 64 lowercase hex digits')

        # Every spelling that Docker takes counts, but the shell readers of this line (rig.sh and
        # daemon-dispatch-skew.sh) take only this one.
        assignments = re.findall(
            rf'^[ \t]*(?i:ARG)[ \t]+{re.escape(ARGUMENT)}[ \t]*=.*$',
            (ROOT / DOCKERFILE).read_text(),
            re.MULTILINE,
        )
        self.assertEqual(
            assignments,
            [f'ARG {ARGUMENT}={manifest_digest}'],
            f'{DOCKERFILE} must assign ARG {ARGUMENT} once, as the omp digest of {MANIFEST}',
        )

    def test_claude_code_copies_match_the_pin(self):
        pin = (ROOT / '.claude-code-pin').read_text().strip()
        manifest = json.loads((ROOT / CLAUDE_WORKER / 'package.json').read_text())
        lock = json.loads((ROOT / CLAUDE_WORKER / 'package-lock.json').read_text())['packages']
        locked = {name: entry['version'] for name, entry in lock.items() if name.startswith(f'node_modules/{CLAUDE}')}
        locked['dependencies'] = lock['']['dependencies'][CLAUDE]
        tools = re.findall(rf'integrity = {{"([^"]+)": .*\n +package = "{CLAUDE}-linux-(\w+)"', (ROOT / TOOLS).read_text())
        for path, versions, expected in (
            (f'{CLAUDE_WORKER}/package.json', manifest['dependencies'][CLAUDE], pin),
            (f'{CLAUDE_WORKER}/package-lock.json', locked, dict.fromkeys(locked, pin)),
            (TOOLS, tools, [(pin, 'x64'), (pin, 'arm64')]),
        ):
            with self.subTest(path):
                self.assertEqual(versions, expected, f'{path} must name the Claude Code of .claude-code-pin')
