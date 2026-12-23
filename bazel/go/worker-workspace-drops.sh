#!/usr/bin/env bash
# Only the go-modules stage's workspace edits should invalidate the Go workspace check.
set -euo pipefail

file=$1
stage=
continued=
drops=()
refuse() { printf '%s:%s: go-modules: %s\n' "$file" "$number" "$*" >&2; exit 1; }
number=0
while IFS= read -r line || [[ -n "$line" ]]; do
  ((number += 1))
  line=${line#"${line%%[![:space:]]*}"}
  [[ -n "$line" && "$line" != \#* ]] || continue
  line=$continued$line
  if [[ "$line" == *\\ ]]; then
    continued="${line%\\} "
    continue
  fi
  continued=
  read -r -a words <<< "$line"
  if [[ "${words[0]^^}" == FROM ]]; then
    [[ -z "$stage" ]] || refuse 'missing go mod download'
    alias_keyword=${words[2]:-}
    if [[ "${alias_keyword^^}" == AS && "${words[3]:-}" == go-modules ]]; then
      stage=1
    fi
    continue
  fi
  [[ -n "$stage" && "${words[0]^^}" == RUN ]] || continue
  if [[ "${words[*]:1:3}" == 'go work edit' ]]; then
    [[ ${#words[@]} -gt 4 ]] || refuse 'go work edit has no -dropuse flags'
    for ((i = 4; i < ${#words[@]}; i++)); do
      flag=${words[i]}
      case "$flag" in
        -dropuse=*) path=${flag#*=} ;;
        -dropuse) ((i += 1)); path=${words[i]:-} ;;
        *) refuse "expected a literal -dropuse flag, got $flag" ;;
      esac
      [[ "$path" =~ ^[[:alnum:]_.-][[:alnum:]_./-]*$ ]] && [[ "/$path/" != */../* ]] ||
        refuse "not a relative workspace use path: $path"
      drops+=("-dropuse=$path")
    done
  else
    index=1
    while [[ "${words[index]:-}" == --mount=* ]]; do ((index += 1)); done
    if [[ "${words[*]:index:2}" == 'sh /tmp/retry-fetch.sh' ]]; then ((index += 2)); fi
    [[ "${words[*]:index:3}" == 'go mod download' ]] || refuse "unsupported RUN before download: $line"
    next=${words[index+3]:-}
    [[ -z "$next" || "$next" == '&&' || "$next" == all ]] || refuse "unsupported go mod download argument: $next"
    [[ ${#drops[@]} -gt 0 ]] || refuse 'no -dropuse flags before download'
    printf '%s\n' "${drops[@]}"
    exit 0
  fi
done < "$file"
refuse 'missing go-modules stage or go mod download'
