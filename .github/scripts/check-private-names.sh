#!/usr/bin/env bash
# This repository is public. The private repository Legion is deployed from, its private internal
# hosts, and the company that runs it are named nowhere in docs, skills, role prompts, CHANGELOGs,
# code comments, tests, fixtures or file names, since the published site renders text from all of
# them. This check fails on any text line naming one, and on any file path naming the first two or
# a term of the fourth rule:
#
#   1. the deployment repository — "agent", then "c", with nothing or one separator between them,
#      in any case, standing as a token of its own: no letter or digit on either side, and a
#      percent-encoded byte before it counts as a separator too. A separator is a "-" or "_", a
#      run of spaces or no-break spaces, a typographic dash, or a percent-encoded byte. That is the
#      repository's name, its Dispatch project key and every issue key under it, and the name
#      inside a session id between underscores, but not a camelCase or snake_case identifier that
#      merely starts with those letters (agentCursor, AgentConversation, subagentContext,
#      AGENT_COMPOSER_SELECTOR, agent-composer);
#   2. the company — its two words joined, or split by one separator or a ".", in any case (its
#      hostnames included); and its first word capitalized or in capitals, as a whole word or
#      before a "_", which is the company's proper noun or a constant named after it wherever it
#      stands, at the start of a sentence or a heading too. The lowercase English word names nothing
#      and passes. The proper noun and the constant pass in six files of the compound-engineering
#      package that the Pi Legion plugin bundles, and nowhere else: at each file's path below
#      packages/pi-legion/node_modules/compound-engineering from the scan root, and while the
#      file's whole bytes are the ones audited (the SHA-256 of each is listed below), only the
#      whole matches listed for its listed lines pass, as many as are listed, in the order grep
#      finds them there. A changed file loses them all, and the two words never pass there;
#   3. a private host below `.internal.`, in any case. A reserved example host (`<name>` then
#      `.internal.example`, optionally `.com`, `.net` or `.org`) passes, and so does the NATS
#      client's own `this` property of that name in the Claude plugin's bundle that vendors it
#      (packages/claude-envoy/dist/envoy-channel.js, which reaches this check on main and through
#      packages/claude-envoy/scripts/verify-build.sh, never in a pull request's diff). In the Pi
#      Envoy bundle, packages/pi-envoy/dist/envoy.js, which vendors the client too, the property
#      passes once a run, as `this`, the property and `.push`, case-sensitively, while its line
#      and the line on each side of it are the 62 bytes the client compiles to, as audited (their
#      SHA-256 is listed below), whatever the bundle's other bytes are; a second copy of those
#      lines, or a changed byte in them, is refused. The property passes nowhere else. A
#      namespace passes too: a name holding a capital letter, then a segment spelled
#      exactly `Internal` and a full stop, as a Lean module or function or an OCaml value path
#      has, one label in front included (`Std.Internal.` passes). Lean's own
#      `internal.cmdlineSnapshots` option passes too. In `.lean` files the Goose namespace for
#      the daemon's public Go core also passes at its own occurrence, with `packages/daemon/go.mod`
#      from the trusted scanner checkout defining the public module path.
#      A run with PRIVATE_NAME_BARE_HOSTS=yes, which check-pr-text.sh asks for over a pull
#      request's own text, also refuses a host that ends in `.internal`, as Dispatch's results
#      line refuses it, since that text is pasted where no reader stands between. Each label of
#      such a host starts with a letter or a digit, and `.internal` ends it when what follows is
#      any character but a letter, a digit, a `.` or a `_` (a port's `:`, a path's `/`, a blank,
#      a quote, a bracket, a hyphen), a full stop with no letter or digit after it, one `_` with
#      no letter or digit after it or two or more `_` whatever follows, or the end of the line. So
#      `nats.internal_url` passes and `db.internal__url` is refused. The namespace above passes
#      there too, with one label in front and its full stop (`Std.Internal.`); with no full stop
#      after it, or with two or more labels in front at a sentence's end, it is refused there.
#      Only the GCE metadata server's and Docker's host name of that shape pass, with no label
#      joined in front: a letter or digit then a `-` joins one, so `x-metadata.google.internal`
#      is refused, while a `-` after no letter or digit, and any `_`, leave them whole
#      (`-metadata.google.internal:80` and `x_metadata.google.internal` pass; no DNS name holds a
#      `_`). A run over a tree reads no such ending: the tree holds those two names and its tests'
#      own hosts of that shape, which name no private network. The bare reading is the CI check's
#      alone, on purpose: this script's port, .github/private-names.toml, which runs where
#      something names it (the port harness, release-push.sh's leak guard, and a deployment that
#      names it as its leak guard's rule file), does not read it, since it would refuse agents'
#      own writes;
#   4. a term of PRIVATE_NAME_TERMS: the names of the private deployment that this public file
#      cannot spell, kept in the Actions secret of that name. The variable holds one term a line,
#      each with the blanks around it (a carriage return among them) dropped, and a line left
#      empty is dropped too, since grep reads an empty pattern as one that matches every line.
#      Each term is matched as given, in any case, anywhere in a line or a path, so a term that
#      holds a "/" is found across a path's parts: term_pattern turns it into a pattern for
#      grep -E -i in the run's locale, which counts a letter's case counterparts, and adds the few
#      characters whose case mapping folds to a letter that grep does not count beside it (a
#      dotless i or a capital I with a dot for an i, a Kelvin sign for a k, a long s for an s, and
#      so on). A full case folding that turns one character into two (a sharp s into "ss") is not
#      applied. The allowed hosts of rule 3, and the audited upstream matches of rules 2 and 3,
#      are exceptions to their own rule alone, never to a term or to a path.
#
# One matching engine reads everything: GNU grep, in the run's locale. The repository's contents
# and a named path's are read by the same grep over the same file list, a file's path by grep -z,
# and the masking below by grep too, each with the same patterns, so a spelling one of them finds,
# all of them find, and every hit they find is masked the same way.
#
# The jobs that run this script with that secret run no dependency code and no code a pull request
# can change: each checks out the repository, or downloads what another job built, and runs this
# script and system tools alone, and each reads the list from a GitHub Environment that admits runs
# from main only (`release` for the release workflows, `private-names` for docs-pages.yaml's site
# scan and for .github/workflows/private-names.yaml, which checks a pull request into any branch
# with main's copy of this script). A job that runs a pull request's own workflow files holds no
# secret, since that pull request could print it: it sets PRIVATE_NAME_PUBLIC_ONLY=yes, and the
# check runs the rules it spells, on any event, keeps their exit, and fails with exit 2 if it was
# handed a list anyway. It says so in a notice on stderr, and on stdout, which a caller or an agent
# may read alone: the verdict line (after a finding, a line of its own) says the list was not
# checked, names the jobs above that check it, and ends with the command below that runs the check
# with it by hand. Without it, with the variable unset or empty (no
# term left after the dropping above) the fourth rule cannot run, and GITHUB_EVENT_NAME decides what
# follows. On a pull_request or a pull_request_review event, which GitHub runs with no secret for a
# fork's pull request, and with no event at all (a run outside Actions), the check prints a warning
# that only the first three rules ran, says on stdout beside its verdict that the list was not
# checked (outside Actions, ending with the command below that reads it), and keeps their exit.
# On any other event (a pull_request_target, a merge_group, a push, a workflow_dispatch), it fails
# with exit 2 before it scans anything: a job there that means to check the list and maps none
# would pass unread.
#
# PRIVATE_NAME_RULES selects the rules: `all`, the default, reads the four; `terms` reads the
# fourth alone, to every line and path. .github/workflows/private-names.yaml runs check-pr-text.sh
# with `terms` over a pull request's text on an edit of its title or body, which pr-title.yaml's
# public-only run checks with the first three (.github/ci-notes/private-names.md says when each
# runs). `terms` needs the list on every event, a pull request's and none included, and fails with
# exit 2 before it scans when the list is unset or empty, so it never passes over a list it did
# not read. It fails with exit 2 beside PRIVATE_NAME_PUBLIC_ONLY=yes, since the two together would
# apply no rule, and so does any other value of PRIVATE_NAME_RULES.
#
# With no arguments it scans the repository: every file git tracks, a file under an ignored path
# included, plus every untracked file git does not ignore (git ls-files -z), so a new file is
# caught before it is added. The repository is the one this script sits in, or the directory
# PRIVATE_NAME_SCAN_ROOT names: private-names.yaml's job checks main out beside the pull request's
# head and runs main's copy of this script over the head that way, so the head's
# files are read as data and its own copy of this script never runs. With arguments it scans each
# named directory or file instead, tracked or not (find -print0, which lists a dot directory's
# files too), and runs no git, so its root need be no repository:
# .github/actions/private-names-packed-plugin lays a packed Claude Code plugin's dist/ and legion/,
# or a packed Codex or Oh My Pi plugin's whole package, out below a directory of its own for that
# package, names that directory PRIVATE_NAME_SCAN_ROOT and passes the package's path. Claude and
# Codex use packages/claude-envoy; the Pi plugins use packages/pi-envoy and packages/pi-legion.
# docs-site.yaml's build job passes it the built site (docs/site/dist), whose
# generated reference pages and copied media captions exist only after the build, and
# check-pr-text.sh a pull request's title, body, branch name, commits (each one's message), issue
# comments, reviews and review comments. The first two
# rules and the fourth also read every listed path, directories included, as git and find print it
# unquoted. The contents read are the listed regular files: a symbolic link is not followed,
# binary files are skipped (grep -I), and so are lockfiles (bun.lock, go.sum, go.work.sum), whose
# integrity hashes are random text. Every list and hit is a NUL-terminated record, so a file name
# holding a ":", a tab or a newline stays whole from its listing to its report. Every hit is
# printed as its file and line, never its text, and each file and line counts once, however its
# path prints. A path part that the first two rules match is printed as <name>, and so is every
# part an occurrence of a term touches, overlapping occurrences included, a run of such parts as
# one <name>; a path that still holds a term after that is printed as <name> whole. Every other
# line that carries a path, a named target or another command's message is masked the same way,
# so the log repeats no name and no fragment of a term, and each annotation's file and message are
# escaped as GitHub reads a workflow command (a "%", a newline, and in the file a ":" or ","). The
# only non-zero exits are named hits (1), and a target or search that failed, a term list the
# event requires and the job did not map, one a public-only run was handed, or a `terms` run with
# no list or beside a public-only one (2).
#
# The rules below are spelled so that no line of this file is refused by them: a line a rule's raw
# pattern matches, such as a reserved placeholder host, always clears that rule's own allow-list
# too, which is why the check needs no exception for itself.
#
# Run from anywhere: .github/scripts/check-private-names.sh [path...]
# Outside Actions, where a secrets broker holds the deployment's list under the same name, run it
# under the broker's client with public-only off, so the fourth rule runs too: a public-only run
# handed the list exits 2, and the caller's shell may export PRIVATE_NAME_PUBLIC_ONLY=yes. A names
# run outside Actions with no list names this command in its warning and on stdout, and a
# public-only run, in Actions or not, on stdout:
#   agent-secrets PRIVATE_NAME_TERMS -- env PRIVATE_NAME_PUBLIC_ONLY=no .github/scripts/check-private-names.sh [path...]
# CI runs it with the deployment's list over a pull request's head and its title, body, branch
# name, commits, issue comments, reviews and review comments, with main's copy of this
# script and of check-pr-text.sh, in .github/workflows/private-names.yaml; over the built site
# before it deploys, in docs-pages.yaml's site_names job; over the packed Claude Code plugin's
# dist/ and legion/ through .github/actions/private-names-packed-plugin, in release.yaml's
# claude_envoy_names job, and over the whole packed Codex plugin through it, in that job too;
# over the whole packed Pi plugins in pi_envoy_names and pi_legion_names; and
# over each release's rendered changelog entries, the file its publish
# job writes into the GitHub release's body, through .github/actions/private-names-release-notes,
# in the names jobs of release.yaml and release-envoy-listener.yaml. Each maps
# PRIVATE_NAME_TERMS from its own `release` Environment.
# CI runs it public-only (PRIVATE_NAME_PUBLIC_ONLY=yes, no list) over the repository as the Bazel
# test //.github/scripts:check_private_names in ci.yaml's test-arm64 job, and in ci.yaml's
# private-names job on a merge group, the merge bot's staging push and the scheduled run; over the
# built site as the Bazel test //docs/site:build in ci.yaml's test-x86_64 job, and in
# docs-site.yaml's build job, which docs-pages.yaml's build job calls; over the packed Claude Code
# plugin's dist/ and legion/ as the Bazel test //packages/claude-envoy:pack (its
# tests/pack-check.sh) in ci.yaml's test-arm64 job; over a window reading's printed lines before
# ci-proof-reader.yaml's read job publishes them, through ci-test-results proof
# (tools/bazelci/cmd/ci-test-results); and over a pull request's text through
# check-pr-text.sh (ci.yaml's pr-title job at each push to a pull request that is not a draft, when
# a draft is marked ready and on the merge queue's group, and pr-title.yaml when an edit changes a
# pull request's title or body); and in its tests, the Bazel tests check_private_names_test,
# check_private_names_terms_test and check_private_names_port_test,
# which run with placeholder terms of their own and no release credential. ci.yaml's test legs run
# these Bazel tests and receive only the four R2 cache secrets; its other public-only runs here
# receive no secret.
set -euo pipefail
# No tracing: a traced run (`bash -x`, or xtrace in SHELLOPTS) would print each term, and the forms
# a test or a match makes of it, wherever the lines below expand one. This comes before the first.
set +x

# A relative path argument is read from the caller's directory, so it is prefixed with that
# directory's path from the repository root (or its absolute path, outside the repository) before
# the cd below. The path is never rewritten: the kernel follows its symlinks and `..` parts as the
# caller's shell would, and a name starting with "-" gets a "./" so find does not read an option.
# Each directory is read with an "x" after pwd's newline, since a command substitution drops every
# trailing newline, a directory name's own included.
# PRIVATE_NAME_SCAN_ROOT, when set, is the repository scanned instead of this script's own (the
# header says who sets it). It is checked before the term list is read, so its error names no path.
trusted_root=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd -P && printf x)
trusted_root=${trusted_root%$'\n'x}
if [ -n "${PRIVATE_NAME_SCAN_ROOT:-}" ]; then
  if [ ! -d "$PRIVATE_NAME_SCAN_ROOT" ]; then
    echo "check-private-names: PRIVATE_NAME_SCAN_ROOT is no directory, so there is nothing to scan there" >&2
    exit 2
  fi
  repo_root=$(CDPATH='' cd -- "$PRIVATE_NAME_SCAN_ROOT" && pwd -P && printf x)
else
  repo_root=$trusted_root$'\n'x
fi
repo_root=${repo_root%$'\n'x}
caller=$(pwd -P && printf x)
caller=${caller%$'\n'x}
case $caller in
  "$repo_root") prefix= ;;
  "$repo_root"/*) prefix=${caller#"$repo_root"/}/ ;;
  *) prefix=$caller/ ;;
esac
args=()
for arg in "$@"; do
  case $arg in
    '' | /*) args+=("$arg") ;;
    -*) args+=("${prefix:-./}$arg") ;;
    *) args+=("$prefix$arg") ;;
  esac
done
set -- "${args[@]}"
cd "$repo_root"

encoded_byte='%[[:xdigit:]]{2}'
dashes='‐|‑|‒|–|—|―|−|﹘|﹣|－'
no_break_space=$'\xc2\xa0'
figure_space=$'\xe2\x80\x87'
narrow_no_break_space=$'\xe2\x80\xaf'
spaces="( |$no_break_space|$figure_space|$narrow_no_break_space)+"
separator="[-_]|$spaces|$encoded_byte|$dashes"
repository_rule="(^|[^[:alnum:]]|$encoded_byte)agent($separator)?c([^[:alnum:]]|\$)"
company_rule="t""rajectory($separator|[.])?labs"
proper_noun_rule="(^|[^[:alnum:]])(T""rajectory|T""RAJECTORY)([^[:alnum:]]|\$)"
private_host_rule='[[:alnum:]-]+[.]internal[.][[:alnum:].-]+'
# Whole matches of the host rule that name no private host: a reserved example host (a trailing
# full stop is the sentence's), and the NATS client's property in the Claude plugin's bundle that
# vendors it.
allowed_host='[[:alnum:]-]+[.]internal[.]example([.](com|net|org))?[.]*'
vendored_nats='packages/claude-envoy/dist/envoy-channel.js'
vendored_property='this[.]internal[.][[:alnum:]_]+'
# Two whole matches of the host rule that name a Lean name, read case-sensitively, since their
# case is their shape: a name holding a capital letter, then a segment spelled exactly Internal;
# and Lean's own option `internal.cmdlineSnapshots` under its Lean namespace, with at most one
# method after it, as src/Lean/Elab/Frontend.lean of leanprover/lean4 sets it.
namespace_host='[^[:alnum:]]?[[:alnum:]-]*[[:upper:]][[:alnum:]-]*[.]Internal[.]'
lean_option='Lean[.]internal[.]cmdlineSnapshots([.][[:alnum:]]+)?'

# Only the trusted checkout, never PRIVATE_NAME_SCAN_ROOT, supplies the Go module path.
# A checkout or packaged script without that manifest gets no Goose exception.
lean_go_prefix=''
if [ -r "$trusted_root/packages/daemon/go.mod" ]; then
  read -r directive module_path _ < "$trusted_root/packages/daemon/go.mod" || true
  if [[ $directive == module && $module_path =~ ^github[.]com/[a-z0-9-]+/legion/daemon$ ]]; then
    lean_go_prefix=${module_path%/*}
    lean_go_prefix=${lean_go_prefix//[.-]/_}
    lean_go_prefix=${lean_go_prefix//\//.}.
    lean_go_host="^${module_path##*/}[.]internal[.]core([.][[:alnum:]]+)*[.]?$"
  fi
fi
lean_host_file=''
lean_host_text=''

# Check the exact bytes before this match, not merely whether the same line holds an allowed
# namespace. A second occurrence of the same host-shaped text on the line is still a finding.
allowed_lean_go_host() {
  local LC_ALL=C file=$1 offset=$2 match=$3 start previous suffix qualifier boundary lean_root=_root_.
  [[ $file == *.lean && $match =~ $lean_go_host ]] || return 1
  suffix=${match#*.internal.}
  [[ ${suffix,,}. != *".internal."* ]] || return 1
  start=$((offset - ${#lean_go_prefix}))
  ((start >= 0)) || return 1
  if [[ $file != "$lean_host_file" ]]; then
    lean_host_text=$(< "$file") || return 1
    lean_host_file=$file
  fi
  [[ ${lean_host_text:start:${#lean_go_prefix}} == "$lean_go_prefix" ]] || return 1
  for qualifier in '' Perennial. Legion.Code. Legion.GeneratedProof. pkg_id.; do
    boundary=$((start - ${#qualifier}))
    ((boundary >= 0)) || continue
    [[ ${lean_host_text:boundary:${#qualifier}} == "$qualifier" ]] || continue
    if ((boundary >= ${#lean_root})) && [[ ${lean_host_text:boundary-${#lean_root}:${#lean_root}} == "$lean_root" ]]; then
      boundary=$((boundary - ${#lean_root}))
    fi
    ((boundary == 0)) && return 0
    previous=${lean_host_text:boundary-1:1}
    [[ $previous == [[:punct:][:space:]] && $previous != [._-] ]] && return 0
  done
  return 1
}

# The audited upstream matches: public text that a committed rule mistakes for a private name,
# each held to the bytes it was audited in, so a changed copy, another path or another rule gains
# nothing. permitted (below) reads them, each for the one rule it is listed under.
#
# The NATS client's property in the Pi Envoy bundle: one whole match of the host rule, read
# case-sensitively, at that path from the scan root, while the match's line and the line on each
# side of it are the 62 bytes the client compiles to (three lines, each ending in a line feed),
# whose SHA-256 this is; and only the run's first such match there, so a second copy of those
# lines is refused. The bundle's other bytes, its version stamp among them, may differ.
pi_nats_bundle='packages/pi-envoy/dist/envoy.js'
pi_nats_property='this[.]internal[.]push'
pi_nats_bytes=62
pi_nats_sha256=93d5199339a13d6379b7f9039ad982c69e997089c59111cf205b615e0a242771
pi_nats_used=no
# permitted_pi_nats <file> <line> <match>: whether this whole match of the host rule is that
# property in those 62 bytes, and the run's first.
permitted_pi_nats() {
  local text sum
  local -a lines=()
  [ "$pi_nats_used" = no ] && [ "$1" = "$pi_nats_bundle" ] && [[ $3 =~ ^$pi_nats_property$ ]] &&
    [ "$2" -ge 2 ] || return 1
  mapfile -s $(($2 - 2)) -n 3 lines < "$1" || return 1
  printf -v text '%s' "${lines[@]}"
  [ "$(byte_length "$text")" = "$pi_nats_bytes" ] || return 1
  sum=$(printf '%s' "$text" | sha256sum) || return 1
  [ "${sum%% *}" = "$pi_nats_sha256" ] || return 1
  pi_nats_used=yes
}

# Six files of the compound-engineering package that the Pi Legion plugin bundles, as
# EveryInc/compound-engineering-plugin holds them at bea80fcea450cae35de947d0e35494c80a62d81d:
# each one's path below that package, from the scan root, and the SHA-256 of its whole raw bytes.
# While a file's bytes are those, the whole matches of the proper-noun rule listed for its lines
# below pass, as many as are listed, in the order grep finds them on that line; any other match,
# and every match in a file whose bytes differ, is refused.
audited_package='packages/pi-legion/node_modules/compound-engineering'
declare -A audited_sha256=(
  [docs/guides/ce-babysit-pr.md]=7417cab9fab235a624ff5aef6eeca73bc71f6f32c9047fe7e08e59a010df12cd
  [skills/ce-babysit-pr/scripts/pr-snapshot]=d792430505be14dd0a515c3a1e8400fb5a33ddcea11be24fc8b1d49a9bf04abb
  [skills/ce-doc-review/references/personas/product-lens-reviewer.md]=ca0348a7e35c0ba563c1fc202fd937346c27bdf065e7111d7b7b2c11cd4bde13
  [tests/ce-babysit-pr-contract.test.ts]=e6f2dd4332975166a0c3e92bd2b5565519f0fd95bbd4a9dccef714afff481772
  [tests/skill-eval-cell/catalog.ts]=bcee99661a0f8a0681711844f56c33b6e657e89115cb9d3aae9ed6d5a6b56874
  [tests/skill-eval-cell/hosts.ts]=9ddbd929cef8c1e9219b3884ba0c9dca723764ee5866175c264dd1de0c32343f
)
# Each listed line's whole matches, keyed by <file>:<line>, one a line in grep's order. A match is
# grep's -o output, so it holds the character the rule reads on each side of the word.
audited_noun='T''rajectory'
audited_caps='T''RAJECTORY'
declare -A audited_matches=(
  [docs/guides/ce-babysit-pr.md:159]=" $audited_noun "
  [skills/ce-babysit-pr/scripts/pr-snapshot:105]=" $audited_noun "
  [skills/ce-babysit-pr/scripts/pr-snapshot:109]=" $audited_noun "
  [skills/ce-doc-review/references/personas/product-lens-reviewer.md:53]="*$audited_noun*"
  [tests/ce-babysit-pr-contract.test.ts:82]=" ${audited_caps}_"
  [tests/ce-babysit-pr-contract.test.ts:93]="_${audited_caps}_"
  [tests/ce-babysit-pr-contract.test.ts:102]="_${audited_caps}_"
  [tests/ce-babysit-pr-contract.test.ts:171]=".${audited_caps}_"
  [tests/ce-babysit-pr-contract.test.ts:195]="_${audited_caps}_"
  [tests/ce-babysit-pr-contract.test.ts:199]="_${audited_caps}_"
  [tests/skill-eval-cell/catalog.ts:483]="\`$audited_caps:"$'\n'"\`$audited_caps:"
  [tests/skill-eval-cell/catalog.ts:485]=" $audited_caps:"
  [tests/skill-eval-cell/hosts.ts:41]="_${audited_caps}_"
  [tests/skill-eval-cell/hosts.ts:133]="_${audited_caps}_"
)
declare -A audited_sums=() audited_counts=()
# permitted_audited <file> <line> <match>: whether this whole match of the proper-noun rule is the
# next one listed for its line of an audited file whose bytes are the audited ones.
permitted_audited() {
  local name=${1#"$audited_package"/} key=${1#"$audited_package"/}:$2 sum count
  local -a listed=()
  [ "$name" != "$1" ] && [ -n "${audited_sha256[$name]:-}" ] || return 1
  if [ -z "${audited_sums[$name]:-}" ]; then
    sum=$(sha256sum < "$1") || sum=unread
    audited_sums[$name]=${sum%% *}
  fi
  [ "${audited_sums[$name]}" = "${audited_sha256[$name]}" ] && [ -n "${audited_matches[$key]:-}" ] ||
    return 1
  mapfile -t listed <<< "${audited_matches[$key]}"
  count=${audited_counts[$key]:-0}
  audited_counts[$key]=$((count + 1))
  [ "$count" -lt ${#listed[@]} ] && [ "${listed[count]}" = "$3" ]
}

repository_label='names the private deployment repository or its Dispatch project key'
company_label='names the company'
private_host_label='names a private internal host'
term_label="names a term of the deployment's own list (PRIVATE_NAME_TERMS)"
# The third rule's reading of a pull request's own text (PRIVATE_NAME_BARE_HOSTS=yes, the header
# says what it refuses): a host that ends in `.internal`, every label before it included, each
# starting with a letter or a digit. Its whole matches that name no private host: the two
# well-known names, with the trailing characters the rule may have captured. Neither is in the
# variables .github/private-names.toml ports, which read no such text.
bare_host_rule='([[:alnum:]][[:alnum:]-]*[.])*[[:alnum:]][[:alnum:]-]*[.]internal([^[:alnum:]._]|_+([^[:alnum:]]|$)|[.]([^[:alnum:]]|$)|$)'
allowed_bare_host='(metadata[.]google|host[.]docker)[.]internal([^[:alnum:].]|[.][^[:alnum:]]?|_+[^[:alnum:]]?)?'
bare_hosts=${PRIVATE_NAME_BARE_HOSTS:-no}
case $bare_hosts in
  yes | no) ;;
  *)
    echo "check-private-names: PRIVATE_NAME_BARE_HOSTS must be yes or no" >&2
    exit 2
    ;;
esac
public_only=${PRIVATE_NAME_PUBLIC_ONLY:-no}
case $public_only in
  yes | no) ;;
  *)
    echo "check-private-names: PRIVATE_NAME_PUBLIC_ONLY must be yes or no" >&2
    exit 2
    ;;
esac
rules=${PRIVATE_NAME_RULES:-all}
case $rules in
  all | terms) ;;
  *)
    echo "check-private-names: PRIVATE_NAME_RULES must be all or terms" >&2
    exit 2
    ;;
esac
if [ "$rules" = terms ] && [ "$public_only" = yes ]; then
  echo "::error::check-private-names: PRIVATE_NAME_RULES=terms and PRIVATE_NAME_PUBLIC_ONLY=yes:" \
    "a terms run applies the deployment's list alone and a public-only run holds none, so the two" \
    "together apply no rule" >&2
  exit 2
fi

lockfiles=(bun.lock go.sum go.work.sum)
targets=("$@")

# Every path list and hit below is a NUL-terminated record, so a file name holding a ":", a tab or
# a newline stays whole from its listing to its report.
matches=$(mktemp)
hits=$(mktemp)
paths=$(mktemp)
files=$(mktemp)
errors=$(mktemp)
patterns_file=$(mktemp)
# One file for each term's pattern, which term_spans reads alone, so no term reaches grep's
# arguments, which any process of the job can read.
pattern_dir=$(mktemp -d)
trap 'rm -f "$matches" "$hits" "$paths" "$files" "$errors" "$patterns_file"; rm -rf "$pattern_dir"' EXIT

# The characters whose case mapping folds to a letter but which grep's -i does not count beside
# it, each spelled as its UTF-8 bytes, since a Unicode normaliser rewrites three of them (the
# Kelvin, Angstrom and Ohm signs) to the letter they stand for.
dotless_i=$'\xc4\xb1'
dotted_capital_i=$'\xc4\xb0'
kelvin_sign=$'\xe2\x84\xaa'
long_s=$'\xc5\xbf'
a_ring=$'\xc3\xa5'
angstrom_sign=$'\xe2\x84\xab'
omega=$'\xcf\x89'
ohm_sign=$'\xe2\x84\xa6'
theta=$'\xce\xb8'
capital_theta_symbol=$'\xcf\xb4'
sharp_s=$'\xc3\x9f'
capital_sharp_s=$'\xe1\xba\x9e'

term_pattern() {
  local term=$1 char pattern='' i
  for ((i = 0; i < ${#term}; i++)); do
    char=${term:i:1}
    case ${char,,} in
      i | "$dotless_i") pattern+="[${char}i${dotless_i}${dotted_capital_i}]" ;;
      k) pattern+="[${char}k${kelvin_sign}]" ;;
      s | "$long_s") pattern+="[${char}s${long_s}]" ;;
      "$a_ring") pattern+="[${char}${a_ring}${angstrom_sign}]" ;;
      "$omega") pattern+="[${char}${omega}${ohm_sign}]" ;;
      "$theta") pattern+="[${char}${theta}${capital_theta_symbol}]" ;;
      "$sharp_s") pattern+="[${char}${sharp_s}${capital_sharp_s}]" ;;
      '.' | '[' | ']' | \\ | '(' | ')' | '*' | '+' | '?' | '{' | '}' | '|' | '^' | '$')
        pattern+="\\$char" ;;
      *) pattern+=$char ;;
    esac
  done
  printf '%s' "$pattern"
}

# The fourth rule's terms: each line of PRIVATE_NAME_TERMS with the blanks around it dropped, and
# none left empty (the header says why), each beside its pattern. They are read before this script
# prints anything, since every line below that carries a path or another command's message is
# masked with them. A byte-order mark is dropped wherever it is, and a no-break space counts as a
# blank at either end: [[:space:]] holds neither, and a term that kept one would match nothing
# while the count line still reported it read.
terms=()
term_patterns=()
bom=$'\xef\xbb\xbf'
nbsp=$'\xc2\xa0'
while IFS= read -r term; do
  term=${term//"$bom"/}
  while :; do
    term=${term#"${term%%[![:space:]]*}"}
    term=${term%"${term##*[![:space:]]}"}
    case $term in
      "$nbsp"*) term=${term#"$nbsp"} ;;
      *"$nbsp") term=${term%"$nbsp"} ;;
      *) break ;;
    esac
  done
  if [ -n "$term" ]; then
    terms+=("$term")
    term_patterns+=("$(term_pattern "$term")")
  fi
done <<< "${PRIVATE_NAME_TERMS:-}"
# A public-only run's job runs a pull request's own workflow files, which could print a list it
# held, so a list there is a mapping to remove, and the run stops before it prints a count.
if [ "$public_only" = yes ] && [ ${#terms[@]} -gt 0 ]; then
  echo "::error::check-private-names: PRIVATE_NAME_PUBLIC_ONLY=yes, but PRIVATE_NAME_TERMS holds" \
    "the deployment's list: a public-only run's job runs a pull request's own workflow files, so" \
    "it maps no secret. Drop the mapping, or run the check where a pull request cannot change the" \
    "code, from a GitHub Environment that admits main only" >&2
  exit 2
fi
for i in "${!term_patterns[@]}"; do printf '%s\n' "${term_patterns[i]}" > "$pattern_dir/term.$i"; done
# One line says how many terms the run read, and never a term: on a pull request's own run, the
# proof that the job holds the list. An empty list prints the warning below instead.
if [ ${#terms[@]} -gt 0 ]; then
  printf '%s\n' "${term_patterns[@]}" > "$patterns_file"
  if [ ${#terms[@]} -eq 1 ]; then read_count="1 term"; else read_count="${#terms[@]} terms"; fi
  echo "check-private-names: PRIVATE_NAME_TERMS: $read_count read"
fi

named_parts() {
  local record
  {
    printf '%s\0' "$@" | grep -z -n -E -i -e "$repository_rule" -e "$company_rule" || true
    printf '%s\0' "$@" | grep -z -n -E -e "$proper_noun_rule" || true
  } | while IFS= read -r -d '' record; do printf '%s\n' "${record%%:*}"; done
}

names_term() {
  [ ${#terms[@]} -gt 0 ] && grep -q -E -i -f "$patterns_file" <<< "$1"
}

# byte_length <text>: text's length in bytes, the unit of grep's -b offsets.
byte_length() { (LC_ALL=C; printf '%s' "${#1}"); }

term_spans() {
  local text=$1 at found start match i
  for i in "${!term_patterns[@]}"; do
    at=0
    while found=$(grep -a -o -b -E -i -f "$pattern_dir/term.$i" <<< "$(LC_ALL=C; printf '%s' "${text:at}")"); do
      found=${found%%$'\n'*}
      start=$((at + ${found%%:*}))
      match=${found#*:}
      printf '%s %s\n' "$start" "$((start + $(byte_length "$match")))"
      at=$((start + $(byte_length "${match:0:1}")))
    done
  done
}

# mask <text>: text, a path or a message that holds one, with each "/"-separated part that the
# first two rules match replaced by <name>, and each part an occurrence of a term touches, by
# byte offset and overlapping occurrences included, replaced too, a run of such parts by one
# <name>; so no fragment of a term is left. Every match is grep's, as the searches' are. A text
# that names_term still finds a term in after that is printed as <name> whole.
mask() {
  local IFS=/ masked_text i offset span_start span_end
  local -a parts=() masked=() starts=() ends=() touched=() kept=()
  read -r -d '' -a parts < <(printf '%s' "$1") || true
  masked=("${parts[@]}")
  if [ ${#parts[@]} -gt 0 ]; then
    while IFS= read -r i; do masked[i - 1]="<name>"; done < <(named_parts "${parts[@]}")
  fi
  if names_term "$1"; then
    offset=0
    for i in "${!parts[@]}"; do
      starts[i]=$offset
      ends[i]=$((offset + $(byte_length "${parts[i]}")))
      offset=$((ends[i] + 1))
    done
    while IFS=' ' read -r span_start span_end; do
      for i in "${!parts[@]}"; do
        if [ "${starts[i]}" -lt "$span_end" ] && [ "$span_start" -lt "${ends[i]}" ]; then
          touched[i]=1
        fi
      done
    done < <(term_spans "$1")
  fi
  for i in "${!masked[@]}"; do
    if [ -z "${touched[i]:-}" ]; then
      kept+=("${masked[i]}")
    elif [ "$i" -eq 0 ] || [ -z "${touched[i - 1]:-}" ]; then
      kept+=("<name>")
    fi
  done
  masked_text=${kept[*]}
  if names_term "$masked_text"; then masked_text="<name>"; fi
  printf '%s' "$masked_text"
}

for target in "${targets[@]}"; do
  if [ ! -e "$target" ]; then
    echo "check-private-names: $(mask "$target") does not exist, so there is nothing to scan there" >&2
    exit 2
  fi
done

# A run that checks no list says so on stdout, beside its verdict: a pass of the rules this script
# spells is no pass of the list, and the notice or warning below is stderr's. The command it names
# runs the check with the list by hand, and turns public-only off, since a public-only run handed
# the list exits 2.
by_hand_command="agent-secrets PRIVATE_NAME_TERMS -- env PRIVATE_NAME_PUBLIC_ONLY=no"
by_hand_command+=" .github/scripts/check-private-names.sh [path...]"
list_unchecked=''
if [ ${#terms[@]} -eq 0 ] && [ "$public_only" = yes ]; then
  list_unchecked="the deployment's own list (PRIVATE_NAME_TERMS) was not checked, since this run"
  list_unchecked+=" is public-only (PRIVATE_NAME_PUBLIC_ONLY=yes). In Actions, the jobs that hold the"
  list_unchecked+=" list check it: .github/workflows/private-names.yaml over the head and text of a"
  list_unchecked+=" same-repository pull request (not a fork's), docs-pages.yaml's site_names"
  list_unchecked+=" job over the built site, the names jobs of release.yaml and release-envoy-listener.yaml"
  list_unchecked+=" over each release's changelog entries, release.yaml's pi_envoy_names and"
  list_unchecked+=" pi_legion_names jobs over the whole packed pi-envoy and pi-legion packages, and"
  list_unchecked+=" release.yaml's claude_envoy_names job over the"
  list_unchecked+=" packed Claude Code plugin's dist/ and legion/, less the community skills it bundles,"
  list_unchecked+=" and over the whole packed Codex plugin. By hand, run the check with the list:"
  list_unchecked+=" $by_hand_command"
  echo "::notice::check-private-names: a public-only run (PRIVATE_NAME_PUBLIC_ONLY=yes) checked only" \
    "the rules this script spells; the deployment's own list is checked where a pull request" \
    "cannot change the code (.github/workflows/private-names.yaml, the release and docs-pages jobs)" >&2
elif [ ${#terms[@]} -eq 0 ] && [ "$rules" = terms ]; then
  echo "::error::check-private-names: PRIVATE_NAME_RULES=terms, but PRIVATE_NAME_TERMS is unset or" \
    "empty: a terms run applies the deployment's list alone, so with none it would pass over" \
    "text it never checked" >&2
  exit 2
elif [ ${#terms[@]} -eq 0 ]; then
  case ${GITHUB_EVENT_NAME:-} in
    '' | pull_request | pull_request_review)
      # Outside Actions the run is a person's or an agent's: name the command that reads the list.
      local_list=''
      if [ -z "${GITHUB_EVENT_NAME:-}" ]; then
        local_list=". Where a secrets broker holds the list under that name, run the check under it:"
        local_list+=" $by_hand_command"
      fi
      list_unchecked="the deployment's own list (PRIVATE_NAME_TERMS) was not checked, since it is"
      list_unchecked+=" unset or empty$local_list"
      echo "::warning::check-private-names: PRIVATE_NAME_TERMS is unset or empty, so only the" \
        "rules this script spells ran, and no term of the deployment's own list was checked$local_list" >&2
      ;;
    *)
      echo "::error::check-private-names: PRIVATE_NAME_TERMS is unset or empty on a" \
        "$GITHUB_EVENT_NAME run, which must check the deployment's own list: map" \
        "'PRIVATE_NAME_TERMS: \${{ secrets.PRIVATE_NAME_TERMS }}' into this step's env, in a job" \
        "whose GitHub Environment (release or private-names) holds that secret; a job that runs a" \
        "pull request's own workflow files sets PRIVATE_NAME_PUBLIC_ONLY=yes instead" >&2
      exit 2
      ;;
  esac
fi

# sanitized <command...>: runs the command with its error output masked line by line, since a
# command's message can carry a path that names something private; returns the command's exit.
sanitized() {
  local status=0 line
  "$@" 2> "$errors" || status=$?
  while IFS= read -r line; do printf '%s\n' "$(mask "$line")" >&2; done < "$errors"
  return "$status"
}

if [ ${#targets[@]} -eq 0 ]; then
  if ! sanitized git -c core.quotePath=false ls-files -z --cached --others --exclude-standard > "$matches"; then
    echo "check-private-names: git ls-files failed, so the repository's files are unknown" >&2
    exit 2
  fi
  sort -z -u "$matches" > "$paths"
else
  if ! sanitized find "${targets[@]}" -print0 > "$paths"; then
    echo "check-private-names: find failed over the named paths, so their files are unknown" >&2
    exit 2
  fi
fi
entries=0
regular=0
while IFS= read -r -d '' path; do
  entries=$((entries + 1))
  if [ -f "$path" ] && [ ! -L "$path" ]; then
    regular=$((regular + 1))
    for lockfile in "${lockfiles[@]}"; do
      if [ "${path##*/}" = "$lockfile" ]; then continue 2; fi
    done
    printf '%s\0' "$path"
  fi
done < "$paths" > "$files"
if [ ${#targets[@]} -eq 0 ]; then
  scanned="$entries files in the repository"
else
  shown=()
  for target in "${targets[@]}"; do shown+=("$(mask "$target")"); done
  scanned="$regular files under ${shown[*]}"
fi

# run <command...>: appends the command's output to $matches; a failed search (exit 2 or more,
# where grep's 1 means no match) stops the check.
run() {
  local status=0
  sanitized "$@" >> "$matches" || status=$?
  if [ "$status" -gt 1 ]; then
    echo "check-private-names: the search with $1 failed (exit $status)" >&2
    exit 2
  fi
}

# allowed <file> <match>: whether a committed rule's whole match names no private host: a reserved
# example host, one of the two well-known names a pull request's text may hold, the NATS client's
# property in the Claude plugin's bundle that vendors it, or one of the two Lean names, which are
# read in the match's own case.
allowed() {
  local match=${2,,}
  [[ $match =~ ^($allowed_host)$ ]] && return
  [[ $match =~ ^($allowed_bare_host)$ ]] && return
  [[ $2 =~ ^$namespace_host || $2 =~ ^$lean_option$ ]] && return
  [[ $1 == "$vendored_nats" && $match =~ ^$vendored_property$ ]]
}

# permitted <rule> <file> <line> <match>: whether the audited upstream matches above let this
# whole match of that committed rule pass. Two rules share the company's label, so the rule's own
# name says which list applies.
permitted() {
  case $1 in
    private_host_rule) permitted_pi_nats "$2" "$3" "$4" ;;
    proper_noun_rule) permitted_audited "$2" "$3" "$4" ;;
    *) return 1 ;;
  esac
}

# search <label> <rule> <grep pattern option...>: appends one "line<TAB>label<TAB>path" record per
# line of a file where the pattern (`-E -e <rule>`, or `-E -i -f <patterns file>`) matches,
# searching every file of $files with one grep per batch xargs makes (an exit of 2 or more from any
# batch fails the search). Each batch runs under sh with no SHELLOPTS or BASHOPTS, so no option
# this script's caller exported (xtrace, errexit) reaches it. <rule> names the committed rule
# (repository_rule, company_rule, proper_noun_rule, private_host_rule or bare_host_rule), or is
# `term` for the fourth rule. For a committed rule, a whole match that allowed names, or that
# permitted lets pass for that rule, is dropped first; a term has no such exception. Each match
# is its own record, so a dropped one leaves every other match on its line standing.
search() {
  local label=$1 rule=$2 file rest line match offset
  local -a match_options=()
  shift 2
  if [[ $rule == private_host_rule && -n $lean_go_prefix ]]; then
    match_options=(-b)
  fi
  : > "$matches"
  # shellcheck disable=SC2016 # the batch's own shell expands "$@" and $?, not this one
  run xargs -0 -r env -u SHELLOPTS -u BASHOPTS sh -c \
    'grep "$@"; status=$?; [ "$status" -le 1 ] || exit 255' search -n -o -H -Z -I "${match_options[@]}" "$@" -- < "$files"
  while IFS= read -r -d '' file && IFS= read -r rest; do
    line=${rest%%:*}
    match=${rest#*:}
    if ((${#match_options[@]})); then
      offset=${match%%:*}
      match=${match#*:}
      if allowed_lean_go_host "$file" "$offset" "$match"; then continue; fi
    fi
    if [ "$rule" != term ]; then
      if allowed "$file" "$match"; then continue; fi
      if permitted "$rule" "$file" "$line" "$match"; then continue; fi
    fi
    printf '%s\t%s\t%s\0' "$line" "$label" "$file"
  done < "$matches" >> "$hits"
}

search_paths() {
  local label=$1 path
  shift
  : > "$matches"
  run grep -z "$@" "$paths"
  while IFS= read -r -d '' path; do
    printf '0\t%s in its path\t%s\0' "$label" "$path"
  done < "$matches" >> "$hits"
}

if [ "$rules" = all ]; then
  search "$repository_label" repository_rule -E -i -e "$repository_rule"
  search "$company_label" company_rule -E -i -e "$company_rule"
  search "$company_label" proper_noun_rule -E -e "$proper_noun_rule"
  search "$private_host_label" private_host_rule -E -i -e "$private_host_rule"
  if [ "$bare_hosts" = yes ]; then
    search "$private_host_label" bare_host_rule -E -i -e "$bare_host_rule"
  fi
  search_paths "$repository_label" -E -i -e "$repository_rule"
  search_paths "$company_label" -E -i -e "$company_rule"
  search_paths "$company_label" -E -e "$proper_noun_rule"
fi
if [ ${#terms[@]} -gt 0 ]; then
  search "$term_label" term -E -i -f "$patterns_file"
  search_paths "$term_label" -E -i -f "$patterns_file"
fi

# escape_data <text>: text as a workflow command's message, its %, CR and LF escaped as GitHub
# reads them.
escape_data() {
  local text=${1//'%'/%25}
  text=${text//$'\r'/%0D}
  printf '%s' "${text//$'\n'/%0A}"
}

# escape_property <text>: text as a workflow command's property value: escaped as a message is,
# and its ":" and "," too.
escape_property() {
  local text
  text=$(escape_data "$1")
  text=${text//:/%3A}
  printf '%s' "${text//,/%2C}"
}

# The records name each file by its own path, so they are made unique by file and line before any
# path is masked: two files that print alike once masked count as two findings.
if [ -s "$hits" ]; then
  sort -z -t $'\t' -k3 -k1,1n -u -o "$hits" "$hits"
  findings=0
  while IFS= read -r -d '' hit; do
    findings=$((findings + 1))
    line=${hit%%$'\t'*}
    rest=${hit#*$'\t'}
    label=${rest%%$'\t'*}
    path=$(mask "${rest#*$'\t'}")
    if [ "$line" = 0 ]; then
      printf '::error::%s\n' "$(escape_data "$path: $label")"
    else
      printf '::error file=%s,line=%s::%s\n' "$(escape_property "$path")" "$line" \
        "$(escape_data "$path:$line: $label")"
    fi
  done < "$hits"
  echo "check-private-names: $findings finding(s) ($scanned). This repository is public, so:"
  echo "  - for the deployment repository write \"the deployment repository\" or <deployment repo>, and"
  echo "    use a neutral project key such as ACME in a fixture or example;"
  echo "  - for the company write \"the company\". Its first word capitalized or in capitals is the"
  echo "    company's name wherever it stands, at the start of a sentence or a heading or before a \"_\""
  echo "    too, so reword that sentence or rename that constant;"
  echo "  - for a host write a reserved example host such as <name>.internal.example. Code that only"
  echo "    looks like one, such as a field chain <value>.internal.<field> or a module file named"
  echo "    that way, is refused too: rename it, or reach the field through a variable;"
  echo "  - for a term of PRIVATE_NAME_TERMS, the deployment's own list, write the neutral form above"
  echo "    that fits it (\"the deployment repository\", \"the company\", a placeholder id). The list"
  echo "    is an Actions secret, so this log never prints the term: read the reported line;"
  echo "  - for a file or directory whose path is reported with <name> in it, rename it."
  if [ -n "$list_unchecked" ]; then echo "check-private-names: $list_unchecked"; fi
  exit 1
fi

if [ "$rules" = terms ]; then
  echo "check-private-names: no file or path names a term of PRIVATE_NAME_TERMS (${#terms[@]} terms)," \
    "the one rule a terms run applies ($scanned)"
  exit 0
fi
named="the private deployment repository or the company"
if [ ${#terms[@]} -gt 0 ]; then
  named="the private deployment repository, the company or a term of PRIVATE_NAME_TERMS"
  named+=" (${#terms[@]} terms)"
fi
echo "check-private-names: no file or path names $named, and no text names a private internal" \
  "host ($scanned)${list_unchecked:+; $list_unchecked}"
