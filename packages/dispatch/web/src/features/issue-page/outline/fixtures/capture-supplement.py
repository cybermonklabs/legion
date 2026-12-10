#!/usr/bin/env python3
"""Capture remaining legacy tree forms on a separately built, real server.

Run in the external build Job. All paths and the isolated database are inputs.
Boot, HTTP recording and page walking follow the earlier synthetic tree client.
Seed requests come from SeedTreeViewFixture, SeedTreeFixture and the Keep and
from_ask route examples at the supplied source commit. Only the final visibility
step writes SQL; no SQL writes state. Missing forms remain capture observations.
"""

import argparse
import hashlib
import http.client
import json
from pathlib import Path
import secrets
import socket
import subprocess
import time
from urllib.parse import quote, urlencode


SPEC = (
    ':::callout{#memo}\nOpening memo.\n:::\n\n'
    ':::callout{#not-memo}\nNot the opening memo.\n:::\n\n'
    '::::callout{#outer}\nRequirement context.\n\n'
    ':::requirement{#r1}\nFirst requirement.\n:::\n::::\n\n'
    ':::requirement{#r2}\nSecond requirement.\n:::\n\n'
    ':::requirement{#unserved}\nCompulsory unserved requirement.\n:::\n\n'
    '::::decision{#d1 uncertainty="low"}\nKeep the original sources.\n\n'
    ':::reading{#g1}\nThe recorded reading.\n:::\n::::\n'
)
ANSWER = 'Keep it whole.\nNo rewrite.'


def sha256(raw):
    return hashlib.sha256(raw).hexdigest()


def now():
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())


class Capture:
    def __init__(self, args):
        self.args = args
        self.out = args.output
        self.out.mkdir(parents=True, exist_ok=False)
        self.binary_sha256 = sha256(args.binary.read_bytes())
        self.local_credential = secrets.token_urlsafe(32)
        self.rows = []
        self.process = None
        self.log = None
        self.port = None
        self.save('manifest.json', self.manifest())

    def manifest(self):
        return {
            'commit': self.args.head, 'tree': self.args.tree,
            'binary_sha256': self.binary_sha256, 'storage_mode': 'legacy',
            'seeding': 'routes; final visibility step is store-seeded',
            'responses': self.rows,
        }

    def save(self, name, value):
        (self.out / name).write_text(json.dumps(value, indent=2, ensure_ascii=False) + '\n')

    def sql(self, query):
        return subprocess.check_output([
            str(self.args.postgres_bin / 'psql'), '-XAt', '-v', 'ON_ERROR_STOP=1',
            self.args.database_url, '-c', query,
        ], text=True).strip()

    def request(self, label, method, path, body=None, reader='alice', session=None, expected=None, seeding='routes'):
        if session is not None:
            body = dict(body or {})
            actor = dict(body.get('actor') or {})
            actor.update(kind='session', id=session)
            body['actor'] = actor
        data = json.dumps(body, separators=(',', ':')).encode() if body is not None else b''
        headers = {'Content-Type': 'application/json'}
        if session is not None:
            headers['Authorization'] = 'Bearer ' + self.local_credential
        elif reader is not None:
            headers['X-Dispatch-User'] = reader
        sequence = len(self.rows) + 1
        stem = f'{sequence:04d}-{label}'
        recorded = {key: value for key, value in headers.items() if key.lower() not in ('authorization', 'cookie', 'set-cookie')}
        request_bytes = (method + ' ' + path + ' HTTP/1.1\r\n' + ''.join(key + ': ' + value + '\r\n' for key, value in recorded.items()) + '\r\n').encode() + data
        (self.out / (stem + '.request.http')).write_bytes(request_bytes)
        started = now()
        connection = http.client.HTTPConnection('127.0.0.1', self.port, timeout=180)
        try:
            connection.request(method, path, body=data if body is not None else None, headers=headers)
            response = connection.getresponse()
            raw = response.read()
            response_headers = response.getheaders()
            if any(key.lower() in ('set-cookie', 'authorization') for key, _ in response_headers):
                raise RuntimeError(label + ': response contains credentials; capture it again without them')
            full = (f'HTTP/{response.version // 10}.{response.version % 10} {response.status} {response.reason}\r\n' + ''.join(key + ': ' + value + '\r\n' for key, value in response_headers) + '\r\n').encode() + raw
            row = {
                'sequence': sequence, 'label': label, 'commit': self.args.head,
                'method': method, 'path': path, 'status': response.status,
                'started': started, 'ended': now(), 'reader': reader if session is None else session,
                'http_file': stem + '.http', 'request_file': stem + '.request.http',
                'body_file': stem + '.body', 'body_sha256': sha256(raw),
                'body_bytes': len(raw), 'http_sha256': sha256(full),
                'request_sha256': sha256(request_bytes), 'seeding': seeding,
            }
            (self.out / row['http_file']).write_bytes(full)
            (self.out / row['body_file']).write_bytes(raw)
            self.rows.append(row)
            self.save('manifest.json', self.manifest())
            print(f'CAPTURE {sequence} {label} {response.status} {row["body_sha256"]}', flush=True)
            if expected is not None and response.status != expected:
                raise RuntimeError(f'{label}: expected {expected}, got {response.status}: {raw[:1000]!r}')
        finally:
            connection.close()
        try:
            return json.loads(raw)
        except (ValueError, UnicodeDecodeError):
            return None

    def boot(self):
        home = self.out.parent / 'server-home'
        home.mkdir(exist_ok=False)
        listener = socket.socket()
        listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        listener.bind(('127.0.0.1', 0))
        listener.listen()
        self.port = listener.getsockname()[1]
        env = {
            'HOME': str(home), 'XDG_CONFIG_HOME': str(home), 'XDG_DATA_HOME': str(home),
            'DATABASE_URL': self.args.database_url,
            'DISPATCH_AGENT_TOKEN': self.local_credential,
            'DISPATCH_IDENTITY': 'header:X-Dispatch-User', 'DISPATCH_IDENTITY_HEADER_TRUSTED': '1',
            'DISPATCH_LISTEN_HOST': '127.0.0.1', 'DISPATCH_PORT': str(self.port),
            'DISPATCH_LISTEN_FD': str(listener.fileno()), 'DISPATCH_WEB_DIST': str(home),
            'DISPATCH_NATS_DISABLED': '1', 'DISPATCH_TEST_HOOKS': '1',
            'DISPATCH_TEST_SETTLE_DELAY': '1h', 'DISPATCH_TEST_POOL_BUDGET': '40',
            'DISPATCH_SIGNING_KEY': secrets.token_hex(32),
        }
        self.log = (self.out / 'server.log').open('wb')
        try:
            self.process = subprocess.Popen([str(self.args.binary)], cwd=home, env=env,
                                            stdout=self.log, stderr=subprocess.STDOUT,
                                            pass_fds=(listener.fileno(),))
        finally:
            listener.close()
        deadline = time.monotonic() + 180
        while time.monotonic() < deadline:
            if self.process.poll() is not None:
                raise RuntimeError('server exited before its health answer')
            try:
                connection = http.client.HTTPConnection('127.0.0.1', self.port, timeout=2)
                connection.request('GET', '/healthz')
                response = connection.getresponse()
                response.read()
                connection.close()
                if response.status == 200:
                    health = self.request('health', 'GET', '/healthz', expected=200)
                    if health.get('commit') != self.args.head:
                        raise RuntimeError('health does not name the supplied source commit')
                    return
            except (OSError, http.client.HTTPException):
                pass
            time.sleep(0.2)
        raise RuntimeError('server did not become healthy')

    def walk(self, label, issue, selector=(), reader='alice', seeding='routes'):
        pages = []
        cursor = None
        seen = set()
        while True:
            query = list(selector)
            if cursor is not None:
                query.append(('cursor', cursor))
            page = self.request(label + '-' + str(len(pages)), 'GET', '/api/v1/issues/' + issue + '/tree?' + urlencode(query), reader=reader, expected=200, seeding=seeding)
            pages.append(page)
            cursor = page.get('cursor')
            if not cursor:
                return pages
            if cursor in seen:
                raise RuntimeError('capture page chain repeats a cursor')
            seen.add(cursor)

    def stop(self):
        if self.process is not None and self.process.poll() is None:
            self.process.terminate()
            try:
                self.process.wait(timeout=90)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait()
        if self.log is not None:
            self.log.close()


def nodes(pages):
    return [node for page in pages for node in page['nodes']]


def find(pages, identity):
    return next((node for node in nodes(pages) if node['id'] == identity), None)


def run(capture):
    capture.boot()
    capture.request('seed-project', 'POST', '/api/v1/projects', {'key': 'WIRE', 'name': 'Tree views'}, expected=201)
    created = capture.request('seed-root', 'POST', '/api/v1/issues', {'project': 'WIRE', 'title': 'Views of one walk', 'spec': SPEC, 'force': True}, expected=201)
    issue = created['key']
    spec = created['primary_artifact_id']
    spec_key = capture.sql("select ref_key from artifacts where id = '" + spec.replace("'", "''") + "'::uuid")
    oracle = {
        'source_commit': capture.args.head, 'issue': issue, 'spec_artifact_id': spec,
        'spec_key': spec_key, 'settled_node': spec_key + '#r1',
        'overtaken_node': spec_key + '#r2', 'author_only_node': spec_key + '#not-memo',
        'seed_sources': [
            'api/apitest/tree_views.go:91-123', 'api/apitest/tree_views.go:148-168',
            'api/decision_keep_test.go:51-80', 'api/decision_node_test.go:319-322',
            'cmd/dispatch/node_read_tree_test.go:180-187',
        ],
    }
    observations = {}
    unknown = capture.request('unknown-key', 'GET', '/api/v1/issues/NOPE-1/tree')
    unknown_status = capture.rows[-1]['status']
    unauthenticated = capture.request('no-identity', 'GET', '/api/v1/issues/' + issue + '/tree', reader=None)
    unauthenticated_status = capture.rows[-1]['status']
    observations['W-13'] = {'unknown_key_status': unknown_status, 'unknown_key_answer': unknown,
                             'no_identity_status': unauthenticated_status,
                             'no_identity_code': unauthenticated.get('code') if isinstance(unauthenticated, dict) else None,
                             'authentication_refused': unauthenticated_status in (401, 403)}
    state_path = '/api/v1/issues/' + issue + '/nodes/'
    capture.request('make-proposed', 'POST', state_path + quote(oracle['settled_node'], safe='') + '/state', {'state': 'proposed'}, expected=200)
    capture.request('settle', 'POST', state_path + quote(oracle['settled_node'], safe='') + '/settle', {}, expected=200)
    settled = capture.walk('settled', issue)
    capture.request('make-overtaken', 'POST', state_path + quote(oracle['overtaken_node'], safe='') + '/state', {'state': 'overtaken'}, expected=200)
    overtaken = capture.walk('overtaken', issue)
    observations['W-14'] = {'settled': (find(settled, oracle['settled_node']) or {}).get('state') == 'settled',
                             'overtaken': (find(overtaken, oracle['overtaken_node']) or {}).get('state') == 'overtaken'}
    agent = capture.request('seed-agent-decision', 'POST', '/api/v1/issues/' + issue + '/artifacts', {
        'name': 'titled.md', 'content': ":::decision{#t1}\nA session's decision.\n:::\n",
        'actor': {'origin': {'session_title': 'The stamped tree title'}},
    }, session='tree-titled', expected=201)['artifact']
    agent_key = capture.sql("select ref_key from artifacts where id = '" + agent['id'].replace("'", "''") + "'::uuid")
    oracle['kept_node'] = agent_key + '#t1'
    before_keep = capture.walk('before-keep', issue, [('view', 'decisions')])
    decision = (find(before_keep, oracle['kept_node']) or {}).get('decision') or {}
    if decision.get('text_sha256'):
        capture.request('keep', 'POST', '/api/v1/artifacts/' + agent['id'] + '/blocks/t1/keep', {'text_sha256': decision['text_sha256']})
        keep_status = capture.rows[-1]['status']
    else:
        keep_status = None
    after_keep = capture.walk('kept', issue, [('view', 'decisions')])
    kept = (find(after_keep, oracle['kept_node']) or {}).get('decision') or {}
    observations['W-15'] = {'keep_status': keep_status, 'kept': kept.get('kept'), 'waiting_review': kept.get('waiting_review')}
    asked = capture.request('seed-question', 'POST', '/api/v1/issues/' + issue + '/asks', {
        'question': 'Keep the source?', 'options': [{'label': 'Keep: exactly'}, {'label': 'Change: not now'}],
    }, expected=201)
    capture.request('seed-answer', 'POST', '/api/v1/asks/' + asked['id'] + '/answer', {'selected': ['Keep: exactly'], 'text': ANSWER, 'expected_edited_at': None}, expected=200)
    restating = capture.request('seed-restating-decision', 'POST', '/api/v1/issues/' + issue + '/artifacts', {
        'name': 'restating.md',
        'content': ':::decision{#restated from_ask="dispatch://' + issue + '/ask/' + asked['id'] + '"}\n' + ANSWER + '\n:::\n',
    }, session='tree-titled')
    restating_status = capture.rows[-1]['status']
    restated_key = None
    if isinstance(restating, dict) and isinstance(restating.get('artifact'), dict):
        artifact = restating['artifact']['id']
        restated_key = capture.sql("select ref_key from artifacts where id = '" + artifact.replace("'", "''") + "'::uuid") + '#restated'
    after_restating = capture.walk('restating', issue, [('view', 'decisions')])
    target = find(after_restating, restated_key) if restated_key is not None else None
    from_ask = any(edge['kind'] == 'from_ask' and edge['from']['id'] == restated_key and edge['to']['id'] == asked['id'] for page in after_restating for edge in page.get('tuples', []))
    answered = (find(after_restating, asked['id']) or {}).get('ask', {}).get('answer_state') == 'answered'
    decision_shaped = {(edge['to']['kind'], edge['to']['id']) for page in after_restating for edge in page.get('tuples', []) if edge['kind'] == 'shaped' and edge['from']['id'] == restated_key}
    ask_shaped = {(edge['to']['kind'], edge['to']['id']) for page in after_restating for edge in page.get('tuples', []) if edge['kind'] == 'shaped' and edge['from']['id'] == asked['id']}
    oracle.update(answered_ask=asked['id'], restating_node=restated_key)
    observations['W-17'] = {'write_status': restating_status, 'node_returned': target is not None,
                             'from_ask_tuple': from_ask,
                             'answered_ask': answered,
                             'decision_shaped_nodes': sorted(decision_shaped), 'ask_shaped_nodes': sorted(ask_shaped),
                             'restates_answer_relationship': target is not None and from_ask and answered and decision_shaped.issubset(ask_shaped),
                             'decision_payload': target.get('decision') if target is not None else None}
    capture.save('seed-oracle.json', oracle)
    target = oracle['author_only_node']
    changed = capture.sql("update graph_nodes set visibility = 'author', made_by = '{\"kind\":\"user\",\"id\":\"bob\"}' where kind = 'block' and id = '" + target.replace("'", "''") + "' returning kind, id, visibility, made_by")
    capture.save('visibility-write.json', {'seeding': 'store-seeded', 'node': target, 'returned': changed})
    as_author = capture.walk('author-visible', issue, reader='bob', seeding='store-seeded')
    as_other = capture.walk('author-hidden', issue, reader='alice', seeding='store-seeded')
    author_node = find(as_author, target)
    observations['W-18'] = {'seeding': 'store-seeded', 'author_sees_node': author_node is not None,
                             'visibility': author_node.get('visibility') if author_node is not None else None,
                             'other_reader_sees_node': find(as_other, target) is not None}
    capture.save('observed-forms.json', observations)
    capture.save('complete.json', {'ended': now(), 'status': 'captured', 'observations': observations})
    print('OBSERVED ' + json.dumps(observations, sort_keys=True), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--source-root', type=Path, required=True)
    parser.add_argument('--binary', type=Path, required=True)
    parser.add_argument('--database-url', required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--postgres-bin', type=Path, required=True)
    parser.add_argument('--head', required=True)
    parser.add_argument('--tree', required=True)
    args = parser.parse_args()
    actual = subprocess.check_output(['git', '-C', str(args.source_root), 'rev-parse', 'HEAD', 'HEAD^{tree}'], text=True).splitlines()
    if actual != [args.head, args.tree]:
        parser.error('source checkout does not match the supplied commit and tree')
    capture = Capture(args)
    try:
        run(capture)
    finally:
        capture.stop()


if __name__ == '__main__':
    main()
