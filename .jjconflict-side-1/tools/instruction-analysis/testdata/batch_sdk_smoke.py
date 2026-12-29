"""Exercise Anthropic SDK batch methods through a synthetic loopback gateway."""
from contextlib import contextmanager
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
from tempfile import TemporaryDirectory
from threading import Thread
import unittest
from unittest.mock import patch

from unseen_gateway import GatewayStop, ReviewGateway, ReviewReply, message_params

BASE = '/v1/messages/batches'
BATCH = 'msgbatch_fixture123'
ITEM = f'{BASE}/{BATCH}'
TOKEN = 'loopback-test-token'
MODEL = 'claude-opus-5-5'
PROMPT = 'synthetic fixture input'


class FakeGateway(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def send(self, status, value, content_type='application/json'):
        body = value if isinstance(value, bytes) else json.dumps(value).encode()
        self.send_response(status)
        self.send_header('Content-Type', content_type)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def observe(self):
        self.server.calls.append((self.command, self.path, self.headers.get('Authorization'), self.headers.get('X-Api-Key')))
        self.server.versions.append(self.headers.get_all('Anthropic-Version'))

    def do_POST(self):
        self.observe()
        self.server.body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        if self.server.capacity:
            self.send(529, {'type': 'error', 'error': {'type': 'overloaded_error', 'message': 'synthetic privacy marker'}})
        else:
            self.send(200, self.meta('in_progress', None))

    def do_GET(self):
        self.observe()
        if self.path == ITEM:
            self.send(200, self.meta('ended', self.server.results_url))
        elif self.path == ITEM + '/results':
            self.send(200, self.server.results, 'application/x-jsonl')
        else:
            self.send(404, {'type': 'error', 'error': {'type': 'not_found_error', 'message': 'synthetic route not found'}})

    def meta(self, status, result):
        at = datetime.now(timezone.utc).isoformat()
        return {'id': BATCH, 'type': 'message_batch', 'processing_status': status, 'results_url': result,
                'created_at': at, 'expires_at': at, 'ended_at': at if status == 'ended' else None,
                'archived_at': None, 'cancel_initiated_at': None,
                'request_counts': {'processing': 0, 'succeeded': 1, 'errored': 0, 'canceled': 0, 'expired': 0}}


def result(stop='end_turn'):
    message = {'id': 'msg_synthetic', 'model': MODEL, 'role': 'assistant', 'type': 'message',
               'stop_reason': stop, 'stop_sequence': None, 'content': [{'type': 'text', 'text': '{"findings":[]}'}],
               'usage': {'input_tokens': 23, 'output_tokens': 4}}
    return (json.dumps({'custom_id': 'case-001-w0001-discover', 'result': {'type': 'succeeded', 'message': message}}) + '\n').encode()


@contextmanager
def fake_gateway():
    with ThreadingHTTPServer(('127.0.0.1', 0), FakeGateway) as server:
        server.calls, server.body, server.capacity = [], None, False
        server.versions = []
        server.results_url, server.results = ITEM + '/results', result()
        worker = Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            with TemporaryDirectory() as temp:
                gateway = ReviewGateway(f'http://127.0.0.1:{server.server_port}', '', Path(temp) / 'trace')
                with patch.dict('os.environ', {'ANALYSIS_GATEWAY_TOKEN': TOKEN, 'ANTHROPIC_API_KEY': 'do-not-use'}):
                    yield server, gateway, Path(temp) / 'trace'
        finally:
            server.shutdown()
            worker.join()


class SDKAcceptance(unittest.TestCase):
    def test_sdk_follows_the_documented_relative_results_url(self):
        with fake_gateway() as (server, gateway, trace):
            requests = [{'custom_id': 'case-001-w0001-discover', 'params': message_params(MODEL, 'fixture', PROMPT)}]
            self.assertEqual(gateway.create_batch(requests), BATCH)
            self.assertEqual(gateway.batch_status(BATCH), 'ended')
            self.assertEqual(gateway.batch_results(BATCH), {'case-001-w0001-discover': ReviewReply({'findings': []}, MODEL)})
            self.assertEqual(server.body, {'requests': requests})
            self.assertEqual(server.calls, [('POST', BASE, f'Bearer {TOKEN}', None),
                                            ('GET', ITEM, f'Bearer {TOKEN}', None),
                                            ('GET', ITEM, f'Bearer {TOKEN}', None),
                                            ('GET', ITEM + '/results', f'Bearer {TOKEN}', None)])
            self.assertEqual(server.versions, [['2023-06-01']] * 4)
            self.assertNotIn(TOKEN, trace.read_text())
            self.assertNotIn(PROMPT, trace.read_text())

    def test_forged_off_origin_or_other_batch_results_url_does_not_send(self):
        for unexpected in ('https://untrusted.example.invalid' + ITEM + '/results', BASE + '/msgbatch_other/results'):
            with self.subTest(unexpected=unexpected), fake_gateway() as (server, gateway, _trace):
                server.results_url = unexpected
                with self.assertRaisesRegex(GatewayStop, 'invalid_batch_results_url'):
                    gateway.batch_results(BATCH)
                self.assertEqual([call[1] for call in server.calls], [ITEM])

    def test_sdk_capacity_rejection_is_not_retried(self):
        with fake_gateway() as (server, gateway, trace):
            server.capacity = True
            with self.assertRaises(GatewayStop) as caught:
                gateway.create_batch([{'custom_id': 'fixture', 'params': message_params(MODEL, 'fixture', PROMPT)}])
            self.assertEqual((caught.exception.reason, caught.exception.error_code), ('http_529', 'overloaded_error'))
            self.assertEqual(len(server.calls), 1)
            self.assertNotIn('synthetic privacy marker', trace.read_text())

    def test_sdk_result_stream_keeps_provider_refusal_policy(self):
        with fake_gateway() as (server, gateway, _trace):
            server.results = result('refusal')
            reply = gateway.batch_results(BATCH)['case-001-w0001-discover']
            self.assertEqual(reply, ReviewReply({}, MODEL, 'model_refusal'))

    def test_malformed_typed_result_cannot_log_its_raw_value(self):
        import warnings
        marker = 'FLEAK'
        malformed = json.loads(result())
        malformed['custom_id'] = {'field': marker}
        with fake_gateway() as (server, gateway, trace), warnings.catch_warnings(record=True) as warnings_seen:
            server.results = (json.dumps(malformed) + '\n').encode()
            warnings.simplefilter('always')
            with self.assertRaises(GatewayStop) as caught:
                gateway.batch_results(BATCH)
            self.assertFalse(any(marker in str(warning.message) for warning in warnings_seen))
            self.assertNotIn(marker, trace.read_text())
            self.assertEqual(caught.exception.reason, 'invalid_response')


if __name__ == '__main__':
    unittest.main()
