# Scratch only, never merged: spliced by scratch-10266-timing.sh into a copy of
# jj-pin-attestation.test.sh, after it sources test-lib.sh. It times each case group, each script
# run and each archive the harness builds, and with PROFILE_EXEC=1 each start of python3, jq,
# sha256sum and the gh stand-in, into $work/profile.log, which profile_report reads at the end.
profile_log=$work/profile.log
: > "$profile_log"
export PROFILE_LOG=$profile_log
profile_ms() {
  local a=${1//[.,]/} b=${EPOCHREALTIME//[.,]/}
  echo $(((b - a) / 1000))
}
profile_start=$EPOCHREALTIME
profile_case_t0=$EPOCHREALTIME
export PROFILE_CASE=setup PROFILE_STEP=setup
case_mark() {
  printf 'CASE\t%s\t%s\n' "$(profile_ms "$profile_case_t0")" "$PROFILE_CASE" >> "$profile_log"
  profile_case_t0=$EPOCHREALTIME
  export PROFILE_CASE=$1
  echo "case: $1"
}
profile_step() {
  local kind=$1 t0=$EPOCHREALTIME prev=$PROFILE_STEP s=0
  shift
  export PROFILE_STEP="$kind ${1:-}"
  "_$kind" "$@" || s=$?
  printf 'STEP\t%s\t%s\t%s\t%s\n' "$(profile_ms "$t0")" "$kind" "${1:-}" "$PROFILE_CASE" >> "$profile_log"
  export PROFILE_STEP=$prev
  return "$s"
}
run_case() { profile_step run_case "$@"; }
run_script() { profile_step run_script "$@"; }
rerun() { profile_step rerun "$@"; }
hide() { profile_step hide "$@"; }
hide_rows() { profile_step hide_rows "$@"; }
archive() {
  local t0=$EPOCHREALTIME built=built
  [ ! -f "$work/releases/$1/$2/$3/$4/jj-v$2-$3-unknown-linux-musl.tar.gz" ] || built=cached
  _archive "$@"
  printf 'ARCHIVE\t%s\t%s\t%s %s %s %s\t%s\n' "$(profile_ms "$t0")" "$built" "$1" "$2" "$3" "$4" "$PROFILE_CASE" >> "$profile_log"
}
if [ "${PROFILE_EXEC:-0}" = 1 ]; then
  mkdir -p "$work/profile-bin"
  cat > "$work/profile-bin/.wrap" <<'WRAP'
#!/usr/bin/env bash
tool=${0##*/}
real=PROFILE_REAL_$tool
t0=$EPOCHREALTIME
"${!real}" "$@"
s=$?
b=${EPOCHREALTIME//[.,]/}
a=${t0//[.,]/}
printf 'EXEC\t%s\t%s\t%s\t%s\t%.60s%s\n' "$tool" "$(((b - a) / 1000))" "${PROFILE_CASE:-}" "${PROFILE_STEP:-}" \
  "${1:-} ${2:-} ${3:-}" "${CI_TOOLS_ROW:+ [CI_TOOLS_ROW]}${CI_TOOLS_SECOND:+ [CI_TOOLS_SECOND]}${CI_TOOLS_LINE_READER:+ [LINE_READER]}" >> "$PROFILE_LOG"
exit "$s"
WRAP
  chmod +x "$work/profile-bin/.wrap"
  for tool in python3 jq sha256sum; do
    real_path=$(command -v "$tool")
    export "PROFILE_REAL_$tool=$real_path"
    ln -s .wrap "$work/profile-bin/$tool"
  done
  export PATH=$work/profile-bin:$PATH
fi
profile_wrap_gh() {
  [ "${PROFILE_EXEC:-0}" = 1 ] || return 0
  mv "$work/bin/gh" "$work/bin/gh.real"
  export PROFILE_REAL_gh=$work/bin/gh.real
  ln -s "$work/profile-bin/.wrap" "$work/bin/gh"
}
