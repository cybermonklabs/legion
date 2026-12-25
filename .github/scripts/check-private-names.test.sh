#!/usr/bin/env bash
# Tests for `check-private-names.sh`: every spelling the guard refuses, the identifiers and the
# English word it must pass, what it skips, its two modes (the repository, and named paths such as
# the built site), how it reads a relative path, what a public-only run says on stdout, file names,
# and the links a scan of named paths follows only when asked (PRIVATE_NAME_FOLLOW_LINKS). The
# deployment's own term list, the script's fourth rule, has a harness of its own,
# check-private-names-terms.test.sh, and check-pr-text.sh's reading of a pull request's text three,
# check-private-names-pr-{text,lists,reads}.test.sh; the fixtures, the name pieces and the stand-in
# GitHub API they read are check-private-names-test-lib.sh's.
#
# Every case names itself by an index or a neutral label, never the assembled form, since
# `check`'s PASS/FAIL line is this script's own stdout — the CI log; the last case runs the guard
# over that captured log.
#
# Run from anywhere: .github/scripts/check-private-names.test.sh
# CI runs it as the Bazel test //:check_private_names_test.
set -euo pipefail
shopt -s inherit_errexit
# No tracing: a traced run would print the placeholder terms the library sets.
set +x

# shellcheck source=.github/scripts/check-private-names-test-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-private-names-test-lib.sh"

assert_each_refused() {
  local prefix=$1 label=$2 index root path
  local -n lines=$3
  local line=${4:-1}
  root=$(fixture "$prefix")
  for index in "${!lines[@]}"; do
    path="$root/docs/note-$index.md"
    if [ "$line" = 2 ]; then
      printf 'line one\n%s\n' "${lines[index]}" > "$path"
    else
      printf '%s\n' "${lines[index]}" > "$path"
    fi
  done
  run_check "$root"
  check "$prefix spellings are refused" "$(is "$status" 1)"
  for index in "${!lines[@]}"; do
    check "$prefix-$index is named at its file and line" \
      "$(contains "$out" "docs/note-$index\\.md:$line: $label")"
  done
}

echo "case: a clean repository"
root=$(fixture clean)
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: every spelling of the deployment repository and its project key is refused"
mentions=(
  "the $repo repository"
  "see $repo's README"
  "${repo}#20006"
  "$repo_snake as a constant"
  "the $repo_joined checkout"
  "Agent""-C, capitalized"
  "issue $key-393"
  "dispatch://$key-1/ask/1"
  "project: \"$key\""
  "LEGION_PROJECT=$repo_joined"
  "ses_${repo_joined}_controller_title"
  "${key}_TOKEN"
  "the $repo_spaced repository"
  "the $repo_en_dash repository"
  "the $repo_nonbreaking_hyphen repository"
  "the $repo_percent_hyphen repository"
  "https://github.com/search?q=repo%3Aexample-org%2F$repo"
  "?q=the%20$repo_joined%20repo"
  "the agent${nbsp}c repository"
  "the agent""  c repository"
)
assert_each_refused repo "names the private deployment repository" mentions 2

echo "case: every spelling of the company is refused"
# shellcheck disable=SC2034 # read by name through assert_each_refused's nameref
mentions=(
  "$company_proper Labs"
  "$company-$labs-example/repo"
  "${company}_$labs"
  "https://dispatch.internal.$company$labs.com/"
  "$company.$labs"
  "${company_proper}${labs^}"
  "the $company_proper team"
  "($company_proper)"
  "$company$en_dash$labs"
  "$company%20$labs"
  "$company$nbsp$labs"
  "$company  $labs"
  "see the ${company^^} docs"
  "${company^^}_AWS_PROFILE=x"
  "${company_proper}_API_KEY=x"
  "MY_${company^^}_KEY=x"
)
assert_each_refused company "names the company" mentions

echo "case: a private internal host is refused, whatever its case"
# shellcheck disable=SC2034 # read by name through assert_each_refused's nameref
hosts=(
  "https://listener.$internal.$private_host_suffix"
  "https://listener.${internal^^}.$private_host_suffix"
  "https://listener.${internal^}.$private_host_suffix"
  "https://listener.$internal.${example_host_suffix}corp.net"
  "https://listener.$internal.$example_host_suffix.$private_host_suffix"
  "https://a.$internal.$example_host_suffix and https://b.${internal^^}.$private_host_suffix"
  "this.$internal.push(value)"
  "https://LISTENER.${internal^^}.${private_host_suffix^^}"
  "https://listener.$internal.${private_host_suffix^}"
  "listener.$internal.$private_host_suffix"
  "see _listener.$internal.${private_host_suffix}_ in italics"
  "NATS_URLS=a.$internal.$example_host_suffix,b.$internal.$private_host_suffix"
  "Listener.$internal.$private_host_suffix answers on 443."
  "LISTENER.$internal.$private_host_suffix"
  "fooBar.$internal.$private_host_suffix"
  "Listener.${internal^^}.$private_host_suffix"
  "Lean.$internal.otherName"
  "Lean.$internal.cmdlineSnapshotsX.get opts"
  "xLean.$internal.cmdlineSnapshots"
  "Lean.$internal.cmdlineSnapshots.get.listener"
)
assert_each_refused host "names a private internal host" hosts

echo "case: a reserved example host passes, the vendored NATS client's property in its own file, and" \
  "Lean and OCaml names"
root=$(fixture public-host)
{
  printf 'https://listener.%s.%s\n' "$internal" "$example_host_suffix"
  printf 'nats://nats.%s.%s.com:4222\n' "$internal" "$example_host_suffix"
  printf 'Point it at api.%s.%s.\n' "$internal" "$example_host_suffix"
  printf 'listener.%s.%s at the start of a line\n' "$internal" "$example_host_suffix"
  printf 'now https://ENVOY.%s.%s\n' "${internal^^}" "${example_host_suffix^^}"
  printf 'Point it at wobble.%s:4000, https://wobble.%s/x or wobble.%s\n' "$internal" "$internal" "$internal"
} > "$root/docs/notes.md"
mkdir -p "$root/$(dirname "$vendored_nats")"
printf '        this.%s.push(sv);\n' "$internal" > "$root/$vendored_nats"
git -C "$root" add "$vendored_nats"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
namespaces=(
  "import Std.${internal^}.UV.System"
  "  if Environ.${internal^}.is_above_prop env q then"
  "  (Environ.${internal^}.View.view answer_env).Environ.${internal^}.View.env_modtypes"
  "      Classes.${internal^}.add_instance ~locality inst"
  "This module proves the one-step unfolding lemma \`repeatM.${internal^}.eq_of_monadTail\`,"
  "  rw [repeatM.${internal^}.eq_of_monadTail]; unfold repeatM.body; rw [bind_assoc]"
  "    rw [_root_.repeatM.${internal^}.eq_of_monadTail (f := f) a]"
  "  let opts := Lean.$internal.cmdlineSnapshots.setIfNotSet opts incrSaveFileName?.isNone"
)
for index in "${!namespaces[@]}"; do
  root=$(fixture "namespace-$index")
  printf '%s\n' "${namespaces[index]}" > "$root/docs/notes.md"
  run_check "$root"
  check "namespace-$index passes" "$(is "$status" 0)"
done

echo "case: a Tailscale MagicDNS host passes, since no rule reads it"
root=$(fixture tailnet-host)
{
  printf 'https://nats.%s.%s:4222\n' "$tailnet_label" "$tailnet_suffix"
  printf 'NATS_%s.%s\n' "$tailnet_label" "$tailnet_suffix"
} > "$root/docs/notes.md"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: identifiers that merely start with those letters, and the English word, pass"
root=$(fixture lookalikes)
{
  printf 'agentCursor AgentConversationPage subagentContext agentCount agentCalls agentCard\n'
  printf 'leaveAgentComposer AGENT_COMPOSER_SELECTOR agent-composer agent-cursor agent-card agent-credentials\n'
  printf 'agent cards, an agent class, the agents C and D\n'
  printf 'The models may take a different %s in tool calling; %s, plotted. %sPlot.\n' \
    "$company" "$company" "$company_proper"
} > "$root/docs/notes.md"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: the log names the file and line, never the text"
root=$(fixture quiet)
printf 'the %s repository\n' "$repo" > "$root/docs/notes.md"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "annotates the file and line for GitHub" \
  "$(contains "$out" '^::error file=docs/notes.md,line=1::docs/notes.md:1:')"
check "does not repeat the name" "$(is "$(contains "$out" "$repo")" false)"
check "counts the findings" "$(contains "$out" '^check-private-names: 1 finding(s)')"

echo "case: a line naming both is reported once"
root=$(fixture both)
printf '%s, by %s Labs\n' "$repo" "$company_proper" > "$root/docs/notes.md"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "one finding counted" "$(contains "$out" '^check-private-names: 1 finding(s)')"

echo "case: a file git has not been told about still counts; an ignored one does not"
root=$(fixture untracked)
printf '%s\n' "$key-7" > "$root/docs/new.md"
run_check "$root"
check "an untracked file fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" 'docs/new.md:1:')"

root=$(fixture ignored)
printf 'dist/\n' > "$root/.gitignore"
git -C "$root" add .gitignore
mkdir -p "$root/dist"
printf '%s\n' "$key-7" > "$root/dist/page.html"
run_check "$root"
check "an ignored file passes the repository scan" "$(is "$status" 0)"

echo "case: a file git tracks under an ignored path still counts"
root=$(fixture tracked-ignored)
printf 'notes/\n' > "$root/.gitignore"
git -C "$root" add .gitignore
mkdir -p "$root/notes"
printf '%s\n' "$key-7" > "$root/notes/report.md"
git -C "$root" add -f notes/report.md
run_check "$root"
check "a tracked file under an ignored path fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" 'notes/report.md:1:')"

echo "case: a name in a file's path is refused, and the log does not print it"
root=$(fixture path-name)
mkdir -p "$root/docs/notes"
printf 'clean text\n' > "$root/docs/notes/$key-7-runbook.md"
git -C "$root" add docs/notes
run_check "$root"
check "a tracked path naming the project key fails" "$(is "$status" 1)"
check "names the directory it is in" "$(contains "$out" 'docs/notes/<name>')"
check "does not print the name" "$(is "$(contains "$out" "$key")" false)"

root=$(fixture path-name-dir)
mkdir -p "$root/docs/${company_proper}"
printf 'clean text\n' > "$root/docs/${company_proper}/notes.md"
git -C "$root" add docs
run_check "$root"
check "a directory naming the company fails" "$(is "$status" 1)"
check "does not print the directory's name" "$(is "$(contains "$out" "$company_proper")" false)"

echo "case: a non-ASCII file name reaches the rules unquoted"
root=$(fixture path-name-dash)
printf 'clean text\n' > "$root/docs/$repo_en_dash.md"
git -C "$root" add docs
run_check "$root"
check "a file named with a typographic dash between the halves fails" "$(is "$status" 1)"
check "masks it" "$(contains "$out" 'docs/<name>')"

root=$(fixture path-unicode)
printf '%s\n' "$key-7" > "$root/docs/café.md"
git -C "$root" add docs
run_check "$root"
check "a hit in a non-ASCII file fails" "$(is "$status" 1)"
check "names the file as it is, unquoted" "$(contains "$out" '^::error file=docs/café.md,line=1::')"

echo "case: lockfiles and binary files are skipped"
root=$(fixture skipped)
mkdir -p "$root/packages/x"
printf '"%s": "sha512-%s"\n' "$repo" "$key" > "$root/bun.lock"
printf 'example.com/%s v1 h1:x\n' "$repo" > "$root/packages/x/go.sum"
printf '%s\0binary\n' "$repo" > "$root/docs/image.bin"
git -C "$root" add bun.lock packages/x/go.sum docs/image.bin
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: named paths are scanned instead of the repository, ignored or not"
root=$(fixture paths)
printf 'dist/\n' > "$root/.gitignore"
mkdir -p "$root/dist/reference"
printf '<p>clean</p>\n' > "$root/dist/index.html"
run_check "$root" dist
check "a clean built tree passes" "$(is "$status" 0)"
check "says what it scanned" "$(contains "$out" '(1 files under dist)')"

printf '<pre>{"project": "%s"}</pre>\n' "$key" > "$root/dist/reference/tools.html"
printf 'WEBVTT\n\n00:00.000 --> 00:01.000\n%s Labs\n' "$company_proper" > "$root/dist/captions.vtt"
run_check "$root" dist
check "a built page and a caption naming them fail" "$(is "$status" 1)"
check "names the page" "$(contains "$out" 'dist/reference/tools.html:1: names the private deployment repository')"
check "names the caption" "$(contains "$out" 'dist/captions.vtt:4: names the company')"

printf '%s\n' "$key-7" > "$root/docs/notes.md"
rm "$root/dist/reference/tools.html" "$root/dist/captions.vtt"
run_check "$root" dist
check "a named path is all that is scanned" "$(is "$status" 0)"

echo "case: a single named file is reported under its own name"
root=$(fixture single-file)
printf 'line one\n%s\n' "$key-7" > "$root/body.md"
run_check "$root" body.md
check "fails" "$(is "$status" 1)"
check "names the file and line" "$(contains "$out" '^::error file=body.md,line=2::body.md:2: names the private deployment repository')"

echo "case: a named path that does not exist"
root=$(fixture missing)
run_check "$root" dist
check "exits 2" "$(is "$status" 2)"
check "names it" "$(contains "$out" 'dist does not exist')"

echo "case: a repository git cannot list, or a search grep cannot finish, exits 2"
root=$(fixture ls-files-fails)
# The stand-in lives outside the fixture: the search case below runs the script from inside the
# same fixture, and Bazel's test wrapper puts `.` first on PATH, so a `git` there would answer it.
failing_git "$work/ls-files-fails-bin" ls-files
PATH="$work/ls-files-fails-bin:$PATH" run_check "$root"
said=$(contains "$out" "^check-private-names: git ls-files failed, so the repository's files are unknown$")
check "a repository git ls-files cannot list exits 2" "$(is "$status" 2)"
check "says its files are unknown" "$said"
# A failed check prints what the script printed, so a CI log shows which refusal it met.
[ "$status" = 2 ] && [ "$said" = true ] || printf '    the ls-files run printed:\n%s\n' "$out"
# A grep that fails as a broken search does (exit 2) whenever it is handed -H, which only the
# search's own grep is.
mkdir -p "$work/search-fails"
{
  printf '#!/usr/bin/env bash\nREAL_GREP=%q\n' "$(command -v grep)"
  cat <<'GREP'
for a in "$@"; do [ "$a" != -H ] || { echo "grep: the case refuses this search" >&2; exit 2; }; done
exec "$REAL_GREP" "$@"
GREP
} > "$work/search-fails/grep"
chmod +x "$work/search-fails/grep"
PATH="$work/search-fails:$PATH" run_check "$root"
said=$(contains "$out" '^check-private-names: the search with xargs failed (exit 124)$')
check "a search grep cannot finish exits 2" "$(is "$status" 2)"
check "names the search that failed" "$said"
[ "$status" = 2 ] && [ "$said" = true ] || printf '    the search run printed:\n%s\n' "$out"

echo "case: a relative path from a subdirectory is read from that subdirectory"
root=$(fixture relative-subdir)
mkdir -p "$root/work"
printf 'line one\n%s\n' "$key-7" > "$root/work/body.md"
set +e
out=$(cd "$root/work" && ../.github/scripts/check-private-names.sh body.md 2>&1)
status=$?
set -e
check "fails" "$(is "$status" 1)"
check "names the file and line" "$(contains "$out" '^::error file=work/body.md,line=2::work/body.md:2: names the private deployment repository')"

echo "case: a missing relative path from a subdirectory is still refused"
root=$(fixture relative-missing)
mkdir -p "$root/work"
set +e
out=$(cd "$root/work" && ../.github/scripts/check-private-names.sh body.md 2>&1)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names it" "$(contains "$out" 'work/body.md does not exist')"

echo "case: a relative path from a subdirectory of a checkout reached through a symlink"
root=$(fixture relative-symlinked)
mkdir -p "$root/work"
printf 'line one\n%s\n' "$key-7" > "$root/work/body.md"
ln -s "$root" "$work/relative-symlinked-link"
set +e
out=$(cd "$work/relative-symlinked-link/work" && ../.github/scripts/check-private-names.sh body.md 2>&1)
status=$?
set -e
check "fails" "$(is "$status" 1)"
check "names the file by its repository path" "$(contains "$out" '^::error file=work/body.md,line=2::work/body.md:2: names the private deployment repository')"

echo "case: a symlink before a '..' is followed as the kernel follows it"
root=$(fixture relative-symlink-dotdot)
mkdir -p "$root/work" "$root/elsewhere/deep"
ln -s ../elsewhere/deep "$root/work/link"
printf 'line one\n%s\n' "$key-7" > "$root/elsewhere/body.md"
printf 'Nothing private here.\n' > "$root/work/body.md"
run_check "$root" work/link/../body.md
check "from the root, fails" "$(is "$status" 1)"
check "from the root, names the file the link leads to" "$(contains "$out" '^::error file=work/link/\.\./body\.md,line=2::')"
set +e
out=$(cd "$root/work" && ../.github/scripts/check-private-names.sh link/../body.md 2>&1)
status=$?
set -e
check "from the subdirectory, fails" "$(is "$status" 1)"
check "from the subdirectory, names the file the link leads to" "$(contains "$out" '^::error file=work/link/\.\./body\.md,line=2::')"

echo "case: a relative name starting with '-' is read as a path"
root=$(fixture relative-dash)
mkdir -p "$root/work"
printf 'line one\n%s\n' "$key-7" > "$root/-dash.md"
printf 'line one\n%s\n' "$key-7" > "$root/work/-dash.md"
run_check "$root" -dash.md
check "from the root, fails" "$(is "$status" 1)"
check "from the root, names the file" "$(contains "$out" '^::error file=\./-dash\.md,line=2::')"
set +e
out=$(cd "$root/work" && ../.github/scripts/check-private-names.sh -dash.md 2>&1)
status=$?
set -e
check "from the subdirectory, fails" "$(is "$status" 1)"
check "from the subdirectory, names the file" "$(contains "$out" '^::error file=work/-dash\.md,line=2::')"

echo "case: an empty argument from a subdirectory is refused"
root=$(fixture relative-empty)
mkdir -p "$root/work"
set +e
out=$(cd "$root/work" && ../.github/scripts/check-private-names.sh '' 2>&1)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names it" "$(contains "$out" '^check-private-names:  does not exist')"

echo "case: a relative path from a directory outside the repository is read from that directory"
root=$(fixture relative-outside)
outside="$work/relative-outside-caller"
mkdir -p "$outside"
printf 'line one\n%s\n' "$key-7" > "$outside/body.md"
set +e
out=$(cd "$outside" && "$root/.github/scripts/check-private-names.sh" body.md 2>&1)
status=$?
set -e
check "fails" "$(is "$status" 1)"
check "names the file by its absolute path" "$(contains "$out" '^::error file=/.*/relative-outside-caller/body\.md,line=2::')"

echo "case: an exported CDPATH does not move the repository root"
root=$(fixture relative-cdpath)
set +e
out=$(cd "$root" && CDPATH=. .github/scripts/check-private-names.sh docs/notes.md 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "scans the file" "$(contains "$out" '(1 files under docs/notes\.md)')"

echo "case: a relative path from a directory whose name ends in a newline"
root=$(fixture relative-newline)
newline_dir="$root/work"$'\n'
mkdir -p "$newline_dir"
printf 'line one\n%s\n' "$key-7" > "$newline_dir/body.md"
set +e
out=$(cd "$newline_dir" && ../.github/scripts/check-private-names.sh body.md 2>&1)
status=$?
set -e
check "fails" "$(is "$status" 1)"
check "names the file's line" "$(contains "$out" '/body\.md:2: names the private deployment repository')"

echo "case: a repository whose directory name ends in a newline"
root=$(fixture relative-newline-root$'\n'; printf x)
root=${root%$'\n'x}
run_check "$root" docs/notes.md
check "exits 0" "$(is "$status" 0)"
check "scans the file" "$(contains "$out" '(1 files under docs/notes\.md)')"

echo "case: a public-only run says on stdout that the deployment's own list was not checked"
# Its notice is stderr's, so a reader of stdout alone would take a public-only pass for a pass of
# the list: stdout says, beside the verdict, that the list was not checked and how to check it.
# run_public_only_stdout <root> [path...]: the check public-only with no list, as CI's public-only
# jobs run it, with `out` its stdout alone.
run_public_only_stdout() {
  PRIVATE_NAME_PUBLIC_ONLY=yes stdout_only=yes run_check_as pull_request '' "$@"
}
unchecked="the deployment's own list (PRIVATE_NAME_TERMS) was not checked"
by_hand='agent-secrets PRIVATE_NAME_TERMS -- env PRIVATE_NAME_PUBLIC_ONLY=no \.github/scripts/check-private-names\.sh \[path\.\.\.\]$'
root=$(fixture public-only-stdout)
printf 'Ask the %s team.\n' "${planted^}" > "$root/docs/notes.md"
run_public_only_stdout "$root"
check "a public-only run over a term of the list: exits 0" "$(is "$status" 0)"
check "its verdict line on stdout says the list was not checked" \
  "$(contains "$out" "^check-private-names: no file or path names .*; $unchecked")"
check "names private-names.yaml, over a same-repository pull request" \
  "$(contains "$out" "workflows/private-names\.yaml over the head and text of a same-repository pull request (not a fork's)")"
check "names docs-pages.yaml's site_names job, over the built site" \
  "$(contains "$out" "docs-pages\.yaml's site_names job over the built site")"
check "names the two publish jobs that scan release notes" \
  "$(contains "$out" "the publish jobs in worker-image\.yaml and release-envoy-listener\.yaml over their changelog entries")"
check "names the publisher that scans the packed Pi Legion package" \
  "$(contains "$out" "worker-image\.yaml's publish job over the whole packed pi-legion package")"
check "names the Claude Code plugin paths and the packed Codex plugin" \
  "$(contains "$out" "the packed Claude Code plugin's dist/ and legion/, less the community skills it bundles, and over the whole packed Codex plugin\.")"
check "names the command that checks it by hand" "$(contains "$out" "$by_hand")"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
run_public_only_stdout "$root" docs/notes.md
check "a public-only run over a named path says so too" \
  "$(is "$status:$(contains "$out" "$unchecked")" 0:true)"
run_check "$root"
check "a run with the list over the same file: fails" "$(is "$status" 1)"
check "names the term's line" "$(contains "$out" 'docs/notes.md:1: names a term')"
check "and says nothing of an unchecked list" "$(is "$(contains "$out" 'was not checked')" false)"
printf '%s\n' "$key-7" >> "$root/docs/notes.md"
run_public_only_stdout "$root"
check "a public-only run with a hit of the rules the script spells: fails" "$(is "$status" 1)"
check "and its stdout still says the list was not checked" \
  "$(contains "$out" "^check-private-names: $unchecked")"
check "with the command that checks it by hand" "$(contains "$out" "$by_hand")"

echo "case: public rules still reject separate content and path findings"
root=$(fixture public-rules)
printf 'Ask the %s team.\n' "$company_proper" > "$root/docs/people.md"
printf 'See %s-%s-example for context.\n' "$company" "$labs" > "$root/docs/team.md"
printf 'Use listener.%s.%s for the service.\n' "$internal" "$private_host_suffix" > "$root/docs/service.md"
printf 'See %s for context.\n' "$repo_en_dash" > "$root/docs/project.md"
printf 'Clean contents.\n' > "$root/docs/$key-8.md"
printf 'See %s for context.\n' "$repo_en_dash" > "$root/docs/bun.lock"
printf 'See %s for context.\n' "$repo_en_dash" > "$root/outside.md"
ln -s ../outside.md "$root/docs/linked.md"
PRIVATE_NAME_PUBLIC_ONLY=yes run_check_as pull_request '' "$root" docs
check "exits 1" "$(is "$status" 1)"
check "keeps the case-sensitive content finding" "$(contains "$out" 'docs/people.md:1: names the company')"
check "keeps the two-word content finding" "$(contains "$out" 'docs/team.md:1: names the company')"
check "keeps the internal host finding" "$(contains "$out" 'docs/service.md:1: names')"
check "keeps the repository content finding" "$(contains "$out" 'docs/project.md:1: names the private deployment repository')"
check "checks the path of a file with clean contents" \
  "$(contains "$out" '::error::docs/<name>[^:]*: names the private deployment repository or its Dispatch project key in its path')"
check "does not read lockfile contents" "$(is "$(contains "$out" 'docs/bun\.lock')" false)"
check "does not follow a named tree's file symlink" "$(is "$(contains "$out" 'docs/linked\.md')" false)"

echo "case: a run that follows links reads a named tree whose every file is a link"
root=$(fixture follow-links)
mkdir -p "$root/real/docs" "$root/real/shelf" "$root/tree/docs"
printf 'Nothing private here.\n' > "$root/real/docs/notes.md"
printf 'line one\n%s\n' "$key-7" > "$root/real/docs/planted.md"
printf 'Ask the %s team.\n' "$company_proper" > "$root/real/shelf/deep.md"
printf 'Clean contents.\n' > "$root/real/shelf/$key-9.md"
for file in notes.md planted.md; do ln -s "../../real/docs/$file" "$root/tree/docs/$file"; done
ln -s ../real/shelf "$root/tree/shelf"
PRIVATE_NAME_PUBLIC_ONLY=yes PRIVATE_NAME_FOLLOW_LINKS=yes run_check_as pull_request '' "$root" tree
check "public-only: fails" "$(is "$status" 1)"
check "names the linked file's line" \
  "$(contains "$out" '^::error file=tree/docs/planted.md,line=2::tree/docs/planted.md:2: names the private deployment repository')"
check "names the line of a file in a linked directory" "$(contains "$out" 'tree/shelf/deep.md:1: names the company')"
check "checks the path of a file in a linked directory" \
  "$(contains "$out" '::error::tree/shelf/<name>[^:]*: names the private deployment repository or its Dispatch project key in its path')"
check "counts every file the links reach" "$(contains "$out" '^check-private-names: 3 finding(s) (4 files under tree)')"
PRIVATE_NAME_PUBLIC_ONLY=yes run_check_as pull_request '' "$root" tree
check "without the opt-in, the links are still skipped: exits 0" "$(is "$status" 0)"
check "and reads no file" "$(contains "$out" '(0 files under tree)')"

echo "case: a run that follows links refuses a tree with no regular file, then links that reach no file"
root=$(fixture follow-links-unread)
mkdir -p "$root/tree/docs"
ln -s ../../missing.md "$root/tree/docs/gone.md"
ln -s ../../missing.md "$root/tree/docs/gone.md"$'\n'
PRIVATE_NAME_PUBLIC_ONLY=yes PRIVATE_NAME_FOLLOW_LINKS=yes run_check_as pull_request '' "$root" tree
check "a tree of links that reach no file: exits 2" "$(is "$status" 2)"
check "says there is nothing to scan" \
  "$(contains "$out" '^check-private-names: no regular file under tree, with links followed (PRIVATE_NAME_FOLLOW_LINKS=yes), so there is nothing to scan$')"
printf 'Nothing private here.\n' > "$root/tree/docs/notes.md"
PRIVATE_NAME_PUBLIC_ONLY=yes PRIVATE_NAME_FOLLOW_LINKS=yes run_check_as pull_request '' "$root" tree
check "beside a clean file: exits 2" "$(is "$status" 2)"
check "counts the links that reach no file" \
  "$(contains "$out" '^check-private-names: 2 link(s) under tree reach no file, with links followed (PRIVATE_NAME_FOLLOW_LINKS=yes), so no rule reads what they name:$')"
check "names each" "$(contains "$out" '^  tree/docs/gone\.md$')"
check "escapes a newline in a link's name" "$(contains "$out" '^  tree/docs/gone\.md%0A$')"

echo "case: PRIVATE_NAME_FOLLOW_LINKS takes yes or no, with named paths alone"
root=$(fixture follow-links-refused)
PRIVATE_NAME_FOLLOW_LINKS=yes run_check "$root"
check "with no named path: exits 2" "$(is "$status" 2)"
check "says it follows the links under named paths" \
  "$(contains "$out" '^check-private-names: PRIVATE_NAME_FOLLOW_LINKS=yes follows the links under named paths, and none was named$')"
PRIVATE_NAME_FOLLOW_LINKS=maybe run_check "$root" docs
check "another value: exits 2" "$(is "$status" 2)"
check "names the values it takes" "$(contains "$out" '^check-private-names: PRIVATE_NAME_FOLLOW_LINKS must be yes or no$')"

echo "case: the read-only Bazel scan reads linked inputs without copying them"
runfiles="$work/runfiles"
runroot="$runfiles/_main"
run_tmp="$work/run-tmp"
mkdir -p "$runroot/.github/scripts" "$runroot/docs" "$run_tmp"
printf 'A clean %s.\n' "$company" > "$work/clean.md"
printf 'Use listener.%s.%s for the service.\n' "$internal" "$private_host_suffix" > "$work/planted.md"
ln -s "$check_script" "$runroot/.github/scripts/check-private-names.sh"
ln -s "$work/clean.md" "$runroot/docs/clean.md"
ln -s "$work/planted.md" "$runroot/docs/planted.md"
ln -s "$work/planted.md" "$runroot/docs/go.sum"
run_bazel_scan() {
  env -u PRIVATE_NAME_TERMS TEST_SRCDIR="$runfiles" TEST_TMPDIR="$run_tmp" \
    LEGION_HARNESS_READONLY_RUNFILES=yes PRIVATE_NAME_PUBLIC_ONLY=yes \
    bash "$script_dir/../../bazel/sh/harness.sh" .github/scripts/check-private-names.sh .
}
status=0
out=$(run_bazel_scan 2>&1) || status=$?
check "the linked violation is reported at its logical path" \
  "$(is "$status:$(contains "$out" 'docs/planted\.md:1: names a private internal host')" 1:true)"
check "the clean link and lockfile pass" "$(is "$(contains "$out" 'docs/(clean\.md|go\.sum):')" false)"
check "the runfiles tree is not copied" "$(test ! -e "$run_tmp/root" && echo true || echo false)"
ln -s "$runroot/docs/no-such-input" "$runroot/docs/broken.md"
status=0
out=$(run_bazel_scan 2>&1) || status=$?
check "an unresolved runfile refuses the scan" "$(is "$status" 2)"

finish_self_log
summary "check-private-names.sh"
