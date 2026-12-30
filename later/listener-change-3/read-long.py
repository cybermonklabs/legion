"""Usage: read-long.py <run id>. Per job: each notice of the session since the loss, in message lives, and the open place after each answer."""
import json, pathlib, subprocess, sys
from datetime import datetime

LIFE = 360.0
run = sys.argv[1]
root = pathlib.Path('/legion/scratch/tmp/tester/cfinal') / f'run-{run}'
jobs = json.loads(subprocess.run(['gh', 'run', 'view', run, '-R', 'cybermonklabs/legion', '--json', 'jobs'], capture_output=True, text=True, check=True).stdout)['jobs']


def lines(path):
    for line in open(path, encoding='utf-8'):
        try:
            value = json.loads(line)
            yield json.loads(value) if isinstance(value, str) else value
        except ValueError:
            continue


def at(text):
    return datetime.fromisoformat(text.replace('Z', '+00:00')[:26].rstrip('+') + '+00:00' if '.' in text else text.replace('Z', '+00:00')).timestamp()


for job in jobs:
    name = job['name']
    print(f"## {name}: {job['status']} {job['conclusion']}")
    if job['status'] != 'completed':
        continue
    where = root / f'tester-{name}'
    if not list(where.rglob('report.json')):
        where.mkdir(parents=True, exist_ok=True)
        subprocess.run(['gh', 'run', 'download', run, '-R', 'cybermonklabs/legion', '-n', f'tester-{name}', '-D', str(where)], capture_output=True)
    for report in where.rglob('report.json'):
        for result in json.load(open(report))['results']:
            print('  verdict:', result['verdict'], str(result.get('reason') or '').split('\n')[0][:300])
    found = list(where.rglob('listener-change.jsonl'))
    if not found:
        continue
    steps = list(lines(found[0]))
    looks = [s for s in steps if s.get('held')]
    session = next(s['held']['returned']['consumer']['name'][2:] for s in looks if s['held'].get('returned', {}).get('consumer'))
    relay = list(lines(next(where.rglob('relay.jsonl'))))
    stored = next(r['at'] / 1000 for r in relay if r.get('kind') == 'published' and 'expired-unread' in r['envelope'].get('payload_summary', ''))
    loss = stored + LIFE
    answers = [r['at'] / 1000 for r in relay if r.get('kind') == 'http' and r.get('path') == '/v1/messages/send' and r['request'].get('target_session') == session and r['at'] / 1000 > loss]
    for line in lines(next(where.rglob('listener-lines.jsonl'))):
        if line.get('session_id') == session and 'tells a session' in line.get('msg', '') and at(line['time']) > stored:
            t = at(line['time'])
            print(f"  notice {line.get('known_by'):8} {t - loss:7.1f} s after the loss = {(t - loss) / LIFE:5.2f} lives, after {sum(a < t for a in answers)} answers")
    for s in steps:
        if s['step'].startswith('the notices of one lost'):
            print('  counts', s['counts'], 'unchanged', s['unchanged'], 'quiet s', round(s['quietMs'] / 1000))
    for s in looks:
        if s['step'].startswith('answer ') or s['step'] in ('told of the loss', 'after the loss', 'after more answers'):
            held = s['held']['returned']
            expiry = json.loads(held['known']).get('expiry', {}) if held.get('known') else {}
            places = [(o['sequence'], round(o.get('stored_at', 0) / 1000 - loss)) for o in expiry.get('open', [])]
            lost = [(l['stream_id'][:6], l['sequence']) for l in expiry.get('lost', [])]
            print(f"  {s['step']:20} at {s['at'] / 1000 - loss:6.0f} s front {s.get('first')} answered {held['consumer']['ack_floor']['stream_seq']} open {places} lost {lost}")
