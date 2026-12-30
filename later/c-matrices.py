import os
from pathlib import Path
import re

T = Path('/legion/scratch/tmp/tester/later')
BASE = 'a42a01bc43a6fd2a63a8c226335e6c8e3605a841'
LISTENER = os.environ['TESTER_MAIN_LISTENER']
assert re.fullmatch(r'[0-9a-f]{40}', LISTENER), 'TESTER_MAIN_LISTENER must be the full commit of the listener on main'
held = {
    'kills': 'handled/before-effect handled/effect-before-record handled/record-before-answer',
    'messages': 'handled/message-kinds handled/side-question handled/shell-command',
    'answer': 'handled/answer-not-taken',
    'read': 'outage/before-admission outage/after-exposure conformance/read-failure',
    'stop': 'stop/stop-not-known-retry',
    'line': 'outage/line-stops-nothing',
    'burst': 'handled/burst-admission',
    'late-card-cut': 'handled/late-command-killed-after-refusal handled/late-command-killed-after-handover',
}
plain = {
    'handled': 'handled/after-answer handled/source-collisions',
    'save-capability': 'handled/cannot-tell-saves',
    'routes': 'handled/two-routes handled/later-attempts handled/nats-restore',
    'retention': 'handled/over-20000-records',
    'answers': 'handled/answer-waits',
    'row-cuts': 'handled/kill-at-the-row handled/retry-killed-at-the-row',
    'retry': 'handled/retry-in-the-other-mode handled/retry-with-its-own-key handled/corrected-words',
    'sessions': 'follows/restart-backlog follows/session-switch follows/new-session follows/two-sessions',
    'startup': 'startup/waiting-mail',
    'roles': 'follows/role-kept follows/role-message follows/role-moved follows/role-released '
             'follows/access-changed-role-moved',
    'role-refusals': 'follows/role-without-holder follows/role-claim-refused',
    'follow-access': 'follows/listener-only-topic follows/access-changed',
    'origin': 'origin/session-dispatch-collision',
    'stop-copies': 'stop/retried-then-stopped stop/stopped-while-asking',
    'stop-picture': 'stop/behind-a-picture',
    'stop-envoy': 'stop/still-in-envoy',
    'late': 'handled/late-while-dispatch-is-away',
    'side-away': 'handled/side-question-while-away',
    'command-restart': 'handled/command-delay-restart',
    'legacy': 'upgrade/legacy-takeover upgrade/return-and-back upgrade/cut-command',
    'upgrade-copies': 'upgrade/other-mode-after-the-upgrade upgrade/killed-at-the-take',
    'upgrade-nonconfirming': 'upgrade/over-an-older-build',
    'picture-kill': 'repeat/killed-while-a-picture-loads',
    'outage-notice': 'handled/outage-line',
    'event-restore': 'event-restore/database-restore',
    'gap': 'gap/told-on-return',
    'expiry': 'expiry/two-losses-quiet-control expiry/reconnect-losses expiry/unread-losses',
}
sql_only = {
    'database-recovery': 'outage/database-answers-again',
    'database-commit-kill': 'outage/killed-in-the-save',
    'old-host': 'outage/old-host-fence',
    'repeat-notes': 'repeat/killed-after-the-note repeat/killed-before-the-note',
    'silent-commands': 'handled/command-delay-store',
    'corrected-stop': 'stop/corrected-then-stopped',
    'upgrade-nonconfirming-sql': 'upgrade/over-an-older-build-on-the-database',
}
file_only_until_fixture = set()

def line(name, storage, cases):
    base = BASE if any(c.startswith(('upgrade/', 'gap/')) for c in cases.split()) else ''
    bridge = LISTENER if name == 'expiry' else ''
    return '|'.join((name, 'pi', base, '', f'HOST_RECORDS_PI_STORAGE={storage}', cases, bridge))

for storage in ('file', 'sql'):
    for patch, groups in (('plain', plain), ('held', held)):
        rows = [line(name, storage, cases) for name, cases in groups.items()
                if not (storage == 'sql' and name in file_only_until_fixture)
                and not (storage == 'sql' and name == 'upgrade-nonconfirming')]
        if storage == 'sql' and patch == 'plain':
            rows += [line(name, storage, cases) for name, cases in sql_only.items()]
        if storage == 'file' and patch == 'held':
            rows += [line('records-silent', storage, 'outage/records-silent')]
        names = [r.split('|')[0] for r in rows]
        cases = [case for r in rows for case in r.split('|')[5].split()]
        assert len(names) == len(set(names)) and len(cases) == len(set(cases))
        path = T / f'c-{storage}-{patch}.txt'
        path.write_text('\n'.join(rows) + '\n')
        print(path.name, len(rows), 'machines', len(cases), 'schedules')
    own_picture = [
        '|'.join((f'own-picture-{history}-{name}-{mode}-{storage}', 'pi', '', '',
                  f'HOST_RECORDS_PI_STORAGE={storage} HOST_RECORDS_PI_INPUT_MODE={mode} '
                  f'HOST_RECORDS_PI_OWN_PICTURE_HISTORY={history}',
                  f'stop/{schedule}', ''))
        for history in ('submitted', 'never-submitted')
        for mode in ('steer', 'aside')
        for name, schedule in (('companion', 'own-picture-returned-card'),
                               ('stop', 'own-picture-stop'))
    ]
    takeover = [
        '|'.join((f'takeover-{name}-{storage}', 'pi',
                  'e513b78e3ce5e4e8634d380a7c1c4c6afdd88197', '',
                  f'HOST_RECORDS_PI_STORAGE={storage}', f'upgrade/{schedule}-{storage}', ''))
        for name, schedule in (('github', 'github-source-takeover'),
                               ('slack', 'slack-source-takeover'),
                               ('person', 'agent-person-key-second-takeover'))
    ]
    suffix = '-on-the-database' if storage == 'sql' else ''
    accepted_upgrade = [
        '|'.join((f'accepted-upgrade-{storage}', 'pi',
                  'e513b78e3ce5e4e8634d380a7c1c4c6afdd88197', '',
                  f'HOST_RECORDS_PI_STORAGE={storage}',
                  ' '.join(f'upgrade/{name}{suffix}' for name in
                           ('accepted-before-note', 'accepted-command-before-note')), ''))
    ]
    regressions = own_picture + takeover + accepted_upgrade
    (T / f'c-{storage}-child-save.txt').write_text(
        f'child-saves-{storage}|pi|||HOST_RECORDS_PI_STORAGE={storage}|'
        'lost-record/pi-child-save lost-record/pi-ended-child|\n'
    )
    (T / f'c-{storage}-regressions.txt').write_text('\n'.join(regressions) + '\n')
    (T / f'c-{storage}-deadline.txt').write_text(
        f'deadline-edge-{storage}|pi|||HOST_RECORDS_PI_STORAGE={storage}|'
        'handled/command-deadline-hung handled/command-deadline-slow-refusal|\n'
    )
selection_files = [
    T / f'c-{storage}-{kind}.txt'
    for storage in ('file', 'sql')
    for kind in ('plain', 'held', 'regressions', 'deadline', 'child-save')
] + [T / 'c-fork.txt']
(T / 'c-all-local.txt').write_text(''.join(file.read_text() for file in selection_files))
(T/'c-sql-fixture-gaps.txt').write_text('SQL row watcher and stopped-journal mutation helpers written; runtime qualification pending. records-silent runs on local files only as the unavailable contract seam, per decision bfe57643. All three physical SQL-save silence rows remain selected.\n')
