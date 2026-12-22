#!/usr/bin/env python3
"""Builds, and with --record records, c-airlock-port, c-component-file and c-nats-hub-expiry of
INFRA-7125 at head H from runs on scratch S, whose tree must equal H's.

Usage: podrec.py <head> <scratch> <main> <podchecks.out> <candidate-run> <control-run> <candidate> <control> [--record]
<candidate> is the natslive candidate commit (S's tree, parent S); <control> is it plus the cap removal."""
import os, re, subprocess, sys

H, S, M, PODOUT, CRUN, KRUN, CAND, CTRL = sys.argv[1:9]
RECORD = '--record' in sys.argv
T = os.environ['TMPDIR']
WS = '/legion/workspaces/cybermonklabs/legion/infra-7125'


def sh(*a, cwd=WS):
    return subprocess.run(list(a), cwd=cwd, capture_output=True, text=True)


def tree(rev):
    return sh('git', 'rev-parse', rev + '^{tree}').stdout.strip()


if not tree(H) or len({tree(H), tree(S), tree(CAND)}) != 1:
    sys.exit(f'trees differ: {H} {tree(H)}, {S} {tree(S)}, {CAND} {tree(CAND)}')
# The control is the candidate's tree plus the cap removal, built on the candidate or on S itself.
if sh('git', 'rev-parse', CTRL + '^').stdout.strip() not in {sh('git', 'rev-parse', CAND).stdout.strip(), sh('git', 'rev-parse', S).stdout.strip()}:
    sys.exit(f'{CTRL} is not a child of {CAND} or {S}')
ctl_diff = sh('git', 'diff', '--name-only', CAND, CTRL).stdout.split()
if ctl_diff != ['packages/envoy/internal/cipher/natscallout/callout.go']:
    sys.exit(f'control changes {ctl_diff}')
at = H if H == S else f'{S}, whose tree {tree(S)[:8]} is the tree of the head {H}'

pod = open(PODOUT, errors='replace').read()
docs = re.findall(r'^  doc: +(.*)$', pod, re.M)
cmd = re.search(r'^cmd: (.*)$', pod, re.M).group(1).split()
mainline = re.search(r'^  main\.go:(\d+):\s*(.*)$', pod, re.M)
rules_line = re.search(r'^proxy\.go Rules line: (\d+)$', pod, re.M).group(1)
arch = re.search(r'^  arch: .*?: (\d+ notes, the set is valid)$', pod, re.M)
carch = re.search(r'^  control arch: .*?: (\d+ notes, the set is valid)$', pod, re.M)
cov = re.search(r'^coverage: (\d+) changed files; (\d+) Go package dirs; main is a parent of the head: (\w+); uncovered: (\[.*?\]); control uncovered: (\[.*?\])$', pod, re.M)
beyond = re.search(r'^beyond envoy\.md: (.*)$', pod, re.M).group(1)
gd = re.search(r'^go doc exit=(\d+) terms=(\d+) future-line=(\d+)$', pod, re.M)
cgd = re.search(r'^control go doc exit=(\d+) terms=(\d+) rules=(\d+)$', pod, re.M)

ok_port = (gd.groups() == ('0', '4', '1') and cgd.groups() == ('0', '3', '0') and mainline is not None
           and not any('airlock' in c for c in cmd))
# The base the coverage diff runs from is one the head contains (the head's net change over it).
base_in_head = sh('git', 'merge-base', '--is-ancestor', M, H).returncode == 0
ok_comp = (arch is not None and carch is not None and cov.group(4) == '[]' and cov.group(5) != '[]'
           and (cov.group(3) == 'True' or base_in_head))

port_obs = (f"Fresh execution at {at}; the control ran in a temporary git worktree of the same commit.\n\n"
            "`cd packages/envoy && go doc ./internal/cipher/proxy GrantSource` exited 0. Its documentation states the future "
            "remote grant-source contract:\n" + '\n'.join('  ' + d.strip() for d in docs[:4]) +
            f"\nand says \"{docs[4].strip() if len(docs) > 4 else ''}...\" No Values/Rules/Check method, RPC or push channel implements the future contract.\n\n"
            f"`ls packages/envoy/cmd` lists {', '.join(cmd)}: no airlock program. cmd/cipherd/main.go:{mainline.group(1)} starts the airlock in "
            f"the broker process (`{mainline.group(2).strip()}`).\n\n"
            "Negative control, in a temporary worktree of the same commit: the line \"Rules(revision) must provide revisioned airlock rules.\" "
            f"deleted from packages/envoy/internal/cipher/proxy/proxy.go:{rules_line}. `GOWORK=off go doc ./internal/cipher/proxy GrantSource` "
            f"exited {cgd.group(1)} and its text holds {cgd.group(2)} of the 4 contract terms; Rules(revision) is absent, so the contract read fails.")
port_neg = ('Removed Rules(revision) from the GrantSource documentation (proxy.go) in a temporary checkout of the same commit: go doc then '
            'prints 3 of the 4 contract terms and no Rules(revision), so the contract read fails.')

comp_obs = (f"Fresh execution at {at}.\n\n"
            f"`cd packages/envoy && go run ./cmd/architecture-check ../../.dispatch/architecture` exited 0: \"{arch.group(1)}\".\n\n"
            "Path coverage, read from each note's front matter `paths` and nothing else, as the corrected decision "
            "dispatch://INFRA-7125/comment/feed9396-bc50-4396-b210-5f21d1c4f00d reads: the pull request's net diff from its base "
            f"(`git diff {M[:12]}..{S[:12]}`, {cov.group(1)} files; {os.environ.get('BASE_NAME', 'main')} {M[:8]} is a parent of the head's merge) touches {cov.group(2)} Go package "
            "directories, a directory that holds Go source at the head and one of whose files the diff changes, BUILD.bazel included. "
            "Every one lies under a note's paths: each packages/envoy/... directory under envoy.md's `packages/envoy`, and the rest as listed.\n"
            f"Notes covering each directory beyond envoy.md: {beyond}.\n\n"
            "Negative control, in a temporary copy of .dispatch/architecture: release-engineering.md's `tools/models` removed from its paths. "
            f"architecture-check still exits 0 (\"{carch.group(1)}\"), and the same coverage reading finds {cov.group(5)} uncovered, so the "
            "path-coverage reading fails while note parsing succeeds.")
comp_neg = ('In a temporary copy of .dispatch/architecture, release-engineering.md\'s tools/models removed from its paths: architecture-check '
            f'still exits 0 with valid notes, and the coverage reading finds {cov.group(5)} uncovered, so the path-coverage reading fails.')


def natslive(run):
    return sh('python3', f'{T}/rec/natslive.py', run).stdout


c_out, k_out = (natslive(CRUN), natslive(KRUN)) if CRUN != '-' else ('', '')


def leg(out):
    m = re.search(r'^leg (test-arm64 \(\d+\)) job (\d+) (\S+) artifact (\S+) id (\d+)$', out, re.M)
    st = re.search(r'^status (\S+) strategy (\S+) cachedLocally (\S+) remote cache hit (\S+)$', out, re.M)
    x = re.search(r'^test\.xml testcases (\d+) failures (\d+) skipped (\d+)$', out, re.M)
    sel = re.search(r'selection head_sha ([0-9a-f]{40})', out)
    logs = [l.strip() for l in out.splitlines() if l.startswith('   ')]
    return m, st, x, sel, logs


cm, cst, cx, csel, clogs = leg(c_out)
km, kst, kx, ksel, klogs = leg(k_out)
ok_nats = bool(cm and cst and cst.group(1) == 'PASSED' and cst.group(3) in ('None', 'False') and cx and cx.group(2) == '0'
               and csel and csel.group(1) == CAND and km and kst and kst.group(1) == 'FAILED' and kx and kx.group(2) != '0'
               and ksel and ksel.group(1) == CTRL and any('TestTheHubHoldsTheAdmittedUsersCappedExpiry' in l for l in klogs))
nats_obs = ''
nats_neg = ''
if cm and km:
    nats_obs = (f"Fresh execution of {at} in CI. The label needs Docker, so it runs on a test-arm64 leg. A single-job measurement dispatch "
                f"of ci.yaml with job test-arm64 on scratch/INFRA-7125-natslive-candidate, whose head {CAND} has that same tree (its parent is {S[:12]}), "
                f"ran it under GRAPH's leave: run {CRUN} (ci-targets/selection.json head_sha {csel.group(1) if csel else '?'}), job {cm.group(1)} ({cm.group(3)}). "
                f"Its build event file (artifact {cm.group(4)}, id {cm.group(5)}, ordinary/bep.json) reads "
                f"//packages/envoy/internal/cipher/natscallout:natscallout_natslive_test {cst.group(1)}, executed ({cst.group(2)}), not cached. "
                f"Its test.xml: {cx.group(1)} test cases, {cx.group(2)} failures, {cx.group(3)} skipped; test.log: " + ' | '.join(clogs)[:900] + "\n\n"
                f"Negative control on the candidate's inputs: commit {CTRL} holds {CAND}'s tree plus one change to "
                "packages/envoy/internal/cipher/natscallout/callout.go admit() that removes the admission cap (`expires := decision.Expires`), "
                f"pushed to scratch/INFRA-7125-natslive-control. A single-job measurement dispatch of ci.yaml with job test-arm64 on that branch, "
                f"run {KRUN} (selection head_sha {ksel.group(1)[:8] if ksel else '?'}), job {km.group(1)} ({km.group(3)}; artifact {km.group(4)}, id {km.group(5)}), "
                f"ran the same label: natscallout_natslive_test {kst.group(1)}, executed; test.xml: {kx.group(1)} test cases, {kx.group(2)} failure(s); "
                "test.log: " + ' | '.join(klogs)[:900])
    nats_neg = ('Removed the admission cap in natscallout admit() (expires := decision.Expires): on the real hub image the cap case '
                'TestTheHubHoldsTheAdmittedUsersCappedExpiry failed ('
                + next((l for l in klogs if 'Messages' in l or 'expires' in l), 'see the run') +
                f') (run {KRUN}, {km.group(1)}, on {CTRL[:8]}, the candidate\'s tree plus that one change).')

RUNS = {'c-airlock-port': ('From packages/envoy: go doc ./internal/cipher/proxy GrantSource. From the repository root: git ls-tree -r --name-only HEAD -- packages/envoy/cmd/.', port_obs, port_neg, ok_port),
        'c-component-file': ('From packages/envoy: GOMAXPROCS=2 GOGC=30 go run ./cmd/architecture-check ../../.dispatch/architecture. A temporary Go reader used the same notes.ReadSet and notes.Parse APIs and inspected only Component.Paths for every changed package.', comp_obs, comp_neg, ok_comp),
        'c-nats-hub-expiry': ("From the repository root, in CI's test-arm64 leg: bazel test --config=ci //packages/envoy/internal/cipher/natscallout:natscallout_natslive_test", nats_obs, nats_neg, ok_nats)}
for cid, (run, obs, neg, ok) in RUNS.items():
    if os.environ.get('ONLY') and cid != os.environ['ONLY']:
        continue
    print(cid, 'OK' if ok else 'NOT OK', len(obs), neg[:160])
    if RECORD and ok:
        d = f'{T}/rec/{cid}'
        os.makedirs(d, exist_ok=True)
        for k, v in (('run', run), ('observed', obs), ('neg', neg)):
            open(f'{d}/{k}.txt', 'w').write(v)
        res = sh('dispatch', 'result', '--issue', 'INFRA-7125', '--check', cid, '--verdict', 'pass', '--commit', H, '--surface', 'cli',
                 '--run-file', f'{d}/run.txt', '--observed-file', f'{d}/observed.txt', '--negative-control-file', f'{d}/neg.txt')
        msg = (res.stdout + res.stderr).strip()
        print(cid, res.returncode, msg.splitlines()[-1][:160] if msg else '')
