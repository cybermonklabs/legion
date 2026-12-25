#!/usr/bin/env python3
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile


def runfile(variable):
    return Path(os.environ['TEST_SRCDIR']) / os.environ[variable]


def collect_notices(work):
    docker = Path('packages/daemon/docker')
    recipe = (docker / 'worker.Dockerfile').read_text()
    stage, = re.findall(
        r'^RUN --network=none --mount=type=bind,from=worker-notice-sources[^\n]*\\\n(.*?)(?=\n\S)',
        recipe,
        re.MULTILINE | re.DOTALL,
    )
    env = os.environ | dict(re.findall(r'^ARG ([A-Z0-9_]+)=([^\s]+)$', recipe, re.MULTILINE))
    shutil.copyfile('.omp-pin', work / 'omp-pin')
    for package in ('codegraph', 'language-servers'):
        destination = work / 'inputs' / package
        destination.mkdir(parents=True)
        shutil.copyfile(docker / package / 'package.json', destination / 'package.json')

    # The worker reads the version of Node in the locked platform package, not the host's Node.
    store = (runfile('CODEGRAPH_CLI_MEMBERS').parent / 'store' / '.root').resolve(strict=True).parent
    node = store / 'node_modules/@colbymchenry/codegraph-linux-x64/node'
    (work / 'inputs/codegraph-node-version').write_bytes(subprocess.check_output([node, '--version']))
    with tarfile.open(runfile('WORKER_NOTICE_TAR')) as bundle:
        bundle.extractall(work / 'sources', filter='data')

    # Keep the stage's file check, and record which bundled files it actually checked.
    trace = '''test() {
        if [ "$#" = 2 ] && [ "$1" = -s ]; then
            case "$2" in sources/*) printf '%s\\n' "${2#sources/}" >> checked;; esac
        fi
        builtin test "$@"
    }
'''
    stage = stage.replace('/in/', 'inputs/').replace('/sources/', 'sources/').replace('/omp-pin', 'omp-pin')
    subprocess.run(['bash', '--posix', '-ec', trace + stage], cwd=work, env=env, check=True)
    return set((work / 'checked').read_text().splitlines())


with tempfile.TemporaryDirectory(dir=os.environ['TEST_TMPDIR']) as directory:
    used = collect_notices(Path(directory))
    locks = json.loads(Path('bazel/images/worker-notice-sources.json').read_text())
    expected = {path.replace('/', '+') for path in locks}
    if not used or used != expected:
        raise SystemExit(f'Worker notice inputs differ from the manifest: extra={sorted(expected - used)}, missing={sorted(used - expected)}')
    print(f'The worker notice collector uses all {len(used)} pinned inputs.')
