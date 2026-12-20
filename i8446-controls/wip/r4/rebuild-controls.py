#!/usr/bin/env python3
"""Rebuilds INFRA-8446's control overlays for round 4 (plan v190) on a new head.

usage: rebuild-controls.py --repo <dir> --head <sha> --merge-base <sha> --params <file> --out <dir>
                           [--old <dir>] [--dry-run] [--head-worktree <dir>] [--remote]

The params file has r3s7/params.txt's keys, one a line, '#' starting a comment:
  final_head <sha>             merge_base <sha>              join_old <sha>
  c413_api_base <sha> <tag>    c413_keep_base <sha> <tag>    b1755_base <sha> <tag>
  b1755_head_base <sha> <tag>  c217_late_base <sha> <tag>    c5701_request_base <sha> <tag>
final_head and merge_base must equal --head and --merge-base. Each tag is the name under
refs/tags/preserve/INFRA-8446/. --remote also holds each tag and the branch legion/INFRA-8446 to what
origin holds. With --dry-run a tagged key may read `pending`: the arms on that tree go to
blocked.tsv, and the tree written says DRY-RUN. --head-worktree <dir> (only with --dry-run) reads the
head's files from a working copy whose parent is --head, for a head that is not yet a commit.

--old is the round-3 tree at 3bd920b6, bound by hash: r4ctl/i8446-controls's manifest.tsv,
inputs.tsv, carried.tsv, forced-run.sh and files/, with inputs-carried.tsv and the copies of the
carried base arms, which that tree left out. Every arm of it, carried ones included, is rebuilt on
its round-4 tree, or named in blocked.tsv:
- a copy of a file its tree holds: the round-3 copy's delta against its own tree's file (its hooks
  and plant), carried onto the new tree's file with GNU patch -F0 -N after a --dry-run, then checked
  to add and remove the same lines as that delta did, and each hunk's old side to occur once;
- a file the overlay adds: the same bytes, checked absent from the new tree;
- a files/<id>/both/ copy: the head's file with the arm's FORCED line, or the head's file as it is,
  as the round-3 copy was of 3bd920b6's; a whole test function that uses a name the base tree lacks
  and that the named run does not reach is dropped, and dropped.tsv names it with the name.
Each `joinWorker(t, <what>, <done>)` line of a new listener file stands, in a delta's context, for
the `testwait.Receive(t, <what>, <done>)` line it replaced, so a hook placed before that receive
lands right before the join. RELOCATE names the hunks whose trailing context the head replaced, and
CONTEXT the deltas that keep fewer context lines, as their round-3 patch did, each with its reason;
any other hunk that does not apply stops the build rather than lose a hook.
PLANTS adds the plants that are not round-3 arms, each a planted base on the head that wants exit 1
at its text, as unit-wrong-subscription's planted base does (W6's also runs the head as it is): a
patch is applied to the head's files under the same patch rules; a copy of a file is carried as the
round-3 copies are, against its file at 3bd920b6. The env word ENVOY_TEST_GO_OVERLAY=@overlay stands
for the arm's own overlay JSON, which the runner writes at run time; the runner puts that path in
place of @overlay, so a plant reaches the child listener the test builds.

Every check runs before the tree is written. When one fails, the build stays at <out>.staging for
reading and the script exits 1. The log is <out>.build.log."""
import argparse
import collections
import difflib
import hashlib
import os
import re
import shutil
import subprocess
import sys

S = '/legion/scratch/tmp/i8446'
DEFAULT_OLD = f'{S}/r4/ctlrebuild/old'
SHARED_TREE = f'{S}/r4ctl'
TAG = 'refs/tags/preserve/INFRA-8446/'
E = 'packages/envoy/'
L = E + 'cmd/listener/'
BUS = E + 'internal/bus/'
MARKER = 'rebuild-controls.txt'

OLD_HEAD = '3bd920b6ae84f565708dcfc68ed80822b90c9d49'
OLD_MERGE_BASE = '055ea8883d68512432aa89faf5919e96b39781fa'
OLD_JOIN = '74a34f89692e2a9581320efed9597b15ef2b4957'
OLD_SHA256 = {
    'manifest.tsv': '0a6273e3a356aa30ef4b5755feb61dbc93d037c125a98bbaa2fb9d05b7dbeaf8',
    'inputs.tsv': '1dde17eee1301771dd378353b7d35d3d2b851a4dee23bc6f16787e7fcb98222d',
    'carried.tsv': '643c46fed5ace6eb86bfbb950b9677b332895f4dcfcdd4bba71eb9dec147732e',
    'inputs-carried.tsv': 'ccb6bcd55433820ed604c1fe678e5e0e8ff385d4acbe8514200566a81569ac26',
    'forced-run.sh': '84e1ce398e764b2364111643c156d9b4e1d95edcdacac623f4ee67f576dd750a',
}
W6_ID = 'w6-nonlive-unflushed-sub'
CLAIMS = f'{S}/r4/claim-plants'
TESTWAIT = E + 'internal/testwait/'
# facts: (path, text, present) the arm's text or its plant's build rests on at the head; a path that
# ends with / is every non-test Go file of that package.
PLANTS = [
    {'id': W6_ID, 'patch': f'{S}/r4/plants/w6-nonlive-unflushed-sub.patch', 'package': 'cmd/listener',
     'test': 'TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted', 'timeout': '15m', 'guard': 'no-guard', 'env': '-',
     'text': "on the other session's relay subject", 'head_arm': True,
     'facts': [(L + 'relay_socket_test.go', "on the other session's relay subject", True)]},
    {'id': 'claim-closeclient-keeper-stuck', 'patch': f'{CLAIMS}/claim-closeclient-keeper-stuck.patch', 'package': 'internal/bus',
     'test': 'TestARetainedPublishRefusalNamesTheHeaderItsOptionWrote', 'timeout': '3m', 'guard': 'no-guard',
     'env': 'GOFLAGS=-parallel=2', 'head_arm': False,
     'text': 'gave up waiting for the NATS client to close and its stream keeper to end within 10s, once the test had failed',
     'facts': [(BUS + 'keeper_test.go', 'const what = "the NATS client to close and its stream keeper to end"', True),
               (BUS + 'keeper_test.go', 't.Errorf("gave up waiting for %s within %s, once the test had failed", what, testwait.CleanupShare)', True),
               (TESTWAIT, 'const CleanupShare = Margin / 3', True), (TESTWAIT, 'const Margin = margin', True),
               (TESTWAIT, 'const margin = 30 * time.Second', True)]},
    {'id': 'plant274', 'copies': [(E + 'internal/session/known_jetstream.go', f'{S}/controls/plant274/known_jetstream.go'),
                                  (BUS + 'plant_export.go', f'{S}/controls/plant274/plant_export.go')],
     'package': 'cmd/listener', 'test': 'TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet', 'timeout': '3m',
     'guard': 'no-guard', 'env': 'ENVOY_TEST_GO_OVERLAY=@overlay', 'head_arm': False,
     'text': 'gave up waiting for the listener test-machine to log "envoy-listener /v1 open"',
     'facts': [(L + 'startup_test.go', 'listener.WaitForOutput(t, "envoy-listener /v1 open")', True),
               (E + 'internal/cmdtest/cmdtest.go', 'fmt.Sprintf("%s to log %q", p.name, line)', True),
               (BUS, 'func clientOwning(conn *nats.Conn) *Client {', True),
               (BUS, 'func (c *Client) jetStreamWait() time.Duration {', True),
               (BUS, 'func JetStreamOn(conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {', True),
               (BUS, 'PlantedOwningJetStreamWait', False)]},
]

PLAIN = ('final_head', 'merge_base', 'join_old')
TAGGED = ('c413_api_base', 'c413_keep_base', 'b1755_base', 'b1755_head_base', 'c217_late_base', 'c5701_request_base')
TAG_KEYS = [('C-413-routes-api-base-', 'c413_api_base'), ('C-413-routes-keep-base-', 'c413_keep_base'),
            ('1755-restart-mark-head-base-', 'b1755_head_base'), ('1755-restart-mark-base-', 'b1755_base'),
            ('C-217-late-base-', 'c217_late_base'), ('C-5701-request-base-', 'c5701_request_base')]
# In a dry run, the tree a pending base's names are read on: each such base differs from it only in
# a product file (the scope checks below), so its test files declare what that tree's do.
PROVISIONAL = {'c413_api_base': 'merge_base', 'c413_keep_base': 'merge_base', 'c5701_request_base': 'final_head'}
RELOCATE = {
    ('unit-wrong-subscription', 'base', L + 'relay_socket_test.go'):
        "W6 replaced the flushes that followed the subscription-count check with the unsubscribe-and-pong "
        "barrier, so the plant keeps its place right after that check, and its trailing context becomes "
        "the head's lines there",
}
# The delta's context lines, where three would reach past what the round-3 patch anchored on.
CONTEXT = {
    ('1755-restart-mark', L + 'session_relay.go'):
        (1, "the round-3 patch anchored its hooks on apply's first line and on the restart's unlock() alone; "
            "main rewrote apply's doc comment above them"),
}
W7_FILES = (L + 'relay_socket_test.go', L + 'relay_socket_fixture_test.go')
ZZ = L + 'zz_socket_cleanup_control_test.go'
HEADER = ['id', 'arm', 'tree', 'ref', 'package', 'test', 'timeout', 'guard', 'env', 'goflags', 'want', 'text']
INPUTS = ['id', 'arm', 'path', 'tree_sha256', 'copy', 'copy_sha256']
TRANSFORMS = ['id', 'arm', 'path', 'how', 'old_tree', 'old_tree_sha256', 'old_copy_sha256', 'new_tree', 'new_tree_sha256',
              'new_copy_sha256', 'delta_sha256', 'added', 'removed', 'notes']
ARM_ORDER = {'base': 0, 'head-base': 1, 'head': 2}

ap = argparse.ArgumentParser(usage=__doc__.split('\n\n')[1])
ap.add_argument('--repo', required=True)
ap.add_argument('--head', required=True)
ap.add_argument('--merge-base', required=True)
ap.add_argument('--params', required=True)
ap.add_argument('--out', required=True)
ap.add_argument('--old', default=DEFAULT_OLD)
ap.add_argument('--dry-run', action='store_true')
ap.add_argument('--head-worktree')
ap.add_argument('--remote', action='store_true')
A = ap.parse_args()
if A.head_worktree and not A.dry_run:
    sys.exit('--head-worktree needs --dry-run: a working copy is no tree a Job can fetch')
OUT = os.path.realpath(A.out.rstrip('/'))
OLD = os.path.realpath(A.old)
for name, d in (('the shared controls tree', SHARED_TREE), ('--old', OLD), ('--repo', os.path.realpath(A.repo))):
    if OUT == d or OUT.startswith(os.path.realpath(d) + '/'):
        sys.exit(f'--out {OUT} is inside {name} {d}: write a new directory of your own')
if os.path.exists(OUT) and not os.path.exists(os.path.join(OUT, MARKER)):
    sys.exit(f'--out {OUT} exists and is no tree this script wrote')
STAGING, WORK = OUT + '.staging', OUT + '.work'
log = open(OUT + '.build.log', 'w')
problems, blocked = [], []


def say(*a):
    print(*a)
    print(*a, file=log, flush=True)


def problem(msg):
    problems.append(msg)
    say('PROBLEM: ' + msg)


def sha(data):
    return hashlib.sha256(data).hexdigest()


class Git:
    """git -C repo, with one `git cat-file --batch` for every blob read."""

    def __init__(self, repo):
        self.repo = repo
        self.cat = subprocess.Popen(['git', '-C', repo, 'cat-file', '--batch'], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        self.cache = {}

    def run(self, *a, check=True):
        r = subprocess.run(['git', '-C', self.repo, *a], capture_output=True, text=True)
        if check and r.returncode != 0:
            raise SystemExit(f'git {" ".join(a)}: {r.stderr.strip()}')
        return r

    def blob(self, rev):
        if rev not in self.cache:
            self.cat.stdin.write(rev.encode() + b'\n')
            self.cat.stdin.flush()
            head = self.cat.stdout.readline().split()
            data = None
            if len(head) == 3:
                body = self.cat.stdout.read(int(head[2]))
                self.cat.stdout.read(1)
                if head[1] == b'blob':
                    data = body
            self.cache[rev] = data
        return self.cache[rev]

    def is_commit(self, c):
        return re.fullmatch(r'[0-9a-f]{40}', c) is not None and self.run('cat-file', '-e', f'{c}^{{commit}}', check=False).returncode == 0

    def close(self):
        self.cat.stdin.close()
        self.cat.wait()


class GitTree:
    def __init__(self, git, commit):
        self.git, self.commit, self.label, self.listed = git, commit, commit[:12], {}

    def blob(self, path):
        return self.git.blob(f'{self.commit}:{path}')

    def ls(self, d):
        if d not in self.listed:
            self.listed[d] = self.git.run('ls-tree', '--name-only', self.commit, d.rstrip('/') + '/').stdout.splitlines()
        return self.listed[d]


class Worktree:
    def __init__(self, root, commit):
        self.root, self.commit = os.path.realpath(root), 'WORKTREE'
        self.label = f'the working copy {self.root} (on {commit[:12]})'

    def blob(self, path):
        p = os.path.join(self.root, path)
        return open(p, 'rb').read() if os.path.isfile(p) else None

    def ls(self, d):
        full = os.path.join(self.root, d)
        if not os.path.isdir(full):
            return []
        return sorted(f'{d.rstrip("/")}/{n}' for n in os.listdir(full) if os.path.isfile(os.path.join(full, n)))


git = Git(A.repo)

# --- the inputs -------------------------------------------------------------------------------
P = {}
for raw in open(A.params):
    line = raw.split('#', 1)[0].split()
    if line:
        P[line[0]] = line[1:]
for k in PLAIN + TAGGED:
    if k not in P:
        sys.exit(f'{A.params}: no {k}')
F, M, J = P['final_head'][0], P['merge_base'][0], P['join_old'][0]
if F != A.head or M != A.merge_base:
    sys.exit(f'{A.params}: final_head {F} and merge_base {M} are not --head {A.head} and --merge-base {A.merge_base}')
PENDING = {k for k in TAGGED if P[k] == ['pending']}
if PENDING and not A.dry_run:
    sys.exit(f'{A.params}: {" ".join(sorted(PENDING))} pending: only a --dry-run takes a pending base')
want_tags = {
    'c413_api_base': f'C-413-routes-api-base-{M[:12]}', 'c413_keep_base': f'C-413-routes-keep-base-{M[:12]}',
    'b1755_base': f'1755-restart-mark-base-{M[:12]}', 'b1755_head_base': f'1755-restart-mark-head-base-{F[:12]}',
    'c217_late_base': f'C-217-late-base-{M[:12]}-{F[:12]}', 'c5701_request_base': f'C-5701-request-base-{F[:12]}',
}
say(f'mode {"DRY-RUN" if A.dry_run else "FINAL"}; params {os.path.abspath(A.params)}')
for k in PLAIN + TAGGED:
    say(f'  {k}: {" ".join(P[k])}')
for k in PLAIN + tuple(k for k in TAGGED if k not in PENDING):
    if not git.is_commit(P[k][0]):
        sys.exit(f'{k} {P[k][0]!r} is no 40-hex commit of the local clone: fetch it first')
for k in TAGGED:
    if k in PENDING:
        continue
    if len(P[k]) != 2:
        problem(f'{k} names no tag')
    elif P[k][1] != want_tags[k]:
        problem(f'{k}: tag {P[k][1]}, want {want_tags[k]}')

TREES = {'final_head': Worktree(A.head_worktree, F) if A.head_worktree else GitTree(git, F),
         'merge_base': GitTree(git, M), 'join_old': GitTree(git, J)}
for k in TAGGED:
    if k not in PENDING:
        TREES[k] = GitTree(git, P[k][0])
HEAD = TREES['final_head']
say(f'head: {HEAD.label}')


def tree_ref(role):
    """(tree, ref) of the manifest row of an arm on role's tree; None while role is pending."""
    if role in PENDING:
        return None
    if role in PLAIN:
        return TREES[role].commit, TREES[role].commit
    return P[role][0], TAG + P[role][1]


if A.remote:
    refs = [TAG + P[k][1] for k in TAGGED if k not in PENDING and len(P[k]) == 2]
    got = {r: c for c, r in (x.split('\t') for x in git.run('ls-remote', 'origin', 'refs/heads/legion/INFRA-8446', *refs).stdout.splitlines())}
    if got.get('refs/heads/legion/INFRA-8446') != F:
        problem(f'origin legion/INFRA-8446 is {got.get("refs/heads/legion/INFRA-8446")}, not the head {F}')
    for k in TAGGED:
        if k not in PENDING and len(P[k]) == 2 and got.get(TAG + P[k][1]) != P[k][0]:
            problem(f'origin {TAG + P[k][1]} is {got.get(TAG + P[k][1])}, not {P[k][0]}')

# --- the trees ------------------------------------------------------------------------------------
for name, anc in [('the merge base', M), ('join_old', J), ('round 3 head 3bd920b6ae84', OLD_HEAD)]:
    if git.run('merge-base', '--is-ancestor', anc, F, check=False).returncode != 0:
        problem(f'{name} {anc} is not an ancestor of the head {F}')


def parent_of(c):
    return git.run('rev-list', '--parents', '-n', '1', c).stdout.split()[1:]


def changed_paths(a, b):
    return git.run('diff', '--name-only', a, b).stdout.split()


def diff_lines(a, b, path):
    d = git.run('diff', '-U0', a, b, '--', path).stdout.splitlines()
    return ([x[1:] for x in d if x.startswith('-') and not x.startswith('---')],
            [x[1:] for x in d if x.startswith('+') and not x.startswith('+++')])


def scope(key, c, parent, paths):
    if parent_of(c) != [parent]:
        problem(f'{key} {c[:12]}: parent {parent_of(c)}, want [{parent[:12]}]')
    got = changed_paths(parent, c)
    if not got or not set(got) <= set(paths):
        problem(f'{key} {c[:12]}: changes {got} against {parent[:12]}, want only {paths}')


def without_size_verdict(src):
    """(async.go without the window request's size verdict, the lines removed): its sizeErr read and
    the if that returns it go, and the deadline check between them stays; None where it has none."""
    lines = src.splitlines(keepends=True)
    start = next((i for i, x in enumerate(lines) if x.startswith('func (w *window) request(')), None)
    if start is None:
        return None
    end = next(i for i in range(start, len(lines)) if lines[i] == '}\n')
    cut, i = [], start
    while i < end:
        s = lines[i].strip()
        if s == 'sizeErr := w.checkPayload(msg)':
            cut.append(i)
        elif s == 'if sizeErr != nil {':
            indent = lines[i][:len(lines[i]) - len(lines[i].lstrip())]
            while lines[i] != indent + '}\n':
                cut.append(i)
                i += 1
            cut.append(i)
        i += 1
    if not cut:
        return None
    return ''.join(x for k, x in enumerate(lines) if k not in cut), [lines[k].strip() for k in cut]


for key in ('c413_api_base', 'c413_keep_base'):
    if key in PENDING:
        continue
    c = P[key][0]
    scope(key, c, M, [L + 'api.go'])
    minus, plus = diff_lines(M, c, L + 'api.go')
    calls = [x for x in minus if 'refuseTooLargeToPublish(' in x]
    if len(calls) != 2 or any('refuseTooLargeToPublish' in x for x in plus):
        problem(f'{key}: the diff removes {len(calls)} refuseTooLargeToPublish calls (want 2) and adds {plus}')
for key, parent in (('b1755_base', M), ('b1755_head_base', F)):
    if key in PENDING:
        continue
    c = P[key][0]
    scope(key, c, parent, [L + 'session_relay.go'])
    minus, plus = diff_lines(parent, c, L + 'session_relay.go')
    if sorted(x.strip() for x in minus) != ['unlock()', 'unlock()'] or sorted(x.strip() for x in plus) != ['unlock()', 'unlock()']:
        problem(f'{key}: the diff is not the two unlock() lines moved above their restartedAt.Store: -{minus} +{plus}')
if 'c217_late_base' not in PENDING:
    c = P['c217_late_base'][0]
    scope('c217_late_base', c, M, [L + 'rig_helpers_test.go', L + 'session_relay_reply_session_test.go'])
    if git.blob(f'{c}:{L}rig_helpers_test.go') != HEAD.blob(L + 'rig_helpers_test.go'):
        problem("c217_late_base: rig_helpers_test.go is not the head's")
    if git.blob(f'{c}:{L}session_relay_reply_session_test.go') == HEAD.blob(L + 'session_relay_reply_session_test.go'):
        problem("c217_late_base: session_relay_reply_session_test.go is the head's, with no loop cut back")
if 'c5701_request_base' not in PENDING:
    c = P['c5701_request_base'][0]
    scope('c5701_request_base', c, F, [BUS + 'async.go'])
    want = without_size_verdict(HEAD.blob(BUS + 'async.go').decode())
    if want is None:
        problem("c5701_request_base: the head's window request holds no sizeErr verdict this check knows")
    elif git.blob(f'{c}:{BUS}async.go') != want[0].encode():
        problem(f"c5701_request_base: its async.go is not the head's with exactly the window request's size verdict removed {want[1]}")
    else:
        say(f"[c5701_request_base] async.go is the head's less exactly the window request's size verdict {want[1]}; its deadline check stays")

# --- the round-3 tree -------------------------------------------------------------------------
for name, want in OLD_SHA256.items():
    got = sha(open(os.path.join(OLD, name), 'rb').read())
    if got != want:
        sys.exit(f'{OLD}/{name} sha256 {got}, not the round-3 tree\'s {want}')
if open(os.path.join(OLD, 'final-head.txt')).read().strip() != OLD_HEAD:
    sys.exit(f'{OLD}/final-head.txt does not name {OLD_HEAD}')


def table(name):
    lines = open(os.path.join(OLD, name)).read().splitlines()
    return [x.split('\t') for x in lines[1:]]


old_rows = [r[:12] for r in table('manifest.tsv')] + [r[:12] for r in table('carried.tsv')]
old_inputs = collections.defaultdict(list)
for r in table('inputs.tsv') + table('inputs-carried.tsv'):
    old_inputs[(r[0], r[1])].append(r[2:])
old_tree_of = {(r[0], r[1]): r[2] for r in old_rows}
for (cid, arm), rows in old_inputs.items():
    tree = GitTree(git, old_tree_of[(cid, arm)])
    for path, tree_sha, copy, copy_sha in rows:
        data = open(os.path.join(OLD, copy), 'rb').read()
        if sha(data) != copy_sha:
            problem(f'round 3 {cid} {arm}: {copy} sha256 {sha(data)}, inputs say {copy_sha}')
        src = tree.blob(path)
        if (src is None) != (tree_sha == 'absent') or (src is not None and sha(src) != tree_sha):
            problem(f'round 3 {cid} {arm}: {path} at {tree.label} is not the file its inputs name ({tree_sha})')
say(f'round 3 tree {OLD}: {len(old_rows)} arms, {sum(len(v) for v in old_inputs.values())} overlay copies, each copy and tree file at its recorded sha256')


def role_of(row):
    if row[3].startswith(TAG):
        tag = row[3][len(TAG):]
        for prefix, key in TAG_KEYS:
            if tag.startswith(prefix):
                return key
        raise SystemExit(f'round 3 {row[0]} {row[1]}: ref {row[3]} names no base this script knows')
    return {OLD_HEAD: 'final_head', OLD_MERGE_BASE: 'merge_base', OLD_JOIN: 'join_old'}[row[2]]


# --- Go reading, for the names a base tree lacks ---------------------------------------------------
LITERAL = re.compile(r'//[^\n]*|/\*.*?\*/|"(?:\\.|[^"\\\n])*"|\'(?:\\.|[^\'\\\n])*\'|`[^`]*`', re.S)
GOOS = {'aix', 'android', 'darwin', 'dragonfly', 'freebsd', 'hurd', 'illumos', 'ios', 'js', 'linux', 'nacl', 'netbsd',
        'openbsd', 'plan9', 'solaris', 'wasip1', 'windows', 'zos'}
GOARCH = {'386', 'amd64', 'arm', 'arm64', 'loong64', 'mips', 'mipsle', 'mips64', 'mips64le', 'ppc64', 'ppc64le', 'riscv64',
          's390x', 'wasm'}


def blank(text):
    """text with each comment and string or rune literal blanked, its newlines kept."""
    def keep(m):
        s = m.group(0)
        inner = re.sub(r'[^\n]', ' ', s)
        return s[0] + inner[1:-1] + s[-1] if s[0] in '"\'`' else inner
    return LITERAL.sub(keep, text)


def constraint_holds(expr):
    tokens = re.findall(r'\(|\)|!|&&|\|\||[\w.]+', expr)
    pos = [0]

    def atom():
        t = tokens[pos[0]]
        pos[0] += 1
        if t == '!':
            return not atom()
        if t == '(':
            v = either()
            pos[0] += 1
            return v
        return t in ('linux', 'unix', 'amd64', 'gc', 'cgo') or re.fullmatch(r'go1\.\d+', t) is not None

    def both():
        v = atom()
        while pos[0] < len(tokens) and tokens[pos[0]] == '&&':
            pos[0] += 1
            v = atom() and v
        return v

    def either():
        v = both()
        while pos[0] < len(tokens) and tokens[pos[0]] == '||':
            pos[0] += 1
            v = both() or v
        return v
    return either()


def builds(name, text):
    parts = name[:-3].split('_')
    if parts[-1] == 'test':
        parts = parts[:-1]
    if len(parts) >= 3 and parts[-1] in GOARCH and parts[-2] in GOOS:
        return parts[-2] == 'linux' and parts[-1] == 'amd64'
    if len(parts) >= 2 and parts[-1] in GOOS:
        return parts[-1] == 'linux'
    if len(parts) >= 2 and parts[-1] in GOARCH:
        return parts[-1] == 'amd64'
    head = text.split('\npackage ', 1)[0]
    m = re.search(r'^//go:build (.+)$', head, re.M)
    return constraint_holds(m[1]) if m else True


def decls(btext):
    """(top-level names, method and field names) declared in one file's blanked text."""
    top, member = set(), set()
    lines = btext.split('\n')
    i = 0
    while i < len(lines):
        line = lines[i]
        m = re.match(r'func\s+(\w+)\s*[\[(]', line)
        if m:
            top.add(m[1])
        m = re.match(r'func\s*\([^)]*\)\s*(\w+)\s*[\[(]', line)
        if m:
            member.add(m[1])
        m = re.match(r'(type|var|const)\s*\(\s*$', line)
        if m:
            depth, i = 0, i + 1
            while i < len(lines) and not (depth == 0 and lines[i].startswith(')')):
                if depth == 0:
                    mm = re.match(r'\s+(\w+(?:\s*,\s*\w+)*)', lines[i])
                    if mm:
                        top.update(x.strip() for x in mm[1].split(','))
                depth += lines[i].count('{') + lines[i].count('(') - lines[i].count('}') - lines[i].count(')')
                i += 1
        else:
            m = re.match(r'(?:type|var|const)\s+(\w+(?:\s*,\s*\w+)*)', line)
            if m:
                top.update(x.strip() for x in m[1].split(','))
        i += 1
    for m in re.finditer(r'\bstruct\s*\{', btext):
        depth, j = 1, m.end()
        start = j
        while depth and j < len(btext):
            depth += {'{': 1, '}': -1}.get(btext[j], 0)
            j += 1
        inner, depth = btext[start:j - 1], 0
        for line in inner.split('\n'):
            if depth == 0:
                mm = re.match(r'\s*(\w+(?:\s*,\s*\w+)*)\s+[^\s=:]', line)
                if mm:
                    member.update(x.strip() for x in mm[1].split(','))
                else:
                    mm = re.match(r'\s*\*?(?:\w+\.)?(\w+)\s*$', line)
                    if mm:
                        member.add(mm[1])
            depth += line.count('{') - line.count('}')
    return top, member


file_cache = {}


def file_facts(tree, path):
    key = (id(tree), path)
    if key not in file_cache:
        raw = tree.blob(path)
        facts = None
        if raw is not None:
            text = raw.decode('utf-8', 'replace')
            b = blank(text)
            clause = re.search(r'^package\s+(\w+)', b, re.M)
            if builds(os.path.basename(path), text) and clause:
                facts = (clause[1], *decls(b), b)
        file_cache[key] = facts
    return file_cache[key]


def package_names(tree, d, exclude, clauses, tests=True):
    top, member = set(), set()
    for p in tree.ls(d):
        if not p.endswith('.go') or p in exclude or (not tests and p.endswith('_test.go')):
            continue
        facts = file_facts(tree, p)
        if facts and facts[0] in clauses:
            top |= facts[1]
            member |= facts[2]
    return top, member


def modules(tree):
    work = tree.blob('go.work').decode()
    block = re.search(r'^use\s*\((.*?)^\)', work, re.M | re.S)
    dirs = block[1].split() if block else re.findall(r'^use\s+(\S+)', work, re.M)
    out = []
    for d in dirs:
        d = os.path.normpath(d)
        mod = re.search(r'^module\s+(\S+)', (tree.blob(f'{d}/go.mod') or b'').decode(), re.M)
        if mod:
            out.append((mod[1], d))
    return sorted(out, key=lambda x: -len(x[0]))


def import_specs(text):
    """[(name or None, path)] of a Go file's imports."""
    specs = []
    for block in re.findall(r'^import\s*\((.*?)^\)', text, re.M | re.S):
        specs += re.findall(r'^\s*(?:(\w+|\.|_)\s+)?"([^"]+)"', block, re.M)
    specs += re.findall(r'^import\s+(?:(\w+|\.|_)\s+)?"([^"]+)"', text, re.M)
    return [(n or None, p) for n, p in specs]


def func_spans(raw_lines, blines):
    spans = []
    for i, line in enumerate(blines):
        m = re.match(r'func\s*(\([^)]*\)\s*)?(\w+)', line)
        if not m:
            continue
        depth, opened, j = 0, False, i
        for j in range(i, len(blines)):
            depth += blines[j].count('{') - blines[j].count('}')
            opened = opened or '{' in blines[j]
            if opened and depth == 0:
                break
        start = i
        while start > 0 and raw_lines[start - 1].startswith('//'):
            start -= 1
        spans.append({'name': m[2], 'recv': bool(m[1]), 'line': i, 'start': start, 'end': j})
    return spans


PLAIN_REF = re.compile(r'(?<![\w.])([A-Za-z_]\w*)\b')
MEMBER_REF = re.compile(r'\.([A-Za-z_]\w*)\b|(?<![\w.])([A-Za-z_]\w*)\s*:(?!=)')
SELECTOR = re.compile(r'(?<![\w.])([A-Za-z_]\w*)\.([A-Za-z_]\w*)\b')


def drop_unreached(cid, test, copies, base, base_label):
    """Drops from copies (lists [path, bytes]) each whole test function that uses a name the base
    tree lacks and that the named run does not reach; returns [(path, function, names)]."""
    d = os.path.dirname(copies[0][0])
    exclude = {p for p, _ in copies}
    texts = {p: data.decode() for p, data in copies}
    clause = re.search(r'^package\s+(\w+)', blank(texts[copies[0][0]]), re.M)[1]
    clauses = {clause, clause.removesuffix('_test')}
    head_top, head_member = package_names(HEAD, d, exclude, clauses)
    base_top, base_member = package_names(base, d, exclude, clauses)
    copy_top, copy_member = set(), set()
    for p in texts:
        t, m = decls(blank(texts[p]))
        copy_top |= t
        copy_member |= m
    missing_top = head_top - base_top - copy_top - {'_'}
    missing_member = head_member - base_member - copy_member - {'_'}
    # A member name is not tied to one type. A selector the base already writes resolves there,
    # perhaps on a type from another package, so only a member name the base never selects counts.
    for p in base.ls(d):
        facts = file_facts(base, p) if p.endswith('.go') and p not in exclude else None
        if facts and facts[0] in clauses:
            missing_member -= {m[1] for m in re.finditer(r'\.(\w+)\b', facts[3])}
            missing_member -= {m[1] for m in re.finditer(r'(?<![\w.])(\w+)\s*:(?!=)', facts[3])}
    dups = (copy_top & base_top) - {'init', '_'}
    if dups:
        problem(f'{cid}: the copy declares {sorted(dups)}, which {base_label} declares in another file of {d}')
    # The copy replaces the base's own file, so what only that file declared must not be used by
    # the base's other files.
    lost_top, lost_member = set(), set()
    for p in texts:
        facts = file_facts(base, p)
        if facts and facts[0] in clauses:
            lost_top |= facts[1]
            lost_member |= facts[2]
    lost_top -= copy_top | base_top
    lost_member -= copy_member | base_member
    for p in base.ls(d):
        facts = file_facts(base, p) if p.endswith('.go') and p not in exclude else None
        if not facts or facts[0] not in clauses:
            continue
        used = {m[1] for m in PLAIN_REF.finditer(facts[3]) if m[1] in lost_top}
        used |= {'.' + m[1] for m in re.finditer(r'\.(\w+)\b', facts[3]) if m[1] in lost_member}
        if used:
            problem(f'{cid}: {base_label}\'s {p} uses {sorted(used)}, which only its copy-replaced file declares')
    say(f'[{cid}] names only {base_label}\'s replaced file declares: top {sorted(lost_top)}, members {sorted(lost_member)}')
    mods = modules(HEAD)
    selectors = {}
    for p in texts:
        for name, path in import_specs(texts[p]):
            mod = next(((mp, md) for mp, md in mods if path == mp or path.startswith(mp + '/')), None)
            if mod is None or name in ('.', '_'):
                continue
            pd = mod[1] + path[len(mod[0]):]
            pkg = next((f[0] for f in (file_facts(HEAD, x) for x in HEAD.ls(pd) if x.endswith('.go') and not x.endswith('_test.go')) if f), None)
            if pkg is None:
                continue
            ht, hm = package_names(HEAD, pd, set(), {pkg}, tests=False)
            bt, bm = package_names(base, pd, set(), {pkg}, tests=False)
            gone = {x for x in (ht - bt) | (hm - bm) if x[:1].isupper()}
            if gone:
                selectors[name or pkg] = gone
    say(f'[{cid}] names {HEAD.label} declares in {d} and {base_label} does not: top {sorted(missing_top)}, members '
        f'{sorted(missing_member)}, imported {dict((k, sorted(v)) for k, v in selectors.items())}')
    if not (missing_top or missing_member or selectors):
        return []

    def uses(btext):
        got = {m[1] for m in PLAIN_REF.finditer(btext) if m[1] in missing_top}
        got |= {'.' + (m[1] or m[2]) for m in MEMBER_REF.finditer(btext) if (m[1] or m[2]) in missing_member}
        got |= {f'{m[1]}.{m[2]}' for m in SELECTOR.finditer(btext) if m[2] in selectors.get(m[1], ())}
        return got

    funcs = []
    for p in texts:
        raw_lines = texts[p].split('\n')
        blines = blank(texts[p]).split('\n')
        spans = func_spans(raw_lines, blines)
        inside = set()
        for s in spans:
            s['path'], s['body'] = p, '\n'.join(blines[s['line']:s['end'] + 1])
            s['uses'] = uses(s['body'])
            inside.update(range(s['start'], s['end'] + 1))
            funcs.append(s)
        outside = '\n'.join(x for k, x in enumerate(blines) if k not in inside)
        if uses(outside):
            problem(f'{cid}: {p} uses {sorted(uses(outside))} outside any function, which {base_label} lacks')
    plain = collections.defaultdict(list)
    methods = collections.defaultdict(list)
    for s in funcs:
        (methods if s['recv'] else plain)[s['name']].append(s)
    reach = [s for s in plain.get(test, [])]
    seen = {id(s) for s in reach}
    for p in texts:
        blines = blank(texts[p]).split('\n')
        inside = set()
        for s in funcs:
            if s['path'] == p:
                inside.update(range(s['start'], s['end'] + 1))
        package_level = '\n'.join(x for k, x in enumerate(blines) if k not in inside)
        for m in PLAIN_REF.finditer(package_level):
            for s in plain.get(m[1], []):
                if id(s) not in seen:
                    seen.add(id(s))
                    reach.append(s)
    k = 0
    while k < len(reach):
        body = reach[k]['body']
        k += 1
        for m in PLAIN_REF.finditer(body):
            for s in plain.get(m[1], []):
                if id(s) not in seen:
                    seen.add(id(s))
                    reach.append(s)
        for m in re.finditer(r'\.(\w+)\b', body):
            for s in methods.get(m[1], []):
                if id(s) not in seen:
                    seen.add(id(s))
                    reach.append(s)
    drops = []
    for s in funcs:
        if not s['uses']:
            continue
        raw_sig = texts[s['path']].split('\n')[s['line']]
        if id(s) in seen:
            problem(f'{cid}: {s["name"]}, which the run of {test} reaches, uses {sorted(s["uses"])}, which {base_label} lacks: '
                    'the architect decides, or the base becomes a buildable commit on the head')
        elif s['recv'] or not re.fullmatch(rf'func {s["name"]}\(t \*testing\.T\) {{', raw_sig) or not s['name'].startswith('Test') \
                or s['name'] == 'TestMain':
            problem(f'{cid}: {s["name"]} uses {sorted(s["uses"])}, which {base_label} lacks, and is no whole test function')
        elif any(re.search(rf'(?<![\w.]){s["name"]}\b', o['body']) for o in funcs if o is not s):
            problem(f'{cid}: {s["name"]} uses {sorted(s["uses"])}, which {base_label} lacks, and another function names it')
        else:
            drops.append(s)
    for p in texts:
        mine = sorted((s for s in drops if s['path'] == p), key=lambda s: -s['start'])
        if not mine:
            continue
        lines = texts[p].split('\n')
        before_imports = blank(texts[p])
        for s in mine:
            start, end = s['start'], s['end']
            if start > 0 and lines[start - 1] == '' and end + 1 < len(lines) and lines[end + 1] == '':
                end += 1
            s['removed'] = [x + '\n' for x in lines[start:end + 1]]
            del lines[start:end + 1]
        after = '\n'.join(lines)
        for name, path in import_specs(texts[p]):
            alias = name or path.rstrip('/').split('/')[-1]
            if re.fullmatch(r'v\d+', alias):
                alias = path.rstrip('/').split('/')[-2]
            alias = re.sub(r'\.v\d+$|\.go$|^go-', '', alias)
            pat = rf'(?<![\w.]){re.escape(alias)}\.'
            if name not in ('.', '_') and re.search(pat, before_imports) and not re.search(pat, blank(after)):
                problem(f'{cid}: dropping {[s["name"] for s in mine]} from {p} leaves its import "{path}" unused')
        texts[p] = after
    for c in copies:
        c[1] = texts[c[0]].encode()
    return [(s['path'], s['name'], sorted(s['uses']), s['removed']) for s in drops]


# --- deltas -------------------------------------------------------------------------------------
def lines_of(data, what):
    text = data.decode('utf-8')
    if text and not text.endswith('\n'):
        problem(f'{what} does not end with a newline')
    return text.splitlines(keepends=True)


def rng(start, stop):
    length, first = stop - start, start + 1
    if length == 1:
        return f'{first}'
    return f'{first - 1 if length == 0 else first},{length}'


def unified(a, b, path, n=3):
    out = [f'--- a/{path}\n', f'+++ b/{path}\n']
    for group in difflib.SequenceMatcher(None, a, b, autojunk=False).get_grouped_opcodes(n):
        out.append(f'@@ -{rng(group[0][1], group[-1][2])} +{rng(group[0][3], group[-1][4])} @@\n')
        for tag, a1, a2, b1, b2 in group:
            if tag == 'equal':
                out += [' ' + x for x in a[a1:a2]]
                continue
            if tag in ('replace', 'delete'):
                out += ['-' + x for x in a[a1:a2]]
            if tag in ('replace', 'insert'):
                out += ['+' + x for x in b[b1:b2]]
    return ''.join(out)


def changes(a, b):
    minus, plus = collections.Counter(), collections.Counter()
    for tag, a1, a2, b1, b2 in difflib.SequenceMatcher(None, a, b, autojunk=False).get_opcodes():
        if tag in ('replace', 'delete'):
            minus.update(a[a1:a2])
        if tag in ('replace', 'insert'):
            plus.update(b[b1:b2])
    return minus, plus


def hunks(delta):
    """(the header lines before the first hunk, [[hunk header, body lines]]) of a unified diff."""
    lines = delta.splitlines(keepends=True)
    first = next(i for i, x in enumerate(lines) if x.startswith('@@'))
    hs = []
    for line in lines[first:]:
        if line.startswith('@@'):
            hs.append([line, []])
        else:
            hs[-1][1].append(line)
    return lines[:first], hs


def at(seq, lines):
    return [p for p in range(len(lines) - len(seq) + 1) if lines[p] == seq[0] and lines[p:p + len(seq)] == seq] if seq else []


def relocate(delta, failed, new_lines):
    head, hs = hunks(delta)
    moved = []
    for k in failed:
        body = hs[k - 1][1]
        i = 0
        while i < len(body) and body[i][0] == ' ':
            i += 1
        j = len(body)
        while j > i and body[j - 1][0] == ' ':
            j -= 1
        lead, trail = [x[1:] for x in body[:i]], body[j:]
        if not lead or any(x[0] == '-' for x in body[i:j]):
            return None, f'hunk #{k} removes lines or has no leading context'
        found = at(lead, new_lines)
        if len(found) != 1:
            return None, f'hunk #{k}: its leading context occurs {len(found)} times in the new file'
        p = found[0] + len(lead)
        new_trail = new_lines[p:p + len(trail)]
        if len(new_trail) != len(trail):
            return None, f'hunk #{k}: the new file ends inside its trailing context'
        hs[k - 1][1] = body[:j] + [' ' + x for x in new_trail]
        moved.append(f'hunk #{k} keeps its leading context; trailing context {[x[1:].strip() for x in trail]} '
                     f'becomes {[x.strip() for x in new_trail]}')
    return ''.join(head + [h + ''.join(b) for h, b in hs]), '; '.join(moved)


def gnu_patch(work, pfile, dry):
    argv = ['patch', '-p1', '-F0', '-N', '--no-backup-if-mismatch', '-r', '-', '-d', work, '-i', pfile]
    if dry:
        argv.insert(1, '--dry-run')
    return subprocess.run(argv, capture_output=True, text=True, stdin=subprocess.DEVNULL)


def carry(cid, arm, path, delta, new_src, notes, name):
    """new_src with delta applied by GNU patch (-F0 -N), after a --dry-run; None, with a problem,
    where it does not apply cleanly to one place."""
    work = os.path.join(WORK, cid, arm)
    os.makedirs(os.path.dirname(os.path.join(work, path)), exist_ok=True)
    open(os.path.join(work, path), 'wb').write(new_src)
    pfile = os.path.join(work, os.path.basename(path) + f'.{name}.patch')
    new_lines = new_src.decode().splitlines(keepends=True)
    for attempt in (1, 2):
        open(pfile, 'w').write(delta)
        r = gnu_patch(work, pfile, True)
        out = (r.stdout + r.stderr).strip()
        say(f'[{cid} {arm}] patch --dry-run {os.path.relpath(pfile, WORK)}: exit {r.returncode}')
        for line in out.split('\n'):
            say('    ' + line)
        if r.returncode == 0 and 'fuzz' not in out:
            break
        failed = [int(x) for x in re.findall(r'Hunk #(\d+) FAILED', out)]
        rule = RELOCATE.get((cid, arm, path))
        if attempt == 2 or rule is None or not failed:
            problem(f'{cid} {arm}: the hooks of {path} do not apply to the new tree file '
                    f'({out.splitlines()[-1] if out else "no output"}): the build stops rather than lose a hook')
            return None
        delta, how = relocate(delta, failed, new_lines)
        if delta is None:
            problem(f'{cid} {arm}: {path}: RELOCATE cannot move its hunks: {how}')
            return None
        notes.append(f'relocated ({rule}): {how}')
        say(f'[{cid} {arm}] relocated: {how}')
    for k, (_, body) in enumerate(hunks(delta)[1], 1):
        old_side = [x[1:] for x in body if x[0] in ' -']
        if len(at(old_side, new_lines)) != 1:
            problem(f'{cid} {arm}: hunk #{k} of {path} matches {len(at(old_side, new_lines))} places in the new file, want 1')
            return None
    r = gnu_patch(work, pfile, False)
    out = (r.stdout + r.stderr).strip()
    if r.returncode != 0 or 'fuzz' in out:
        problem(f'{cid} {arm}: {path}: the patch passed its --dry-run and then failed: {out}')
        return None
    offsets = re.findall(r'Hunk #\d+ succeeded at \d+ \(offset -?\d+ lines?\)', out)
    if offsets:
        notes.append('; '.join(offsets))
    return open(os.path.join(work, path), 'rb').read(), sha(delta.encode())


JOIN = re.compile(r'^(\s*)joinWorker\(t, ("(?:[^"\\]|\\.)*"), (\w+)\)\n$')


def transplant(cid, arm, path, old_src, old_copy, new_src, notes):
    """old_copy's delta against old_src carried onto new_src; (copy, delta sha) or None."""
    a, b, n = (lines_of(x, f'{cid} {arm} {path}') for x in (old_src, old_copy, new_src))
    if path in W7_FILES:
        joins = {f'{g[1]}testwait.Receive(t, {g[2]}, {g[3]})\n': x for x in n if (g := JOIN.match(x))}
        for old, new in joins.items():
            if a.count(old) != b.count(old):
                problem(f'{cid} {arm}: the round-3 hooks of {path} change the join line {old.strip()!r}')
                return None
            if a.count(old):
                a = [new if x == old else x for x in a]
                b = [new if x == old else x for x in b]
                notes.append(f'context {old.strip()!r} read as {new.strip()!r} ({a.count(new)}x)')
    n_context, why = CONTEXT.get((cid, path), (3, None))
    if why:
        notes.append(f'{n_context} context line(s): {why}')
    got = carry(cid, arm, path, unified(a, b, path, n_context), new_src, notes, 'delta')
    if got is None:
        return None
    copy, delta_sha = got
    if changes(old_src.decode().splitlines(keepends=True), old_copy.decode().splitlines(keepends=True)) != \
            changes(n, copy.decode().splitlines(keepends=True)):
        problem(f'{cid} {arm}: the new copy of {path} does not add and remove exactly the round-3 copy\'s lines')
        return None
    if path in W7_FILES and any(JOIN.match(x) for x in n):
        c = copy.decode().splitlines(keepends=True)
        for i, x in enumerate(c):
            if x.lstrip().startswith('socketCleanupJoin(') and not (i + 1 < len(c) and JOIN.match(c[i + 1])):
                problem(f'{cid} {arm}: {path}:{i + 1}: {x.strip()} is not right before a joinWorker call')
                return None
    return copy, delta_sha


def forced_insert(cid, data, test):
    head = f'func {test}(t *testing.T) {{\n'.encode()
    if data is None or data.count(head) != 1:
        problem(f'{cid}: the file does not declare {test} once')
        return None
    i = data.index(head) + len(head)
    return data[:i] + f'\tt.Log("FORCED {cid}")\n'.encode() + data[i:]


# --- the arms -----------------------------------------------------------------------------------
shutil.rmtree(STAGING, ignore_errors=True)
shutil.rmtree(WORK, ignore_errors=True)
os.makedirs(STAGING)
os.makedirs(WORK)
manifest, inputs, transforms, dropped = [], [], [], []


def emit(cid, old, tree, ref, files, want=None, text=None):
    """files: [(path, tree bytes or None, copy bytes, key)]; key names the copy's directory."""
    row = [cid, old[1], tree, ref, *old[4:10], old[10] if want is None else str(want), old[11] if text is None else text]
    for path, tree_bytes, copy_bytes, key in files:
        rel = f'files/{cid}/{key}/{path}'
        dst = os.path.join(STAGING, rel)
        if os.path.exists(dst):
            if open(dst, 'rb').read() != copy_bytes:
                problem(f'{cid}: two different copies of {rel}')
        else:
            os.makedirs(os.path.dirname(dst), exist_ok=True)
            open(dst, 'wb').write(copy_bytes)
        inputs.append([cid, old[1], path, sha(tree_bytes) if tree_bytes is not None else 'absent', rel, sha(copy_bytes)])
    manifest.append(row)


def block(cid, arm, why):
    blocked.append([cid, arm, why])
    say(f'[{cid} {arm}] BLOCKED: {why}')


def transform(cid, arm, path, how, old_tree, old_src, old_copy, new_tree, new_src, new_copy, delta_sha, notes):
    def h(x):
        return sha(x) if x is not None else 'absent'
    minus, plus = changes((new_src or b'').decode().splitlines(keepends=True), new_copy.decode().splitlines(keepends=True))
    transforms.append([cid, arm, path, how, old_tree, h(old_src), h(old_copy), new_tree, h(new_src), h(new_copy), delta_sha or '-',
                       str(sum(plus.values())), str(sum(minus.values())), ' | '.join(notes) or '-'])


ids, arms_of = [], collections.defaultdict(list)
for r in old_rows:
    if r[0] not in ids:
        ids.append(r[0])
    arms_of[r[0]].append(r)
for cid in ids:
    arms = sorted(arms_of[cid], key=lambda r: ARM_ORDER[r[1]])
    rows = {r[1]: old_inputs.get((cid, r[1]), []) for r in arms}
    if any('/both/' in x[2] for v in rows.values() for x in v):
        base, head = next(r for r in arms if r[1] == 'base'), next(r for r in arms if r[1] == 'head')
        if sorted((x[0], x[2], x[3]) for x in rows['base']) != sorted((x[0], x[2], x[3]) for x in rows['head']):
            problem(f'round 3 {cid}: its base and head arms do not run the same both/ copies')
            continue
        test, brole = head[5], role_of(base)
        base_tree = TREES.get(brole)
        copies, kinds, ok = [], {}, True
        for path, tree_sha, copy, copy_sha in rows['head']:
            old_copy = open(os.path.join(OLD, copy), 'rb').read()
            old_head = git.blob(f'{OLD_HEAD}:{path}')
            base_absent = next(x[1] for x in rows['base'] if x[0] == path) == 'absent'
            if tree_sha == 'absent' and base_absent:
                kinds[path], new = 'added file, byte-identical', old_copy
                for role, t in (('final_head', HEAD), (brole, base_tree)):
                    if t is not None and t.blob(path) is not None:
                        problem(f'{cid}: {t.label} ({role}) holds {path}, which the overlay adds')
                        ok = False
            elif old_copy == old_head:
                kinds[path], new = "the head's file", HEAD.blob(path)
            elif old_copy == forced_insert(cid, old_head, test):
                kinds[path], new = "the head's file with its FORCED line", forced_insert(cid, HEAD.blob(path), test)
            else:
                problem(f"round 3 {cid}: {copy} is neither 3bd920b6's file, nor it with the FORCED line, nor an added file")
                ok = False
                continue
            if new is None:
                problem(f'{cid}: the head holds no {path}')
                ok = False
                continue
            copies.append([path, new])
        if not ok:
            continue
        check_tree, label = base_tree, None
        if check_tree is None:
            check_tree = TREES[PROVISIONAL[brole]]
            label = f'{check_tree.label} ({PROVISIONAL[brole]}, standing in while {brole} is pending)'
        changed = [c for c in copies if not kinds[c[0]].startswith('added')]
        drops = drop_unreached(cid, test, changed, check_tree, label or check_tree.label) if changed else []
        for p, fn, names, _ in drops:
            dropped.append([cid, p, fn, ' '.join(names), label or check_tree.label,
                            f'a whole test function that uses names {check_tree.label} lacks; the run of {test} does not reach it'])
            say(f'[{cid}] dropped {fn} from {p}: it uses {names}')
        for path, new in copies:
            head_src = HEAD.blob(path)
            notes = [kinds[path]] + [f'dropped {fn}' for p, fn, _, _ in drops if p == path]
            if label:
                notes.append(f'names read on {label}')
            if not kinds[path].startswith('added'):
                minus, plus = changes(head_src.decode().splitlines(keepends=True), new.decode().splitlines(keepends=True))
                forced = [f'\tt.Log("FORCED {cid}")\n'] if 'FORCED' in kinds[path] else []
                removed = collections.Counter(x for p, _, _, lines in drops if p == path for x in lines)
                if plus != collections.Counter(forced) or minus != removed:
                    problem(f"{cid}: the copy of {path} differs from the head's file by more than its FORCED line and dropped functions")
            transform(cid, 'both', path, 'both/: ' + kinds[path], OLD_HEAD, git.blob(f'{OLD_HEAD}:{path}'),
                      open(os.path.join(OLD, next(x[2] for x in rows['head'] if x[0] == path)), 'rb').read(),
                      HEAD.commit, head_src, new, None, notes)
        for r, role in ((base, brole), (head, 'final_head')):
            tr = tree_ref(role)
            if tr is None:
                block(cid, r[1], f'{role} is pending; its both/ copy is built from the head')
                continue
            emit(cid, r, *tr, [(p, TREES[role].blob(p), new, 'both') for p, new in copies])
        continue
    for r in arms:
        arm, role = r[1], role_of(r)
        tr = tree_ref(role)
        if tr is None:
            block(cid, arm, f'{role} is pending')
            continue
        new_tree, old_tree = TREES[role], GitTree(git, r[2])
        files, ok = [], True
        for path, tree_sha, copy, copy_sha in rows[arm]:
            old_copy = open(os.path.join(OLD, copy), 'rb').read()
            new_src, notes = new_tree.blob(path), []
            if tree_sha == 'absent':
                if new_src is not None:
                    problem(f'{cid} {arm}: {new_tree.label} holds {path}, which the overlay adds')
                    ok = False
                    continue
                files.append((path, None, old_copy, arm))
                transform(cid, arm, path, 'added file, byte-identical', r[2], None, old_copy, new_tree.commit, None, old_copy, None, [])
                continue
            old_src = old_tree.blob(path)
            if new_src is None:
                problem(f'{cid} {arm}: {new_tree.label} holds no {path}')
                ok = False
                continue
            if new_src == old_src:
                files.append((path, new_src, old_copy, arm))
                transform(cid, arm, path, 'tree file unchanged: the round-3 copy', r[2], old_src, old_copy, new_tree.commit, new_src,
                          old_copy, None, [])
                continue
            got = transplant(cid, arm, path, old_src, old_copy, new_src, notes)
            if got is None:
                ok = False
                continue
            files.append((path, new_src, got[0], arm))
            transform(cid, arm, path, 'hooks carried onto the new tree file', r[2], old_src, old_copy, new_tree.commit, new_src, got[0],
                      got[1], notes)
        if not ok:
            block(cid, arm, 'a copy did not rebuild (see PROBLEM lines)')
            continue
        emit(cid, r, *tr, files)


def split_patch(text):
    """{path: (that file's part of a unified diff, whether the patch adds the file)}. Each hunk is
    read by its header's line counts, so a removed line that starts "--" is not read as a header."""
    parts, lines, i = {}, text.splitlines(keepends=True), 0
    while i < len(lines):
        if not (lines[i].startswith('--- ') and i + 1 < len(lines) and lines[i + 1].startswith('+++ ')):
            i += 1
            continue
        path = lines[i + 1][4:].split('\t')[0].rstrip('\n').removeprefix('b/')
        part, i = lines[i:i + 2], i + 2
        while i < len(lines) and lines[i].startswith('@@'):
            m = re.match(r'@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@', lines[i])
            old_n, new_n = int(m[1] or 1), int(m[2] or 1)
            part.append(lines[i])
            i += 1
            while i < len(lines) and (old_n > 0 or new_n > 0 or lines[i].startswith('\\')):
                kind = lines[i][0]
                old_n -= kind in ' \n-'
                new_n -= kind in ' \n+'
                part.append(lines[i])
                i += 1
        parts[path] = (''.join(part), part[0].startswith('--- /dev/null'))
    return parts


def head_text(path):
    if not path.endswith('/'):
        return (HEAD.blob(path) or b'').decode()
    return ''.join((HEAD.blob(p) or b'').decode() for p in HEAD.ls(path) if p.endswith('.go') and not p.endswith('_test.go'))


for plant in PLANTS:
    pid, files, ok = plant['id'], [], True
    if 'patch' in plant:
        text = open(plant['patch']).read()
        say(f'[{pid}] plant {plant["patch"]} sha256 {sha(text.encode())}')
        for path, (part, added) in split_patch(text).items():
            body = [x for _, b in hunks(part)[1] for x in b]
            if added:
                copy = ''.join(x[1:] for x in body if x.startswith('+')).encode()
                if HEAD.blob(path) is not None:
                    problem(f'{pid}: {HEAD.label} holds {path}, which the plant adds')
                    ok = False
                    continue
                files.append((path, None, copy, 'base'))
                transform(pid, 'base', path, 'added by the plant', '-', None, None, HEAD.commit, None, copy, sha(part.encode()),
                          [f'plant {plant["patch"]}'])
                continue
            src, notes = HEAD.blob(path), []
            if src is None:
                problem(f'{pid}: {HEAD.label} holds no {path}, which the plant changes')
                ok = False
                continue
            got = carry(pid, 'base', path, part, src, notes, 'plant')
            if got is None:
                ok = False
                continue
            want = (collections.Counter(x[1:] for x in body if x.startswith('-')),
                    collections.Counter(x[1:] for x in body if x.startswith('+')))
            if changes(src.decode().splitlines(keepends=True), got[0].decode().splitlines(keepends=True)) != want:
                problem(f'{pid}: the planted copy of {path} differs from the head\'s file by more than the plant')
                ok = False
                continue
            files.append((path, src, got[0], 'base'))
            transform(pid, 'base', path, 'plant applied to the head file', '-', None, None, HEAD.commit, src, got[0], got[1],
                      [f'plant {plant["patch"]}'] + notes)
    else:
        for path, copy_path in plant['copies']:
            copy, old, src, notes = open(copy_path, 'rb').read(), git.blob(f'{OLD_HEAD}:{path}'), HEAD.blob(path), []
            say(f'[{pid}] plant copy {copy_path} sha256 {sha(copy)}')
            if old is None:
                if src is not None:
                    problem(f'{pid}: {HEAD.label} holds {path}, which the plant adds')
                    ok = False
                    continue
                files.append((path, None, copy, 'base'))
                transform(pid, 'base', path, 'added file, byte-identical', OLD_HEAD, None, copy, HEAD.commit, None, copy, None,
                          [f'copy {copy_path}'])
                continue
            if src is None:
                problem(f'{pid}: {HEAD.label} holds no {path}')
                ok = False
                continue
            got = (copy, None) if src == old else transplant(pid, 'base', path, old, copy, src, notes)
            if got is None:
                ok = False
                continue
            files.append((path, src, got[0], 'base'))
            transform(pid, 'base', path, 'plant copy carried onto the head file', OLD_HEAD, old, copy, HEAD.commit, src, got[0],
                      got[1], [f'copy {copy_path}'] + notes)
    for path, fact, present in plant['facts']:
        if (fact in head_text(path)) != present:
            problem(f'{pid}: {HEAD.label}\'s {path} {"holds no" if present else "already holds"} {fact!r}')
            ok = False
    if not ok:
        block(pid, 'base', 'its plant did not rebuild (see PROBLEM lines)')
        continue
    for arm, want, arm_files in (('base', '1', files), ('head', '0', [])):
        if arm == 'head' and not plant['head_arm']:
            continue
        emit(pid, [pid, arm, '', '', plant['package'], plant['test'], plant['timeout'], plant['guard'], plant['env'], '-p=1',
                   want, plant['text']], HEAD.commit, HEAD.commit, arm_files)

# The cleanup controls read a join by its words: each "gave up waiting for <what>" they want must be
# a join the head names, whose passing (testwait.Receive) and failed-test texts both start so.
head_listener = b''.join(HEAD.blob(p) or b'' for p in W7_FILES).decode()
if 'func joinWorker(' not in head_listener:
    problem(f'{HEAD.label} declares no joinWorker in {W7_FILES}: W7 is not in this head')
elif not re.search(r't\.Errorf\("gave up waiting for %s within ', head_listener):
    problem("joinWorker's failed-test text does not start \"gave up waiting for <what> within\"")
for row in manifest:
    if row[2] != HEAD.commit:
        continue
    zz = [x for x in inputs if x[0] == row[0] and x[1] == row[1] and x[2] == ZZ]
    if not zz:
        continue
    words = re.findall(r'strings\.Contains\(all, "gave up waiting for ([^"]+)"\)', open(os.path.join(STAGING, zz[0][4])).read())
    if row[11].startswith('gave up waiting for '):
        words.append(row[11][len('gave up waiting for '):])
    for what in words:
        if f'joinWorker(t, "{what}", ' not in head_listener:
            problem(f'{row[0]} {row[1]}: it wants "gave up waiting for {what}", and no joinWorker of the head waits for "{what}"')
        else:
            say(f'[{row[0]} {row[1]}] "gave up waiting for {what}": joinWorker(t, "{what}", ...) at the head')

# --- write ------------------------------------------------------------------------------------
def write_table(name, header, rows):
    with open(os.path.join(STAGING, name), 'w') as fh:
        fh.write('\t'.join(header) + '\n')
        for r in rows:
            assert all('\t' not in x and '\n' not in x for x in r), r
            fh.write('\t'.join(r) + '\n')


write_table('manifest.tsv', HEADER, manifest)
write_table('inputs.tsv', INPUTS, inputs)
write_table('carried.tsv', HEADER + ['evidence', "the tester's runs"], [])
write_table('transforms.tsv', TRANSFORMS, transforms)
write_table('dropped.tsv', ['id', 'path', 'function', 'names the base lacks', 'base tree', 'reason'], dropped)
write_table('blocked.tsv', ['id', 'arm', 'reason'], blocked)
shutil.copy(os.path.join(OLD, 'forced-run.sh'), os.path.join(STAGING, 'forced-run.sh'))
open(os.path.join(STAGING, 'final-head.txt'), 'w').write(HEAD.commit + '\n')
me = os.path.abspath(__file__)
open(os.path.join(STAGING, MARKER), 'w').write(''.join(x + '\n' for x in [
    f'mode: {"DRY-RUN: no Job runs this tree" if A.dry_run else "FINAL"}',
    f'builder: {me} sha256 {sha(open(me, "rb").read())}',
    f'invocation: {" ".join(sys.argv)}',
    f'head: {HEAD.label}',
    f'round 3 tree: {OLD} ({", ".join(f"{k} {v[:12]}" for k, v in OLD_SHA256.items())})',
    'params:', *(f'  {k} {" ".join(P[k])}' for k in PLAIN + TAGGED)]))

# --- check what was written ------------------------------------------------------------------------
tree_of = {(r[0], r[1]): r[2] for r in manifest}
by_commit = {t.commit: t for t in TREES.values()}
for r in inputs:
    data = open(os.path.join(STAGING, r[4]), 'rb').read()
    if sha(data) != r[5]:
        problem(f'{r[0]} {r[1]}: {r[4]} sha256 {sha(data)}, inputs say {r[5]}')
    t = by_commit.get(tree_of[(r[0], r[1])]) or GitTree(git, tree_of[(r[0], r[1])])
    src = t.blob(r[2])
    if (src is None) != (r[3] == 'absent') or (src is not None and sha(src) != r[3]):
        problem(f'{r[0]} {r[1]}: {r[2]} at {t.label} is not the tree file inputs name ({r[3]})')
for cid in {r[0] for r in inputs if '/both/' in r[4]}:
    per = collections.defaultdict(list)
    for r in inputs:
        if r[0] == cid:
            per[r[2]].append((r[1], r[4], r[5]))
    arms = {r[1] for r in manifest if r[0] == cid}
    for p, got in per.items():
        if len({(c, s) for _, c, s in got}) != 1 or {a for a, _, _ in got} != arms:
            problem(f'{cid}: its arms do not run one both/ copy of {p}: {got}')
seen = collections.Counter((r[0], r[1]) for r in manifest)
for k, n in seen.items():
    if n != 1:
        problem(f'{k[0]} {k[1]}: {n} manifest rows')
for r in old_rows:
    k = (r[0], r[1])
    if k not in seen and not any(b[0] == r[0] and b[1] == r[1] for b in blocked):
        problem(f'round 3 arm {r[0]} {r[1]} is neither built nor blocked')
used = {r[4] for r in inputs}
for root, _, names in os.walk(os.path.join(STAGING, 'files')):
    for n in names:
        rel = os.path.relpath(os.path.join(root, n), STAGING)
        if rel not in used:
            problem(f'{rel} is in no inputs row')
if not A.dry_run and blocked:
    problem(f'{len(blocked)} arms blocked in a final build')
listing = []
for root, _, names in os.walk(STAGING):
    for n in names:
        p = os.path.join(root, n)
        listing.append(f'{sha(open(p, "rb").read())}  {os.path.relpath(p, STAGING)}\n')
open(os.path.join(STAGING, 'OUTPUT.sha256'), 'w').write(''.join(sorted(listing, key=lambda x: x[66:])))
digest = sha(open(os.path.join(STAGING, 'OUTPUT.sha256'), 'rb').read())
git.close()
built_arms = len(manifest)
say(f'arms {built_arms} built ({sum(1 for r in manifest if r[0] in {p["id"] for p in PLANTS})} of them new), {len(blocked)} blocked, '
    f'{len(old_rows)} in round 3; overlay inputs {len(inputs)}; dropped functions {len(dropped)}; OUTPUT.sha256 sha256 {digest}')
if problems:
    say(f'{len(problems)} problems; the build stays at {STAGING}')
    sys.exit(1)
shutil.rmtree(OUT, ignore_errors=True)
os.rename(STAGING, OUT)
say(f'wrote {OUT}{" (DRY-RUN)" if A.dry_run else ""}')
