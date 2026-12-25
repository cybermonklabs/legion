#!/usr/bin/env bash
set -euo pipefail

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
memory_root=${BUN_RUNNER_TEST_ONLY_MEMORY_ROOT:-/dev/shm}
disk_root=${BUN_RUNNER_TEST_ONLY_DISK_ROOT:-/tmp}
# verified_github held 1,811,076 KiB in TMPDIR and used 1,845,736 KiB of /dev/shm;
# requiring 3 GiB free leaves headroom but does not reserve space against other writers.
memory_need_kib=$((3 * 1024 * 1024))
memory_free() {
  local fields
  fields=$(df -PkT -- "$TMPDIR") || return 1
  read -r _ memory_type _ _ memory_free_kib _ memory_mount <<<"${fields##*$'\n'}"
}
tmpdir_in_memory=false
if TMPDIR=$(mktemp -d "$memory_root/bun-test.XXXXXX" 2>/dev/null); then
  if memory_free && ((memory_free_kib >= memory_need_kib)); then
    tmpdir_in_memory=true
  else
    rmdir -- "$TMPDIR"
  fi
fi
[ "$tmpdir_in_memory" = true ] || TMPDIR=$(mktemp -d "$disk_root/bun-test.XXXXXX")
export TMPDIR
{
  echo "tmpdir-probe: TMPDIR=$TMPDIR bytes=${#TMPDIR} in_memory=$tmpdir_in_memory"
  df -PkT /dev/shm /tmp "$TMPDIR" | sed 's/^/tmpdir-probe: df /'
  for probe_root in "$TMPDIR" "$TEST_TMPDIR" /tmp /dev/shm; do
    stat -c 'tmpdir-probe: root=%n device=%d mode=%a' "$probe_root"
  done
} >&2
probe_start=$SECONDS
(
  set +e +o pipefail
  export LC_ALL=C
  peak=0 shm_peak=0
  declare -A seen=() seen_argv=()
  while :; do
    kib=$(du -skx -- "$TMPDIR" 2>/dev/null | cut -f1)
    [ "${kib:-0}" -gt "$peak" ] && peak=$kib
    used=$(df -Pk /dev/shm 2>/dev/null | awk 'NR == 2 { print $3 }')
    [ "${used:-0}" -gt "$shm_peak" ] && shm_peak=$used
    while IFS= read -r socket; do
      [ -n "$socket" ] && seen[$socket]=1
    done < <(awk -v p="$TMPDIR/" 'NR > 1 && NF >= 8 && index($8, p) == 1 { print $8 }' /proc/net/unix 2>/dev/null)
    while IFS= read -r -d '' socket; do
      seen[$socket]=1
    done < <(find "$TMPDIR" -type s -print0 2>/dev/null)
    for cmdline in /proc/[0-9]*/cmdline; do
      while IFS= read -r -d '' arg; do
        case "$arg" in
          *"-k "*"$TMPDIR/"*|*"$TMPDIR/"*".sock"*|*"$TMPDIR/"*"PGSQL"*|*"$TMPDIR/"*"worker-"*|*"$TMPDIR/"*"template"*)
            seen_argv[$arg]=1 ;;
        esac
      done < "$cmdline" 2>/dev/null
    done
    printf 'tmpdir_peak_kib=%s shm_used_peak_kib=%s\n' "$peak" "$shm_peak" > "$TEST_TMPDIR/probe-peak.new"
    mv -f "$TEST_TMPDIR/probe-peak.new" "$TEST_TMPDIR/probe-peak"
    {
      for socket in "${!seen[@]}"; do
        printf '%s %s\n' "${#socket}" "$socket"
      done | sort -n
    } > "$TEST_TMPDIR/probe-sockets.new"
    mv -f "$TEST_TMPDIR/probe-sockets.new" "$TEST_TMPDIR/probe-sockets"
    {
      for arg in "${!seen_argv[@]}"; do
        printf '%s %s\n' "${#arg}" "$arg"
      done | sort -n
    } > "$TEST_TMPDIR/probe-argv.new"
    mv -f "$TEST_TMPDIR/probe-argv.new" "$TEST_TMPDIR/probe-argv"
    sleep 0.5
  done
) &
probe_pid=$!
probe_report() {
  kill "$probe_pid" 2>/dev/null || :
  wait "$probe_pid" 2>/dev/null || :
  echo "tmpdir-probe: $(cat "$TEST_TMPDIR/probe-peak" 2>/dev/null || :) seconds=$((SECONDS - probe_start)) status=${status:-unset}" >&2
  sed 's/^/tmpdir-probe: socket /' "$TEST_TMPDIR/probe-sockets" 2>/dev/null >&2 || :
  sed 's/^/tmpdir-probe: argv /' "$TEST_TMPDIR/probe-argv" 2>/dev/null >&2 || :
}
trap 'probe_report || :; rm -rf -- "$TMPDIR"' EXIT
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
if [ "$status" -ne 0 ] && [ "$tmpdir_in_memory" = true ] && memory_free && ((memory_free_kib < 1024)); then
  printf 'runner.sh: command failed; TMPDIR=%s; filesystem=%s mounted on %s; free=%s KiB (near full; possible ENOSPC)\n' \
    "$TMPDIR" "$memory_type" "$memory_mount" "$memory_free_kib" >&2
fi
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

if [ "$tmpdir_left_empty" = true ] && [ -n "$(ls -A "$TMPDIR/")" ]; then
  echo "runner.sh: the command left these in its TMPDIR ($TMPDIR):" >&2
  ls -A "$TMPDIR/" >&2
  [ "$status" -ne 0 ] || status=1
fi
exit "$status"
