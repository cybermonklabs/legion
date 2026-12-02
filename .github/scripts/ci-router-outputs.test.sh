#!/usr/bin/env bash
# Tests for the label terms of `.github/workflows/ci.yaml#changes` outputs, through ci_router_outputs.py, which
# evaluates this repository's own ci.yaml as GitHub would: on a pull request the slow suites'
# outputs are false whatever their paths say, `full-ci` turns every one of them on, a
# `lane:<output>` label turns on that one output and no other, still only where its paths
# matched, and a label that names no such output turns on nothing
# (.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request). On an
# approval's pull_request_review run, the event .github/workflows/large-pr-lanes.yaml calls
# ci.yaml under, every output reads as a merge group's with the same paths verdicts, whatever the
# labels (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
#
# The held-back set is read, not listed here, and read apart from the label terms it tests: the
# outputs a merge group turns on and an unlabelled pull request holds false, every paths filter
# saying yes in both. A read that finds none fails, since every case below would then pass over
# nothing. Two copies of ci.yaml, each with one label literal broken, show that a broken term
# fails its case rather than leaving the set.
#
# It fixes the terms of three outputs, each with the job it gates (dispatch://INFRA-5794/spec#b-r8):
# daemon_live and agent_harness held, lifted on a pull request by full-ci or lane:<own name> alone,
# and named as that label names them, with an underscore; kind on no pull request whatever the
# labels, and on a merge group or a dispatch its filter selects, or on every-job. The changes job
# has daemon_live and agent_harness, with the daemon-live and agent-harness jobs, and kind, with
# the kind job. A copy of ci.yaml with kind written so passes; a kind written as a held output, an
# agent_harness lifted by lane:agent-harness, a daemon_live or an agent_harness lifted by the
# other's label or on every merge group, and an agent_harness written agent-harness, with a dash,
# each fail, naming the output; and this ci.yaml is held to the same terms for each of the three
# it has, daemon_live's and agent_harness's rows each a check of its own. This ci.yaml's kind
# carries the dispatch input's term beside them (dispatch://INFRA-5795/spec#b-r2): a dispatch of a
# branch given kind=true runs it whatever its filter says, one not given it runs it by its filter,
# and no other event reads the input; a copy whose kind is true on every merge group fails the case
# of a group its filter does not select, and one without the input's term leaves a dispatch that
# asks for kind off.
#
# It holds a dispatched run's selection and the workflow's cancel key the same way, through the
# changes job's own steps and the workflow's own `concurrency:`
# (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job):
# a dispatch of main selects every job whatever the filters say, a dispatch of a branch selects
# what a merge group with the same verdicts selects and diffs its own commit with main, the filter
# generation measures a branch's dispatch against its merge base with main as it measures a merge
# group against its base, and is handed that base only because the base step runs before it (the
# runner evaluates a step's env when the step starts), a dispatch that names a migration-base is
# measured from that commit by the filter step and the generation alike, `every-job` selects every
# job on a branch, and a newer dispatch of a branch cancels that branch's older one while a
# dispatch of main is never cancelled. A dispatch that names two-builds-previous selects the
# two-build job and its Go step alone, at a tag or a branch, and is refused on main, beside
# every-job and beside kind (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
# A scheduled run selects every job whatever the filters say, and is a group of its own, keyed on
# its run id, never cancelled
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
# Copies of ci.yaml with one of those terms broken, or the two steps swapped, show that each case
# fails without it.
#
# The filter names the outputs read verdicts of are the changes job's filters, which no file of the
# repository holds: the job computes them when it runs. The script reads them from the file
# CI_FILTERS_FILE names - the test job hands it the file this run's changes job computed - and,
# with none given, from this tree's, computed here with `check-ci-filters.sh generate`.
#
# It also holds the test job's step gates, which read one output, the paths filter's own list of
# the filters that matched: a step whose filter matched runs, one whose filter did not is skipped,
# even where another filter's name holds its own, a dispatch of a branch runs the steps its own
# diff's filters matched, and every one runs on a run that selects every job, when the filters
# fell open and when changes did not succeed. Copies with one read misspelt, unquoted, never `all`
# or `all` on every dispatch show each case fails on what it guards. Every copy is made by
# copy_with, which stops the harness, naming the text, when the text it is to change is not in the
# file exactly once.
#
# Run from anywhere: .github/scripts/ci-router-outputs.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

filters=${CI_FILTERS_FILE:-}
if [ -z "$filters" ]; then
  filters=$work/computed-filters.yaml
  if ! "$script_dir/check-ci-filters.sh" generate "$filters" > "$work/generate.log" 2>&1; then
    tail -20 "$work/generate.log" >&2
    echo "ci-router-outputs.test.sh: no CI_FILTERS_FILE is given, and \`check-ci-filters.sh generate\` could not compute the changes job's filters" >&2
    exit 1
  fi
fi

# outputs_of <workflow> <argument>...: every output as `name=value`, sorted, for one event and set
# of labels, the filter names read from the computed filters; outputs <argument>... reads this
# repository's own ci.yaml.
outputs_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" "$@" | sort
}
outputs() { outputs_of "$repo/.github/workflows/ci.yaml" "$@"; }
# value <outputs text> <name>: one output's value.
value() { sed -n "s/^$2=//p" <<<"$1"; }
# others_equal <outputs> <baseline> <name>...: true when every output but those named reads as
# in the baseline.
others_equal() {
  local got=$1 base=$2
  shift 2
  local pattern
  pattern=$(printf '^%s=|' "$@")
  pattern=${pattern%|}
  [ "$(grep -Ev "$pattern" <<<"$got")" = "$(grep -Ev "$pattern" <<<"$base")" ] && echo true || echo false
}
# held_of <workflow>: the outputs a pull request holds back without a label, one per line, found
# by the label read in each expression's text (ci_router_outputs.py --held-back), so no broken
# term of an output can take it out of the set the cases below test.
held_of() { "$script_dir/ci_router_outputs.py" "$1" --held-back; }
# not_value <workflow> <want> <argument>...: each output of held_of that does not read <want>
# for that event and those labels.
not_value() {
  local workflow=$1 want=$2 name got
  shift 2
  got=$(outputs_of "$workflow" "$@")
  while read -r name; do
    [ "$(value "$got" "$name")" = "$want" ] || echo "$name"
  done < <(held_of "$workflow")
}
# off_under <workflow> <label>...: each output of held_of that those labels leave off on a pull
# request.
off_under() {
  local workflow=$1 label
  local args=()
  shift
  for label in "$@"; do args+=(--label "$label"); done
  not_value "$workflow" true --event pull_request "${args[@]}"
}

baseline=$(outputs --event pull_request)
mapfile -t held < <(held_of "$repo/.github/workflows/ci.yaml")

echo "case: exactly the eighteen slow suites' outputs are held back"
# A count and the names, so an output whose label term is deleted outright fails here by name
# rather than leaving the set. A nineteenth gated suite adds its name to this list.
gated='agent_harness daemon_go_tests daemon_live dispatch_browser dispatch_memory dispatch_multiprocess dispatch_two_builds envoy_go envoy_go_checks envoy_go_claim_model envoy_go_race envoy_go_race_api envoy_go_race_docs envoy_infra_go envoy_smoke pi_legion step_models_chain test'
gated=$(tr ' ' '\n' <<<"$gated" | sort | tr '\n' ' ')
check "the reader finds ${#held[@]}: ${held[*]}" "$(is "${#held[@]}" "$(wc -w <<<"$gated" | tr -d ' ')")"
check "and they are the gated ones" "$(is "$(printf '%s\n' "${held[@]}" | sort | tr '\n' ' ')" "$gated")"

echo "case: each of them is on for a merge group and for a push, where no label is read"
check "a merge group leaves none off" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" true --event merge_group | tr '\n' ' ')" "")"
check "a push leaves none off" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" true --event push | tr '\n' ' ')" "")"

echo "case: each of them is held off on an unlabelled pull request"
check "none is on" "$(is "$(not_value "$repo/.github/workflows/ci.yaml" false --event pull_request | tr '\n' ' ')" "")"

echo "case: full-ci turns each of them on"
check "no one stays off under full-ci" \
  "$(is "$(off_under "$repo/.github/workflows/ci.yaml" full-ci | tr '\n' ' ')" "")"

echo "case: a lane label turns on its own output and no other"
for name in "${held[@]}"; do
  got=$(outputs --event pull_request --label "lane:$name")
  check "lane:$name turns $name on" "$(is "$(value "$got" "$name")" true)"
  allowed=("$name")
  [ "$name" != dispatch_browser ] || allowed+=(dispatch_browser_pr)
  check "lane:$name leaves every unrelated output as an unlabelled pull request has it" \
    "$(others_equal "$got" "$baseline" "${allowed[@]}")"
done

echo "case: two lane labels turn on their two outputs"
got=$(outputs --event pull_request --label "lane:${held[0]}" --label "lane:${held[-1]}")
check "${held[0]} is true" "$(is "$(value "$got" "${held[0]}")" true)"
check "${held[-1]} is true" "$(is "$(value "$got" "${held[-1]}")" true)"
check "and nothing else moves" "$(others_equal "$got" "$baseline" "${held[0]}" "${held[-1]}")"

echo "case: a lane label still needs its paths, as full-ci does"
got=$(outputs --event pull_request --label "lane:${held[0]}" --verdict "${held[0]}=false")
check "${held[0]} stays false when its filter says no" "$(is "$(value "$got" "${held[0]}")" false)"
got=$(outputs --event pull_request --label full-ci --verdict "${held[0]}=false")
check "and so it does under full-ci" "$(is "$(value "$got" "${held[0]}")" false)"

echo "case: a label that names no held-back output turns on nothing"
for label in lane:no_such_output lane:typecheck lane:envoy-go "lane:${held[0]}x" "${held[0]}" lane:; do
  got=$(outputs --event pull_request --label "$label")
  check "$label leaves every output as an unlabelled pull request has it" "$(is "$got" "$baseline")"
done

echo "case: the full browser lane replaces its pull-request subset on the same head"
for label in full-ci lane:dispatch_browser LANE:DISPATCH_BROWSER; do
  got=$(outputs --event pull_request --label "$label")
  check "$label selects the full lane" "$(is "$(value "$got" dispatch_browser)" true)"
  check "$label does not run the pull-request subset twice" "$(is "$(value "$got" dispatch_browser_pr)" false)"
  got=$(outputs --event pull_request --label "$label" --verdict dispatch_browser=false)
  check "$label keeps the subset when the full lane's filter did not match" \
    "$(is "$(value "$got" dispatch_browser_pr)" true)"
done
for label in lane:dispatch_ui lane:dispatch_browser_pr lane:dispatch_browser_extra; do
  got=$(outputs --event pull_request --label "$label")
  check "$label keeps the ordinary pull-request lane" "$(is "$(value "$got" dispatch_browser_pr)" true)"
done
got=$(outputs --event pull_request --label lane:dispatch_browser --verdict dispatch_browser_pr=false)
check "the full lane does not need the subset's filter" "$(is "$(value "$got" dispatch_browser)" true)"
got=$(outputs --event pull_request --label full-ci --verdict dispatch_browser=false --verdict dispatch_browser_pr=false)
check "neither lane runs when neither filter matches" "$(is "$(value "$got" dispatch_browser)" false)"
check "nor does the subset" "$(is "$(value "$got" dispatch_browser_pr)" false)"

echo "case: a verdict for a filter the computed filters do not hold is refused, naming their file"
set +e
err=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" --filters "$filters" \
  --event pull_request --verdict no_such_filter=false 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names the verdict and the file" "$(contains "$err" "--verdict no_such_filter=false names no filter of $filters\$")"

# copy_with <dir> <file> <text> <replacement> [<text> <replacement>]...: a copy of this repository's
# ci.yaml and ci-job-test.yaml under <dir>, with the changes job's scope script beside them (the
# model runs a step in the tree that holds the workflow), the one named <file> with each <text>
# replaced by its <replacement>, in order; echoes the copy's ci.yaml. It is the one way a case here
# changes a workflow. A <text> that the file does not hold exactly once, after the pairs before it,
# a replacement that is its own text, and a <file> that is none of the three stop the harness,
# naming the file and the text, since a case run over an unchanged copy would test ci.yaml as it is.
copy_with() {
  local dir=$1 file=$2 path
  shift 2
  mkdir -p "$dir/.github/workflows" "$dir/.github/scripts"
  cp "$repo/.github/workflows/ci.yaml" "$repo/.github/workflows/ci-job-test.yaml" "$dir/.github/workflows/"
  cp "$repo/.github/scripts/ci-scope.sh" "$dir/.github/scripts/"
  case $file in
    ci.yaml | ci-job-test.yaml) path=$dir/.github/workflows/$file ;;
    ci-scope.sh) path=$dir/.github/scripts/$file ;;
    *)
      echo "copy_with: $file is neither ci.yaml, ci-job-test.yaml nor ci-scope.sh, so there is nothing to change" >&2
      return 1 ;;
  esac
  python3 - "$path" "$@" <<'PY'
import sys
path, pairs = sys.argv[1], sys.argv[2:]
if not pairs or len(pairs) % 2:
    sys.exit(f"copy_with: {path}: give <text> <replacement> pairs, not {len(pairs)} argument(s)")
body = open(path).read()
for text, replacement in zip(pairs[::2], pairs[1::2]):
    if body.count(text) != 1:
        sys.exit(f"copy_with: {path} holds {text!r} {body.count(text)} times, not once")
    if replacement == text:
        sys.exit(f"copy_with: {path}: {text!r} is replaced by itself, which changes nothing")
    body = body.replace(text, replacement)
open(path, "w").write(body)
PY
  echo "$dir/.github/workflows/ci.yaml"
}

# sibling_terms <workflow> <filters file>: what keeps the outputs daemon_live, agent_harness and
# kind from the terms dispatch://INFRA-5794/spec#b-r8 fixes, one line each; and `absent: <name>`
# for each of them the workflow's changes job does not have yet, since each comes with the job it
# gates. daemon_live and agent_harness are held: on a pull request each is true only where its
# filter says yes and the pull request carries full-ci or lane:<its own name>, so the other's
# label alone leaves it off, and neither label turns it on where its filter says no. That label
# names each with an underscore, so an output the changes job writes daemon-live or agent-harness,
# with a dash, is a fault, not an absent output. kind runs on no pull request whatever the labels,
# and in a merge group and a dispatch of a branch where its filter says yes, or on every-job.
sibling_terms() {
  local workflow=$1 filters=$2 name dashed listed other verdicts
  verdict_of() { value "$(outputs_of "$workflow" "$@")" "$name"; }
  # Every output of the changes job, under the name it writes it, in one evaluation; a workflow the
  # reader refuses is a line naming it, so no case reads a refusal as nothing to report.
  listed=$(outputs_of "$workflow" --event pull_request --verdicts false) \
    || { echo "ci_router_outputs.py refuses $workflow"; return 0; }
  for name in daemon_live agent_harness kind; do
    dashed=${name//_/-}
    if [ "$dashed" != "$name" ] && grep -q "^$dashed=" <<<"$listed"; then
      echo "$name: the changes job writes it as $dashed, which lane:$name does not name"
    elif ! grep -q "^$name=" <<<"$listed"; then
      echo "absent: $name"
    fi
    grep -q "^$name=" <<<"$listed" || continue
    verdicts=(--verdicts false --verdict "$name=true")
    [ "$(verdict_of --event merge_group "${verdicts[@]}")" = true ] || echo "$name: a merge group its filter selects leaves it off"
    [ "$(verdict_of --event merge_group --verdicts false)" = false ] || echo "$name: a merge group its filter does not select turns it on"
    [ "$(verdict_of --event workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false)" = true ] \
      || echo "$name: a dispatch that asks for every job leaves it off"
    [ "$(verdict_of --event workflow_dispatch --ref refs/heads/feature "${verdicts[@]}")" = true ] \
      || echo "$name: a dispatch of a branch its filter selects leaves it off"
    if [ "$name" = kind ]; then
      for label in "" full-ci lane:kind; do
        local labelled=()
        [ -z "$label" ] || labelled=(--label "$label")
        [ "$(verdict_of --event pull_request "${verdicts[@]}" "${labelled[@]}")" = false ] \
          || echo "kind: a pull request${label:+ under $label} its filter selects turns it on"
      done
      continue
    fi
    [ "$(verdict_of --event pull_request "${verdicts[@]}")" = false ] || echo "$name: an unlabelled pull request turns it on"
    [ "$(verdict_of --event pull_request "${verdicts[@]}" --label full-ci)" = true ] || echo "$name: full-ci leaves it off"
    [ "$(verdict_of --event pull_request "${verdicts[@]}" --label "lane:$name")" = true ] || echo "$name: lane:$name leaves it off"
    [ "$(verdict_of --event pull_request --verdicts false --label "lane:$name")" = false ] \
      || echo "$name: lane:$name turns it on where its filter says no"
    [ "$(verdict_of --event pull_request --verdicts false --label full-ci)" = false ] \
      || echo "$name: full-ci turns it on where its filter says no"
    [ "$(verdict_of --event pull_request "${verdicts[@]}" --label lane:envoy_go)" = false ] \
      || echo "$name: another held output's label, lane:envoy_go, turns it on"
    other=daemon_live
    [ "$name" != daemon_live ] || other=agent_harness
    [ "$(verdict_of --event pull_request "${verdicts[@]}" --label "lane:$other")" = false ] \
      || echo "$name: the other sibling's label, lane:$other, turns it on"
  done
}

# kind as dispatch://INFRA-5794/spec#b-r8 has it written, in main's form, on a filter of its own
# name added to a copy of the computed filters. daemon_live and agent_harness are ci.yaml's own, on
# the filters the generation computes for the daemon-live and agent-harness jobs. ci.yaml has a
# kind output and the computed filters a kind filter of their own; the copy writes main's kind after
# both, and the YAML reader takes the last of two equal keys, so the copy's kind is the one these
# cases read.
sibling_filters=$work/sibling-filters.yaml
cp "$filters" "$sibling_filters"
printf 'kind:\n  - packages/envoy/infra/**\n' >> "$sibling_filters"
# held_term <output> <label>: an output line of the changes job, held as main's held outputs are.
held_term() {
  printf "      %s: \${{ steps.scope.outputs.every_job && 'true' || (github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'full-ci') || contains(github.event.pull_request.labels.*.name, '%s')) && steps.filter.outputs.%s || 'false' }}" "$1" "$2" "$1"
}
kind_term="      kind: \${{ steps.scope.outputs.every_job && 'true' || github.event_name != 'pull_request' && steps.filter.outputs.kind || 'false' }}"
ref_line="      ref_is_main: \${{ steps.ref.outputs.is_main }}"
siblings=$(copy_with "$work/siblings" ci.yaml "$ref_line" "$kind_term"$'\n'"$ref_line")

echo "case: the outputs the sibling children add keep the terms their base fixes"
check "written as the base has them, beside this ci.yaml's daemon_live and agent_harness, all three hold" \
  "$(is "$(sibling_terms "$siblings" "$sibling_filters")" "")"
got=$(sibling_terms "$repo/.github/workflows/ci.yaml" "$filters")
check "this ci.yaml breaks none of them (absent here: $(grep '^absent: ' <<<"$got" | cut -d' ' -f2 | tr '\n' ' '))" \
  "$(is "$(grep -v '^absent: ' <<<"$got")" "")"
check "and daemon_live is not absent from it" "$(is "$(grep -c '^absent: daemon_live$' <<<"$got" || true)" 0)"
check "and agent_harness is not absent from it" "$(is "$(grep -c '^absent: agent_harness$' <<<"$got" || true)" 0)"

# Each row of daemon_live's terms on this ci.yaml, one check each, from the outputs as GitHub would
# evaluate them: the filter's verdict is the one --verdict gives, every other filter's no.
echo "case: this ci.yaml's daemon_live runs in a merge group its filter selects, and on a pull request only under full-ci or lane:daemon_live"
live_on=(--verdicts false --verdict daemon_live=true)
live_of() { value "$(outputs "$@")" daemon_live; }
check "a merge group whose diff its filter selects turns it on" "$(is "$(live_of --event merge_group "${live_on[@]}")" true)"
check "a merge group whose diff its filter does not select leaves it off" "$(is "$(live_of --event merge_group --verdicts false)" false)"
check "a pull request with full-ci whose files its filter selects turns it on" \
  "$(is "$(live_of --event pull_request "${live_on[@]}" --label full-ci)" true)"
check "a pull request with lane:daemon_live whose files its filter selects turns it on" \
  "$(is "$(live_of --event pull_request "${live_on[@]}" --label lane:daemon_live)" true)"
check "an unlabelled pull request whose files its filter selects leaves it off" \
  "$(is "$(live_of --event pull_request "${live_on[@]}")" false)"
check "a pull request with lane:agent_harness alone leaves it off" \
  "$(is "$(live_of --event pull_request "${live_on[@]}" --label lane:agent_harness)" false)"
check "a pull request with full-ci whose one file its filter does not select leaves it off" \
  "$(is "$(live_of --event pull_request --verdicts false --label full-ci)" false)"
check "a pull request with lane:daemon_live whose one file its filter does not select leaves it off" \
  "$(is "$(live_of --event pull_request --verdicts false --label lane:daemon_live)" false)"

# The same rows of agent_harness's terms on this ci.yaml, one check each.
echo "case: this ci.yaml's agent_harness runs in a merge group its filter selects, and on a pull request only under full-ci or lane:agent_harness"
harness_on=(--verdicts false --verdict agent_harness=true)
harness_of() { value "$(outputs "$@")" agent_harness; }
check "a merge group whose diff its filter selects turns it on" \
  "$(is "$(harness_of --event merge_group "${harness_on[@]}")" true)"
check "a merge group whose diff its filter does not select leaves it off" \
  "$(is "$(harness_of --event merge_group --verdicts false)" false)"
check "a pull request with full-ci whose files its filter selects turns it on" \
  "$(is "$(harness_of --event pull_request "${harness_on[@]}" --label full-ci)" true)"
check "a pull request with lane:agent_harness whose files its filter selects turns it on" \
  "$(is "$(harness_of --event pull_request "${harness_on[@]}" --label lane:agent_harness)" true)"
check "an unlabelled pull request whose files its filter selects leaves it off" \
  "$(is "$(harness_of --event pull_request "${harness_on[@]}")" false)"
check "a pull request with lane:daemon_live alone leaves it off" \
  "$(is "$(harness_of --event pull_request "${harness_on[@]}" --label lane:daemon_live)" false)"
check "a pull request with full-ci whose one file its filter does not select leaves it off" \
  "$(is "$(harness_of --event pull_request --verdicts false --label full-ci)" false)"
check "a pull request with lane:agent_harness whose one file its filter does not select leaves it off" \
  "$(is "$(harness_of --event pull_request --verdicts false --label lane:agent_harness)" false)"

echo "case: a kind output written as a held one fails its pull-request rows"
broken=$(copy_with "$work/siblings-kind-held" ci.yaml "$ref_line" "$(held_term kind lane:kind)"$'\n'"$ref_line")
got=$(sibling_terms "$broken" "$sibling_filters")
check "full-ci and lane:kind turn it on, and say so" \
  "$(is "$(grep '^kind: ' <<<"$got" | tr '\n' '|')" "kind: a pull request under full-ci its filter selects turns it on|kind: a pull request under lane:kind its filter selects turns it on|")"

# The kind output of this ci.yaml carries one term beside the base's (dispatch://INFRA-5795/spec#b-r2):
# a dispatch that asks for kind with the workflow_dispatch input `kind` runs it, whatever the kind
# filter says of the branch's diff, and only a dispatch reads the input. The rows above hold the
# base's terms; these hold the input's, on this ci.yaml.
kind_input="github.event_name == 'workflow_dispatch' && inputs.kind && 'true' || "
echo "case: a dispatch of a branch that asks for kind runs it, and one that does not runs it by its filter"
asked=$(outputs --event workflow_dispatch --ref refs/heads/feature --input kind=true --verdicts false)
unasked=$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "this ci.yaml's kind output carries the input's term" \
  "$(is "$(grep -cF "      kind: \${{ steps.scope.outputs.every_job && 'true' || $kind_input" "$repo/.github/workflows/ci.yaml")" 1)"
check "kind=true with the kind filter saying no: kind is true" "$(is "$(value "$asked" kind)" true)"
check "  and every other output is as the same dispatch without the input has it" "$(others_equal "$asked" "$unasked" kind)"
check "the same dispatch without the input: kind is false" "$(is "$(value "$unasked" kind)" false)"
check "kind=false: kind is false" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/feature --input kind=false --verdicts false)" kind)" false)"
check "kind=false with the kind filter saying yes: kind is true, by its filter" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/feature --input kind=false --verdicts false --verdict kind=true)" kind)" true)"
check "the input given to a pull request, which no dispatch input reaches, turns nothing on" \
  "$(is "$(value "$(outputs --event pull_request --input kind=true --verdicts false --verdict kind=true)" kind)" false)"
check "nor to a merge group its filter does not select" \
  "$(is "$(value "$(outputs --event merge_group --input kind=true --verdicts false)" kind)" false)"

echo "case: a kind output true on every merge group fails the case of a group its filter does not select"
broken=$(copy_with "$work/kind-every-merge-group" ci.yaml "$kind_input" \
  "github.event_name == 'merge_group' && 'true' || $kind_input")
got=$(sibling_terms "$broken" "$filters")
check "a merge group its filter does not select turns it on, and it says so" \
  "$(is "$(grep '^kind: ' <<<"$got")" "kind: a merge group its filter does not select turns it on")"

echo "case: a kind output without the input's term leaves off a dispatch that asks for kind"
broken=$(copy_with "$work/kind-no-input" ci.yaml "$kind_input" "")
check "kind=true with the kind filter saying no: kind is false" \
  "$(is "$(value "$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input kind=true --verdicts false)" kind)" false)"

# The paths dispatch://INFRA-5795/spec#b-r5 names among what the kind job reads, each as a list of
# one changed file (the file itself, or a file the job reads under the directory it names), matched
# with the pinned dorny/paths-filter's own matcher (workflow_paths.PathsFilter, under the changes
# job's some-with-excludes) against the kind filter the changes job computed: each must select
# kind. The kind job's actions are its own three and the three it uses; under packages/daemon, a
# file of the rig the tests import; under packages/envoy, the listener the tree rig builds; and of
# worker.Dockerfile's inputs, the file, its context's .dockerignore and one link of
# packages/claude-envoy/skills/ (below); check-image-trigger-paths.sh holds the filter to every
# other file of the COPY sources, its walk passing over a symlink to a directory. The control
# takes out of a copy of the filter each pattern that matches a file of this tree under
# deploy/kubernetes/, and that case then fails.
kind_reads=(bun.lock package.json .bun-version .github/ci-images.yaml .github/ci-tools.yaml .github/workflows/ci.yaml
  .github/actions/kind/action.yml .github/actions/kind/image/action.yml .github/actions/kind/leak-guard/action.yml
  .github/actions/go-test-events-upload/action.yml
  .github/actions/install-gotestsum/action.yml .github/actions/setup-bun/action.yml go.work
  deploy/kubernetes/operator-route/pod.yml .github/scripts/ci-tools.sh .github/scripts/test-fence.sh
  .github/scripts/go-test.sh packages/daemon/internal/kindtest/kindtest.go packages/envoy/cmd/listener/main.go
  packages/pi-envoy/package.json packages/pi-legion/package.json scripts/e2e/lib/kind-sandbox.sh
  scripts/e2e/leak-guard-image-probe.sh packages/daemon/docker/worker.Dockerfile .dockerignore
  packages/claude-envoy/skills/dispatch)
# packages/claude-envoy/skills/dispatch stands for the links of packages/claude-envoy/skills/:
# worker.Dockerfile copies packages/claude-envoy whole, and its claude-envoy build (scripts/build.ts,
# PLUGIN_SOURCES "skills") copies each link dereferenced into the image, so a change that adds,
# removes or retargets one changes the image the kind legs run. Each link is a symlink to a
# directory; the engine's file list keeps every symlink git tracks (ci_filter_coverage.repo_files),
# so the computed kind filter selects packages/claude-envoy/skills/, and this row fails if it stops.
# kind_misses <filters file> <path>...: each path, a list of one changed file, the file's kind
# filter does not select, one per line.
kind_misses() {
  PYTHONPATH="$script_dir" python3 - "$@" <<'PY'
import sys
import yaml
from workflow_paths import PathsFilter
kind = PathsFilter(list((yaml.safe_load(open(sys.argv[1])) or {}).get("kind") or []), "some-with-excludes")
for path in sys.argv[2:]:
    if not kind.covers(path):
        print(path)
PY
}
echo "case: each path the spec names among the kind job's reads selects kind, by the paths filter's own matcher"
check "the computed filters hold a kind filter" "$(is "$(grep -c '^kind:' "$filters")" 1)"
check "each of the ${#kind_reads[@]} selects it" "$(is "$(kind_misses "$filters" "${kind_reads[@]}" | tr '\n' ' ')" "")"
PYTHONPATH="$script_dir" python3 - "$filters" "$work/kind-no-deploy.yaml" "$(git -C "$repo" ls-files deploy/kubernetes)" <<'PY'
import sys
import yaml
from workflow_paths import glob_regex
filters = yaml.safe_load(open(sys.argv[1]))
files = sys.argv[3].split()
filters["kind"] = [p for p in filters["kind"]
                   if p.startswith("!") or not any(glob_regex(p).fullmatch(f) for f in files)]
yaml.safe_dump(filters, open(sys.argv[2], "w"))
PY
check "a copy with each pattern matching a file under deploy/kubernetes/ taken out misses exactly that case" \
  "$(is "$(kind_misses "$work/kind-no-deploy.yaml" "${kind_reads[@]}" | tr '\n' ' ')" "deploy/kubernetes/operator-route/pod.yml ")"

echo "case: an agent_harness lifted by lane:agent-harness, a label with a dash, fails its lane row"
broken=$(copy_with "$work/siblings-dashed" ci.yaml "'lane:agent_harness'" "'lane:agent-harness'")
got=$(sibling_terms "$broken" "$sibling_filters")
check "lane:agent_harness leaves it off, and says so" "$(is "$(grep '^agent_harness: ' <<<"$got")" "agent_harness: lane:agent_harness leaves it off")"

echo "case: a daemon_live lifted by lane:agent_harness, the other sibling's label, fails naming daemon_live"
broken=$(copy_with "$work/siblings-crossed" ci.yaml "'lane:daemon_live'" "'lane:agent_harness'")
got=$(sibling_terms "$broken" "$sibling_filters")
check "lane:daemon_live leaves it off and lane:agent_harness turns it on, and it says so" \
  "$(is "$(grep '^daemon_live: ' <<<"$got" | tr '\n' '|')" "daemon_live: lane:daemon_live leaves it off|daemon_live: the other sibling's label, lane:agent_harness, turns it on|")"

echo "case: a daemon_live turned on for every merge group fails naming daemon_live"
broken=$(copy_with "$work/live-every-group" ci.yaml \
  "daemon_live: \${{ steps.scope.outputs.every_job && 'true' || (" \
  "daemon_live: \${{ steps.scope.outputs.every_job && 'true' || github.event_name == 'merge_group' && 'true' || (")
got=$(sibling_terms "$broken" "$sibling_filters")
check "a merge group its filter does not select turns it on, and it says so" \
  "$(is "$(grep '^daemon_live: ' <<<"$got")" "daemon_live: a merge group its filter does not select turns it on")"

echo "case: an agent_harness lifted by lane:daemon_live, the other sibling's label, fails naming agent_harness"
broken=$(copy_with "$work/harness-crossed" ci.yaml "'lane:agent_harness'" "'lane:daemon_live'")
got=$(sibling_terms "$broken" "$sibling_filters")
check "lane:agent_harness leaves it off and lane:daemon_live turns it on, and it says so" \
  "$(is "$(grep '^agent_harness: ' <<<"$got" | tr '\n' '|')" "agent_harness: lane:agent_harness leaves it off|agent_harness: the other sibling's label, lane:daemon_live, turns it on|")"

echo "case: an agent_harness turned on for every merge group fails naming agent_harness"
broken=$(copy_with "$work/harness-every-group" ci.yaml \
  "agent_harness: \${{ steps.scope.outputs.every_job && 'true' || (" \
  "agent_harness: \${{ steps.scope.outputs.every_job && 'true' || github.event_name == 'merge_group' && 'true' || (")
got=$(sibling_terms "$broken" "$sibling_filters")
check "a merge group its filter does not select turns it on, and it says so" \
  "$(is "$(grep '^agent_harness: ' <<<"$got")" "agent_harness: a merge group its filter does not select turns it on")"

echo "case: an agent_harness written agent-harness, as 97c620377c names it, lifted by lane:agent_harness, fails naming both names"
broken=$(copy_with "$work/siblings-dashed-name" ci.yaml "      agent_harness: \${{" "      agent-harness: \${{")
got=$(sibling_terms "$broken" "$sibling_filters")
check "the label names no output of the changes job, and it says so rather than calling agent_harness absent" \
  "$(is "$(grep -E '^(agent_harness: |absent: agent_harness$)' <<<"$got")" "agent_harness: the changes job writes it as agent-harness, which lane:agent_harness does not name")"

echo "case: an output whose full-ci literal is broken stays in the set and fails the full-ci case"
broken=$(copy_with "$work/no-full-ci" ci.yaml \
  "contains(github.event.pull_request.labels.*.name, 'full-ci') || contains(github.event.pull_request.labels.*.name, 'lane:envoy_go_race_api')" \
  "contains(github.event.pull_request.labels.*.name, 'full-cj') || contains(github.event.pull_request.labels.*.name, 'lane:envoy_go_race_api')")
check "the copy differs from ci.yaml" "$(is "$(cmp -s "$broken" "$repo/.github/workflows/ci.yaml" && echo same)" "")"
check "the set keeps all ${#held[@]}" "$(is "$(held_of "$broken" | wc -l)" "${#held[@]}")"
check "full-ci leaves exactly envoy_go_race_api off" "$(is "$(off_under "$broken" full-ci | tr '\n' ' ')" "envoy_go_race_api ")"

echo "case: an output whose lane literal is broken fails its lane row"
broken=$(copy_with "$work/no-lane" ci.yaml "'lane:envoy_smoke'" "'lane:envoy_smokx'")
check "the set keeps all ${#held[@]}" "$(is "$(held_of "$broken" | wc -l)" "${#held[@]}")"
check "lane:envoy_smoke leaves it off" "$(is "$(off_under "$broken" lane:envoy_smoke | grep -c '^envoy_smoke$')" 1)"
check "full-ci still turns it on" "$(is "$(off_under "$broken" full-ci | tr '\n' ' ')" "")"

# The changes job's step "Say what decided each slow suite on this run" prints one line for each
# gated output (.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite). Whether a
# line says its suite runs is the output's own expression, evaluated over what the step is handed,
# so these cases hand .github/scripts/lane-verdicts.py the env a workflow's step evaluates to
# (--step-env), and hold every line - all fifteen suites, not one - to the output it is about, on a
# pull request with no label, with one lane label and with full-ci, a merge group, a dispatch of
# main, a scheduled run, a dispatch of a branch with and without every-job, and filters that say
# no. Each case but one runs the script once through statement_of, which keeps its exit status and
# stderr; the unreadable-labels case runs it directly, since no env a step evaluates to can hand
# it bad JSON.
# lines_hold reports a non-zero exit and every ::error:: as lines that do not hold, naming the
# harness, not the script, when statement_of stopped the case itself; each case below reads the
# exit, lines_hold, or both, as its checks name. The filters file a case hands the script is one
# ci-filters-generate.sh wrote: this run's computed filters by default, and, in the widened cases
# near the end, the generator's own fail-open file and the files it writes for a base it cannot read
# and for a base whose filters differ. Only the refusal cases and the later-byte case (this run's
# computed filters with one line added by hand, which must still be accepted) hand it a file no
# generator wrote.
statement='Say what decided each slow suite on this run'
# The scripts a copied tree runs lane-verdicts.py with: it, every module of this directory it
# imports, directly or through another (ci_filter_coverage.py imports the last three), and the jq
# program ci_ok_classes.py runs.
verdicts_modules=(lane-verdicts.py ci_ok_classes.py ci-ok-classes.jq ci_router_outputs.py ci_filter_coverage.py audited_scripts.py
  go_build_tags.py workflow_paths.py)
# statement_of <workflow> <event> [--filters-file <file>] <argument>...: lane-verdicts.py run once over
# the env that workflow's statement step is handed on that run. The step's FILTERS_FILE must be the
# file the workflow's paths-filter step reads (--filter-step's `filters`); a case whose step reads
# another file stops there, before the script runs, with said_status 3 and both paths in said_err.
# The script is then handed <file> in that file's place: $filters, this run's computed filters,
# unless the case names one. Sets said (its lines), said_status, said_err and said_by: `harness`
# when statement_of stopped the case (status 2 or 3), `script` when lane-verdicts.py ran.
statement_of() {
  local workflow=$1 event=$2 file=$filters spec reads
  shift 2
  if [ "${1:-}" = --filters-file ]; then
    file=$2
    shift 2
  fi
  # lane-verdicts.py reads the ci.yaml beside it, so a copied workflow gets the script copied
  # beside it too, and a case that breaks an output reads the broken output.
  local verdicts="$script_dir/lane-verdicts.py"
  # A copy is made once per tree, so a case may change a copied module before it runs the script.
  if [ "$workflow" != "$repo/.github/workflows/ci.yaml" ]; then
    verdicts="${workflow%/workflows/*}/scripts/lane-verdicts.py"
    if [ ! -e "$verdicts" ]; then
      mkdir -p "${verdicts%/*}"
      cp "${verdicts_modules[@]/#/$script_dir/}" "${verdicts%/*}/"
    fi
  fi
  said_by=harness
  if ! spec=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --event "$event" \
      --step-env "$statement" "$@" 2>"$work/said.err") ||
    ! reads=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --event "$event" \
      --filter-step "$@" 2>>"$work/said.err"); then
    said="" said_status=2 said_err=$(cat "$work/said.err")
    return
  fi
  reads=$(sed -n 's/^filters=//p' <<<"$reads")
  local got
  got=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("FILTERS_FILE", ""))' "$spec")
  if [ "$got" != "$reads" ]; then
    said="" said_status=3
    said_err="the statement step reads FILTERS_FILE='$got' and the paths-filter step reads '$reads'"
    return
  fi
  said_by=script
  set +e
  said=$(python3 -c '
import json, os, subprocess, sys
spec, event, verdicts, file = sys.argv[1:5]
env = dict(os.environ, GITHUB_EVENT_NAME=event, **json.loads(spec))
env["FILTERS_FILE"] = file
sys.exit(subprocess.run([verdicts], env=env).returncode)
' "$spec" "$event" "$verdicts" "$file" 2>"$work/said.err")
  said_status=$?
  set -e
  said_err=$(cat "$work/said.err")
}
# lines_hold <outputs>: every gated output's line against its value in <outputs>, as `<job>: <why>`
# for each line that does not hold; empty when all do. A non-zero exit is one such line, and so is
# every ::error::. A true output's line starts `<job>: runs`, a false one's `<job>: does not run` or
# `<job>: not selected`.
lines_hold() {
  if [ "$said_status" -ne 0 ]; then
    if [ "$said_by" = harness ]; then
      echo "the harness stopped the case (status $said_status) before lane-verdicts.py ran: $said_err"
    else
      echo "lane-verdicts.py exited $said_status: $said_err"
    fi
  fi
  python3 -c '
import json, sys
said, outputs = sys.argv[1], dict(l.split("=", 1) for l in sys.argv[2].splitlines() if "=" in l)
jobs = {}
for job, output in json.loads(sys.argv[3]).items():
    jobs.setdefault(output, []).append(job)
lines = said.splitlines()
for line in lines:
    if line.startswith("::error::"):
        print(line)
for name in sys.argv[4:]:
    job = ", ".join(jobs[name])
    mine = [l for l in lines if l.startswith(job + ": ")]
    if len(mine) != 1:
        print(f"{job}: {len(mine)} lines")
        continue
    runs = mine[0].startswith(job + ": runs")
    if runs != (outputs.get(name) == "true"):
        print(f"{job}: the line says {mine[0][len(job) + 2:]!r} and output {name} is {outputs.get(name)}")
' "$said" "$1" "$selected_by" "${held[@]}"
}
# lines_with <text>: how many lines say <text>.
lines_with() { grep -cF -- "$1" <<<"$said" || true; }
ci_yaml="$repo/.github/workflows/ci.yaml"
# Each gated job's output as ci-ok reads it off the jobs' if:s, the map lines_hold names each
# output's jobs by.
selected_by=$("$script_dir/ci-ok-classes.sh" "$ci_yaml" | jq -c .selected_by)
# The outputs the cases below hold the lines to, beside $baseline: a merge group's, and a pull
# request's with lane:envoy_go_race.
merge_group_outputs=$(outputs --event merge_group)
race_outputs=$(outputs --event pull_request --label lane:envoy_go_race)
queue_text=", so changes holds it back; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection"

echo "case: each suite's line is its output, on each run this file starts"
statement_of "$ci_yaml" pull_request
check "a pull request with no label: the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  and all ${#held[@]} say their paths matched and that they do not run on this head" \
  "$(is "$(lines_with ": does not run on this head: its paths matched and the pull request does not carry lane:")" "${#held[@]}")"
check "  in the queue's own words" "$(is "$(lines_with "$queue_text")" "${#held[@]}")"
check "  naming no full-ci, which runs nothing a need names" "$(is "$(lines_with 'full-ci')" 0)"
check "  and it writes no annotation" "$(is "$(grep -c '^::' <<<"$said" || true)" 0)"
statement_of "$ci_yaml" pull_request --label lane:envoy_go_race
check "a pull request with lane:envoy_go_race: every line is its output" \
  "$(is "$(lines_hold "$race_outputs")" "")"
check "  and the race suite's says it runs under that label" \
  "$(contains "$said" '^envoy-go-race: runs on this head: its paths matched and the pull request carries lane:envoy_go_race$')"
statement_of "$ci_yaml" pull_request --label full-ci
check "a pull request with full-ci: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --label full-ci)")" "")"
check "  and all ${#held[@]} run on this head" "$(is "$(lines_with ': runs on this head: ')" "${#held[@]}")"
statement_of "$ci_yaml" merge_group
check "a merge group: every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  and all ${#held[@]} run there" "$(is "$(lines_with ': runs on this merge_group run: its paths matched')" "${#held[@]}")"
statement_of "$ci_yaml" pull_request --verdicts false
check "a pull request whose filters say no: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --verdicts false)")" "")"
check "  and all ${#held[@]} are not selected" "$(is "$(lines_with ': not selected: its paths did not match')" "${#held[@]}")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/main --verdicts false
check "a dispatch of main: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false)")" "")"
check "  and all ${#held[@]} run since the run selects every job" \
  "$(is "$(lines_with ': runs, since this run selects every job')" "${#held[@]}")"
statement_of "$ci_yaml" schedule --verdicts false
check "a scheduled run: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event schedule --verdicts false)")" "")"
check "  and all ${#held[@]} run since the run selects every job" \
  "$(is "$(lines_with ': runs, since this run selects every job')" "${#held[@]}")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false
check "a dispatch of a branch given every-job: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false)")" "")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature
check "a dispatch of a branch whose filters match: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/feature)")" "")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature --verdicts false
check "a dispatch of a branch whose filters say no: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts false)")" "")"

echo "case: a filters file whose widening cannot be read is an ::error::, never paths that matched"
# The refusals, each with a file no generator writes: none, a directory, and two first lines that
# name the forms ci-filters-generate.sh writes in other words.
printf '# FORCED: envoy_go_race differ from main%ss filters, so each matches every path.\nx: []\n' "'" > "$work/forced-other-words.yaml"
printf '# FORCED: each filter matches every path: x.\nx: []\n' > "$work/forced-each.yaml"
# The computed filters' own header with its tail changed.
{ head -1 "$filters" | sed 's/computed by .*/computed by hand/'; echo 'x: []'; } > "$work/computed-by-hand.yaml"
printf '\377\376# not UTF-8\nx: []\n' > "$work/not-utf8.yaml"
for pair in "no file:$work/no-such-filters.yaml" "a directory:$work" \
  "a FORCED line in other words:$work/forced-other-words.yaml" "an every-filter FORCED line in other words:$work/forced-each.yaml" \
  "the computed header with its tail changed:$work/computed-by-hand.yaml" "a first line that starts with bytes that are not UTF-8:$work/not-utf8.yaml"; do
  label=${pair%%:*} refused=${pair#*:}
  statement_of "$ci_yaml" pull_request --filters-file "$refused"
  check "$label: the script exits 1" "$(is "$said_status" 1)"
  check "  with one ::error:: naming the file" "$(is "$(grep -c "^::error::lane-verdicts.py: .*FILTERS_FILE $refused" <<<"$said" || true)" 1)"
  check "  no suite's line says its paths matched" "$(is "$(lines_with 'its paths matched and')" 0)"
  check "  all ${#held[@]} say the widening is UNKNOWN" "$(is "$(lines_with 'whether that filter was widened to every path is UNKNOWN')" "${#held[@]}")"
  check "  and each still says what its output does" \
    "$(is "$(lines_hold "$baseline" | grep -c 'the line says' || true)" 0)"
done

echo "case: a statement step that reads another file than the paths filter is refused by the case"
broken=$(copy_with "$work/statement-other-file" ci.yaml \
  'FILTERS_FILE: ${{ runner.temp }}/ci-filters.yaml' 'FILTERS_FILE: ${{ runner.temp }}/ci-filters.computed.yaml')
statement_of "$broken" pull_request
check "statement_of stops with 3" "$(is "$said_status" 3)"
check "  naming both files" "$(contains "$said_err" "reads FILTERS_FILE='/home/runner/work/_temp/ci-filters.computed.yaml' and the paths-filter step reads '/home/runner/work/_temp/ci-filters.yaml'")"
stopped=$(lines_hold "$baseline")
check "  which lines_hold reports as the harness's" \
  "$(contains "$stopped" '^the harness stopped the case (status 3) before lane-verdicts.py ran')"
check "  and not as the script's" "$(is "$(grep -c '^lane-verdicts.py exited' <<<"$stopped" || true)" 0)"

echo "case: a byte that is not UTF-8 after a good first line does not refuse it"
# Text-mode readline decodes a buffered chunk, not one line.
{ head -5 "$filters"; printf '# \351 is not UTF-8\n'; tail -n +6 "$filters"; } > "$work/later-byte.yaml"
statement_of "$ci_yaml" pull_request --filters-file "$work/later-byte.yaml"
check "the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  and all ${#held[@]} say their paths matched" \
  "$(is "$(lines_with ": does not run on this head: its paths matched and the pull request does not carry lane:")" "${#held[@]}")"

echo "case: a step handed the wrong facts says what the outputs do not, and the case fails on it"
broken=$(copy_with "$work/statement-wrong-step" ci.yaml \
  'FILTER: ${{ toJSON(steps.filter.outputs) }}' 'FILTER: ${{ toJSON(steps.scope.outputs) }}')
statement_of "$broken" pull_request --label lane:envoy_go_race
check "a step reading another step's outputs: lines that are not their outputs are named" \
  "$(contains "$(lines_hold "$race_outputs")" '^envoy-go-race: the line says')"
broken=$(copy_with "$work/statement-every-job" ci.yaml \
  'EVERY_JOB: ${{ steps.scope.outputs.every_job }}' "EVERY_JOB: 'true'")
statement_of "$broken" pull_request
check "a step told every job runs on a pull request: lines that are not their outputs are named" \
  "$(contains "$(lines_hold "$baseline")" '^envoy-go-race: the line says')"
broken=$(copy_with "$work/statement-misspelt-label" ci.yaml "'lane:envoy_smoke'" "'lane:envoy_smok'")
statement_of "$broken" pull_request --label lane:envoy_smoke
check "an output whose label term is misspelt: the line its label then cannot turn on is an ::error::" \
  "$(contains "$said" '^::error::envoy-smoke: its paths matched and the pull request carries lane:envoy_smoke, and output envoy_smoke is false')"
check "  and the script exits non-zero on it" "$(is "$said_status" 1)"
printf 'not json' > "$work/bad-labels"
said_by=script
set +e
said=$(GITHUB_EVENT_NAME=pull_request LABELS="$(cat "$work/bad-labels")" FILTERS_FILE="$filters" \
  "$script_dir/lane-verdicts.py" 2>"$work/said.err")
said_status=$?
set -e
said_err=$(cat "$work/said.err")
check "a script that cannot read its input exits non-zero" "$(is "$([ "$said_status" -ne 0 ] && echo nonzero)" nonzero)"
check "  and says why" "$(contains "$said_err" 'JSONDecodeError')"
check "  which lines_hold reads as a line that does not hold" \
  "$(contains "$(lines_hold "$baseline")" "^lane-verdicts.py exited $said_status")"

echo "case: a run over the computed header leaves no bytecode beside the script"
# ci_filter_coverage.engine_inputs lists every file Python opened, and Python opens a valid .pyc in
# its source's place, so a __pycache__ left by lane-verdicts.py's imports would put .pyc paths in a
# later `check-ci-filters.sh generate` of the same tree; the script turns bytecode off itself. The
# run is in a fresh copy, which holds no bytecode yet, over this run's computed filters, whose
# header the script imports ci_filter_coverage to check, and with PYTHONDONTWRITEBYTECODE unset for
# it alone, so a harness started with bytecode off cannot pass the check for the script.
bytecode_tree="$work/statement-no-bytecode"
mkdir -p "$bytecode_tree/.github/workflows"
cp "$ci_yaml" "$bytecode_tree/.github/workflows/"
mkdir -p "$bytecode_tree/.github/scripts"
cp "$repo/.github/scripts/ci-scope.sh" "$bytecode_tree/.github/scripts/"
left=$(unset PYTHONDONTWRITEBYTECODE
  statement_of "$bytecode_tree/.github/workflows/ci.yaml" pull_request
  echo "exit $said_status, $([ -e "$bytecode_tree/.github/scripts/__pycache__" ] && echo a || echo no) __pycache__")
check "a run in a fresh copy with PYTHONDONTWRITEBYTECODE unset: the script exits 0 and leaves no __pycache__ beside it" \
  "$(is "$left" "exit 0, no __pycache__")"

echo "case: an output whose event term is broken stays in the set and fails the merge-group case"
broken=$(copy_with "$work/no-event" ci.yaml \
  "(github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'full-ci') || contains(github.event.pull_request.labels.*.name, 'lane:envoy_go_race'))" \
  "(github.event_name == 'workflow_dispatch' || contains(github.event.pull_request.labels.*.name, 'full-ci') || contains(github.event.pull_request.labels.*.name, 'lane:envoy_go_race'))")
check "the copy differs from ci.yaml" "$(is "$(cmp -s "$broken" "$repo/.github/workflows/ci.yaml" && echo same)" "")"
check "the set keeps all ${#held[@]}" "$(is "$(held_of "$broken" | wc -l)" "${#held[@]}")"
check "a merge group leaves exactly envoy_go_race off" \
  "$(is "$(not_value "$broken" true --event merge_group | tr '\n' ' ')" "envoy_go_race ")"

echo "case: an output that reads the labels through the whole pull request is refused, never missed"
broken=$(copy_with "$work/whole-pr" ci.yaml \
  "contains(github.event.pull_request.labels.*.name, 'lane:envoy_smoke')" \
  "contains(toJSON(github.event.pull_request), 'lane:envoy_smoke')")
check "the copy differs from ci.yaml" "$(is "$(cmp -s "$broken" "$repo/.github/workflows/ci.yaml" && echo same)" "")"
set +e
err=$("$script_dir/ci_router_outputs.py" "$broken" --filters "$filters" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names envoy_smoke and the read" \
  "$(contains "$err" 'output envoy_smoke: context github.event.pull_request is outside the modelled contexts')"

ci="$repo/.github/workflows/ci.yaml"
# selecting <outputs>: the outputs that select a job, as `name=value`, one per line: every output
# but filter_verdicts, the filter's own verdicts as JSON over several lines, matched_filters, the
# list the test job's steps read their gates out of (the cases further down hold it), and
# ref_is_main.
selecting() { grep -E '^[a-z0-9_]+=' <<<"$1" | grep -Ev '^(filter_verdicts|matched_filters|ref_is_main)=' || true; }
# on_of / off_of <outputs>: the selecting outputs that are 'true' / not 'true', space-separated.
on_of() { selecting "$1" | sed -n 's/=true$//p' | tr '\n' ' '; }
off_of() { selecting "$1" | grep -v '=true$' | cut -d= -f1 | tr '\n' ' ' || true; }
# How many outputs select a job, read from the file itself, so a case that reads fewer fails.
n_selecting=$(python3 -c 'import sys, yaml; print(len(yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["outputs"]) - 3)' "$ci")
mapfile -t names < <(python3 -c 'import sys, yaml; print("\n".join(yaml.safe_load(open(sys.argv[1]))))' "$filters")
old=1111111111111111111111111111111111111111
new=2222222222222222222222222222222222222222

echo "case: a dispatch of main selects every job, whatever each filter says"
got=$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "it reads all $n_selecting outputs that select a job" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"
check "filter_verdicts is {}, the filter step skipped" "$(is "$(value "$got" filter_verdicts)" "{}")"

echo "case: a scheduled run selects every job, whatever each filter says"
# GitHub starts it at main's tip with no input
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
got=$(outputs --event schedule --verdicts false)
check "it reads all $n_selecting outputs that select a job" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"
check "filter_verdicts is {}, the filter step skipped" "$(is "$(value "$got" filter_verdicts)" "{}")"

echo "case: a dispatch of a branch selects nothing when no filter matches"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "it reads all $n_selecting outputs that select a job" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
check "none of them is true" "$(is "$(on_of "$got")" "")"

echo "case: a dispatch of a branch selects what a merge group with the same verdicts selects"
check "the computed filters hold filters to try" "$(is "$([ "${#names[@]}" -gt 1 ] && echo yes)" yes)"
for parity in 0 1 all none; do
  args=(--verdicts false)
  case $parity in
    all) args=(--verdicts true) ;;
    none) ;;
    *) for i in "${!names[@]}"; do [ $((i % 2)) -ne "$parity" ] || args+=(--verdict "${names[$i]}=true"); done ;;
  esac
  dispatched=$(outputs --event workflow_dispatch --ref refs/heads/feature "${args[@]}")
  queued=$(outputs --event merge_group "${args[@]}")
  check "filters $parity: the same outputs, value for value" "$(is "$(selecting "$dispatched")" "$(selecting "$queued")")"
  check "filters $parity: all $n_selecting read" "$(is "$(selecting "$dispatched" | wc -l)" "$n_selecting")"
  case $parity in
    0 | 1) check "filters $parity: some jobs selected and some left off" \
      "$(is "$([ -n "$(on_of "$dispatched")" ] && [ -n "$(off_of "$dispatched")" ] && echo both)" both)" ;;
    # Equality alone would pass an output that lost its filter on both events at once.
    all) check "filters all: every output that selects a job is true on the branch" "$(is "$(off_of "$dispatched")" "")" ;;
  esac
done

echo "case: every-job selects every job on a branch"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false)
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main stays false" "$(is "$(value "$got" ref_is_main)" false)"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=false --verdicts false)
check "every-job=false selects by the diff" "$(is "$(on_of "$got")" "")"

echo "case: a dispatch of a ref that is no branch selects every job"
# Its checkout can hold a tag named main, which paths-filter would read as its base.
got=$(outputs --event workflow_dispatch --ref refs/tags/main --verdicts false)
check "a tag named main: every one of them is true" "$(is "$(off_of "$got")" "")"
check "  and ref_is_main is false" "$(is "$(value "$got" ref_is_main)" false)"
got=$(outputs --event workflow_dispatch --ref refs/tags/v1 --verdicts false)
check "another tag: every one of them is true" "$(is "$(off_of "$got")" "")"

# filter_step_of <workflow> <argument>...: whether the filter step runs, and the base and ref it is
# handed (the filters file it reads is held by the statement cases, through statement_of);
# filter_step <argument>... reads this repository's own ci.yaml.
filter_step_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --filter-step "$@" | grep -v '^filters=' | tr '\n' ' '
}
filter_step() { filter_step_of "$ci" "$@"; }
# The commit a dispatch names as its migration-base, its merge base with main for one.
named=5555555555555555555555555555555555555555
echo "case: the filter step diffs a dispatched branch's own commit with main, or with the migration-base it names, and reads a merge group's and a pull request's own event"
check "a dispatch of a branch: base main, ref its commit" \
  "$(is "$(filter_step --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "runs=true base=main ref=$old ")"
check "a dispatch of a branch that names a migration-base: base that commit, which paths-filter diffs with no history fetched" \
  "$(is "$(filter_step --event workflow_dispatch --ref refs/heads/feature --sha "$old" --input migration-base="$named")" "runs=true base=$named ref=$old ")"
check "a dispatch of main skips the step" "$(contains "$(filter_step --event workflow_dispatch --ref refs/heads/main)" '^runs=false ')"
check "every-job skips the step" \
  "$(contains "$(filter_step --event workflow_dispatch --ref refs/heads/feature --input every-job=true)" '^runs=false ')"
check "a dispatch of a tag skips the step" "$(contains "$(filter_step --event workflow_dispatch --ref refs/tags/main)" '^runs=false ')"
check "a merge group: neither input, so its own base_sha..head_sha" "$(is "$(filter_step --event merge_group)" "runs=true base= ref= ")"
check "a pull request: neither input, so the API's file list" "$(is "$(filter_step --event pull_request)" "runs=true base= ref= ")"

# A dispatch that names two-builds-previous runs the two-build job alone
# (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone):
# release-envoy-listener.yaml's at a release's tag, which selects every job without the input, and
# one of a branch, whichever way the filters would say. The scope step refuses it beside a dispatch
# of main, every-job or kind: kind's output reads the input before any filter, so a dispatch given
# both would run the kind jobs beside the two-build job.
echo "case: a dispatch that names two-builds-previous selects the two-build job and its Go step alone"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/feature; do
  for verdicts in true false; do
    got=$(outputs --event workflow_dispatch --ref "$ref" --input two-builds-previous="$old" --verdicts "$verdicts")
    check "$ref, filters $verdicts: exactly the two" "$(is "$(on_of "$got")" "dispatch_two_builds dispatch_two_builds_go ")"
    check "$ref, filters $verdicts: all $n_selecting read" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
  done
done
check "the filter step is skipped" \
  "$(contains "$(filter_step --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" '^runs=false ')"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous= --verdicts false)
check "an empty two-builds-previous selects by the diff" "$(is "$(on_of "$got")" "")"
got=$(outputs --event workflow_dispatch --ref refs/tags/v1 --input two-builds-previous= --verdicts false)
check "  and a tag then still selects every job" "$(is "$(off_of "$got")" "")"
for refused in "--ref refs/heads/main" "--ref refs/heads/feature --input every-job=true" \
  "--ref refs/heads/feature --input kind=true" "--ref refs/tags/legion-envoy-v1.2.3 --input kind=true"; do
  status=0
  # shellcheck disable=SC2086 # $refused is the argument list, split on purpose
  said=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --event workflow_dispatch $refused \
    --input two-builds-previous="$old" 2>&1) || status=$?
  check "$refused: refused" "$(is "$status" 2)"
  check "$refused: naming why" "$(contains "$said" 'step scope exited 1: ::error::two-builds-previous runs the two-build job alone')"
done

echo "case: a two-build output without its term, a scope step that selects every job beside it, or a filter step that runs, fails the two-build case"
broken=$(copy_with "$work/two-builds-no-go-term" ci.yaml \
  "steps.scope.outputs.two_builds_alone && 'true' || steps.filter.outputs.dispatch_two_builds_go" \
  "steps.filter.outputs.dispatch_two_builds_go")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
check "no term on the Go output: the Go step's output is off" "$(is "$(on_of "$got")" "dispatch_two_builds ")"
broken=$(copy_with "$work/two-builds-every-job" ci-scope.sh '[ -z "$t" ] && [ "$GITHUB_EVENT_NAME"' '[ "$GITHUB_EVENT_NAME"')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
check "a scope step that selects every job beside it: a release's tag then selects every job" "$(is "$(off_of "$got")" "")"
broken=$(copy_with "$work/two-builds-filter-runs" ci.yaml \
  "if: \${{ !steps.scope.outputs.every_job && !steps.scope.outputs.two_builds_alone }}" "if: \${{ !steps.scope.outputs.every_job }}")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --verdicts true)
check "a filter step that runs: a branch whose filters all say yes then selects all $n_selecting" \
  "$(is "$(on_of "$got" | wc -w)" "$n_selecting")"

# generate_step_of <workflow> <argument>...: the CI_FILTERS_BASE the filter generation is handed,
# its env as the runner evaluates it when that step starts.
generate_step_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --generate-step "$@"
}
merge_base=3333333333333333333333333333333333333333
# A pull request event's own base.sha, older than the merge commit's first parent once main has moved.
event_base=4444444444444444444444444444444444444444
echo "case: the filter generation measures a change against the commit it lands onto"
# The generation holds a change to how the filters are computed against the base tree's filters
# only when it is handed a base (.github/ci-notes/ci.md#the-changes-job-computes-its-filters-when-it-runs):
# a branch's dispatch handed none would select by its own engine alone, where its merge group does not.
# A pull request's base is the first parent of its merge commit, which the base step finds, and never
# the event's base.sha (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
check "a dispatch of a branch: the merge base the base step finds" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=$merge_base")"
check "  or the migration-base it names, which the filter step diffs with too" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input migration-base="$named" --base "$merge_base")" "filters-base=$named")"
check "a merge group: its base" "$(is "$(generate_step_of "$ci" --event merge_group --base "$merge_base")" "filters-base=$merge_base")"
check "a pull request: the first parent the base step finds, not the event's own base" \
  "$(is "$(generate_step_of "$ci" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=$merge_base")"
check "an approval's run (pull_request_review, large-pr-lanes.yaml's call): the same first parent" \
  "$(is "$(generate_step_of "$ci" --event pull_request_review --base "$merge_base" --pull-base "$event_base")" "filters-base=$merge_base")"
check "a dispatch of main: none, since it selects every job" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "filters-base=")"
check "every-job: none" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input every-job=true --base "$merge_base")" "filters-base=")"
check "a dispatch of a tag: none" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/tags/main --base "$merge_base")" "filters-base=")"

# concurrency_of <workflow> <argument>...: the run's concurrency group and cancel-in-progress.
concurrency_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --concurrency "$@" | tr '\n' ' '
}
echo "case: a newer dispatch of a branch cancels the older one; a dispatch of main never is"
check "a pull request keys on its number and cancels" \
  "$(is "$(concurrency_of "$ci" --event pull_request)" "group=ci-1 cancel-in-progress=true ")"
check "a merge group keys on its commit and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event merge_group --sha "$old")" "group=ci-$old cancel-in-progress=false ")"
check "a dispatch of main keys on its commit and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old")" "group=ci-$old cancel-in-progress=false ")"
check "  so a second dispatch of main at another commit is a group of its own" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$new")" "group=ci-$new cancel-in-progress=false ")"
check "a dispatch of a branch keys on the branch and cancels" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "group=ci-refs/heads/feature cancel-in-progress=true ")"
check "  and a newer dispatch of it at another commit joins that group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$new")" "group=ci-refs/heads/feature cancel-in-progress=true ")"
check "  while another branch is another group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/other)" "group=ci-refs/heads/other cancel-in-progress=true ")"
check "a branch spelled Main keys on its commit, since the expression ignores case, and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/Main --sha "$old")" "group=ci-$old cancel-in-progress=false ")"

echo "case: a scheduled run is a group of its own, keyed on its run id, and is never cancelled"
check "a scheduled run keys on its run id" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-schedule-46000000001 cancel-in-progress=false ")"
check "  so a second scheduled run at the same commit is another group" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000002)" "group=ci-schedule-46000000002 cancel-in-progress=false ")"

echo "case: two-build dispatches share a group only with the same ref and previous build"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/feature; do
  check "$ref without a previous build keeps its group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --sha "$old")" "group=ci-$ref cancel-in-progress=true ")"
  check "$ref with an empty previous build keeps its group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --input two-builds-previous=)" "group=ci-$ref cancel-in-progress=true ")"
  for sha in "$old" "$new"; do
    check "$ref with previous $old at $sha uses the same separate group" \
      "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --sha "$sha" --input two-builds-previous="$old")" "group=ci-$ref-$old cancel-in-progress=true ")"
  done
  check "$ref with another previous build uses another group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --input two-builds-previous="$new")" "group=ci-$ref-$new cancel-in-progress=true ")"
done
check "a dispatch of main that names a previous build, which the scope step refuses, is a group of its own at its commit, never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old" --input two-builds-previous="$new")" "group=ci-$old-$new cancel-in-progress=false ")"
broken=$(copy_with "$work/concurrency-no-previous" ci.yaml "}}\${{ inputs.two-builds-previous && '-' || '' }}\${{ inputs.two-builds-previous }}" '}}')
check "a group that reads no previous build fails it: a tag's two-build run and one beside another release then share the tag's group" \
  "$(is "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$new")" "group=ci-refs/tags/legion-envoy-v1.2.3 cancel-in-progress=true ")"

echo "case: a scope step that reads no main fails the dispatch-of-main case"
broken=$(copy_with "$work/scope-no-main" ci-scope.sh '[ "$IS_MAIN" = true ] || ' '')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "a dispatch of main then selects nothing" "$(is "$(on_of "$got")" "")"

echo "case: a scope step without its schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/scope-no-schedule" ci-scope.sh $'\n[ "$GITHUB_EVENT_NAME" != schedule ] || v=true' '')
got=$(outputs_of "$broken" --event schedule --verdicts false)
check "a scheduled run then selects nothing" "$(is "$(on_of "$got")" "")"

echo "case: a scope step that reads no branch test fails the tag case"
broken=$(copy_with "$work/scope-no-branch" ci-scope.sh ' || [[ $GITHUB_REF != refs/heads/* ]]' '')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/main --verdicts false)
check "a dispatch of a tag named main then selects nothing" "$(is "$(on_of "$got")" "")"

echo "case: a scope step that writes every_job=false fails the branch case"
# 'false' is a non-empty string, which an expression reads as true, so every output would turn on.
broken=$(copy_with "$work/scope-writes-false" ci-scope.sh '&& v=true || v=' '&& v=true || v=false')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "a dispatch of a branch then selects every job" "$(is "$(off_of "$got")" "")"
got=$(outputs_of "$broken" --event pull_request --verdicts false)
check "  and so does a pull request with every filter saying no" "$(is "$(on_of "$got" | grep -c typecheck)" 1)"

echo "case: an output that lost its filter fails the all-filters case, which equality alone misses"
broken=$(copy_with "$work/output-no-filter" ci.yaml "typecheck: \${{ steps.scope.outputs.every_job && 'true' || steps.filter.outputs.typecheck }}" "typecheck: \${{ steps.scope.outputs.every_job }}")
dispatched=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts true)
check "every filter true: the branch then leaves exactly typecheck off" "$(is "$(off_of "$dispatched")" "typecheck ")"
check "  while a merge group leaves it off too, so the two still agree" \
  "$(is "$(selecting "$dispatched")" "$(selecting "$(outputs_of "$broken" --event merge_group --verdicts true)")")"

echo "case: an output still forced on every dispatch fails the branch case"
broken=$(copy_with "$work/output-every-dispatch" ci.yaml "typecheck: \${{ steps.scope.outputs.every_job" "typecheck: \${{ github.event_name == 'workflow_dispatch'")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "a dispatch of a branch then selects exactly typecheck" "$(is "$(on_of "$got")" "typecheck ")"
check "  which a merge group with the same verdicts does not" \
  "$(is "$(on_of "$(outputs_of "$broken" --event merge_group --verdicts false)")" "")"

echo "case: a cancel key without the dispatch arm fails the branch case"
broken=$(copy_with "$work/no-dispatch-key" ci.yaml "github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && github.ref || " "")
check "a dispatch of a branch then keys on its commit" \
  "$(contains "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "^group=ci-$old ")"

echo "case: a cancel key without the schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/no-schedule-key" ci.yaml "github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || " "")
check "a scheduled run then keys on its commit, the group a dispatch of main at that commit joins" \
  "$(is "$(concurrency_of "$broken" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-$old cancel-in-progress=false ")"

echo "case: a generation step handed no merge base fails the branch and pull-request cases"
# The generation step's own line: the restore of the base's cached filters names the same
# expression in its `if:` and its key.
broken=$(copy_with "$work/no-merge-base" ci.yaml \
  'CI_FILTERS_BASE: ${{ github.event.merge_group.base_sha || steps.base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.merge_group.base_sha }}')
check "a dispatch of a branch then hands the generation no base" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=")"
check "  nor does a pull request" \
  "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=")"
check "  while a merge group still hands its own" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base")" "filters-base=$merge_base")"

echo "case: a generation step that reads the pull request event's base fails the pull-request case"
broken=$(copy_with "$work/event-base" ci.yaml \
  'CI_FILTERS_BASE: ${{ github.event.merge_group.base_sha || steps.base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.merge_group.base_sha || github.event.pull_request.base.sha || steps.base.outputs.sha }}')
check "a pull request then hands the generation the event's older base" \
  "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=$event_base")"

echo "case: a base step that runs on no pull request fails the pull-request case"
broken=$(copy_with "$work/base-no-pull-request" ci.yaml \
  "if: \${{ github.event_name == 'pull_request' || github.event_name == 'pull_request_review' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job) }}" \
  "if: \${{ github.event_name == 'pull_request_review' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job) }}")
check "a pull request then hands the generation no base" \
  "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=")"

echo "case: a base step that runs on no approval's run fails the approval case"
broken=$(copy_with "$work/base-no-review" ci.yaml \
  "if: \${{ github.event_name == 'pull_request' || github.event_name == 'pull_request_review' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job) }}" \
  "if: \${{ github.event_name == 'pull_request' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job) }}")
check "an approval's run then hands the generation no base" \
  "$(is "$(generate_step_of "$broken" --event pull_request_review --base "$merge_base" --pull-base "$event_base")" "filters-base=")"

echo "case: a base step that runs on every dispatch fails the dispatch-of-main case"
# A dispatch of main selects every job and needs no base. edited-migrations-base.sh exits 2 on one
# that names no migration-base, which would fail the changes job of such a dispatch.
broken=$(copy_with "$work/base-every-dispatch" ci.yaml "github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job" \
  "github.event_name == 'workflow_dispatch'")
check "a dispatch of main then runs the base step" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "filters-base=$merge_base")"

echo "case: a base step that hands the script no MIGRATION_BASE fails the named-base case"
broken=$(copy_with "$work/base-no-migration-base" ci.yaml \
  $'        env:\n          MIGRATION_BASE: ${{ inputs.migration-base }}\n' '')
check "a dispatch of a branch that names a migration-base then hands the generation the merge base instead" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input migration-base="$named" --base "$merge_base")" "filters-base=$merge_base")"

echo "case: a filter step whose base is main on every dispatch fails the named-base case"
broken=$(copy_with "$work/filter-base-main" ci.yaml \
  "base: \${{ github.event_name == 'workflow_dispatch' && (inputs.migration-base || 'main') || '' }}" \
  "base: \${{ github.event_name == 'workflow_dispatch' && 'main' || '' }}")
check "a dispatch of a branch that names a migration-base then diffs with main, fetching history to find the merge base" \
  "$(is "$(filter_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --sha "$old" --input migration-base="$named")" "runs=true base=main ref=$old ")"

echo "case: a generation step that starts before the base step is handed no merge base"
# The runner evaluates a step's env: when that step starts, over the outputs of the steps before it
# alone. In this copy the base step comes after the generation step, so on a dispatch of a branch
# the generation starts while steps.base.outputs.sha is still unwritten, and is handed no base,
# though the base step runs later. A reader that evaluated the env after every step had run would
# hand it the merge base here as in ci.yaml's own order; this case fails that reader.
base_step=$(cat <<'YAML'
      # why: .github/ci-notes/ci.md#the-commit-a-change-is-measured-against
      - name: Find the commit this run's change is measured against
        id: base
        if: ${{ github.event_name == 'pull_request' || github.event_name == 'pull_request_review' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job) }}
        timeout-minutes: 3
        env:
          MIGRATION_BASE: ${{ inputs.migration-base }}
        run: |
          sha=$(.github/scripts/edited-migrations-base.sh)
          echo "sha=$sha" >> "$GITHUB_OUTPUT"
YAML
)
generate_run='        run: .github/scripts/ci-filters-generate.sh "$RUNNER_TEMP/ci-filters.yaml"'
broken=$(copy_with "$work/base-after-generation" ci.yaml "$base_step"$'\n' "" \
  "$generate_run"$'\n' "$generate_run"$'\n'"$base_step"$'\n')
check "ci.yaml's order: a dispatch of a branch hands the generation the merge base" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=$merge_base")"
check "the base step after the generation: a dispatch of a branch hands it no base" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=")"
check "  while a merge group, whose base no step writes, still hands its own" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base")" "filters-base=$merge_base")"

echo "case: an expression this reader does not model is refused, never read as false"
mkdir -p "$work/.github/workflows"
printf 'f: []\n' > "$work/filters.yaml"
cat > "$work/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ github.actor == 'someone' && 'true' || 'false' }}
YAML
set +e
err=$("$script_dir/ci_router_outputs.py" "$work/.github/workflows/ci.yaml" --filters "$work/filters.yaml" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names the output and the context" "$(contains "$err" 'output x: context github.actor is outside the modelled contexts')"

echo "case: format() writes its values in, reads a doubled brace as one, and refuses a brace it cannot read"
mkdir -p "$work/format/.github/workflows" "$work/format-brace/.github/workflows"
cat > "$work/format/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ format('{{{0}}}-{1}-{0}', github.event_name, 2) }}
YAML
check "each value written in, each doubled brace one brace" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$work/format/.github/workflows/ci.yaml" --filters "$work/filters.yaml" --event schedule)" "x={schedule}-2-schedule")"
cat > "$work/format-brace/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ format('{0}-{1}', github.event_name) }}
YAML
set +e
err=$("$script_dir/ci_router_outputs.py" "$work/format-brace/.github/workflows/ci.yaml" --filters "$work/filters.yaml" --event schedule 2>&1 >/dev/null)
status=$?
set -e
check "a number past the values given exits 2" "$(is "$status" 2)"
check "  naming the output and the brace" "$(contains "$err" "output x: format of '{0}-{1}' holds '{1}'")"

# steps_of <workflow> <argument>...: each step of the test job gated on what the changes job hands
# it, as `step=true|false`, sorted, for one event and set of verdicts (ci_router_outputs.py
# --steps), the filter names read from the computed filters; steps <argument>... reads this
# repository's own ci.yaml and ci-job-test.yaml.
steps_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --steps test "$@" | sort
}
steps() { steps_of "$repo/.github/workflows/ci.yaml" "$@"; }
# running <steps text>: the steps that run, one per line.
running() { sed -n 's/=true$//p' <<<"$1"; }

# The test job's harness steps read their gates out of one output, the paths filter's own list
# of the filters that matched (.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates). The
# cases below read each step's `if:` through the `with:` that ci.yaml's calling job passes, as
# GitHub would, so a list that skipped a matched harness, or ran an unmatched one, fails here by
# step name.
echo "case: the test job's step gates are read out of the one list"
none=$(steps --event pull_request --verdicts false --verdict test=true)
gated=$(grep -c . <<<"$none" || true)
# Each step of the test job whose `if:` names the list in any spelling, once per filter its
# quoted `contains` terms name (the step that fetches the computed filters names two), read from
# ci-job-test.yaml's text and not by the evaluator under test, so a step the evaluator passed over
# fails the count below by name.
gates_of_text=$(python3 -c '
import re, sys, yaml
jobs = yaml.safe_load(open(sys.argv[1]))["jobs"]
for step in jobs["test"].get("steps") or []:
    condition = str(step.get("if", ""))
    if re.search(r"matched[_-]filters", condition, re.I):
        for name in re.findall(r"\x27\"([A-Za-z0-9_-]+)\"\x27", condition) or ["?"]:
            print(step["name"] + "\t" + name)
' "$repo/.github/workflows/ci-job-test.yaml")
gated_of_text=$(cut -f1 <<<"$gates_of_text" | sort -u | grep -c . || true)
check "it finds every step whose if: names the list ($gated_of_text)" "$(is "$gated" "$gated_of_text")"
check "each of them names a filter" "$(is "$(grep -c $'\t?$' <<<"$gates_of_text" || true)" 0)"
check "with no step's filter matched, none of them runs" "$(is "$(running "$none")" "")"

echo "case: each filter, matched alone, runs exactly the steps it gates"
# Every filter of the list, one at a time: the steps that run must be the steps whose `if:` names
# that filter, so a step that runs on no match (a `!` before its `contains`) or never (an `&&
# false` after it) fails here by name.
wrong=""
while IFS= read -r filter; do
  want=$(awk -F'\t' -v f="$filter" '$2 == f { print $1 }' <<<"$gates_of_text" | sort)
  got=$(running "$(steps --event pull_request --verdicts false --verdict test=true --verdict "$filter=true")")
  [ "$got" = "$want" ] || wrong+="$filter: ran [${got//$'\n'/, }] where [${want//$'\n'/, }]; "
done < <(cut -f2 <<<"$gates_of_text" | sort -u)
check "all $(cut -f2 <<<"$gates_of_text" | sort -u | grep -c .) filters run their own steps and no other" "$(is "$wrong" "")"

echo "case: the step that fetches the computed filters runs for either harness that reads them"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict check_ci_filters_test=true)
check "check_ci_filters_test matched: the fetch runs" \
  "$(is "$(running "$got" | grep -cx "Fetch the filters the changes job selected this run's jobs by" || true)" 1)"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict ci_router_outputs_test=true)
check "ci_router_outputs_test matched: the fetch runs" \
  "$(is "$(running "$got" | grep -cx "Fetch the filters the changes job selected this run's jobs by" || true)" 1)"

echo "case: a harness whose filter matched runs, and one whose filter did not is skipped"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict release_push_test=true)
check "release_push_test matched: its step alone runs" "$(is "$(running "$got")" "Test release scripts")"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict ci_tools_test=true)
check "ci_tools_test matched: its step alone runs" "$(is "$(running "$got")" "Test the tool fetch helper")"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict mirror_ci_tools_test=true)
check "mirror_ci_tools_test matched: its step alone runs, not ci_tools_test's, whose name its own holds" \
  "$(is "$(running "$got")" "Test the tool copy filler")"

echo "case: every gated step runs on a run that selects every job and when changes did not succeed"
got=$(steps --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "a dispatch of main runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(steps --event workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false)
check "a dispatch of a branch given every-job runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(steps --event schedule --verdicts false)
check "a scheduled run runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(steps --event pull_request --verdicts false --changes-result failure)
check "a run whose changes failed runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"

# A dispatch of a branch runs its filter step over its diff with its merge base with main
# (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job),
# so the list it hands on is that step's, as a merge group's is; every run that selects every job
# skips the step and hands on `all`.
echo "case: a dispatch of a branch hands on the filter step's list; a dispatch of main, a tag, every-job and a scheduled run hand on all"
two=(--verdicts false --verdict test=true --verdict release_push_test=true --verdict ci_tools_test=true)
got=$(outputs --event workflow_dispatch --ref refs/heads/feature "${two[@]}")
queued=$(outputs --event merge_group "${two[@]}")
check "a dispatch of a branch: the list a merge group with the same verdicts hands on" \
  "$(is "$(value "$got" matched_filters)" "$(value "$queued" matched_filters)")"
check "  which names the filters that matched, test, release_push_test and ci_tools_test" \
  "$(is "$(python3 -c 'import json, sys; print(" ".join(sorted(json.loads(sys.argv[1]))))' "$(value "$got" matched_filters)")" \
    "ci_tools_test release_push_test test")"
got=$(steps --event workflow_dispatch --ref refs/heads/feature --verdicts false --verdict test=true --verdict release_push_test=true)
check "  and the test job runs that filter's step alone" "$(is "$(running "$got")" "Test release scripts")"
check "a dispatch of main: all" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/main "${two[@]}")" matched_filters)" all)"
check "a dispatch of a branch given every-job: all" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=true "${two[@]}")" matched_filters)" all)"
check "a dispatch of a tag: all" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/tags/v1 "${two[@]}")" matched_filters)" all)"
check "a scheduled run: all" \
  "$(is "$(value "$(outputs --event schedule "${two[@]}")" matched_filters)" all)"

echo "case: a step whose list read drops its quotes runs on a filter whose name holds its own"
broken=$(copy_with "$work/no-quotes" ci-job-test.yaml "contains(inputs.matched-filters, '\"ci_tools_test\"')" \
  "contains(inputs.matched-filters, 'ci_tools_test')")
got=$(steps_of "$broken" --event pull_request --verdicts false --verdict test=true --verdict mirror_ci_tools_test=true)
check "ci_tools_test's step runs on mirror_ci_tools_test alone" \
  "$(is "$(running "$got" | grep -cx 'Test the tool fetch helper' || true)" 1)"

echo "case: a step whose list read names another filter is skipped when its own matched"
broken=$(copy_with "$work/misnamed" ci-job-test.yaml "'\"release_push_test\"'" "'\"release_push_tset\"'")
got=$(steps_of "$broken" --event pull_request --verdicts false --verdict test=true --verdict release_push_test=true)
check "Test release scripts stays skipped" "$(is "$(running "$got")" "")"

echo "case: tooling-checks, the file's other caller, runs its guides step on guide_layout alone"
# The file holds one job per caller, each `if: inputs.job == '<id>'`: each caller is read for its
# own job's steps, and the test job's harness gates are none of tooling-checks'.
tooling=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" --filters "$filters" --steps tooling-checks \
  --event pull_request --verdicts false --verdict tooling_checks=true | sort)
check "it reads one gated step" "$(is "$(grep -c . <<<"$tooling")" 1)"
check "skipped when guide_layout did not match" "$(is "$(running "$tooling")" "")"
tooling=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" --filters "$filters" --steps tooling-checks \
  --event pull_request --verdicts false --verdict tooling_checks=true --verdict guide_layout=true | sort)
check "and run when it did" "$(is "$(running "$tooling")" "Check the guides' semantic line breaks")"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict guide_layout=true)
check "while the test job runs none of its harnesses on guide_layout" "$(is "$(running "$got")" "")"

echo "case: envoy-refill, whose job of the shared file restates its legs behind !cancelled(), is read"
# ci-job-envoy-e2e-local.yaml runs envoy-refill-legs and envoy-refill under the caller
# envoy-refill, the second behind `${{ !cancelled() && inputs.job == 'envoy-refill' }}` so it runs
# after a leg that failed. The reader evaluates that as for a run nobody cancelled, and no step of
# the file is gated on what the changes job hands it, so each caller reads none, and neither is
# refused.
for caller in envoy-refill envoy-e2e-local; do
  set +e
  refill=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" --filters "$filters" --steps "$caller" \
    --event pull_request --verdicts false --verdict envoy_refill=true --verdict envoy_e2e_local=true 2>&1)
  status=$?
  set -e
  check "$caller: the file is read" "$(is "$status" 0)"
  check "$caller: and gates no step" "$(is "$refill" "")"
done

echo "case: a list that is not all on a run that selects every job skips every step it gates there"
broken=$(copy_with "$work/no-all" ci.yaml "steps.scope.outputs.every_job && 'all'" "steps.scope.outputs.every_job && '[]'")
got=$(steps_of "$broken" --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "a dispatch of main then runs none of them" "$(is "$(running "$got")" "")"

echo "case: a list still all on every dispatch fails the branch case"
# The term before the every-job one: a dispatch of a branch would run every harness its diff
# does not reach, where the merge group runs only those it reaches.
broken=$(copy_with "$work/list-every-dispatch" ci.yaml "matched_filters: \${{ steps.scope.outputs.every_job && 'all'" \
  "matched_filters: \${{ github.event_name == 'workflow_dispatch' && 'all'")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature "${two[@]}")
check "a dispatch of a branch then hands on all" "$(is "$(value "$got" matched_filters)" all)"
got=$(steps_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false --verdict test=true --verdict release_push_test=true)
check "  and runs all $gated gated steps, not its filter's alone" "$(is "$(running "$got" | grep -c . || true)" "$gated")"

# When the filters cannot be computed, ci-filters-generate.sh hands the paths filter a fallback
# file whose every filter is '**', named from the changes job's outputs. No step's filter read out
# of the list is among them, so the list must be `all` there, which the script's every_filter output
# makes it. The fallback here is the real script's, over this repository's ci.yaml, in a tree whose
# check-ci-filters.sh fails on purpose, as one whose go cannot run does.
fallback_tree="$work/fallback-tree"
mkdir -p "$fallback_tree/.github/scripts" "$fallback_tree/.github/workflows"
cp "$script_dir/ci-filters-generate.sh" "$fallback_tree/.github/scripts/"
printf '#!/bin/sh\necho "check-ci-filters.sh: failing on purpose" >&2\nexit 1\n' > "$fallback_tree/.github/scripts/check-ci-filters.sh"
chmod +x "$fallback_tree/.github/scripts/check-ci-filters.sh"
cp "$repo/.github/workflows/ci.yaml" "$fallback_tree/.github/workflows/ci.yaml"
: > "$work/fallback.out"
GITHUB_OUTPUT="$work/fallback.out" CI_FILTERS_BASE='' \
  "$fallback_tree/.github/scripts/ci-filters-generate.sh" "$work/fallback.yaml" >/dev/null 2>&1 || true
# fallen <workflow> <argument>...: steps_of over the fallback file and the outputs the script wrote.
fallen() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$work/fallback.yaml" \
    --step-outputs generate="$work/fallback.out" "$@" | sort
}

echo "case: on a merge group whose filters fell open, every step gated on the list runs"
check "the script wrote a fail-open file" "$(contains "$(head -1 "$work/fallback.yaml")" '^# FAIL-OPEN: ')"
check "it holds no filter named changes, under which the paths filter writes no list" \
  "$(is "$(grep -c '^changes:$' "$work/fallback.yaml" || true)" 0)"
check "and its step output says so" "$(is "$(cat "$work/fallback.out")" "every_filter=true")"
got=$(fallen "$repo/.github/workflows/ci.yaml" --event merge_group)
check "the list is all" "$(is "$(value "$got" matched_filters)" all)"
check "the test job is selected" "$(is "$(value "$got" test)" true)"
got=$(fallen "$repo/.github/workflows/ci.yaml" --event merge_group --steps test)
check "the test job runs all $gated of its gated steps" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(fallen "$repo/.github/workflows/ci.yaml" --event merge_group --steps tooling-checks)
check "and tooling-checks its guides step" "$(is "$(running "$got")" "Check the guides' semantic line breaks")"
got=$(fallen "$repo/.github/workflows/ci.yaml" --event workflow_dispatch --ref refs/heads/feature --steps test)
check "and so does a dispatch of a branch whose filters fell open" "$(is "$(running "$got" | grep -c . || true)" "$gated")"

echo "case: a list that reads no fall-open term skips every step it gates on a fallback file"
broken=$(copy_with "$work/no-fall-open" ci.yaml " || steps.generate.outputs.every_filter == 'true' && 'all'" "")
got=$(fallen "$broken" --event merge_group --steps test)
check "none of them runs" "$(is "$(running "$got")" "")"

echo "case: an approval's run evaluates every output"
# The comparisons below diff two lists; two empty lists would compare equal, so this reads the
# review run's list on its own first.
review_lines=$(outputs --event pull_request_review | wc -l)
check "as many outputs as a merge group's" \
  "$(is "$review_lines" "$(outputs --event merge_group | wc -l)")"
check "and more than fifty" "$(is "$((review_lines > 50))" 1)"

# verdicts_half <0|1>: a --verdict argument for every filter of the computed filters, every
# other one true (starting at the first for 0, the second for 1), so the comparisons below cover
# each filter both ways.
verdicts_half() {
  local at=0 name
  for name in "${names[@]}"; do
    if [ $(((at + $1) % 2)) -eq 0 ]; then echo "--verdict $name=true"; else echo "--verdict $name=false"; fi
    at=$((at + 1))
  done
}
# review_differs <workflow> <argument>...: each output a pull_request_review run, the event
# .github/workflows/large-pr-lanes.yaml calls ci.yaml under, holds differently from a merge
# group with the same paths verdicts, as the review run's `name=value`, on one line.
review_differs() {
  local workflow=$1
  shift
  { diff <(outputs_of "$workflow" --event pull_request_review "$@") \
    <(outputs_of "$workflow" --event merge_group "$@") || true; } | sed -n 's/^< //p' | tr '\n' ' '
}

echo "case: an approval's run selects, value for value, what a merge group selects"
# .github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head: the
# approval-time run of a large pull request is ci.yaml called on pull_request_review, and it
# must run exactly the slow suites the change's paths select, beside every fast job.
check "every filter yes" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" --verdicts true)" "")"
check "every filter no" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" --verdicts false)" "")"
mapfile -t half0 < <(verdicts_half 0)
mapfile -t half1 < <(verdicts_half 1)
check "the halves name every filter" "$(is "$((${#half0[@]} > 50))" 1)"
# shellcheck disable=SC2068 # each element is `--verdict name=value`, split on purpose
check "every other filter yes" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" ${half0[@]})" "")"
# shellcheck disable=SC2068 # as above
check "the other half yes" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" ${half1[@]})" "")"
got=$(outputs --event pull_request_review --verdicts false --verdict "${held[0]}=true")
check "one slow suite's paths alone turn on that suite" "$(is "$(value "$got" "${held[0]}")" true)"
check "and no other slow suite" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" false --event pull_request_review --verdicts false --verdict "${held[0]}=true" | tr '\n' ' ')" "${held[0]} ")"
check "full-ci on the pull request turns on no suite its paths did not select" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" false --event pull_request_review --verdicts false --label full-ci | tr '\n' ' ')" "")"

echo "case: an output whose event term admits only the merge group fails the approval case"
broken=$(copy_with "$work/merge-group-only" ci.yaml \
  "(github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'full-ci') || contains(github.event.pull_request.labels.*.name, 'lane:pi_legion'))" \
  "(github.event_name == 'merge_group' || contains(github.event.pull_request.labels.*.name, 'full-ci') || contains(github.event.pull_request.labels.*.name, 'lane:pi_legion'))")
check "the copy differs from ci.yaml" "$(is "$(cmp -s "$broken" "$repo/.github/workflows/ci.yaml" && echo same)" "")"
check "a merge group still turns it on" "$(is "$(not_value "$broken" true --event merge_group | tr '\n' ' ')" "")"
check "an approval's run differs from the merge group's on exactly pi_legion" \
  "$(is "$(review_differs "$broken" --verdicts true)" "pi_legion=false ")"

# The statement step's widened lines, read from files ci-filters-generate.sh itself wrote: the
# fail-open file above, and two runs of the real script below, one over a base it cannot read and
# one over a base whose filters differ in envoy_go_race. A change to the words the script writes
# then changes what these cases feed lane-verdicts.py, which names an unknown first line an error.
echo "case: a filter the generator widened is named as widened, never as paths that matched"
statement_of "$ci_yaml" merge_group --filters-file "$work/fallback.yaml"
check "filters that fell open (the generator's fail-open file): the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  and all ${#held[@]} say their filter was widened" \
  "$(is "$(lines_with ': runs on this merge_group run: its filter was widened to every path')" "${#held[@]}")"

echo "case: an engine that does not import still has its fail-open file read, and its header is refused"
# The fail-open file is what the generator writes when the filter engine fails, and then the
# engine may not import. The script reads that line without it, and imports the engine only to
# check a computed header, which it then refuses rather than trusts.
# import_error <dir>: `import ci_filter_coverage` run from <dir>: empty when it imports, else its
# failure as lane-verdicts.py names it, `<type>: <message>`, whose message a SyntaxError ends with
# the file and line it names.
import_error() {
  (cd "$1" && python3 -c '
try:
    import ci_filter_coverage
except Exception as error:
    print(f"{type(error).__name__}: {error}")')
}
engine="$work/engine-does-not-import"
mkdir -p "$engine/.github/workflows" "$engine/.github/scripts"
cp "$repo/.github/workflows/ci.yaml" "$engine/.github/workflows/"
# The changes job's scope step runs the ci-scope.sh of the tree that holds the workflow.
cp "$repo/.github/scripts/ci-scope.sh" "$engine/.github/scripts/"
cp "${verdicts_modules[@]/#/$script_dir/}" "$engine/.github/scripts/"
# The copy imports before the break is planted, so a module verdicts_modules leaves out fails
# here, by name, rather than as the break.
fresh=$(import_error "$engine/.github/scripts")
check "the fresh copy imports ci_filter_coverage${fresh:+ (it fails: $fresh)}" "$(is "$fresh" "")"
printf '\ndef broken(:\n' >> "$engine/.github/scripts/go_build_tags.py"
check "the copied engine does not import" \
  "$(contains "$(import_error "$engine/.github/scripts")" '^SyntaxError: .*(go_build_tags\.py, line ')"
statement_of "$engine/.github/workflows/ci.yaml" merge_group --filters-file "$work/fallback.yaml"
check "  on its fail-open file the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  and all ${#held[@]} say their filter was widened" \
  "$(is "$(lines_with ': runs on this merge_group run: its filter was widened to every path')" "${#held[@]}")"
statement_of "$engine/.github/workflows/ci.yaml" pull_request
check "  on the computed header, which it cannot check, the script exits 1" "$(is "$said_status" 1)"
check "  with one ::error:: naming the import" \
  "$(is "$(grep -c '^::error::lane-verdicts.py: .*importing ci_filter_coverage failed (SyntaxError' <<<"$said" || true)" 1)"
check "  no suite's line says its paths matched" "$(is "$(lines_with 'its paths matched and')" 0)"
check "  and all ${#held[@]} say the widening is UNKNOWN" \
  "$(is "$(lines_with 'whether that filter was widened to every path is UNKNOWN')" "${#held[@]}")"

# generated_tree <dir>: a tree holding the real ci-filters-generate.sh and ci.yaml, whose
# check-ci-filters.sh writes this run's computed filters, so the script goes on to read its base.
generated_tree() {
  mkdir -p "$1/.github/scripts" "$1/.github/workflows"
  cp "$script_dir/ci-filters-generate.sh" "$1/.github/scripts/"
  cp "$repo/.github/workflows/ci.yaml" "$1/.github/workflows/ci.yaml"
  printf '#!/bin/sh\ncp "%s" "$2" && : > "$2.inputs"\n' "$filters" > "$1/.github/scripts/check-ci-filters.sh"
  chmod +x "$1/.github/scripts/check-ci-filters.sh"
}
generated_tree "$work/forced-all-tree"
# No repository at all, so the base commit can be neither read nor fetched.
GIT_DIR="$work/no-such-repository" GITHUB_OUTPUT="$work/forced-all.out" GITHUB_STEP_SUMMARY= \
  CI_FILTERS_BASE=0123456789abcdef0123456789abcdef01234567 \
  "$work/forced-all-tree/.github/scripts/ci-filters-generate.sh" "$work/forced-all.yaml" >/dev/null 2>&1 || true
check "the script wrote an every-filter FORCED file for a base it cannot read" \
  "$(contains "$(head -1 "$work/forced-all.yaml")" '^# FORCED: every filter matches every path: the base commit 0123456789abcdef0123456789abcdef01234567 cannot be read')"
statement_of "$ci_yaml" pull_request --filters-file "$work/forced-all.yaml"
check "  on it the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  and all ${#held[@]} say their filter was widened and that they do not run on this head" \
  "$(is "$(lines_with ': does not run on this head: its filter was widened to every path')" "${#held[@]}")"

generated_tree "$work/forced-names-tree"
printf '{}\n' > "$work/forced-names-tree/package.json"
gt() { git -C "$work/forced-names-tree" -c user.name=t -c user.email=t@example.com -c commit.gpgsign=false "$@"; }
gt init -q
gt add -A
gt commit -q -m base
forced_base=$(gt rev-parse HEAD)
printf '{"changed": true}\n' > "$work/forced-names-tree/package.json"
gt commit -q -am "a change to a file the filters are computed with"
# The base tree's filters as a push of the base computed them: this run's, with envoy_go_race moved.
mkdir -p "$work/forced-names-base"
echo "$forced_base" > "$work/forced-names-base/commit"
python3 -c '
import sys, yaml
filters = yaml.safe_load(open(sys.argv[1]))
filters["envoy_go_race"] = list(filters["envoy_go_race"]) + ["packages/no-such-package/**"]
yaml.safe_dump(filters, open(sys.argv[2], "w"))' "$filters" "$work/forced-names-base/ci-filters.yaml"
GITHUB_OUTPUT="$work/forced-names.out" GITHUB_STEP_SUMMARY= CI_FILTERS_BASE="$forced_base" CI_FILTERS_BASE_COMPUTED="$work/forced-names-base" \
  "$work/forced-names-tree/.github/scripts/ci-filters-generate.sh" "$work/forced-names.yaml" >/dev/null 2>&1 || true
check "the script wrote a FORCED file naming envoy_go_race, whose base differs" \
  "$(is "$(head -1 "$work/forced-names.yaml")" "# FORCED: envoy_go_race differ from the base tree's filters, so each matches every path.")"
statement_of "$ci_yaml" pull_request --filters-file "$work/forced-names.yaml"
check "  on it the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  the race suite's line says its filter was widened" \
  "$(contains "$said" '^envoy-go-race: does not run on this head: its filter was widened to every path')"
check "  and the other $((${#held[@]} - 1)) say their paths matched" "$(is "$(lines_with ': does not run on this head: its paths matched')" "$((${#held[@]} - 1))")"

summary "ci.yaml's changes outputs turn on what full-ci, the lane labels and a dispatch's ref and diff name, the statement step says what decided each slow suite, its filter generation is measured against each diff's base, its cancel key cancels only a branch's older dispatch, and the test job's steps run on what their filters name"
