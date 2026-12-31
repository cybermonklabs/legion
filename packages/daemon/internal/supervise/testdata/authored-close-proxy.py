from contextlib import contextmanager
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import re
from threading import Thread
from urllib.parse import urlsplit
from uuid import uuid4

GATEWAY = 'http://authored-model.example:4000'
MODEL = 'claude-opus-5-5'
LOOPBACK = r'http://127\.0\.0\.1:[1-9]\d{0,4}'
SHA = r'[a-f0-9]{40}'
ISSUE = r'T[A-F0-9]{9}-1'
TOKEN = r'[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}'
WALL_TIME_NOTICE = re.compile(r'\n\nWall time: \d+\.\d{2} seconds\Z')
OBSERVATION_TIME = r'\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|\+00:00)'
ROLES = {'work': 'implementer', 'verify': 'tester', 'review': 'reviewer', 'deliver': 'merger'}
QUOTED = r'"(?:[^"\\\n]|\\.)*"'
ABANDONED_NOTICE = re.compile(
    rf'(?:The session this claim ran before this one, {QUOTED}, was abandoned where it stood: {QUOTED}\. This session is a new one: '
    rf'|You are a new agent on this step\. The session this claim ran before this one, {QUOTED}, '
    rf"was another agent's, of an earlier step, and was left behind: {QUOTED}\. You start in a session of your own, )"
)


def require(condition, detail):
    if not condition:
        raise ValueError(detail)


def blocks(content):
    return [{'type': 'text', 'text': content}] if isinstance(content, str) else content or []


def text(content):
    return '\n'.join(row['text'] for row in blocks(content) if row.get('type') == 'text')


def one(pattern, data, detail):
    matches = set(re.findall(pattern, data, re.M))
    require(len(matches) == 1, detail)
    return matches.pop()


def frame(kind, **fields):
    return f'event: {kind}\ndata: {json.dumps(dict(type=kind, **fields))}\n\n'


def stream(call):
    identifier, name, arguments = call or ('', '', {})
    start = frame('message_start', message={'id': 'msg_' + uuid4().hex, 'type': 'message', 'role': 'assistant',
                                            'model': MODEL, 'content': [], 'stop_reason': None, 'stop_sequence': None,
                                            'usage': {'input_tokens': 1000, 'output_tokens': 0}})
    if name:
        block = frame('content_block_start', index=0, content_block={'type': 'tool_use', 'id': identifier, 'name': name, 'input': {}})
        delta = frame('content_block_delta', index=0, delta={'type': 'input_json_delta', 'partial_json': json.dumps(arguments)})
    else:
        block = frame('content_block_start', index=0, content_block={'type': 'text', 'text': ''})
        delta = frame('content_block_delta', index=0, delta={'type': 'text_delta', 'text': 'The fixture turn is complete.'})
    stop = frame('message_delta', delta={'stop_reason': 'tool_use' if name else 'end_turn', 'stop_sequence': None}, usage={'output_tokens': 16})
    return (start + block + delta + frame('content_block_stop', index=0) + stop + frame('message_stop')).encode()


def shell(identifier, command, timeout=55):
    return identifier, 'bash', {'command': command, 'timeout': timeout, 'i': 'Read the assigned scratch fixture'}


def result(results, identifier):
    row = results[identifier]
    require(not row.get('is_error'), 'the installed tool returned an error')
    return text(row.get('content'))


def json_result(results, identifier):
    stdout = result(results, identifier).strip()
    return json.loads(WALL_TIME_NOTICE.sub('', stdout))


def require_prior_call(messages, call, output):
    identifier, name, arguments = call
    for message in messages:
        for row in blocks(message['content']):
            if row is output:
                raise ValueError('the deployment result precedes its Bash call')
            if message['role'] == 'assistant' and row.get('type') == 'tool_use' and row.get('id') == identifier:
                require(row.get('name') == name and row.get('input') == arguments, 'the preceding deployment command differs')
                return
    raise ValueError('the deployment result has no matching Bash call')


def assigned_brief(messages, issue):
    for message in reversed(messages):
        first, _, rest = message.partition('\n\n')
        if ABANDONED_NOTICE.match(first):
            message = rest
        opening = message.partition('\n')[0]
        if opening.startswith('Work on task '):
            match = re.fullmatch(rf'Work on task (\S+) of {issue} as (\w+)\.', opening)
            require(match, 'the task brief does not name the scratch issue')
            return message, *match.groups()
    return None


def decide(request, record=None):
    require(request.get('model') == MODEL, 'unexpected model label in fixture request')
    system = text(request.get('system'))
    users = [row for message in request['messages'] if message['role'] == 'user' for row in blocks(message['content'])]
    messages = [row['text'] for row in users if row['type'] == 'text']
    results = {row['tool_use_id']: row for row in users if row['type'] == 'tool_result'}
    architect = re.search(r'For the architect of (' + ISSUE + r') only: Call the actual legion tool with (\{[^\n]+?\})\.', system)
    if not architect:
        require(not any(line.startswith('Work on task ') for message in messages for line in message.splitlines()),
                'an assigned task arrived without the authored fixture instructions')
        return None
    issue, registration = architect.groups()
    register = 'toolu_fixture_register'
    if any(message.startswith(f'{issue} is yours and its tree is open at generation ') for message in messages):
        if register in results:
            result(results, register)
            return None
        arguments = json.loads(registration)
        require(set(arguments) == {'op', 'issue', 'artifactId', 'version'} and
                arguments['op'] == 'register_plan' and arguments['issue'] == issue and arguments['version'] == 1,
                'wrong architect registration')
        return register, 'legion', dict(arguments, i='Register the exact authored plan')
    assignment = assigned_brief(messages, issue)
    if assignment is None:
        return None
    brief, task, role = assignment
    if task == 'default/planner' and role == 'planner':
        return None
    generated = bool(re.fullmatch(rf'generated/production/[1-9][0-9]*/{issue}/plan-md#work@1', task))
    require((generated and role == 'tester') or any(task == f'{issue}/plan-md#{name}@1' and role == assigned
                                                     for name, assigned in ROLES.items()), 'unexpected named task or role')
    identity = json.loads(one(r'^Task report identity: (\{[^\n]+\})$', brief, 'expected one named task report identity'))
    require(re.fullmatch(TOKEN, identity.get('run', '')) and re.fullmatch(TOKEN, identity.get('binding_id', '')) and
            type(identity.get('launch')) is int and identity['launch'] > 0 and identity.get('report_write_route') == 'reports',
            'incomplete named task report identity')
    binding = [task, identity['run'], identity['launch'], identity['binding_id']]
    key = sha256(json.dumps(binding, separators=(',', ':')).encode()).hexdigest()[:32]
    action, report = f'toolu_fixture_{key}_bash', f'toolu_fixture_{key}_report'
    if report in results:
        result(results, report)
        return None
    gate = one(r'"(' + LOOPBACK + r')/production\?revision=REVISION"', system, 'expected the loopback deployment fixture')
    pull, head = one(r'gh api --method PUT repos/acme/widgets/pulls/([1-9]\d*)/merge -f sha=(' + SHA + ') -f merge_method=merge',
                     system, 'expected the exact scratch merge instruction')
    pull_route = f'repos/acme/widgets/pulls/{pull}'
    verdict = None
    if generated:
        merge = one(r'^Use acme/widgets at revision (' + SHA + r')\.$', brief, 'generated tester has no exact placement revision')
        require(merge != head and f'Assigned pull request: acme/widgets#{pull}.' in brief, 'wrong generated placement')
        read_deployment = shell(action, f'curl -fsS --max-time 110 "{gate}/production?revision={merge}"', 115)
        if action not in results:
            return read_deployment
        require_prior_call(request['messages'], read_deployment, results[action])
        observed = json_result(results, action)
        require(observed.get('revision') == merge and observed.get('path') == 'authored.txt' and
                observed.get('contents') == f'The authored change for {issue}\n' and
                re.fullmatch(OBSERVATION_TIME, observed.get('observed_at', '')),
                'the Bash deployment result does not prove the assigned protected merge')
        if record is not None:
            record({'kind': 'generated-deployment-result', 'task': task, 'run': identity['run'], 'launch': identity['launch'],
                    'binding_id': identity['binding_id'], 'read_call_id': action, 'report_call_id': report,
                    'deployment': {key: observed[key] for key in ('revision', 'path', 'contents', 'observed_at')},
                    'wall_time_notice': bool(WALL_TIME_NOTICE.search(result(results, action).strip()))})
        body, summary, verdict = {'head': merge}, f'Read deployed authored.txt at protected merge {merge}', 'pass'
    elif role == 'implementer':
        implementation = one(r'and report JSON text "(\{[^\n]+\})"\. End your turn\.', brief, 'missing exact rendered implementation JSON')
        body = json.loads(implementation)
        target = body.get('pull_request', {})
        require(body.get('issue') == issue and body.get('head') == head and target.get('repository') == 'acme/widgets' and
                target.get('number') == int(pull) and type(target.get('pull_id')) is int and type(target.get('repository_id')) is int,
                'the implementer output does not name the prepared immutable pull')
        command = one(r'^(git -C "\$LEGION_WORKSPACE" fetch origin refs/heads/[A-Za-z0-9._/-]+ && git -C "\$LEGION_WORKSPACE" checkout --detach FETCH_HEAD && curl -fsS --max-time 45 --data-binary @"\$LEGION_WORKSPACE/authored.txt" -H "X-Authored-Revision: \$\(git -C "\$LEGION_WORKSPACE" rev-parse HEAD\)" ' + re.escape(gate) + r'/work)$',
                      brief, 'missing exact implementer worktree command')
        if action not in results:
            return shell(action, command)
        result(results, action)
        summary = 'Implemented the authored change'
    elif role == 'tester':
        if action not in results:
            return shell(action, f'curl -fsS --max-time 45 --data-binary @"$LEGION_WORKSPACE/authored.txt" -H "X-Authored-Revision: $(git -C "$LEGION_WORKSPACE" rev-parse HEAD)" {gate}/test')
        result(results, action)
        body, summary, verdict = {'head': head}, 'Verified the authored file at ' + head, 'pass'
    elif role == 'reviewer':
        repo_id, pull_id = one(r'confirm base\.repo\.id ([1-9]\d*), id ([1-9]\d*) and head\.sha ' + head, brief,
                              'missing immutable pull coordinates in the reviewer brief')
        if action not in results:
            check = f'.base.repo.id == {repo_id} and .id == {pull_id} and .head.sha == "{head}"'
            command = (f'set -o pipefail; curl -fsS --max-time 45 {gate}/review && legion review-read diff >&2 && '
                       f"gh api {pull_route} | jq -e '{check}' >&2")
            return shell(action, command)
        result(results, action)
        approval = action + '_approval'
        if approval not in results:
            return shell(approval, f"gh api --method POST {pull_route}/reviews -f event=APPROVE -f commit_id={head} -f 'body=Ship it.'")
        approved = json_result(results, approval)
        require(type(approved.get('id')) is int and approved.get('commit_id') == head and approved.get('state') == 'APPROVED',
                'the provider did not confirm the assigned approval')
        body, summary, verdict = {'head': head}, f'Provider review {approved["id"]} approved {head}', 'pass'
    else:
        if action not in results:
            return shell(action, f'curl -fsS --max-time 45 {gate}/merge-ready && gh api repos/acme/widgets/branches/main && '
                         f'gh api repos/acme/widgets/rules/branches/main && gh api --method PUT {pull_route}/merge -f sha={head} -f merge_method=merge')
        result(results, action)
        final = action + '_finalization'
        if final not in results:
            return shell(final, f'curl -fsS --max-time 45 {gate}/merge')
        body = json_result(results, final)
        require(body.get('head') == head, 'wrong protected finalization head')
        summary = 'Reported the exact protected finalization'
    arguments = {'op': 'handoff_complete', 'summary': summary, 'task_report': identity, 'report': json.dumps(body),
                 'i': 'Report the verified assigned scratch task'}
    if verdict:
        arguments['verdict'] = verdict
    return report, 'legion', arguments


@contextmanager
def serve(record):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            target = urlsplit(self.path)
            allowed = target.scheme == 'http' and target.netloc == urlsplit(GATEWAY).netloc and not target.query and not target.fragment
            if not allowed or target.path not in ('/v1/messages', '/v1/messages/count_tokens'):
                self.send_error(403, 'Only the fixture model route is available')
                return
            if target.path.endswith('count_tokens'):
                body, kind = b'{"input_tokens":1000}', 'application/json'
            else:
                try:
                    size = int(self.headers['Content-Length'])
                    require(0 < size <= 12 << 20, 'fixture request size refused')
                    request = json.loads(self.rfile.read(size))
                    call = decide(request, record)
                    require(not call or any(tool.get('name') == call[1] for tool in request.get('tools', [])),
                            'the assigned installed tool is not offered')
                except (KeyError, TypeError, ValueError):
                    record({'kind': 'rejected-fixture-request'})
                    self.send_error(400, 'The fixture rejected the current tool context')
                    return
                record({'kind': 'fixture-response', 'call_id': call[0] if call else None, 'tool': call[1] if call else None})
                body, kind = stream(call), 'text/event-stream'
            self.send_response(200)
            self.send_header('Content-Type', kind)
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_CONNECT(self):
            self.send_error(403, 'The fixture never opens an upstream connection')

    with ThreadingHTTPServer(('127.0.0.1', 0), Handler) as server:
        thread = Thread(target=server.serve_forever)
        thread.start()
        try:
            yield f'http://127.0.0.1:{server.server_port}'
        finally:
            server.shutdown()
            thread.join()
