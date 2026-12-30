import os
from pathlib import Path
import re

T = Path('/legion/scratch/tmp/tester/later')
R = Path('/legion/scratch/tmp/infra8612.qSP3vY/dueproofs.qNx4q0/runs')
BASE = 'efafa944cb8d90c4b6383408c1a90fd0cd6e53ed'
LISTENER = os.environ['TESTER_MAIN_LISTENER']
assert re.fullmatch(r'[0-9a-f]{40}', LISTENER), 'TESTER_MAIN_LISTENER must be the full commit of the listener on main'
original = [line.split('|') for line in (R / 'e-claude.runs').read_text().splitlines() if line and not line.startswith('#')]
assert len(original) == 44
for version in ('2.1.311', '2.1.358'):
    extra_rows = [line.split('|') for line in (R / 'e-claude-358.runs').read_text().splitlines()
                  if line and not line.startswith('#')] if version == '2.1.358' else original
    original_cases = {(row[2], row[3]) for row in original}
    selected = original + [row for row in extra_rows if (row[2], row[3]) not in original_cases]
    for held in (False, True):
        rows = []
        groups = {}
        for name, host, case, schedule, is_base, patch, expected in selected:
            assert host in ('claude', 'claude@2.1.358')
            if (patch != '-') != held:
                continue
            groups.setdefault((case, is_base), []).append(f'{case}/{schedule}')
        for (case, is_base), cases in groups.items():
            for start in range(0, len(cases), 3):
                name = f'{case}-{start // 3 + 1}' + ('-base' if is_base == '1' else '')
                rows.append((name, BASE if is_base == '1' else '', ' '.join(cases[start:start + 3]), ''))
        if held:
            rows.append(('read-failure', '', 'conformance/read-failure', ''))
        else:
            for bridge in ('', '-by-bridge'):
                mode = 'terminal' if not bridge else 'bridge'
                rows.extend((
                    (f'copies-{mode}', '', f'handled/corrected-words{bridge} handled/retry-with-its-own-key{bridge}', ''),
                    (f'late-{mode}', '', f'handled/late-while-dispatch-is-away{bridge}', ''),
                    (f'upgrade-copies-{mode}', BASE, f'upgrade/other-mode-after-the-upgrade{bridge} upgrade/killed-at-the-take{bridge}', ''),
                    (f'delay-restart-{mode}', '', f'handled/command-delay-restart{bridge}', ''),
                    (f'delay-store-{mode}', '', f'handled/command-delay-store{bridge}', ''),
                    (f'delay-turn-{mode}', '', f'handled/command-delay-turn{bridge}', ''),
                    (f'envoy-stop-{mode}', '', f'stop/still-in-envoy{bridge}', ''),
                ))
            rows.extend((
                ('upgrade-database', BASE, 'upgrade/return-on-the-database', ''),
                ('cut-off', '', 'handled/cut-off-turn', ''),
                ('expiry', '', 'expiry/two-losses-quiet-control expiry/reconnect-losses expiry/unread-losses', LISTENER),
            ))
            rows.append((
                'fork-topics', '',
                'follows/fork-keeps-topics follows/fork-killed-before-registration '
                'follows/clear-after-fork follows/fork-in-a-new-process', ''
            ))
        names = [r[0] for r in rows]
        cases = [case for _, _, group, _ in rows for case in group.split()]
        assert len(names) == len(set(names)), names
        assert len(cases) == len(set(cases)), cases
        path = T / f'e-{version}-{"held" if held else "plain"}.txt'
        path.write_text(''.join('|'.join((name, 'claude', base, version, '', group, listener)) + '\n' for name, base, group, listener in rows))
        print(path.name, len(rows), 'machines', len(cases), 'schedules')
        if not held:
            deciding = (
                f'accept-note|claude|{BASE}|{version}||'
                'upgrade/killed-after-accept-before-note upgrade/killed-after-accept-before-note-by-bridge '
                'upgrade/killed-after-accept-before-note-command upgrade/killed-after-accept-before-note-command-by-bridge|\n'
                f'kill-note|claude|{BASE}|{version}||'
                'upgrade/killed-after-the-note upgrade/killed-after-the-note-by-bridge|\n'
            )
            (T / f'e-{version}-deciding.txt').write_text(deciding)
