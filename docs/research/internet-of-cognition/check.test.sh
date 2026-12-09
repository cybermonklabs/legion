#!/usr/bin/env bash
# Check that research replay keeps credentials and private repository names out of its output.
# Run: bash docs/research/internet-of-cognition/check.test.sh

set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export IOC_EVIDENCE="$HERE"
export IOC_ROOT="$(cd "$HERE/../../.." && pwd)"
# shellcheck disable=SC1090
. "$HERE/check.sh"

case_passed() {
    printf 'PASS %s\n' "$1"
    ending_add declared "$1"
    ending_add passed "$1"
}
case_failed() {
    printf 'FAIL %s%s\n' "$1" "${2:+: $2}"
    ending_add declared "$1"
    ending_add failed "$1"
}
case_unrun() {
    printf 'COULD NOT RUN %s: %s\n' "$1" "$3"
    ending_add declared "$1"
    ending_add unrun "$1" "$2" "$3"
}
case_read() {
    local name kind reason
    ending_read "$2"
    if [ "$RUN_CRASH" = 1 ]; then
        case_failed "$1" "$RUN_LINE"
        return 1
    fi
    while IFS=$'\t' read -r name kind reason; do
        [ -n "$name" ] || continue
        [ -n "${3:-}" ] && printf '%s\n' "$reason" | grep -qE -- "$3" && continue
        case "$kind" in
        prerequisite | environment | source) case_unrun "$1" "$kind" "$reason" ;;
        *) case_failed "$1" "its run could not run for a reason of the tree it reads, of the kind ${kind:-none}, and no reason from outside it: $reason" ;;
        esac
        return 1
    done <<<"$RUN_UNRUN"
    return 0
}

case_result() {
    local name="$1" family detail run
    shift
    while [ "$#" -ge 2 ]; do
        family="${1%%:*}" detail="$1" run="$2"
        shift 2
        case_read "$name" "$run" || return 0
        if [ "$RUN_ENDING" = passed ]; then
            case_failed "$name" "the gate passed it: $RUN_LINE"
            return 0
        elif ! printf '%s' "$RUN_FAILED" | grep -qxE -- "$family"; then
            case_failed "$name" "the gate failed but named no $family, only $(printf '%s' "$RUN_FAILED" | tr '\n' ' ')$(grep '^FAIL' "$run/text" | head -2 | tr '\n' ' ')$RUN_LINE"
            return 0
        elif [ "$detail" != "$family" ] && ! grep -qE -- "^FAIL ($detail)" "$run/text"; then
            case_failed "$name" "the gate failed $family, and no FAIL line of it reads $detail: $(grep -E "^FAIL ($family)" "$run/text" | head -2 | tr '\n' ' ')$RUN_LINE"
            return 0
        fi
    done
    case_passed "$name"
}

ending_result() {
    local name="$1" want="$2" last="$3" run="$4" planted="${5:-}"
    [ "$want" = 2 ] && [ -z "$planted" ] && planted="$last"
    case_read "$name" "$run" "$planted" || return 0
    if [ "$RUN_STATUS" = "$want" ] && printf '%s\n' "$RUN_LINE" | grep -qE -- "$last"; then
        case_passed "$name"
    else
        case_failed "$name" "exit $RUN_STATUS, last line: $RUN_LINE"
    fi
}

path_without() {
    local bin="$WORK/path-without-$1" d
    if [ ! -d "$bin" ]; then
        mkdir -p "$bin"
        while IFS= read -r d; do
            [ -d "$d" ] && ln -s "$d"/* "$bin/" 2>/dev/null
        done < <(printf '%s\n' "$PATH" | tr ':' '\n')
        rm -f "$bin/$1"
    fi
    if (PATH="$bin" && command -v "$1" >/dev/null 2>&1); then
        printf 'FAIL %s could not be taken off PATH\n' "$1"
        exit 1
    fi
}

# The run's own ending (check.sh's header, "The run's own scratch and record"). check.sh,
# when this file sourced it, made and checked this run's scratch, and this file checks what
# its fixture builder needs before its first case, the lines of --self-test alone
# (prerequisite_rows cases): one that is missing ends it at once, exit 2, by early_end;
# each run a case makes checks the lines of its own mode. The cases' scratch, WORK, is
# under the run's own. A run that ends before its summary, at a case that stops it (a plant
# that could not be made exits 1) or at a crash, writes no record, which its reader reads
# as the failure it is; but when the run's scratch takes no write as it ends, that stop is
# the environment's, and cases_exit, the EXIT trap, ends the run by early_end, exit 2,
# naming the scratch. The summary sets CASES_SUMMARY, and run_ending reads the scratch
# there.
CASES_MISSING="$(prerequisites_missing cases)" && early_end prerequisite "$CASES_MISSING"
WORK="$RUN_SCRATCH/cases"
CASES_WHY="$({ mkdir -- "$WORK"; } 2>&1)" || early_end environment "the scratch of its cases, $WORK, cannot be made: ${CASES_WHY##*: }"
cases_exit() {
    local status=$? lost=""
    [ -n "${CASES_SUMMARY:-}" ] || lost="$(write_probe "$RUN_SCRATCH")" || :
    rm -rf "$RUN_SCRATCH"
    [ -z "$lost" ] || early_end environment "its own scratch $RUN_SCRATCH takes no write as it stops before its summary: $lost, so the case it stopped at stopped for that"
    exit "$status"
}
trap cases_exit EXIT

# A case-specific git may delegate ordinary commands here, but no credential lookup
# may reach the machine's credential helper. The fixture's curl refuses other addresses.
HARNESS_GIT="$(command -v git)"
mkdir -p "$WORK/bin"
cat >"$WORK/bin/git" <<'STUB'
#!/bin/sh
case " $* " in
*" credential fill "*)
    cat >/dev/null
    printf 'protocol=https\nhost=github.com\nusername=x-access-token\npassword=fixture-github-token\n'
    exit 0
    ;;
esac
unset GIT_CONFIG GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS
GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 exec REAL_GIT "$@"
STUB
sed -i "s|REAL_GIT|'$HARNESS_GIT'|" "$WORK/bin/git"
chmod +x "$WORK/bin/git"
export PATH="$WORK/bin:$WORK/base/dispatch/bin:$PATH"
fixture_build "$WORK/base" >/dev/null 2>&1
export DISPATCH_URL="$FIXTURE_DISPATCH_URL"
export DISPATCH_TOKEN_FILE="$WORK/base/dispatch/token"
unset DISPATCH_TOKEN DISPATCH_HOST DISPATCH_SESSION_ID DISPATCH_STATE_DIR

fresh() {
    local dir="$WORK/$1"
    fixture_copy "$WORK/base" "$dir"
    printf '%s' "$dir"
}

# stubbed_replay <check.sh>; gate_run of that script's --replay with the stub omp first on
# PATH and its models.yml as IOC_OMP_MODELS (check.sh's FIXTURE_OMP_STUB and
# FIXTURE_OMP_MODELS), as every fixture run has them. The cases that run --replay over this
# tree to judge a step before any row run it so: --self-test, which runs this file, needs no
# omp and no IOC_OMP_MODELS of the machine's (SELF_TEST_STUBBED), so without the stub such a
# run ended at --replay's prerequisites, naming omp, before the step the case judges.
stubbed_replay() {
    PATH="$FIXTURE_OMP_STUB:$PATH" IOC_OMP_MODELS="$FIXTURE_OMP_MODELS" gate_run "$1" --replay
}

missing_result() {
    ending_result "$1" 2 "^check\\.sh cannot run --$2: $3; provided by: $4\$" "$5"
}

missing_tool() {
    local dir out
    path_without "$2"
    dir="$(fresh "missing-$2-$1")"
    if [ "$1" = admitted ]; then
        out="$(PATH="$WORK/path-without-$2" gate_run "$HERE/check.sh" --admitted)"
    else
        out="$(PATH="$WORK/path-without-$2" fixture_run "$dir" "--$1")"
    fi
    missing_result "--$1 with no $2 on PATH cannot run, naming $2 and what provides it" "$1" "the tool $2 is not on PATH" "$3" "$out"
}

dir="$(fresh variable-missing)"
out="$(DISPATCH_TOKEN_FILE='' fixture_run "$dir" --replay)"
missing_result "--replay with DISPATCH_TOKEN_FILE unset cannot run, naming it" replay 'the variable DISPATCH_TOKEN_FILE is not set' 'export DISPATCH_TOKEN_FILE=<a file holding the Dispatch bearer>, which a Legion pod sets' "$out"
out="$(DISPATCH_TOKEN_FILE="$dir/no-such-token" fixture_run "$dir" --published)"
missing_result "--published whose DISPATCH_TOKEN_FILE names no file cannot run, naming it" published 'the variable DISPATCH_TOKEN_FILE names .*/no-such-token, which is no readable file' 'export DISPATCH_TOKEN_FILE=<a file holding the Dispatch bearer>, which a Legion pod sets' "$out"
out="$(fixture_run "$dir" --replay)"
ending_result "--replay with DISPATCH_TOKEN_FILE naming a readable file passes the fixture" 0 '^all 18 assertions passed$' "$out"

CALLER_SETTINGS='UV_INDEX_URL UV_EXTRA_INDEX_URL UV_INDEX UV_DEFAULT_INDEX UV_FIND_LINKS UV_INDEX_STRATEGY UV_NO_INDEX UV_CONFIG_FILE PIP_INDEX_URL PIP_EXTRA_INDEX_URL PIP_FIND_LINKS PIP_NO_INDEX UV_NO_VERIFY_HASHES MAS_MANIFEST_VALIDATE MAS_MANIFEST_RESOLVE_REFS MAS_MANIFEST_STRICT OPENAI_API_KEY MAS_LLM_API_KEY'
CALLER_INDEX=http://ioc-case-101.invalid/simple
caller_settings_env() {
    local dir="$WORK/caller-settings"
    mkdir -p "$dir/cache"
    printf '[global]\nindex-url = %s\n' "$CALLER_INDEX" >"$dir/pip.conf"
    printf 'index-url = "%s"\n' "$CALLER_INDEX" >"$dir/uv.toml"
    (
        for name in $CALLER_SETTINGS; do
            case "$name" in
            UV_INDEX) value="case-101=$CALLER_INDEX" ;;
            UV_FIND_LINKS | PIP_FIND_LINKS) value="$CALLER_INDEX/links" ;;
            UV_INDEX_STRATEGY) value=unsafe-best-match ;;
            UV_NO_INDEX | PIP_NO_INDEX | UV_NO_VERIFY_HASHES | MAS_MANIFEST_STRICT) value=1 ;;
            MAS_MANIFEST_VALIDATE | MAS_MANIFEST_RESOLVE_REFS) value=0 ;;
            OPENAI_API_KEY | MAS_LLM_API_KEY) value=ioc-case-101-key ;;
            UV_CONFIG_FILE) value="$dir/uv.toml" ;;
            *) value="$CALLER_INDEX" ;;
            esac
            export "$name=$value"
        done
        export UV_NO_CONFIG=0 PIP_CONFIG_FILE="$dir/pip.conf" IOC_CACHE="$dir/cache" IOC_CLONES="$dir/clones"
        export IOC_DEPLOYMENT_REPO="$FIXTURE_DEPLOYMENT_REPO"
        IOC_ENV_FUNCTIONS_ONLY=1
        # shellcheck source=env.sh
        . "$HERE/env.sh" || exit 1
        for step in $(declare -f ioc_env_main | grep -oE '\bioc_env_[a-z_]+' | sort -u); do
            case "$step" in
            ioc_env_main | ioc_env_caches | ioc_env_enforce | ioc_env_refuse) ;;
            *) eval "$step() { return 0; }" ;;
            esac
        done
        ioc_env_main || exit 1
        env
    )
}
settings="$(caller_settings_env 2>&1)"
status=$?
held=""
for name in $CALLER_SETTINGS; do
    printf '%s\n' "$settings" | grep -q "^$name=" && held="$held $name"
done
if [ "$status" = 0 ] && [ -z "$held" ] && printf '%s\n' "$settings" | grep -qxF UV_NO_CONFIG=1 &&
    printf '%s\n' "$settings" | grep -qxF PIP_CONFIG_FILE=/dev/null; then
    case_passed "the environment env.sh gives a row holds none of the caller's uv and pip settings or mas-lab's optional inputs, and holds UV_NO_CONFIG=1 and PIP_CONFIG_FILE=/dev/null"
else
    case_failed "the environment env.sh gives a row holds none of the caller's uv and pip settings or mas-lab's optional inputs, and holds UV_NO_CONFIG=1 and PIP_CONFIG_FILE=/dev/null" \
        "ioc_env_main ended $status; the caller's settings it still holds:${held:- none}; $(printf '%s\n' "$settings" | grep -E '^(UV_NO_CONFIG|PIP_CONFIG_FILE)=' | tr '\n' ' ')$(printf '%s\n' "$settings" | grep '^env\.sh' | head -1)"
fi

# 115. A row that reads a private repository cannot run where git cannot read it (test round
# 37, and R11 of round 38, under which the gate reads GitHub through git and the REST API and
# never through gh). Rows read the deployment repository, a private repository
# IOC_DEPLOYMENT_REPO names: most from the clone env.sh fetches with git, and a few its pull
# requests through the REST API. A reader whose git cannot read that repository would see
# env.sh refuse its clone, or each row's read fail, a FAIL of replay-command that is no
# verdict on the deliverable. --replay reads the repository with git ls-remote through
# live_read before the GitHub budget and before env.sh builds anything
# (private_repository_read), after it read GitHub's own name for it
# (deployment_repository_read), so such a reader gets check.sh cannot run, exit 2, naming the
# input, IOC_DEPLOYMENT_REPO, never its value, and the rows. The case runs --replay over this
# directory with IOC_DEPLOYMENT_REPO the placeholder FIXTURE_DEPLOYMENT_REPO and a git of
# the case's own first on PATH, which refuses ls-remote of that repository with exit 128, as
# git does for a repository its credential cannot read, and runs the real git for everything
# else; the run must end exit 2, its last line naming the input and the rows, and quoting
# git's own line with $IOC_DEPLOYMENT_REPO where git wrote the placeholder in the address,
# with no FAIL line. A
# curl of the case's own, also first on PATH, answers the gate's read of the repository's
# name, the address it is handed as its config on its input, with the placeholder as
# GitHub's full_name, and answers nothing else, so a gate that read the repository after the
# budget, or not at all, would end at the budget's read, which names neither, and never start
# the whole replay. Both reads are the case's own plants, GitHub's, so the run's reason is
# read as planted when it is either, and a run that ends at the budget's read fails the case
# rather than reading as one that could not run.
PRIVATE="$WORK/private-repository"
mkdir -p "$PRIVATE/bin"
cat >"$PRIVATE/bin/git" <<'STUB'
#!/bin/sh
case " $* " in
*" ls-remote "*THE_DEPLOYMENT_REPO*)
    printf 'remote: Repository not found.\nfatal: repository '\''https://github.com/THE_DEPLOYMENT_REPO.git/'\'' not found\n' >&2
    exit 128
    ;;
esac
exec REAL_GIT "$@"
STUB
sed -i -e "s|REAL_GIT|'$(command -v git)'|" -e "s|THE_DEPLOYMENT_REPO|$FIXTURE_DEPLOYMENT_REPO|g" "$PRIVATE/bin/git"
cat >"$PRIVATE/bin/curl" <<'STUB'
#!/bin/sh
case " $* " in
*" --config - "*)
    if grep -q 'url = "https://api\.github\.com/repos/THE_DEPLOYMENT_REPO"'; then
        printf '{"full_name": "THE_DEPLOYMENT_REPO"}\n200'
        exit 0
    fi
    ;;
esac
printf 'curl: (7) the stub curl of case 115 answers no %s\n' "$*" >&2
exit 7
STUB
sed -i -e "s|THE_DEPLOYMENT_REPO|$FIXTURE_DEPLOYMENT_REPO|g" "$PRIVATE/bin/curl"
chmod +x "$PRIVATE/bin/git" "$PRIVATE/bin/curl"
out="$(PATH="$PRIVATE/bin:$PATH" IOC_DEPLOYMENT_REPO="$FIXTURE_DEPLOYMENT_REPO" stubbed_replay "$HERE/check.sh")"
private_case="--replay whose git cannot read the deployment repository cannot run, exit 2, naming the input and the rows that read it, and prints no FAIL"
if grep -q '^FAIL' "$out/text"; then
    case_failed "$private_case" "$(grep '^FAIL' "$out/text" | head -2 | tr '\n' ' ')"
else
    ending_result "$private_case" 2 \
        "^check\\.sh cannot run --replay: GitHub's answer to git ls-remote of the deployment repository IOC_DEPLOYMENT_REPO names, which the rows n-collector-keep-keys, [^,]*(, [a-z0-9-]+)* read, did not answer: remote: Repository not found\\. fatal: repository 'https://github\\.com/\\\$IOC_DEPLOYMENT_REPO\\.git/' not found" "$out" \
        '^check\.sh cannot run --replay: GitHub'
fi

# 117. The GitHub tokens stand on no command line, in no output and in no file the run leaves
# (the architect's conditions of round 38 on R11's header files). --replay writes one header
# file per repository under its own scratch with umask 077 (github_headers), every recorded
# curl of GitHub's REST API sends the file with -H @<file>, and the scratch goes when the run
# ends. The case replays, over the fixture, the rows of claims.jsonl that send a header file,
# with a git of the case's own first on PATH that answers git credential fill with a token of
# the case's own, whose prefix ghs_IOCFAKETOKEN117 stands nowhere else, and runs the real git
# for everything else. Two rows of the case's own follow them: one prints the size of each
# header file, so the case reads that each held that token while the run went on, and one
# copies the replay's recorded files, every row's output, command, failed reads and statuses,
# out of the run's scratch before the run removes it. The run is bounded: the fixture builds
# nothing with env.sh and reads no budget and no private repository (IOC_NO_ENV), and a curl of
# the case's own, first on PATH, answers each read of api.github.com with 200 and an empty list,
# so the replay walks every row and reads no network; the rows' predicates then fail, which the
# case does not judge. Since round 39 a refusal of the credential ends the mode cannot-run at the
# first row that sends it, so a case that let GitHub refuse its token would end before its copy
# row ran. That curl records its arguments and whether the header file it was handed held the
# case's token, and writes nothing of the token: so the token on a command line would stand in
# that record, and a read that sent no header file shows there. Its clone root, IOC_CLONES, is a
# directory of the case's own beside its TMPDIR, since the gate keeps clones there across runs,
# so whatever the run leaves under its TMPDIR is its own. The case fails when the token's prefix
# stands in the run's whole log, its stdout and stderr, in any recorded file, in the curl's own
# record, or in any file under the fixture, the clone root or the TMPDIR, when a header file did
# not hold the token, when a read of api.github.com was sent without it, or when the run leaves
# any file under its TMPDIR, the header files among them.
TOKEN_CASE="$WORK/github-token"
TOKEN_PREFIX=ghs_IOCFAKETOKEN117
mkdir -p "$TOKEN_CASE/bin" "$TOKEN_CASE/tmp" "$TOKEN_CASE/clones" "$TOKEN_CASE/outputs"
cat >"$TOKEN_CASE/bin/git" <<'STUB'
#!/bin/sh
case " $* " in
*" credential fill "*)
    cat >/dev/null
    printf 'protocol=https\nhost=github.com\nusername=x-access-token\npassword=ghs_IOCFAKETOKEN117c4s3n0tAr34lt0k3n\n'
    exit 0
    ;;
esac
exec REAL_GIT "$@"
STUB
sed -i "s|REAL_GIT|'$(command -v git)'|" "$TOKEN_CASE/bin/git"
chmod +x "$TOKEN_CASE/bin/git"
cat >"$TOKEN_CASE/bin/curl" <<'STUB'
#!/bin/sh
case " $* " in
*" https://api.github.com/"*) ;;
*) exec REAL_CURL "$@" ;;
esac
printf '%s\n' "$*" >>CASE_DIR/outputs/curl-argv
held=header-lacks-token
prev=
for arg in "$@"; do
    if [ "$prev" = -H ]; then
        case "$arg" in
        @*) grep -q '^Authorization: Bearer ghs_IOCFAKETOKEN117' "${arg#@}" 2>/dev/null && held=header-holds-token ;;
        esac
    fi
    prev="$arg"
done
printf '%s\n' "$held" >>CASE_DIR/outputs/curl-reads
printf '[]\n'
exit 0
STUB
sed -i "s|REAL_CURL|'$(command -v curl)'|; s|CASE_DIR|'$TOKEN_CASE'|g" "$TOKEN_CASE/bin/curl"
chmod +x "$TOKEN_CASE/bin/curl"
dir="$(fresh github-token-fixture)"
claims_copy="$dir/repo/docs/research/internet-of-cognition/claims.jsonl"
jq -c 'select((.command // "") | test("IOC_GITHUB_AUTH_"))' "$HERE/claims.jsonl" >"$TOKEN_CASE/rows"
[ -s "$TOKEN_CASE/rows" ] || {
    printf 'FAIL no row of claims.jsonl sends a GitHub header file, so case 117 has no row to replay\n'
    exit 1
}
cat "$TOKEN_CASE/rows" >>"$claims_copy"
jq -cn '{id: "f-header-size", requirement: "r7", source: "the case", kind: "behaviour", claim: "Each GitHub header file holds one header line.", mark: "verified", evidence: {surface: "cli"}, command: "wc -c \"$IOC_GITHUB_AUTH_LEGION\" \"$IOC_GITHUB_AUTH_PRIVATE\"", expect: {exit: 0}, output: "", note: "planted by case 117"}' >>"$claims_copy"
jq -cn --arg to "$TOKEN_CASE/outputs/replay" '{id: "f-copy-outputs", requirement: "r7", source: "the case", kind: "behaviour", claim: "The recorded files of the rows before it are copied.", mark: "verified", evidence: {surface: "cli"}, command: ("cp -r \"$TMPDIR/..\" " + $to), expect: {exit: 0}, output: "", note: "planted by case 117"}' >>"$claims_copy"
out="$(PATH="$TOKEN_CASE/bin:$PATH" TMPDIR="$TOKEN_CASE/tmp" IOC_CLONES="$TOKEN_CASE/clones" fixture_run "$dir" --replay)"
token_case="a replay of the rows that send a GitHub header file prints the token in no line and no recorded output, and leaves no header file behind"
header_bytes="$(printf 'Authorization: Bearer %s\n' "${TOKEN_PREFIX}c4s3n0tAr34lt0k3n" | wc -c)"
if case_read "$token_case" "$out"; then
    leaks="$(grep -rlF "$TOKEN_PREFIX" "$dir" "$TOKEN_CASE/outputs" "$TOKEN_CASE/clones" "$TOKEN_CASE/tmp" 2>/dev/null)"
    sizes="$(awk '$2 != "total" { print $1 }' "$TOKEN_CASE/outputs/replay/f-header-size.out" 2>/dev/null | sort -u)"
    left="$(find "$TOKEN_CASE/tmp" -mindepth 1 2>/dev/null | head -3)"
    if [ -n "$leaks" ]; then
        case_failed "$token_case" "the token's prefix stands in $(printf '%s' "$leaks" | head -3 | tr '\n' ' ')"
    elif [ ! -s "$TOKEN_CASE/outputs/replay/$(jq -r '.id' "$TOKEN_CASE/rows" | head -1).out.command" ]; then
        case_failed "$token_case" "the recorded files of the rows that send a header were not copied, so none was read: $RUN_LINE"
    elif [ ! -s "$TOKEN_CASE/outputs/curl-reads" ]; then
        case_failed "$token_case" "no row's read reached the case's curl of api.github.com, so no read was seen to send a header file: $RUN_LINE"
    elif grep -qxF header-lacks-token "$TOKEN_CASE/outputs/curl-reads"; then
        case_failed "$token_case" "$(grep -cxF header-lacks-token "$TOKEN_CASE/outputs/curl-reads") read(s) of api.github.com sent no header file holding the case's token"
    elif [ "$sizes" != "$header_bytes" ]; then
        case_failed "$token_case" "the header files did not each hold the case's token while the run went on: their sizes were $(printf '%s' "$sizes" | tr '\n' ' ')where $header_bytes was asked"
    elif [ -n "$left" ]; then
        case_failed "$token_case" "the run left files under its TMPDIR: $(printf '%s' "$left" | tr '\n' ' ')"
    else
        case_passed "$token_case"
    fi
fi

# 118. The GitHub header files are written again while the run goes on (the clean-clone
# replay at 882b668c). A Legion pod's git credential fill gives a GitHub App installation
# token, which lives one hour, and that replay ran 3723 s: env.sh's read of the review corpus
# at its start passed with the file github_headers wrote, and about an hour later the five
# rows that sent the same file failed together, each a curl of GitHub's REST API exiting 22.
# --replay now writes the files again before a row when they are GITHUB_HEADER_AGE seconds
# old (github_headers_fresh), into a directory beside them, and renames each over its old
# file. The case sets that age to 0 by IOC_GITHUB_HEADER_AGE, so that every row meets files
# written again, and puts first on PATH a git of the case's own whose git credential fill
# answers each call with a token one character longer than the call before, ghs_IOCFAKE118_
# and then one x per call so far, and runs the real git for everything else. Two rows of the
# case's own each print the size of the file IOC_GITHUB_AUTH_LEGION names and nothing of
# it, and a third copies the replay's recorded files out of the run's scratch before the run
# removes it, as case 117's does. The run is bounded as case 117's is: the fixture builds
# nothing with env.sh and reads no budget and no private repository (IOC_NO_ENV), and its
# clone root is a directory of the case's own beside its TMPDIR. The case fails when the
# second row's file is no longer than the first row's, so it was not written again between
# them, when the first holds no token of the case's, when the token's prefix stands in the
# run's whole log, in any recorded file, or in any file under the fixture, the clone root
# or the TMPDIR, or when the run leaves any file under its TMPDIR, the header files among
# them.
RENEW_CASE="$WORK/github-header-renewal"
RENEW_PREFIX=ghs_IOCFAKE118
mkdir -p "$RENEW_CASE/bin" "$RENEW_CASE/tmp" "$RENEW_CASE/clones" "$RENEW_CASE/outputs"
cat >"$RENEW_CASE/bin/git" <<'STUB'
#!/bin/sh
case " $* " in
*" credential fill "*)
    cat >/dev/null
    calls=$(($(cat CALLS 2>/dev/null || printf 0) + 1))
    printf '%s\n' "$calls" >CALLS
    printf 'protocol=https\nhost=github.com\nusername=x-access-token\npassword=ghs_IOCFAKE118_%s\n' "$(printf "%${calls}s" '' | tr ' ' x)"
    exit 0
    ;;
esac
exec REAL_GIT "$@"
STUB
sed -i -e "s|REAL_GIT|'$(command -v git)'|" -e "s|CALLS|'$RENEW_CASE/calls'|g" "$RENEW_CASE/bin/git"
chmod +x "$RENEW_CASE/bin/git"
dir="$(fresh github-header-renewal-fixture)"
claims_copy="$dir/repo/docs/research/internet-of-cognition/claims.jsonl"
for row in first second; do
    jq -cn --arg id "f-header-$row" --arg claim "The GitHub header file of cybermonklabs/legion holds one header line when the $row row reads it." \
        '{id: $id, requirement: "r7", source: "the case", kind: "behaviour", claim: $claim, mark: "verified", evidence: {surface: "cli"}, command: "wc -c \"$IOC_GITHUB_AUTH_LEGION\"", expect: {exit: 0}, output: "", note: "planted by case 118"}' >>"$claims_copy"
done
jq -cn --arg to "$RENEW_CASE/outputs/replay" '{id: "f-copy-outputs", requirement: "r7", source: "the case", kind: "behaviour", claim: "The recorded files of the rows before it are copied.", mark: "verified", evidence: {surface: "cli"}, command: ("cp -r \"$TMPDIR/..\" " + $to), expect: {exit: 0}, output: "", note: "planted by case 118"}' >>"$claims_copy"
out="$(PATH="$RENEW_CASE/bin:$PATH" TMPDIR="$RENEW_CASE/tmp" IOC_CLONES="$RENEW_CASE/clones" IOC_GITHUB_HEADER_AGE=0 fixture_run "$dir" --replay)"
renew_case="a replay writes the GitHub header files again before a row once they reach their age, and prints the token in no line and no recorded output, and leaves no header file behind"
base_bytes="$(printf 'Authorization: Bearer %s_\n' "$RENEW_PREFIX" | wc -c)"
if case_read "$renew_case" "$out"; then
    leaks="$(grep -rlF "$RENEW_PREFIX" "$dir" "$RENEW_CASE/outputs" "$RENEW_CASE/clones" "$RENEW_CASE/tmp" 2>/dev/null)"
    first="$(awk '{ print $1; exit }' "$RENEW_CASE/outputs/replay/f-header-first.out" 2>/dev/null)"
    second="$(awk '{ print $1; exit }' "$RENEW_CASE/outputs/replay/f-header-second.out" 2>/dev/null)"
    left="$(find "$RENEW_CASE/tmp" -mindepth 1 2>/dev/null | head -3)"
    if [ -n "$leaks" ]; then
        case_failed "$renew_case" "the token's prefix stands in $(printf '%s' "$leaks" | head -3 | tr '\n' ' ')"
    elif ! [[ "$first" =~ ^[0-9]+$ && "$second" =~ ^[0-9]+$ ]]; then
        case_failed "$renew_case" "the sizes the two rows printed were not copied, so none was read: $RUN_LINE"
    elif [ "$first" -le "$base_bytes" ]; then
        case_failed "$renew_case" "the header file the first row read held no token of the case's: $first bytes, where more than $base_bytes were asked"
    elif [ "$second" -le "$first" ]; then
        case_failed "$renew_case" "the second row read the file the first row read, $first bytes and then $second, so the file was not written again between them"
    elif [ -n "$left" ]; then
        case_failed "$renew_case" "the run left files under its TMPDIR: $(printf '%s' "$left" | tr '\n' ' ')"
    else
        case_passed "$renew_case"
    fi
fi

# 119. A failed read of GitHub's REST API names what GitHub answered, and a refusal for
# GitHub's rate limit is no verdict on the deliverable (the architect's ruling on the replay
# at 882b668c). There the five rows that sent a dead token each failed with "'curl -sS
# --fail-with-body -H @<file> https://api.github.com/<path>' exited 22" and nothing more,
# since each hands GitHub's body to jq and the row's output holds only curl's own line, so
# that GitHub had answered 401 was an inference. When a row's failed read is a curl of
# GitHub's REST API, the gate now reads that curl's URL once more itself, with the header
# file the curl sent (source_answer): its FAIL of replay-command names GitHub's status and
# the first line of its message, and a 403 or 429 for GitHub's rate limit ends the mode,
# cannot run, of the kind source, naming the limit. The case plants into each of two
# fixtures one row of the case's own that runs tc-input-1's command, a curl of GitHub's
# REST API piped into jq, and puts first on PATH a git that answers git credential fill
# with a token of the case's own, as case 117's does, and a curl of the case's own, which
# answers a read of api.github.com as GitHub does, with the body and the headers of the
# answer its directory holds: to the row, the body on stdout, curl's line on stderr and
# exit 22, and to a read with -o, the body and the headers into the files it names and the
# status, recording what that read sent. It runs the real curl for any other address. Its
# first answer is 401 Bad credentials, an answer about the reader's credential and not about
# the deliverable: the run must end exit 2, cannot run, with no FAIL line, its last line
# naming 401 and the message, after one read of the gate's own of the row's URL with the
# header file IOC_GITHUB_AUTH_LEGION names. This form changed by the architect's order of
# 2026-11-19T15:35Z (round 39), that an expired token is the reader's and must never read
# as a wrong deliverable; until then the run had to fail replay-command, naming 401 and the
# message. Its second is a 403 whose message names the rate limit and whose
# x-ratelimit-remaining is 0: the run must end exit 2 with no FAIL line, its last line
# naming the limit. In neither may the token's prefix stand in the run's log.
ANSWER_CASE="$WORK/github-answer"
ANSWER_PREFIX=ghs_IOCFAKETOKEN119
mkdir -p "$ANSWER_CASE/bin"
cat >"$ANSWER_CASE/bin/git" <<'STUB'
#!/bin/sh
case " $* " in
*" credential fill "*)
    cat >/dev/null
    printf 'protocol=https\nhost=github.com\nusername=x-access-token\npassword=ghs_IOCFAKETOKEN119c4s3n0tAr34lt0k3n\n'
    exit 0
    ;;
esac
exec REAL_GIT "$@"
STUB
sed -i "s|REAL_GIT|'$(command -v git)'|" "$ANSWER_CASE/bin/git"
chmod +x "$ANSWER_CASE/bin/git"
for answer in 401 403; do
    mkdir -p "$ANSWER_CASE/$answer/bin"
    cat >"$ANSWER_CASE/$answer/bin/curl" <<'STUB'
#!/bin/sh
case " $* " in
*" https://api.github.com/"*) ;;
*) exec REAL_CURL "$@" ;;
esac
body='' dump='' format='' previous=''
for word in "$@"; do
    case "$previous" in
    -o) body=$word ;;
    -D) dump=$word ;;
    -w) format=$word ;;
    esac
    previous=$word
done
status=$(cat ANSWER/status)
if [ -n "$body" ]; then
    printf '%s\n' "$*" >>ANSWER/reads
    cat ANSWER/body >"$body"
    [ -z "$dump" ] || cat ANSWER/headers >"$dump"
    [ -z "$format" ] || printf '%s' "$status"
    exit 0
fi
cat ANSWER/body
printf 'curl: (22) The requested URL returned error: %s\n' "$status" >&2
exit 22
STUB
    sed -i -e "s|REAL_CURL|'$(command -v curl)'|" -e "s|ANSWER|'$ANSWER_CASE/$answer'|g" "$ANSWER_CASE/$answer/bin/curl"
    chmod +x "$ANSWER_CASE/$answer/bin/curl"
    printf '%s\n' "$answer" >"$ANSWER_CASE/$answer/status"
done
printf '{\n  "message": "Bad credentials",\n  "documentation_url": "https://docs.github.com/rest",\n  "status": "401"\n}\n' >"$ANSWER_CASE/401/body"
printf 'HTTP/2 401\r\ncontent-type: application/json; charset=utf-8\r\nx-ratelimit-limit: 60\r\nx-ratelimit-remaining: 59\r\n\r\n' >"$ANSWER_CASE/401/headers"
printf '{\n  "message": "API rate limit exceeded for installation ID 119.",\n  "documentation_url": "https://docs.github.com/rest/using-the-rest-api/rate-limits-for-the-rest-api",\n  "status": "403"\n}\n' >"$ANSWER_CASE/403/body"
printf 'HTTP/2 403\r\ncontent-type: application/json; charset=utf-8\r\nx-ratelimit-limit: 5000\r\nx-ratelimit-remaining: 0\r\nx-ratelimit-reset: 1794700800\r\nx-ratelimit-resource: core\r\n\r\n' >"$ANSWER_CASE/403/headers"
jq -c 'select(.id == "tc-input-1") | {id: "f-github-read", requirement: "r7", source: "the case", kind: "behaviour", claim: "The input driven through the library is review 5854791039 of pull request cybermonklabs/legion#3522.", mark: "verified", evidence: {surface: "cli"}, command, expect, output: "", note: "planted by case 119"}' "$HERE/claims.jsonl" >"$ANSWER_CASE/row"
[ -s "$ANSWER_CASE/row" ] && grep -qF 'https://api.github.com/' "$ANSWER_CASE/row" || {
    printf 'FAIL tc-input-1 is no row of claims.jsonl that curls GitHub'"'"'s REST API, so case 119 has no command to plant\n'
    exit 1
}
dir="$(fresh github-answer-401)"
cat "$ANSWER_CASE/row" >>"$dir/repo/docs/research/internet-of-cognition/claims.jsonl"
out="$(PATH="$ANSWER_CASE/401/bin:$ANSWER_CASE/bin:$PATH" fixture_run "$dir" --replay)"
answer_case="a row whose curl of GitHub's REST API is answered 401 cannot run, exit 2, naming the status and GitHub's message, read once more with the row's header file, and prints no FAIL"
reads="$(cat "$ANSWER_CASE/401/reads" 2>/dev/null)"
if grep -q '^FAIL' "$out/text"; then
    case_failed "$answer_case" "$(grep '^FAIL' "$out/text" | head -2 | tr '\n' ' ')"
elif grep -qF "$ANSWER_PREFIX" "$out/text"; then
    case_failed "$answer_case" "the token's prefix stands in the run's log"
elif [ "$(printf '%s\n' "$reads" | grep -c .)" != 1 ] ||
    ! printf '%s\n' "$reads" | grep -qE -- '-H @[^ ]*/IOC_GITHUB_AUTH_LEGION\.header https://api\.github\.com/repos/cybermonklabs/legion/pulls/3522/reviews$'; then
    case_failed "$answer_case" "the gate did not read the row's URL once with the row's header file; it read: $(printf '%s' "$reads" | head -3 | tr '\n' ' ')"
else
    ending_result "$answer_case" 2 \
        "^check\\.sh cannot run --replay now: GitHub refused the credential of f-github-read's read of its REST API, so the row's failure is no verdict on the deliverable: .*GitHub answered 401: Bad credentials\$" "$out"
fi
dir="$(fresh github-answer-403)"
cat "$ANSWER_CASE/row" >>"$dir/repo/docs/research/internet-of-cognition/claims.jsonl"
out="$(PATH="$ANSWER_CASE/403/bin:$ANSWER_CASE/bin:$PATH" fixture_run "$dir" --replay)"
answer_case="a row whose curl of GitHub's REST API meets GitHub's rate limit cannot run, exit 2, naming the limit, and prints no FAIL"
if grep -q '^FAIL' "$out/text"; then
    case_failed "$answer_case" "$(grep '^FAIL' "$out/text" | head -2 | tr '\n' ' ')"
elif grep -qF "$ANSWER_PREFIX" "$out/text"; then
    case_failed "$answer_case" "the token's prefix stands in the run's log"
else
    ending_result "$answer_case" 2 \
        "^check\\.sh cannot run --replay now: GitHub's rate limit refused f-github-read's read of its REST API, so the row's failure is no verdict on the deliverable: GitHub answered 403: API rate limit exceeded for installation ID 119\\.; its core rate limit has 0 of its 5000 requests left until [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z\$" "$out"
fi

# 173. The deployment repository is an input of --replay, never a name in this tree (the
# architect's ruling of round 46 on AGENTS.md's rule for this public repository: name
# neither the repository Legion is deployed from nor the company that runs it, and make a
# value a live script needs a required input). At c7ba7ee3 check.sh, env.sh, sources.json
# and the rows wrote that repository's owner and name; now IOC_DEPLOYMENT_REPO holds it as
# <owner>/<name>, a variable of --replay's prerequisites whose form the prerequisite step
# reads, a / between two words of letters, digits, ".", "_" and "-" (REPOSITORY_FORM). The
# case runs --replay over the fixture twice, with the variable unset and with it holding
# not-a-repo (FIXTURE_DEPLOYMENT_REPO, which fixture_run passes as IOC_DEPLOYMENT_REPO, set
# empty and then to that word); each must end exit 2, cannot run, every assertion of the
# kind prerequisite and none failed, its last line naming IOC_DEPLOYMENT_REPO, what is
# wrong with it and what provides it. At c7ba7ee3 each passed every assertion.
for form in unset malformed; do
    case "$form" in
    unset) value='' missing='the variable IOC_DEPLOYMENT_REPO is not set' ;;
    malformed) value='not-a-repo' missing="the variable IOC_DEPLOYMENT_REPO holds 'not-a-repo', which is no GitHub repository written <owner>/<name>" ;;
    esac
    dir="$(fresh "deployment-repo-$form")"
    out="$(FIXTURE_DEPLOYMENT_REPO="$value" fixture_run "$dir" --replay)"
    deployment_case="--replay with IOC_DEPLOYMENT_REPO $form cannot run, exit 2, of the kind prerequisite, naming the variable and what provides it"
    ending_read "$out"
    if [ "$RUN_CRASH" != 1 ] && [ "$RUN_STATUS" = 2 ] && [ -z "$RUN_FAILED" ] &&
        printf '%s\n' "$RUN_LINE" | grep -qxF -- "check.sh cannot run --replay: $missing; provided by: export IOC_DEPLOYMENT_REPO=<owner>/<name>, the repository the deployment applies from" &&
        [ "$(printf '%s' "$RUN_UNRUN" | cut -f2 | sort -u)" = prerequisite ]; then
        case_passed "$deployment_case"
    else
        case_failed "$deployment_case" "exit $RUN_STATUS, last line: $RUN_LINE; could not run, by kind: $(printf '%s' "$RUN_UNRUN" | cut -f2 | sort | uniq -c | tr -s ' \n' ' ')"
    fi
done

# 180. The deployment repository is read as GitHub names it, whatever case its input is
# written in (the architect's fourth finding of round 47). GitHub reads an owner and a name
# without case, so at 32a62b2d a value written with capitals passed the prerequisite step,
# git ls-remote and env.sh's clone, and five rows that compare it with what GitHub and the
# repository write failed replay-command on evidence that holds. --replay now reads GitHub's
# own full_name for the value before the budget, env.sh or any row, and exports
# IOC_DEPLOYMENT_REPO as that name (deployment_repository_read); a 404 ends it cannot run,
# of the kind prerequisite, naming the variable and never the value. The case runs --replay
# over this directory twice, with curl and git of its own first on PATH, as case 115 does:
# with IOC_DEPLOYMENT_REPO the placeholder FIXTURE_DEPLOYMENT_REPO written in capitals, a
# curl that answers the read of that repository, in any case, with the placeholder as
# GitHub writes it, and a git that refuses every ls-remote: of the placeholder's address as
# GitHub writes it with git's own two lines, and of any other with a line of its own, so the
# run must end exit 2 quoting git's own lines, with $IOC_DEPLOYMENT_REPO in the address,
# which only a gate that read the repository by GitHub's name reaches, and no line of its
# text may hold the value in any case; and with a curl that answers 404, so the run must
# end exit 2, of the kind prerequisite, naming the variable, and no line of its text may
# hold the value. At 32a62b2d the first quoted the stub's own line, naming the capitals, and
# the second read no repository's name.
deployment="$WORK/deployment-name"
mkdir -p "$deployment/found" "$deployment/missing"
cat >"$deployment/found/curl" <<'STUB'
#!/bin/sh
case " $* " in
*" --config - "*)
    if grep -qi 'url = "https://api\.github\.com/repos/THE_DEPLOYMENT_REPO"'; then
        printf '{"full_name": "THE_DEPLOYMENT_REPO"}\n200'
        exit 0
    fi
    ;;
esac
printf 'curl: (7) the stub curl of case 180 answers no %s\n' "$*" >&2
exit 7
STUB
cat >"$deployment/found/git" <<'STUB'
#!/bin/sh
case " $* " in
*" ls-remote "*)
    for a in "$@"; do
        case "$a" in
        https://github.com/THE_DEPLOYMENT_REPO.git) printf "remote: Repository not found.\nfatal: repository '%s/' not found\n" "$a" >&2 ;;
        https://*) printf 'fatal: the stub git of case 180 was given the address %s, not as GitHub writes it\n' "$a" >&2 ;;
        esac
    done
    exit 128
    ;;
esac
exec REAL_GIT "$@"
STUB
cat >"$deployment/missing/curl" <<'STUB'
#!/bin/sh
case " $* " in
*" --config - "*)
    printf '{"message": "Not Found", "status": "404"}\n404'
    printf 'curl: (22) The requested URL returned error: 404\n' >&2
    exit 22
    ;;
esac
printf 'curl: (7) the stub curl of case 180 answers no %s\n' "$*" >&2
exit 7
STUB
sed -i -e "s|THE_DEPLOYMENT_REPO|$FIXTURE_DEPLOYMENT_REPO|g" "$deployment/found/curl"
sed -i -e "s|REAL_GIT|'$(command -v git)'|" -e "s|THE_DEPLOYMENT_REPO|$FIXTURE_DEPLOYMENT_REPO|g" "$deployment/found/git"
cp "$deployment/found/git" "$deployment/missing/git"
chmod +x "$deployment/found/curl" "$deployment/found/git" "$deployment/missing/curl" "$deployment/missing/git"
capitals="${FIXTURE_DEPLOYMENT_REPO^^}"
[ "$capitals" != "$FIXTURE_DEPLOYMENT_REPO" ] && [[ "$capitals" =~ $REPOSITORY_FORM ]] || {
    printf 'FAIL the placeholder could not be written in capitals\n'
    exit 1
}
out="$(PATH="$deployment/found:$PATH" IOC_DEPLOYMENT_REPO="$capitals" stubbed_replay "$HERE/check.sh")"
capitals_case="--replay whose IOC_DEPLOYMENT_REPO is written in capitals reads the repository by the name GitHub gives it, and git ls-remote reads that name"
if grep -q '^FAIL' "$out/text"; then
    case_failed "$capitals_case" "$(grep '^FAIL' "$out/text" | head -2 | tr '\n' ' ')"
elif grep -qiF -- "$FIXTURE_DEPLOYMENT_REPO" "$out/text"; then
    case_failed "$capitals_case" "its text names the value: $(grep -ciF -- "$FIXTURE_DEPLOYMENT_REPO" "$out/text") lines"
else
    ending_result "$capitals_case" 2 \
        "^check\\.sh cannot run --replay: GitHub's answer to git ls-remote of the deployment repository IOC_DEPLOYMENT_REPO names, .* not found\\. fatal: repository 'https://github\\.com/\\\$IOC_DEPLOYMENT_REPO\\.git/' not found" "$out" \
        '^check\.sh cannot run --replay: GitHub'
fi
out="$(PATH="$deployment/missing:$PATH" IOC_DEPLOYMENT_REPO="$FIXTURE_DEPLOYMENT_REPO" stubbed_replay "$HERE/check.sh")"
missing_case="--replay whose IOC_DEPLOYMENT_REPO names a repository GitHub answers 404 for cannot run, of the kind prerequisite, naming the variable and not the value"
if grep -qiF -- "$FIXTURE_DEPLOYMENT_REPO" "$out/text"; then
    case_failed "$missing_case" "its text names the value: $(grep -ciF -- "$FIXTURE_DEPLOYMENT_REPO" "$out/text") lines"
else
    ending_read "$out"
    if [ "$RUN_CRASH" != 1 ] && [ "$RUN_STATUS" = 2 ] && [ -z "$RUN_FAILED" ] &&
        printf '%s\n' "$RUN_LINE" | grep -qxF -- "check.sh cannot run --replay: GitHub answered 404 to the read of the repository the variable IOC_DEPLOYMENT_REPO names, so it holds no such repository, or the token this machine's git credential helper gives for it cannot read it; provided by: export IOC_DEPLOYMENT_REPO=<owner>/<name>, the repository the deployment applies from" &&
        [ "$(printf '%s' "$RUN_UNRUN" | cut -f2 | sort -u)" = prerequisite ]; then
        case_passed "$missing_case"
    else
        case_failed "$missing_case" "exit $RUN_STATUS, last line: $RUN_LINE; could not run, by kind: $(printf '%s' "$RUN_UNRUN" | cut -f2 | sort | uniq -c | tr -s ' \n' ' ')"
    fi
fi

# 181. An outage of the read of the deployment repository's name is a source that did not
# answer, never a verdict, and its line names the input and not the value (the architect's
# condition of round 47 on deployment_repository_read). The read goes through live_read, so
# an answer that is neither the repository nor a 404 ends --replay cannot run, of the kind
# source, as every read of a live source the gate makes itself does, and the line, written
# by cannot_run, names IOC_DEPLOYMENT_REPO and quotes curl's own line. The case runs --replay
# over this directory twice, as case 180 does, with IOC_DEPLOYMENT_REPO the placeholder
# FIXTURE_DEPLOYMENT_REPO and a curl of its own first on PATH that answers that read with a
# 503, then with no answer at all, exit 7, beside a git that refuses every ls-remote, so a
# gate that went on past the read would end naming git instead; each run must end exit 2,
# every assertion it leaves of the kind source, its last line naming IOC_DEPLOYMENT_REPO and
# curl's line, and no line of its text may hold the value in any case. ba71a485 already
# ends each run so; the case keeps that proven.
outage="$WORK/deployment-outage"
mkdir -p "$outage/503" "$outage/none"
cat >"$outage/503/curl" <<'STUB'
#!/bin/sh
case " $* " in
*" --config - "*)
    printf '{"message": "Service Unavailable"}\n503'
    printf 'curl: (22) The requested URL returned error: 503\n' >&2
    exit 22
    ;;
esac
printf 'curl: (7) the stub curl of case 181 answers no read but the one of the repository\n' >&2
exit 7
STUB
cat >"$outage/none/curl" <<'STUB'
#!/bin/sh
printf "curl: (7) Failed to connect to api.github.com port 443 after 0 ms: Couldn't connect to server\n" >&2
exit 7
STUB
cat >"$outage/503/git" <<'STUB'
#!/bin/sh
case " $* " in
*" ls-remote "*)
    printf 'fatal: the stub git of case 181 refuses every ls-remote\n' >&2
    exit 128
    ;;
esac
exec REAL_GIT "$@"
STUB
sed -i -e "s|REAL_GIT|'$(command -v git)'|" "$outage/503/git"
cp "$outage/503/git" "$outage/none/git"
chmod +x "$outage/503/curl" "$outage/none/curl" "$outage/503/git" "$outage/none/git"
for form in 503 none; do
    case "$form" in
    503) said='curl: \(22\) The requested URL returned error: 503' what='a 503' ;;
    none) said="curl: \\(7\\) Failed to connect to api\\.github\\.com port 443 after 0 ms: Couldn't connect to server" what='no answer' ;;
    esac
    out="$(PATH="$outage/$form:$PATH" IOC_DEPLOYMENT_REPO="$FIXTURE_DEPLOYMENT_REPO" stubbed_replay "$HERE/check.sh")"
    outage_case="--replay whose read of the deployment repository's name gets $what cannot run, of the kind source, naming IOC_DEPLOYMENT_REPO and not the value"
    if grep -qiF -- "$FIXTURE_DEPLOYMENT_REPO" "$out/text"; then
        case_failed "$outage_case" "its text names the value: $(grep -ciF -- "$FIXTURE_DEPLOYMENT_REPO" "$out/text") lines"
        continue
    fi
    ending_read "$out"
    if [ "$RUN_CRASH" != 1 ] && [ "$RUN_STATUS" = 2 ] && [ -z "$RUN_FAILED" ] &&
        printf '%s\n' "$RUN_LINE" | grep -qE -- "^check\\.sh cannot run --replay: GitHub, the read of the repository IOC_DEPLOYMENT_REPO names, did not answer: $said ?\$" &&
        [ "$(printf '%s' "$RUN_UNRUN" | cut -f2 | sort -u)" = source ]; then
        case_passed "$outage_case"
    else
        case_failed "$outage_case" "exit $RUN_STATUS, last line: $RUN_LINE; could not run, by kind: $(printf '%s' "$RUN_UNRUN" | cut -f2 | sort | uniq -c | tr -s ' \n' ' ')"
    fi
done

# 184. No PASS or FAIL line names the deployment repository (the architect's second note of
# round 48). A row's command, the URL its curl read among it, reached fail() as it stood: a
# deployment REST row, a curl of https://api.github.com/repos/$IOC_DEPLOYMENT_REPO/..., whose
# read GitHub answered 404 failed replay-command quoting that curl with the value in its URL,
# though every stop of a run wrote $IOC_DEPLOYMENT_REPO in its place (deployment_hidden).
# Each PASS and FAIL line is now printed by deployment_hidden too. The case plants into the
# fixture a row that reads a pull request of the deployment repository through that URL,
# with a curl of its own first on PATH that answers every read of api.github.com 404 Not
# Found as GitHub does: to the row, the body on stdout, curl's line on stderr and exit 22,
# and to the gate's read again with -o, the body and the headers into the files it names
# and the status. It runs --replay, whose IOC_DEPLOYMENT_REPO fixture_run sets to the
# placeholder FIXTURE_DEPLOYMENT_REPO: no line of the run's text may hold the placeholder,
# in any case, and the run must fail replay-command, naming the row, its curl with
# $IOC_DEPLOYMENT_REPO in the URL, its exit 22 and GitHub's 404. At cf2e23db the FAIL line
# held the placeholder.
deployment_404="$WORK/deployment-404"
mkdir -p "$deployment_404/bin"
cat >"$deployment_404/bin/curl" <<'STUB'
#!/bin/sh
case " $* " in
*" https://api.github.com/"*) ;;
*) exec REAL_CURL "$@" ;;
esac
body='' dump='' format='' previous=''
for word in "$@"; do
    case "$previous" in
    -o) body=$word ;;
    -D) dump=$word ;;
    -w) format=$word ;;
    esac
    previous=$word
done
answer='{"message": "Not Found", "documentation_url": "https://docs.github.com/rest/pulls/pulls#get-a-pull-request", "status": "404"}'
if [ -n "$body" ]; then
    printf '%s\n' "$answer" >"$body"
    [ -z "$dump" ] || printf 'HTTP/2 404\r\ncontent-type: application/json; charset=utf-8\r\n\r\n' >"$dump"
    [ -z "$format" ] || printf '404'
    exit 0
fi
printf '%s\n' "$answer"
printf 'curl: (22) The requested URL returned error: 404\n' >&2
exit 22
STUB
sed -i "s|REAL_CURL|'$(command -v curl)'|" "$deployment_404/bin/curl"
chmod +x "$deployment_404/bin/curl"
dir="$(fresh deployment-read-404)"
claims_copy="$dir/repo/docs/research/internet-of-cognition/claims.jsonl"
jq -cn '{id: "f-deployment-read", requirement: "r7", source: "the case", kind: "behaviour", claim: "The deployment repository holds pull request 1.", mark: "verified", evidence: {surface: "cli"}, command: "curl -sS --fail-with-body https://api.github.com/repos/$IOC_DEPLOYMENT_REPO/pulls/1 | jq -r .title", expect: {equals: "the first pull request"}, output: "the first pull request", note: "planted by case 184"}' \
    >>"$claims_copy"
grep -F '"id":"f-deployment-read"' "$claims_copy" | grep -qF 'https://api.github.com/repos/$IOC_DEPLOYMENT_REPO/pulls/1' || {
    printf 'FAIL the row that reads the deployment repository could not be planted in the fixture\n'
    exit 1
}
out="$(PATH="$deployment_404/bin:$PATH" fixture_run "$dir" --replay)"
hidden_case="a deployment REST row whose read GitHub answers 404 fails replay-command, naming the row, its curl with \$IOC_DEPLOYMENT_REPO in the URL and the 404, and no line of the run names the value"
if grep -qiF -- "$FIXTURE_DEPLOYMENT_REPO" "$out/text"; then
    case_failed "$hidden_case" "its text names the value: $(grep -ciF -- "$FIXTURE_DEPLOYMENT_REPO" "$out/text") lines"
else
    case_result "$hidden_case" \
        'replay-command: f-deployment-read ran its command and a read inside it failed: .curl -sS --fail-with-body https://api\.github\.com/repos/\$IOC_DEPLOYMENT_REPO/pulls/1 ?. exited 22, and GitHub answered 404: Not Found' "$out"
fi

dir="$(fresh accord-omp-missing)"
FIXTURE_OMP_STUB='' missing_tool replay omp 'the omp coding agent, with its print mode, on PATH'
out="$(FIXTURE_OMP_MODELS="$dir/no-such-models.yml" fixture_run "$dir" --replay)"
missing_result "--replay whose IOC_OMP_MODELS names no readable file cannot run, naming the variable" replay 'the variable IOC_OMP_MODELS names no readable file' 'export IOC_OMP_MODELS=<the path of an omp models\.yml that reaches a model>' "$out"
if grep -qF -- 'no-such-models' "$out/text"; then
    case_failed "--replay whose IOC_OMP_MODELS names no readable file prints no line that names its path" "$(grep -F -- 'no-such-models' "$out/text" | head -1 | cut -c1-300)"
else
    case_passed "--replay whose IOC_OMP_MODELS names no readable file prints no line that names its path"
fi

CASES_SUMMARY=1
run_ending cases
exit "$?"
