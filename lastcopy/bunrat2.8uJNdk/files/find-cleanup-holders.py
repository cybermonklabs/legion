import json
import os
import subprocess
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

GH = '/work/infra9347/bin/ghx'
paths = {'packages/pi-legion/scripts/skill-scenarios/tree-key-fixtures.ts', 'scripts/e2e/docs/lib/row-waits.md'}

def api(*args):
    return json.loads(subprocess.check_output([GH, 'api', *args], text=True))

pages = api('--paginate', '--slurp', 'repos/cybermonklabs/legion/pulls?state=open&per_page=100')
items = [{ 'number': row['number'], 'head': row['head']['sha'], 'base': row['base']['sha'] }
         for page in pages for row in page if row['number'] != 13679]
assert len(items) > 100, len(items)

def local(item):
    run = subprocess.run(['git', 'diff', '--name-only', '--merge-base', item['base'], item['head'], '--', *sorted(paths)],
                         env={**os.environ, 'GIT_NO_LAZY_FETCH': '1'}, capture_output=True, text=True)
    if run.returncode:
        return None
    return sorted(paths & set(run.stdout.splitlines()))

hits, unknown = [], []
with ThreadPoolExecutor(max_workers=4) as pool:
    for item, found in zip(items, pool.map(local, items), strict=True):
        if found is None:
            unknown.append(item)
        for path in found or ():
            hit = {**item, 'path': path}
            hits.append(hit); print(hit, flush=True)
print(f'Local merge-base diffs: {len(items)-len(unknown)}/{len(items)} readable; {len(hits)} overlaps', flush=True)
for ix in range(0, len(unknown), 25):
    batch = unknown[ix:ix+25]
    query = 'query { repository(owner:"cybermonklabs",name:"legion") {' + ' '.join(
        f'p{i["number"]}:pullRequest(number:{i["number"]}){{ state headRefOid baseRefOid files(first:100){{ totalCount nodes{{path}} pageInfo{{hasNextPage}} }} }}' for i in batch
    ) + '} }'
    rows = api('graphql', '-f', 'owner=cybermonklabs', '-f', f'query={query}')['data']['repository']
    for item in batch:
        n = item['number']; row = rows[f'p{n}']; files = row['files']
        if row['state'] != 'OPEN': continue
        changed = {entry['path'] for entry in files['nodes']}
        if files['pageInfo']['hasNextPage']:
            detail = api('--paginate', '--slurp', f'repos/cybermonklabs/legion/pulls/{n}/files?per_page=100')
            assert sum(len(page) for page in detail) == files['totalCount'], n
            changed |= {entry[field] for page in detail for entry in page for field in ('filename','previous_filename') if field in entry}
        for path in sorted(paths & changed):
            hit = {'number': n, 'head': row['headRefOid'], 'base': row['baseRefOid'], 'path': path}
            hits.append(hit); print(hit, flush=True)
    print(f'API fallback: {min(ix+25,len(unknown))}/{len(unknown)} checked', flush=True)
Path(__file__).with_name('fixture-cleanup-holders.json').write_text(json.dumps(hits, indent=2) + '\n')
print(f'Checked {len(items)} open PRs; {len(hits)} path overlaps.', flush=True)
