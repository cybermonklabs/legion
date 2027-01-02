import concurrent.futures
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

package = Path(__file__).resolve().parents[3]
label = package / 'verdict_time_label.go'
facts = package / 'verdict_time_facts.go'
collect = package / 'verdict_time_collect.go'
record = package / 'verdict_time.go'
assign_answer = '\t\t\tanswers[key] = decideLabel(timeline, covered, row, closer)'
historical_test = 'TestVerdictTimeHistoricalPlants'
dispatch_first_test = 'TestVerdictTimeDispatchFirstPlant'


def replace_once(text, old, new):
    if text.count(old) != 1:
        raise ValueError(f'expected a single source match for {old!r}')
    return text.replace(old, new, 1)


def before_answer(body):
    return label, assign_answer, body + '\n' + assign_answer


def trigger_placement(require_unique_named):
    guard = ' && named == 1' if require_unique_named else ' && named > 0'
    return before_answer('''
            if row.Source == "github" && labelEventKind(row.Kind) {
                candidate, named, j := -1, 0, 0
                for _, issue := range pulls[number].IssueEvents {
                    if !labelEventKind(issue.Event) || !within(issue.CreatedAt, day, end) {
                        continue
                    }
                    if issue.Event == row.Kind && issue.CreatedAt.Truncate(time.Second).Equal(row.EventAt.Truncate(time.Second)) {
                        if timeline[j].name != "" {
                            named++
                        }
                        if candidate < 0 && timeline[j].name == heldLabel && timeline[j].mayBeBetween(key.at, key.at) {
                            candidate = j
                        }
                    }
                    j++
                }
                if candidate >= 0 GUARD {
                    timeline = slices.Clone(timeline)
                    timeline[candidate].moment.last = key.at.Add(-time.Nanosecond)
                }
            }'''.replace('GUARD', guard))


def insert_time(second_only):
    second_match = ''
    if second_only:
        second_match = ' || !issue.CreatedAt.Truncate(time.Second).Equal(write.WrittenAt.Truncate(time.Second))'
    return before_answer('''
            timeline = slices.Clone(timeline)
            consumed := make(map[int]bool)
            j := 0
            for _, issue := range pulls[number].IssueEvents {
                if !labelEventKind(issue.Event) || !within(issue.CreatedAt, day, end) {
                    continue
                }
                for i, write := range r.LabelWrites {
                    if consumed[i] || !timeline[j].app || write.Number != number || write.Outcome != "written" || (write.Action == "add") != timeline[j].add SECOND {
                        continue
                    }
                    timeline[j].moment = labelMoment{write.WrittenAt, write.WrittenAt}
                    consumed[i] = true
                    break
                }
                j++
            }
            for i := len(timeline) - 2; i >= 0; i-- {
                if next := timeline[i+1].moment.last; next.Before(timeline[i].moment.last) {
                    timeline[i].moment.last = next
                }
            }'''.replace('SECOND', second_match))


def assume_no_hidden_closer(condition):
    return before_answer('''
            if CONDITION {
                answer := decideLabel(timeline, covered, row, closer)
                if answer.hiddenOnly {
                    answer.verdict = labelMet
                    answers[key] = answer
                    continue
                }
            }'''.replace('CONDITION', condition))


def trust_gap_write(condition):
    return before_answer('''
            if row.inPeerGap() && !row.PeerReadUntil.Before(LOWER) {
                for _, issue := range pulls[number].IssueEvents {
                    if !labelEventKind(issue.Event) || issue.Label == nil || issue.Label.Name != heldLabel || issue.App == nil || issue.App.ID != r.MergeBotAppID {
                        continue
                    }
                    moment := labelGitHubMoment(issue.CreatedAt, labelGitHubProcessSkew, true)
                    if MATCH {
                        answers[key] = labelDecisionAnswer{row: row, verdict: labelMissed}
                        break
                    }
                }
                if _, planted := answers[key]; planted {
                    continue
                }
            }'''.replace('LOWER', condition[0]).replace('MATCH', condition[1]))


plants = {
    '01-first-held-trigger': ('met', 'unknown', [trigger_placement(False)]),
    '02-empty-journal': ('met', 'missed', [before_answer('''
            if !slices.ContainsFunc(r.LabelWrites, func(write labelWrite) bool { return within(write.WrittenAt, day, end) }) {
                answers[key] = labelDecisionAnswer{row: row, verdict: labelMet}
                continue
            }''')]),
    '03-insert-time': ('met', 'unknown', [insert_time(False)]),
    '05-unnamed-trigger': ('met', 'unknown', [trigger_placement(True)]),
    '06-insert-after-decision': ('met', 'unknown', [before_answer('''
            answer := decideLabel(timeline, covered, row, closer)
            if !row.inPeerGap() && answer.verdict == labelUnresolved {
                for _, write := range r.LabelWrites {
                    if write.Number == number && write.Outcome == "written" && (write.Action == "add") == (row.Verdict == "held") &&
                            write.WrittenAt.After(key.at) && (closer.IsZero() || write.WrittenAt.Before(closer)) {
                        answer.verdict = labelMet
                        break
                    }
                }
                answers[key] = answer
                continue
            }''')]),
    '07-other-source-day': ('unknown', 'missed', [(label,
        '\t\t\tcloser, conflict := labelKnownCloser(row, rows)', '''
            sameDay := slices.DeleteFunc(slices.Clone(rows), func(next journalRow) bool { return !within(next.EventAt, day, end) })
            closer, conflict := labelKnownCloser(row, sameDay)''')]),
    '08-gap-expiry': ('missed', 'met', [trust_gap_write((
        'key.at',
        'within(issue.CreatedAt, day, end) && !moment.first.Before(*row.PeerReadUntil) && closer.Equal(*row.PeerReadUntil)',
    ))]),
    '11-dispatch-first': ('met', 'missed', [
        (collect, '\tc.collectVerdictGitHub(ctx, r, day)\n\tc.collectVerdictDispatch(ctx, r, day)',
         '\tc.collectVerdictDispatch(ctx, r, day)\n\tr.readDispatchFirst = true\n\tc.collectVerdictGitHub(ctx, r, day)'),
        (record, 'type verdictTimeRecord struct {\n', 'type verdictTimeRecord struct {\n\treadDispatchFirst bool\n'),
        assume_no_hidden_closer('r.readDispatchFirst'),
    ]),
    '12-pending-row': ('met', 'unknown', [assume_no_hidden_closer(
        'slices.ContainsFunc(r.Decisions, func(source journalRow) bool { return source.Number == number && source.DecidedAt == nil })',
    )]),
    '13-after-read-limit': ('missed', 'unknown', [trust_gap_write((
        'end.AddDate(0, 0, 1)',
        'moment.first.After(end.AddDate(0, 0, 1)) && moment.first.After(key.at) && moment.last.Before(closer)',
    ))]),
    '14-insert-second': ('missed', 'unknown', [insert_time(True)]),
    '15-worker-handoff': ('missed', 'unknown', [
        (facts, 'latestSubject := row.DecidedAt.Add(labelProcessHandoffSkew)', 'latestSubject := *row.DecidedAt'),
        (facts, 'latestNext := next.DecidedAt.Add(labelProcessHandoffSkew)', 'latestNext := *next.DecidedAt'),
    ]),
    '16-initial-state': ('unknown', 'met', [(label, 'state = after', 'state = 3')]),
    '17-clock-skew': ('unknown', 'met', [(facts,
        'moment: labelGitHubMoment(e.CreatedAt, labelGitHubProcessSkew, true)',
        'moment: labelGitHubMoment(e.CreatedAt, labelGitHubProcessSkew + 2*time.Second, true)')]),
    '18-manifest-coverage': ('met', 'unknown', [
        (label, '\t\ttimeline, matches := labelTimeline(pulls[number], day, end, population[number], r.MergeBotAppID)', '''
        expected := population[number]
        if len(r.SourceManifest) == 0 && pulls[number] != nil {
            expected = make(map[labelPopulationKey]int)
            for _, issue := range pulls[number].IssueEvents {
                if labelEventKind(issue.Event) && within(issue.CreatedAt, day, end) {
                    expected[labelPopulationKey{issue.Event, issue.CreatedAt.UTC()}]++
                }
            }
        }
        timeline, matches := labelTimeline(pulls[number], day, end, expected, r.MergeBotAppID)'''),
        (label, '!bounded || len(r.SourceManifest) == 0 || !matches', '!bounded || !matches'),
    ]),
}


def run_go(selector, overlay=None):
    command = ['go', 'test', '-json', '-p', '2', '-tags', 'testhooks', '-count=1', '-run', selector]
    if overlay is not None:
        command += ['-overlay', str(overlay)]
    return subprocess.run(command + ['./cmd/merge-bot-check'], cwd=package.parents[1],
                          env=os.environ | {'DEVPOD_LOCAL_GO': '1'}, text=True,
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=False)


def classify(result, witness, got, want):
    events = []
    for line in result.stdout.splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            pass
    prefix = witness.split('/', 1)[0]
    enabled, disabled = witness + '/enabled', witness + '/disabled'
    reached = set()
    outputs = []
    failed = set()
    passed = set()
    for event in events:
        name, action = event.get('Test'), event.get('Action')
        if action == 'fail' and name:
            failed.add(name)
        if action == 'pass' and name:
            passed.add(name)
        if action == 'output' and name in (enabled, disabled):
            text = event['Output'].strip()
            if re.search(r'\.go:\d+: plant assertion reached$', text):
                reached.add(name)
            if name == enabled and re.search(r'\.go:\d+: plant discrepancy: ', text):
                outputs.append(text.split('plant discrepancy: ', 1)[1])
    if disabled not in passed or disabled not in reached:
        return False, 'COMPILE OR HARNESS FAILURE' if not reached else 'CONTROL FAILED'
    if enabled in passed and enabled in reached and result.returncode == 0:
        return False, 'SURVIVED'
    expected_failures = {prefix, witness, enabled}
    if (result.returncode == 1 and reached == {enabled, disabled} and failed == expected_failures
            and outputs == [f'got {got}, want {want}']):
        return True, f'caught {outputs[0]}; matched control passed'
    return False, 'UNEXPECTED FAILURE'


def execute(item):
    name, (got, want, patches) = item
    witness = dispatch_first_test if name == '11-dispatch-first' else f'{historical_test}/{name}'
    selector = '/'.join(f'^{part}$' for part in witness.split('/'))
    sources = {}
    try:
        for path, old, new in patches:
            if path not in sources:
                sources[path] = path.read_text()
            sources[path] = replace_once(sources[path], old, new)
        with tempfile.TemporaryDirectory(prefix=f'verdict-time-{name}-') as tmp:
            tmp = Path(tmp)
            replacements = {}
            for path, source in sources.items():
                changed = tmp / path.name
                changed.write_text(source)
                replacements[str(path)] = str(changed)
            overlay = tmp / 'overlay.json'
            overlay.write_text(json.dumps({'Replace': replacements}))
            result = run_go(selector, overlay)
    except (OSError, ValueError) as error:
        return name, False, f'HARNESS FAILURE {error}'
    caught, details = classify(result, witness, got, want)
    return name, caught, details if caught else f'{details}\n{result.stdout}'


def main(args):
    unknown = set(args) - {name[:2] for name in plants}
    if unknown:
        raise SystemExit(f'unknown verdict-time plant numbers: {", ".join(sorted(unknown))}')
    selected = [(name, plant) for name, plant in plants.items() if not args or name[:2] in args]
    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as workers:
        results = list(workers.map(execute, selected))
    for name, _, details in results:
        print(f'{name}: {details}', flush=True)
    return 0 if all(caught for _, caught, _ in results) else 1


if __name__ == '__main__':
    raise SystemExit(main(sys.argv[1:]))
