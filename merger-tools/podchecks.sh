#!/usr/bin/env bash
# Runs c-airlock-port and c-component-file, with their negative controls, in worktree $1 (checked
# out at the commit to check), against main $2 for the coverage diff. Prints the facts each record
# needs.
set -uo pipefail
WT=$1
M=$2
REPO=/legion/workspaces/cybermonklabs/legion/infra-7125
export GOTMPDIR=$TMPDIR GOFLAGS=-p=2 GOWORK=off
H=$(git -C "$WT" rev-parse HEAD)
echo "head=$H main=$M"
cd "$WT/packages/envoy"
go doc ./internal/cipher/proxy GrantSource >"$TMPDIR/airlock-port.txt" 2>&1
echo "go doc exit=$? terms=$(grep -c -E 'Values\(placeholder, jkt\)|Rules\(revision\)|Check\(placeholders\)|Server\.DropName' "$TMPDIR/airlock-port.txt") future-line=$(grep -c 'future operation names' "$TMPDIR/airlock-port.txt")"
grep -E 'Values\(placeholder|Rules\(revision\)|Check\(placeholders\)|Server\.DropName|future operation names' "$TMPDIR/airlock-port.txt" | sed 's/^/  doc: /'
echo "cmd: $(ls cmd | grep -v BUILD.bazel | tr '\n' ' ')"
grep -n 'proxyServer = proxy.New(' cmd/cipherd/main.go | sed 's/^/  main.go:/'
L=$(grep -n 'Rules(revision) must provide revisioned airlock rules.' internal/cipher/proxy/proxy.go | cut -d: -f1)
echo "proxy.go Rules line: $L"
go run ./cmd/architecture-check ../../.dispatch/architecture 2>&1 | tail -1 | sed 's/^/  arch: /'
CTL=$(mktemp -d)
git -C "$WT" worktree add --detach -q "$CTL/wt" "$H"
sed -i '/Rules(revision) must provide revisioned airlock rules\./d' "$CTL/wt/packages/envoy/internal/cipher/proxy/proxy.go"
(cd "$CTL/wt/packages/envoy" && go doc ./internal/cipher/proxy GrantSource >"$TMPDIR/airlock-port-control.txt" 2>&1
  echo "control go doc exit=$? terms=$(grep -c -E 'Values\(placeholder, jkt\)|Rules\(revision\)|Check\(placeholders\)|Server\.DropName' "$TMPDIR/airlock-port-control.txt") rules=$(grep -c 'Rules(revision)' "$TMPDIR/airlock-port-control.txt")")
git -C "$WT" worktree remove --force "$CTL/wt"
cp -r "$WT/.dispatch/architecture" "$CTL/arch"
sed -i '0,/tools\/models, /s///' "$CTL/arch/release-engineering.md"
go run ./cmd/architecture-check "$CTL/arch" 2>&1 | tail -1 | sed 's/^/  control arch: /'
python3 - "$WT" "$M" "$H" "$CTL/arch" <<'EOF'
import subprocess, sys, os, re, glob
wt, M, H, ctl = sys.argv[1:5]
sh = lambda *a: subprocess.run(list(a), cwd=wt, capture_output=True, text=True).stdout
changed = [l for l in sh('git', 'diff', '--name-only', M, H).splitlines() if l]
tree = set(sh('git', 'ls-tree', '-r', '--name-only', H).splitlines())
godirs = {os.path.dirname(p) for p in tree if p.endswith('.go')}
cdirs = sorted({os.path.dirname(p) for p in changed if os.path.dirname(p) in godirs})
def cov(d):
    out = {}
    for f in glob.glob(d + '/*.md'):
        t = open(f).read()
        m = re.search(r'^paths:\s*\[(.*?)\]', t, re.M)
        if m:
            out[os.path.basename(f)] = [x.strip() for x in m.group(1).split(',') if x.strip()]
    return out
def unc(c):
    return [x for x in cdirs if not any(x == p or x.startswith(p + '/') for ps in c.values() for p in ps)]
c = cov(wt + '/.dispatch/architecture'); cc = cov(ctl)
parents = [l.split()[1] for l in sh('git', 'cat-file', '-p', H).splitlines() if l.startswith('parent ')]
print(f'coverage: {len(changed)} changed files; {len(cdirs)} Go package dirs; main is a parent of the head: {M in parents}; uncovered: {unc(c)}; control uncovered: {unc(cc)}')
byn = {}
for d in cdirs:
    for n, ps in c.items():
        if n != 'envoy.md' and any(d == p or d.startswith(p + '/') for p in ps):
            byn.setdefault(n, []).append(d)
print('beyond envoy.md:', '; '.join(f'{k}: {", ".join(v)}' for k, v in sorted(byn.items())))
EOF
rm -rf "$CTL"
