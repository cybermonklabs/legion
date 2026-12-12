"""The proof that a negative control of compare.py failed where it must.

usage: python3 compare_proofs.py <control> <out>

<out> is the directory zz-compare/run-job.sh wrote for the control's slice; the proof reads its
compare-go/results.jsonl, prints what it found, and exits 0 when the control failed on the cases
it names and 1, with the reason, when it did not. Every proof first needs the one failing gate
(`failing_gate`): run-job.sh's observed exit, which compare.py writes to <out>/run-job-exit, is the
expected failure 1, and the last gate line of compare-go/summary.txt is `GATE: FAIL (N unnamed
differing cases...)` or `GATE: PARTIAL (...; N unnamed differing cases among those compared)`
with N greater than zero. So a run that stopped before its comparison, or failed on coverage
alone, proves nothing. negative, paths, blank and r14 then read each case's comparison right
after the key and its typed comparisons at the key's caret (`typing.target` "key-caret", or no
target in a record of a tool that had no other). kept-task reads the typed comparisons in the new
item above a kept task box (`typing.target` "new-item") and writes each case that failed there,
as the tool wrote it, to <out>/kept-task-offending.jsonl. Each record is read as JSON whatever
other fields it holds.
"""

import json
import re
import sys
from pathlib import Path

FAILING = ('differs', 'path-differs', 'taken-differs', 'render-error')
KEPT_TASK_TEXTS = {
    'task/empty-line-blank-box', 'task/empty-box-no-space', 'task/empty-box-no-space-unchecked',
    'task/empty-box-no-space-nested', 'task/empty-box-no-space-quoted',
}
TYPING_PATHS = {'keys', 'insert-text', 'paste', 'drop', 'composition'}

FAILING_GATE = re.compile(r'^GATE: (?:FAIL \(([0-9]+) unnamed differing cases?(?:; .*)?\)'
                          r'|PARTIAL \(.*; ([0-9]+) unnamed differing cases? among those compared\))$')


def require(holds, reason):
    if not holds:
        sys.exit('PROOF FAILED: ' + json.dumps(reason))


def failing_gate(out, control):
    """The failing gate every proof shares; returns its count of unnamed differing cases."""
    exit_file = out / 'run-job-exit'
    observed = exit_file.read_text().strip() if exit_file.is_file() else None
    require(observed == '1', (control + ': run-job.sh exited ' + str(observed) + ', not the expected failure 1'))
    gates = [line for line in (out / 'compare-go/summary.txt').read_text().splitlines() if line.startswith('GATE: ')]
    match = FAILING_GATE.match(gates[-1]) if gates else None
    count = int(match.group(1) or match.group(2)) if match else 0
    require(count > 0, (control + ' reached no failing gate with unnamed differing cases', gates))
    print('FAILING_GATE ' + json.dumps({'control': control, 'exit': 1, 'unnamed': count}))
    return count


def lines(out):
    return [line for line in (out / 'compare-go/results.jsonl').read_text().splitlines() if line.strip()]


def at_caret(row):
    return [t for t in (row.get('typed') or []) if (t.get('typing') or {}).get('target', 'key-caret') == 'key-caret']


def failed_texts(rows, enter_only):
    bad = set()
    for row in rows:
        if enter_only and row.get('key') != 'Enter':
            continue
        classes = [(row.get('afterKey') or {}).get('class')] + [t.get('class') for t in at_caret(row)]
        if any(c in FAILING for c in classes):
            bad.add(row.get('textId'))
    return bad


def failed_paths(rows, words):
    return {t['typing']['path'] for r in rows for t in at_caret(r) if t['class'] in FAILING and t['typing']['words'] == words}


def negative(out):
    failing_gate(out, 'negative control at 4dfd60d8')
    bad = failed_texts([json.loads(line) for line in lines(out)], enter_only=True)
    expected = {'bullet/flat', 'bullet/empty-child-middle'}
    require(expected <= bad, ('negative control did not fail both required paths', sorted(bad)))
    print('NEGATIVE_CONTROL: expected Enter failures at 4dfd60d8 on ' + ', '.join(sorted(expected)))


def paths(out):
    failing_gate(out, 'path control at 10a030c2')
    bad = failed_paths([json.loads(line) for line in lines(out)], 'Zed')
    require({'paste', 'drop', 'composition'} <= bad, ('path control at 10a030c2 did not fail paste, drop and composition', sorted(bad)))
    print('NEGATIVE_CONTROL_PATHS: at 10a030c2 Zed fails on ' + ', '.join(sorted(bad)) + ', where the paths of the textarea disagree')


def blank(out):
    failing_gate(out, 'blank control at 50d32843')
    bad = failed_paths([json.loads(line) for line in lines(out)], ' Zed')
    require({'paste', 'drop', 'insert-text', 'composition'} <= bad, ('blank control at 50d32843 did not fail the one-input paths', sorted(bad)))
    print('NEGATIVE_CONTROL_BLANK: at 50d32843 " Zed" fails on ' + ', '.join(sorted(bad)))


def r14(out):
    failing_gate(out, 'r14 control at 16fbb6d4')
    bad = failed_texts([json.loads(line) for line in lines(out)], enter_only=False)
    expected = {'bullet/two-markers-child', 'bullet/tester-two-markers-nested', 'bullet/blank-empty-child'}
    require(expected <= bad, ('control at 16fbb6d4 did not fail the texts with lines under a line of two markers', sorted(bad)))
    print('NEGATIVE_CONTROL_R14: at 16fbb6d4 the comparison fails on ' + ', '.join(sorted(bad)))


def kept_task(out):
    failing_gate(out, 'kept-task control at d464bd56')
    offending, records, elsewhere = {}, [], 0
    for line in lines(out):
        row = json.loads(line)
        if row.get('textId') not in KEPT_TASK_TEXTS:
            continue
        elsewhere += sum(1 for c in [(row.get('afterKey') or {}).get('class')] + [t.get('class') for t in at_caret(row)] if c in FAILING)
        if row.get('key') != 'Enter':
            continue
        new_item = [t for t in (row.get('typed') or []) if (t.get('typing') or {}).get('target') == 'new-item']
        failing = sorted({t['typing']['path'] for t in new_item if t.get('class') in FAILING})
        if failing:
            offending.setdefault(row['textId'], []).append({
                'id': row.get('id'), 'scope': row.get('scope'), 'failing_paths': failing,
                'emitted_paths': sorted({t['typing']['path'] for t in new_item}),
            })
            records.append(line)
    (out / 'kept-task-offending.jsonl').write_text(''.join(record + '\n' for record in records))
    for text in sorted(offending):
        print('KEPT_TASK_OFFENDING ' + json.dumps({'textId': text, 'cases': offending[text]}))
    print('KEPT_TASK_ELSEWHERE: ' + str(elsewhere) + ' failing comparisons right after the key or at its caret in these texts')
    missing = sorted(text for text in KEPT_TASK_TEXTS
                     if not any(TYPING_PATHS <= set(case['failing_paths']) for case in offending.get(text, [])))
    require(not missing, ('kept-task control at d464bd56: no Enter case whose new item fails along all five paths', missing))
    print('NEGATIVE_CONTROL_KEPT_TASK: at d464bd56 the new item above the kept box fails after typing along all five paths in '
          + ', '.join(sorted(KEPT_TASK_TEXTS)))

MARKER_PADDING_CASES = {
    ('numbered/dimensions/tab-after-nested-marker/newline-widens-indented-code', 'Enter', '1:line-end'),
    ('bullet/dimensions/tab-after-nested-marker/tab-sinks-indented-code', 'Tab', '2:words-start'),
}


def marker_padding(out):
    failing_gate(out, 'marker-padding control at 634779c1')
    failed = set()
    for line in lines(out):
        row = json.loads(line)
        case = (row.get('textId'), row.get('key'), row.get('place'))
        if case in MARKER_PADDING_CASES and (row.get('afterKey') or {}).get('class') in FAILING:
            failed.add(case)
    missing = sorted(MARKER_PADDING_CASES - failed)
    require(not missing, ('marker-padding control at 634779c1 did not fail Verification v37 cases', missing))
    print('NEGATIVE_CONTROL_MARKER_PADDING: at 634779c1 both Verification v37 control cases fail right after the key')



PROOFS = {'negative': negative, 'paths': paths, 'blank': blank, 'r14': r14, 'kept-task': kept_task,
          'marker-padding': marker_padding}

if __name__ == '__main__':
    if len(sys.argv) != 3 or sys.argv[1] not in PROOFS:
        sys.exit('usage: compare_proofs.py <' + '|'.join(PROOFS) + '> <out>')
    PROOFS[sys.argv[1]](Path(sys.argv[2]))
