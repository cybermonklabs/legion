#!/usr/bin/env bash
set -euo pipefail
set +x

if [ -n "${PRIVATE_NAME_SCAN_ROOT:-}" ]; then
  if [ ! -d "$PRIVATE_NAME_SCAN_ROOT" ]; then
    echo "check-private-names: PRIVATE_NAME_SCAN_ROOT is no directory, so there is nothing to scan there" >&2
    exit 2
  fi
  repo_root=$(CDPATH='' cd -- "$PRIVATE_NAME_SCAN_ROOT" && pwd -P && printf x)
else
  repo_root=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd -P && printf x)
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
allowed_host='[[:alnum:]-]+[.]internal[.]example([.](com|net|org))?[.]*'
vendored_nats='packages/claude-envoy/dist/envoy-channel.js'
vendored_property='this[.]internal[.][[:alnum:]_]+'
namespace_host='[^[:alnum:]]?[[:alnum:]-]*[[:upper:]][[:alnum:]-]*[.]Internal[.]'
lean_option='Lean[.]internal[.]cmdlineSnapshots([.][[:alnum:]]+)?'

audited_package='packages/pi-legion/node_modules/compound-engineering'
declare -A audited_sha256=(
  [docs/guides/ce-babysit-pr.md]=7417cab9fab235a624ff5aef6eeca73bc71f6f32c9047fe7e08e59a010df12cd
  [skills/ce-babysit-pr/scripts/pr-snapshot]=d792430505be14dd0a515c3a1e8400fb5a33ddcea11be24fc8b1d49a9bf04abb
  [skills/ce-doc-review/references/personas/product-lens-reviewer.md]=ca0348a7e35c0ba563c1fc202fd937346c27bdf065e7111d7b7b2c11cd4bde13
  [tests/ce-babysit-pr-contract.test.ts]=e6f2dd4332975166a0c3e92bd2b5565519f0fd95bbd4a9dccef714afff481772
  [tests/skill-eval-cell/catalog.ts]=bcee99661a0f8a0681711844f56c33b6e657e89115cb9d3aae9ed6d5a6b56874
  [tests/skill-eval-cell/hosts.ts]=9ddbd929cef8c1e9219b3884ba0c9dca723764ee5866175c264dd1de0c32343f
)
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

matches=$(mktemp)
hits=$(mktemp)
paths=$(mktemp)
files=$(mktemp)
errors=$(mktemp)
patterns_file=$(mktemp)
pattern_dir=$(mktemp -d)
trap 'rm -f "$matches" "$hits" "$paths" "$files" "$errors" "$patterns_file"; rm -rf "$pattern_dir"' EXIT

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
if [ "$public_only" = yes ] && [ ${#terms[@]} -gt 0 ]; then
  echo "::error::check-private-names: PRIVATE_NAME_PUBLIC_ONLY=yes, but PRIVATE_NAME_TERMS holds" \
    "the deployment's list: a public-only run's job runs a pull request's own workflow files, so" \
    "it maps no secret. Drop the mapping, or run the check where a pull request cannot change the" \
    "code, from a GitHub Environment that admits main only" >&2
  exit 2
fi
for i in "${!term_patterns[@]}"; do printf '%s\n' "${term_patterns[i]}" > "$pattern_dir/term.$i"; done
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

by_hand_command="agent-secrets PRIVATE_NAME_TERMS -- env PRIVATE_NAME_PUBLIC_ONLY=no"
by_hand_command+=" .github/scripts/check-private-names.sh [path...]"
list_unchecked=''
if [ ${#terms[@]} -eq 0 ] && [ "$public_only" = yes ]; then
  list_unchecked="the deployment's own list (PRIVATE_NAME_TERMS) was not checked, since this run"
  list_unchecked+=" is public-only (PRIVATE_NAME_PUBLIC_ONLY=yes). In Actions, the jobs that hold the"
  list_unchecked+=" list check it: .github/workflows/private-names.yaml over the head and text of a"
  list_unchecked+=" same-repository pull request (not a fork's), docs-pages.yaml's site_names"
  list_unchecked+=" job over the built site, the names jobs of release.yaml and release-envoy-listener.yaml"
  list_unchecked+=" over their packages' changelog entries, release.yaml's pi_legion_names"
  list_unchecked+=" job over the whole packed pi-legion package, and"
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

run() {
  local status=0
  sanitized "$@" >> "$matches" || status=$?
  if [ "$status" -gt 1 ]; then
    echo "check-private-names: the search with $1 failed (exit $status)" >&2
    exit 2
  fi
}

allowed() {
  local match=${2,,}
  [[ $match =~ ^($allowed_host)$ ]] && return
  [[ $match =~ ^($allowed_bare_host)$ ]] && return
  [[ $2 =~ ^$namespace_host || $2 =~ ^$lean_option$ ]] && return
  [[ $1 == "$vendored_nats" && $match =~ ^$vendored_property$ ]]
}

search() {
  local label=$1 rule=$2 file rest
  shift 2
  : > "$matches"
  # shellcheck disable=SC2016 # the batch's own shell expands "$@" and $?, not this one
  run xargs -0 -r env -u SHELLOPTS -u BASHOPTS sh -c \
    'grep "$@"; status=$?; [ "$status" -le 1 ] || exit 255' search -n -o -H -Z -I "$@" -- < "$files"
  while IFS= read -r -d '' file && IFS= read -r rest; do
    if [ "$rule" != term ]; then
      if allowed "$file" "${rest#*:}"; then continue; fi
      if [[ $rule == proper_noun_rule ]] && permitted_audited "$file" "${rest%%:*}" "${rest#*:}"; then continue; fi
    fi
    printf '%s\t%s\t%s\0' "${rest%%:*}" "$label" "$file"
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

escape_data() {
  local text=${1//'%'/%25}
  text=${text//$'\r'/%0D}
  printf '%s' "${text//$'\n'/%0A}"
}

escape_property() {
  local text
  text=$(escape_data "$1")
  text=${text//:/%3A}
  printf '%s' "${text//,/%2C}"
}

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
