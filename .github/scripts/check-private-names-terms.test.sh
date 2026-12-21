#!/usr/bin/env bash
# Tests for the fourth rule of `check-private-names.sh`, the deployment's own term list
# (PRIVATE_NAME_TERMS), and for the masking and event handling that came with it: a planted term
# refused in a line and in a path, in any case and by grep's own case folding, its absence passing;
# a path, a named target and another command's message masked so the log never prints a term or a
# fragment of one, overlapping terms and a traced run included; several files a mask prints alike
# counted one by one; the allowed hosts of the committed rules never excusing a term; an unset
# list warning on a pull request's event and a review's, and outside Actions, its stdout saying
# that the list was not checked, and failing on the merge queue's, a push's and a dispatched
# run's; a public-only run (PRIVATE_NAME_PUBLIC_ONLY=yes) checking the committed rules on every
# event and refusing a list it was handed; a terms run (PRIVATE_NAME_RULES=terms) applying the
# list alone, refusing an empty list on every event and a public-only run; a scan of another tree
# (PRIVATE_NAME_SCAN_ROOT) by this checkout's script; the packed Pi plugins' audited upstream
# matches (six compound-engineering files in Pi Legion's tree, copied from the installed package,
# and the NATS client's 62 compiled bytes in Pi Envoy's bundle) passing only as audited, while a
# changed byte, a copy elsewhere, another match, a term, another rule and a path are refused; a
# pull request's text through check-pr-text.sh, list-only (PR_TEXT_LIST_ONLY=yes) too, a
# stranger's login never printed; and private-names-text-rules.sh, which chooses whether
# private-names.yaml's text step is list-only, over local repositories and a stand-in gh.
#
# The terms are placeholders this file and check-private-names-test-lib.sh set, never a real
# term, and every case is named by a neutral label, since this script's own output is the CI log;
# the last case runs the guard over that captured log.
#
# Run from anywhere, after `bun install`: .github/scripts/check-private-names-terms.test.sh
# CI runs it as //.github/scripts:check_private_names_terms_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit
# No tracing: a traced run would print every term the cases below expand.
set +x

# shellcheck source=.github/scripts/check-private-names-test-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-private-names-test-lib.sh"

echo "case: a term of the deployment's own list is refused, in any case, and the log names only its place"
root=$(fixture term)
printf 'line one\nSee the %s runbook.\n' "${planted^^}" > "$root/docs/notes.md"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "annotates the file and line" \
  "$(contains "$out" "^::error file=docs/notes.md,line=2::docs/notes.md:2: names a term of the deployment's own list (PRIVATE_NAME_TERMS)\$")"
check "counts the finding" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

echo "case: a run with the list says how many terms it read, and never a term"
# Each job that maps the secret runs the check once, so its log holds this line once: the proof,
# on a pull request's own run, that the job read the list. An unset list prints the warning
# instead.
terms_read='^check-private-names: PRIVATE_NAME_TERMS: 3 terms read$'
root=$(fixture term-count-line)
run_check "$root"
check "a clean scan names the count of the three placeholder terms" "$(contains "$out" "$terms_read")"
check "once" "$(is "$(grep -c 'terms read' <<< "$out")" 1)"
printf 'the %s notes\n' "$planted" > "$root/docs/notes.md"
run_check "$root"
check "a scan with a hit names the count too" "$(contains "$out" "$terms_read")"
check "prints no spelling of a term" "$(is "$(names_planted "$out")" false)"
run_check_as pull_request "$planted" "$root"
check "one term reads as one term" "$(contains "$out" '^check-private-names: PRIVATE_NAME_TERMS: 1 term read$')"
run_check_as pull_request - "$root"
check "an unset list prints the warning instead" \
  "$(contains "$out" '^::warning::check-private-names: PRIVATE_NAME_TERMS is unset or empty')"
check "and no count" "$(is "$(contains "$out" 'terms\? read')" false)"
clean_pr
run_pr_text
check "the pull request's text check names the count once" \
  "$(is "$(grep -c "$terms_read" <<< "$out")" 1)"

echo "case: with no term in the tree, the list passes and says it ran"
root=$(fixture term-absent)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "names the list and its size" "$(contains "$out" 'or a term of PRIVATE_NAME_TERMS (3 terms)')"
check "warns of nothing" "$(is "$(contains "$out" '::warning::')" false)"

echo "case: a term is a fixed string, whose regex characters match only themselves"
root=$(fixture term-fixed)
printf '%s\n' "${planted_dotted/./X}" > "$root/docs/notes.md"
run_check "$root"
check "a line the term read as a regex would match passes" "$(is "$status" 0)"
printf '%s\n' "${planted_dotted^}" > "$root/docs/notes.md"
run_check "$root"
check "the term itself, in another case, fails" "$(is "$status" 1)"
check "names its line" "$(contains "$out" "docs/notes.md:1: names a term of the deployment's own list")"

echo "case: blank lines, a carriage return and the blanks around a term are dropped"
root=$(fixture term-blanks)
padded=$(printf '\n  %s  \r\n\n\t\n' "$planted")
run_check_as pull_request "$padded" "$root"
check "a clean tree passes, so no empty pattern matched every line" "$(is "$status" 0)"
check "counts the one term" "$(contains "$out" '(1 terms)')"
printf 'the %s notes\n' "$planted" > "$root/docs/notes.md"
run_check_as pull_request "$padded" "$root"
check "the trimmed term still fails" "$(is "$status" 1)"

echo "case: a path holding a term is refused, and the log masks it"
root=$(fixture term-path)
mkdir -p "$root/docs/runbooks"
printf 'clean text\n' > "$root/docs/runbooks/$planted-steps.md"
git -C "$root" add docs/runbooks
run_check "$root"
check "a file name holding a term fails" "$(is "$status" 1)"
check "names the directory it is in" \
  "$(contains "$out" "^::error::docs/runbooks/<name>: names a term of the deployment's own list (PRIVATE_NAME_TERMS) in its path\$")"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

root=$(fixture term-owner-path)
mkdir -p "$root/docs/${planted_owner^^}"
printf 'see %s\n' "$planted_owner" > "$root/docs/${planted_owner^^}/notes.md"
git -C "$root" add docs
run_check "$root"
check "a term that spans two directories fails" "$(is "$status" 1)"
check "masks it where it stands in a line's annotation" \
  "$(contains "$out" "^::error file=docs/<name>/notes.md,line=1::docs/<name>/notes.md:1: names a term")"
check "and in the path's own report" "$(contains "$out" "^::error::docs/<name>/notes.md: names a term")"
check "prints neither half of it" "$(is "$(names_planted "$out")" false)"

echo "case: a path that grep's case folding matches to a term is masked by that same folding"
# Three spellings grep -F -i folds to a term in a UTF-8 locale and Bash's own lowercasing does not:
# a long s for an s and a dotless i for an i, against ASCII terms, and a final sigma for a medial
# one, against a Greek term. Each file is clean inside; only its name names a term.
root=$(fixture term-folding)
folding_terms=$(printf '%s\n' moss lift κοσμοσ)
mkdir -p "$root/docs/a" "$root/docs/b" "$root/docs/c"
printf 'clean text\n' > "$root/docs/a/moſs.md"
printf 'clean text\n' > "$root/docs/b/lıft.md"
printf 'clean text\n' > "$root/docs/c/κοσμος.md"
git -C "$root" add docs
LC_ALL=C.UTF-8 run_check_as pull_request "$folding_terms" "$root"
check "fails, so grep folded each name to its term" "$(is "$status" 1)"
for dir in a b c; do
  check "masks the name in docs/$dir" \
    "$(contains "$out" "^::error::docs/$dir/<name>: names a term of the deployment's own list (PRIVATE_NAME_TERMS) in its path\$")"
done
check "counts the three" "$(contains "$out" '^check-private-names: 3 finding(s)')"
folded=$(LC_ALL=C.UTF-8 grep -i -F -e moss -e lift -e κοσμοσ <<< "$out" || true)
check "prints no spelling grep folds to a term" "$(is "$folded" "")"

echo "case: a Kelvin sign and a dotless i fold to a term the same way in both scan modes"
# The repository scan and a named path's scan, and the masking of each, run one grep with one
# pattern per term, so a spelling one of them folds to a term, the others fold too. A file named
# with a Kelvin sign holds the term in ASCII, so its line is a hit whose path must be masked; a
# file named with a dotless i is clean; a third file holds the dotless spelling in its text.
kelvin=$'\xe2\x84\xaa'
dotless_i=$'\xc4\xb1'
fold_terms=$(printf '%s\n' kelp lift)
for mode in repository named; do
  root=$(fixture "term-fold-$mode")
  mkdir -p "$root/docs/fold"
  printf 'kelp\n' > "$root/docs/fold/${kelvin}ELP.md"
  printf 'clean text\n' > "$root/docs/fold/l${dotless_i}ft.md"
  printf 'about l%sft\n' "$dotless_i" > "$root/docs/fold/plain.md"
  git -C "$root" add docs
  if [ "$mode" = repository ]; then
    LC_ALL=C.UTF-8 run_check_as pull_request "$fold_terms" "$root"
  else
    LC_ALL=C.UTF-8 run_check_as pull_request "$fold_terms" "$root" docs
  fi
  check "$mode: fails" "$(is "$status" 1)"
  check "$mode: masks the Kelvin-sign file's line" \
    "$(contains "$out" '^::error file=docs/fold/<name>,line=1::docs/fold/<name>:1: names a term')"
  check "$mode: masks both folded file names as paths" \
    "$(is "$(grep -c -F -x "::error::docs/fold/<name>: names a term of the deployment's own list (PRIVATE_NAME_TERMS) in its path" <<< "$out")" 2)"
  check "$mode: finds the dotless spelling in a file's text" \
    "$(contains "$out" '^::error file=docs/fold/plain.md,line=1::docs/fold/plain.md:1: names a term')"
  check "$mode: counts the four findings" "$(contains "$out" '^check-private-names: 4 finding(s)')"
  folded=$(LC_ALL=C.UTF-8 grep -i -F -e kelp -e lift -e "$kelvin" -e "l${dotless_i}ft" <<< "$out" || true)
  check "$mode: prints no spelling of either term" "$(is "$folded" "")"
done

echo "case: a file name holding a colon is reported and masked whole"
root=$(fixture term-colon)
printf 'clean text\n' > "$root/docs/prefix:${planted^^}.md"
printf 'the %s notes\n' "$planted" > "$root/docs/a:b,c.md"
git -C "$root" add docs
run_check "$root"
check "fails" "$(is "$status" 1)"
check "masks the whole name that holds the term" \
  "$(contains "$out" "^::error::docs/<name>: names a term of the deployment's own list (PRIVATE_NAME_TERMS) in its path\$")"
check "escapes a clean name's colon and comma in the annotation's file property" \
  "$(contains "$out" '^::error file=docs/a%3Ab%2Cc.md,line=1::docs/a:b,c.md:1: names a term')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

echo "case: two terms that overlap across a path's parts leave no fragment of either"
# sorrel/wicket and wicket/tamarind share their middle part. Masking the first occurrence alone
# would leave the tail of the second in the log.
root=$(fixture term-overlap)
overlap_terms=$(printf '%s\n' sorrel/wicket wicket/tamarind)
mkdir -p "$root/docs/sorrel/wicket/tamarind"
printf 'clean text\n' > "$root/docs/sorrel/wicket/tamarind/notes.md"
git -C "$root" add docs
run_check_as pull_request "$overlap_terms" "$root"
check "fails" "$(is "$status" 1)"
check "masks every part either term touches as one <name>" \
  "$(contains "$out" "^::error::docs/<name>/notes.md: names a term of the deployment's own list (PRIVATE_NAME_TERMS) in its path\$")"
fragments=$(grep -i -E 'sorrel|wicket|tamarind' <<< "$out" || true)
check "prints no part of either term" "$(is "$fragments" "")"

echo "case: several files a mask prints alike count as several findings"
root=$(fixture term-count)
mkdir -p "$root/docs/runbooks"
printf 'clean text\n' > "$root/docs/runbooks/$planted-one.md"
printf 'clean text\n' > "$root/docs/runbooks/$planted-two.md"
printf '%s\n' "$planted" > "$root/docs/runbooks/plain.md"
git -C "$root" add docs
run_check "$root"
check "fails" "$(is "$status" 1)"
check "counts two path findings and one line finding" "$(contains "$out" '^check-private-names: 3 finding(s)')"
check "reports each named file" \
  "$(is "$(grep -c "^::error::docs/runbooks/<name>: names a term" <<< "$out")" 2)"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

echo "case: a named target that holds a term is masked in the summary and in the missing-target error"
root=$(fixture term-target)
mkdir -p "$root/docs/${planted^^}"
printf 'clean text\n' > "$root/docs/${planted^^}/notes.md"
run_check "$root" "docs/${planted^^}"
check "fails on the target's path" "$(is "$status" 1)"
check "the summary names the target masked" "$(contains "$out" '(1 files under docs/<name>)')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
run_check "$root" "docs/${planted^^}/missing.md"
check "a missing target exits 2" "$(is "$status" 2)"
check "names it masked" "$(contains "$out" '^check-private-names: docs/<name>/missing.md does not exist')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

echo "case: another command's message about a path that holds a term is masked"
# find cannot read the locked directory, and says so with its path. Root reads it anyway, so the
# case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  root=$(fixture term-diagnostic)
  mkdir -p "$root/docs/${planted^^}/locked"
  chmod 000 "$root/docs/${planted^^}/locked"
  run_check "$root" docs
  chmod 700 "$root/docs/${planted^^}/locked"
  check "a search that could not read every file exits 2" "$(is "$status" 2)"
  check "names the find that failed" \
    "$(contains "$out" '^check-private-names: find failed over the named paths, so their files are unknown$')"
  check "passes on the command's message" "$(contains "$out" 'docs/<name>/locked')"
  check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
fi

echo "case: a traced run prints no term"
root=$(fixture term-traced)
printf 'https://listener.%s.%s\n' "$internal" "$private_host_suffix" > "$root/docs/notes.md"
mkdir -p "$root/docs/${planted^^}"
printf 'clean text\n' > "$root/docs/${planted^^}/notes.md"
git -C "$root" add docs
set +e
out=$(cd "$root" && bash -x .github/scripts/check-private-names.sh 2>&1)
status=$?
set -e
check "bash -x: fails on its hits" "$(is "$status" 1)"
check "bash -x: the trace and the report together print no spelling of a term" \
  "$(is "$(names_planted "$out")" false)"
set +e
out=$(cd "$root" && env SHELLOPTS=xtrace .github/scripts/check-private-names.sh 2>&1)
status=$?
set -e
check "xtrace in SHELLOPTS: fails on its hits" "$(is "$status" 1)"
check "xtrace in SHELLOPTS: prints no spelling of a term" "$(is "$(names_planted "$out")" false)"

echo "case: an allowed host of the committed rules is no exception for a term"
# Each line passes the committed rules: a reserved example host, and the NATS client's property in
# the bundle that vendors it, each an exception to the host rule.
root=$(fixture term-allowed-hosts)
allowed_example="flax.$internal.$example_host_suffix"
allowed_property="this.$internal.drain"
printf 'Point it at %s.\n' "$allowed_example" > "$root/docs/notes.md"
mkdir -p "$root/$(dirname "$vendored_nats")"
printf '        %s(sv);\n' "$allowed_property" > "$root/$vendored_nats"
git -C "$root" add docs "$vendored_nats"
run_check "$root"
check "under the placeholder list, both pass" "$(is "$status" 0)"
run_check_as pull_request "$(printf '%s\n' "$allowed_example" "$allowed_property")" "$root"
check "listed as terms, they fail" "$(is "$status" 1)"
check "the reserved example host is named" "$(contains "$out" "docs/notes.md:1: names a term of the deployment's own list")"
check "the vendored property is named" "$(contains "$out" "$vendored_nats:1: names a term of the deployment's own list")"

echo "case: the built docs site, scanned as docs-pages.yaml's site_names job scans it"
# That job downloads the site docs-site.yaml's build job built to docs/site/dist and runs the
# check over that path from the checkout's root with the list, on a push, as this case does.
root=$(fixture term-site)
mkdir -p "$root/docs/site/dist/reference"
printf '<p>clean</p>\n' > "$root/docs/site/dist/index.html"
run_check_as push "$planted_terms" "$root" docs/site/dist
check "a clean built site passes on a push" "$(is "$status" 0)"
printf '<pre>The %s tool.</pre>\n' "$planted" > "$root/docs/site/dist/reference/tools.html"
run_check_as push "$planted_terms" "$root" docs/site/dist
check "a built page naming a term fails" "$(is "$status" 1)"
check "names the page and its line" \
  "$(contains "$out" '^::error file=docs/site/dist/reference/tools.html,line=1::docs/site/dist/reference/tools.html:1: names a term')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

echo "case: the packed plugin's dist/ and legion/, scanned as the private-names-packed-plugin action scans them"
# The action lays the tarball's two directories out at packages/claude-envoy below a directory of
# its own, which is no git repository, and runs the checkout's script from that directory with
# PRIVATE_NAME_SCAN_ROOT naming it, over packages/claude-envoy, which holds only those two (this
# case names them): so the vendored NATS client's exception, a path, holds for that client's
# bundle there as in the repository, and for no other file.
plugin_tree="$work/term-plugin-tree"
plugin_paths=(packages/claude-envoy/dist packages/claude-envoy/legion)
# run_tree <tree> <path>...: this checkout's script, run from <tree> with PRIVATE_NAME_SCAN_ROOT
# naming it, over the <path>s, on a merge group with the planted terms.
run_tree() {
  local tree=$1
  shift
  set +e
  out=$(
    export GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS=$planted_terms PRIVATE_NAME_SCAN_ROOT=$tree
    cd "$tree" && "$check_script" "$@" 2>&1
  )
  status=$?
  set -e
}
mkdir -p "$plugin_tree/$(dirname "$vendored_nats")" "$plugin_tree/packages/claude-envoy/legion/skills"
printf 'export {};\n' > "$plugin_tree/$vendored_nats"
printf 'Nothing private here.\n' > "$plugin_tree/packages/claude-envoy/legion/skills/notes.md"
run_tree "$plugin_tree" "${plugin_paths[@]}"
check "a clean packed plugin passes on a merge group" "$(is "$status" 0)"
printf '        this.%s.push(sv);\n' "$internal" > "$plugin_tree/$vendored_nats"
run_tree "$plugin_tree" "${plugin_paths[@]}"
check "the vendored NATS client's property passes in that client's bundle" "$(is "$status" 0)"
cp "$plugin_tree/$vendored_nats" "$plugin_tree/packages/claude-envoy/dist/other.js"
run_tree "$plugin_tree" "${plugin_paths[@]}"
check "the same line in another file of the tree fails" "$(is "$status" 1)"
check "names that file and its line" \
  "$(contains "$out" 'packages/claude-envoy/dist/other\.js:1: names a private internal host')"
check "and not the client's bundle" "$(is "$(contains "$out" "$vendored_nats")" false)"
rm "$plugin_tree/packages/claude-envoy/dist/other.js"
printf 'Ask the %s team.\n' "${planted^}" > "$plugin_tree/packages/claude-envoy/legion/skills/notes.md"
run_tree "$plugin_tree" "${plugin_paths[@]}"
check "a packed file naming a term fails" "$(is "$status" 1)"
check "names the file and its line" \
  "$(contains "$out" 'packages/claude-envoy/legion/skills/notes.md:1: names a term')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

echo "case: the packed Codex plugin's whole package, scanned as the private-names-packed-plugin action scans it"
# The action's Codex mode lays the tarball's whole package/ tree out at packages/claude-envoy below
# a directory of its own, which is no git repository, and runs the checkout's script from that
# directory with PRIVATE_NAME_SCAN_ROOT naming it, over packages/claude-envoy: so every path the
# package ships is read, its dot directory included, and the vendored NATS client's exception holds
# for that client's bundle there, the Claude plugin's same file, and for no other file.
codex_tree="$work/term-codex-tree"
codex_root="$codex_tree/packages/claude-envoy"
codex_files=(.codex-plugin/plugin.json bin/dispatch dist/envoy-channel.js hooks/hooks.json
  skills/dispatch/SKILL.md README.md package.json)
for file in "${codex_files[@]}"; do
  mkdir -p "$codex_root/$(dirname "$file")"
  printf 'Nothing private here.\n' > "$codex_root/$file"
done
run_tree "$codex_tree" packages/claude-envoy
check "a clean packed Codex plugin passes on a merge group" "$(is "$status" 0)"
check "and reads each of its seven files" "$(contains "$out" '(7 files under packages/claude-envoy)$')"
printf '        this.%s.push(sv);\n' "$internal" > "$codex_root/dist/envoy-channel.js"
run_tree "$codex_tree" packages/claude-envoy
check "the vendored NATS client's property passes in that client's bundle" "$(is "$status" 0)"
cp "$codex_root/dist/envoy-channel.js" "$codex_root/dist/dispatch.js"
run_tree "$codex_tree" packages/claude-envoy
check "the same line in another file of the package fails" "$(is "$status" 1)"
check "names that file and its line" \
  "$(contains "$out" 'packages/claude-envoy/dist/dispatch\.js:1: names a private internal host')"
check "and not the client's bundle" "$(is "$(contains "$out" "$vendored_nats")" false)"
rm "$codex_root/dist/dispatch.js"
for file in "${codex_files[@]}"; do
  kept=$(< "$codex_root/$file")
  printf 'Ask the %s team.\n' "${planted^}" > "$codex_root/$file"
  run_tree "$codex_tree" packages/claude-envoy
  check "a term in $file fails" "$(is "$status" 1)"
  check "names $file and its line" "$(contains "$out" "packages/claude-envoy/$file:1: names a term")"
  check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
  printf '%s\n' "$kept" > "$codex_root/$file"
done

# run_tree_as <terms> <tree> <path>...: run_tree under that term list in place of the planted one.
run_tree_as() {
  local list=$1 tree=$2
  shift 2
  set +e
  out=$(
    export GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS=$list PRIVATE_NAME_SCAN_ROOT=$tree
    cd "$tree" && "$check_script" "$@" 2>&1
  )
  status=$?
  set -e
}
# names_text <text> <spelling>: true when the text holds that spelling, in any case.
names_text() { grep -q -i -F -- "$2" <<< "$1" && echo true || echo false; }
sha256_of() {
  local sum
  sum=$(sha256sum < "$1")
  printf '%s' "${sum%% *}"
}
noun=$company_proper
caps=${company_proper^^}

echo "case: the packed Pi Legion plugin's audited compound-engineering files pass only as listed"
# check-private-names.sh lets the listed matches of the proper-noun rule pass in six files of the
# compound-engineering package that the Pi Legion plugin bundles, only while each file's whole
# bytes are the audited ones. Each file is copied from the install bun.lock pins (the target runs
# with the Bun runner's node_modules) and held to its audited SHA-256 before a case uses it. The
# action lays the pi-legion tarball's whole package/ tree out at packages/pi-legion below a
# directory of its own and scans that path from there, as run_tree does.
repo_dir=$(cd "$script_dir/../.." && pwd)
audited_installed=
for candidate in "$repo_dir/packages/pi-legion/node_modules/compound-engineering" \
  "$repo_dir/node_modules/compound-engineering"; do
  if [ -d "$candidate" ]; then
    audited_installed=$candidate
    break
  fi
done
if [ -z "$audited_installed" ]; then
  echo "  FAIL: no compound-engineering package is installed for packages/pi-legion; run bun install first" >&2
  exit 1
fi
audited_files=(docs/guides/ce-babysit-pr.md skills/ce-babysit-pr/scripts/pr-snapshot
  skills/ce-doc-review/references/personas/product-lens-reviewer.md
  tests/ce-babysit-pr-contract.test.ts tests/skill-eval-cell/catalog.ts tests/skill-eval-cell/hosts.ts)
declare -A audited_sha256=(
  [docs/guides/ce-babysit-pr.md]=7417cab9fab235a624ff5aef6eeca73bc71f6f32c9047fe7e08e59a010df12cd
  [skills/ce-babysit-pr/scripts/pr-snapshot]=d792430505be14dd0a515c3a1e8400fb5a33ddcea11be24fc8b1d49a9bf04abb
  [skills/ce-doc-review/references/personas/product-lens-reviewer.md]=ca0348a7e35c0ba563c1fc202fd937346c27bdf065e7111d7b7b2c11cd4bde13
  [tests/ce-babysit-pr-contract.test.ts]=e6f2dd4332975166a0c3e92bd2b5565519f0fd95bbd4a9dccef714afff481772
  [tests/skill-eval-cell/catalog.ts]=bcee99661a0f8a0681711844f56c33b6e657e89115cb9d3aae9ed6d5a6b56874
  [tests/skill-eval-cell/hosts.ts]=9ddbd929cef8c1e9219b3884ba0c9dca723764ee5866175c264dd1de0c32343f
)
declare -A audited_lines=(
  [docs/guides/ce-babysit-pr.md]="159"
  [skills/ce-babysit-pr/scripts/pr-snapshot]="105 109"
  [skills/ce-doc-review/references/personas/product-lens-reviewer.md]="53"
  [tests/ce-babysit-pr-contract.test.ts]="82 93 102 171 195 199"
  [tests/skill-eval-cell/catalog.ts]="483 485"
  [tests/skill-eval-cell/hosts.ts]="41 133"
)
legion_tree="$work/term-pi-legion-tree"
legion_package="$legion_tree/packages/pi-legion"
audited_root="$legion_package/node_modules/compound-engineering"
audited_saved="$work/audited-files"
mismatched=()
for file in "${audited_files[@]}"; do
  mkdir -p "$audited_saved/$(dirname "$file")" "$audited_root/$(dirname "$file")"
  # The install's files may be read-only; each case writes its copies.
  cp "$audited_installed/$file" "$audited_saved/$file"
  chmod u+w "$audited_saved/$file"
  [ "$(sha256_of "$audited_saved/$file")" = "${audited_sha256[$file]}" ] || mismatched+=("$file")
done
check "the six files copied from the installed package hold their audited SHA-256" \
  "$(is "${mismatched[*]}" "")"
if [ ${#mismatched[@]} -gt 0 ]; then
  echo "  FAIL: the installed compound-engineering package is not the one bun.lock pins: ${mismatched[*]}" >&2
  exit 1
fi
# restore_audited: the six files back as audited, and the package's own file clean.
restore_audited() {
  local file
  for file in "${audited_files[@]}"; do cp "$audited_saved/$file" "$audited_root/$file"; done
  printf 'export {};\n' > "$legion_package/dist/index.js"
}
mkdir -p "$legion_package/dist"
printf '{}\n' > "$legion_package/package.json"
restore_audited
run_tree "$legion_tree" packages/pi-legion
check "the six unchanged files pass on a merge group" "$(is "$status" 0)"
noun_rule="(^|[^[:alnum:]])($noun|$caps)([^[:alnum:]]|\$)"
expected=$(printf '%s\n' \
  "docs/guides/ce-babysit-pr.md:159: $noun " \
  "skills/ce-babysit-pr/scripts/pr-snapshot:105: $noun " \
  "skills/ce-babysit-pr/scripts/pr-snapshot:109: $noun " \
  "skills/ce-doc-review/references/personas/product-lens-reviewer.md:53:*$noun*" \
  "tests/ce-babysit-pr-contract.test.ts:82: ${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:93:_${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:102:_${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:171:.${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:195:_${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:199:_${caps}_" \
  "tests/skill-eval-cell/catalog.ts:483:\`$caps:" \
  "tests/skill-eval-cell/catalog.ts:483:\`$caps:" \
  "tests/skill-eval-cell/catalog.ts:485: $caps:" \
  "tests/skill-eval-cell/hosts.ts:41:_${caps}_" \
  "tests/skill-eval-cell/hosts.ts:133:_${caps}_")
found=$(
  for file in "${audited_files[@]}"; do
    grep -n -o -E -e "$noun_rule" -- "$audited_root/$file" | while IFS= read -r match; do
      printf '%s:%s\n' "$file" "$match"
    done || true
  done
)
check "the six files hold the inventory's 15 matches on 14 lines, in grep's order" \
  "$(is "$found" "$expected")"
check "two of them are on line 483 of catalog.ts, so both must pass" \
  "$(is "$(grep -c -F 'tests/skill-eval-cell/catalog.ts:483:' <<< "$found")" 2)"

cp -R "$audited_root" "$legion_package/node_modules/compound-engineering-copy"
run_tree "$legion_tree" packages/pi-legion
check "a copy of the six files below another package's path fails" "$(is "$status" 1)"
check "with one finding for each of the 14 listed lines" \
  "$(contains "$out" '^check-private-names: 14 finding(s)')"
named=true
for file in "${audited_files[@]}"; do
  read -r -a listed <<< "${audited_lines[$file]}"
  for line in "${listed[@]}"; do
    [ "$(contains "$out" "compound-engineering-copy/$file:$line: names the company\$")" = true ] || named=false
  done
done
check "each of those lines named under the company's label" "$named"
check "and no line of the six at their audited path" \
  "$(is "$(contains "$out" 'compound-engineering/[^:]*:[0-9]*: names')" false)"
rm -rf "$legion_package/node_modules/compound-engineering-copy"
mkdir -p "$legion_package/node_modules/superpowers/docs/guides"
cp "$audited_saved/docs/guides/ce-babysit-pr.md" "$legion_package/node_modules/superpowers/docs/guides/"
run_tree "$legion_tree" packages/pi-legion
check "the first file below another dependency's directory fails" "$(is "$status" 1)"
check "named at its listed line there" \
  "$(contains "$out" 'node_modules/superpowers/docs/guides/ce-babysit-pr\.md:159: names the company')"
rm -rf "$legion_package/node_modules/superpowers"

for file in "${audited_files[@]}"; do
  read -r -a listed <<< "${audited_lines[$file]}"
  printf '\n' >> "$audited_root/$file"
  run_tree "$legion_tree" packages/pi-legion
  check "$file with one more byte at its end fails" "$(is "$status" 1)"
  check "each listed line of $file is refused, and no other file's" \
    "$(contains "$out" "^check-private-names: ${#listed[@]} finding(s)")"
  check "named at its first listed line under the company's label" \
    "$(contains "$out" "compound-engineering/$file:${listed[0]}: names the company\$")"
  restore_audited
done
contract=tests/ce-babysit-pr-contract.test.ts
guide=docs/guides/ce-babysit-pr.md
{ printf '\n'; cat "$audited_saved/$contract"; } > "$audited_root/$contract"
run_tree "$legion_tree" packages/pi-legion
check "a line put before the listed findings fails" "$(is "$status" 1)"
check "names the first of them on the line it moved to" \
  "$(contains "$out" "compound-engineering/tests/ce-babysit-pr-contract\.test\.ts:83: names the company\$")"
restore_audited
sed -i "159s/\$/ $noun again./" "$audited_root/$guide"
run_tree "$legion_tree" packages/pi-legion
check "another match on a listed line fails" "$(is "$status" 1)"
check "names that line" "$(contains "$out" "compound-engineering/docs/guides/ce-babysit-pr\.md:159: names the company\$")"
restore_audited

for file in "${audited_files[@]}"; do
  read -r -a listed <<< "${audited_lines[$file]}"
  term=$(grep -m 1 -F -- "$file:${listed[0]}:" <<< "$found" || true)
  term=${term#"$file:${listed[0]}:"}
  run_tree_as "$term" "$legion_tree" packages/pi-legion
  check "the listed text of $file, as a term, fails over the unchanged files" "$(is "$status" 1)"
  check "names $file at that line as a term" \
    "$(contains "$out" "compound-engineering/$file:${listed[0]}: names a term")"
  check "prints no spelling of the word" "$(is "$(names_text "$out" "$noun")" false)"
done
for file in "${audited_files[@]}"; do
  printf 'Ask the %s team.\n' "${planted^}" >> "$audited_root/$file"
  at=$(grep -n -i -F -- "$planted" "$audited_root/$file" | cut -d : -f 1)
  run_tree "$legion_tree" packages/pi-legion
  check "a term planted in $file fails" "$(is "$status" 1)"
  check "names its line as a term" "$(contains "$out" "compound-engineering/$file:$at: names a term")"
  check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
  restore_audited
done

printf 'Ask %s-%s.\n' "$company" "$labs" > "$legion_package/dist/index.js"
run_tree "$legion_tree" packages/pi-legion
check "the company's full name in another file of the package fails beside the six unchanged files" \
  "$(is "$status" 1)"
check "as the one finding" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "under the company's label" "$(contains "$out" 'packages/pi-legion/dist/index\.js:1: names the company$')"
printf 'See %s.\n' "$repo" > "$legion_package/dist/index.js"
run_tree "$legion_tree" packages/pi-legion
check "the deployment repository's name there fails" "$(is "$status" 1)"
check "as the one finding" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "under its own label" \
  "$(contains "$out" 'packages/pi-legion/dist/index\.js:1: names the private deployment repository')"
printf 'var url = "https://listener.%s.%s";\n' "$internal" "$private_host_suffix" > "$legion_package/dist/index.js"
run_tree "$legion_tree" packages/pi-legion
check "an internal host there fails" "$(is "$status" 1)"
check "as the one finding" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "under the host rule's label" \
  "$(contains "$out" 'packages/pi-legion/dist/index\.js:1: names a private internal host$')"
restore_audited
sed -i "159s/\$/ $company.$labs/" "$audited_root/$guide"
run_tree "$legion_tree" packages/pi-legion
check "the company's full name on a listed line fails" "$(is "$status" 1)"
check "names that line" "$(contains "$out" "compound-engineering/docs/guides/ce-babysit-pr\.md:159: names the company\$")"
restore_audited

mkdir -p "$audited_root/docs/$noun"
printf 'Nothing private here.\n' > "$audited_root/docs/$noun/notes.md"
run_tree "$legion_tree" packages/pi-legion
check "a directory of the package named for the company fails" "$(is "$status" 1)"
check "its path is masked in the report" \
  "$(contains "$out" 'compound-engineering/docs/<name>/notes\.md: names the company in its path')"
check "prints no spelling of the word" "$(is "$(names_text "$out" "$noun")" false)"
rm -rf "${audited_root:?}/docs/$noun"
mkdir -p "$audited_root/$repo"
printf 'Nothing private here.\n' > "$audited_root/$repo/notes.md"
run_tree "$legion_tree" packages/pi-legion
check "a directory of the package named for the deployment repository fails" "$(is "$status" 1)"
check "its path is masked in the report" \
  "$(contains "$out" 'compound-engineering/<name>/notes\.md: names the private deployment repository or its Dispatch project key in its path')"
rm -rf "${audited_root:?}/$repo"
printf 'Nothing private here.\n' > "$audited_root/docs/$planted-notes.md"
run_tree "$legion_tree" packages/pi-legion
check "a file of the package whose name holds a term fails" "$(is "$status" 1)"
check "its path is masked in the report" "$(contains "$out" 'compound-engineering/docs/<name>: names a term')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
rm "$audited_root/docs/$planted-notes.md"

echo "case: the packed Pi Envoy plugin's NATS fragments pass only as audited"
# The packed bundle can include the same audited fragment from two upstream service modules.
# Bun's source comment identifies which module contains each copy.
nats_fragment="$work/nats-fragment"
printf '      if (%s) {\n        this.%s.push(sv);\n      }\n' "$internal" "$internal" > "$nats_fragment"
nats_source='// ../../node_modules/.bun/nats@2.29.3/node_modules/nats/lib/nats-base-client/service.js'
nats_ws_source='// ../../node_modules/.bun/nats.ws@1.30.3/node_modules/nats.ws/lib/nats-base-client/service.js'
check "the fragment is 62 bytes" "$(is "$(($(wc -c < "$nats_fragment")))" 62)"
check "with three line feeds and no carriage return" \
  "$(is "$(($(tr -cd '\n' < "$nats_fragment" | wc -c)))/$(($(tr -cd '\r' < "$nats_fragment" | wc -c)))" 3/0)"
check "and its audited SHA-256" \
  "$(is "$(sha256_of "$nats_fragment")" 93d5199339a13d6379b7f9039ad982c69e997089c59111cf205b615e0a242771)"
envoy_tree="$work/term-pi-envoy-tree"
envoy_package="$envoy_tree/packages/pi-envoy"
pi_bundle_file="$envoy_package/dist/envoy.js"
mkdir -p "$envoy_package/dist"
printf '{}\n' > "$envoy_package/package.json"
# pi_bundle <fragment file> <version> <module header + filler line count> [extra line].
# The fragment's second line is line <line count> + 4.
pi_bundle() {
  local i
  {
    printf '// @sjawhar/pi-envoy %s\nvar VERSION = "%s";\n' "$2" "$2"
    printf '%s\n' "$nats_source"
    for ((i = 1; i < $3; i++)); do printf 'var filler%d = %d;\n' "$i" "$i"; done
    cat "$1"
    if [ $# -gt 3 ]; then printf '%s\n' "$4"; fi
    printf 'export { VERSION };\n'
  } > "$pi_bundle_file"
}
pi_bundle "$nats_fragment" 1.4.0 5
run_tree "$envoy_tree" packages/pi-envoy
check "the version-stamped bundle holding the fragment passes on a merge group" "$(is "$status" 0)"
pi_bundle "$nats_fragment" 1.4.1-rc.2 40
run_tree "$envoy_tree" packages/pi-envoy
check "another version stamp, with the fragment on another line, still passes" "$(is "$status" 0)"

{
  printf '%s\n' "$nats_source"
  cat "$nats_fragment"
  printf '%s\n' "$nats_ws_source"
  cat "$nats_fragment"
} > "$pi_bundle_file"
run_tree "$envoy_tree" packages/pi-envoy
check "the Node and WebSocket copies pass together" "$(is "$status" 0)"
printf 'var url = "https://listener.%s.%s";\n' "$internal" "$private_host_suffix" >> "$pi_bundle_file"
run_tree "$envoy_tree" packages/pi-envoy
check "with both audited copies present, a planted internal host still fails" "$(is "$status" 1)"
check "as the only finding" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "under the host rule at the planted line" \
  "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:9: names a private internal host$')"

{ printf '%s\n' '// ../../packages/pi-envoy/extensions/envoy.ts'; cat "$nats_fragment"; } > "$pi_bundle_file"
run_tree "$envoy_tree" packages/pi-envoy
check "an identical fragment under a different source marker fails" "$(is "$status" 1)"
{ printf '%s\n' "${nats_ws_source/@1.30.3/@1.30.4}"; cat "$nats_fragment"; } > "$pi_bundle_file"
run_tree "$envoy_tree" packages/pi-envoy
check "a WebSocket version stamp alone does not invalidate the unchanged fragment" "$(is "$status" 0)"
{ printf '%s\n' "${nats_ws_source/..\/../..\/..\/..}"; cat "$nats_fragment"; } > "$pi_bundle_file"
run_tree "$envoy_tree" packages/pi-envoy
check "a fragment under a different bundle path prefix fails" "$(is "$status" 1)"
{
  printf '%s\n' "$nats_ws_source"
  cat "$nats_fragment"
  printf '%s\n' 'var between = 1;'
  cat "$nats_fragment"
} > "$pi_bundle_file"
run_tree "$envoy_tree" packages/pi-envoy
check "a second fragment in the WebSocket module fails" "$(is "$status" 1)"
check "at the second copy's line" "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:7: names a private internal host$')"

sed 's/(sv)/(sw)/' "$nats_fragment" > "$work/nats-changed"
pi_bundle "$work/nats-changed" 1.4.0 5
run_tree "$envoy_tree" packages/pi-envoy
check "a changed byte inside the fragment fails" "$(is "$status" 1)"
check "names the property's line under the host rule's label" \
  "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:9: names a private internal host$')"
sed 's/$/\r/' "$nats_fragment" > "$work/nats-crlf"
pi_bundle "$work/nats-crlf" 1.4.0 5
run_tree "$envoy_tree" packages/pi-envoy
check "the fragment with carriage returns fails" "$(is "$status" 1)"
printf '        this.%s.push(sv);\n' "$internal" > "$work/nats-line"
pi_bundle "$work/nats-line" 1.4.0 5
run_tree "$envoy_tree" packages/pi-envoy
check "the property's line alone, which the Claude plugin's bundle lets pass, fails here" \
  "$(is "$status" 1)"

{ cat "$nats_fragment"; printf 'var between = 1;\n'; cat "$nats_fragment"; } > "$work/nats-twice"
pi_bundle "$work/nats-twice" 1.4.0 5
run_tree "$envoy_tree" packages/pi-envoy
check "a second copy of the fragment fails" "$(is "$status" 1)"
check "as the one finding" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "at the second copy's line" "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:13: names a private internal host$')"
printf '      if (%s) {\n        this.%s.push(sv); this.%s.push(sv);\n      }\n' "$internal" "$internal" \
  "$internal" > "$work/nats-doubled"
pi_bundle "$work/nats-doubled" 1.4.0 5
run_tree "$envoy_tree" packages/pi-envoy
check "another match on the property's line fails" "$(is "$status" 1)"
check "names that line" "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:9: names a private internal host$')"
pi_bundle "$nats_fragment" 1.4.0 5
cp "$pi_bundle_file" "$envoy_package/dist/other.js"
run_tree "$envoy_tree" packages/pi-envoy
check "the same bundle at another path fails" "$(is "$status" 1)"
check "names that file at the property's line" \
  "$(contains "$out" 'packages/pi-envoy/dist/other\.js:9: names a private internal host$')"
check "and not the bundle" "$(is "$(contains "$out" 'dist/envoy\.js')" false)"
rm "$envoy_package/dist/other.js"

nats_text="this.$internal.push"
run_tree_as "$nats_text" "$envoy_tree" packages/pi-envoy
check "the fragment's permitted text, as a term, fails over the unchanged bundle" "$(is "$status" 1)"
check "names the property's line as a term" "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:9: names a term')"
check "prints no spelling of it" "$(is "$(names_text "$out" "$nats_text")" false)"
pi_bundle "$nats_fragment" 1.4.0 5 "var team = '${planted^}';"
run_tree "$envoy_tree" packages/pi-envoy
check "a term planted outside the fragment fails" "$(is "$status" 1)"
check "as the one finding, the fragment still passing" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "at its line, as a term" "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:11: names a term')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

pi_bundle "$nats_fragment" 1.4.0 5 "var url = 'https://listener.$internal.$private_host_suffix';"
run_tree "$envoy_tree" packages/pi-envoy
check "an internal host outside the fragment fails" "$(is "$status" 1)"
check "as the one finding, the fragment still passing" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "at its line, under the host rule's label" \
  "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:11: names a private internal host$')"
pi_bundle "$nats_fragment" 1.4.0 5 "var owner = '$company.$labs';"
run_tree "$envoy_tree" packages/pi-envoy
check "the company's full name in the bundle fails" "$(is "$status" 1)"
check "at its line, under the company's label" "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:11: names the company$')"
pi_bundle "$nats_fragment" 1.4.0 5 "var source = '$repo';"
run_tree "$envoy_tree" packages/pi-envoy
check "the deployment repository's name in the bundle fails" "$(is "$status" 1)"
check "as the one finding, the fragment still passing" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "at its line, under its own label" \
  "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:11: names the private deployment repository')"
printf '      if (%s) {\n        this.%s.push(sv); // https://listener.%s.%s\n      }\n' "$internal" \
  "$internal" "$internal" "$private_host_suffix" > "$work/nats-mixed"
pi_bundle "$work/nats-mixed" 1.4.0 5
run_tree "$envoy_tree" packages/pi-envoy
check "an internal host on the property's line fails" "$(is "$status" 1)"
check "names that line" "$(contains "$out" 'packages/pi-envoy/dist/envoy\.js:9: names a private internal host$')"
pi_bundle "$nats_fragment" 1.4.0 5
mkdir -p "$envoy_package/dist/$noun"
printf 'export {};\n' > "$envoy_package/dist/$noun/index.js"
run_tree "$envoy_tree" packages/pi-envoy
check "a directory of the bundle's package named for the company fails" "$(is "$status" 1)"
check "its path is masked in the report" \
  "$(contains "$out" 'packages/pi-envoy/dist/<name>/index\.js: names the company in its path')"
rm -rf "${envoy_package:?}/dist/$noun"

echo "case: a release's rendered changelog entries, scanned as the private-names-release-notes action scans them"
# The action downloads the entries a release's build job rendered (release-push.sh fold-notes) to
# $RUNNER_TEMP/private-names-release-notes, outside the checkout, and runs the check over that one
# file from the checkout's root, on a push or a dispatched run; the publish job posts that file.
root=$(fixture term-release-notes)
notes_dir="$work/term-release-notes-runner-temp/private-names-release-notes"
mkdir -p "$notes_dir"
notes="$notes_dir/release-notes.md"
printf '### Fixed\n\n* Keep the inbox order.\n' > "$notes"
for event in push workflow_dispatch; do
  run_check_as "$event" "$planted_terms" "$root" "$notes"
  check "$event: clean entries pass" "$(is "$status" 0)"
done
printf '### Fixed\n\n* Move the %s runbook.\n' "${planted^}" > "$notes"
run_check_as push "$planted_terms" "$root" "$notes"
check "an entry naming a term fails" "$(is "$status" 1)"
check "names the file and its line" "$(contains "$out" 'release-notes\.md:3: names a term')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
run_check_as push "$planted_dotted" "$root" "$notes"
check "the same entry passes under a list without that term, so the finding is the list's" "$(is "$status" 0)"
run_check_as push - "$root" "$notes"
check "a push with no list exits 2, so an unmapped secret releases nothing" "$(is "$status" 2)"
rm "$notes"
run_check_as push "$planted_terms" "$root" "$notes"
check "a missing file exits 2, so an artifact without the entries never passes as clean" "$(is "$status" 2)"

echo "case: an unset or empty list on a pull request's event warns, and keeps the other rules' exit"
root=$(fixture terms-unset-pr)
unset_warning='^::warning::check-private-names: PRIVATE_NAME_TERMS is unset or empty, so only the'
# The command that runs the check with the list from a secrets broker, public-only off.
by_hand='run the check under it: agent-secrets PRIVATE_NAME_TERMS -- env PRIVATE_NAME_PUBLIC_ONLY=no \.github/scripts/check-private-names\.sh \[path\.\.\.\]$'
run_check_as pull_request - "$root"
check "pull_request, unset: exits 0" "$(is "$status" 0)"
check "pull_request, unset: warns that only the rules the script spells ran" "$(contains "$out" "$unset_warning")"
check "pull_request, unset: names no broker command, since a job maps the list from its Environment" \
  "$(is "$(contains "$out" 'agent-secrets')" false)"
run_check_as pull_request "" "$root"
check "an empty list exits 0 and warns the same way" \
  "$(is "$status:$(contains "$out" "$unset_warning")" 0:true)"
run_check_as pull_request "$(printf '\n \n\t')" "$root"
check "a list of blank lines is an empty one" "$(is "$status:$(contains "$out" "$unset_warning")" 0:true)"
run_check_as - - "$root"
check "outside Actions, an unset list warns too" "$(is "$status:$(contains "$out" "$unset_warning")" 0:true)"
check "outside Actions, the warning names the command that reads the list from a secrets broker" \
  "$(contains "$out" "$by_hand")"
printf '%s\n' "$key-7" > "$root/docs/notes.md"
run_check_as pull_request - "$root"
check "a hit of the rules the script spells still fails" "$(is "$status" 1)"
check "and still warns" "$(contains "$out" "$unset_warning")"
check "names the hit" "$(contains "$out" 'docs/notes.md:1: names the private deployment repository')"
# A review on a fork's pull request runs with no secret, as the pull request's own events do, so a
# review event warns the same way and keeps the committed rules' result.
root=$(fixture terms-unset-review)
run_check_as pull_request_review - "$root"
check "pull_request_review, unset: exits 0 and warns" "$(is "$status:$(contains "$out" "$unset_warning")" 0:true)"
check "pull_request_review, unset: names no broker command" "$(is "$(contains "$out" 'agent-secrets')" false)"
run_check_as pull_request_review "" "$root"
check "pull_request_review, empty: exits 0 and warns" "$(is "$status:$(contains "$out" "$unset_warning")" 0:true)"
printf 'line one\n%s\n' "$key-7" > "$root/docs/notes.md"
run_check_as pull_request_review - "$root"
check "pull_request_review, unset, a hit of the rules the script spells: fails" "$(is "$status" 1)"
check "and still warns" "$(contains "$out" "$unset_warning")"
check "names the hit's file and line" "$(contains "$out" 'docs/notes.md:2: names the private deployment repository')"
run_check_as pull_request_review "" "$root"
check "pull_request_review, empty, the same hit: fails, at its line" \
  "$(is "$status:$(contains "$out" 'docs/notes.md:2: names the private deployment repository')" 1:true)"

echo "case: an unset or empty list says on stdout that the deployment's own list was not checked"
# The warning above is stderr's, so a reader of stdout alone would take a pass of the rules this
# script spells for a pass of the list. stdout says, beside the verdict, that the list was not
# checked; outside Actions it ends with the broker command, and on an event it names none.
root=$(fixture terms-unset-stdout)
printf 'Ask the %s team.\n' "${planted^}" > "$root/docs/notes.md"
unchecked="the deployment's own list (PRIVATE_NAME_TERMS) was not checked"
for event in pull_request pull_request_review; do
  stdout_only=yes run_check_as "$event" - "$root"
  check "$event, unset, over a term of the list: exits 0" "$(is "$status" 0)"
  check "$event, unset: its verdict line on stdout says the list was not checked" \
    "$(contains "$out" "^check-private-names: no file or path names .*; $unchecked")"
  check "$event, unset: names no broker command" "$(is "$(contains "$out" 'agent-secrets')" false)"
  stdout_only=yes run_check_as "$event" "" "$root"
  check "$event, empty: exits 0 and says so too" "$(is "$status:$(contains "$out" "$unchecked")" 0:true)"
  check "$event, empty: names no broker command" "$(is "$(contains "$out" 'agent-secrets')" false)"
done
stdout_only=yes run_check_as - - "$root"
check "outside Actions, unset, over a term of the list: exits 0" "$(is "$status" 0)"
check "outside Actions: its verdict line on stdout says the list was not checked" \
  "$(contains "$out" "^check-private-names: no file or path names .*; $unchecked")"
check "and ends with the command that reads the list from a secrets broker" "$(contains "$out" "$by_hand")"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
stdout_only=yes run_check_as pull_request "$planted_terms" "$root"
check "the list that holds the term fails the same file" "$(is "$status" 1)"
check "and says nothing of an unchecked list" "$(is "$(contains "$out" 'was not checked')" false)"
stdout_only=yes run_check_as pull_request "$planted_dotted" "$root"
check "a list without that term passes it" "$(is "$status" 0)"
check "and says nothing of an unchecked list either" "$(is "$(contains "$out" 'was not checked')" false)"
printf '%s\n' "$key-7" >> "$root/docs/notes.md"
stdout_only=yes run_check_as pull_request - "$root"
check "pull_request, unset, a hit of the rules the script spells: fails" "$(is "$status" 1)"
check "and its stdout still says the list was not checked" \
  "$(contains "$out" "^check-private-names: $unchecked")"
check "and names no broker command" "$(is "$(contains "$out" 'agent-secrets')" false)"
stdout_only=yes run_check_as - - "$root"
check "outside Actions, the same hit: fails" "$(is "$status" 1)"
check "and its stdout's line ends with the broker command" \
  "$(contains "$out" "^check-private-names: $unchecked.*$by_hand")"

echo "case: an unset list on the merge queue, a push or a dispatched run fails before it scans"
root=$(fixture terms-unset-queue)
for event in merge_group push workflow_dispatch; do
  run_check_as "$event" - "$root"
  check "$event, unset: exits 2" "$(is "$status" 2)"
  check "$event, unset: says the list is missing" \
    "$(contains "$out" "^::error::check-private-names: PRIVATE_NAME_TERMS is unset or empty on a $event run")"
done
run_check_as merge_group "" "$root"
check "merge_group, empty: exits 2" "$(is "$status" 2)"
run_check_as merge_group "$planted_terms" "$root"
check "merge_group with the list exits 0, so the failure above is the missing list" "$(is "$status" 0)"
printf '%s\n' "$key-7" > "$root/docs/notes.md"
run_check_as merge_group - "$root"
check "merge_group, unset, over a tree with a hit: still exits 2" "$(is "$status" 2)"
check "and reports no finding, having scanned nothing" "$(is "$(contains "$out" 'finding(s)')" false)"

# run_public_only <event> <terms> <root> [path...]: run_check_as with PRIVATE_NAME_PUBLIC_ONLY=yes,
# as CI's jobs that run a pull request's own workflow files run the check.
run_public_only() {
  export PRIVATE_NAME_PUBLIC_ONLY=yes
  run_check_as "$@"
  unset PRIVATE_NAME_PUBLIC_ONLY
}
public_notice='^::notice::check-private-names: a public-only run (PRIVATE_NAME_PUBLIC_ONLY=yes) checked only the rules this script spells'

echo "case: a public-only run checks the rules this script spells on every event, with no list"
# ci.yaml's private-names and pr-title jobs, pr-title.yaml's job, docs-site.yaml's build job and
# the Bazel tests //.github/scripts:check_private_names, //packages/claude-envoy:pack (the packed
# plugin's check), both in test-arm64 legs, and //docs/site:build (the built site's), in a
# test-x86_64 leg, hold no private-name terms and no release credential (the test legs receive
# only the four R2 cache secrets, the others no secret), so they run public-only and say so;
# private-names.yaml's job reads the list, with main's scripts.
root=$(fixture terms-public-only)
for event in pull_request merge_group push workflow_dispatch; do
  run_public_only "$event" - "$root"
  check "$event, public-only: exits 0" "$(is "$status" 0)"
  check "$event, public-only: says only the rules this script spells ran" "$(contains "$out" "$public_notice")"
  check "$event, public-only: no warning or error about the missing list" \
    "$(is "$(contains "$out" 'PRIVATE_NAME_TERMS is unset or empty')" false)"
done
run_public_only merge_group "" "$root"
check "merge_group, public-only, an empty list: exits 0" "$(is "$status" 0)"
printf '%s\n' "$key-7" > "$root/docs/notes.md"
run_public_only merge_group - "$root"
check "merge_group, public-only, a hit of the rules the script spells: fails" "$(is "$status" 1)"
check "names the hit" "$(contains "$out" 'docs/notes.md:1: names the private deployment repository')"

echo "case: a public-only run that holds the list fails before it scans, and prints no term"
root=$(fixture terms-public-only-mapped)
printf 'Ask the %s team.\n' "${planted^}" > "$root/docs/notes.md"
run_public_only merge_group "$planted_terms" "$root"
check "a term list on a public-only run: exits 2" "$(is "$status" 2)"
check "says a public-only run holds no list" \
  "$(contains "$out" '^::error::check-private-names: PRIVATE_NAME_PUBLIC_ONLY=yes, but PRIVATE_NAME_TERMS holds')"
check "reports no finding, having scanned nothing" "$(is "$(contains "$out" 'names a term')" false)"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
export PRIVATE_NAME_PUBLIC_ONLY=maybe
run_check_as pull_request - "$root"
unset PRIVATE_NAME_PUBLIC_ONLY
check "PRIVATE_NAME_PUBLIC_ONLY other than yes or no: exits 2" "$(is "$status" 2)"
check "says which values it takes" "$(contains "$out" 'PRIVATE_NAME_PUBLIC_ONLY must be yes or no')"
export PRIVATE_NAME_PUBLIC_ONLY=no
run_check_as merge_group - "$root"
unset PRIVATE_NAME_PUBLIC_ONLY
check "PRIVATE_NAME_PUBLIC_ONLY=no on the merge queue with no list: exits 2, as unset does" "$(is "$status" 2)"

# run_list_only <event> <terms> <root> [path...]: run_check_as with PRIVATE_NAME_RULES=terms, as
# check-pr-text.sh runs the check in private-names.yaml's text step on an edit of a pull request's
# title or body.
run_list_only() {
  export PRIVATE_NAME_RULES=terms
  run_check_as "$@"
  unset PRIVATE_NAME_RULES
}
list_only_unset='^::error::check-private-names: PRIVATE_NAME_RULES=terms, but PRIVATE_NAME_TERMS is unset or empty'

echo "case: a terms run applies the deployment's list alone"
root=$(fixture terms-list-only)
{
  printf 'the %s repository\n' "$repo"
  printf 'As %s Labs found.\n' "$company_proper"
  printf 'https://listener.%s.%s\n' "$internal" "$private_host_suffix"
} > "$root/docs/notes.md"
mkdir -p "$root/docs/$key-7"
printf 'clean text\n' > "$root/docs/$key-7/runbook.md"
git -C "$root" add docs
run_list_only pull_request_target "$planted_terms" "$root"
check "the rules this script spells are not applied: a tree only they refuse passes" "$(is "$status" 0)"
check "reports no finding" "$(is "$(contains "$out" 'finding(s)')" false)"
check "says how many terms it read" "$(contains "$out" '^check-private-names: PRIVATE_NAME_TERMS: 3 terms read$')"
printf 'Ask the %s team.\n' "${planted^}" >> "$root/docs/notes.md"
run_list_only pull_request_target "$planted_terms" "$root"
check "a term in the same tree: fails" "$(is "$status" 1)"
check "names the term's line" "$(contains "$out" 'docs/notes.md:4: names a term')"
check "names no line or path of the rules this script spells" \
  "$(is "$(contains "$out" 'names the private deployment repository'):$(contains "$out" 'names the company'):$(contains "$out" 'names a private internal host')" false:false:false)"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

echo "case: a terms run with no list fails with exit 2 on every event, before it scans"
root=$(fixture terms-list-only-unset)
printf 'Ask the %s team.\n' "${planted^}" > "$root/docs/notes.md"
for event in pull_request_target pull_request -; do
  run_list_only "$event" - "$root"
  check "${event/#-/no event}, unset: exits 2" "$(is "$status" 2)"
  check "${event/#-/no event}, unset: says a terms run needs the list" "$(contains "$out" "$list_only_unset")"
done
run_list_only pull_request "" "$root"
check "an empty list: exits 2" "$(is "$status" 2)"
run_list_only pull_request "$(printf '\n \n\t')" "$root"
check "a list of blank lines: exits 2" "$(is "$status" 2)"
check "and scans nothing" "$(is "$(contains "$out" 'finding(s)\|no file or path names')" false)"

echo "case: a terms run refuses PRIVATE_NAME_PUBLIC_ONLY=yes, before it scans, and prints no term"
root=$(fixture terms-list-only-public)
printf 'Ask the %s team.\n' "${planted^}" > "$root/docs/notes.md"
export PRIVATE_NAME_PUBLIC_ONLY=yes
run_list_only merge_group - "$root"
check "public-only with no list: exits 2" "$(is "$status" 2)"
check "says the two modes exclude each other" \
  "$(contains "$out" '^::error::check-private-names: PRIVATE_NAME_RULES=terms and PRIVATE_NAME_PUBLIC_ONLY=yes')"
run_list_only pull_request_target "$planted_terms" "$root"
check "public-only with the list: exits 2" "$(is "$status" 2)"
check "reports no finding, having scanned nothing" "$(is "$(contains "$out" 'names a term')" false)"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
unset PRIVATE_NAME_PUBLIC_ONLY
export PRIVATE_NAME_RULES=some
run_check_as pull_request_target "$planted_terms" "$root"
unset PRIVATE_NAME_RULES
check "PRIVATE_NAME_RULES other than all or terms: exits 2" "$(is "$status" 2)"
check "says which values it takes" "$(contains "$out" 'PRIVATE_NAME_RULES must be all or terms')"

echo "case: PRIVATE_NAME_SCAN_ROOT scans another tree with this checkout's script"
# private-names.yaml's job checks main out at trusted/ and the pull request's head at
# candidate/, and runs trusted/'s script with PRIVATE_NAME_SCAN_ROOT naming candidate/: the head's
# files are read as data, and its own copy of the script, here one that passes everything, never
# runs.
# run_scan_root <terms> <script root> <scan root>: the script of <script root> over <scan root>.
run_scan_root() {
  set +e
  out=$(
    export GITHUB_EVENT_NAME=pull_request_target PRIVATE_NAME_TERMS=$1 PRIVATE_NAME_SCAN_ROOT=$3
    cd "$work" && "$2/.github/scripts/check-private-names.sh" 2>&1
  )
  status=$?
  set -e
}
trusted=$(fixture terms-scan-trusted)
candidate=$(fixture terms-scan-candidate)
rm "$candidate/.github/scripts/check-private-names.sh"
printf '#!/bin/sh\nexit 0\n' > "$candidate/.github/scripts/check-private-names.sh"
chmod +x "$candidate/.github/scripts/check-private-names.sh"
printf 'Also clean.\n' > "$candidate/docs/extra.md"
git -C "$candidate" add .github/scripts/check-private-names.sh docs/extra.md
printf 'Ask the %s team.\n' "${planted^}" > "$candidate/docs/notes.md"
run_scan_root "$planted_terms" "$trusted" "$candidate"
check "a term in the scanned tree fails, under the trusted script" "$(is "$status" 1)"
check "names the file by its path from the scanned tree's root" "$(contains "$out" 'docs/notes.md:1: names a term')"
check "counts the scanned tree's files" "$(contains "$out" '3 files in the repository')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
printf 'Nothing private here.\n' > "$candidate/docs/notes.md"
printf 'Ask the %s team.\n' "${planted^}" > "$trusted/docs/notes.md"
run_scan_root "$planted_terms" "$trusted" "$candidate"
check "a term in the script's own tree is not read: exits 0" "$(is "$status" 0)"
run_scan_root "$planted_terms" "$trusted" "$work/no-such-tree"
check "a scan root that is no directory: exits 2" "$(is "$status" 2)"
check "says the scan root is no directory" "$(contains "$out" 'PRIVATE_NAME_SCAN_ROOT is no directory')"

echo "case: a pull request's clean text passes with the list set"
run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
check "a clean title, body, branch, commit and no comment pass" "$(is "$status" 0)"

echo "case: a pull request's title naming a term"
run_pr_text "fix(dispatch): keep the $planted order" "Refs LEGION-7" "fix: keep the order"
check "a title naming a term fails" "$(is "$status" 1)"
check "names the title" "$(contains "$out" 'title:1: names a term')"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

echo "case: a pull request's commit message naming a term"
run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" \
  "$(printf 'fix: keep the order\n\nAs the %s runbook says.\n' "$planted_dotted")"
check "a commit message naming a term fails" "$(is "$status" 1)"
check "names the commit text's line" "$(contains "$out" 'commits:3: names a term')"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

echo "case: a pull request's text naming a term of the deployment's own list"
run_pr_text "fix(dispatch): keep the inbox order" "$(printf 'Line one.\nThe %s runbook says so.\n' "$planted")" \
  "fix: keep the order"
check "a body naming a term fails" "$(is "$status" 1)"
check "names the body's line" "$(contains "$out" "body:2: names a term of the deployment's own list (PRIVATE_NAME_TERMS)")"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order" "fix/$planted-steps"
check "a branch naming a term fails" "$(is "$status" 1)"
check "names the branch" "$(contains "$out" 'branch:1: names a term')"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

clean_pr
items 101 "Looks good." 102 "Owned by ${planted_owner^^}." > "$work/comments.1"
run_pr_text
check "an issue comment naming a term fails" "$(is "$status" 1)"
check "names the comment by its id and line" "$(contains "$out" 'comment:102:1: names a term')"
check "tells the reader to re-run private-names.yaml's run too, which checks the list" \
  "$(contains "$out" "private-names.yaml's run, which posts private-names")"
check "prints neither half of the term" "$(is "$(names_planted "$out")" false)"

echo "case: a stranger whose login holds a term is skipped without the login"
clean_pr
items 407 "fine" > "$work/comments.1"
by "${planted}-fan" User NONE "$work/comments.1"
run_pr_text
check "a stranger's clean comment passes" "$(is "$status" 0)"
check "names the skipped comment by its author's association" \
  "$(contains "$out" '^skipped comment:407: its author (NONE) is not trusted$')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

echo "case: a pull request's text with the list unset, on a pull request and on the merge queue"
clean_pr
GITHUB_EVENT_NAME=pull_request PRIVATE_NAME_TERMS='' run_pr_text
check "a pull request's run passes clean text" "$(is "$status" 0)"
check "and warns that the list did not run" "$(contains "$out" "$unset_warning")"
check "its receipt says no term was checked: the title rule and rules 1 to 3, not rule 4" \
  "$(receipt_is "$out" no-list '["title","1","2","3"]' 2026-12-18T09:30:00Z)"
clean_pr
GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS='' run_pr_text
check "a merge group's run fails with exit 2, the pr-title job's failure" "$(is "$status" 2)"
check "says the list is missing" \
  "$(contains "$out" '::error::check-private-names: PRIVATE_NAME_TERMS is unset or empty on a merge_group run')"
check "prints no receipt, since the check refused the run and applied no rule" "$(is "$(receipts "$out")" 0)"
clean_pr
export PRIVATE_NAME_PUBLIC_ONLY=yes
GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS='' run_pr_text
unset PRIVATE_NAME_PUBLIC_ONLY
check "a public-only merge group's run passes clean text" "$(is "$status" 0)"
check "and says only the rules this script spells ran" "$(contains "$out" "$public_notice")"
check "its receipt names the public-only mode, the title rule and rules 1 to 3" \
  "$(receipt_is "$out" public-only '["title","1","2","3"]' 2026-12-18T09:30:00Z)"

echo "case: a pull request's text check that did not reach its verdict prints no receipt"
# check-pr-text.sh and gh-read.sh copied beside a stand-in check-private-names.sh, so the check can
# end as no finished run of it does: killed after it read the list, not started, or stopped partway
# before its closing line.
stubbed="$work/stubbed-check"
mkdir -p "$stubbed"
cp "$script_dir/check-pr-text.sh" "$script_dir/gh-read.sh" "$stubbed/"
real_pr_text_script=$pr_text_script
pr_text_script="$stubbed/check-pr-text.sh"
# stub_check <shell text>: the stand-in check, which runs that text.
stub_check() {
  printf '#!/usr/bin/env bash\n%s\n' "$1" > "$stubbed/check-private-names.sh"
  chmod +x "$stubbed/check-private-names.sh"
}
stub_check 'echo "check-private-names: PRIVATE_NAME_TERMS: 3 terms read"; kill -KILL $$'
clean_pr
GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a check killed after it read the list: the run fails with the check's exit" "$(is "$status" 137)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
stub_check 'echo "check-private-names: PRIVATE_NAME_TERMS: 3 terms read"; exit 1'
GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a check that stops partway with exit 1, before its closing line: the run fails" "$(is "$status" 1)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
chmod -x "$stubbed/check-private-names.sh"
GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a check that does not start: the run fails with the shell's exit" "$(is "$status" 126)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
export PRIVATE_NAME_PUBLIC_ONLY=yes
GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS='' run_pr_text
check "public-only, a check that does not start: prints no receipt" "$(is "$(receipts "$out")" 0)"
unset PRIVATE_NAME_PUBLIC_ONLY
pr_text_script=$real_pr_text_script
# The report's sed fails on a temporary directory whose name holds a parenthesis, and loses the
# check's report with it: the run has no verdict, whatever the check's own exit was.
mkdir -p "$work/tmp(x"
TMPDIR="$work/tmp(x" GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS='' run_pr_text
check "a lost report: exits 2, the check's refusal, not sed's 1" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
TMPDIR="$work/tmp(x" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a lost report from a check that passed: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
# A read of the check's report that fails (grep's exit 2) is no "absent", and a receipt jq cannot
# write is no empty receipt: each leaves the run with no verdict. Shims put first on PATH fail only
# the receipt's own grep and jq calls and run the real tools for every other call.
shims="$work/receipt-shims"
mkdir -p "$shims"
printf '#!/usr/bin/env bash\nif [ "${1-}" = -qE ] && [[ ${2-} == *"PRIVATE_NAME_TERMS: [0-9]+ terms? read"* ]]; then exit 2; fi\nexec %q "$@"\n' \
  "$(command -v grep)" > "$shims/grep"
chmod +x "$shims/grep"
clean_pr
PATH="$shims:$PATH" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a failed read of the report's term count: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
check "and says why" "$(contains "$out" "^::error::check-pr-text: the check's report could not be read")"
rm "$shims/grep"
printf '#!/usr/bin/env bash\nfor a in "$@"; do if [ "$a" = mode ]; then exit 5; fi; done\nexec %q "$@"\n' \
  "$(command -v jq)" > "$shims/jq"
chmod +x "$shims/jq"
PATH="$shims:$PATH" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a receipt jq cannot write: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt, not an empty one" "$(is "$(grep -c '^PR_TEXT_RECEIPT' <<< "$out" || true)" 0)"
check "and says why" "$(contains "$out" "^::error::check-pr-text: the receipt could not be written")"
rm "$shims/jq"
# A report the script cannot print (its cat fails), and a receipt line it cannot print, each leave
# exit 2 too, not set -e's 1. The cat shim fails only on the report; BASH_ENV defines a printf that
# fails only for the receipt's format, and runs the builtin otherwise.
printf '#!/usr/bin/env bash\nif [ "${1-}" != "${1%%/report}" ]; then exit 1; fi\nexec %q "$@"\n' \
  "$(command -v cat)" > "$shims/cat"
chmod +x "$shims/cat"
PATH="$shims:$PATH" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a report cat cannot print: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
check "and says why" "$(contains "$out" "^::error::check-pr-text: the check's report could not be printed")"
rm "$shims/cat"
printf '%s\n' "printf() { if [ \"\${1-}\" = 'PR_TEXT_RECEIPT %s\\n' ]; then return 1; fi; builtin printf \"\$@\"; }" \
  > "$shims/no-receipt-printf.sh"
BASH_ENV="$shims/no-receipt-printf.sh" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a receipt line that cannot be printed: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
check "and says why" "$(contains "$out" "^::error::check-pr-text: the receipt could not be printed")"
rm "$shims/no-receipt-printf.sh"

echo "case: a pull request's text in a list-only run: the list alone, no title rule, and its receipt"
list_only_body=$(printf 'As %s Labs found.\nRefs LEGION-7' "$company_proper")
write_pr_text "Keep the inbox order" "$list_only_body" "fix: keep the order" "fix/$key-7"
GITHUB_EVENT_NAME=pull_request_target PR_TEXT_LIST_ONLY=yes run_pr_text
check "a title that is no conventional commit subject, and a body and branch only the rules the script spells refuse, pass" \
  "$(is "$status" 0)"
check "says nothing of the title rule" "$(is "$(contains "$out" 'conventional commit subject')" false)"
check "names no line of the rules the script spells" "$(is "$(contains "$out" 'names the')" false)"
check "its receipt names the list-only mode, rule 4 alone, #7 at the event's head and updated_at" \
  "$(receipt_is "$out" list-only '["4"]' 2026-12-18T09:30:00Z)"
write_pr_text "fix(dispatch): keep the inbox order [skip ci]" "Refs LEGION-7" "fix: keep the order" "fix/$key-7"
GITHUB_EVENT_NAME=pull_request_target PR_TEXT_LIST_ONLY=yes run_pr_text
check "a title holding a CI skip marker passes, the title rule being pr-title.yaml's" "$(is "$status" 0)"
check "says nothing of the skip marker" "$(is "$(contains "$out" 'CI skip marker')" false)"
check "its receipt names rule 4 alone" "$(receipt_is "$out" list-only '["4"]' 2026-12-18T09:30:00Z)"
GITHUB_EVENT_NAME=pull_request PRIVATE_NAME_PUBLIC_ONLY=yes PRIVATE_NAME_TERMS='' run_pr_text
check "a public-only run over the same title fails" "$(is "$status" 1)"
check "  naming the skip marker" "$(contains "$out" '^::error::PR title holds a CI skip marker')"
write_pr_text "Keep the inbox order" "$(printf '%s\nThe %s runbook says so.' "$list_only_body" "$planted")" "fix: keep the order"
GITHUB_EVENT_NAME=pull_request_target PR_TEXT_LIST_ONLY=yes run_pr_text
check "a body naming a term fails" "$(is "$status" 1)"
check "names the body's line" "$(contains "$out" 'body:3: names a term')"
check "does not print the term" "$(is "$(names_planted "$out")" false)"
clean_pr
for event in pull_request_target pull_request; do
  GITHUB_EVENT_NAME=$event PR_TEXT_LIST_ONLY=yes PRIVATE_NAME_TERMS='' run_pr_text
  check "$event, list-only with no list: exits 2" "$(is "$status" 2)"
  check "$event, list-only with no list: says a terms run needs the list" "$(contains "$out" "$list_only_unset")"
  check "$event, list-only with no list: prints no receipt" "$(is "$(receipts "$out")" 0)"
done
GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_PUBLIC_ONLY=yes PR_TEXT_LIST_ONLY=yes PRIVATE_NAME_TERMS='' run_pr_text
check "list-only and public-only: exits 2" "$(is "$status" 2)"
check "and reads nothing from GitHub" "$(is "$(wc -l < "$work/calls")" 0)"
PR_TEXT_LIST_ONLY=maybe run_pr_text
check "PR_TEXT_LIST_ONLY other than yes or no: exits 2, and reads nothing" \
  "$(is "$status:$(wc -l < "$work/calls")" 2:0)"

echo "case: private-names.yaml's text step is list-only only where the base is main, the head keeps the check's four files and GitHub runs its pull_request workflows"
# private-names-text-rules.sh, which private-names.yaml runs from main's checkout, decides it. The
# pull request's history is a bare repository served as GITHUB_SERVER_URL, holding main and each
# case's head as refs/pull/7/head; the head is checked out at depth 1, as actions/checkout leaves
# it; and a stand-in gh answers the two reads, GitHub's compare of main's commit with the head (its
# merge_base_commit, from $rules_dir/merge-base) and the pull request's mergeable state (from
# $rules_dir/mergeable), each refused while $rules_dir/<read>-refused exists, and logs each call.
rules_dir="$work/text-rules"
rules_src="$rules_dir/src"
rules_remote="$rules_dir/remote/example/repo"
rules_paths=(.github/workflows/pr-title.yaml .github/scripts/check-pr-text.sh .github/scripts/check-private-names.sh
  .github/scripts/gh-read.sh)
rules_git() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name=Dev -c user.email=dev@example.com "$@"
}
mkdir -p "$rules_src" "$rules_dir/bin" "$rules_dir/remote/example"
rules_git -C "$rules_src" init -q -b main
for path in "${rules_paths[@]}" docs/notes.md; do
  mkdir -p "$rules_src/${path%/*}"
  printf '# %s as main has it\n' "$path" > "$rules_src/$path"
done
rules_git -C "$rules_src" add -A
rules_git -C "$rules_src" commit -q -m "main: the check"
rules_base=$(rules_git -C "$rules_src" rev-parse main)
rules_git clone -q --bare "$rules_src" "$rules_remote"
rules_git -C "$rules_remote" config uploadpack.allowFilter true
rules_git -C "$rules_remote" config uploadpack.allowAnySHA1InWant true
echo MERGEABLE > "$rules_dir/mergeable"
cat > "$rules_dir/bin/gh" <<'GH'
#!/usr/bin/env bash
# One line a call, a multi-line GraphQL query's newlines read as blanks.
call="$*"
printf '%s\n' "${call//$'\n'/ }" >> "$RULES_DIR/calls"
filter=${!#}
case "$1 $2" in
  "api repos/example/repo/compare/"*)
    [ ! -e "$RULES_DIR/compare-refused" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    jq -n --arg sha "$(< "$RULES_DIR/merge-base")" '{merge_base_commit: {sha: $sha}}' | jq -r "$filter" ;;
  "api graphql")
    [ ! -e "$RULES_DIR/mergeable-refused" ] || { echo "gh: Something went wrong" >&2; exit 1; }
    jq -n --arg state "$(< "$RULES_DIR/mergeable")" '{data: {repository: {pullRequest: {mergeable: $state}}}}' |
      jq -r "$filter" ;;
  *) echo "unexpected gh call: $*" >&2; exit 3 ;;
esac
GH
chmod +x "$rules_dir/bin/gh"
# rules_case <from> <message> <edit>: a head branched from <from>, with <edit> run in its tree and
# committed with <message>, pushed beside main as refs/pull/7/head and checked out at depth 1; the
# event names it, with main as its base and the repository's default branch, and the merge base the
# stand-in answers is git's own.
rules_case() {
  rules_git -C "$rules_src" checkout -q -f -B head "$1"
  (cd "$rules_src" && eval "$3")
  rules_git -C "$rules_src" add -A
  rules_git -C "$rules_src" commit -q --allow-empty -m "$2"
  rules_head=$(rules_git -C "$rules_src" rev-parse HEAD)
  rules_git -C "$rules_src" push -q --force "$rules_remote" main HEAD:refs/pull/7/head
  rules_git -C "$rules_src" merge-base main HEAD > "$rules_dir/merge-base"
  jq -n --arg head "$rules_head" \
    '{pull_request: {number: 7, head: {sha: $head}, base: {ref: "main"}}, repository: {default_branch: "main"}}' \
    > "$rules_dir/event.json"
  rm -rf "$rules_dir/head"
  rules_git init -q "$rules_dir/head"
  rules_git -C "$rules_dir/head" fetch -q --depth 1 --no-tags "file://$rules_remote" refs/pull/7/head
  rules_git -C "$rules_dir/head" checkout -q --detach FETCH_HEAD
}
# run_text_rules: the script as private-names.yaml's step runs it, from main's commit, over the
# head's checkout; sets `out`, `status` and `decision`, the list_only it wrote to GITHUB_OUTPUT.
run_text_rules() {
  : > "$rules_dir/calls"
  : > "$rules_dir/output"
  set +e
  out=$(GITHUB_EVENT_PATH="$rules_dir/event.json" GITHUB_REPOSITORY=example/repo \
    GITHUB_SHA="$(rules_git -C "$rules_src" rev-parse main)" GITHUB_SERVER_URL="file://$rules_dir/remote" \
    GITHUB_OUTPUT="$rules_dir/output" GH_TOKEN=stand-in RULES_DIR="$rules_dir" GIT_CONFIG_GLOBAL=/dev/null \
    GIT_CONFIG_NOSYSTEM=1 PATH="$rules_dir/bin:$PATH" "$script_dir/private-names-text-rules.sh" "$rules_dir/head" 2>&1)
  status=$?
  set -e
  decision=$(sed -n 's/^list_only=//p' "$rules_dir/output")
}
rules_case main "fix: keep the order" 'printf "more\n" >> docs/notes.md'
run_text_rules
check "the four files as at the merge base, mergeable, no skip annotation: list-only" "$(is "$status:$decision" 0:yes)"
check "reads GitHub's compare of main's commit with the event's head" \
  "$(contains "$(< "$rules_dir/calls")" "^api repos/example/repo/compare/$(rules_git -C "$rules_src" rev-parse main)\.\.\.$rules_head")"
check "reads #7's mergeable state" "$(contains "$(< "$rules_dir/calls")" '^api graphql .*number=7')"
check "says the text step applies the list alone" "$(contains "$out" 'the text step applies the list alone$')"
# A stacked pull request retargeted to main and retitled in one edit.
jq '.changes = {base: {ref: {from: "feature"}}, title: {from: "fix: the old title"}}' "$rules_dir/event.json" \
  > "$rules_dir/event-base.json"
mv "$rules_dir/event-base.json" "$rules_dir/event.json"
run_text_rules
check "an edit that changes the base beside the title: every rule, naming the base, and nothing is read" \
  "$(is "$status:$decision:$(contains "$out" 'changes its base')::$(cat "$rules_dir/calls")" "0:no:true::")"
# A task pull request into a join branch cut from main: its merge commit, which pr-title.yaml's run
# checks out, takes its copies of the four from the join branch and the head together, so the
# comparison with main does not establish which copies that run applies.
rules_case main "fix: keep the order" 'printf "more\n" >> docs/notes.md'
jq '.pull_request.base.ref = "legion/INFRA-1234"' "$rules_dir/event.json" > "$rules_dir/event-base.json"
mv "$rules_dir/event-base.json" "$rules_dir/event.json"
run_text_rules
check "a title edit of a pull request into legion/INFRA-1234 that keeps the base: every rule, naming the base, and nothing is read" \
  "$(is "$status:$decision:$(contains "$out" 'the base of #7 is legion/INFRA-1234, not main')::$(cat "$rules_dir/calls")" "0:no:true::")"
jq '.pull_request.base.ref = "main" | .repository.default_branch = "trunk"' "$rules_dir/event.json" > "$rules_dir/event-base.json"
mv "$rules_dir/event-base.json" "$rules_dir/event.json"
run_text_rules
check "a pull request into main where the event names trunk the default branch: every rule, naming both" \
  "$(is "$status:$decision:$(contains "$out" 'the base of #7 is main, not trunk')" "0:no:true")"
jq 'del(.repository)' "$rules_dir/event.json" > "$rules_dir/event-base.json"
mv "$rules_dir/event-base.json" "$rules_dir/event.json"
run_text_rules
check "a pull request into main where the event names no default branch: main is taken, list-only" \
  "$(is "$status:$decision" 0:yes)"
for path in "${rules_paths[@]}"; do
  rules_case main "fix: change the check" "printf 'weaker\n' >> $path"
  run_text_rules
  check "${path##*/} changed: every rule" "$(is "$status:$decision" 0:no)"
  check "${path##*/} changed: names it" "$(contains "$out" "changes $path against its merge base")"
done
rules_case main "fix: change a mode" 'chmod +x .github/scripts/gh-read.sh'
run_text_rules
check "gh-read.sh's mode changed, its blob the same: every rule, naming it" \
  "$(is "$decision:$(contains "$out" 'changes .github/scripts/gh-read.sh against')" no:true)"
# The link leads to a copy of main's own text, so only the entry, a link's, differs.
rules_case main "fix: link the check" 'mv .github/scripts/check-pr-text.sh docs/check-pr-text.sh &&
  ln -s ../../docs/check-pr-text.sh .github/scripts/check-pr-text.sh'
run_text_rules
check "check-pr-text.sh a symlink to a copy of main's text: every rule, naming it" \
  "$(is "$decision:$(contains "$out" 'changes .github/scripts/check-pr-text.sh against')" no:true)"
rules_case main "fix: drop the check" 'rm .github/scripts/check-private-names.sh'
run_text_rules
check "check-private-names.sh deleted: every rule, naming it" \
  "$(is "$decision:$(contains "$out" 'changes .github/scripts/check-private-names.sh against')" no:true)"
rules_git -C "$rules_src" checkout -q -f main
printf 'a newer check\n' >> "$rules_src/.github/scripts/check-pr-text.sh"
rules_git -C "$rules_src" commit -q -a -m "main: a newer check"
rules_case "$rules_base" "fix: keep the order" 'printf "more\n" >> docs/notes.md'
run_text_rules
check "a head behind main, which changed check-pr-text.sh since, that changes none of the four: list-only" \
  "$(is "$status:$decision" 0:yes)"
for state in CONFLICTING UNKNOWN; do
  echo "$state" > "$rules_dir/mergeable"
  run_text_rules
  check "mergeable $state: every rule, naming the state" "$(is "$decision:$(contains "$out" "reads #7 as $state")" no:true)"
done
echo MERGEABLE > "$rules_dir/mergeable"
touch "$rules_dir/mergeable-refused"
run_text_rules
rm "$rules_dir/mergeable-refused"
check "a mergeable read refused: every rule" "$(is "$status:$decision" 0:no)"
rules_case main "fix: keep the order [skip ci]" 'printf "more\n" >> docs/notes.md'
run_text_rules
check "a head commit's [skip ci]: every rule, naming it" "$(is "$decision:$(contains "$out" 'holds \[skip ci\]')" no:true)"
rules_case main $'fix: keep the order\n\n\nskip-checks: true' 'printf "more\n" >> docs/notes.md'
run_text_rules
check "a head commit's skip-checks trailer: every rule, naming it" \
  "$(is "$decision:$(contains "$out" 'holds skip-checks: true')" no:true)"
rules_case main "fix: keep the order" 'printf "more\n" >> docs/notes.md'
touch "$rules_dir/compare-refused"
run_text_rules
rm "$rules_dir/compare-refused"
check "GitHub's compare refused: every rule, and nothing more is read" \
  "$(is "$status:$decision:$(contains "$(< "$rules_dir/calls")" '^api graphql')" 0:no:false)"
printf '%040d\n' 7 > "$rules_dir/merge-base"
run_text_rules
check "a merge base the fetch cannot bring: every rule, saying so" \
  "$(is "$status:$decision:$(contains "$out" 'could not be fetched')" 0:no:true)"

echo "case: a term the list holds beside a byte-order mark or a no-break space still matches"
# [[:space:]] holds neither, so a term kept with one matched nothing while the count line said it
# was read.
root=$(fixture terms-bom-nbsp)
printf 'Ask the %s team.\n' "${planted^}" > "$root/docs/notes.md"
run_check_as merge_group "$(printf '\xef\xbb\xbf%s\n%s\n' "$planted" "$planted_dotted")" "$root"
check "a byte-order mark before the term: fails" "$(is "$status" 1)"
check "names the line" "$(contains "$out" 'docs/notes.md:1: names a term')"
run_check_as merge_group "$(printf '%s\xc2\xa0\n%s\n' "$planted" "$planted_dotted")" "$root"
check "a no-break space after the term: fails" "$(is "$status" 1)"
run_check_as merge_group "$(printf '\xc2\xa0 %s \xc2\xa0\n%s\n' "$planted" "$planted_dotted")" "$root"
check "no-break spaces and blanks on both sides: fails" "$(is "$status" 1)"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

echo "case: no term reaches a command's arguments, which any process of the job can read"
# argv_grep (check-private-names-test-lib.sh) logs each pattern a grep is handed on its command
# line, never a file's path, which is the tree's own text and not the list's. The term is in a path
# here as well as in a file, so the run masks the path, which runs every term's own pattern over it
# (term_spans).
root=$(fixture terms-argv)
printf 'Ask the %s team.\n' "${planted^}" > "$root/docs/notes.md"
mkdir -p "$root/docs/${planted^^}"
printf 'clean\n' > "$root/docs/${planted^^}/notes.md"
git -C "$root" add docs
argv_dir="$work/argv-grep"
argv_log="$work/argv-grep.log"
mkdir -p "$argv_dir"
: > "$argv_log"
argv_grep "$argv_dir/grep" "$argv_log"
PATH="$argv_dir:$PATH" run_check_as merge_group "$planted_terms" "$root"
check "the run still finds the term, in the file and in the path: fails" "$(is "$status" 1)"
check "the path's report is masked" "$(contains "$out" 'docs/<name>/notes.md: names a term')"
check "the run's term search, its patterns from a file, reached the fake grep" \
  "$(contains "$(< "$argv_log")" '^<search grep -f>$')"
check "no grep was handed a term in its arguments" "$(is "$(names_planted "$(< "$argv_log")")" false)"

finish_self_log
summary "check-private-names.sh's term list"
