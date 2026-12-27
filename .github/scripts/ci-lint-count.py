#!/usr/bin/env python3
"""Say how much of the lint of every package ran, from that pass's build event file.

Usage: ci-lint-count.py <build event file> <exit of the pass>
Bazel reports a target as completed once the validations of everything it is built from ended, so the
count of targets is whole where the lint is. It names the number of validations itself only where its
server lived to write its metrics. Exits with the pass's own exit. Where that is 0 and a target is not
linted, or the file holds no target, exits 1: an exit alone does not show that anything was linted.
"""

import json
import sys

ENDINGS = {8: 'was interrupted', 37: "lost Bazel's server", 124: 'ran out of time', 137: 'was killed'}


def count(path):
    asked, ended, unclean, found, validations = set(), set(), set(), 0, None
    tests = {}
    try:
        with open(path, encoding='utf-8', errors='replace') as events:
            for line in events:
                try:
                    event = json.loads(line)
                except ValueError:
                    # A server that stopped cuts the last line.
                    continue
                kinds = event.get('id', {})
                if 'pattern' in kinds:
                    # What //... stands for, before any target is analyzed.
                    asked.update(c['targetConfigured'].get('label') for c in event.get('children', []) if 'targetConfigured' in c)
                elif 'targetCompleted' in kinds:
                    # A target that this platform cannot build has nothing to lint.
                    if 'completed' in event or event.get('aborted', {}).get('reason') == 'SKIPPED':
                        ended.add(kinds['targetCompleted'].get('label'))
                    if 'completed' in event and not event['completed'].get('success', False):
                        unclean.add(kinds['targetCompleted'].get('label'))
                elif 'actionCompleted' in kinds and event.get('action', {}).get('type') == 'ValidateNogo':
                    found += event['action'].get('exitCode', 0) != 0
                elif 'testSummary' in kinds:
                    tests[kinds['testSummary'].get('label')] = event.get('testSummary', {}).get('overallStatus')
                elif 'buildMetrics' in kinds:
                    actions = event.get('buildMetrics', {}).get('actionSummary', {}).get('actionData', [])
                    validations = sum(int(a.get('actionsExecuted', 0)) for a in actions if a.get('mnemonic') == 'ValidateNogo')
    except FileNotFoundError:
        pass
    return asked, ended & asked, unclean, found, validations, tests


def main():
    path, status = sys.argv[1], int(sys.argv[2])
    asked, ended, unclean, found, validations, tests = count(path)
    if not asked:
        print(f'::error::The lint of every package did not start: no target of it is known (exit {status}).')
        return status or 1
    ran = 'an unknown number of' if validations is None else f'{validations:,}'
    said = (f'{len(ended):,} of {len(asked):,} targets ended, {len(unclean):,} of them with a finding or a failure below; '
            f'{ran} validations ran, {found:,} of them with findings; '
            f'{sum(status == "PASSED" for status in tests.values()):,} of {len(tests):,} tests of findings passed')
    if len(ended) < len(asked):
        why = ENDINGS.get(status, 'left targets out')
        print(f'::error::The lint of every package is not complete, it {why}: {said} (exit {status}).')
        return status or 1
    print(f'{"::error::" if status else ""}The lint of every package is complete: {said} (exit {status}).')
    return status


if __name__ == '__main__':
    sys.exit(main())
