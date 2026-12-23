#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "$0")" && pwd -P)
if [[ -n ${GITLEAKS_RUNFILE:-} ]]; then
  GITLEAKS=${TEST_SRCDIR:?}/$GITLEAKS_RUNFILE
fi
gitleaks=$(command -v "${GITLEAKS:-gitleaks}")
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/private-names-test.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
mkdir -p "$scratch/bin" "$scratch/home" "$scratch/hooks" "$scratch/github.com/cybermonklabs"
ln -s "$gitleaks" "$scratch/bin/gitleaks"
export PATH="$scratch/bin:$PATH" HOME="$scratch/home" XDG_CONFIG_HOME="$scratch/home/.config"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_COUNT=0 GIT_ALLOW_PROTOCOL=file
unset GIT_DIR GIT_WORK_TREE GIT_CONFIG_PARAMETERS GITLEAKS_CONFIG
export PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/rules.toml"
cat > "$PRIVATE_NAMES_GITLEAKS_CONFIG" <<'TOML'
title = "Synthetic pre-push rule"

[[rules]]
id = "fixture-term"
description = "Synthetic pre-push finding"
regex = '''zebracorn-fixture'''
TOML

public=$scratch/github.com/cybermonklabs/legion.git
other=$scratch/other.git
updates=$scratch/updates
args=$scratch/args
push_log=$scratch/push.log
export LEGION_TEST_HOOK_UPDATES=$updates LEGION_TEST_HOOK_ARGS=$args
cat > "$scratch/bin/legion" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$LEGION_TEST_HOOK_ARGS" || exit
if [[ ${LEGION_TEST_SKIP_INPUT:-0} == 1 ]]; then exit "${LEGION_TEST_STATUS:-0}"; fi
cat > "$LEGION_TEST_HOOK_UPDATES" || exit
exit "${LEGION_TEST_STATUS:-0}"
SH
chmod +x "$scratch/bin/legion"

fail() {
  echo "FAIL: $*" >&2
  if [[ -f $push_log ]]; then cat "$push_log" >&2; fi
  exit 1
}

landed() {
  local got
  got=$(git --git-dir="$1" for-each-ref --format='%(objectname)' "$2")
  [[ $got == "$3" ]] || fail "$2 at $1: expected '${3:-absent}', found '${got:-absent}'"
}

refused() {
  local remote=$1 ref=$2 diagnostic=$3 old_tip=${5:-}
  if git push "$remote" "${4:-HEAD}:$ref" > "$push_log" 2>&1; then
    landed "$public" "$ref" "$old_tip"
    fail "push to $ref returned success"
  fi
  landed "$public" "$ref" "$old_tip"
  [[ $(<"$push_log") == *"$diagnostic"* ]] || fail "$ref did not report $diagnostic"
  [[ ! -e $updates ]] || fail 'Legion ran after the private-name scan refused the push'
}

install_hook() {
  case $1 in
    composed)
      # Repoint only the installed Legion executable, as the Go wrapper harness does.
      sed "s|exec '/opt/legion/bin/legion'|exec '$scratch/bin/legion'|" \
        "$here/pre-push" > "$scratch/hooks/pre-push"
      if [[ -f $here/private-names ]]; then
        install -m 755 "$here/private-names" "$scratch/hooks/private-names"
      fi
      chmod +x "$scratch/hooks/pre-push"
      ;;
    standalone) install -m 755 "$here/private-names" "$scratch/hooks/pre-push" ;;
  esac
}

check_destinations() {
  local url scanner=$scratch/hooks/private-names
  for url in https://github.com/cybermonklabs/legion https://github.com/sjawhar/legion \
    ssh://git@github.com/cybermonklabs/legion.git git@github.com:sjawhar/legion.git; do
    if PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/no-rules.toml" \
      "$scanner" origin "$url" < /dev/null > "$push_log" 2>&1; then
      fail "$url did not require the rules file"
    fi
    [[ $(<"$push_log") == *"$scratch/no-rules.toml"* ]] || fail "$url did not name the missing rules"
  done
  for url in https://notgithub.com/cybermonklabs/legion https://example.invalid/github.com/cybermonklabs/legion; do
    PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/no-rules.toml" \
      "$scanner" origin "$url" < /dev/null > "$push_log" 2>&1 || fail "$url was scanned"
  done

  url=https://github.com/cybermonklabs/legion
  if PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/no-rules.toml" "$scanner" origin \
    "https://fixture-user:fixture-password@${url#https://}" < /dev/null > "$push_log" 2>&1; then
    fail 'the authenticated push did not require the rules file'
  fi
  local refusal
  refusal=$(<"$push_log")
  [[ $refusal == *"$url"* ]] || fail 'the refusal did not name the destination without user information'
  [[ $refusal != *fixture-user* && $refusal != *fixture-password* ]] || fail 'the refusal printed URL user information'
}

check_malformed_rules() {
  local rules=$scratch/malformed.toml
  printf '%s\n' '[[rules' > "$rules"
  git commit -qm 'Clean write with malformed rules' --allow-empty
  PRIVATE_NAMES_GITLEAKS_CONFIG="$rules" \
    refused origin refs/heads/malformed-rules 'unable to load gitleaks config, err: While parsing config: toml:'
}

check_many_known_refs() {
  local public=$scratch/many-$1/github.com/cybermonklabs/legion.git
  local url=file://$public ref=refs/heads/many-known-refs known i count
  git init -q --bare "$public"
  known=$(git rev-parse HEAD)
  git --git-dir="$public" fetch -q --no-tags "$PWD" HEAD
  # Unrelated advertised tags must not grow the hook's revision arguments.
  {
    printf '# pack-refs with: sorted\n'
    for ((i = 1; i <= 25000; i++)); do
      printf '%s refs/tags/fixture-%05d\n' "$known" "$i"
    done
  } > "$public/packed-refs"
  count=$(git ls-remote --refs --tags "$url" | wc -l) || fail 'could not read the guarded tag advertisement'
  [[ $count -eq 25000 ]] || fail "expected 25000 advertised tags, found $count"

  git commit -qm 'Clean write with many known refs' --allow-empty
  git push "$url" "HEAD:$ref" > "$push_log" 2>&1 || fail "push to $ref failed"
  landed "$public" "$ref" "$(git rev-parse HEAD)"

  rm -f "$updates" "$args"
  printf '%s\n' zebracorn-fixture > many-ref.txt
  git add many-ref.txt
  git commit -qm 'Add a file with many known refs'
  refused "$url" refs/heads/many-known-refs-content fixture-term
}

check_unavailable_promisor() (
  local public=$scratch/promisor-$1/github.com/cybermonklabs/legion.git
  local seed=$scratch/merge-source-$1 clone=$scratch/partial-$1
  local ref=refs/heads/partial-merge left right merge blob patch
  local fetch_error='could not fetch .* from promisor remote'
  git init -q --bare "$public"
  git init -q -b main "$seed"
  cd -- "$seed"
  git config user.name 'Hook Fixture'
  git config user.email fixture@example.invalid
  git config core.hooksPath "$scratch/hooks"
  git config uploadpack.allowFilter true
  printf '%s\n' base > shared.txt
  git add shared.txt
  git commit -qm 'Merge base'
  git switch -qc side
  printf '%s\n' right > shared.txt
  git commit -qam 'Right parent'
  right=$(git rev-parse HEAD)
  git switch -q main
  printf '%s\n' left > shared.txt
  git commit -qam 'Left parent'
  left=$(git rev-parse HEAD)

  # Only the merge itself is new to the destination, so a failed patch read cannot come from a parent commit.
  git push "$public" main:refs/heads/left side:refs/heads/right > "$push_log" 2>&1 || fail 'could not seed both parent refs'
  landed "$public" refs/heads/left "$left"
  landed "$public" refs/heads/right "$right"
  if git merge --no-commit side > "$push_log" 2>&1; then
    fail 'the fixture parents merged without a conflict'
  fi
  [[ $(git diff --name-only --diff-filter=U) == shared.txt ]] || fail 'the fixture must conflict on shared.txt'
  printf '%s\n' 'resolved fixture' > shared.txt
  git add shared.txt
  git commit -qm 'Resolve the merge'
  merge=$(git rev-parse HEAD)
  patch=$(git show --format= --remerge-diff "$merge" -- shared.txt) || fail 'could not read the complete remerge diff'
  grep -Fxq '+resolved fixture' <<< "$patch" || fail 'the remerge diff did not read the fixture resolution'
  blob=$(git rev-parse "$left:shared.txt")
  git cat-file -e "$blob" || fail 'the merge source lacks its left parent blob'

  git clone -q --filter=blob:none --no-checkout "file://$seed" "$clone" > "$push_log" 2>&1 || fail 'blobless clone failed'
  cd -- "$clone"
  git config core.hooksPath "$scratch/hooks"
  git remote set-url origin "file://$scratch/absent-promisor.git"
  [[ $(GIT_NO_LAZY_FETCH=1 git rev-list --parents -1 HEAD) == "$merge $left $right" ]] ||
    fail 'the blobless clone does not have the expected merge'
  [[ $(GIT_NO_LAZY_FETCH=1 git rev-list HEAD --not "$left" "$right") == "$merge" ]] ||
    fail 'the merge is not the only commit new to the guarded destination'
  if GIT_NO_LAZY_FETCH=1 git cat-file -e "$blob" > "$push_log" 2>&1; then
    fail 'the blobless clone already has the left parent blob'
  fi

  # The scanner can log the Git read failure without a nonzero exit status.
  LC_ALL=C GIT_NO_LAZY_FETCH=0 gitleaks git --no-banner --no-color --redact --verbose --log-level=warn \
    --config="$PRIVATE_NAMES_GITLEAKS_CONFIG" --ignore-gitleaks-allow \
    --log-opts="--no-ext-diff --no-textconv --no-color --text --remerge-diff --no-walk $merge" . \
    < /dev/null > "$push_log" 2>&1 || fail 'Gitleaks did not return zero after the failed Git read'
  grep -qE "^[^ ]+ ERR \\[git\\] .*$fetch_error" "$push_log" ||
    fail 'Gitleaks did not log the failed promisor fetch'
  rm -f "$updates" "$args"

  LC_ALL=C GIT_NO_LAZY_FETCH=0 refused "$public" "$ref" 'private-names: could not prepare the scan'
  [[ $(<"$push_log") == *'/absent-promisor.git'* ]] || fail 'the hook did not reach the failed promisor fetch'
  git -C "$seed" push "$public" HEAD:refs/heads/full-merge > "$push_log" 2>&1 || fail 'the same merge with its blobs did not push'
  landed "$public" refs/heads/full-merge "$merge"
)

check_octopus_merge() (
  local public=$scratch/octopus-$1/github.com/cybermonklabs/legion.git
  local base branch clean
  local -a parents=()
  git init -q --bare "$public"
  git init -q -b main "$scratch/octopus-source-$1"
  cd -- "$scratch/octopus-source-$1"
  git config user.name 'Hook Fixture'
  git config user.email fixture@example.invalid
  git config core.hooksPath "$scratch/hooks"
  printf '%s\n' base > shared.txt
  git add shared.txt
  git commit -qm 'Octopus base'
  base=$(git rev-parse HEAD)

  for branch in a b c; do
    git switch -qc "$branch" "$base"
    printf 'Public change %s\n' "$branch" > "$branch.txt"
    git add "$branch.txt"
    git commit -qm "Add $branch"
    parents+=("$(git rev-parse HEAD)")
  done
  git push "$public" a b c > "$push_log" 2>&1 || fail 'could not seed octopus parents'
  git switch -q a
  git merge -q --no-ff -m 'Octopus merge' b c > "$push_log" 2>&1 || fail 'could not make the octopus merge'
  clean=$(git rev-parse HEAD)
  [[ $(git rev-list --parents -1 HEAD) == "$clean ${parents[*]}" ]] ||
    fail 'expected a merge with three distinct parents'

  printf '%s\n' zebracorn-fixture >> shared.txt
  git add shared.txt
  git commit -q --amend --no-edit
  rm -f "$updates" "$args"
  refused "$public" refs/heads/octopus-planted fixture-term

  git push "$public" "$clean:refs/heads/octopus-clean" > "$push_log" 2>&1 ||
    fail 'the clean octopus did not push'
  landed "$public" refs/heads/octopus-clean "$clean"
)

check_cold_conflict_resolution() (
  local public=$scratch/cold-$1/github.com/cybermonklabs/legion.git
  local seed=$scratch/cold-source-$1 left right i side clean planted untouched commit clone blob branch
  git init -q --bare -b main "$public"
  git init -q -b main "$seed"
  cd -- "$seed"
  git config user.name 'Hook Fixture'
  git config user.email fixture@example.invalid
  git config uploadpack.allowFilter true

  # Spread conflicting blobs across loose-object shards so Git can reproduce the cold remerge.
  for side in base left right; do
    case $side in
      base) printf '%s\n' 'Original public line' > public.txt ;;
      left)
        git switch -qc left
        printf '%s\n' 'One-sided public change' > public.txt
        ;;
      right) git switch -q main ;;
    esac
    for ((i = 1; i <= 50; i++)); do printf '%s %s\n' "$side" "$i" > "conflict-$i.txt"; done
    git add .
    git commit -qm "Write $side version"
  done
  left=$(git rev-parse left)
  right=$(git rev-parse main)
  untouched=$(git rev-parse "$left:public.txt")
  git push "$public" main left left:refs/heads/cold-planted > "$push_log" 2>&1 || fail 'could not seed cold-merge parents'
  landed "$public" refs/heads/main "$right"
  landed "$public" refs/heads/left "$left"
  if git merge --no-commit left > "$push_log" 2>&1; then
    fail 'the cold fixture parents did not conflict'
  fi
  [[ $(git diff --name-only --diff-filter=U | wc -l) -eq 50 ]] ||
    fail 'the cold fixture did not have all 50 conflicts'
  for ((i = 1; i <= 50; i++)); do printf 'Resolved %s\n' "$i" > "conflict-$i.txt"; done
  git add .
  git commit -qm 'Resolve the cold merge'
  clean=$(git rev-parse HEAD)
  git branch cold-clean "$clean"
  printf '%s\n' zebracorn-fixture >> conflict-1.txt
  git add conflict-1.txt
  git commit -q --amend --no-edit
  planted=$(git rev-parse HEAD)
  git branch cold-planted "$planted"

  for side in scan clean planted; do
    clone=$scratch/cold-clone-$1-$side
    branch=cold-$side
    if [[ $side == scan ]]; then branch=cold-clean; fi
    git clone -q --filter=blob:none --no-checkout -b "$branch" "file://$seed" "$clone" > "$push_log" 2>&1 ||
      fail 'could not make a cold partial clone'
    cd -- "$clone"
    git config core.hooksPath "$scratch/hooks"
    [[ $(git config --get remote.origin.partialclonefilter) == blob:none ]] ||
      fail 'the clone does not have the blob filter'
    commit=$(git rev-parse HEAD)
    if [[ $side != planted ]]; then
      [[ $commit == "$clean" ]] || fail 'the cold clone did not select the clean merge'
    else
      [[ $commit == "$planted" ]] || fail 'the cold clone did not select the planted merge'
    fi
    [[ $(git rev-list --parents -1 HEAD) == "$commit $right $left" ]] ||
      fail 'the cold clone does not have both expected parents'
    for blob in "$left:conflict-1.txt" "$right:conflict-1.txt" "$commit:conflict-1.txt" "$untouched"; do
      if GIT_NO_LAZY_FETCH=1 git cat-file -e "$blob" > /dev/null 2>&1; then
        fail "the cold clone already has $blob"
      fi
    done

    case $side in
      scan)
        # The transport can request its own blobs. Check fetch scope independently of git push.
        printf 'refs/heads/cold-clean %s refs/heads/left %s\n' "$commit" "$left" |
          "$scratch/hooks/pre-push" "$public" "$public" > "$push_log" 2>&1 ||
          fail 'the hook refused the clean cold resolution'
        if GIT_NO_LAZY_FETCH=1 git cat-file -e "$untouched" > /dev/null 2>&1; then
          fail 'the hook fetched an unrelated public blob'
        fi
        ;;
      clean)
        git push "$public" HEAD:refs/heads/left > "$push_log" 2>&1 || fail 'the clean cold resolution did not push'
        landed "$public" refs/heads/left "$clean"
        ;;
      planted)
        rm -f "$updates" "$args"
        refused "$public" refs/heads/cold-planted fixture-term HEAD "$left"
        ;;
    esac
  done
)

new_guarded_fixture() {
  git init -q --bare -b main "$2"
  git init -q -b main "$1"
  cd -- "$1"
  git config user.name 'Hook Fixture'
  git config user.email fixture@example.invalid
  git config core.hooksPath "$scratch/hooks"
  printf '%s\n' base > note.txt
  git add note.txt
  git commit -qm 'Fixture base'
}

check_tags() (
  local public=$scratch/tags-$1/github.com/cybermonklabs/legion.git
  local key=$scratch/tag-key-$1 signers=$scratch/tag-signers-$1 merge
  new_guarded_fixture "$scratch/tag-source-$1" "$public"
  git tag -a -m zebracorn-fixture planted-tag
  rm -f "$updates" "$args"
  refused "$public" refs/tags/planted-tag fixture-term refs/tags/planted-tag

  ssh-keygen -q -t ed25519 -N '' -f "$key"
  { printf 'fixture@example.invalid '; cat "$key.pub"; } > "$signers"
  git switch -qc topic
  git commit -qm 'Start topic' --allow-empty
  git switch -q main
  printf '%s\n' 'Public incoming version' > public.txt
  git add public.txt
  git commit -qm 'Change main'
  git -c gpg.format=ssh -c user.signingkey="$key" tag -s -m 'Signed incoming version' incoming
  git push "$public" main topic > "$push_log" 2>&1 || fail 'could not seed signed-tag parents'
  git switch -q topic
  git -c gpg.format=ssh -c gpg.ssh.allowedSignersFile="$signers" \
    merge -q --no-ff --no-edit incoming > "$push_log" 2>&1 || fail 'could not merge the signed tag'
  merge=$(git rev-parse HEAD)
  [[ $(git cat-file commit "$merge") == *$'\nmergetag object '* ]] || fail 'the fixture has no signed merge tag'
  git push "$public" HEAD:refs/heads/topic > "$push_log" 2>&1 || fail 'the signed-tag merge did not push'
  landed "$public" refs/heads/topic "$merge"
)

check_live_proof() (
  local public=$scratch/live-proof-$1/github.com/cybermonklabs/legion.git
  local base published unpublished log
  new_guarded_fixture "$scratch/live-proof-source-$1" "$public"
  git remote add origin "$public"
  base=$(git rev-parse HEAD)
  git push origin main main:refs/heads/scratch > "$push_log" 2>&1 || fail 'could not seed the live-proof fixture'
  git switch -qc prior
  printf '%s\n' zebracorn-fixture >> note.txt
  git commit -qam zebracorn-fixture
  published=$(git rev-parse HEAD)

  # Publish the commit with the term in the destination directly, with no tracking ref for it:
  # only the hook's live lookup shows that the destination holds it.
  git --git-dir="$public" fetch -q "$PWD" refs/heads/prior:refs/heads/prior
  git push origin HEAD:refs/heads/reuse > "$push_log" 2>&1 || fail 'the already-public commit did not push'
  landed "$public" refs/heads/reuse "$published"
  log=$(<"$push_log")
  [[ $log == *"finding in $published is already public on refs/heads/prior"* ]] ||
    fail 'the already-public push was not verified and reported'

  git switch -q main
  printf '%s\n' 'Unpublished variant: zebracorn-fixture' >> note.txt
  git commit -qam 'Add the unpublished variant'
  unpublished=$(git rev-parse HEAD)
  git update-ref refs/remotes/origin/scratch "$unpublished"
  landed "$public" refs/heads/scratch "$base"
  rm -f "$updates" "$args"
  refused origin refs/heads/forged-tip fixture-term
  [[ $(<"$push_log") != *'already public on'* ]] || fail 'the forged tracking tip was accepted as proof'
  landed "$public" refs/heads/scratch "$base"
)

# A finding in a commit that a live branch reaches below its tip passes: the live lookup lists the
# branch, and the walk from its tip shows the commit public. The destination gets the branch
# directly, with no tracking ref for it here, so only the live lookup can prove it.
check_live_history_proof() (
  local public=$scratch/live-history-$1/github.com/cybermonklabs/legion.git
  local planted tip
  new_guarded_fixture "$scratch/live-history-source-$1" "$public"
  git remote add origin "$public"
  git push origin main > "$push_log" 2>&1 || fail 'could not seed the live-history fixture'
  git switch -qc prior
  printf '%s\n' zebracorn-fixture >> note.txt
  git commit -qam zebracorn-fixture
  planted=$(git rev-parse HEAD)
  git commit -q --allow-empty -m 'Build on the planted commit'
  git --git-dir="$public" fetch -q "$PWD" refs/heads/prior:refs/heads/prior
  git switch -qc topic "$planted"
  git commit -q --allow-empty -m 'Build on the planted commit again'
  tip=$(git rev-parse HEAD)
  git push origin HEAD:refs/heads/topic > "$push_log" 2>&1 ||
    fail 'the push of a commit in the history of a live branch was refused'
  landed "$public" refs/heads/topic "$tip"
  [[ $(<"$push_log") == *"finding in $planted is already public in the history of a live branch of "* ]] ||
    fail 'the push did not report its finding as public in the history of a live branch'
)

# A gitleaks that reports another version is refused before any scan, with the version to install:
# the hook's metadata layout relies on how 8.30.1 cuts its input. The stand-in runs the real
# gitleaks for every other command, so a hook that skipped the check would scan and push.
check_wrong_gitleaks_version() (
  local public=$scratch/version-$1/github.com/cybermonklabs/legion.git stub=$scratch/version-bin-$1
  new_guarded_fixture "$scratch/version-source-$1" "$public"
  mkdir -p "$stub"
  cat > "$stub/gitleaks" <<SH
#!/usr/bin/env bash
if [[ \${1:-} == version ]]; then echo 8.31.0; exit 0; fi
exec '$gitleaks' "\$@"
SH
  chmod +x "$stub/gitleaks"
  rm -f "$updates" "$args"
  PATH=$stub:$PATH refused "$public" refs/heads/version-check 'this hook needs Gitleaks 8.30.1 and found 8.31.0'
  [[ $(<"$push_log") == *'install gitleaks 8.30.1, then push again.'* ]] ||
    fail 'the version refusal did not name the gitleaks to install'
)

check_five_cold_merges() (
  local public=$scratch/five-$1/github.com/cybermonklabs/legion.git
  local seed=$scratch/five-source-$1 clone=$scratch/five-clone-$1 trace=$scratch/five-packets-$1
  local i j tip resolved first_parent base_note main_tip wants oid
  new_guarded_fixture "$seed" "$public"
  git config uploadpack.allowFilter true
  git switch -qc topic
  printf '%s\n' 'Topic version' > note.txt
  git commit -qam 'Change topic'
  git switch -q main
  mkdir bulk
  for ((i = 1; i <= 5; i++)); do
    for ((j = 0; j < 32; j++)); do printf 'Main %s %s\n' "$i" "$j" > "bulk/$i-$j"; done
    if ((i == 5)); then printf '%s\n' 'Main version' > note.txt; fi
    git add .
    git commit -qm "Main change $i"
  done
  git push "$public" main topic > "$push_log" 2>&1 || fail 'could not seed the five-merge parents'
  git switch -qc five topic
  for i in 4 3 2 1; do git merge -q --no-ff --no-edit "main~$i" > "$push_log" 2>&1; done
  if git merge --no-commit main > "$push_log" 2>&1; then fail 'the fifth merge did not conflict'; fi
  [[ $(git diff --name-only --diff-filter=U) == note.txt ]] || fail 'the fifth merge did not conflict on note.txt'
  printf '%s\n' 'Resolved version' > note.txt
  git add note.txt
  git commit -qm 'Resolve note'
  tip=$(git rev-parse HEAD)
  resolved=$(git rev-parse HEAD:note.txt)
  first_parent=$(git rev-parse HEAD^1:note.txt)
  # The topic commit's patch reads the note's base version beside its own.
  base_note=$(git rev-parse topic^:note.txt)
  main_tip=$(git rev-parse main)

  git clone -q --filter=blob:none --no-checkout -b five "file://$seed" "$clone" > "$push_log" 2>&1 ||
    fail 'could not make the five-merge cold clone'
  cd -- "$clone"
  git config core.hooksPath "$scratch/hooks"
  git remote add guarded "$public"
  git update-ref refs/remotes/guarded/main refs/remotes/origin/main
  [[ $(git rev-list --count --merges HEAD --not origin/topic origin/main) == 5 ]] ||
    fail 'expected exactly five merges new to the destination'
  for oid in "$resolved" "$first_parent" "$base_note"; do
    if GIT_NO_LAZY_FETCH=1 git cat-file -e "$oid" > /dev/null 2>&1; then fail "cold clone already has $oid"; fi
  done

  # Trace the hook alone so pack generation cannot add unrelated fetch requests. As a push to main,
  # git's update line names main's tip, which leaves out main's own five commits; the topic commit
  # is in the range.
  printf 'refs/heads/five %s refs/heads/main %s\n' "$tip" "$main_tip" |
    GIT_TRACE_PACKET="$trace" "$scratch/hooks/pre-push" guarded "$public" > "$push_log" 2>&1 ||
    fail 'the cold five-merge scan refused a clean push'
  wants=$(awk '/fetch> want / { print $NF }' "$trace" | sort -u)
  [[ $wants == "$(printf '%s\n' "$resolved" "$first_parent" "$base_note" | sort -u)" ]] ||
    fail "the hook asked for the wrong blobs: $wants"
  [[ $(grep -c 'fetch> command=fetch' "$trace") == 1 ]] ||
    fail 'expected one batched fetch for the five merges'
  git push guarded HEAD:refs/heads/topic > "$push_log" 2>&1 || fail 'the five clean merges did not push'
  landed "$public" refs/heads/topic "$tip"
)

# empty_commits <count>: <count> empty commits on the current branch.
empty_commits() {
  local i
  for ((i = 1; i <= $1; i++)); do git commit -q --allow-empty -m "Wide commit $i"; done
}

# live_branch_lists <trace> <public>: how many times the hook listed the live branches of <public>,
# read from the GIT_TRACE2_EVENT file <trace>.
live_branch_lists() {
  grep -F '"event":"start"' "$1" |
    grep -cF ",\"ls-remote\",\"--symref\",\"$2\",\"HEAD\",\"refs/heads/*\"" || true
}

# live_branch_fetches <trace>: how many times the hook fetched a live branch's commits, read from
# the GIT_TRACE2_EVENT file <trace>.
live_branch_fetches() {
  grep -F '"event":"start"' "$1" | grep -F '"fetch"' | grep -cF '"--filter=tree:0"' || true
}

# patch_scanned <trace>: the commits whose patches gitleaks read (its `git log -p ... --no-walk`),
# one a line and sorted, read from the GIT_TRACE2_EVENT file <trace>.
patch_scanned() {
  grep -F '"event":"start"' "$1" | grep -F '"log","-p",' | grep -F '"--no-walk"' |
    grep -oE '"[0-9a-f]{40}"' | tr -d '"' | sort -u || true
}

# The hook runs its live lookup and its fetch of a live branch under timeout. This one, first on
# PATH, refuses `git $REFUSE_GIT` as a remote that cannot be read does, and records that in
# $REFUSED_GIT; the push itself still reaches the destination. Every other command runs under the
# real timeout, $REAL_TIMEOUT.
refusing_timeout=$scratch/refusing-timeout
mkdir -p "$refusing_timeout"
cat > "$refusing_timeout/timeout" <<'SH'
#!/usr/bin/env bash
case " $* " in
  *" git $REFUSE_GIT "*)
    : > "$REFUSED_GIT"
    echo "fatal: the fixture remote refuses git $REFUSE_GIT" >&2
    exit 128 ;;
esac
exec "$REAL_TIMEOUT" "$@"
SH
chmod +x "$refusing_timeout/timeout"
real_timeout=$(command -v timeout) || fail 'no timeout on PATH'

# A push of 33 commits, the fewest that start the live lookup. With every branch tip the lookup
# reports held here, it leaves out the published side branch and the default branch, so only the
# one new commit is scanned, and nothing is fetched.
check_wide_range_narrows() (
  local public=$scratch/wide-$1/github.com/cybermonklabs/legion.git trace=$scratch/wide-trace-$1 tip
  new_guarded_fixture "$scratch/wide-source-$1" "$public"
  git remote add origin "$public"
  git push -q --no-verify origin main > "$push_log" 2>&1 || fail 'could not seed the wide fixture'
  git switch -qc side
  empty_commits 31
  git push -q --no-verify origin side > "$push_log" 2>&1 || fail 'could not publish the side branch'
  git switch -qc topic
  printf '%s\n' 'Wide work' > wide.txt
  git add wide.txt
  git commit -qm 'Add wide work'
  tip=$(git rev-parse HEAD)
  [[ $(git rev-list --count HEAD) == 33 ]] || fail 'the wide push does not send 33 commits'
  rm -f "$trace" "$updates" "$args"
  GIT_TRACE2_EVENT=$trace git push origin HEAD:refs/heads/topic > "$push_log" 2>&1 ||
    fail 'the wide push with live tips held here was refused'
  landed "$public" refs/heads/topic "$tip"
  [[ $(live_branch_lists "$trace" "$public") == 1 ]] || fail 'the wide push did not list the live branches once'
  [[ $(live_branch_fetches "$trace") == 0 ]] || fail 'the wide push fetched a branch this clone holds'
  [[ $(patch_scanned "$trace") == "$tip" ]] ||
    fail "the wide push scanned $(patch_scanned "$trace" | wc -l) commits, not its one new commit"
)

# A branch the destination moved away from a commit with the term (stale), or deleted, keeps its
# tracking ref here at that commit. The tracking ref hides nothing: the 34-commit push still scans
# the commit and is refused.
check_wide_range_gone_branch() (
  local public=$scratch/wide-gone-$1/github.com/cybermonklabs/legion.git trace=$scratch/wide-gone-trace-$1
  local base planted rewritten variant log
  new_guarded_fixture "$scratch/wide-gone-source-$1" "$public"
  git remote add origin "$public"
  base=$(git rev-parse HEAD)
  git push -q --no-verify origin main > "$push_log" 2>&1 || fail 'could not seed the gone-branch fixture'
  for variant in stale deleted; do
    git switch -qC "prior-$variant" "$base"
    printf '%s\n' "zebracorn-fixture $variant" > prior.txt
    git add prior.txt
    git commit -qm "Add prior work ($variant)"
    planted=$(git rev-parse HEAD)
    git push -q --no-verify origin "prior-$variant" > "$push_log" 2>&1 || fail "could not publish prior-$variant"
    case $variant in
      stale)
        # The destination moves the branch to a newer commit without the term.
        rewritten=$(git commit-tree -p "$base" -m 'Rewrite prior' "$base^{tree}")
        git branch -f rewrite "$rewritten"
        git --git-dir="$public" fetch -q "$PWD" "+refs/heads/rewrite:refs/heads/prior-$variant"
        landed "$public" "refs/heads/prior-$variant" "$rewritten"
        ;;
      deleted)
        git --git-dir="$public" update-ref -d "refs/heads/prior-$variant"
        landed "$public" "refs/heads/prior-$variant" ''
        ;;
    esac
    [[ $(git rev-parse "refs/remotes/origin/prior-$variant") == "$planted" ]] ||
      fail "the prior-$variant tracking ref does not name the planted commit"
    [[ -z $(git --git-dir="$public" for-each-ref --contains "$planted") ]] ||
      fail "a branch of the destination still holds the planted commit of prior-$variant"
    git switch -qc "wide-$variant"
    empty_commits 32
    [[ $(git rev-list --count HEAD) == 34 ]] || fail "the $variant wide push does not send 34 commits"
    rm -f "$trace" "$updates" "$args"
    GIT_TRACE2_EVENT=$trace refused origin "refs/heads/wide-$variant" fixture-term
    log=$(<"$push_log")
    [[ $log == *"$planted"* ]] || fail "the $variant refusal did not name the planted commit"
    [[ $log != *'is already public'* ]] || fail "the $variant tracking ref was accepted as proof"
    [[ $(live_branch_lists "$trace" "$public") == 1 ]] ||
      fail "the $variant wide push did not list the live branches once"
    [[ $'\n'$(patch_scanned "$trace")$'\n' == *$'\n'"$planted"$'\n'* ]] ||
      fail "the $variant tracking ref kept the planted commit out of the patch scan"
  done
)

# A live lookup that fails proves nothing. A side branch of 32 commits, the first with the term, is
# published; a 34-commit push on top of it is refused at once while the lookup fails, with no
# commit scanned, and pushes once the lookup works, which leaves the published side branch,
# finding and all, out of the scan.
check_wide_range_failed_lookup() (
  local public=$scratch/wide-lookup-$1/github.com/cybermonklabs/legion.git trace=$scratch/wide-lookup-trace-$1
  local refused_git=$scratch/wide-lookup-refused-$1 tip expected log
  new_guarded_fixture "$scratch/wide-lookup-source-$1" "$public"
  git remote add origin "$public"
  git push -q --no-verify origin main > "$push_log" 2>&1 || fail 'could not seed the lookup fixture'
  git switch -qc side
  printf '%s\n' zebracorn-fixture > side.txt
  git add side.txt
  git commit -qm 'Add side work'
  empty_commits 31
  git push -q --no-verify origin side > "$push_log" 2>&1 || fail 'could not publish the side branch'
  git switch -qc topic
  printf '%s\n' 'Topic work' > topic.txt
  git add topic.txt
  git commit -qm 'Add topic work'
  tip=$(git rev-parse HEAD)
  expected=$(git rev-list HEAD | sort)
  [[ $(wc -l <<< "$expected") == 34 ]] || fail 'the lookup push does not send 34 commits'
  rm -f "$trace" "$updates" "$args" "$refused_git"
  PATH=$refusing_timeout:$PATH REFUSE_GIT=ls-remote REFUSED_GIT=$refused_git REAL_TIMEOUT=$real_timeout \
    GIT_TRACE2_EVENT=$trace refused origin refs/heads/topic \
    "private-names: could not read the live branches of $public: git ls-remote $public failed."
  [[ -e $refused_git ]] || fail 'the wide push never tried the live lookup'
  log=$(<"$push_log")
  [[ $log == *'would send 33 or more commits'*'so nothing was sent. Try the push again.'* ]] ||
    fail 'the refusal did not say why nothing was sent'
  [[ $log != *'is already public'* ]] || fail 'a failed lookup proved a finding public'
  [[ -z $(patch_scanned "$trace") ]] ||
    fail "a failed live lookup still scanned $(patch_scanned "$trace" | wc -l) of 34 commits"
  rm -f "$trace" "$updates" "$args"
  GIT_TRACE2_EVENT=$trace git push origin HEAD:refs/heads/topic > "$push_log" 2>&1 ||
    fail 'the same push was refused with a working lookup'
  landed "$public" refs/heads/topic "$tip"
  log=$(<"$push_log")
  [[ $log != *fixture-term* ]] || fail 'the working lookup still reported the published finding'
  [[ $(patch_scanned "$trace") == "$tip" ]] || fail 'the working lookup did not narrow the scan to the new commit'
)

# When this clone lacks the tip of the destination's default branch, the hook fetches that branch.
# A failed fetch refuses even a clean push, and the same push goes through once the fetch works.
check_wide_range_failed_fetch() (
  local public=$scratch/wide-fetch-$1/github.com/cybermonklabs/legion.git trace=$scratch/wide-fetch-trace-$1
  local refused_git=$scratch/wide-fetch-refused-$1 ahead tip
  new_guarded_fixture "$scratch/wide-fetch-source-$1" "$public"
  git --git-dir="$public" config uploadpack.allowFilter true
  git remote add origin "$public"
  empty_commits 32
  git push -q --no-verify origin main > "$push_log" 2>&1 || fail 'could not seed the fetch fixture'
  # Someone else moves the destination's main ahead; this clone never sees that commit.
  ahead=$(git --git-dir="$public" -c user.name=Other -c user.email=other@example.invalid \
    commit-tree -p main -m 'Move main ahead' 'main^{tree}')
  git --git-dir="$public" update-ref refs/heads/main "$ahead"
  if GIT_NO_LAZY_FETCH=1 git cat-file -e "$ahead" 2> /dev/null; then fail 'this clone holds the new main'; fi
  git switch -qc topic
  printf '%s\n' 'Topic work' > topic.txt
  git add topic.txt
  git commit -qm 'Add topic work'
  tip=$(git rev-parse HEAD)
  [[ $(git rev-list --count HEAD) == 34 ]] || fail 'the fetch push does not send 34 commits'
  rm -f "$trace" "$updates" "$args" "$refused_git"
  PATH=$refusing_timeout:$PATH REFUSE_GIT=fetch REFUSED_GIT=$refused_git REAL_TIMEOUT=$real_timeout \
    refused origin refs/heads/topic 'run `git fetch` of the default branch, then push again'
  [[ -e $refused_git ]] || fail 'the wide push never tried to fetch the default branch'
  [[ $(<"$push_log") == *"could not fetch the live tip of refs/heads/main from $public"* ]] ||
    fail 'the refusal did not name the branch it could not fetch'
  rm -f "$trace" "$updates" "$args"
  GIT_TRACE2_EVENT=$trace git push origin HEAD:refs/heads/topic > "$push_log" 2>&1 ||
    fail 'the same push was refused with a working fetch'
  landed "$public" refs/heads/topic "$tip"
  [[ $(live_branch_fetches "$trace") == 1 ]] || fail 'the hook did not fetch the default branch once'
  [[ $(patch_scanned "$trace") == "$tip" ]] || fail 'the fetched tip did not narrow the scan to the new commit'
)

check_early_hook_exit() {
  local oid i log
  oid=$(git rev-parse HEAD)
  for ((i = 1; i <= 1500; i++)); do
    printf 'refs/heads/main %s refs/heads/fixture-%04d %040d\n' "$oid" "$i" 0
  done > "$scratch/large-update"

  # Git ignores SIGPIPE when it runs a hook.
  if ! log=$(trap '' PIPE; LEGION_TEST_SKIP_INPUT=1 "$scratch/hooks/pre-push" unrelated "$other" \
    < "$scratch/large-update" 2>&1); then
    fail "early exit changed the hook's success: $log"
  fi
  [[ -z $log ]] || fail "early exit printed a pipe error: $log"
}

exercise() {
  local mode=$1 base updated clean_merge
  install_hook "$mode"
  echo "Checking $mode hook"
  git init -q --bare "$public"
  git init -q --bare "$other"
  git init -q -b main "$scratch/work"
  cd -- "$scratch/work"
  git config user.name 'Hook Fixture'
  git config user.email fixture@example.invalid
  git config core.hooksPath "$scratch/hooks"
  git remote add origin "$public"
  git remote add unrelated "$other"
  git commit -qm 'Clean base' --allow-empty
  base=$(git rev-parse HEAD)

  printf '%s\n' zebracorn-fixture > contents.txt
  git add contents.txt
  git commit -qm 'Add a file'
  refused origin refs/heads/content fixture-term
  git config color.ui always
  refused origin refs/heads/color-diff fixture-term
  git config --unset color.ui
  git push unrelated HEAD:refs/heads/content > "$push_log" 2>&1
  landed "$other" refs/heads/content "$(git rev-parse HEAD)"
  git fetch -q unrelated
  rm -f "$updates" "$args"
  refused "$public" refs/heads/direct-url fixture-term
  git remote set-url --push unrelated "$public"
  refused unrelated refs/heads/push-url fixture-term
  if [[ $mode == composed ]]; then check_destinations; fi

  git reset -q --hard "$base"
  git commit -qm 'Mention zebracorn-fixture' --allow-empty
  refused origin refs/heads/message fixture-term

  git reset -q --hard "$base"
  printf '%s\n' 'zebracorn-fixture gitleaks:allow' > contents.txt
  git add contents.txt
  git commit -qm 'Add a file with an inline allow marker'
  refused origin refs/heads/inline-allow fixture-term

  git reset -q --hard "$base"
  printf '%s\n' clean > zebracorn-fixture.txt
  git add zebracorn-fixture.txt
  git commit -qm 'Add a document'
  refused origin refs/heads/path fixture-term

  git reset -q --hard "$base"
  printf '%s\n' '* -diff' > .gitattributes
  printf '%s\n' zebracorn-fixture > contents.txt
  git add .gitattributes contents.txt
  git commit -qm 'Add a file marked binary'
  refused origin refs/heads/no-diff-attribute fixture-term

  git reset -q --hard "$base"
  refused origin refs/heads/zebracorn-fixture fixture-term
  PRIVATE_NAMES_GITLEAKS_CONFIG="$scratch/no-rules.toml" \
    refused origin refs/heads/missing "$scratch/no-rules.toml"

  git switch -qc topic
  git commit -qm 'Clean topic' --allow-empty
  git switch -q main
  git commit -qm 'Clean main' --allow-empty
  git switch -q topic
  git merge -q --no-ff -m 'Merge main' main
  clean_merge=$(git rev-parse HEAD)
  printf '%s\n' zebracorn-fixture > resolution.txt
  git add resolution.txt
  git commit -q --amend --no-edit
  refused origin refs/heads/merge fixture-term
  git reset -q --hard "$clean_merge"
  git push origin HEAD:refs/heads/merge > "$push_log" 2>&1
  landed "$public" refs/heads/merge "$clean_merge"

  git push origin refs/heads/main:refs/heads/clean > "$push_log" 2>&1
  landed "$public" refs/heads/clean "$(git rev-parse main)"
  git commit -qm 'Clean update' --allow-empty
  updated=$(git rev-parse HEAD)
  git push origin refs/heads/topic:refs/heads/merge > "$push_log" 2>&1
  landed "$public" refs/heads/merge "$updated"
  if [[ $mode == composed ]]; then
    printf 'refs/heads/topic %s refs/heads/merge %s\n' "$updated" "$clean_merge" > "$scratch/expected"
    cmp "$scratch/expected" "$updates" || fail 'Legion received different update bytes'
    printf 'leak-check\npre-push\norigin\n%s\n' "$public" > "$scratch/expected"
    cmp "$scratch/expected" "$args" || fail 'Legion received different hook arguments'
    git commit -qm 'Clean change Legion refuses' --allow-empty
    if LEGION_TEST_STATUS=3 git push origin HEAD:refs/heads/merge > "$push_log" 2>&1; then
      fail 'the hook allowed a push Legion refused'
    fi
    landed "$public" refs/heads/merge "$updated"
  fi
  git push origin :refs/heads/merge > "$push_log" 2>&1
  landed "$public" refs/heads/merge ''
  if [[ $mode == composed ]]; then
    check_early_hook_exit
  fi
  rm -f "$updates" "$args"
  check_octopus_merge "$mode"
  check_tags "$mode"
  check_live_proof "$mode"
  check_live_history_proof "$mode"
  check_wrong_gitleaks_version "$mode"
  check_five_cold_merges "$mode"
  check_cold_conflict_resolution "$mode"
  check_malformed_rules
  check_many_known_refs "$mode"
  check_unavailable_promisor "$mode"
  check_wide_range_narrows "$mode"
  check_wide_range_gone_branch "$mode"
  check_wide_range_failed_lookup "$mode"
  check_wide_range_failed_fetch "$mode"
  cd -- "$scratch"
  rm -rf -- "$scratch/work" "$public" "$other"
  rm -f "$updates" "$args"
}

exercise composed
exercise standalone
printf '%s\n' 'PASS: composed and standalone private-name pre-push hooks'
