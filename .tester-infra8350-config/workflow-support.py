#!/usr/bin/env python3
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
from capture import Termination, atomic_json, execute, terminate

HERE = Path(__file__).resolve().parent
OLD = '52a719633be58224c744abe2fff02f1390024d0b'
HARNESS = '.tester-infra8350-config'
WORKFLOW = '.github/workflows/tester-infra8350-config.yaml'
FILES = ['run.sh', 'proof.py', 'bazel-wrapper.py', 'capture.py', 'workflow-support.py',
         'extraction-manifest.json', 'cipherwire-manifest.json', 'original-fault.diff', 'prior-observations.json', 'source-census.py', 'prior-runner-loss.txt']


def source_inputs():
    value = json.loads((HERE / 'source-inputs.json').read_text())
    for key in ('carry_sha', 'fault_sha'):
        if not re.fullmatch('[0-9a-f]{40}', value[key]):
            raise ValueError(key + ': full SHA required')
    if value['carry_sha'] == OLD:
        raise ValueError('refusing old H for replacement run')
    return value


def configure(args):
    value = {'carry_sha': args.carry_sha, 'fault_sha': args.fault_sha}
    if any(not re.fullmatch('[0-9a-f]{40}', sha) for sha in value.values()) or value['carry_sha'] == OLD:
        raise ValueError('repaired full SHA and its full fault SHA are required; refusing old H')
    output = Path(args.output).resolve()
    output.mkdir(parents=True, exist_ok=False)
    directory = output / HARNESS; directory.mkdir()
    for name in FILES:
        shutil.copy2(HERE / name, directory / name)
    atomic_json(directory / 'source-inputs.json', value)
    workflow = output / WORKFLOW; workflow.parent.mkdir(parents=True)
    shutil.copy2(HERE / 'tester-infra8350-config.yaml', workflow)
    print(json.dumps({'staged_directory': str(output), 'source_inputs': value, 'workflow': str(workflow)}))


def initialize():
    inputs = source_inputs()
    choices = [Path(os.environ['RUNNER_TEMP'])]
    if Path('/mnt').is_dir():
        choices.append(Path('/mnt'))
    base = max(choices, key=lambda path: shutil.disk_usage(path).free)
    root = base / ('infra8350-config-' + os.environ['GITHUB_RUN_ID'] + '-' + os.environ['GITHUB_RUN_ATTEMPT'])
    if base == Path('/mnt'):
        subprocess.run(['sudo', 'mkdir', str(root)], check=True)
        subprocess.run(['sudo', 'chown', str(os.getuid()) + ':' + str(os.getgid()), str(root)], check=True)
    else:
        root.mkdir()
    out = root / 'out'; out.mkdir()
    (root / 'work').mkdir()
    atomic_json(out / 'requested-sources.json', inputs)
    def git(label, *argv):
        rec = execute(out / 'workflow-provenance' / label, ['git', *argv], cwd=HERE, layer='workflow.provenance')
        if rec['exit']:
            raise RuntimeError(label + ': exit ' + str(rec['exit']))
        return Path(rec['stdout']).read_text().strip()
    actual = git('actual-head', 'rev-parse', 'HEAD')
    parents = git('actual-parents', 'show', '-s', '--format=%P', 'HEAD').split()
    if parents != [inputs['carry_sha']]:
        raise RuntimeError('scratch workflow commit must have repaired head as its only parent')
    changed = git('scratch-paths', 'diff', '--name-only', inputs['carry_sha'], actual).splitlines()
    if not changed or any(path != WORKFLOW and not path.startswith(HARNESS + '/') for path in changed):
        raise RuntimeError('scratch commit changes source outside harness/workflow: ' + repr(changed))
    if git('scratch-status', 'status', '--porcelain=v1'):
        raise RuntimeError('scratch checkout is not clean')
    run = {name: os.environ.get(name) for name in ['GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT', 'GITHUB_JOB', 'GITHUB_SHA', 'GITHUB_REF', 'RUNNER_OS', 'RUNNER_ARCH', 'RUNNER_NAME']}
    source_paths = ['tools/moves', 'tools/go.mod', 'tools/go.sum', 'packages/envoy/go.mod', 'packages/envoy/go.sum']
    source_objects = {path: {'carry': git('carry-input-' + str(index), 'rev-parse', inputs['carry_sha'] + ':' + path),
                             'workflow': git('workflow-input-' + str(index), 'rev-parse', actual + ':' + path)}
                      for index, path in enumerate(source_paths)}
    if any(value['carry'] != value['workflow'] for value in source_objects.values()):
        raise RuntimeError('workflow checkout differs from repaired carry source inputs')
    run.update(inputs, workflow_head=actual, workflow_tree=git('actual-tree', 'rev-parse', 'HEAD^{tree}'),
               carry_tree=git('carry-tree', 'rev-parse', inputs['carry_sha'] + '^{tree}'), changed_paths=changed,
               source_objects=source_objects,
               run_url='https://github.com/cybermonklabs/legion/actions/runs/' + os.environ['GITHUB_RUN_ID'])
    atomic_json(out / 'github-run.json', run)
    with open(os.environ['GITHUB_ENV'], 'a') as target:
        for key, value in {'PROOF_ROOT': str(root / 'work'), 'PROOF_OUT': str(out),
                           'CARRY_SHA': inputs['carry_sha'], 'FAULT_SHA': inputs['fault_sha']}.items():
            target.write(key + '=' + value + '\n')


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest='command', required=True)
    configure_parser = commands.add_parser('configure')
    configure_parser.add_argument('--carry-sha', required=True)
    configure_parser.add_argument('--fault-sha', required=True)
    configure_parser.add_argument('--output', required=True)
    commands.add_parser('initialize')
    args = parser.parse_args()
    if args.command == 'configure':
        configure(args)
    else:
        initialize()


if __name__ == '__main__':
    try:
        main()
    except Termination as error:
        terminate(error.signum)
    except (ValueError, OSError, RuntimeError) as error:
        print(str(error), file=sys.stderr)
        sys.exit(64)
