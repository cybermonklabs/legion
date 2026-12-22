#!/usr/bin/env python3
"""Builds, and with --record records, c-runtime-tokens, c-runtime-airlock and c-tenfold-validity of
INFRA-7125 at a head from the build route's one-shot runs on a scratch commit whose tree equals
the head's. Usage: runtime.py <head> <scratch> <runs-dir> [--record]  (ONLY=<check> limits it)"""
import hashlib, json, os, re, subprocess, sys, tarfile

H, S, RUNS = sys.argv[1], sys.argv[2], sys.argv[3]
RECORD = '--record' in sys.argv
T = os.environ['TMPDIR']
WS = '/legion/workspaces/cybermonklabs/legion/infra-7125'
BUCKET = 'gs://theorem-build-io/out/legion'
BASELINE = '5106334ce2ec4e9d770f17423d9f5e7df163e91b'
GROUPS = {
    'tokens': ('c-runtime-tokens', {
        'receipt-validity': 'a candidate variant counting validity from receipt',
        'json-jws': 'the shared JWS routine accepting JSON serialization',
        'edge-gate-verify': "the edge device route's gate checking the signature",
        'edge-trust-hint': 'the edge trusting the login hint',
        'bucket-moves-back': 'an introspection bucket whose stamps move back'}),
    'airlock': ('c-runtime-airlock', {
        'baseline': 'the baseline binary',
        'header-shim': 'a removal header inserted without deleting the entry',
        'watch-16s': 'watch interval 16 s, phased the same way'}),
    'tenfold': ('c-tenfold-validity', {
        'receipt-validity': "validity counted from the answer's arrival",
        'shared-bucket': 'the shared 50-per-second account bucket restored',
        'undercounted-peak': 'the live peak undercounted',
        'short-steady': 'steady interval cut to 56 s',
        'introspect-503': '503 for unaffected introspections after warm-up, offered demand unchanged',
        'introspect-timeout': 'introspections time out after warm-up, offered demand unchanged'}),
}


def sh(*a):
    return subprocess.run(list(a), cwd=WS, capture_output=True, text=True)


tree_h = sh('git', 'rev-parse', H + '^{tree}').stdout.strip()
tree_s = sh('git', 'rev-parse', S + '^{tree}').stdout.strip()
CARRY = os.environ.get('CARRY_NOTE', '')
if not tree_h or (tree_h != tree_s and not CARRY):
    sys.exit(f'trees differ: {H} {tree_h} vs {S} {tree_s}')


def rows(path):
    return [l.rstrip('\n') for l in open(path, errors='replace') if l.startswith(('PASS ', 'FAIL '))]


out = {}
for group, (cid, controls) in GROUPS.items():
    if os.environ.get('ONLY') and cid != os.environ['ONLY']:
        continue
    runner = open(f'{RUNS}/{group}.runner.txt', errors='replace').read()
    if not re.search(r'^exit=\d+$', runner, re.M):
        print(cid, 'NOT ENDED')
        continue
    run = re.search(r'run (\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4})', runner).group(1)
    job = re.search(r'job (builds/legion-rt-[a-z0-9]+)', runner).group(1)
    rexit = re.findall(r'^exit=(\d+)$', runner, re.M)[-1]
    d = f'{T}/art/{run}'
    if not os.path.isdir(d + '/results'):
        os.makedirs(d, exist_ok=True)
        r = sh('timeout', '300', 'gcloud', 'storage', 'cp', '-q', f'{BUCKET}/{run}/artifacts.tar.gz', d + '/a.tgz')
        if r.returncode:
            sys.exit(f'{group}: {r.stderr[-300:]}')
        with tarfile.open(d + '/a.tgz') as tf:
            tf.extractall(d, filter='data')
    sha = hashlib.sha256(open(d + '/a.tgz', 'rb').read()).hexdigest()
    res = d + '/results'
    exits = dict(l.split()[:2] for l in open(res + '/exits.txt') if len(l.split()) >= 2)
    none = rows(f'{res}/{group}-none.log')
    ok = rexit == '0' and exits.get(f'{group}:none') == '0' and bool(none) and all(r.startswith('PASS ') for r in none)
    ok &= any(S in r for r in none if '.identity' in r)
    built = (f'built the candidate cipherd from that checkout (-X main.buildCommit={S}) and the baseline cipherd from {BASELINE}'
             if group != 'tenfold' else
             f'built cipherd and the revocation probe from that checkout (-X main.buildCommit={S}), started two candidate brokers on one test Postgres')
    head_line = (f'Recorded at {H}, whose tree {tree_h} is the tree of {S} (git rev-parse of both trees). The run below checked out '
                 f'{S}, so its identity row names it.' if tree_h == tree_s else
                 f'Recorded at {H}, carried from the fresh execution at {S} below, which checked out {S}, so its identity row names it. {CARRY}')
    parts = [head_line, '',
             f'Fresh execution at {S} on the authorized external build route (agent-infra legion/remote-test/legion-remote-test.sh '
             f'--sh --one-shot, class build-nosandbox, native, 16 CPU 32Gi, Job {job}, run {run}). The pod {built}, and ran '
             f'bash scripts/revocation-check.sh {group} with no control, then with each control. Logs and jsonl: '
             f'{BUCKET}/{run}/artifacts.tar.gz (sha256 {sha}).', '',
             f'Candidate (control none), exit {exits.get(group + ":none")}, each row as printed (long rows cut at 600 characters; '
             f'the whole rows are in {group}-none.log):']
    parts += [f'- {r[:600]}' for r in none]
    if group == 'tokens':
        prod = {k: exits.get(f'production-proof:{k}') for k in ('none', 'baseline')}
        ok &= prod['none'] == '0' and prod['baseline'] == '1'
        parts += ['', f"The production proof's local rehearsal in the same run: production-proof:none exited {prod['none']}, "
                      f"production-proof:baseline exited {prod['baseline']} (its own control)."]
    parts += ['', "Negative controls on the same candidate inputs, each failing with the probe's exit 1:"]
    neg = []
    if group == 'tokens':
        cross = [r for r in none if 'candidate-holder-baseline-broker' in r]
        parts.append('- baseline broker with the strict candidate holder: in the candidate run itself, ' + (cross[0][:500] if cross else 'NO ROW'))
        ok &= bool(cross)
        neg.append('Started the baseline broker with the strict candidate holder: its answer with no valid_for was broker_unreachable, never admitted.')
    for name, what in controls.items():
        e = exits.get(f'{group}:{name}')
        log = f'{res}/{group}-{name}.log'
        failed = [r for r in rows(log) if r.startswith('FAIL ')] if os.path.exists(log) else []
        ok &= e == '1' and bool(failed)
        names = [r.split()[1].rstrip(':') for r in failed]
        parts.append(f'- {name} ({what}): exit {e}; failed rows: {", ".join(names)}. ' + ' | '.join(r[:400] for r in failed[:2]))
        neg.append(f'{name} ({what}) failed {", ".join(n for n in names if not n.endswith(".verdict")) or "the verdict"}.')
    tpl = json.load(open(f'{T}/rec/tpl-{cid}.json'))
    out[cid] = dict(ok=ok, observed='\n'.join(parts).replace('\x00', '\\x00'), neg=' '.join(neg) + f' (run {run}).', run=tpl['run'])
    print(cid, 'OK' if ok else 'NOT OK', run, len(out[cid]['observed']), out[cid]['neg'][:160])

if RECORD:
    for cid, r in out.items():
        if not r['ok']:
            print(cid, 'skipped: not ok')
            continue
        d = f'{T}/rec/{cid}'
        os.makedirs(d, exist_ok=True)
        for k in ('run', 'observed', 'neg'):
            open(f'{d}/{k}.txt', 'w').write(r[k])
        res = sh('dispatch', 'result', '--issue', 'INFRA-7125', '--check', cid, '--verdict', 'pass', '--commit', H, '--surface', 'cli',
                 '--run-file', f'{d}/run.txt', '--observed-file', f'{d}/observed.txt', '--negative-control-file', f'{d}/neg.txt')
        msg = (res.stdout + res.stderr).strip()
        print(cid, res.returncode, msg.splitlines()[-1][:160] if msg else '')
