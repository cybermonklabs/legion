#!/usr/bin/env python3
"""Fetches a build-route run's artifacts and prints its exits and each case of the test.xml files
under results/<id>/testlogs. Usage: wiring_read.py <run>"""
import glob, hashlib, os, re, subprocess, sys, tarfile

RUN = sys.argv[1]
d = f"{os.environ['TMPDIR']}/art/{RUN}"
if not os.path.isdir(d + '/results'):
    os.makedirs(d, exist_ok=True)
    r = subprocess.run(['timeout', '200', 'gcloud', 'storage', 'cp', '-q',
                        f'gs://theorem-build-io/out/legion/{RUN}/artifacts.tar.gz', d + '/a.tgz'],
                       capture_output=True, text=True)
    if r.returncode:
        sys.exit(r.stderr[-300:])
    with tarfile.open(d + '/a.tgz') as tf:
        tf.extractall(d, filter='data')
print('sha256', hashlib.sha256(open(d + '/a.tgz', 'rb').read()).hexdigest())
res = d + '/results'
print(open(res + '/identity.txt').read().strip())
print('exits:', open(res + '/exits.txt').read().strip().replace('\n', '; '))
for xml in sorted(glob.glob(res + '/*/testlogs/**/test.xml', recursive=True)):
    text = open(xml, errors='replace').read()
    cases = re.findall(r'<testcase [^>]*name="([^"]+)"[^>]*?(/>|>(.*?)</testcase>)', text, re.S)
    rows = [(n, 'FAIL' if '<failure' in body else 'PASS') for n, _, body in cases
            if n.startswith(('TestABrokerToken', 'TestASocketCheck'))]
    if rows:
        print(os.path.relpath(xml, res))
        for n, s in rows:
            print(f'  {s} {n}')
    for m in re.findall(r'broker_token_test\.go:\d+: [^\n&]{0,200}', text)[:6]:
        print('   ', m)
