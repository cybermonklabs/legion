#!/usr/bin/env python3
"""run.py REF TAG BASE [OLD=NEW ...]: runs job.sh in a builds Job at REF (pushed), writing casecap-TAG.log and
casecap-TAG.runner in the current directory. The log holds the move report, the patch (gzip, base64,
between PATCH-BEGIN and PATCH-END), the inventory errors at REF with the patch applied, and those of BASE alone."""
import base64, os, pathlib, shlex, subprocess, sys
D = pathlib.Path(__file__).resolve().parent
OUT = pathlib.Path.cwd()
ref, tag, base, *renames = sys.argv[1:]
cmd = 'mkdir -p /work/tmp'
for name in ('casecap_move.py', 'job.sh'):
    cmd += ' && printf %s ' + shlex.quote(base64.b64encode((D / name).read_bytes()).decode()) + ' | base64 -d > /work/tmp/' + name
cmd += ' && bash /work/tmp/job.sh ' + ' '.join(shlex.quote(a) for a in [base, *renames])
args = [os.environ['LEGION_REMOTE_TEST'], '--ref', ref, '--class', 'build-nosandbox-c4d', '--cpus', '8', '--mem', '24Gi',
        '--deadline', '5400', '--title', f'infra7377-casecap-{tag}', '--out', str(OUT / f'casecap-{tag}.log'), '--sh', cmd]
with (OUT / f'casecap-{tag}.runner').open('w') as f:
    p = subprocess.run(args, stdout=f, stderr=subprocess.STDOUT)
    f.write(f'\nRUNNER-EXIT={p.returncode}\n')
print('runner exit', p.returncode)
sys.exit(p.returncode)
