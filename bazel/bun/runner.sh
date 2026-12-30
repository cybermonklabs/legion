#!/usr/bin/env bash
set -euo pipefail

if [ -z "${LEGION_DEADLINE_END:-}" ] && [ -n "${TEST_TIMEOUT:-}" ]; then
  [[ $TEST_TIMEOUT =~ ^-?(0|[1-9][0-9]*)$ ]] ||
    { printf 'runner.sh: TEST_TIMEOUT is %s, not whole seconds\n' "$TEST_TIMEOUT" >&2; exit 2; }
  now=$(date +%s)
  started=$now
  from=now
  if [ -r /proc/stat ] && { read -r stat </proc/self/stat; } 2>/dev/null; then
    btime=
    while read -r key value _; do
      if [ "$key" = btime ]; then btime=$value; break; fi
    done </proc/stat
    hz=$(getconf CLK_TCK 2>/dev/null) || hz=100
    hops=0
    root=
    while [[ $btime =~ ^[0-9]+$ && $hz =~ ^[1-9][0-9]*$ ]]; do
      read -ra fields <<<"${stat##*) }"
      [[ ${fields[1]:-} =~ ^[0-9]+$ && ${fields[19]:-} =~ ^[0-9]+$ ]] || break
      started=$((btime + fields[19] / hz))
      from=${root:+wrapper}
      from=${from:-oldest}
      parent=${fields[1]}
      [ -z "$root" ] && [ -n "${TEST_TIMEOUT:-}" ] && [ -n "${TEST_TMPDIR:-}" ] && ((parent >= 1 && ++hops <= 64)) || break
      { read -r stat <"/proc/$parent/stat"; } 2>/dev/null || break
      comm=${stat#*(}
      comm=${comm%)*}
      if [[ $comm == linux-sandbox* ]] && ! { : <"/proc/$parent/environ"; } 2>/dev/null; then
        root=$parent
        continue
      fi
      parent_timeout=''
      parent_tmpdir=''
      while IFS= read -r -d '' kv; do
        case $kv in
          TEST_TIMEOUT=*) parent_timeout=${kv#*=} ;;
          TEST_TMPDIR=*) parent_tmpdir=${kv#*=} ;;
        esac
      done < <(grep -zE '^TEST_(TIMEOUT|TMPDIR)=' "/proc/$parent/environ" 2>/dev/null)
      [ -z "$parent_timeout" ] || [ "$parent_timeout" = "$TEST_TIMEOUT" ] || { from=parent; break; }
      [ "$parent_timeout" = "$TEST_TIMEOUT" ] && [ -n "$parent_tmpdir" ] && [[ $TEST_TMPDIR == "$parent_tmpdir" || $TEST_TMPDIR == */"$parent_tmpdir" ]] || break
      case $comm in
        linux-sandbox*) root=$parent ;;
        process-wrapper) ((parent > 1)) && root=$parent || break ;;
        *) ((parent > 1)) || break ;;
      esac
    done
    ((started <= now)) || { started=$now; from=now; }
  fi
  ((TEST_TIMEOUT > 5)) || [ "$from" != wrapper ] || from=short
  LEGION_DEADLINE_END=$((started + (TEST_TIMEOUT > 5 ? TEST_TIMEOUT - 5 : 1)))
  export LEGION_DEADLINE_END LEGION_DEADLINE_BUDGET=$((TEST_TIMEOUT > 0 ? TEST_TIMEOUT : 0)) LEGION_DEADLINE_FROM=$from
fi

bun="$TEST_SRCDIR/$1"
install=$2
directory=$3
shift 3
junit=false
check=
case_checker=
case_script=
case_preload=
caps=
tmpdir_left_empty=false
checkout=false
git_index=
git_index_ids=false
runfile_kinds=
store_in_copy=false
output_files=()
overlays=()
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  case "$1" in
    --junit) junit=true ;;
    --case-cap-checker)
      [ "$#" -gt 3 ] || { echo "runner.sh: --case-cap-checker needs three runfiles" >&2; exit 2; }
      case_checker=$TEST_SRCDIR/$2
      if [ "$3" != - ]; then case_script=$TEST_SRCDIR/$3; fi
      case_preload=$TEST_SRCDIR/$4
      shift 3
      ;;
    --check)
      [ "$#" -gt 1 ] && [ -n "$2" ] || { echo "runner.sh: --check needs a runfiles path" >&2; exit 2; }
      shift
      check=$TEST_SRCDIR/$1
      ;;
    --tmpdir-left-empty) tmpdir_left_empty=true ;;
    --output-file)
      [ "$#" -gt 1 ] || { echo "runner.sh: --output-file needs a path" >&2; exit 2; }
      shift
      if [[ -z "$1" || "$1" = /* || "/$1/" = */../* ]]; then
        printf 'runner.sh: --output-file needs a relative file path with no .. component: %s\n' "$1" >&2
        exit 2
      fi
      output_files+=("$1")
      ;;
    --checkout) checkout=true ;;
    --git-index)
      [ "$#" -gt 1 ] && [ -n "$2" ] || { echo "runner.sh: --git-index needs a runfiles path" >&2; exit 2; }
      shift
      git_index=$TEST_SRCDIR/$1
      ;;
    --git-index-ids) git_index_ids=true ;;
    --runfile-kinds)
      [ "$#" -gt 1 ] && [ -n "$2" ] || { echo "runner.sh: --runfile-kinds needs a runfiles path" >&2; exit 2; }
      shift
      runfile_kinds=$TEST_SRCDIR/$1
      ;;
    --store-in-copy) store_in_copy=true ;;
    --overlay)
      [ "$#" -gt 1 ] || { echo "runner.sh: --overlay needs a runfiles path" >&2; exit 2; }
      shift
      relative=${1#_main/}
      if [[ "$1" != _main/* || -z "$relative" || "/$relative/" = */../* || "/$relative/" = */./* ]]; then
        printf 'runner.sh: --overlay needs a runfiles path under _main/ with no . or .. component: %s\n' "$1" >&2
        exit 2
      fi
      [ -d "$TEST_SRCDIR/$1" ] || { echo "runner.sh: --overlay $1 is no directory of the runfiles" >&2; exit 2; }
      overlays+=("$relative")
      ;;
    *) echo "runner.sh: unknown option $1" >&2; exit 2 ;;
  esac
  shift
done
[ "$#" -gt 1 ] || { echo "runner.sh: no command after --" >&2; exit 2; }
if [ -n "$check" ] && [ "$junit" != true ]; then
  echo "runner.sh: --check reads the run's JUnit report, so it takes --junit" >&2
  exit 2
fi
if [ "$junit" = true ]; then
  [[ -x "$case_checker" && -f "$case_preload" && -n "${LEGION_CASE_CAP_TARGET:-}" ]] ||
    { echo "runner.sh: Bun case-cap instrumentation runfiles or public label missing" >&2; exit 2; }
  case ${LEGION_CASE_CAPS:-} in
    default) caps=default ;;
    ''|/*|../*|*/../*|*/..) echo "runner.sh: invalid case-cap fragment runfile" >&2; exit 2 ;;
    *) caps=$TEST_SRCDIR/$LEGION_CASE_CAPS
       [ -f "$caps" ] || { echo "runner.sh: missing case-cap fragment $caps" >&2; exit 2; } ;;
  esac
fi
if [ "$git_index_ids" = true ] && [ -z "$git_index" ]; then
  echo "runner.sh: --git-index-ids says how --git-index indexes the copy, so it takes --git-index" >&2
  exit 2
fi
shift

supplied_tmpdir=${TMPDIR:-/tmp}
tmp_root=$supplied_tmpdir
while [[ $tmp_root == */ && $tmp_root != / ]]; do
  tmp_root=${tmp_root%/}
done
if [[ $tmp_root != /* ]] || ! run_tmpdir=$(mktemp -d "${tmp_root%/}/bun-test.XXXXXX"); then
  printf 'runner.sh: TMPDIR must name an absolute directory this user can write: %s\n' "$supplied_tmpdir" >&2
  exit 2
fi
trap 'rm -rf -- "$run_tmpdir"' EXIT

checkout_root() {
  local pins
  pins=$(readlink -e "$TEST_SRCDIR/_main/.bazelversion") || { echo "runner.sh: no .bazelversion runfile; the target holds //:bazel_pins" >&2; exit 2; }
  dirname "$pins"
}

if [ "$checkout" = true ]; then
  [ "$install" = - ] || { echo "runner.sh: --checkout runs with the checkout's own node_modules, so with no install" >&2; exit 2; }
  [ "${#overlays[@]}" = 0 ] || { echo "runner.sh: --checkout runs in the checkout, which --overlay would write into" >&2; exit 2; }
  ws=$(checkout_root)
else
  ws="$TEST_TMPDIR/ws"
  mkdir -p "$ws"
  excludes=()
  if [ "$junit" = true ]; then
    for path in "$case_checker" "$case_script" "$case_preload" "${case_preload%/*}/case-timeout.sh" "$caps"; do
      if [[ "$path" == "$TEST_SRCDIR/_main/"* ]]; then
        excludes+=("--exclude=./${path#"$TEST_SRCDIR/_main/"}")
      fi
    done
  fi
  runfile_only=()
  while IFS= read -r name; do runfile_only+=("$name"); done < <(compgen -A variable BUN_RUNNER_RUNFILE_ONLY_ || true)
  declare -A kind_of=()
  if [ "${#runfile_only[@]}" -gt 0 ]; then
    [ -n "$runfile_kinds" ] || { echo "runner.sh: ${runfile_only[*]} name runfile-only files, and no --runfile-kinds says what kind each is" >&2; exit 2; }
    [ -f "$runfile_kinds" ] || { echo "runner.sh: --runfile-kinds: no list at $runfile_kinds" >&2; exit 2; }
    while IFS=$'\t' read -r path kind; do kind_of[$path]=$kind; done < "$runfile_kinds"
  fi
  for name in "${runfile_only[@]}"; do
    value=${!name:-}
    case "$value" in
      _main/*)
        relative=${value#_main/}
        if [[ -z "$relative" || "/$relative/" = */../* || "/$relative/" = */./* ]]; then
          echo "runner.sh: invalid $name runfile path: $value" >&2
          exit 2
        fi
        case ${kind_of[$value]:-} in
          generated) ;;
          source)
            echo "runner.sh: $name names $relative, a source file the copy would then not hold" >&2
            exit 2
            ;;
          *)
            echo "runner.sh: $name names $relative, which --runfile-kinds does not list, so whether it is a source file is not known" >&2
            exit 2
            ;;
        esac
        excludes+=("--exclude=./$relative")
        ;;
    esac
  done
  for relative in "${overlays[@]}"; do excludes+=("--exclude=./$relative"); done
  if [ "${#excludes[@]}" = 0 ]; then
    cp -RL "$TEST_SRCDIR/_main/." "$ws/"
  else
    tar --dereference --no-wildcards "${excludes[@]}" -C "$TEST_SRCDIR/_main" -cf - . |
      tar -C "$ws" -xf -
  fi
  chmod -R u+w "$ws"
  for relative in "${overlays[@]}"; do
    cp -RLf --no-preserve=mode "$TEST_SRCDIR/_main/$relative/." "$ws/"
  done
fi

if [ -n "$git_index" ]; then
  [ -f "$git_index" ] || { echo "runner.sh: --git-index: no list at $git_index" >&2; exit 2; }
  if [ -e "$ws/.git" ] || [ -L "$ws/.git" ]; then
    echo "runner.sh: --git-index: the copy holds .git, which would make it the checkout's own repository" >&2
    exit 2
  fi
  git -C "$ws" init -q
  tr '\n' '\0' < "$git_index" |
    (cd "$ws" && while IFS= read -r -d '' path; do
      if [ -e "$path" ] || [ -L "$path" ]; then printf '%s\0' "$path"; fi
    done) |
    if [ "$git_index_ids" = true ]; then
      git -C "$ws" update-index --add --info-only -z --stdin
    else
      git -C "$ws" add -f --pathspec-from-file=- --pathspec-file-nul
    fi
fi

if [ "$install" != - ]; then
  if [ "$store_in_copy" = true ]; then
    LC_ALL=C TAR_OPTIONS= tar -xf "$TEST_SRCDIR/$install" -C "$ws"
  else
    store=$(readlink -e "$TEST_SRCDIR/${install%/*}/store/.root") || {
      echo "runner.sh: no declared install outputs beside $install" >&2
      exit 2
    }
    store=${store%/*}
    mkdir -p "$ws/node_modules"
    entries=()
    for entry in "$store"/node_modules/* "$store"/node_modules/.[!.]*; do
      [ -e "$entry" ] || [ -L "$entry" ] || continue
      if [ "${entry##*/}" = .bun ]; then
        ln -s "$entry" "$ws/node_modules/.bun"
      else
        entries+=("$entry")
      fi
    done
    [ "${#entries[@]}" = 0 ] || cp -a -- "${entries[@]}" "$ws/node_modules/"
    while IFS= read -r member; do
      [ "$member" != node_modules ] || continue
      mkdir -p "$ws/${member%/*}"
      cp -a -- "$store/$member" "$ws/${member%/*}/"
    done < "$TEST_SRCDIR/$install"
  fi
fi

export HOME="$TEST_TMPDIR/home"
mkdir -p "$HOME"
TMPDIR=$run_tmpdir
export TMPDIR
export PWTEST_CACHE_DIR="$TMPDIR/playwright-transform-cache"
export BUN_INSTALL_CACHE_DIR="$TEST_TMPDIR/bun-cache"
export DO_NOT_TRACK=1
export NO_COLOR=1
mkdir -p "$TEST_TMPDIR/bin"
ln -s "$bun" "$TEST_TMPDIR/bin/bun"
ln -s "$bun" "$TEST_TMPDIR/bin/bunx"
absolute=$TEST_TMPDIR/bin
IFS=: read -ra entries <<<"$PATH"
for entry in "${entries[@]}"; do
  if [[ $entry == /* ]]; then absolute+=":$entry"; fi
done
PATH=$absolute
export PATH

if [ -n "${BUN_RUNNER_BEFORE:-}" ]; then
  (cd "$ws" && bash -euo pipefail -c "$BUN_RUNNER_BEFORE")
fi

capped_command() {
  local script literal_bun blackhole
  local -a launch=("$bun") words script_lines
  [ "$1" = bun ] || { echo "runner.sh: expected bun test" >&2; return 2; }
  case "${2:-}" in
    test)
      shift 2 ;;
    run)
      if [ ! -f "$case_script" ] || ! mapfile -t script_lines < "$case_script" ||
        [ "${#script_lines[@]}" -ne 2 ] || [ "${script_lines[0]}" != "${3:-}" ]; then
        printf 'runner.sh: missing declared command for package script %s\n' "${3:-}" >&2
        return 2
      fi
      script=${script_lines[1]}
      blackhole='bash e2e/__tests__/with-blackhole-network.sh '
      if [[ "$script" == "$blackhole"* ]]; then
        launch=(bash e2e/__tests__/with-blackhole-network.sh "$bun")
        script=${script#"$blackhole"}
      fi
      literal_bun="^[[:blank:]]*bun[[:blank:]]+test([[:blank:]]+[^[:space:];&|<>()\`\\$'\"\\\\]+)*[[:blank:]]*$"
      [[ "$script" =~ $literal_bun ]] ||
        { printf 'runner.sh: package script %s is not one literal bun test command\n' "$3" >&2; return 2; }
      shift 3
      IFS=$' \t' read -r -a words <<< "$script"
      set -- "${words[@]:2}" "$@"
      ;;
    *) echo "runner.sh: expected bun test or bun run <test script>" >&2; return 2 ;;
  esac
  local -a capped_args
  bun_case_timeout_args "$@" || return "$?"
  command=("${launch[@]}" test "${capped_args[@]}")
}

cd "$ws/$directory"
command=("$@")
[ "${command[0]}" = bun ] && command[0]=$bun
if [ "$junit" = true ]; then
  report=$TEST_TMPDIR/bun-case-cap-report.xml
  if [ -e "$report" ] || [ -L "$report" ]; then
    echo "runner.sh: private Bun report path is not fresh" >&2
    exit 2
  fi
  # shellcheck source=bazel/bun/case-timeout.sh
  source "${case_preload%/*}/case-timeout.sh"
  capped_command "$@" || exit $?
  command+=(--preload "$case_preload" --reporter=junit "--reporter-outfile=$report")
  export LEGION_BUN_CAP_FILE="$caps" LEGION_BUN_CAP_ROOT="$ws"
fi

trap '' TERM INT HUP
status=0
if [ "$junit" = true ]; then
  XML_OUTPUT_FILE="$report" env --default-signal=TERM,INT,HUP "${command[@]}" || status=$?
else
  env --default-signal=TERM,INT,HUP "${command[@]}" || status=$?
fi
trap - TERM INT HUP
if [ "$junit" = true ]; then
  if [ "$status" -eq 0 ]; then
    # Bun applies its command, preload and file defaults while the case runs. The
    # checker applies the separate 60-second policy cap to the completed record.
    "$case_checker" --runner bun --target "$LEGION_CASE_CAP_TARGET" --caps "$caps" \
      --bun-directory "$directory" --records "$report" || status=$?
  fi
  if [ -f "$report" ] && ! mv -fT -- "$report" "$XML_OUTPUT_FILE"; then
    echo "runner.sh: could not retain Bun's report at $XML_OUTPUT_FILE" >&2
    [ "$status" -ne 0 ] || status=2
  fi
fi

if [ "$status" -eq 0 ] && [ -n "$check" ]; then
  "$check" "$XML_OUTPUT_FILE" || status=$?
  if [ "$status" -ne 0 ]; then
    echo "runner.sh: the command passed, and its check $check failed (status $status) over $XML_OUTPUT_FILE" >&2
  fi
fi

for output_file in "${output_files[@]}"; do
  if [ -z "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
    echo "runner.sh: --output-file requires TEST_UNDECLARED_OUTPUTS_DIR" >&2
  elif [ ! -f "$output_file" ] || [ ! -r "$output_file" ]; then
    printf 'runner.sh: requested output file is missing or unreadable: %s\n' "$output_file" >&2
  elif ! mkdir -p -- "$(dirname -- "$TEST_UNDECLARED_OUTPUTS_DIR/$output_file")" ||
    ! cp -T -- "$output_file" "$TEST_UNDECLARED_OUTPUTS_DIR/$output_file"; then
    printf 'runner.sh: could not retain output file: %s\n' "$output_file" >&2
  else
    continue
  fi
  [ "$status" -ne 0 ] || status=1
done

if [ "$tmpdir_left_empty" = true ] && [ -n "$(ls -A "$run_tmpdir/")" ]; then
  echo "runner.sh: the command left these in its TMPDIR ($run_tmpdir):" >&2
  ls -A "$run_tmpdir/" >&2
  [ "$status" -ne 0 ] || status=1
fi
exit "$status"
