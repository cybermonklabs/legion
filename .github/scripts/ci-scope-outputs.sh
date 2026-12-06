#!/usr/bin/env bash
# The outputs and refusals of the changes job's scope step (`.github/workflows/ci.yaml#changes`),
# written one way by both of its selectors: ci-scope.sh, the selector of a scheduled run and of a
# request, and ci-replacement.sh, the selector of the merge queue's replacement run, which
# ci-scope.sh hands each dispatch that names replaces-run or attempt.
#
# Sourced, never run: `source "$script_dir/ci-scope-outputs.sh"`. It defines functions alone:
#   put <name> <value>   one output of the step, in the delimiter form, which keeps any value
#                        whole; a value that holds its delimiter fails the step
#   escaped <text>       the text with `%`, CR and LF escaped, as the message of a workflow command
#   refuse <reason>      the dispatch is refused: requested_jobs=[], refusal=<reason>, a notice
#                        with the reason escaped, and the step ends here, successfully
# They read GITHUB_OUTPUT. Their tests are those of the two selectors, ci-scope.test.sh and
# ci-replacement.test.sh.

put() {
  local delimiter
  delimiter=ghadelimiter_$(< /proc/sys/kernel/random/uuid)
  if [[ $2 == *"$delimiter"* ]]; then
    echo "the scope step: the value of $1 holds its delimiter $delimiter" >&2
    exit 1
  fi
  printf '%s<<%s\n%s\n%s\n' "$1" "$delimiter" "$2" "$delimiter" >> "$GITHUB_OUTPUT"
}

escaped() {
  local text=${1//%/%25}
  text=${text//$'\r'/%0D}
  printf '%s' "${text//$'\n'/%0A}"
}

refuse() {
  put requested_jobs '[]'
  put refusal "$1"
  echo "::notice title=ci request::refused: $(escaped "$1")"
  exit 0
}
