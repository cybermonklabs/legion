#!/usr/bin/env bash
# Counts the labels CI's selector picks for each variant of #6854: ci.yaml's commands and flags, each tree in a checkout and an output folder of its own.
set -euo pipefail
W=; for d in /work/tmp "${TMPDIR:-/tmp}" /tmp; do if mkdir -p "$d/count" 2>/dev/null; then W=$d/count; break; fi; done; df -h "$W" | tail -1
mkdir -p "$W/bin" "$W/labels" "$W/home" "$W/rt"; P=$PWD/count-7307; R=$PWD
get() { curl -fsSL --retry 3 -o "$W/bin/$1" "$2"; echo "$3  $W/bin/$1" | sha256sum -c; chmod +x "$W/bin/$1"; }
get bazel https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
get bazel-diff https://github.com/Tinder/bazel-diff/releases/download/v81.1.0/bazel-diff-rust-linux-amd64 49fcf45491240eb414503f43fda673ffb310b05043dbf52b629f96bb1a57151e
export PATH=$W/bin:$PATH GIT_AUTHOR_NAME=c GIT_AUTHOR_EMAIL=c@example.com GIT_COMMITTER_NAME=c GIT_COMMITTER_EMAIL=c@example.com W P
tree=$(git ls-tree HEAD | awk -F'\t' '$2!="count-7307"' | git mktree); echo "BASE tree $tree"
base=$(git commit-tree "$tree" -m base); export HOME=$W/home RUNNER_TEMP=$W/rt TESTED_SHA=$base
bash .github/actions/setup-bazel/home-rc.sh
export X=@go_module_proxy,@go_module_proxy_served,@go_module_proxy_go_licenses,@go_module_proxy_graph
all="1-all p1a-lower p1b-lower-and-constants p1c-lower-without-reset 3a-no-models 3b-no-contracts-no-models 4-holders 4b-holders-with-contracts 5-store 8-only-api"
for n in base $all; do git worktree add --quiet --detach "$W/t-$n" "$base"; [[ $n == base ]] || git -C "$W/t-$n" apply --index --binary "$P/$n.patch" 2>/dev/null; done
echo "HEAD tree $(git -C "$W/t-1-all" write-tree)"
hash_one() { local n=$1 a=(); [[ $n == base ]] || a=(--baseHashes "$W/base.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum)
  bazel-diff generate-hashes --workspacePath "$W/t-$n" --bazelPath "$W/bin/bazel" --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$W/o-$n" --fineGrainedHashExternalRepos=$X --bazelCommandOptions=--config=ci --partialGraph "${a[@]}" "$W/$n.json" > "$W/$n.log" 2>&1 || { echo "HASH $n FAILED"; tail -25 "$W/$n.log"; }
  [[ $n == 1-all ]] || { chmod -R u+w "$W/o-$n" 2>/dev/null; rm -rf "$W/o-$n"; }; }
export -f hash_one
date -u +%T; hash_one base; echo "BASE hashed $(date -u +%T)"
printf '%s\n' $all | xargs -P 5 -I{} bash -c 'hash_one "$1"' _ {}; echo "ALL hashed $(date -u +%T)"
(cd "$W/t-1-all" && bazel --batch --output_base="$W/o-1-all" query --config=ci --noshow_progress 'tests(//...)' 2>/dev/null | sort -u > "$W/tests"; bazel --batch --output_base="$W/o-1-all" query --config=ci --noshow_progress 'attr(size, small, tests(//...))' 2>/dev/null | sort -u > "$W/small") || true
echo "TESTS $(wc -l < "$W/tests") small $(wc -l < "$W/small")"
count() { local n=$1 a=$2 b=$3; [[ -s "$W/$a.json" && -s "$W/$b.json" ]] || { echo "COUNT $n NO HASHES"; return 0; }
  bazel-diff get-impacted-targets --startingHashes "$W/$a.json" --finalHashes "$W/$b.json" --targetType Rule --output "$W/labels/$n" > "$W/i.log" 2>&1 || { echo "COUNT $n FAILED"; tail -5 "$W/i.log"; return 0; }
  sed -E 's/^@@?//' "$W/labels/$n" | sort -u > "$W/l"
  echo "COUNT $n labels $(wc -l < "$W/labels/$n") tests $(comm -12 "$W/l" "$W/tests" | wc -l) small $(comm -12 "$W/l" "$W/small" | wc -l)"; }
for n in $all; do count "$n" base "$n"; done
for n in p1a-lower p1b-lower-and-constants p1c-lower-without-reset 4-holders 4b-holders-with-contracts 5-store; do count "rest-after-$n" "$n" 1-all; done
for n in p1a-lower rest-after-p1a-lower p1b-lower-and-constants 4-holders 5-store 8-only-api; do echo "TOP $n"; sed -E 's/^@@?//;s/:.*//' "$W/labels/$n" 2>/dev/null | sort | uniq -c | sort -rn | sed -n 1,14p; done
echo COUNT-DONE
