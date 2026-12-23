#!/usr/bin/env bash
set -euo pipefail

budget_margin_ms=5000
if [ -n "${TEST_TIMEOUT:-}" ]; then
  for name in TEST_TIMEOUT LEGION_DEADLINE_END LEGION_TEST_END; do
    value=${!name:-}
    if [ -n "$value" ] && ! [[ $value =~ ^[0-9]+$ ]]; then
      echo "runner.sh: $name is $value, not a whole number" >&2
      exit 2
    fi
  done
  if [ -n "${LEGION_TEST_END:-}" ]; then
    budget_end=$((10#$LEGION_TEST_END * 1000 - budget_margin_ms))
  else
    budget_end=$((($(date +%s) + 10#$TEST_TIMEOUT) * 1000 - budget_margin_ms))
  fi
  if [ -n "${LEGION_DEADLINE_END:-}" ] && ((10#$LEGION_DEADLINE_END * 1000 < budget_end)); then
    budget_end=$((10#$LEGION_DEADLINE_END * 1000))
  fi
  export LEGION_BUN_BUDGET_END_MS=$budget_end
fi

bun="$TEST_SRCDIR/$1"
install=$2
directory=$3
shift 3
junit=false
check=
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

setup_step="the copy of the declared files"
setup_watch=
stop_setup_watch() {
  if [ -n "$setup_watch" ]; then
    kill "$setup_watch" 2>/dev/null || :
    wait "$setup_watch" 2>/dev/null || :
    setup_watch=
  fi
}
if [ -n "${LEGION_DEADLINE_END:-}" ]; then
  if ! [[ $LEGION_DEADLINE_END =~ ^[1-9][0-9]*$ ]]; then
    echo "runner.sh: LEGION_DEADLINE_END '$LEGION_DEADLINE_END' is no whole number of epoch seconds" >&2
    exit 2
  fi
  trap stop_setup_watch EXIT
  # deadline.sh sends TERM 5 s after LEGION_DEADLINE_END, and Bazel's own timer, which started
  # before deadline.sh, ends at about the same moment: the setup stops early enough that this
  # runner's exit and the stop of the target's servers fit before both.
  setup_margin=2
  setup_end=$((LEGION_DEADLINE_END - setup_margin))
  setup_overran() {
    printf 'runner.sh: %s was still running at %s, %s s before the end of the deadline'\''s budget (LEGION_DEADLINE_END), so the run stops there and Bun does not start\n' \
      "$setup_step" "$(date -u -d "@$setup_end" +%FT%TZ)" "$setup_margin" >&2
    exit 1
  }
  descendants() {
    local child
    for child in $(pgrep -P "$1" 2>/dev/null); do
      [ "$child" = "$2" ] || { echo "$child"; descendants "$child" "$2"; }
    done
  }
  trap setup_overran USR1
  (
    sleeper=
    watch_pid=$BASHPID
    trap '[ -z "$sleeper" ] || kill "$sleeper" 2>/dev/null; exit 0' TERM
    left=$((setup_end - $(date +%s)))
    sleep "$((left > 0 ? left : 0))" &
    sleeper=$!
    wait "$sleeper"
    # The trap is pending before the step's processes end, so the shell runs it before it reads
    # the step's status: no fallback of the step starts.
    kill -USR1 $$
    # shellcheck disable=SC2046 # one process id a word
    kill -TERM $(descendants $$ "$watch_pid") 2>/dev/null || :
  ) &
  setup_watch=$!
fi

checkout_root() {
  local pins
  pins=$(readlink -e "$TEST_SRCDIR/_main/.bazelversion") || { echo "runner.sh: no .bazelversion runfile; the target holds //:bazel_pins" >&2; exit 2; }
  dirname "$pins"
}

if [ "$checkout" = true ]; then
  [ "$install" = - ] || { echo "runner.sh: --checkout runs with the checkout's own node_modules, so with no install" >&2; exit 2; }
  [ "${#overlays[@]}" = 0 ] || { echo "runner.sh: --checkout runs in the checkout, which --overlay would write into" >&2; exit 2; }
  setup_step="the lookup of the checkout's root"
  ws=$(checkout_root)
else
  ws="$TEST_TMPDIR/ws"
  mkdir -p "$ws"
  excludes=()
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
  # With nothing to leave out, one cp of the tree. With something, tar, whose --exclude names each
  # path literally (--no-wildcards): the declared tar, which bazel/bun/defs.bzl gives every target
  # whose copy leaves a path out, so its bytes are in the test's key (the runner image's own tar
  # refuses there: .bazelrc's test:ci PATH).
  if [ "${#excludes[@]}" = 0 ]; then
    cp -RL "$TEST_SRCDIR/_main/." "$ws/"
  else
    tar --dereference --no-wildcards "${excludes[@]}" -C "$TEST_SRCDIR/_main" -cf - . |
      tar -C "$ws" -xf -
  fi
  for relative in "${overlays[@]}"; do
    setup_step="the copy of the overlay $relative"
    cp -RLf --no-preserve=mode "$TEST_SRCDIR/_main/$relative/." "$ws/"
  done
fi

if [ -n "$git_index" ]; then
  [ -f "$git_index" ] || { echo "runner.sh: --git-index: no list at $git_index" >&2; exit 2; }
  if [ -e "$ws/.git" ] || [ -L "$ws/.git" ]; then
    echo "runner.sh: --git-index: the copy holds .git, which would make it the checkout's own repository" >&2
    exit 2
  fi
  if [ "$git_index_ids" = true ]; then
    setup_step="the git index of the copy (git update-index of each declared file's object id)"
  else
    setup_step="the git index of the copy (git add of each declared file)"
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
  setup_step="the copy of the install's node_modules"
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

setup_step="the runner's environment"
export HOME="$TEST_TMPDIR/home"
mkdir -p "$HOME"
TMPDIR=$(mktemp -d /tmp/bun-test.XXXXXX)
trap 'stop_setup_watch; rm -rf -- "$TMPDIR"' EXIT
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
  setup_step="the before script (BUN_RUNNER_BEFORE)"
  (cd "$ws" && bash -euo pipefail -c "$BUN_RUNNER_BEFORE")
fi
if [ -n "$setup_watch" ]; then
  stop_setup_watch
  trap - USR1
fi

command=("$@")
[ "${command[0]}" = bun ] && command[0]=$bun
if [ "$junit" = true ]; then
  command+=(--reporter=junit "--reporter-outfile=$XML_OUTPUT_FILE")
fi

cd "$ws/$directory"
status=0
"${command[@]}" || status=$?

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
