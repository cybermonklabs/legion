#!/usr/bin/env bash
set -euo pipefail

usage='usage: ci-tools-excerpt.sh [--registry] <manifest> <out> <row>...'
registry=0
if [ "${1:-}" = --registry ]; then
  registry=1
  shift
fi
if [ "$#" -lt 3 ]; then
  echo "ci-tools-excerpt: $usage" >&2
  exit 2
fi
manifest=$1
out=$2
shift 2
rows=
for row in "$@"; do
  case $row in
    '' | *[[:space:]]*)
      echo "ci-tools-excerpt: '$row' is no row name: a name is one word" >&2
      exit 2
      ;;
  esac
  case $'\n'$rows in
    *$'\n'"$row"$'\n'*)
      echo "ci-tools-excerpt: the row $row is named twice" >&2
      exit 2
      ;;
  esac
  rows+=$row$'\n'
done

CI_TOOLS_EXCERPT_MANIFEST=$manifest CI_TOOLS_EXCERPT_ROWS=$rows CI_TOOLS_EXCERPT_REGISTRY=$registry awk '
BEGIN {
    manifest = ENVIRON["CI_TOOLS_EXCERPT_MANIFEST"]
    copy_registry = ENVIRON["CI_TOOLS_EXCERPT_REGISTRY"] == "1"
    count = split(ENVIRON["CI_TOOLS_EXCERPT_ROWS"], given, "\n")
    for (i = 1; i <= count; i++) {
        if (given[i] != "") {
            names[++wanted] = given[i]
            want[given[i]] = 1
        }
    }
}

function refuse(line, message) {
    printf "ci-tools-excerpt: %s:%d: %s\n", manifest, line, message > "/dev/stderr"
    failed = 1
}

# note(line, what): the first thing the current row holds that a copy of its lines would get
# wrong, which flush() refuses where the row is a named one.
function note(line, what) {
    if (problem == "") {
        problem = what
        problem_line = line
    }
}

# key(line, text): a `key: value` line of the current row, as written after its indentation.
function key(line, text,   value) {
    keys[++n] = text
    if (text !~ /^[A-Za-z0-9_.-]+:([ \t]|$)/) {
        note(line, "a line that is no `key: value`")
        return
    }
    value = text
    sub(/^[^:]*:[ \t]*/, "", value)
    if (value ~ /^[[{&*!|>]/) {
        note(line, "a value YAML reads as more than its text (an anchor, an alias, a tag, a block scalar or a flow collection)")
    }
    if (text ~ /^name:/) {
        # Read as ci_tools_row reads it, its double quotes taken off, with a comment after it
        # taken off too.
        name = value
        sub(/[ \t]+#.*$/, "", name)
        sub(/[ \t]+$/, "", name)
        gsub(/"/, "", name)
    }
}

# flush(): the current row, printed where it is a named one.
function flush(   i) {
    if (inrow && (name in want)) {
        seen[name]++
        if (problem != "") {
            refuse(problem_line, "the row " name " holds " problem ", which this copy would get wrong")
        }
        printf "  - %s\n", keys[1]
        for (i = 2; i <= n; i++) {
            printf "    %s\n", keys[i]
        }
    }
    inrow = 0
    n = 0
    name = ""
    problem = ""
    problem_line = 0
}

# A top-level line: the end of tools:, the registry line, or tools: itself.
/^[^ \t#]/ {
    if (intools) {
        flush()
        intools = 0
    }
    if ($0 ~ /^registry:/) {
        registries++
        if (copy_registry) {
            print
        }
    }
    if ($0 ~ /^tools:/) {
        if (tools_seen) {
            refuse(NR, "a second tools: key")
        } else if ($0 !~ /^tools:[ \t]*(#.*)?$/) {
            refuse(NR, "tools: holds a value on its own line, and this copy reads a list of rows below it")
        } else {
            print "tools:"
            intools = 1
        }
        tools_seen = 1
    }
    next
}

!intools { next }

# A line that holds only a comment, or nothing.
/^[ \t]*(#.*)?$/ { next }

# A row starts: `  -`, alone, with a comment, or with its first key.
/^  -$/ || /^  - / {
    flush()
    inrow = 1
    rest = substr($0, 5)
    if (rest ~ /^[ \t]/) {
        refuse(NR, "a row whose first key is indented past the dash'"'"'s one space, which hides where its keys start")
    } else if (rest != "" && rest !~ /^#/) {
        key(NR, rest)
    }
    next
}

/^    [^ \t]/ {
    if (!inrow) {
        refuse(NR, "a key before the first row of tools: starts")
        next
    }
    key(NR, substr($0, 5))
    next
}

/^     / {
    if (!inrow) {
        refuse(NR, "a value before the first row of tools: starts")
        next
    }
    note(NR, "a nested value, a line indented past its keys, which a copy of its flat lines would cut off")
    next
}

{
    refuse(NR, "a line indented other than a row'"'"'s start or its keys, which hides where a row starts")
}

END {
    if (intools) {
        flush()
    }
    for (i = 1; i <= wanted; i++) {
        if (seen[names[i]] != 1) {
            printf "ci-tools-excerpt: %s holds %d rows named %s, and this copy takes exactly one\n", manifest, seen[names[i]], names[i] > "/dev/stderr"
            failed = 1
        }
    }
    if (copy_registry && registries != 1) {
        printf "ci-tools-excerpt: %s holds %d top-level registry: lines, and this copy takes exactly one\n", manifest, registries > "/dev/stderr"
        failed = 1
    }
    exit failed
}' < "$manifest" > "$out"
