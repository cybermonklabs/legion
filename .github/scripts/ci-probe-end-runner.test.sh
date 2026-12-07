#!/usr/bin/env bash
# Tests for ci-probe-end-runner.sh, the probe that ends a merge group's runner
# (.github/ci-notes/ci-job-test.md#end-this-runner-when-the-group-adds-the-probe-line).
# Each case builds a bare origin with git fast-import and clones its head one commit deep over file://.
# The real script reads those commits and fetches the base through fetch-depth-if-shallow.sh.
# A recording git delegates to real git, except for the stated read fault and hanging-fetch cases.
# A stand-in gh records and refuses every call; every case requires no call.
# Git inherits no pod repository, configuration, credentials or home, and can use only file transport.
#
# PROBE_PROC is a scratch tree whose entries are the pids of this harness's stand-in processes.
# The real Runner.Listener of the runner that runs the harness is never in the script's sight.
# A stand-in traps SIGTERM and SIGWINCH and records the first of the two it takes.
# Once the script has ended, the harness sends every stand-in SIGWINCH and waits for it.
# Bash runs pending traps in signal-number order, TERM (15) before WINCH (28).
# A process the script signalled records TERM; one it did not records WINCH, with no clock or race.
#
# The script must not return after its signal, as F-q's capture showed.
# A stand-in sleep writes its pid and arguments to fd 3, a fifo the harness reads, then execs real sleep.
# A line with the script's pid proves it became sleep infinity; EOF proves it returned.
# Each read is bounded, and the harness ends the script's owned process group with SIGTERM.
# Exit status 143 proves the script still waited when that signal arrived.
#
# Run from anywhere: .github/scripts/ci-probe-end-runner.test.sh
# CI runs it in the test job of .github/workflows/ci-job-test.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/ci-probe.XXXXXX")
stand_ins=()
probe=''
# End owned processes before removing the files their traps write.
end_stand_ins() {
  local pid
  for pid in "${stand_ins[@]}"; do
    kill -s WINCH "$pid" 2> /dev/null || true
    wait "$pid" 2> /dev/null || true
  done
  stand_ins=()
}
signal_probe() {
  kill -s TERM -- "-$probe" 2> /dev/null || kill -s TERM "$probe" 2> /dev/null || true
}
end_probe() {
  [ -n "$probe" ] || return 0
  signal_probe
  wait "$probe" 2> /dev/null || true
  probe=''
}
trap 'end_probe; end_stand_ins; rm -rf "$work"' EXIT

# Isolate both fixture construction and the script's git children, before any git runs.
while IFS= read -r name; do
  case $name in
    GIT_*|GH_*|GITHUB_*|LEGION_*|JJ_*|SSH_AUTH_SOCK|SSH_ASKPASS|OMP_SESSION_SQL_DSN_FILE|OMP_SESSION_STORAGE|OMP_SESSION_SQL_DSN)
      unset "$name" ;;
  esac
done < <(compgen -e)
export HOME="$work/home" XDG_CONFIG_HOME="$work/config" XDG_STATE_HOME="$work/state"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file
export GIT_CEILING_DIRECTORIES="$work"
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_STATE_HOME" "$work/bin"
real_git=$(type -P git)
real_sleep=$(type -P sleep)

cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$STAND_IN/gh-calls"
echo "stand-in gh: unexpected call: gh $*" >&2
exit 1
GH
cat > "$work/bin/git" <<'GIT'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$STAND_IN/git-calls"
if [ "$1" = fetch ] && [ "${HANG_FETCH:-}" = 1 ]; then
  echo 'fixture git fetch is waiting for its peer' >&2
  exec "$REAL_SLEEP" 600
fi
if [ "$1" = show ] && [ "${FAIL_SHOW:-}" = "$2" ]; then
  echo 'fatal: fixture object could not be read' >&2
  exit 128
fi
exec "$REAL_GIT" "$@"
GIT
cat > "$work/bin/stand-in" <<'STAND_IN'
#!/usr/bin/env bash
sleep 600 &
child=$!
trap 'echo TERM > "$1/$$"; kill "$child"; exit 0' TERM
trap 'echo WINCH > "$1/$$"; kill "$child"; exit 0' WINCH
echo ready > "$2"
wait "$child"
STAND_IN
{
  printf '#!/usr/bin/env bash\nreal_sleep=%q\n' "$real_sleep"
  cat <<'SLEEP'
printf '%s %s\n' "$$" "$*" >&3
exec "$real_sleep" "$@"
SLEEP
} > "$work/bin/sleep"
chmod +x "$work/bin/gh" "$work/bin/git" "$work/bin/stand-in" "$work/bin/sleep"
mkfifo "$work/ready" "$work/sleeps"

probe_line='# ci-probe: end-runner'
printf '%s\n' '# explanation only' > "$work/without-line"
printf '%s\n' '# explanation only' "$probe_line" > "$work/with-line"
exists=$work/without-line
with_line=$work/with-line
case_number=0
fresh() {
  end_stand_ins
  case_number=$((case_number + 1))
  case_dir=$work/case-$case_number
  mkdir -p "$case_dir/base/.github" "$case_dir/head/.github" "$case_dir/proc/sys" "$case_dir/signals"
  : > "$case_dir/gh-calls"
  : > "$case_dir/git-calls"
  origin=$case_dir/origin.git
  checkout=$case_dir/checkout
}
# serve <base|head> <path> <file>: the complete tree at that commit holds these bytes.
serve() { cp "$3" "$case_dir/$1/$2"; }
# emit_tree <base|head>: the two paths the cases can place in a fast-import tree.
emit_tree() {
  local path file
  for path in .github/ci-probe .github/ci-tools.yaml; do
    file=$case_dir/$1/$path
    [ -f "$file" ] || continue
    printf 'M 100644 inline %s\ndata %s\n' "$path" "$(wc -c < "$file")"
    cat "$file"
    printf '\n'
  done
}
make_repository() {
  "$real_git" init -q --bare "$origin"
  {
    printf 'commit refs/heads/main\nmark :1\ncommitter CI test <ci-test@example.com> 1700000001 +0000\ndata 5\nbase\n\n'
    emit_tree base
    printf '\ncommit refs/heads/group\ncommitter CI test <ci-test@example.com> 1700000002 +0000\ndata 5\nhead\n\nfrom :1\ndeleteall\n'
    emit_tree head
    printf '\ndone\n'
  } | "$real_git" -C "$origin" fast-import --quiet
  base=$("$real_git" -C "$origin" rev-parse main)
  head=$("$real_git" -C "$origin" rev-parse group)
  "$real_git" clone -q --depth=1 --single-branch --branch group "file://$origin" "$checkout"
  check "the checkout is one commit deep" "$(is "$("$real_git" -C "$checkout" rev-list --count HEAD)" 1)"
  check "the checkout is shallow" "$(is "$("$real_git" -C "$checkout" rev-parse --is-shallow-repository)" true)"
}
stand_in() {
  "$work/bin/stand-in" "$case_dir/signals" "$work/ready" < /dev/null > /dev/null 2>&1 &
  pid=$!
  stand_ins+=("$pid")
  if ! read -r -t 30 _ <> "$work/ready"; then
    echo "stand-in $pid did not say it was ready within 30 s" >&2
    exit 1
  fi
  mkdir "$case_dir/proc/$pid"
  printf '%s\n' "$1" > "$case_dir/proc/$pid/comm"
}
took() { cat "$case_dir/signals/$1" 2> /dev/null || echo none; }
# Run in the fixture checkout; all signal, wait and exit observations use the original fifo protocol.
run_probe() {
  local sleeps line read_status=0
  (
    cd "$checkout"
    exec setsid env PATH="$work/bin:$PATH" STAND_IN="$case_dir" REAL_GIT="$real_git" REAL_SLEEP="$real_sleep" \
      PROBE_BASE="$base" PROBE_HEAD="$head" "$@" \
      PROBE_PROC="$case_dir/proc" "$script_dir/ci-probe-end-runner.sh"
  ) > "$case_dir/out" 2>&1 3> "$work/sleeps" &
  probe=$!
  waited=''
  exec {sleeps}< "$work/sleeps"
  while :; do
    IFS= read -r -t 60 line <&"$sleeps" || { read_status=$?; break; }
    [ "${line%% *}" != "$probe" ] || { waited=${line#* }; break; }
  done
  exec {sleeps}<&-
  if [ -n "$waited" ]; then
    signal_probe
  elif [ "$read_status" -gt 128 ]; then
    echo "  the script neither returned nor waited in a sleep: the harness read nothing for 60 s, and ends it"
    signal_probe
  fi
  status=0
  wait "$probe" || status=$?
  probe=''
  out=$(cat "$case_dir/out")
  end_stand_ins
  check "it calls no gh" "$(is "$(wc -l < "$case_dir/gh-calls")" 0)"
}
calls() { grep -c -F -- "$1" "$case_dir/git-calls" || true; }
reads() { calls "show $1:.github/ci-probe"; }
no_line() { contains "$out" "^The group's head $head holds no line '# ci-probe: end-runner' in .github/ci-probe, so the group does not add it: this runner goes on\.$"; }
read_failed() {
  check "$1: the script exits 0" "$(is "$status" 0)"
  check "$1: the listener got nothing" "$(is "$(took "$listener")" WINCH)"
  check "$1: exactly one warning" "$(is "$(grep -c '^::warning::' <<<"$out" || true)" 1)"
  check "$1: it names the commit, its place and the last diagnostic" "$(contains "$out" "$2")"
}

echo "case: probe: a merge group that adds the line ends the listener"
fresh
serve base .github/ci-probe "$exists"
serve head .github/ci-probe "$with_line"
make_repository
# Reading the working tree instead of the named commit would miss the added line.
cp "$exists" "$checkout/.github/ci-probe"
stand_in Runner.Listener
listener=$pid
stand_in Runner.Worker
worker=$pid
run_probe
check "the listener got SIGTERM" "$(is "$(took "$listener")" TERM)"
check "the second process got nothing and lived until the harness ended it" "$(is "$(took "$worker")" WINCH)"
check "the script does not return once it has signalled: its own process becomes sleep infinity" "$(is "$waited" infinity)"
check "so no later step can start: it still waited when the harness's SIGTERM to its pid ended it" "$(is "$status" 143)"
check "the log names the listener's pid" "$(contains "$out" "SIGTERM to Runner.Listener, pid $listener\.")"
check "the log says what each commit holds" \
  "$(contains "$out" "^The group adds the line '# ci-probe: end-runner' to .github/ci-probe: its head $head holds 1 and its base $base holds 0\.$")"
check "it read the file at the head once and at the base once" "$(is "$(reads "$head") $(reads "$base")" "1 1")"
check "it fetched only the base, once, at depth 1 with no tags" \
  "$(is "$(grep '^fetch ' "$case_dir/git-calls")" "fetch --depth=1 --no-tags origin $base")"
check "the checkout now holds the base" "$("$real_git" -C "$checkout" cat-file -e "$base^{commit}" && echo true || echo false)"
check "the fetch log gives wall seconds" "$(contains "$out" "^Fetched the group's base $base in [0-9][0-9]* s\.$")"

echo "case: probe: two listeners in sight fail and name both"
fresh
serve base .github/ci-probe "$exists"
serve head .github/ci-probe "$with_line"
make_repository
stand_in Runner.Listener
first=$pid
stand_in Runner.Listener
second=$pid
stand_in Runner.Worker
worker=$pid
run_probe
check "the script fails" "$(is "$status" 1)"
check "it names both" \
  "$(contains "$out" "^::error::ci-probe-end-runner.sh found 2 processes whose comm is Runner.Listener under $case_dir/proc, pids [0-9 ]*, so it cannot tell which one runs this job, and it sends nothing$")"
check "the first one's pid among them" "$(contains "$out" "pids \([0-9]* \)*${first}[ ,]")"
check "the second one's pid among them" "$(contains "$out" "pids \([0-9]* \)*${second}[ ,]")"
check "no process got SIGTERM" "$(is "$(took "$first") $(took "$second") $(took "$worker")" "WINCH WINCH WINCH")"

echo "case: probe: no listener in sight fails and names the tree"
fresh
serve base .github/ci-probe "$exists"
serve head .github/ci-probe "$with_line"
make_repository
stand_in Runner.Worker
worker=$pid
run_probe
check "the script fails" "$(is "$status" 1)"
check "it names the tree it searched" \
  "$(contains "$out" "^::error::ci-probe-end-runner.sh found no process whose comm is Runner.Listener under $case_dir/proc, so it cannot end this runner, and it sends nothing$")"
check "no process got SIGTERM" "$(is "$(took "$worker")" WINCH)"

echo "case: probe: an empty base or head sends nothing and names it"
for input in PROBE_BASE PROBE_HEAD; do
  fresh
  serve base .github/ci-probe "$exists"
  serve head .github/ci-probe "$with_line"
  make_repository
  stand_in Runner.Listener
  listener=$pid
  run_probe "$input="
  check "with $input empty the script fails" "$(is "$status" 1)"
  check "it names $input" \
    "$(contains "$out" "^::error::ci-probe-end-runner.sh found $input empty in its environment, so it reads nothing and ends no runner$")"
  check "it calls no git" "$(is "$(wc -l < "$case_dir/git-calls")" 0)"
  check "the listener got nothing" "$(is "$(took "$listener")" WINCH)"
done

echo "case: probe: a merge group that does not add the line sends nothing"
fresh
serve base .github/ci-probe "$exists"
serve head .github/ci-probe "$exists"
make_repository
stand_in Runner.Listener
listener=$pid
run_probe
check "the script exits 0" "$(is "$status" 0)"
check "the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "the log says the head holds no line" "$(no_line)"
check "it read the head once and fetched no base: a head with no line cannot hold more" "$(is "$(reads "$head") $(calls 'fetch ')" "1 0")"

echo "case: probe: a line already at the base, a removed line and the line in another file send nothing"
for shape in "already at the base" "removed" "in another file"; do
  fresh
  serve base .github/ci-probe "$exists"
  serve head .github/ci-probe "$exists"
  case $shape in
    "already at the base")
      serve base .github/ci-probe "$with_line"
      serve head .github/ci-probe "$with_line"
      ;;
    removed) serve base .github/ci-probe "$with_line" ;;
    "in another file")
      serve base .github/ci-tools.yaml "$exists"
      serve head .github/ci-tools.yaml "$with_line"
      ;;
  esac
  make_repository
  stand_in Runner.Listener
  listener=$pid
  run_probe
  check "a line $shape: the script exits 0" "$(is "$status" 0)"
  check "a line $shape: the listener got nothing" "$(is "$(took "$listener")" WINCH)"
  if [ "$shape" = "already at the base" ]; then
    check "a line $shape: the log says what the head and the base hold" \
      "$(contains "$out" "^The group's head $head holds 1 line(s) '# ci-probe: end-runner' in .github/ci-probe and its base $base holds 1, so the group does not add it: this runner goes on\.$")"
  else
    check "a line $shape: the log says the head holds no line" "$(no_line)"
    check "a line $shape: it fetched no base" "$(is "$(calls 'fetch ')" 0)"
  fi
  check "a line $shape: it read no file but .github/ci-probe" "$(is "$(calls ci-tools.yaml)" 0)"
done

echo "case: probe: a line that is not exactly the probe line sends nothing"
fresh
serve base .github/ci-probe "$exists"
{ cat "$exists"; printf '  %s\n%s now\n%s\r\n' "$probe_line" "$probe_line" "$probe_line"; } > "$case_dir/near-lines"
serve head .github/ci-probe "$case_dir/near-lines"
make_repository
stand_in Runner.Listener
listener=$pid
run_probe
check "the script exits 0" "$(is "$status" 0)"
check "the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "the log says the head holds no line" "$(no_line)"

echo "case: probe: a base with no .github/ci-probe counts as no line"
fresh
serve head .github/ci-probe "$with_line"
make_repository
stand_in Runner.Listener
listener=$pid
stand_in Runner.Worker
worker=$pid
run_probe
check "the listener got SIGTERM" "$(is "$(took "$listener")" TERM)"
check "the script does not return: it waited in sleep infinity until the harness's SIGTERM ended it" "$(is "$waited $status" "infinity 143")"
check "the second process got nothing" "$(is "$(took "$worker")" WINCH)"
check "the log counts no line at the base" "$(contains "$out" "its head $head holds 1 and its base $base holds 0\.$")"
check "and gives no warning" "$(is "$(contains "$out" '::warning::')" false)"

echo "case: probe: a head with no .github/ci-probe fetches nothing and ends nothing"
fresh
serve base .github/ci-probe "$with_line"
make_repository
"$real_git" -C "$checkout" remote set-url origin "file://$case_dir/missing.git"
stand_in Runner.Listener
listener=$pid
run_probe
check "the script exits 0" "$(is "$status" 0)"
check "the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "the log says the head holds no line" "$(no_line)"
check "no fetch ran against the unusable origin" "$(is "$(calls 'fetch ')" 0)"
check "and gives no warning" "$(is "$(contains "$out" '::warning::')" false)"

echo "case: probe: a failed fetch sends nothing and warns"
fresh
serve head .github/ci-probe "$with_line"
make_repository
"$real_git" -C "$checkout" remote set-url origin "file://$case_dir/missing.git"
stand_in Runner.Listener
listener=$pid
run_probe
read_failed "failed fetch" "^::warning::git could not fetch the group's base $base (and the repository exists.), so this step cannot tell whether the group adds the probe line, and it ends no runner$"
check "it tried the base fetch once" "$(is "$(calls 'fetch ')" 1)"

echo "case: probe: a head the checkout does not hold sends nothing and warns"
fresh
serve head .github/ci-probe "$with_line"
make_repository
stand_in Runner.Listener
listener=$pid
missing=0123456789abcdef0123456789abcdef01234567
diagnostic=$("$real_git" -C "$checkout" ls-tree "$missing" -- .github/ci-probe 2>&1) || true
run_probe "PROBE_HEAD=$missing"
read_failed "missing head" "^::warning::git could not read .github/ci-probe at the group's head $missing (fatal: "
check "the missing head warning includes git's own diagnostic" \
  "$(has_line "$out" "::warning::git could not read .github/ci-probe at the group's head $missing ($diagnostic), so this step cannot tell whether the group adds the probe line, and it ends no runner")"
check "it fetched nothing" "$(is "$(calls 'fetch ')" 0)"

echo "case: probe: a git show that fails for another reason sends nothing and warns"
for which in head base; do
  fresh
  serve base .github/ci-probe "$exists"
  serve head .github/ci-probe "$with_line"
  make_repository
  sha=$head
  [ "$which" = head ] || sha=$base
  stand_in Runner.Listener
  listener=$pid
  run_probe "FAIL_SHOW=$sha:.github/ci-probe"
  read_failed "unreadable $which" "^::warning::git could not read .github/ci-probe at the group's $which $sha (fatal: fixture object could not be read), so this step cannot tell whether the group adds the probe line, and it ends no runner$"
  if [ "$which" = head ]; then
    check "unreadable head: the base is not fetched" "$(is "$(calls 'fetch ')" 0)"
  else
    check "unreadable base: the head was read once" "$(is "$(reads "$head")" 1)"
  fi
done

echo "case: probe: a hanging fetch reaches its own bound, sends nothing and warns"
fresh
serve head .github/ci-probe "$with_line"
make_repository
stand_in Runner.Listener
listener=$pid
run_probe HANG_FETCH=1 PROBE_FETCH_SECONDS=1
read_failed "bounded fetch" "^::warning::git could not fetch the group's base $base (timeout: sending signal TERM to command "
check "it tried the base fetch once" "$(is "$(calls 'fetch ')" 1)"

echo "case: probe: a line with an embedded NUL byte is not an exact probe line and sends nothing"
fresh
serve base .github/ci-probe "$exists"
printf '# ci-probe:\0 end-runner\n' > "$case_dir/nul-line"
serve head .github/ci-probe "$case_dir/nul-line"
make_repository
stand_in Runner.Listener
listener=$pid
run_probe
check "embedded NUL: the script exits 0" "$(is "$status" 0)"
check "embedded NUL: the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "embedded NUL: the script did not enter sleep infinity" "$(is "$waited" "")"

echo "case: probe: a directory at .github/ci-probe holding a file named like the probe line sends nothing"
fresh
emit_tree_saved=$(declare -f emit_tree)
emit_tree() {
  if [ "$1" = base ]; then
    printf 'M 100644 inline .github/ci-probe\ndata %s\n' "$(wc -c < "$exists")"
    cat "$exists"
    printf '\n'
  else
    printf 'M 100644 inline .github/ci-probe/%s\ndata 6\nchild\n\n' "$probe_line"
  fi
}
make_repository
eval "$emit_tree_saved"
stand_in Runner.Listener
listener=$pid
run_probe
check "directory entry: the script exits 0" "$(is "$status" 0)"
check "directory entry: the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "directory entry: the script did not enter sleep infinity" "$(is "$waited" "")"

echo "case: probe: a symlink at .github/ci-probe whose target is the probe line sends nothing"
fresh
emit_tree_saved=$(declare -f emit_tree)
emit_tree() {
  if [ "$1" = base ]; then
    printf 'M 100644 inline .github/ci-probe\ndata %s\n' "$(wc -c < "$exists")"
    cat "$exists"
    printf '\n'
  else
    printf 'M 120000 inline .github/ci-probe\ndata %s\n%s\n' "${#probe_line}" "$probe_line"
  fi
}
make_repository
eval "$emit_tree_saved"
stand_in Runner.Listener
listener=$pid
run_probe
check "symlink target: the script exits 0" "$(is "$status" 0)"
check "symlink target: the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "symlink target: the script did not enter sleep infinity" "$(is "$waited" "")"

echo "case: probe: the probe line followed by a NUL byte is not an exact probe line and sends nothing"
fresh
serve base .github/ci-probe "$exists"
printf '# ci-probe: end-runner\0\n' > "$case_dir/nul-after-line"
serve head .github/ci-probe "$case_dir/nul-after-line"
make_repository
stand_in Runner.Listener
listener=$pid
run_probe
check "NUL after the line: the script exits 0" "$(is "$status" 0)"
check "NUL after the line: the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "NUL after the line: the script did not enter sleep infinity" "$(is "$waited" "")"

summary "the probe ends the listener only on a group that adds the probe line"
