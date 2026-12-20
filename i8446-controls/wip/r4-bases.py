#!/usr/bin/env python3
"""Makes round 4's control base commits with git plumbing in a private index, and prints the
params lines for rebuild-controls.py. usage: r4-bases.py <final head, 40 hex>

Each commit changes only what its control's base needs:
  C-413 (api and keep): the merge base with api.go's two refuseTooLargeToPublish calls removed;
  1755 base and head-base: session_relay.go's two unlock() lines moved above their restartedAt.Store;
  C-217-late: the merge base with the final head's rig_helpers_test.go and its
    session_relay_reply_session_test.go with the late-frame variant's final loop cut back;
  C-5701-request: the final head with only the window request's size verdict removed.
It writes no ref: the caller pushes each commit under its preserve/ tag."""
import os
import re
import subprocess
import sys
import tempfile

R = '/legion/workspaces/cybermonklabs/legion/infra-8446'
MB = 'c2d5629723e750109bab17842fb8af5263079aa8'
R3_HEAD, R3_C217 = '3bd920b6ae84f565708dcfc68ed80822b90c9d49', '11e40468f27d116ba027b7d398bae0450d79ad73'
L, BUS = 'packages/envoy/cmd/listener/', 'packages/envoy/internal/bus/'
TRAILER = '\n\nOmp-Session: 01a28b67-6ed9-753f-9bec-508f5c4f8fb4\nLegion-Role: implementer'


def git(*args, data=None, env=None):
    r = subprocess.run(['git', '-C', R, *args], input=data, capture_output=True, env=env)
    if r.returncode:
        sys.exit(f'git {" ".join(args)}: {r.stderr.decode().strip()}')
    return r.stdout


def show(commit, path):
    return git('show', f'{commit}:{path}').decode()


def replace_once(text, old, new, what):
    n = text.count(old)
    if n != 1:
        sys.exit(f'{what}: the text to replace occurs {n} times, want 1')
    return text.replace(old, new)


def commit(parent, files, message):
    with tempfile.TemporaryDirectory() as d:
        env = dict(os.environ, GIT_INDEX_FILE=os.path.join(d, 'index'))
        for k, v in (('NAME', 'user.name'), ('EMAIL', 'user.email')):
            value = subprocess.run(['jj', '-R', R, 'config', 'get', v], capture_output=True, text=True).stdout.strip()
            env[f'GIT_AUTHOR_{k}'] = env[f'GIT_COMMITTER_{k}'] = value
        # The parent's own date, so a base made again on the same parent is the same commit and its
        # tag, which never moves, still names it.
        date = git('log', '-1', '--format=%cI', parent).decode().strip()
        env['GIT_AUTHOR_DATE'] = env['GIT_COMMITTER_DATE'] = date
        git('read-tree', parent, env=env)
        for path, text in files.items():
            blob = git('hash-object', '-w', '--stdin', data=text.encode()).decode().strip()
            git('update-index', '--cacheinfo', f'100644,{blob},{path}', env=env)
        tree = git('write-tree', env=env).decode().strip()
        return git('commit-tree', tree, '-p', parent, '-m', message + TRAILER, env=env).decode().strip()


def without_413_checks(api):
    for key in ('body.IdempotencyKey', 'request.IdempotencyKey'):
        api = replace_once(api, f'\t\tif refuseTooLargeToPublish(ctx, w, d, record, item, {key} != "") {{\n\t\t\treturn\n\t\t}}\n', '',
                           f'api.go refuseTooLargeToPublish ({key})')
    return api


def unlocks_first(relay):
    listed = 'start, kept, err := m.delivery.consumers.KeepListed(locked, sessionID, filter, listed)\n'
    mark = '\t\t// Recorded before the unlock (relayRun.restartedAt).\n\t\tif err == nil && kept {\n\t\t\trun.restartedAt.Store(run.listedAt)\n\t\t}\n'
    relay = replace_once(relay, listed + mark + '\t\tunlock()\n', listed + '\t\tunlock()\n' + mark, 'session_relay.go keep mark')
    settle = ('\t// The mark is recorded before the unlock, as after the keep above, for a restart that goes on\n'
              '\t// to pull.\n\tif err == nil && settleLost == nil {\n\t\trun.restartedAt.Store(at)\n\t}\n')
    return replace_once(relay, settle + '\tunlock()\n', '\tunlock()\n' + settle, 'session_relay.go settle mark')


def late_loop_cut(final_test):
    patch = git('diff', R3_HEAD, R3_C217, '--', L + 'session_relay_reply_session_test.go').decode()
    with tempfile.TemporaryDirectory() as d:
        p = os.path.join(d, L + 'session_relay_reply_session_test.go')
        os.makedirs(os.path.dirname(p))
        open(p, 'w').write(final_test)
        r = subprocess.run(['patch', '-p1', '-F0', '-N', '--no-backup-if-mismatch', '-d', d], input=patch.encode(), capture_output=True)
        out = (r.stdout + r.stderr).decode()
        if r.returncode or 'fuzz' in out:
            sys.exit(f'the C-217-late loop cut does not apply to the final head: {out}')
        return open(p).read()


def without_request_verdict(asyncgo):
    old = ('\tsizeErr := w.checkPayload(msg)\n\tif err := w.expired(); err != nil {\n\t\treturn nil, err\n\t}\n'
           '\tif sizeErr != nil {\n\t\treturn nil, sizeErr\n\t}\n\treplies := make(chan *nats.Msg, requestReplies)\n')
    new = '\tif err := w.expired(); err != nil {\n\t\treturn nil, err\n\t}\n\treplies := make(chan *nats.Msg, requestReplies)\n'
    return replace_once(asyncgo, old, new, "async.go window.request's size verdict")


def main():
    if len(sys.argv) != 2 or not re.fullmatch(r'[0-9a-f]{40}', sys.argv[1]):
        sys.exit(__doc__)
    F = sys.argv[1]
    f12, mb12 = F[:12], MB[:12]
    made = {}
    c413 = commit(MB, {L + 'api.go': without_413_checks(show(MB, L + 'api.go'))},
                  'INFRA-8446: control base C-413-routes, the merge base with both refuseTooLargeToPublish calls removed')
    made['c413_api_base'] = (c413, f'C-413-routes-api-base-{mb12}')
    made['c413_keep_base'] = (c413, f'C-413-routes-keep-base-{mb12}')
    made['b1755_base'] = (commit(MB, {L + 'session_relay.go': unlocks_first(show(MB, L + 'session_relay.go'))},
                                 'INFRA-8446: control base 1755-restart-mark, the merge base with the restart marks recorded after the unlock'),
                          f'1755-restart-mark-base-{mb12}')
    made['b1755_head_base'] = (commit(F, {L + 'session_relay.go': unlocks_first(show(F, L + 'session_relay.go'))},
                                      'INFRA-8446: control head-base 1755-restart-mark, the head with the restart marks recorded after the unlock'),
                               f'1755-restart-mark-head-base-{f12}')
    made['c217_late_base'] = (commit(MB, {L + 'rig_helpers_test.go': show(F, L + 'rig_helpers_test.go'),
                                          L + 'session_relay_reply_session_test.go': late_loop_cut(show(F, L + 'session_relay_reply_session_test.go'))},
                                     "INFRA-8446: control base C-217-late, the late-frame variant's final loop cut back to one done"),
                              f'C-217-late-base-{mb12}-{f12}')
    made['c5701_request_base'] = (commit(F, {BUS + 'async.go': without_request_verdict(show(F, BUS + 'async.go'))},
                                         "INFRA-8446: control base C-5701-request, the head with the window request's size verdict removed"),
                                  f'C-5701-request-base-{f12}')
    print(f'final_head {F}\nmerge_base {MB}\njoin_old 74a34f89692e2a9581320efed9597b15ef2b4957')
    for key, (sha, tag) in made.items():
        print(f'{key} {sha} {tag}')


main()
