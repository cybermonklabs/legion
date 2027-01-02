#!/usr/bin/env bash
set -euo pipefail

if [[ ${1:-} == --bundle ]]; then
  case ${2:-} in
    receiver|clients) ;;
    *) exit 2 ;;
  esac
  kind=$2
  out=${3:?name the bundle output directory}
  mkdir -p "$out"
  bun build "scripts/e2e/issue-create-$kind.ts" --target=bun --format=esm --outfile="$out/issue-create-$kind.js"
  if [[ $kind == clients ]]; then
    ISSUE_CREATE_BUNDLE_OUT=$out bun -e '
      import { cpSync, mkdirSync } from "node:fs";
      import { createRequire } from "node:module";
      import { dirname, join, resolve } from "node:path";
      let from = resolve("packages/dispatch/package.json");
      for (const name of ["@playwright/test", "playwright", "playwright-core"]) {
        from = createRequire(from).resolve(`${name}/package.json`);
        const dest = join(process.env.ISSUE_CREATE_BUNDLE_OUT, "node_modules", name);
        mkdirSync(dirname(dest), { recursive: true });
        cpSync(dirname(from), dest, { recursive: true, dereference: true });
      }
    '
  fi
  exit
fi

umask 077
private=$(mktemp -d /tmp/issue-create.XXXXXXXX)
trap 'rm -rf -- "$private"' EXIT
export TMPDIR=$private
root=${TEST_SRCDIR:?}/_main
# shellcheck source=../../../../scripts/e2e/lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source=../../../../scripts/e2e/lib/print-log.sh
. "$root/scripts/e2e/lib/print-log.sh"
export DISPATCH_TEST_DATABASE_URL=${LEGION_TEST_PG_DSN:?} BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
export ISSUE_CREATE_BASE_BIN=$TEST_SRCDIR/${ISSUE_CREATE_BASE_BIN:?}
export ISSUE_CREATE_DISPATCH_BIN=$TEST_SRCDIR/${ISSUE_CREATE_DISPATCH_BIN:?}
export ISSUE_CREATE_BROKER_BIN=$TEST_SRCDIR/${ISSUE_CREATE_BROKER_BIN:?}
export ISSUE_CREATE_SCRIPT=$TEST_SRCDIR/${ISSUE_CREATE_SCRIPT:?}
export ISSUE_CREATE_CLI=$TEST_SRCDIR/${ISSUE_CREATE_CLI:?}
for bundle in "$ISSUE_CREATE_SCRIPT" "$ISSUE_CREATE_CLI"; do
  if [[ ! -f "$bundle" ]]; then
    printf 'issue-create.sh: missing bundle runfile %s\n' "$bundle" >&2
    exit 2
  fi
done
case $1 in
  TestIssueCreateClientsLive)
    export ISSUE_CREATE_OLD_CLI=$TEST_SRCDIR/${ISSUE_CREATE_OLD_CLI:?}
    export ISSUE_CREATE_WEB_DIST=$TEST_SRCDIR/${ISSUE_CREATE_WEB_DIST:?}
    export ISSUE_CREATE_CLIENTS_EVIDENCE_DIR=$TEST_TMPDIR/clients
    ISSUE_CREATE_CHROMIUM=$(bun -e '
      import { createRequire } from "node:module";
      const { chromium } = createRequire(process.env.ISSUE_CREATE_SCRIPT)("@playwright/test");
      console.log(chromium.executablePath());
    ')
    export ISSUE_CREATE_BROWSER_TMPDIR=$private
    export ISSUE_CREATE_CHROMIUM
    mkdir -p "$ISSUE_CREATE_CLIENTS_EVIDENCE_DIR"
    ;;
  TestIssueCreateReceiverLive)
    export ISSUE_CREATE_EVIDENCE_DIR=$TEST_TMPDIR/receiver
    mkdir -p "$ISSUE_CREATE_EVIDENCE_DIR"
    ;;
  *) exit 2 ;;
esac
cd "$root/packages/envoy/cmd/dispatch"
log=$TEST_TMPDIR/issue-create.log
status=0
own_args=("$2" -test.run "^$1\$" -test.timeout 12m)
LEGION_GO_TARGET_ARG_COUNT=${#own_args[@]} "$TEST_SRCDIR/_main/bazel/go/wrapper.sh" "$TEST_SRCDIR/${ISSUE_CREATE_DRIVER:?}" \
  "${own_args[@]}" "${@:3}" >"$log" 2>&1 || status=$?
print_log "$log"
[ "$status" = 0 ] || exit "$status"
go_tests_passed "$log" "$1"
