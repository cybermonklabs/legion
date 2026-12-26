#!/usr/bin/env bash
set -euo pipefail

fail() {
  echo "::error::verify-aws-provider.sh: $1" >&2
  exit 1
}

usage() {
  echo 'usage: verify-aws-provider.sh --work-dir <dir> --source-archive <archive> --archive <archive>' >&2
  exit 2
}

check_original_endpoint() {
  local status=0 failed=0
  SSH_AUTH_SOCK="$original_ssh_auth_sock" /usr/bin/ssh-add -l >/dev/null 2>&1 || status=$?
  if [ "$status" = 2 ]; then
    echo 'original SSH agent contact probe: exit 2 (unreachable)'
  else
    echo "::error::verify-aws-provider.sh: original SSH agent contact probe exited $status, not 2" >&2
    failed=1
  fi
  if launchctl print "$service_target" >/dev/null 2>&1; then
    echo '::error::verify-aws-provider.sh: scoped SSH agent service is loaded' >&2
    failed=1
  fi
  [ "$failed" = 0 ]
}

main() {
  local work_dir='' source_archive='' archive='' root='' platform='' git_program='' status=0
  local helpers='' runner_uid='' precheck_status=0 verification_status=0 final_status=0
  while [ "$#" -gt 0 ]; do
    [ "$#" -ge 2 ] && [ -n "$2" ] || usage
    case $1 in
      --work-dir) [ -z "$work_dir" ] || usage; work_dir=$2 ;;
      --source-archive) [ -z "$source_archive" ] || usage; source_archive=$2 ;;
      --archive) [ -z "$archive" ] || usage; archive=$2 ;;
      *) usage ;;
    esac
    shift 2
  done
  [ -n "$work_dir" ] && [ -n "$source_archive" ] && [ -n "$archive" ] || usage

  root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
  cd "$root"
  guard_source=''
  export -n guard_source
  [ -f "$root/.github/scripts/release-push.sh" ] || fail 'credential guard source could not be captured'
  guard_source=$(
    cat -- "$root/.github/scripts/release-push.sh" 2>/dev/null | {
      capture_status=0
      IFS= read -r -d '' captured 2>/dev/null || capture_status=$?
      [ "$capture_status" = 1 ] && [ -n "$captured" ] || exit 1
      printf '%s.' "$captured"
    }
  ) || fail 'credential guard source could not be captured'
  guard_source=${guard_source%.}
  readonly guard_source
  platform=$(uname -s) || fail 'could not identify the runner OS'
  original_ssh_auth_sock=''
  service_target=''
  export -n original_ssh_auth_sock service_target

  case $platform in
    Darwin)
      echo 'provider preparation: inspect the actual system Git credential helper'
      git_program=$(command -v git) || fail 'git is unavailable'
      status=0
      helpers=$("$git_program" config --system --get-all credential.helper 2>/dev/null && printf '.') || status=$?
      case $status in
        0)
          [ "$helpers" = $'osxkeychain\n.' ] || fail 'system Git credential helper is not the single stock osxkeychain value'
          sudo -n "$git_program" config --system --unset-all credential.helper '^osxkeychain$' >/dev/null 2>&1 ||
            fail 'could not remove the stock system Git credential helper binding'
          ;;
        1) echo 'provider preparation: stock system Git credential helper binding is absent' ;;
        *) fail 'could not read the system Git credential helper' ;;
      esac
      status=0
      helpers=$("$git_program" config --system --get-all credential.helper 2>/dev/null) || status=$?
      [ "$status" = 1 ] && [ -z "$helpers" ] || fail 'system Git credential helper removal could not be verified'
      original_ssh_auth_sock=${SSH_AUTH_SOCK-}
      [ -n "$original_ssh_auth_sock" ] || fail 'Darwin preparation requires a nonempty inherited SSH_AUTH_SOCK'
      runner_uid=$(id -u) || fail 'could not identify the runner UID'
      case $runner_uid in ''|*[!0-9]*) fail 'runner UID is not numeric' ;; esac
      service_target="gui/$runner_uid/com.openssh.ssh-agent"
      echo "provider preparation: runner UID $runner_uid; disable and bootout its scoped gui SSH agent service"
      launchctl disable "$service_target" >/dev/null 2>&1 || fail 'could not disable the scoped SSH agent service'
      launchctl bootout "$service_target" >/dev/null 2>&1 || fail 'could not bootout the scoped SSH agent service'
      check_original_endpoint || fail 'SSH agent teardown proof failed'
      unset SSH_AUTH_SOCK
      ;;
    Linux) echo 'provider preparation: Linux; no OS configuration or service mutations' ;;
    *) fail 'unsupported runner OS' ;;
  esac

  echo 'provider precheck: complete release-push.sh no-credential'
  set +e
  ( set -- no-credential; eval "$guard_source" )
  precheck_status=$?
  set -e
  [ "$precheck_status" = 0 ] || fail 'pre-execution credential guard failed'
  echo 'provider verification: fixed build.sh verify'
  verification_status=0
  "$BASH" "$root/packages/envoy/infra/aws-provider/build.sh" verify --work-dir "$work_dir" \
    --source-archive "$source_archive" --archive "$archive" || verification_status=$?
  echo 'provider final check: complete release-push.sh no-credential; no cleanup'
  set +e
  ( set -- no-credential; eval "$guard_source" )
  final_status=$?
  set -e
  if [ "$platform" = Darwin ]; then
    check_original_endpoint || final_status=1
  fi
  [ "$final_status" = 0 ] || fail 'final credential guard failed'
  exit "$verification_status"
}

main "$@"
