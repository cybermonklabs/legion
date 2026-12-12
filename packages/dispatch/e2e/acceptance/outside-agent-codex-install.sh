# shellcheck shell=bash
# The one Codex CLI release that the Codex leg (outside-agent-codex.sh, beside this file) and
# scripts/e2e/envoy-session-delivery.sh run, the npm integrity of that release and of its Linux x64
# binary package, and the install both make of it, held to those two integrities. The leg sources
# this file from beside it, as it sources outside-agent-lib.sh; the harness sources it by its
# repository path. It is written for bash 3.2 and later, as the leg is, and holds under the
# harness's `set -euo pipefail` too. It sets three read-only variables and defines functions alone.

# The release, and the integrity the registry names for it and for its Linux x64 binary package:
# npm checks each tarball it installs against the integrity it records, and codex_install_pinned
# checks that what it recorded is this, so the Codex that runs is these bytes and no other.
readonly codex_release=0.171.0
readonly codex_integrity=sha512-1IOFzL2Xg86tLdw6kDo3GoKbkQENgQi7TI6rlEvN132R7ngSw7SNOIQoTcnKzSZZ8kf9N9GynCweSoaFbqk2Eg==
readonly codex_linux_x64_integrity=sha512-l66NZkQgdk2C3pbcfULDz42yEUB581MVA6I+Y43Wp4OIqEy73HCdmZ0GTjeAHY2ycuH4N00d9VsLrwT1jxshTw==

# codex_install_log FILE: FILE's first 300 characters, on one line with no tab, for a failure.
codex_install_log() {
  local text
  text=$(tr '\n\t' '  ' <"$1" 2>/dev/null) || text=''
  printf '%s' "${text:0:300}"
}

# codex_install_pinned PREFIX LOGS FAIL SEARCH_PATH HOME: installs @openai/codex@<codex_release>
# into PREFIX with `npm install --prefix PREFIX --no-save --no-audit --no-fund --ignore-scripts
# --loglevel=error`, so no lifecycle script of it runs; requires the integrity npm's hidden
# lockfile, PREFIX/node_modules/.package-lock.json, records for node_modules/@openai/codex and for
# node_modules/@openai/codex-linux-x64 to be the two pinned above before any of the install runs;
# takes the native binary, PREFIX/node_modules/@openai/codex-linux-x64/vendor/*/bin/codex, never
# npm's node wrapper; and requires its --version to print `codex-cli <codex_release>`.
# npm, the lockfile's read (`bun -e`) and the binary each start under `env -i` with PATH set to
# SEARCH_PATH and HOME to HOME, and npm with TMPDIR set to HOME/tmp as well, which this makes, so
# nothing else of the caller's environment reaches them.
# LOGS, a directory that exists, gets codex-npm-install.log (npm's output), codex-integrity.txt
# (the two integrities read), codex-version.txt (what --version printed) and codex-version.log
# (its standard error).
# A failure calls FAIL, a function of the caller's, with one argument: the command or the binary,
# what it did instead (npm's exit status, the integrity read and the pinned one, the missing
# binary, the version printed), the log that says why and that log's first 300 characters, on one
# line. FAIL is to end the run; should it return, this returns 1. On success this sets codex_bin,
# the binary's path, and codex_reported, its version line.
codex_install_pinned() {
  local prefix=$1 logs=$2 fail_with=$3 search_path=$4 home=$5 status recorded got_codex got_linux candidate shown
  local lockfile=$1/node_modules/.package-lock.json npm_log=$2/codex-npm-install.log
  codex_bin=''
  codex_reported=''
  if ! mkdir -p "$home/tmp" 2>/dev/null; then
    "$fail_with" "npm install @openai/codex@$codex_release did not run: $home/tmp, its HOME and TMPDIR, could not be made"
    return 1
  fi
  status=0
  env -i "PATH=$search_path" "HOME=$home" "TMPDIR=$home/tmp" npm install --prefix "$prefix" \
    --no-save --no-audit --no-fund --ignore-scripts --loglevel=error "@openai/codex@$codex_release" \
    >"$npm_log" 2>&1 </dev/null || status=$?
  if [ "$status" -ne 0 ]; then
    "$fail_with" "npm install @openai/codex@$codex_release exited $status; see $npm_log: $(codex_install_log "$npm_log")"
    return 1
  fi
  # What npm recorded of the two packages it checked the tarballs against, `none` for each it did
  # not record.
  recorded=$(env -i "PATH=$search_path" "HOME=$home" bun -e '
    let lock = {};
    try {
      lock = JSON.parse(require("node:fs").readFileSync(process.argv[1], "utf8")).packages ?? {};
    } catch {}
    console.log((lock["node_modules/@openai/codex"]?.integrity ?? "none") + " " +
      (lock["node_modules/@openai/codex-linux-x64"]?.integrity ?? "none"));
  ' "$lockfile" 2>/dev/null </dev/null) || recorded=''
  case $recorded in
    *' '*) got_codex=${recorded%% *} got_linux=${recorded#* } ;;
    *) got_codex=none got_linux=none ;;
  esac
  printf 'node_modules/@openai/codex %s\nnode_modules/@openai/codex-linux-x64 %s\n' "$got_codex" "$got_linux" \
    >"$logs/codex-integrity.txt"
  if [ "$got_codex" != "$codex_integrity" ]; then
    "$fail_with" "npm install @openai/codex@$codex_release recorded the integrity $got_codex for node_modules/@openai/codex in its lockfile $lockfile, not the pinned $codex_integrity; see $npm_log: $(codex_install_log "$npm_log")"
    return 1
  fi
  if [ "$got_linux" != "$codex_linux_x64_integrity" ]; then
    "$fail_with" "npm install @openai/codex@$codex_release recorded the integrity $got_linux for node_modules/@openai/codex-linux-x64 in its lockfile $lockfile, not the pinned $codex_linux_x64_integrity of the Linux x64 build; see $npm_log: $(codex_install_log "$npm_log")"
    return 1
  fi
  for candidate in "$prefix"/node_modules/@openai/codex-linux-x64/vendor/*/bin/codex; do
    if [ -x "$candidate" ]; then
      codex_bin=$candidate
      break
    fi
  done
  if [ -z "$codex_bin" ]; then
    "$fail_with" "npm install @openai/codex@$codex_release left no native codex binary under $prefix/node_modules/@openai/codex-linux-x64; see $npm_log: $(codex_install_log "$npm_log")"
    return 1
  fi
  status=0
  codex_reported=$(env -i "PATH=$search_path" "HOME=$home" "$codex_bin" --version 2>"$logs/codex-version.log" </dev/null) ||
    status=$?
  printf '%s\n' "$codex_reported" >"$logs/codex-version.txt"
  if [ "$codex_reported" != "codex-cli $codex_release" ]; then
    shown=$(printf '%s' "$codex_reported" | tr '\n\t' '  ')
    "$fail_with" "$codex_bin printed '${shown:0:80}' for --version (exit $status), not codex-cli $codex_release; see $logs/codex-version.log: $(codex_install_log "$logs/codex-version.log")"
    return 1
  fi
}
