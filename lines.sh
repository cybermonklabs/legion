#!/bin/bash
# lines.sh <base> <head> <out>: one line for each added or removed line of each file, sorted.
set -euo pipefail
git -C "$LEGION_WORKSPACE" diff --no-renames --unified=0 "$1" "$2" -- | awk '
/^diff --git /{f="";next}
/^--- /{if(f==""){a=$0;sub(/^--- (a\/)?/,"",a)};if(h==0)next}
/^\+\+\+ /{if(f==""){b=$0;sub(/^\+\+\+ (b\/)?/,"",b);f=(b=="/dev/null")?a:b;next}}
/^@@/{next}
/^[+-]/{s=substr($0,1,1);t=substr($0,2);gsub(/[ \t]+/," ",t);if(t!=""&&t!=" ")print f "\t" s "\t" t}' | LC_ALL=C sort > "$3"
wc -l "$3"
