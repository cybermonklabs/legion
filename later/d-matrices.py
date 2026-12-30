import os
from pathlib import Path
import re

T = Path('/legion/scratch/tmp/tester/later')
R = Path('/legion/scratch/tmp/infra8612.qSP3vY/dueproofs.qNx4q0/runs')
BASE = 'a42a01bc43a6fd2a63a8c226335e6c8e3605a841'
LISTENER = os.environ['TESTER_MAIN_LISTENER']
assert re.fullmatch(r'[0-9a-f]{40}', LISTENER), 'TESTER_MAIN_LISTENER must be the full commit of the listener on main'
CODE_MODE = {
    'handled/hook-context', 'handled/shared-server', 'handled/custom-endpoint',
    'outage/records-silent', 'outage/line-stops-nothing', 'handled/burst-admission',
    'outage/records-damaged', 'lost-record/record-deleted',
    'upgrade/attempt-two-after-72h', 'upgrade/killed-after-the-hook',
    'handled/pod-thread-unreadable',
}
rows = [line.split('|') for line in (R / 'd-codex.runs').read_text().splitlines() if line and not line.startswith('#')]
assert len(rows) == 55, len(rows)
for held in (False, True):
    out = []
    groups = {}
    for name, host, case, schedule, is_base, patch, expected in rows:
        assert host == 'codex'
        assert patch in ('-', 'codex-host-records-proof'), patch
        if schedule in ('shared-server', 'custom-endpoint', 'pod-thread-archived', 'pod-thread-unreadable'):
            patch = 'codex-host-records-proof'
        if (patch != '-') != held:
            continue
        full = f'{case}/{schedule}'
        groups.setdefault((case, is_base, full in CODE_MODE), []).append(full)
    for (case, is_base, code_mode), cases in groups.items():
        for start in range(0, len(cases), 4):
            name = f'{case}-{start // 4 + 1}' + ('-base' if is_base == '1' else '') + ('-code' if code_mode else '')
            out.append('|'.join((name, 'codex', BASE if is_base == '1' else '', '',
                                 'HOST_RECORDS_CODE_MODE=1' if code_mode else '', ' '.join(cases[start:start + 4]), '')))
    if held:
        out.append('read-failure|codex||||conformance/read-failure|')
        out.append('review-orders|codex||||handled/queued-before-next handled/nats-restore-person-and-topic|')
        for mode in (0, 1):
            for ending in ('escape', 'kill', 'control'):
                extra = f'HOST_RECORDS_CODE_MODE={mode}'
                if ending == 'kill':
                    extra += ' HOST_RECORDS_DROPPED_HOOK_END=kill'
                elif ending == 'control':
                    extra += ' HOST_RECORDS_DROPPED_HOOK_CONTROL=1'
                out.append(f'dropped-hook-{mode}-{ending}|codex|||{extra}|handled/dropped-hook|')
        for name in ('first-output', 'turn-end', 'escape'):
            extra = 'HOST_RECORDS_CODE_MODE=1'
            if name == 'escape':
                extra += ' HOST_RECORDS_CODE_MODE_INTERRUPT=0'
            out.append(f'code-mode-{name}|codex|||{extra}|handled/code-mode-{name}|')
        out.append(
            'fork-topics|codex||||'
            'follows/fork-topics follows/fork-topics-save-before-register|'
        )
    else:
        out.append('cut-off-turn|codex||||handled/cut-off-turn|')
        out.append('fork-new-process|codex||||follows/fork-topics-new-process|')
        out.append('loaded-resume|codex||||follows/loaded-fork-resume follows/loaded-new-resume|')
        out.append('loaded-role-resume|codex||||handled/loaded-role-resume|')
        out.append('lost-controller-lane|codex||||follows/lost-controller-lane|')
        out.append(f'torn-sent|codex|{BASE}|||upgrade/torn-sent-upgrade upgrade/torn-sent-return-and-back|')
        out.append('new-thread-role|codex||||handled/new-thread-role-held handled/new-thread-role-absent|')
        out.append('claude-main-stop|claude||2.1.311||stop/main-early stop/main-late|')
        out.append(
            'claude-main-stop-reference|claude|a8c6bf7fad6212c0382308ab2999b213a7b88ae2|2.1.311|'
            'HOST_RECORDS_CLAUDE_MAIN_STOP_REFERENCE=1|stop/main-early stop/main-late|'
        )
        out.append('claude-cut-off-shared|claude||2.1.311||handled/cut-off-turn|')
        out.extend((
            f'words|codex||||handled/corrected-words handled/retry-with-its-own-key|',
            f'late|codex||||handled/late-while-dispatch-is-away|',
            f'upgrade-copies|codex|{BASE}|||upgrade/other-mode-after-the-upgrade upgrade/killed-at-the-take|',
            f'expiry|codex||||expiry/two-losses-quiet-control expiry/reconnect-losses expiry/unread-losses|{LISTENER}',
            f'legacy-retry|codex|{BASE}||HOST_RECORDS_CODE_MODE=1|upgrade/attempt-two-after-72h|',
            f'legacy-inode|codex|{BASE}|||upgrade/replay-inode-follows|',
            f'hook-kill|codex|{BASE}||HOST_RECORDS_CODE_MODE=1|upgrade/killed-after-the-hook|',
        ))
    names = [line.split('|')[0] for line in out]
    assert len(names) == len(set(names)), names
    target = T / ('d-held.txt' if held else 'd-plain.txt')
    target.write_text('\n'.join(out) + '\n')
    print(target, len(out), 'machines', sum(len(line.split('|')[5].split()) for line in out), 'schedules')
