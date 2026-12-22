#!/usr/bin/env python3
"""Finds natscallout_natslive_test in a ci.yaml run's test-arm64 artifacts and prints its result.
Usage: natslive.py <run-id>"""
import glob, io, json, os, re, subprocess, sys, zipfile

RUN = sys.argv[1]
LABEL = '//packages/envoy/internal/cipher/natscallout:natscallout_natslive_test'
D = f"{os.environ['TMPDIR']}/natslive-{RUN}"
os.makedirs(D, exist_ok=True)


def gh(path):
    return subprocess.run(['gh', 'api', path], capture_output=True).stdout


arts = json.loads(gh(f'repos/cybermonklabs/legion/actions/runs/{RUN}/artifacts?per_page=100'))['artifacts']
jobs = json.loads(gh(f'repos/cybermonklabs/legion/actions/runs/{RUN}/jobs?per_page=100'))['jobs']
run = json.loads(gh(f'repos/cybermonklabs/legion/actions/runs/{RUN}'))
sel = next(a for a in arts if a['name'] == 'ci-targets')
with zipfile.ZipFile(io.BytesIO(gh(f"repos/cybermonklabs/legion/actions/artifacts/{sel['id']}/zip"))) as z:
    head = json.loads(z.read('selection.json'))['head_sha']
print(f"run {RUN} attempt {run['run_attempt']} event {run['event']} run head_sha {run['head_sha']} selection head_sha {head}")
for a in sorted(arts, key=lambda a: a['name']):
    m = re.fullmatch(r'bazel-bep-test-arm64-(\d+)', a['name'])
    if not m:
        continue
    n = m.group(1)
    dest = f'{D}/{n}'
    if not os.path.isdir(dest):
        with zipfile.ZipFile(io.BytesIO(gh(f"repos/cybermonklabs/legion/actions/artifacts/{a['id']}/zip"))) as z:
            z.extractall(dest)
    found = None
    for f in glob.glob(f'{dest}/ordinary/bep.json'):
        for line in open(f, errors='replace'):
            if 'natscallout_natslive_test"' not in line:
                continue
            e = json.loads(line)
            if e.get('id', {}).get('testResult', {}).get('label') == LABEL:
                found = e['testResult']
    if not found:
        continue
    job = next((j for j in jobs if j['name'] == f'test-arm64 ({n})'), {})
    print(f"leg test-arm64 ({n}) job {job.get('id')} {job.get('html_url')} artifact {a['name']} id {a['id']}")
    print('status', found.get('status'), 'strategy', found.get('executionInfo', {}).get('strategy'),
          'cachedLocally', found.get('cachedLocally'), 'remote cache hit', found.get('executionInfo', {}).get('cachedRemotely'))
    base = f'{dest}/ordinary/testlogs/packages/envoy/internal/cipher/natscallout/natscallout_natslive_test'
    for x in glob.glob(base + '/test.xml'):
        t = open(x, errors='replace').read()
        print('test.xml testcases', t.count('<testcase'), 'failures', len(re.findall(r'<failure', t)), 'skipped', len(re.findall(r'<skipped', t)))
    for lg in glob.glob(base + '/test.log'):
        for l in open(lg, errors='replace'):
            l = re.sub(r'[\x0e\x0f\x16]', '', l)
            if re.match(r'\s*--- (PASS|FAIL|SKIP)', l) or re.search(r'_test\.go:\d+:', l) or re.match(r'\s+(expected|actual|Messages)', l):
                print('  ', l.rstrip()[:300])
