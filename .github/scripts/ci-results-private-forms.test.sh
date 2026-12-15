#!/usr/bin/env bash
# Tests for ci-results-private-forms.sh, which checks CI_RESULTS_CONFIG, the one repository secret
# of the push workflow that reports CI results, and prints the forms of its nine values that the
# workflow masks and the outputs it sets. The log of a run of this public repository is public, so
# a value the script printed, or a part of one that jq printed in an error, would be public too.
#
# Each case runs the script in one mode on one text of CI_RESULTS_CONFIG, with its stdout and its
# stderr captured apart: stdout must be exactly the lines the case names, each ending in a line
# feed (nothing where it names none), stderr must be empty, and neither stream may hold the mark
# `planted-`, which starts each planted text and is its first 8 characters, nor the first 8 digits
# of the planted number. Each planted text is `planted-` and 16 random hex digits, made at each
# run. A case prints one line, and under a failed one a line for each fault: each line stdout
# lacks, each line it holds beyond them, the exit status, what stderr held. Two jq controls first
# show that jq, where the test runs, prints a part of a value in its error for a value it cannot
# iterate and for one whose type it cannot test, which is what the cases that plant a value would
# see if the script let jq fail. The values are placeholders, never a deployment's.
#
# Run from anywhere: .github/scripts/ci-results-private-forms.test.sh
# CI runs it as //.github/scripts:ci_results_private_forms_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

forms_script="$script_dir/ci-results-private-forms.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# planted: a planted text, `planted-` and 16 random hex digits.
planted() { printf 'planted-%s' "$(od -An -tx1 -N8 /dev/urandom | tr -d ' \n')"; }
# The planted number: 1 and 15 random digits, 16 digits and below 2^53, so each jq holds it exactly
# and a cut error prints its first 8 digits as written.
read -r low high < <(od -An -tu4 -N8 /dev/urandom)
number=$(printf '1%06d%09d' "$((low % 1000000))" "$((high % 1000000000))")
number_mark=${number:0:8}

# The object of placeholders the plan names, with its two members tailnet_schedule_client_id and
# tailnet_schedule_audience.
placeholder='{"tailnet_client_id":"example-client","tailnet_audience":"example.com/tailnet/ci","tailnet_tag":"tag:example","broker_audience":"example.com/agent-secrets/ci","dispatch_url":"https://dispatch.example-tailnet.ts.net/","broker_url":"https://secrets.example-tailnet.ts.net","project":"ACME","tailnet_schedule_client_id":"example-schedule-client","tailnet_schedule_audience":"example.com/tailnet/ci-schedule"}'

# What --forms prints for it.
forms=(
  "broker_audience domain example.com"
  "broker_audience encoded example.com%2Fagent-secrets%2Fci"
  "broker_audience value example.com/agent-secrets/ci"
  "broker_url host secrets.example-tailnet.ts.net"
  "broker_url suffix example-tailnet.ts.net"
  "broker_url value https://secrets.example-tailnet.ts.net"
  "dispatch_url host dispatch.example-tailnet.ts.net"
  "dispatch_url suffix example-tailnet.ts.net"
  "dispatch_url trimmed https://dispatch.example-tailnet.ts.net"
  "dispatch_url value https://dispatch.example-tailnet.ts.net/"
  "project value ACME"
  "tailnet_audience domain example.com"
  "tailnet_audience encoded example.com%2Ftailnet%2Fci"
  "tailnet_audience value example.com/tailnet/ci"
  "tailnet_client_id value example-client"
  "tailnet_schedule_audience domain example.com"
  "tailnet_schedule_audience encoded example.com%2Ftailnet%2Fci-schedule"
  "tailnet_schedule_audience value example.com/tailnet/ci-schedule"
  "tailnet_schedule_client_id value example-schedule-client"
  "tailnet_tag value tag:example"
)

# What --masks prints for it: the form of each line above, in the same order, each % as %25.
masks=(
  "::add-mask::example.com"
  "::add-mask::example.com%252Fagent-secrets%252Fci"
  "::add-mask::example.com/agent-secrets/ci"
  "::add-mask::secrets.example-tailnet.ts.net"
  "::add-mask::example-tailnet.ts.net"
  "::add-mask::https://secrets.example-tailnet.ts.net"
  "::add-mask::dispatch.example-tailnet.ts.net"
  "::add-mask::example-tailnet.ts.net"
  "::add-mask::https://dispatch.example-tailnet.ts.net"
  "::add-mask::https://dispatch.example-tailnet.ts.net/"
  "::add-mask::ACME"
  "::add-mask::example.com"
  "::add-mask::example.com%252Ftailnet%252Fci"
  "::add-mask::example.com/tailnet/ci"
  "::add-mask::example-client"
  "::add-mask::example.com"
  "::add-mask::example.com%252Ftailnet%252Fci-schedule"
  "::add-mask::example.com/tailnet/ci-schedule"
  "::add-mask::example-schedule-client"
  "::add-mask::tag:example"
)

# What --outputs prints for it.
outputs=(
  "tailnet_client_id=example-client"
  "tailnet_audience=example.com/tailnet/ci"
  "tailnet_tag=tag:example"
  "broker_audience=example.com/agent-secrets/ci"
  "dispatch_url=https://dispatch.example-tailnet.ts.net/"
  "broker_url=https://secrets.example-tailnet.ts.net"
  "project=ACME"
  "tailnet_schedule_client_id=example-schedule-client"
  "tailnet_schedule_audience=example.com/tailnet/ci-schedule"
)

usage="usage: ci-results-private-forms.sh --check|--forms|--masks|--outputs"
empty="CI_RESULTS_CONFIG is empty"
not_object="CI_RESULTS_CONFIG is not one JSON object"

# variant <jq argument>...: the placeholder object with jq's program applied, as one JSON text.
variant() { jq -c "$@" <<< "$placeholder"; }

# but <member>...: the lines of --forms above but those of the members named.
but() {
  local line member keep
  for line in "${forms[@]}"; do
    keep=yes
    for member in "$@"; do
      if [[ $line == "$member "* ]]; then keep=no; fi
    done
    if [ "$keep" = yes ]; then printf '%s\n' "$line"; fi
  done
}

# on <subject> [<text>]: the cases below run on that text of CI_RESULTS_CONFIG, or with it unset
# when no text is given; <subject> names the text in each case's line.
on() {
  subject=$1
  if [ "$#" -ge 2 ]; then
    config=$2
    config_set=yes
  else
    config=""
    config_set=no
  fi
}

# run <mode>: the script in <mode> ("" for no argument) on the text of `on`: its stdout in
# $work/out, its stderr in $work/err and its exit status in status.
run() {
  local args=()
  if [ -n "$1" ]; then args=("$1"); fi
  set +e
  if [ "$config_set" = yes ]; then
    CI_RESULTS_CONFIG=$config timeout 60 "$forms_script" "${args[@]}" > "$work/out" 2> "$work/err"
  else
    env -u CI_RESULTS_CONFIG timeout 60 "$forms_script" "${args[@]}" > "$work/out" 2> "$work/err"
  fi
  status=$?
  set -e
}

# compare <line>...: sets missing, the lines the last run's stdout lacks of those, and extra, the
# lines it holds beyond them; both are empty when stdout is exactly those lines, each ending in a
# line feed.
compare() {
  local line
  missing=()
  extra=()
  if [ "$#" -eq 0 ]; then : > "$work/want"; else printf '%s\n' "$@" > "$work/want"; fi
  if cmp -s "$work/want" "$work/out"; then return 0; fi
  while IFS= read -r line; do
    case $line in
      '< '*) missing+=("${line#< }") ;;
      '> '*) extra+=("${line#> }") ;;
    esac
  done < <(diff -a "$work/want" "$work/out" || true)
  if [ "${#missing[@]}" -eq 0 ] && [ "${#extra[@]}" -eq 0 ]; then
    extra=("(bytes that differ in no line diff shows)")
  fi
}

# expect <mode> <exit status> [<line>...]: one case: the script in <mode> on the text of `on` exits
# with that status, prints exactly those lines on stdout, writes nothing on stderr, and shows on
# neither stream `planted-` or the planted number's first 8 digits.
expect() {
  local mode=$1 want=$2 line said faults=()
  shift 2
  run "$mode"
  compare "$@"
  if [ "$status" != "$want" ]; then faults+=("it exited $status"); fi
  for line in "${missing[@]}"; do faults+=("stdout lacks: $line"); done
  for line in "${extra[@]}"; do faults+=("stdout also holds: $line"); done
  if [ -s "$work/err" ]; then faults+=("stderr holds: $(tr '\n' ' ' < "$work/err")"); fi
  if grep -qaF -e planted- -e "$number_mark" "$work/out" "$work/err"; then
    faults+=("a stream holds planted- or the planted number's first 8 digits")
  fi
  case $# in
    0) said="nothing" ;;
    1) said="only: $1" ;;
    *) said="exactly the $# lines named" ;;
  esac
  check "$subject: ${mode:-no mode} exits $want and prints $said" "$(is "${#faults[@]}" 0)"
  if [ "${#faults[@]}" -gt 0 ]; then printf '    %s\n' "${faults[@]}"; fi
}

# refuses <line> [<form line>...]: the four cases on the text of `on`: --check, --masks and
# --outputs each exit 1 and print only <line>, and --forms exits 0 and prints exactly the form
# lines given (nothing for none).
refuses() {
  local line=$1 mode
  shift
  for mode in --check --masks --outputs; do expect "$mode" 1 "$line"; done
  expect --forms 0 "$@"
}

# refuses_member <member> <why>: refuses, for a text that only that member's value spoils: the
# line names it, and --forms prints the lines above but that member's.
refuses_member() {
  local -a kept
  mapfile -t kept < <(but "$1")
  refuses "CI_RESULTS_CONFIG has no usable value for $1 ($2)" "${kept[@]}"
}

# control <what jq printed> <words for a miss> <words for a hit>: a control's check, which passes
# when jq printed `planted-`.
control() {
  if [[ $1 == *planted-* ]]; then
    check "control: $3" true
  else
    check "control: $2" false
  fi
}

# lacks_line <what> <extended regex>: a check that no line of the last run's stdout matches it.
lacks_line() {
  check "$subject: $1" "$(grep -qE -- "$2" "$work/out" && echo false || echo true)"
}

echo "case: the placeholder object"
on "the placeholder object" "$placeholder"
expect --check 0
expect --forms 0 "${forms[@]}"
expect --masks 0 "${masks[@]}"
expect --outputs 0 "${outputs[@]}"

echo "case: a mode the script does not have"
expect "" 2 "$usage"
expect --nope 2 "$usage"

echo "case: control: with broker_url set to \"\" the comparison names exactly the three broker_url lines --forms lacks"
on 'broker_url set to ""' "$(variant '.broker_url = ""')"
run --forms
compare "${forms[@]}"
lacks=$(printf '%s\n' "${missing[@]}")
echo "    lacks: ${lacks//$'\n'/; }"
check "control: compared with the 20 lines, --forms lacks exactly the three broker_url lines" \
  "$(is "$lacks" "$(printf '%s\n' "${forms[@]}" | grep '^broker_url ')")"
check "control: and holds no line beyond them" "$(is "${#extra[@]}" 0)"
refuses_member broker_url empty

echo "case: eight members, the placeholder object without project"
on "the object without project" "$(variant 'del(.project)')"
mapfile -t eight_values < <(jq -r '.[]' <<< "$config")
mapfile -t eight_forms < <(but project)
for mode in --check --masks --outputs; do
  expect "$mode" 1 "CI_RESULTS_CONFIG has no usable value for project (missing)"
  found=()
  for value in "${eight_values[@]}"; do
    if grep -qaF -e "$value" "$work/out" "$work/err"; then found+=("$value"); fi
  done
  check "$subject: grep -F finds none of the ${#eight_values[@]} values in what $mode printed" "$(is "${#found[@]}" 0)"
done
expect --forms 0 "${eight_forms[@]}"
unseen=()
for value in "${eight_values[@]}"; do
  if ! grep -qaF -e "$value" "$work/out"; then unseen+=("$value"); fi
done
check "control: the same grep -F finds each of the ${#eight_values[@]} values in what --forms printed" "$(is "${#unseen[@]}" 0)"

echo "case: a line break and a quote"
on "dispatch_url of two lines (a JSON \\n)" \
  "$(variant --arg v "https://dispatch.example-tailnet.ts.net/"$'\n'"$(planted)" '.dispatch_url = $v')"
refuses_member dispatch_url "two lines"
on "dispatch_url of two lines (a JSON \\r)" \
  "$(variant --arg v "https://dispatch.example-tailnet.ts.net/"$'\r'"$(planted)" '.dispatch_url = $v')"
refuses_member dispatch_url "two lines"
on "tailnet_tag holding a quote and a %" "$(variant '.tailnet_tag = "tag:ex\"ample%25"')"
mapfile -t quoted_forms < <(but tailnet_tag)
quoted_forms+=('tailnet_tag value tag:ex"ample%25')
# The mask of tailnet_tag's value is the last line, as its form line is.
quoted_masks=("${masks[@]:0:19}" '::add-mask::tag:ex"ample%2525')
quoted_outputs=("${outputs[@]}")
quoted_outputs[2]='tailnet_tag=tag:ex"ample%25'
expect --check 0
expect --forms 0 "${quoted_forms[@]}"
expect --masks 0 "${quoted_masks[@]}"
expect --outputs 0 "${quoted_outputs[@]}"

echo "case: an audience that is a URL has the forms of a URL and encoded, and no domain"
# broker_audience can hold the broker's URL. The text before its first / is the scheme alone,
# `https:`, whose mask would hide that text in every line of the log, so an audience whose value
# holds :// has the forms of dispatch_url and broker_url and encoded, which writes each : as %3A
# and each / as %2F. Its lines take the place of the placeholder's three broker_audience lines,
# which sort first as they do, and so do their masks.
mapfile -t rest_forms < <(but broker_audience)
rest_masks=("${masks[@]:3}")
url_outputs=("${outputs[@]}")
on "broker_audience set to a URL" "$(variant '.broker_audience = "https://secrets.example-tailnet.ts.net"')"
url_outputs[3]="broker_audience=https://secrets.example-tailnet.ts.net"
expect --check 0
expect --forms 0 \
  "broker_audience encoded https%3A%2F%2Fsecrets.example-tailnet.ts.net" \
  "broker_audience host secrets.example-tailnet.ts.net" \
  "broker_audience suffix example-tailnet.ts.net" \
  "broker_audience value https://secrets.example-tailnet.ts.net" \
  "${rest_forms[@]}"
lacks_line "no line of --forms has the form https:" '^[^ ]+ [^ ]+ https:$'
expect --masks 0 \
  "::add-mask::https%253A%252F%252Fsecrets.example-tailnet.ts.net" \
  "::add-mask::secrets.example-tailnet.ts.net" \
  "::add-mask::example-tailnet.ts.net" \
  "::add-mask::https://secrets.example-tailnet.ts.net" \
  "${rest_masks[@]}"
lacks_line "--masks prints no ::add-mask::https: line" '^::add-mask::https:$'
expect --outputs 0 "${url_outputs[@]}"
on "broker_audience set to a URL with a trailing /" \
  "$(variant '.broker_audience = "https://secrets.example-tailnet.ts.net/"')"
url_outputs[3]="broker_audience=https://secrets.example-tailnet.ts.net/"
expect --check 0
expect --forms 0 \
  "broker_audience encoded https%3A%2F%2Fsecrets.example-tailnet.ts.net%2F" \
  "broker_audience host secrets.example-tailnet.ts.net" \
  "broker_audience suffix example-tailnet.ts.net" \
  "broker_audience trimmed https://secrets.example-tailnet.ts.net" \
  "broker_audience value https://secrets.example-tailnet.ts.net/" \
  "${rest_forms[@]}"
lacks_line "no line of --forms has the form https:" '^[^ ]+ [^ ]+ https:$'
expect --masks 0 \
  "::add-mask::https%253A%252F%252Fsecrets.example-tailnet.ts.net%252F" \
  "::add-mask::secrets.example-tailnet.ts.net" \
  "::add-mask::example-tailnet.ts.net" \
  "::add-mask::https://secrets.example-tailnet.ts.net" \
  "::add-mask::https://secrets.example-tailnet.ts.net/" \
  "${rest_masks[@]}"
lacks_line "--masks prints no ::add-mask::https: line" '^::add-mask::https:$'
expect --outputs 0 "${url_outputs[@]}"

echo "case: a URL's host ends at a port, and a host of one dot has no suffix"
# The host form of a URL is the text between :// and the next / or :, so a port is in neither its
# host nor its suffix form; the suffix form is the host without its first label only when the
# rest holds a dot, so a host of one dot has none. Neither value ends in /, so neither has a
# trimmed form. The dispatch_url lines take the place of the placeholder's four, which sort after
# the six of broker_audience and broker_url, as theirs do.
before_dispatch=("${forms[@]:0:6}")
after_dispatch=("${forms[@]:10}")
on "dispatch_url with a port" "$(variant '.dispatch_url = "https://dispatch.private.example:8443/api"')"
expect --forms 0 \
  "${before_dispatch[@]}" \
  "dispatch_url host dispatch.private.example" \
  "dispatch_url suffix private.example" \
  "dispatch_url value https://dispatch.private.example:8443/api" \
  "${after_dispatch[@]}"
lacks_line "no host or suffix line of --forms holds the port 8443" '^[^ ]+ (host|suffix) .*8443'
on "dispatch_url of a host of one dot" "$(variant '.dispatch_url = "https://dispatch.example"')"
expect --forms 0 \
  "${before_dispatch[@]}" \
  "dispatch_url host dispatch.example" \
  "dispatch_url value https://dispatch.example" \
  "${after_dispatch[@]}"

echo "case: a failure of the parse"
said=$(printf '"%s"' "$(planted)" | jq '.[]' 2>&1 || true)
echo "    $(jq --version 2>&1) printed: $said"
control "$said" "jq printed no part of the value, so the parse cases show nothing" \
  "jq printed a part of the value it could not iterate, so the parse cases can show one"
on "CI_RESULTS_CONFIG unset"
refuses "$empty"
on 'CI_RESULTS_CONFIG set to ""' ""
refuses "$empty"
on "not json" "not json"
refuses "$not_object"
on "[]" "[]"
refuses "$not_object"
on "a planted JSON string" "\"$(planted)\""
refuses "$not_object"
on "the placeholder object and a planted JSON string (two JSON texts)" "$placeholder \"$(planted)\""
refuses "$not_object"
on "two placeholder objects" "$placeholder$placeholder"
refuses "$not_object"
on "the placeholder object with one more member, of a planted name" \
  "$(variant --arg name "$(planted)" '.[$name] = "x"')"
refuses "CI_RESULTS_CONFIG has members that are not one of the nine: 1" "${forms[@]}"

echo "case: a member that is not a string"
said=$(printf '{"a":["%s"]}' "$(planted)" | jq '.a | contains("\n")' 2>&1 > /dev/null || true)
echo "    $(jq --version 2>&1) printed on stderr: $said"
control "$said" "jq printed no part of the value, so the type cases show nothing" \
  "jq printed a part of the value whose type it could not test, so the type cases can show one"
on "dispatch_url set to an object" \
  "$(variant --arg name "$(planted)" --arg value "$(planted)" '.dispatch_url = {($name): $value}')"
refuses_member dispatch_url "not a string"
on "project set to an array" "$(variant --arg value "$(planted)" '.project = [$value]')"
refuses_member project "not a string"
on "tailnet_client_id set to a planted number" "$(variant --argjson n "$number" '.tailnet_client_id = $n')"
refuses_member tailnet_client_id "not a string"
on "tailnet_tag set to true" "$(variant '.tailnet_tag = true')"
refuses_member tailnet_tag "not a string"
on "broker_url set to null" "$(variant '.broker_url = null')"
refuses_member broker_url "not a string"
on "tailnet_audience of spaces and a tab" "$(variant '.tailnet_audience = " \t "')"
refuses_member tailnet_audience empty

echo "case: several faults and members that are not one of the nine"
on "the object without tailnet_tag and project, broker_url null, and two members of planted names" \
  "$(variant --arg a "$(planted)" --arg b "$(planted)" 'del(.tailnet_tag, .project) | .broker_url = null | .[$a] = "x" | .[$b] = "y"')"
mapfile -t several_forms < <(but tailnet_tag broker_url project)
refuses "CI_RESULTS_CONFIG has no usable value for tailnet_tag (missing), broker_url (not a string), project (missing); CI_RESULTS_CONFIG has members that are not one of the nine: 2" \
  "${several_forms[@]}"

summary "ci-results-private-forms.sh's check, forms, masks and outputs of CI_RESULTS_CONFIG"
