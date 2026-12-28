#!/usr/bin/env python3
"""Say how much of the lint of every package ran, from the build event files of its two commands.

Usage: ci-lint-count.py <events of the validations> <exit> <events of the tests of findings> <exit>
Bazel reports a target as completed once the validations of everything it is built from ended, so the
count of targets is whole where the lint is, unless an action other than a validation failed: what is
built from that one's outputs was not linted, and Bazel reports it as completed all the same. It names the number of validations itself only where its
server lived to write its metrics. Exits with the first exit that is not 0. Where both are 0 and a
target is not linted, or no target or no test is known, exits 1: an exit alone does not show that
anything was linted.
"""

import json
import sys

ENDINGS = {8: 'was interrupted', 37: "lost Bazel's server", 124: 'ran out of time', 137: 'was killed'}


def events_of(path):
    try:
        with open(path, encoding='utf-8', errors='replace') as lines:
            for line in lines:
                try:
                    event = json.loads(line)
                except ValueError:
                    # A server that stopped cuts the last line.
                    continue
                yield event.get('id', {}), event
    except FileNotFoundError:
        return


def count(path):
    asked, ended, unclean, found, broken, validations = set(), set(), set(), 0, 0, None
    for kinds, event in events_of(path):
        if 'pattern' in kinds:
            # The targets that Bazel was asked to lint, before any is analyzed.
            asked.update(c['targetConfigured'].get('label') for c in event.get('children', []) if 'targetConfigured' in c)
        elif 'targetCompleted' in kinds:
            label = kinds['targetCompleted'].get('label')
            # A target that this platform cannot build has nothing to lint.
            if 'completed' in event or event.get('aborted', {}).get('reason') == 'SKIPPED':
                ended.add(label)
            if 'completed' in event and not event['completed'].get('success', False):
                unclean.add(label)
        elif 'actionCompleted' in kinds and not event.get('action', {}).get('success', False):
            if event.get('action', {}).get('type') == 'ValidateNogo':
                found += 1
            else:
                broken += 1
        elif 'buildMetrics' in kinds:
            actions = event.get('buildMetrics', {}).get('actionSummary', {}).get('actionData', [])
            validations = sum(int(a.get('actionsExecuted', 0)) for a in actions if a.get('mnemonic') == 'ValidateNogo')
    return asked, ended & asked, unclean, found, broken, validations


def main():
    lint, tests = int(sys.argv[2]), int(sys.argv[4])
    asked, ended, unclean, found, broken, validations = count(sys.argv[1])
    judged = {kinds['testSummary'].get('label'): event.get('testSummary', {}).get('overallStatus')
              for kinds, event in events_of(sys.argv[3]) if 'testSummary' in kinds}
    # Bazel also names a test that it did not start, and leaves its status out.
    judged = {label: verdict for label, verdict in judged.items() if verdict not in (None, 'NO_STATUS')}
    # Exit 1 says that a lint or a build failed and the rest went on, 3 that every test ran and one failed.
    whole = bool(asked) and ended == asked and not broken and bool(judged) and lint in (0, 1) and tests in (0, 3)
    status = lint or tests or (0 if whole else 1)
    exits = f'exits {lint} and {tests}'
    if not asked:
        print(f'::error::The lint of every package did not start: no target of it is known ({exits}).')
        return status
    ran = 'an unknown number of' if validations is None else f'{validations:,}'
    said = (f'{len(ended):,} of {len(asked):,} targets ended, {len(unclean):,} of them with a finding or a failure below; '
            f'{ran} validations ran, {found:,} of them with findings; '
            f'{sum(verdict == "PASSED" for verdict in judged.values()):,} of the {len(judged):,} tests of findings that ran passed')
    if whole:
        print(f'{"::error::" if status else ""}The lint of every package is complete: {said} ({exits}).')
    else:
        why = ENDINGS.get(lint) or ENDINGS.get(tests, 'left something out')
        print(f'::error::The lint of every package is not complete, it {why}: {said} ({exits}).')
    return status


if __name__ == '__main__':
    sys.exit(main())
