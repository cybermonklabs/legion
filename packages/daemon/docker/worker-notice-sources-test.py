#!/usr/bin/env python3
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile


def runfile(variable):
    return Path(os.environ['TEST_SRCDIR']) / os.environ[variable]


with tempfile.TemporaryDirectory(dir=os.environ['TEST_TMPDIR']) as directory:
    work = Path(directory)
    docker = Path('packages/daemon/docker')
    recipe = (docker / 'worker.Dockerfile').read_text()
    notices = recipe.split('\nFROM tools AS notices\n', 1)[1]
    stage = notices.split('\nRUN --network=none ', 1)[1].split('\nARG GCLOUD_VERSION\n', 1)[0]
    env = os.environ | dict(re.findall(r'^ARG ([A-Z0-9_]+)=([^\s]+)$', recipe, re.MULTILINE))

    inputs = work / 'inputs'
    with tarfile.open(runfile('WORKER_NOTICE_TAR')) as bundle:
        bundle.extractall(inputs, filter='data')
    shutil.copyfile('.omp-pin', work / 'omp-pin')
    for package in ('claude-code-acp', 'codegraph', 'codex-acp', 'language-servers'):
        destination = inputs / package
        destination.mkdir()
        shutil.copyfile(docker / package / 'package.json', destination / 'package.json')

    # Use the runtime the worker installs, not the Node binary on the test runner's PATH.
    store = (runfile('CODEGRAPH_CLI_MEMBERS').parent / 'store' / '.root').resolve(strict=True).parent
    node = store / 'node_modules/@colbymchenry/codegraph-linux-x64/node'
    (inputs / 'codegraph-node-version.built').write_bytes(subprocess.check_output([node, '--version']))
    stage = stage.replace('/in/', 'inputs/').replace('/omp-pin', 'omp-pin')
    stale = subprocess.run(
        ['sh', '-ec', stage],
        cwd=work,
        env=env | {'GO_VERSION': env['GO_VERSION'] + '-stale'},
        capture_output=True,
        text=True,
    )
    if stale.returncode != 1 or (inputs / 'tags.env').exists():
        raise SystemExit(f'The notice stage did not refuse a stale Go version before assembly: {stale}')

    subprocess.run(['sh', '-ec', stage], cwd=work, env=env, check=True)
    if 'MIT license' not in (inputs / 'agent-browser-react-devtools-LICENSE').read_text():
        raise SystemExit('The notice stage did not extract the React DevTools license')
    print('The worker notice stage assembled its inputs from the versioned Bazel sources.')
