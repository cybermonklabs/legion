#!/usr/bin/env bash
# Sourced by the harnesses of the changes job's dispatch steps: ci-request.test.sh (the admission
# step, ci-request.sh), ci-replacement.test.sh (the replacement selector, ci-replacement.sh) and
# ci-replacement-family.test.sh (the family read, ci-replacement-family.sh): what more than one
# reads and nothing one alone does. The first two read a run's $GITHUB_OUTPUT as the runner reads
# it and judge the run by the same predicates; each of the three reads its stand-in gh through the
# same shim, which drops --paginate.
#
# A harness sources test-lib.sh, then this file, and defines what reads its own run: `explain`,
# which `verdict` calls for a case that failed, the run's root, whose stdout `annotated` reads, and
# outputs and forms, the parts of the run's records (record_parts) the predicates read.
#
# Not executable: `source "$script_dir/ci-step-test-lib.sh"`.
# shellcheck disable=SC2154 # root, outputs and forms are the harness's, which each run sets

# records <file>: the step outputs a GITHUB_OUTPUT file holds, read as the runner reads them:
# `name=value`, or `name<<delimiter`, the value's lines, then the delimiter alone on a line; a later
# record of a name replaces an earlier one. One JSON object: outputs (name to value), forms (name to
# `delimiter` or `line`), every (each record, in the order written, as [name, value]), and the
# lines no record reads under outputs' key "!unread", which no case expects. A file that is no
# regular file has no records.
records() {
  python3 - "$1" <<'PY'
import json
import os
import sys

outputs, forms, every = {}, {}, []
if os.path.isfile(sys.argv[1]):
    lines = open(sys.argv[1], encoding="utf-8", newline="").read().split("\n")
    if lines and lines[-1] == "":
        lines.pop()
    at = 0
    while at < len(lines):
        line = lines[at]
        at += 1
        if not line:
            continue
        equals, opens = line.find("="), line.find("<<")
        if opens != -1 and (equals == -1 or opens < equals):
            name, delimiter, value = line[:opens], line[opens + 2:], []
            while at < len(lines) and lines[at] != delimiter:
                value.append(lines[at])
                at += 1
            if at == len(lines):
                outputs.setdefault("!unread", []).append(line)
                break
            at += 1
            outputs[name], forms[name] = "\n".join(value), "delimiter"
            every.append([name, outputs[name]])
        elif equals != -1:
            outputs[line[:equals]], forms[line[:equals]] = line[equals + 1:], "line"
            every.append([line[:equals], line[equals + 1:]])
        else:
            outputs.setdefault("!unread", []).append(line)
print(json.dumps({"outputs": outputs, "forms": forms, "every": every}, sort_keys=True))
PY
}

# record_parts <file>: the outputs, the forms and every record of the file's records, as `jq -c`
# prints each, one a line, in that order: a harness reads them with
# `{ read -r outputs; read -r forms; read -r every; } < <(record_parts <file>)`.
record_parts() {
  local recorded
  recorded=$(records "$1")
  jq -c '.outputs, .forms, .every' <<<"$recorded"
}

# out <name>: one output of the last run, empty when it wrote none.
out() { jq -r --arg name "$1" '.[$name] // empty' <<<"$outputs"; }

# verdict <value>...: true when every value is true; else false, explaining the run.
verdict() {
  if [ "$(all_true "$@")" = true ]; then
    echo true
  else
    explain
    echo false
  fi
}

# annotated <text>: true when a workflow command the last run printed on stdout (`::notice::`,
# `::warning::` or `::error::`, with or without properties) carries <text> in its message once that
# message is read as GitHub reads it: %0A as LF, %0D as CR and %25 as %.
annotated() {
  python3 - "$root/stdout" "$1" <<'PY'
import re
import sys

text = sys.argv[2]
found = False
for line in open(sys.argv[1], encoding="utf-8", errors="replace", newline="").read().split("\n"):
    match = re.match(r"::(notice|warning|error)( [^:]*)?::(.*)", line, re.S)
    if match:
        message = re.sub("%(25|0D|0A)", lambda m: {"25": "%", "0D": "\r", "0A": "\n"}[m.group(1)], match.group(3))
        found = found or text in message
print("true" if found else "false")
PY
}

# delimited: every record of the last run's $GITHUB_OUTPUT is in the delimiter form.
delimited() { jq -e 'all(.[]; . == "delimiter")' <<<"$forms" > /dev/null && echo true || echo false; }

# written: the names of every output the last run wrote, sorted, a space after each.
written() { jq -r 'keys[]' <<<"$outputs" | sort | tr '\n' ' '; }

# paginated_get <call>: a line of a stand-in gh's call log reads a whole list: --paginate, an
# explicit GET, 100 a page. A harness's list predicate tests the route itself.
paginated_get() {
  grep -Eq -- '(^| )--paginate( |$)' <<<"$1" &&
    grep -Eq -- '(^| )(-X GET|--method GET|--method=GET)( |$)' <<<"$1" &&
    grep -Eq -- 'per_page=100( |&|$)' <<<"$1"
}

# drop_paginate_shim <dir> <stand-in>: writes <dir>/gh, a gh that runs <stand-in> with every
# argument but --paginate, as a script that read the first page alone would call it.
drop_paginate_shim() {
  mkdir -p "$1"
  printf '#!/usr/bin/env bash\nargs=()\nfor arg in "$@"; do [ "$arg" = --paginate ] || args+=("$arg"); done\nexec %q "${args[@]}"\n' \
    "$2" > "$1/gh"
  chmod +x "$1/gh"
}
