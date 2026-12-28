#!/usr/bin/env bash
# Counts the labels CI's selector picks for each variant of #6854. Same commands and flags as ci.yaml, "Select affected targets with bazel-diff".
set -euo pipefail
W=/work/count; [[ -d /work && -w /work ]] || W=/tmp/count; mkdir -p "$W/bin" "$W/labels"; P=$PWD/count-7307
get() { curl -fsSL --retry 3 -o "$W/bin/$1" "$2"; echo "$3  $W/bin/$1" | sha256sum -c; chmod +x "$W/bin/$1"; }
get bazel https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
get bazel-diff https://github.com/Tinder/bazel-diff/releases/download/v81.1.0/bazel-diff-rust-linux-amd64 49fcf45491240eb414503f43fda673ffb310b05043dbf52b629f96bb1a57151e
export PATH=$W/bin:$PATH GIT_AUTHOR_NAME=c GIT_AUTHOR_EMAIL=c@example.com GIT_COMMITTER_NAME=c GIT_COMMITTER_EMAIL=c@example.com
tree=$(git ls-tree HEAD | awk -F'\t' '$2!="count-7307"' | git mktree); echo "BASE tree $tree"
base=$(git commit-tree "$tree" -m base)
for t in base head; do git worktree add --quiet --detach "$W/$t" "$base"; done
mkdir -p "$W/home" "$W/rt"; export HOME=$W/home RUNNER_TEMP=$W/rt TESTED_SHA=$base; bash "$W/head/.github/actions/setup-bazel/home-rc.sh"; cat "$HOME/.bazelrc"
X=@go_module_proxy,@go_module_proxy_served,@go_module_proxy_go_licenses,@go_module_proxy_graph
hash_base() { bazel-diff generate-hashes --workspacePath "$W/base" --bazelPath "$W/bin/bazel" --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$W/base-output" --fineGrainedHashExternalRepos=$X --bazelCommandOptions=--config=ci --partialGraph "$1"; }
hash_head() { bazel-diff generate-hashes --workspacePath "$W/head" --bazelPath "$W/bin/bazel" --bazelStartupOptions="--output_base=$W/head-output" --fineGrainedHashExternalRepos=$X --bazelCommandOptions=--config=ci --partialGraph --baseHashes "$1" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum "$2"; }
clean() { [[ $1 != head ]] || (cd "$W/head" && bazel --output_base="$W/head-output" shutdown) >/dev/null 2>&1 || true; git -C "$W/$1" reset --quiet --hard "$base"; git -C "$W/$1" clean -fdq; }
count() { # name, base hashes
  local n=$1 s; s=$(date +%s)
  if ! hash_head "$2" "$W/$n.json" > "$W/$n.log" 2>&1; then echo "COUNT $n FAILED"; tail -15 "$W/$n.log"; return 0; fi
  bazel-diff get-impacted-targets --startingHashes "$2" --finalHashes "$W/$n.json" --targetType Rule --output "$W/labels/$n" >> "$W/$n.log" 2>&1 || { echo "COUNT $n FAILED"; tail -15 "$W/$n.log"; return 0; }
  sed -E 's/^@@?//' "$W/labels/$n" | sort -u > "$W/l"
  echo "COUNT $n labels $(wc -l < "$W/labels/$n") tests $(comm -12 "$W/l" "$W/tests" | wc -l) small $(comm -12 "$W/l" "$W/small" | wc -l) run_under $(grep -cE '^//bazel/sh:test_path(_ci)?$' "$W/l" || true) seconds $(( $(date +%s) - s ))"
}
: > "$W/tests"; : > "$W/small"
date -u +%T; hash_base "$W/base.json" > "$W/base.log" 2>&1 || { tail -40 "$W/base.log"; exit 1; }; echo "BASE hashed $(date -u +%T)"
git -C "$W/head" apply --index --binary "$P/1-all.patch"; echo "HEAD tree $(git -C "$W/head" write-tree)"
(cd "$W/head" && bazel --output_base="$W/head-output" query --config=ci --noshow_progress 'tests(//...)' 2>/dev/null | sort -u > "$W/tests"; bazel --output_base="$W/head-output" query --config=ci --noshow_progress 'attr(size, small, tests(//...))' 2>/dev/null | sort -u > "$W/small") || true
echo "TESTS $(wc -l < "$W/tests") small $(wc -l < "$W/small")"; clean head
for n in 2-no-contracts 3a-no-models 3b-no-contracts-no-models 4-holders 4b-holders-with-contracts 5-store 6-only-contracts 7-only-models 8-only-api 9-only-the-rest; do
  git -C "$W/head" apply --index --binary "$P/$n.patch" || { echo "COUNT $n PATCH FAILED"; clean head; continue; }
  count "$n" "$W/base.json"; clean head
done
for t in base head; do git -C "$W/$t" apply --index --binary "$P/control-base.patch"; done; echo "CONTROL base tree $(git -C "$W/base" write-tree)"
git -C "$W/head" apply --index --binary "$P/control-head.patch"; echo "CONTROL head tree $(git -C "$W/head" write-tree)"
hash_base "$W/cbase.json" > "$W/cbase.log" 2>&1 || tail -20 "$W/cbase.log"; count control-35de8b3c "$W/cbase.json"
for n in 2-no-contracts 4-holders 5-store 7-only-models 9-only-the-rest; do echo "TOP $n"; sed -E 's/^@@?//;s/:.*//' "$W/labels/$n" 2>/dev/null | sort | uniq -c | sort -rn | sed -n 1,12p; done
echo COUNT-DONE
