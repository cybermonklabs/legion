import json
import os
import sys
import subprocess
from pathlib import Path

GH = '/work/infra9347/bin/ghx'
paths = {
    'packages/test-fixtures/src/host-tools.ts',
    'packages/test-fixtures/src/temporary-directories.ts',
    'packages/pi-legion/scripts/skill-scenarios/label-features.test.ts',
    'packages/pi-legion/scripts/skill-scenarios/rig-rpc.test.ts',
    'scripts/e2e/lib/own-group.ts',
    'scripts/e2e/lib/row-waits.ts',
    'scripts/e2e/lib/until-true.ts',
}
if os.environ.get("ALTERNATE_FIXTURE_MODULE"):
    paths = {'packages/test-fixtures/package.json', 'packages/test-fixtures/src/host-tools-bin.ts',
             'packages/test-fixtures/src/version-control-tools.ts'}
if os.environ.get("RIG_TIMER_PATHS"):
    paths = {'packages/pi-legion/scripts/skill-scenarios/rig-rpc.test.ts',
             'packages/pi-legion/scripts/skill-scenarios/test-limit.ts',
             'packages/test-fixtures/src/row-clock.ts'}

def api(*args):
    return json.loads(subprocess.check_output([GH, 'api', *args], text=True))

pages = api('--paginate', '--slurp', 'repos/cybermonklabs/legion/pulls?state=open&per_page=100')
items = [{'number': row['number'], 'head': row['head']['sha'], 'base': row['base']['sha']} for page in pages for row in page]
assert len(items) > 1 and any(i['number'] == 13367 for i in items), len(items)
by_number = {i['number']: i for i in items if i['number'] != 13367}
keys = list(by_number)
if len(sys.argv) > 1:
    keys = keys[int(sys.argv[1]):int(sys.argv[2])]
hits = []
for ix in range(0, len(keys), 25):
    batch = keys[ix:ix+25]
    query = 'query { repository(owner:"cybermonklabs",name:"legion") {' + ' '.join(
        f'p{n}:pullRequest(number:{n}){{ state headRefOid baseRefOid files(first:100){{ totalCount nodes{{path}} pageInfo{{hasNextPage}} }} }}' for n in batch
    ) + '} }'
    rows = api('graphql', '-f', 'owner=cybermonklabs', '-f', f'query={query}')['data']['repository']
    for n in batch:
        row = rows[f'p{n}']; files = row['files']
        if row['state'] != 'OPEN':
            continue
        item = {'number': n, 'head': row['headRefOid'], 'base': row['baseRefOid']}
        changed = {entry['path'] for entry in files['nodes']}
        if files['pageInfo']['hasNextPage']:
            detail = api('--paginate', '--slurp', f'repos/cybermonklabs/legion/pulls/{n}/files?per_page=100')
            assert sum(len(page) for page in detail) == files['totalCount'], n
            changed |= {entry[field] for page in detail for entry in page for field in ('filename','previous_filename') if field in entry}
        for path in sorted(paths & changed):
            hits.append({**item, 'path': path})
            print(hits[-1], flush=True)
    print(f'Checked {min(ix+25,len(keys))}/{len(keys)} open pull requests; {len(hits)} overlaps', flush=True)
if len(sys.argv) == 1:
    name = ('rig-timer-open-overlaps.json' if os.environ.get("RIG_TIMER_PATHS") else
            'fixture-alternate-overlaps.json' if os.environ.get("ALTERNATE_FIXTURE_MODULE") else 'fixture-open-overlaps.json')
    Path('/work/.tmp/bunrat2.8uJNdk', name).write_text(json.dumps(hits, indent=2) + '\n')
for hit in hits:
    print(hit)
