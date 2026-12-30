from pathlib import Path
import json
import os
import subprocess
import sys

W = Path('/legion/workspaces/cybermonklabs/legion/infra-8612')
T = Path('/legion/scratch/tmp/tester/later')
D = T / 'd-controls'
if len(sys.argv) != 4:
    raise SystemExit("Usage: d-launch-controls.py FINAL_D_SHA QUALIFIED_DRIVER_SHA PLAIN_WORKFLOW_YAML")
PRODUCT, DRIVER, TEMPLATE = sys.argv[1:]
BASE = 'a42a01bc43a6fd2a63a8c226335e6c8e3605a841'
BRANCH = f'scratch/INFRA-8612-tester-d-controls-{PRODUCT[:8]}-{DRIVER[:8]}'
TRAILERS = '\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'
env = dict(os.environ, GIT_INDEX_FILE=str(D / 'launch.index'))

def git(*args, data=None):
    result = subprocess.run(['git', '-C', str(W), *args], input=data, text=True,
                            capture_output=True, check=True, env=env)
    return result.stdout.strip()

controls = [row for row in json.loads((D / 'combinations.json').read_text()) if 'excluded' not in row]
assert git('diff', '--name-only', PRODUCT, DRIVER, '--', 'packages') == '', "Driver changes product packages"
assert len(controls) == 29 and all(row['applicable'] for row in controls)
manifest = []
try:
    for row in controls:
        git('read-tree', DRIVER)
        for patch in row['combination'].split('+'):
            file = D / 'patches' / f'{patch}.patch'
            git('apply', '--cached', '--check', str(file))
            git('apply', '--cached', str(file))
        commit = git('commit-tree', git('write-tree'), '-p', DRIVER, '-m',
                     f'scratch: remove {row["combination"]} property for Codex control {row["row"]}' + TRAILERS)
        manifest.append({**row, 'commit': commit,
                         'branch': f'scratch/INFRA-8612-tester-d-control-{PRODUCT[:8]}-{DRIVER[:8]}-{row["row"]:02d}'})
    template = Path(TEMPLATE).read_text()
    old_branch = next(line.strip()[2:].strip("'\"") for line in template.splitlines()
                      if line.strip().startswith('- ') and 'scratch/INFRA-8612-tester-' in line)
    template = template.replace(old_branch, BRANCH)
    begin = template.index('        include:\n')
    end = template.index('    env:\n      BASE:', begin)
    lines = ['        include:\n']
    for row in manifest:
        base = BASE if row['base'] == '1' else ''
        extra = 'HOST_RECORDS_CODE_MODE=1' if row['row'] in (5, 6, 20) else ''
        lines.append("          - { name: '%s', ref: '%s', host: codex, base: '%s', version: '', extra: '%s', cases: '%s/%s', bridge: '' }\n" %
                     (row['label'], row['commit'], base, extra, row['case'], row['scenario']))
    template = template[:begin] + ''.join(lines) + template[end:]
    template = template.replace('9778186e29da117dd4eb7c1a499d43fdbf0ed48c', DRIVER)
    (D / 'workflow.yaml').write_text(template)
    git('read-tree', DRIVER)
    blob = git('hash-object', '-w', str(D / 'workflow.yaml'))
    git('update-index', '--add', '--cacheinfo', f'100644,{blob},.github/workflows/tester-schedules.yaml')
    workflow = git('commit-tree', git('write-tree'), '-p', DRIVER, '-m',
                   'scratch: drive 29 candidate-matched Codex negative controls' + TRAILERS)
    (D / 'launch.json').write_text(json.dumps({'product': PRODUCT,
                                              'driver': DRIVER, 'workflow': workflow,
                                              'branch': BRANCH, 'controls': manifest}, indent=2) + '\n')
    refs = [f'{row["commit"]}:refs/heads/{row["branch"]}' for row in manifest]
    refs.append(f'{workflow}:refs/heads/{BRANCH}')
    print('Prepared', len(manifest), 'real-host controls; workflow', workflow, flush=True)
    subprocess.run(['git', '-C', str(W), 'push', 'origin', *refs], check=True)
finally:
    Path(env['GIT_INDEX_FILE']).unlink(missing_ok=True)
    Path(env['GIT_INDEX_FILE'] + '.lock').unlink(missing_ok=True)
