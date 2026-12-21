#!/usr/bin/env python3
"""Prints the result of given labels in a ci.yaml run's test-arm64 artifacts. Usage: legs.py <run> <label>..."""
import glob, io, json, os, re, subprocess, sys, zipfile
RUN, LABELS = sys.argv[1], sys.argv[2:]
D = f"{os.environ['TMPDIR']}/legs-{RUN}"
os.makedirs(D, exist_ok=True)
gh = lambda p: subprocess.run(['gh', 'api', p], capture_output=True).stdout
arts = json.loads(gh(f'repos/cybermonklabs/legion/actions/runs/{RUN}/artifacts?per_page=100'))['artifacts']
jobs = json.loads(gh(f'repos/cybermonklabs/legion/actions/runs/{RUN}/jobs?per_page=100'))['jobs']
for a in sorted(arts, key=lambda a: a['name']):
    m = re.fullmatch(r'bazel-bep-test-arm64-(\d+)', a['name'])
    if not m:
        continue
    n, dest = m.group(1), f'{D}/{m.group(1)}'
    if not os.path.isdir(dest):
        with zipfile.ZipFile(io.BytesIO(gh(f"repos/cybermonklabs/legion/actions/artifacts/{a['id']}/zip"))) as z:
            z.extractall(dest)
    for f in glob.glob(f'{dest}/ordinary/bep.json'):
        for line in open(f, errors='replace'):
            if '"testResult"' not in line:
                continue
            e = json.loads(line)
            lb = e.get('id', {}).get('testResult', {}).get('label')
            if lb in LABELS:
                r = e['testResult']; job = next((j for j in jobs if j['name'] == f'test-arm64 ({n})'), {})
                print(f"{lb}: {r.get('status')} on test-arm64 ({n}) job {job.get('id')} artifact {a['name']} id {a['id']}")
                rel = lb[2:].replace(':', '/')
                for lg in glob.glob(f'{dest}/ordinary/testlogs/{rel}/test.log'):
                    for l in open(lg, errors='replace'):
                        l = re.sub(r'[\x0e\x0f\x16]', '', l)
                        if 'TestAnOpenSocketClosesWhenItsTokenExpires' in l or re.match(r'--- FAIL', l) or 'relay_socket_live_test.go:6' in l or 'TestClusteredNatsHubWebsocket' in l and l.startswith('---'):
                            print('   ', l.rstrip()[:240])
