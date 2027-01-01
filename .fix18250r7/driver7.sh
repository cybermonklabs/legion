#!/usr/bin/env bash
# Fix18250R3, #18250 round 8, run 7 (Reviewer18250 round 6 note). In the pod, at the scratch commit that holds this
# file on the head ca7922d2 (parent 4d72420a): the script test release-check-daemon-rollback.test.sh
#   at 4d72420a and at the head, with no ignore file, with $XDG_CONFIG_HOME/git/ignore holding *.sql, and with
#   $HOME/.config/git/ignore holding *.sql (XDG_CONFIG_HOME unset); at 4d72420a also with an empty HOME (control).
set -u
main() {
  local head old T
  head=$(git rev-parse HEAD)
  old=4d72420a50f6879dc7864370aa103a191025024a
  T=${RUNNER_TEMP:-/tmp}/r7
  rm -rf "$T" && mkdir -p "$T/xdg/git" "$T/home/.config/git" "$T/empty"
  printf '*.sql\n' >"$T/xdg/git/ignore"
  printf '*.sql\n' >"$T/home/.config/git/ignore"
  echo "S7 $head parent $(git rev-parse HEAD~1) at $(date -u +%FT%TZ)"
  git diff --quiet || { echo "UNKNOWN: dirty tree at start"; exit 9; }
  echo "git $(git --version) at $(readlink -f "$(command -v git)")"
  echo "PROBE HOME=${HOME-<unset>} XDG_CONFIG_HOME=${XDG_CONFIG_HOME-<unset>}"
  (cd "$T" && GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git init -q probe && : >probe/x.sql &&
    echo "PROBE xdg plant: $(GIT_CONFIG_GLOBAL=/dev/null XDG_CONFIG_HOME=$T/xdg git -C probe check-ignore -v x.sql 2>&1)" &&
    echo "PROBE home plant: $(GIT_CONFIG_GLOBAL=/dev/null env -u XDG_CONFIG_HOME HOME=$T/home git -C probe check-ignore -v x.sql 2>&1)" &&
    echo "PROBE empty home: [$(GIT_CONFIG_GLOBAL=/dev/null env -u XDG_CONFIG_HOME HOME=$T/empty git -C probe check-ignore -v x.sql 2>&1)]")

  shtest() { # label [env args...]
    local label=$1 e; shift
    env "$@" bash .github/scripts/release-check-daemon-rollback.test.sh >"$T/sh-$label.log" 2>&1
    e=$?
    echo "RESULT sh $label exit=$e $(date -u +%FT%TZ)"
    awk '{print "  SH " substr($0,1,300)}' "$T/sh-$label.log" | awk 'n++ < 12'
  }
  at() { git checkout -q --detach "$1" && [ "$(git rev-parse HEAD)" = "$(git rev-parse "$1^{commit}")" ] || { echo "UNKNOWN: checkout $1"; exit 9; }; echo "--- at $(git rev-parse --short=8 HEAD)"; }

  echo "=== at 4d72420a"
  at "$old"
  shtest C0-old
  shtest XDG-old XDG_CONFIG_HOME="$T/xdg"
  shtest HOME-old -u XDG_CONFIG_HOME HOME="$T/home"
  shtest EMPTYHOME-old -u XDG_CONFIG_HOME HOME="$T/empty"
  echo "=== at the head"
  at "$head"
  shtest C1-head
  shtest XDG-head XDG_CONFIG_HOME="$T/xdg"
  shtest HOME-head -u XDG_CONFIG_HOME HOME="$T/home"
  echo "=== done $(date -u +%FT%TZ)"
}
main "$@"
exit 0
