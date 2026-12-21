#!/usr/bin/env bash
# Merges base $1 into #7530's head 8213681f in a worktree at $2 with the rehearsed resolutions
# (rehearsal 9b2231fb on gn20d 095aa43d), and commits it with the message in file $3. Stops where an
# input of a resolved file differs from the rehearsal's, or a conflict outside them remains.
set -euo pipefail
B=$1
WT=$2
MSG=$3
NAME=$(jj config get user.name)
EMAIL=$(jj config get user.email)
H=8213681f5c748c2fa0b4e4343d16563ea38a9203
G=095aa43d842b3b60c935ad9e8b562ed56a536c1c
REH=9b2231fb79a78b3ebf9d14fea1d917d57b720db1
REPO=/legion/workspaces/cybermonklabs/legion/infra-7125
files=(
  packages/envoy/internal/cipher/identity/kubernetes/pods.go
  packages/envoy/internal/cipher/oauth/exchange.go
  packages/envoy/internal/cipher/oauthstore/exchange.go
  packages/envoy/internal/cipher/proxy/BUILD.bazel
  packages/envoy/internal/cipher/identity/boot/typed_claims_test.go
  packages/envoy/internal/cipher/requests/policy_fence_test.go
  packages/envoy/cmd/cipher/github_session_stock_test.go
)
cd "$REPO"
git fetch -q origin "$B" scratch/INFRA-7125-rehearsal-gn20d
git fetch -q origin "$G" 2>/dev/null || true
blob() { git rev-parse -q --verify "$1:$2" 2>/dev/null || echo absent; }
# A file only main's side brought, which this base no longer holds and 8213681f never held, needs no
# resolution: the merge leaves it out.
use=()
for f in "${files[@]}"; do
  if [[ $(blob "$B" "$f") == absent && $(blob "$H" "$f") == absent && $(blob "$G" "$f") != absent ]]; then
    echo "skipped (absent from the base and from 8213681f): $f"
  else
    use+=("$f")
  fi
done
files=("${use[@]}")
same=1
for f in "${files[@]}" packages/envoy/internal/cipher/proxy/webhook_deliveries_test.go; do
  if [[ $(blob "$B" "$f") != $(blob "$G" "$f") ]]; then
    echo "INPUT DIFFERS: $f"
    same=0
  fi
done
[[ $same == 1 ]] || { echo "stop: resolve the differing files by hand"; exit 2; }
rm -rf "$WT"
git worktree prune
git worktree add --detach -q "$WT" "$H"
cd "$WT"
git -c user.name="$NAME" -c user.email="$EMAIL" merge --no-ff --no-commit "$B" >"$WT.merge.log" 2>&1 || true
git rev-parse -q --verify MERGE_HEAD >/dev/null || { echo "git did not start the merge:"; cat "$WT.merge.log"; exit 5; }
for f in "${files[@]}"; do
  git show "$REH:$f" >"$f"
  git add "$f"
done
git rm -q --ignore-unmatch packages/envoy/internal/cipher/proxy/webhook_deliveries_test.go
left=$(git diff --name-only --diff-filter=U)
[[ -z $left ]] || { echo "CONFLICTS LEFT: $left"; exit 3; }
if grep -rln -E '^(<<<<<<<|>>>>>>>) ' -- packages 2>/dev/null | head -1 | grep -q .; then
  echo "conflict markers remain"
  exit 4
fi
git -c user.name="$NAME" -c user.email="$EMAIL" commit -q --no-verify -F "$MSG"
echo "merged=$(git rev-parse HEAD) tree=$(git rev-parse HEAD^{tree}) parents=$(git log -1 --format=%P)"
