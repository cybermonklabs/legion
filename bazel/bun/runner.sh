#!/usr/bin/env bash
set -euo pipefail
started=$SECONDS

bun="$TEST_SRCDIR/$1"
install=$2
directory=$3
shift 3
junit=false
check=
test_command=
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
    --test-command)
      [ "$#" -gt 1 ] || { echo "runner.sh: --test-command needs a runfiles path" >&2; exit 2; }
      shift
      test_command=$TEST_SRCDIR/$1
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
  if [[ "$test_command" == "$TEST_SRCDIR/_main/"* ]]; then
    excludes+=("--exclude=./${test_command#"$TEST_SRCDIR/_main/"}")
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
TMPDIR=$(mktemp -d /tmp/bun-test.XXXXXX)
trap 'rm -rf -- "$TMPDIR"' EXIT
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

junit_command() {
  local script literal_bun blackhole
  local -a launch=("$bun") words script_lines
  [ "$1" = bun ] || { echo "runner.sh: expected bun test" >&2; return 2; }
  case "${2:-}" in
    test)
      shift 2 ;;
    run)
      if [ ! -f "$test_command" ] || ! mapfile -t script_lines < "$test_command" ||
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
  local arg timeout= limit deadline
  command=("${launch[@]}" test)
  while [ "$#" -gt 0 ]; do
    arg=$1
    shift
    case "${arg%%=*}" in
      --timeout)
        timeout=${arg#*=}
        if [[ "$arg" != *=* ]]; then
          timeout=${1:-}
          if [ "$#" -gt 0 ]; then shift; fi
        fi
        if ! [[ "$timeout" =~ ^[1-9][0-9]{0,9}$ ]] || ((timeout >= 4294967296)); then
          printf 'runner.sh: --timeout needs a positive integer, got %s\n' "$timeout" >&2
          return 2
        fi
        ;;
      -t|--test-name-pattern|--preload|--path-ignore-patterns|--timings|--shard|--seed|--max-concurrency|--parallel-delay)
        command+=("$arg")
        if [[ "$arg" != *=* ]]; then
          [ "$#" -gt 0 ] || { echo "runner.sh: $arg needs a value" >&2; return 2; }
          command+=("$1")
          shift
        fi
        ;;
      *) command+=("$arg") ;;
    esac
  done
  if [ -n "$timeout" ]; then
    limit=$((${LEGION_BAZEL_TEST_TIMEOUT:-${TEST_TIMEOUT:?Bazel sets TEST_TIMEOUT}} - (SECONDS - started) - 5))
    if [ -n "${LEGION_DEADLINE_END:-}" ]; then
      deadline=$((LEGION_DEADLINE_END - $(date +%s)))
      if ((deadline < limit)); then limit=$deadline; fi
    fi
    limit=$((limit > 0 ? limit * 1000 : 1))
    command+=("--timeout=$((timeout < limit ? timeout : limit))")
  fi
  command+=(--reporter=junit "--reporter-outfile=$XML_OUTPUT_FILE")
}

cd "$ws/$directory"
command=("$@")
[ "${command[0]}" = bun ] && command[0]=$bun
if [ "$junit" = true ]; then
  junit_command "$@" || exit $?
fi

trap '' TERM INT HUP
status=0
env --default-signal=TERM,INT,HUP "${command[@]}" || status=$?
trap - TERM INT HUP
if [ "$junit" = true ] && [ "$status" -eq 0 ] && [ ! -s "$XML_OUTPUT_FILE" ]; then
  echo "runner.sh: Bun passed without writing its JUnit report at $XML_OUTPUT_FILE" >&2
  status=2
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
