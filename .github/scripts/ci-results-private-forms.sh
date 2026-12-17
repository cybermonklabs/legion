#!/usr/bin/env bash
# ci-results-private-forms checks and masks CI_RESULTS_CONFIG, the one repository secret that holds
# the private values of the push workflow that reports CI results (ci-results.yaml): one JSON
# object with nine members, each a string, in this order: tailnet_client_id, tailnet_audience,
# tailnet_tag, broker_audience, dispatch_url, broker_url, project, tailnet_schedule_client_id,
# tailnet_schedule_audience. The log of a run of a public repository is public, and GitHub hides
# only the whole text of a secret, so the workflow masks each member's value, and each part of a
# value that a log line can hold alone, before any other step reads one.
#
# It reads CI_RESULTS_CONFIG from its env, and only this script parses it, never an expression.
# An empty text is refused in bash first. The text is then parsed by one `jq -s -r` program: -s
# reads two JSON texts as one array of two, which `length == 1` refuses, where without it jq and
# jaq each answer once for each text. The program tests the type of the text and of each member
# before any filter that can fail on another type, so that no input makes jq fail, since a jq type
# error prints the start of the value it could not use; jq's stderr still goes to /dev/null. This
# script writes nothing to its own stderr, and its words name members and counts, never a value.
# The program uses only what jq 1.7 and jaq 3 both have (-s, -r, type, length, has, keys, .[$k],
# contains, split, join, array subtraction, string interpolation), since it also runs on an
# operator's machine.
#
# Its modes, one argument:
#   --check    prints nothing and exits 0 when CI_RESULTS_CONFIG is one JSON text, an object
#              that holds exactly the nine members, each a string of one line that holds a
#              character other than a space or a tab. Else it prints one line and exits 1:
#              `CI_RESULTS_CONFIG is empty`, `CI_RESULTS_CONFIG is not one JSON object`, or
#              `CI_RESULTS_CONFIG has no usable value for <member> (<why>), ...`, the members in
#              the order above and <why>, tested in this order, one of `missing`, `not a string`
#              (a null too), `two lines` (a \n or a \r) and `empty` (spaces and tabs alone, which
#              the runner does not mask). When the object holds other members,
#              `CI_RESULTS_CONFIG has members that are not one of the nine: <n>` follows, after
#              `; ` when the line already holds a text: a member's name can be a value written in
#              the wrong place, so it counts them and never names them.
#   --forms    prints `<member> <kind> <form>` for each form of each usable member (one that
#              --check would not name), sorted with LC_ALL=C sort, and nothing for another
#              member or for a text that is not one JSON object; it refuses nothing and exits 0.
#              The kinds: `value`, the value as written; for dispatch_url and broker_url also
#              `trimmed` (the value without a trailing /, only when that differs), `host` (the
#              text between :// and the next / or :) and `suffix` (the host without its first
#              label, when the rest holds a dot: the tailnet's DNS name); for tailnet_audience,
#              broker_audience and tailnet_schedule_audience also `encoded` (the value with each
#              : as %3A and each / as %2F, both of which the runner's own URI escape of a masked
#              value escapes) and, when the value holds no ://, `domain` (the text before the
#              first /). An audience whose value holds :// is a URL: it has the forms of
#              dispatch_url and broker_url and `encoded`, and no `domain`, which would be its
#              scheme alone (`https:`) and would mask that text in every line of the log. A form
#              that two members share prints under each. A form of spaces and tabs alone, which
#              the runner would not mask, prints no line.
#   --masks    makes the check of --check first (on a fault it prints that line alone and exits
#              1), then prints `::add-mask::<form>` for each line of --forms, in that order, with
#              each % of the form written as %25, since the runner reads %25, %0D and %0A in a
#              workflow command's data as %, a carriage return and a line feed.
#   --outputs  makes the same check first, then prints `<member>=<value>` for each of the nine
#              members, in the order above, for $GITHUB_OUTPUT.
# An unknown mode, or none, prints one usage line and exits 2.
#
# Run from anywhere: CI_RESULTS_CONFIG=... .github/scripts/ci-results-private-forms.sh --check
# Its tests are in ci-results-private-forms.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail
shopt -s inherit_errexit lastpipe

usage="usage: ci-results-private-forms.sh --check|--forms|--masks|--outputs"
if [ "$#" -ne 1 ]; then
  echo "$usage"
  exit 2
fi
mode=$1
case $mode in
  --check | --forms | --masks | --outputs) ;;
  *)
    echo "$usage"
    exit 2
    ;;
esac

# GitHub gives '' for a secret that is not set, and passes no secret to a run of a fork or of
# Dependabot.
if [ -z "${CI_RESULTS_CONFIG:-}" ]; then
  if [ "$mode" = --forms ]; then
    exit 0
  fi
  echo "CI_RESULTS_CONFIG is empty"
  exit 1
fi

# The program prints tagged lines: `fault <words>` once when --check refuses the text, then
# `form <member> <kind> <form>` for each form of each usable member, then `output <member>=<value>`
# for each usable member. A usable value holds no line break, so each is one line. An array less
# [""] is the array without the entries that stand for no line.
# shellcheck disable=SC2016 # $names, $k and the rest are the program's variables, not the shell's
program='
# blank: whether the string holds no character but spaces and tabs.
def blank: split(" ") | join("") | split("\t") | join("") == "";
# head($s): the text before the first $s, the whole text when it holds none.
def head($s): if . == "" then "" else split($s) | .[0] end;
# tail($s): the text after the first $s, "" when it holds none.
def tail($s): split($s) as $parts | [($parts | keys) - [0] | .[] as $i | $parts | .[$i]] | join($s);
# why($k): why the object has no usable value for member $k, "" when it has one.
def why($k):
  if has($k) == false then "missing"
  elif (.[$k] | type) != "string" then "not a string"
  elif (.[$k] | contains("\n")) or (.[$k] | contains("\r")) then "two lines"
  elif .[$k] | blank then "empty"
  else "" end;
# forms($k): the form lines of the usable value of member $k, which is the input. An audience
# whose value holds :// is a URL, and has the forms of a URL in place of `domain`.
def forms($k):
  . as $v
  | ($k == "tailnet_audience" or $k == "broker_audience" or $k == "tailnet_schedule_audience") as $audience
  | ($k == "dispatch_url" or $k == "broker_url" or ($audience and ($v | contains("://")))) as $url
  | [["value", $v]]
    + (if $url then
         ($v | tail("://") | head("/") | head(":")) as $host
         | ($host | tail(".")) as $rest
         # The value holds no line feed, so one after it marks its end.
         | [["trimmed", (if "\($v)\n" | contains("/\n") then "\($v)\n" | split("/\n") | .[0] else "" end)],
            ["host", $host],
            ["suffix", (if $rest | contains(".") then $rest else "" end)]]
       else [] end)
    + (if $audience and $url == false then [["domain", ($v | head("/"))]] else [] end)
    + (if $audience then [["encoded", ($v | split(":") | join("%3A") | split("/") | join("%2F"))]] else [] end)
  | [.[] | if .[1] | blank then "" else "form \($k) \(.[0]) \(.[1])" end] - [""];

["tailnet_client_id", "tailnet_audience", "tailnet_tag", "broker_audience", "dispatch_url",
 "broker_url", "project", "tailnet_schedule_client_id", "tailnet_schedule_audience"] as $names
| if length == 1 and (.[0] | type) == "object" then
    .[0] as $o
    | ([$names[] as $k | ($o | why($k)) as $why | if $why == "" then "" else "\($k) (\($why))" end] - [""]) as $faults
    | (($o | keys) - $names | length) as $others
    | ([(if $faults == [] then "" else "CI_RESULTS_CONFIG has no usable value for \($faults | join(", "))" end),
        (if $others == 0 then "" else "CI_RESULTS_CONFIG has members that are not one of the nine: \($others)" end)]
       - [""]) as $words
    | (if $words == [] then [] else ["fault \($words | join("; "))"] end)
      + [$names[] as $k | if ($o | why($k)) == "" then $o | .[$k] | forms($k) else [] end | .[]]
      + ([$names[] as $k | if ($o | why($k)) == "" then "output \($k)=\($o | .[$k])" else "" end] - [""])
  else ["fault CI_RESULTS_CONFIG is not one JSON object"] end
| .[]
'

# Text that is not JSON fails the parse, and jq prints nothing then: -s reads the whole text
# before the program runs. The lines are read in this shell (lastpipe), never through a command
# substitution, which would warn on stderr of a NUL byte.
fault=""
forms=""
outputs=""
if ! printf '%s' "$CI_RESULTS_CONFIG" | jq -s -r "$program" 2> /dev/null |
  while IFS= read -r line; do
    case $line in
      'fault '*) fault=${line#fault } ;;
      'form '*) forms+=${line#form }$'\n' ;;
      'output '*) outputs+=${line#output }$'\n' ;;
    esac
  done; then
  fault="CI_RESULTS_CONFIG is not one JSON object"
  forms=""
  outputs=""
fi

if [ "$mode" = --forms ]; then
  printf '%s' "$forms" | LC_ALL=C sort
  exit 0
fi
if [ -n "$fault" ]; then
  echo "$fault"
  exit 1
fi
case $mode in
  --masks)
    printf '%s' "$forms" | LC_ALL=C sort | while IFS= read -r line; do
      # The form is what follows the member and the kind, neither of which holds a space.
      form=${line#* * }
      printf '::add-mask::%s\n' "${form//"%"/%25}"
    done
    ;;
  --outputs) printf '%s' "$outputs" ;;
esac
