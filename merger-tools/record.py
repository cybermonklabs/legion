#!/usr/bin/env python3
"""Builds, and with --record records, INFRA-7125's 15 package checks at a head from the build route's
runs on a scratch commit whose tree equals the head's.

Usage: record.py <head> <scratch> <runs-dir> [--record]
<runs-dir> holds labels/ctlA/ctlB/ctlM2 .runner.txt files from legion-remote-test.sh.
Templates are $TMPDIR/rec/tpl-<check>.json (the 8213681f records), used only for each check's
run line and labels."""
import glob, hashlib, json, os, re, subprocess, sys, tarfile

H, S, RUNS = sys.argv[1], sys.argv[2], sys.argv[3]
RECORD = '--record' in sys.argv
T = os.environ['TMPDIR']
WS = '/legion/workspaces/cybermonklabs/legion/infra-7125'
BUCKET = 'gs://theorem-build-io/out/legion'
SCRIPTS = f'{T}/recover/scripts'


def sh(*a, cwd=WS):
    return subprocess.run(list(a), cwd=cwd, capture_output=True, text=True)


tree_h = sh('git', 'rev-parse', H + '^{tree}').stdout.strip()
tree_s = sh('git', 'rev-parse', S + '^{tree}').stdout.strip()
if not tree_h or tree_h != tree_s:
    sys.exit(f'trees differ: {H} {tree_h} vs {S} {tree_s}')


def runner(name):
    text = open(f'{RUNS}/{name}.runner.txt', errors='replace').read()
    run = re.search(r'run (\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4})', text).group(1)
    job = re.search(r'job (builds/legion-rt-[a-z0-9]+)', text).group(1)
    ex = re.findall(r'^exit=(\d+)$', text, re.M)
    return run, job, (ex[-1] if ex else None)


def fetch(run):
    d = f'{T}/art/{run}'
    if not os.path.isdir(d + '/results'):
        os.makedirs(d, exist_ok=True)
        r = sh('timeout', '300', 'gcloud', 'storage', 'cp', '-q', f'{BUCKET}/{run}/artifacts.tar.gz', d + '/a.tgz')
        if r.returncode:
            sys.exit(f'{run}: {r.stderr[-300:]}')
        with tarfile.open(d + '/a.tgz') as tf:
            tf.extractall(d, filter='data')
    return d + '/results', hashlib.sha256(open(d + '/a.tgz', 'rb').read()).hexdigest()


def bep(path):
    out = {}
    for line in open(path, errors='replace'):
        try:
            e = json.loads(line)
        except ValueError:
            continue
        tr = e.get('id', {}).get('testResult')
        if tr:
            r = e.get('testResult', {})
            out[tr['label']] = (r.get('status'), r.get('executionInfo', {}).get('strategy'),
                                bool(r.get('cachedLocally')) or bool(r.get('executionInfo', {}).get('cachedRemotely')))
    return out


def rel(label):
    return label[2:].replace(':', '/')


def xml_counts(testlogs, label):
    f = f'{testlogs}/{rel(label)}/test.xml'
    if not os.path.exists(f):
        return None
    t = open(f, errors='replace').read()
    return t.count('<testcase'), len(re.findall(r'<failure', t)), len(re.findall(r'<skipped', t)), t


def clean(text):
    return re.sub(r'[\x0e\x0f\x16]', '', text)


def manifest():
    rows = {}
    for name in ('ctlA', 'ctlB', 'ctlM2'):
        text = open(f'{SCRIPTS}/{name}.sh', errors='replace').read()
        body = re.search(r"<<'MANIFEST'\n(.*?)\nMANIFEST\n", text, re.S).group(1)
        for line in body.splitlines():
            if line.strip():
                cid, check, labels, flt, patch = line.split('\t')
                rows[cid] = dict(check=check, labels=labels.split(), filter=flt, patch=patch, script=name)
    return rows


RL, JL, EL = runner('labels')
res_l, sha_l = fetch(RL)
cand = bep(res_l + '/bep.json')
lexit = open(res_l + '/exit.txt').read().strip()
ident = open(res_l + '/identity.txt').read().strip()
assert S in ident, ident
ctl_runs = {}
for name in ('ctlA', 'ctlB', 'ctlM2'):
    r, j, e = runner(name)
    d, sha = fetch(r)
    exits = {}
    for line in open(d + '/exits.txt'):
        p = line.split()
        if len(p) >= 3:
            exits[p[0]] = p[2]
    assert S in open(d + '/identity.txt').read()
    ctl_runs[name] = dict(run=r, job=j, exit=e, dir=d, sha=sha, exits=exits)
man = manifest()

head_line = (f'Recorded at {H}, whose tree {tree_h} is the tree of {S} '
             f'(git rev-parse of both trees). Every run below checked out {S}, so each identity line names it.')
cand_para = (f'Fresh execution at {S} through the authorized external build route (agent-infra legion/remote-test/'
             f'legion-remote-test.sh, --sh, class build-nosandbox, native). Candidate run {RL} (Job {JL}): one bazel test '
             f'--config=ci --nocache_test_results --build_metadata=COMMIT_SHA={S} --build_event_json_file of 26 labels '
             f'(the 25 v16 labels but the natslive one, and //:gazelle_test) printed "{lexit}"; its build event file and '
             f'every label\'s test.log and test.xml are in {BUCKET}/{RL}/artifacts.tar.gz (sha256 {sha_l}). Each label\'s '
             f'own result in the build event file, and its test.xml:')
ok_all = EL == '0' and lexit == 'bazel test exit 0'
results = {}
for tpl in sorted(glob.glob(f'{T}/rec/tpl-c-*.json')):
    cid = os.path.basename(tpl)[4:-5]
    t = json.load(open(tpl))
    if not t['run'].startswith('From the repository root on the authorized external build route: bazel test'):
        continue
    controls = [(k, v) for k, v in man.items() if v['check'] == cid]
    # A control may test a label the check's run does not name (a row added beside the check's own);
    # the candidate run must then show that label passing, and its test.xml holds the control's case.
    labels = list(dict.fromkeys(re.findall(r'//\S+', t['run']) + [lb for _, c in controls for lb in c['labels']]))
    ok = ok_all
    lines = []
    for lb in labels:
        st, strat, cached = cand.get(lb, (None, None, None))
        xc = xml_counts(res_l + '/testlogs', lb)
        ok &= st == 'PASSED' and not cached and xc is not None and xc[1] == 0
        lines.append(f'- {lb}: {st}, executed ({strat}, {"cached" if cached else "not cached"}), '
                     f'{xc[0] if xc else "?"} test cases in test.xml, {xc[1] if xc else "?"} failed, {xc[2] if xc else "?"} skipped')
    parts = [head_line, '', cand_para, '', '\n\n'.join(lines)]
    neg = []
    if cid == 'c-revocation-model':
        fm = clean(open(f'{res_l}/testlogs/{rel("//packages/envoy/internal/ciphertoken:formal_model_revocation")}/test.log', errors='replace').read())
        summary = [l.strip() for l in fm.splitlines() if re.match(r'\s*PASS revocation ', l)]
        witness = [l.strip() for l in fm.splitlines() if re.search(r'revocation_model_test\.go:12[46]:', l)]
        rv = clean(open(f'{res_l}/testlogs/{rel("//packages/envoy/internal/ciphertoken:ciphertoken_revocation_test")}/test.log', errors='replace').read())
        witness += [l.strip() for l in rv.splitlines() if re.search(r'revocation_model_test\.go:12[46]:', l)]
        ok &= len(summary) >= 3 and bool(witness)
        parts += ['', "The model runs (formal_model_revocation's formal-models summary): " + ' | '.join(summary), '',
                  'Negative control, in the same candidate run: TestAModelCountingFromTheAnswerBreaksTheBound runs the '
                  'countFromAnswer module (validity counted from answer arrival, the delayed in-flight answer kept across '
                  'the revocation), and the Go replay checks its witness: ' + ' | '.join(dict.fromkeys(witness))[:1500]]
        neg_text = ('Counted validity from answer arrival in the countFromAnswer Quint module, with the delayed in-flight answer '
                    'kept across the revocation: the bounded run produced a witness the Go replay reproduces against the mutant '
                    f'and the actual verifier refuses (TestAModelCountingFromTheAnswerBreaksTheBound, run {RL}).')
    else:
        broken = []
        cparts = []
        for name, c in controls:
            cr = ctl_runs[c['script']]
            code = cr['exits'].get(name)
            d = f"{cr['dir']}/{name}"
            failing = []
            printed = []
            for lb in c['labels']:
                lg = f'{d}/testlogs/{rel(lb)}/test.log'
                if os.path.exists(lg):
                    text = clean(open(lg, errors='replace').read())
                    failing += re.findall(r'^--- FAIL: (Test[A-Za-z0-9_]+) ', text, re.M)
                    tl = text.splitlines()
                    fails = [i for i, l in enumerate(tl) if l.startswith('--- FAIL:')]
                    near = []
                    for i, l in enumerate(tl):
                        if (re.match(r'\s+\S+_test\.go:\d+:', l) or re.match(r'\s+(Error|Messages):', l)) and any(0 < f - i <= 12 for f in fails):
                            if 'storetest:' not in l and '> POST' not in l:
                                near.append(l.strip())
                    printed += near[:3]
            failing = list(dict.fromkeys(failing))
            caught = code == '3' and bool(failing)
            ok &= caught
            broken += failing
            psha = open(f'{d}/patch.sha256').read().split()[0]
            short = ' '.join(lb.split(':')[-1] for lb in c['labels'])
            cparts.append(f"- {name} ({c['patch']}, sha256 {psha[:16]}…, stored in the run's artifacts as {name}/control.patch): "
                          f"run {cr['run']} (Job {cr['job']}), --test_filter='{c['filter']}' {' '.join(c['labels'])} on {S[:12]} "
                          f"with the patch alone exited {code}, {'tests failed (not a build failure)' if code == '3' else 'NOT A TEST FAILURE'}; "
                          f"failing: {', '.join(failing) or 'none'}; it printed: {' | '.join(printed)[:400]}")
            neg.append(f"{name}: {cid} control applied alone; {short} failed {', '.join(failing) or 'nothing'}.")
        cases = sorted(set(broken))
        txml = ''.join((xml_counts(res_l + '/testlogs', lb) or (0, 0, 0, ''))[3] for lb in labels)
        for case in cases:
            ok &= f'name="{case}"' in txml
        parts += ['', 'The specified cases that the negative controls below break each pass in this candidate run: ' + '; '.join(cases) + '.',
                  '', f'Negative controls, each on the candidate inputs: the patch applied alone to the checkout of {S[:12]}, the label rebuilt '
                  'and tested with bazel test --config=ci --nocache_test_results filtered to the case the control must fail, then the patch '
                  f'taken back out (artifacts at {BUCKET}/<run>/artifacts.tar.gz):', '', '\n\n'.join(cparts)]
        neg_text = ' '.join(neg)
    results[cid] = dict(ok=ok, run=t['run'], observed='\n'.join(parts).replace('\x00', '\\x00'), neg=neg_text)
    print(cid, 'OK' if ok else 'NOT OK', len(results[cid]['observed']), neg_text[:120])

json.dump(results, open(f'{T}/rec/package-results.json', 'w'))
if RECORD:
    for cid, r in results.items():
        if not r['ok']:
            print(cid, 'skipped: not ok')
            continue
        d = f'{T}/rec/{cid}'
        os.makedirs(d, exist_ok=True)
        for k in ('run', 'observed', 'neg'):
            open(f'{d}/{k}.txt', 'w').write(r[k])
        out = sh('dispatch', 'result', '--issue', 'INFRA-7125', '--check', cid, '--verdict', 'pass', '--commit', H,
                 '--surface', 'cli', '--run-file', f'{d}/run.txt', '--observed-file', f'{d}/observed.txt',
                 '--negative-control-file', f'{d}/neg.txt')
        msg = (out.stdout + out.stderr).strip()
        print(cid, out.returncode, msg.splitlines()[-1][:160] if msg else '')
