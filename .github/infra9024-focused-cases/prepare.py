#!/usr/bin/env python3
import argparse
import json
from pathlib import Path
import re
import subprocess
import sys

sys.dont_write_bytecode = True
import focused as f


def git(repo, *argv):
    return subprocess.run(['git', '-C', str(repo), *argv], check=True, text=True, stdout=subprocess.PIPE).stdout


def main():
    parser = argparse.ArgumentParser(description='Bind an integrated clean source and an exact required-case file without running product code.')
    parser.add_argument('--repo', type=Path, required=True)
    parser.add_argument('--source-sha', required=True)
    parser.add_argument('--required-cases', type=Path, required=True)
    parser.add_argument('--branch', required=True)
    parser.add_argument('--controls-inventory', type=Path)
    parser.add_argument('--control')
    args = parser.parse_args()
    f.require(re.fullmatch('[a-f0-9]{40}', args.source_sha) and args.source_sha != f.BASELINE, 'supply the integrated changed source as a full SHA')
    f.require(re.fullmatch(r'refs/heads/scratch/[A-Za-z0-9._/-]+', args.branch), 'supply the authorized scratch branch ref')
    f.require(git(args.repo, 'rev-parse', 'HEAD').strip() == args.source_sha, 'source checkout differs from the supplied SHA')
    f.require(not git(args.repo, 'status', '--porcelain=v1', '--untracked-files=all'), 'source checkout must be clean')
    git(args.repo, 'merge-base', '--is-ancestor', f.BASELINE, args.source_sha)
    changed = git(args.repo, 'diff', '--name-only', f.BASELINE, args.source_sha, '--').splitlines()
    f.require(any(path.startswith('packages/envoy/internal/catchup/') and path.endswith('.go') for path in changed), 'source manifest has no catchup observation repair')
    dependencies = ['MODULE.bazel', 'MODULE.bazel.lock', 'go.work', 'go.work.sum', 'packages/envoy/go.mod', 'packages/envoy/go.sum', 'patches']
    f.require(not git(args.repo, 'diff', '--name-only', f.BASELINE, args.source_sha, '--', *dependencies), 'dependency changes are outside this focused execution authorization')
    names = f.required_cases(args.required_cases.read_text().splitlines(), f.complete_targets(dict(branch=args.branch)))
    control_rows = []
    if args.controls_inventory is not None:
        rows = f.load(args.controls_inventory)
        f.require(rows and len({row['name'] for row in rows}) == len(rows), 'control manifest is empty or repeated')
        for row in rows:
            f.required_cases([row['case']])
            f.require(re.fullmatch('[a-z0-9-]+', row['name']) and row['expected'] in ('PASS', 'FAIL'), 'control name or expected outcome differs')
            patch = Path(row['patch'])
            f.require(patch.resolve().parent == args.controls_inventory.resolve().parent
                      and patch.name == row['name'] + '.patch', 'control patch path differs')
            text = patch.read_text()
            paths = re.findall(r'^\+\+\+ b/(\S+)$', text, re.M)
            f.require(paths and set(paths) <= {'packages/envoy/internal/catchup/collect_live_test.go',
                      'packages/envoy/internal/catchup/contexts_live_test.go'}, 'control patch changes an unauthorized source')
            target = f.HOME / 'source-controls' / patch.name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(patch.read_bytes())
            control_rows.append(dict(name=row['name'], case=row['case'], expected=row['expected'],
                                    diagnostic=row['diagnostic'], patch='source-controls/' + patch.name,
                                    patch_sha256=f.sha(target), source_paths=paths, status='NOT RUN'))
        f.save(f.HOME / 'source-controls/inventory.json', control_rows)
    selected = next((row for row in control_rows if row['name'] == args.control), None)
    f.require(args.control is None or selected is not None, 'selected control is absent from the supplied manifest')
    f.require(selected is None or names == [selected['case']], 'a control binding must run only its declared intended case')
    destination = f.HOME / 'required-cases.txt'
    destination.write_text(''.join(name + '\n' for name in names))
    prefixes = ['.bazelrc', '.bazelversion', '.github/actions/setup-bazel', '.github/scripts/ci-build-and-test.sh',
                '.github/scripts/ci-failed-targets.py', '.github/scripts/ci-oom-kills.sh', '.github/ci-tools.yaml',
                'MODULE.bazel', 'MODULE.bazel.lock', 'go.work', 'go.work.sum', 'bazel/go', 'bazel/tools', 'bazel/images',
                'packages/envoy/go.mod', 'packages/envoy/go.sum', 'packages/envoy/internal/catchup', 'packages/envoy/internal/testnats']
    inputs = git(args.repo, 'ls-tree', '-r', '--name-only', args.source_sha, '--', *prefixes).splitlines()
    f.require(inputs, 'source input manifest is empty')
    root = f.HOME.parent.parent
    files = [path for directory in (f.HOME, f.SHARED) for path in directory.rglob('*') if path.is_file()
             and path.name not in ('binding.json', 'required-cases.txt') and '__pycache__' not in path.parts]
    files.append(root / f.WORKFLOW)
    f.save(f.HOME / 'binding.json', dict(schema=1, source_sha=args.source_sha,
           source_tree=git(args.repo, 'rev-parse', args.source_sha + '^{tree}').strip(), baseline_sha=f.BASELINE,
           branch=args.branch, required_cases=names, required_cases_sha256=f.sha(destination),
           source_inputs={path: f.sha(args.repo / path) for path in inputs}, changed_paths=changed,
           orchestration_files={str(path.relative_to(root)): f.sha(path) for path in files},
           limits=f.LIMITS, source_controls=control_rows, control=selected, execution_claim=False))
    print(json.dumps(dict(bound_source=args.source_sha, required_cases=len(names), binding=str(f.HOME / 'binding.json'), execution_claim=False), sort_keys=True))


if __name__ == '__main__':
    main()
