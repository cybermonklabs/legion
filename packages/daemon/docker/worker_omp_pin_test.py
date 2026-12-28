import re
import unittest
from pathlib import Path

import yaml


ROOT = Path(__file__).resolve().parents[3]
MANIFEST = '.github/ci-tools.yaml'
DOCKERFILE = 'packages/daemon/docker/worker.Dockerfile'
ARGUMENT = 'OMP_SHA256'
SHA256 = re.compile(r'\A[0-9a-f]{64}\Z')


class WorkerOmpPinTest(unittest.TestCase):
    def test_manifest_digest_matches_worker_dockerfile(self):
        manifest = yaml.load((ROOT / MANIFEST).read_text(), Loader=yaml.BaseLoader)
        rows = [row for row in manifest['no_second_source'] if row.get('name') == 'omp']
        self.assertEqual(len(rows), 1, f'{MANIFEST} must have exactly one no_second_source row named omp')
        manifest_digest = rows[0].get('digest', '')
        self.assertRegex(manifest_digest, SHA256, f'{MANIFEST} omp digest must be 64 lowercase hex digits')

        defaults = re.findall(
            rf'^[ \t]*(?i:ARG)[ \t]+{re.escape(ARGUMENT)}[ \t]*=(.*)$',
            (ROOT / DOCKERFILE).read_text(),
            re.MULTILINE,
        )
        self.assertEqual(len(defaults), 1, f'{DOCKERFILE} must assign ARG {ARGUMENT} exactly once')
        worker_digest = defaults[0].strip()
        self.assertRegex(worker_digest, SHA256, f'{DOCKERFILE} ARG {ARGUMENT} must be 64 lowercase hex digits')
        self.assertEqual(
            manifest_digest,
            worker_digest,
            f'Oh My Pi archive digest mismatch: {MANIFEST} pins {manifest_digest}; '
            f'{DOCKERFILE} pins {worker_digest}',
        )
