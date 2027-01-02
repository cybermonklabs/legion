import importlib.util
import io
import unittest
import urllib.error
from pathlib import Path

SCRIPT = Path(__file__).absolute().with_name('ci-rerun-failures.py')
SPEC = importlib.util.spec_from_file_location('ci_rerun_failures', SCRIPT)
rerun = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(rerun)

REPOSITORY = 'cybermonklabs/legion'


class ClientTest(unittest.TestCase):
    def test_the_redirected_log_download_carries_no_token(self):
        sent = []

        class Response(io.BytesIO):
            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

        def api_open(request, timeout):
            sent.append((request.full_url, dict(request.header_items())))
            raise urllib.error.HTTPError(request.full_url, 302, 'Found', {'Location': 'https://blob.example/log?sig=1'}, None)

        def plain_open(request, timeout):
            sent.append((request.full_url, dict(request.header_items())))
            return Response(b'log')

        client = rerun.GitHubClient('https://api.example', 'secret', REPOSITORY, api_open=api_open, plain_open=plain_open)
        self.assertEqual(client.log(7), b'log')
        self.assertEqual(sent[0][0], f'https://api.example/repos/{REPOSITORY}/actions/jobs/7/logs')
        self.assertEqual(sent[0][1].get('Authorization'), 'Bearer secret')
        self.assertEqual(sent[1][0], 'https://blob.example/log?sig=1')
        self.assertNotIn('Authorization', sent[1][1])


if __name__ == '__main__':
    unittest.main()
