import os
from pathlib import Path
import unittest
from unittest.mock import patch

from github_probe_live import Live


REPO = 'example-org/disposable'
REPO_VARIABLE = 'GITHUB_PROBE_DISPOSABLE_REPO'
EXCLUSIONS_VARIABLE = 'GITHUB_PROBE_PRODUCTION_REPOS'


def need(ok, reason):
    if not ok:
        raise ValueError(reason)


class AuthorizationTest(unittest.TestCase):
    def probe(self, values, transport, repo=REPO):
        candidate = {'repository': repo, 'repository_id': 31, 'authorization': 'https://example.org/approval'}
        with patch.dict(os.environ, values, clear=True):
            return Live(repo, candidate, Path(), need, transport=transport)

    def test_refuses_absent_or_empty_runner_inputs_before_a_repository_read(self):
        for values in ({}, {REPO_VARIABLE: ''}, {REPO_VARIABLE: REPO},
                       {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: ''},
                       {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '[]'},
                       {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '{'}):
            with self.subTest(values=values):
                with self.assertRaisesRegex(ValueError, 'GITHUB_PROBE_'):
                    self.probe(values, {})

    def test_excludes_repository_case_insensitively_with_a_transport(self):
        with self.assertRaisesRegex(ValueError, EXCLUSIONS_VARIABLE):
            self.probe({REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["Example-Org/Disposable"]'}, {})

    def test_never_accepts_legion_even_when_the_production_list_omits_it(self):
        for repo in ('cybermonklabs/legion', 'CyberMonkLabs/Legion'):
            with self.subTest(repo=repo):
                values = {REPO_VARIABLE: repo, EXCLUSIONS_VARIABLE: '["example-org/production"]'}
                with self.assertRaisesRegex(ValueError, 'cybermonklabs/legion'):
                    self.probe(values, {}, repo)
        # Control: the same inputs naming an ordinary disposable repository are accepted.
        self.probe({REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["example-org/production"]'}, {})

    def test_reads_the_authorized_repository_identity(self):
        values = {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["example-org/production"]'}
        response = {'status': 200, 'request_id': 'EXAMPLE:1', 'body': {'id': 31, 'full_name': REPO, 'archived': False}}
        self.probe(values, {f'GET /repos/{REPO}': response}).repository()
        response['body']['id'] = 32
        with self.assertRaisesRegex(ValueError, 'repository ID'):
            self.probe(values, {f'GET /repos/{REPO}': response}).repository()
