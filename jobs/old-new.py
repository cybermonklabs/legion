"""The old-new check, in a Job that jobs/launch.sh starts with --kind old-new: zz-compare/old-new.ts
over shard I of N (JOB_SHARD) of one set of texts (JOB_SET: generated, census1 or census2), which
calls the textarea's list keys of two commits on the same inputs and compares every result. The old
commit is JOB_BASE; the new one is the checkout under test (/work/src, JOB_HEAD merged with
JOB_MERGE_WITH where that is set). Shards of every set can run at the same time.

One step after another; the first step that does not answer as it must ends the run:

1. `install-head`: the install at /work/src;
2. `checkout-base`: JOB_BASE, fetched by its SHA, at /work/tmp/checkouts/base;
3. `link-base`: where both commits' bun.lock are the same, the old checkout takes the packages
   installed at /work/src: the one store, node_modules/.bun, and every other node_modules directory
   copied as the links it holds, so each workspace package resolves to the old checkout's own copy;
   where they differ, `install-base` installs the old checkout itself;
4. `old-new-<set>`: `old-new.ts <base> /work/src <set> <I>/<N> /work/out/old-new/<set>-<I>-of-<N>.jsonl`,
   which must exit 0, no result differing. Exit 1, with its differences in that file, fails the run.

results.json's `old_new` is the step's `OLD_NEW` record. lib/job.py says what else the run writes and
how it exits.
"""

import filecmp
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent / 'lib'))
import job as jobs  # noqa: E402

TOOL = jobs.TOOLS / 'zz-compare'
# The node_modules directories of $2 (the installed checkout) go to $1 (the old checkout): the
# store as a link, every other directory copied with its links, which are relative and so resolve
# inside the old checkout. A directory whose package the old checkout lacks is left out.
LINK = r'''set -euo pipefail
old=$1 src=$2
mkdir "$old/node_modules"
ln -s "$src/node_modules/.bun" "$old/node_modules/.bun"
for entry in "$src"/node_modules/* "$src"/node_modules/.[!.]*; do
  [ -e "$entry" ] || [ -L "$entry" ] || continue
  [ "$(basename "$entry")" = .bun ] || cp -a "$entry" "$old/node_modules/"
done
cd "$src"
find packages -name node_modules -type d -prune -print | while read -r modules; do
  if [ -d "$old/$(dirname "$modules")" ]; then cp -a "$modules" "$old/$modules"; echo "linked $modules"; else echo "left out $modules"; fi
done
'''


def body(job):
    src = jobs.SRC
    name, shard = job.inputs['set'], job.inputs['shard']
    index, count = shard.split('/')
    results = jobs.OUT / 'old-new'
    results.mkdir(parents=True, exist_ok=True)
    job.run('install-head', ['bun', 'install', '--frozen-lockfile'], src)
    base = jobs.WORK / 'tmp/checkouts/base'
    job.checkout('checkout-base', job.inputs['base'], base)
    if filecmp.cmp(src / 'bun.lock', base / 'bun.lock', shallow=False):
        job.run('link-base', ['bash', '-c', LINK, '_', base, src], base)
    else:
        job.run('install-base', ['bun', 'install', '--frozen-lockfile'], base)
    step = 'old-new-' + name
    out = results / (name + '-' + index + '-of-' + count + '.jsonl')
    code = job.run(step, ['bun', TOOL / 'old-new.ts', base, src, name, shard, out], src, ok=None)
    records = [line[len('OLD_NEW '):] for line in (jobs.LOGS / (step + '.log')).read_text(errors='replace').splitlines()
               if line.startswith('OLD_NEW ')]
    summary = json.loads(records[-1]) if records else None
    job.state['old_new'] = summary
    job.persist()
    if code == 1 and summary is not None:
        raise jobs.Failure(step + ': ' + str(summary['differences']) + ' results differ, in ' + str(out.relative_to(jobs.OUT)))
    if code != 0 or summary is None or summary['differences'] != 0:
        raise jobs.Failure(step + ' exited ' + str(code) + (' with no OLD_NEW line' if summary is None else ''))
    job.state.setdefault('verdicts', {})['old_new'] = name + ', shard ' + shard + ': no result differs'


if __name__ == '__main__':
    jobs.main('old-new', body)
