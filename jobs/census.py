"""The census check, in a Job that jobs/launch.sh starts with --kind census: one shard of one of the
two key censuses of zz-compare/reader-steps.ts, which the comparison check ran itself until set 1
alone outlasted that check's deadline. The shards of both sets and the comparison check can run at
the same time.

At the checkout under test (/work/src, JOB_HEAD merged with JOB_MERGE_WITH where that is set), one
step after another; the first step that does not answer as it must ends the run:

1. the install and Dispatch's contracts;
2. `reader-steps-set<JOB_SET>`: the real and copied-key census of set JOB_SET (1: every caret of
   the frozen probe set; 2: the carets of the words of every list item line of the audit, generated
   and reviewer texts) over slice I of N of the set's texts, JOB_SHARD I/N (`--slice I/N`; README.md
   says which texts a slice holds). At 1/1 the slice is the whole set, which must exit 0 (PASS); a
   slice of N > 1 must exit 3 (PARTIAL: no unlisted result, error, press over a bound, shadow
   mismatch or coverage gap among its texts, and the rest of the set left out).

The census writes /work/out/census/reader-steps-set<JOB_SET>-<I>-of-<N>.json. Its log line
`READER_STEPS` holds the set, the slice, the set's and the slice's text and Enter counts and their
id sums, from which README.md's check shows that N shards hold the whole set once. lib/job.py says
what else the run writes and how it exits.
"""

import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent / 'lib'))
import job as jobs  # noqa: E402

TOOL = jobs.TOOLS / 'zz-compare'


def body(job):
    src = jobs.SRC
    census, shard = job.inputs['set'], job.inputs['shard']
    index, count = shard.split('/')
    results = jobs.OUT / 'census'
    results.mkdir(parents=True, exist_ok=True)
    job.run('install-head', ['bun', 'install', '--frozen-lockfile'], src)
    job.run('contracts', ['bun', 'run', 'build:contracts'], src / 'packages/dispatch')
    out = results / ('reader-steps-set' + census + '-' + index + '-of-' + count + '.json')
    job.run('reader-steps-set' + census, ['bun', TOOL / 'reader-steps.ts', src, out, '--set', census, '--slice', shard],
            src / 'packages/proof-editor', ok=(0,) if count == '1' else (3,))
    job.state.setdefault('verdicts', {})['census'] = 'set ' + census + ', slice ' + shard + ': clean'


if __name__ == '__main__':
    jobs.main('census', body)
