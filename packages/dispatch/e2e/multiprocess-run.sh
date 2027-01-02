#!/usr/bin/env bash
set -euo pipefail

if [[ -n "${DISPATCH_E2E_PG_IMAGE:-}" && "${1:-}" != two-builds ]]; then
  echo "e2e/multiprocess-run.sh: unset DISPATCH_E2E_PG_IMAGE outside two-builds; layout archives require DISPATCH_E2E_PG_BIN or the Bazel tool (PGBIN)" >&2
  exit 2
fi
if [[ -z "${DISPATCH_E2E_PG_IMAGE:-}" && -z "${DISPATCH_E2E_PG_BIN:-}" ]]; then
  if [[ -z "${PGBIN:-}" ]]; then
    echo "e2e/multiprocess-run.sh: set DISPATCH_E2E_PG_BIN or run with the Bazel tool (PGBIN); two-builds also accepts DISPATCH_E2E_PG_IMAGE" >&2
    exit 2
  fi
  for program in initdb pg_ctl psql pg_dump pg_restore; do
    if [[ ! -f "$PGBIN/$program" || ! -x "$PGBIN/$program" ]]; then
      echo "e2e/multiprocess-run.sh: declared PostgreSQL executable is missing or not executable: $PGBIN/$program" >&2
      exit 2
    fi
  done
  export DISPATCH_E2E_PG_BIN=$PGBIN
fi
export DISPATCH_E2E_CHROMIUM_NETLINK="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK:?the target must declare the library Chromium preloads}"

: "${TEST_TMPDIR:?Bazel must supply a scratch directory}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
output=$TEST_UNDECLARED_OUTPUTS_DIR/test-results
shard_pattern='^--shard=[1-9][0-9]*/[1-9][0-9]*$'

use_layout_archive() {
  export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"
}

case "${1:-}" in
  dashboard)
    [[ $# == 2 && $2 =~ $shard_pattern ]] || exit 2
    export DISPATCH_E2E_DASHBOARD_SHARD=1
    use_layout_archive
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" "$2"
    ;;
  disk-stall)
    [[ $# == 1 ]] || exit 2
    use_layout_archive
    export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"
    export DISPATCH_E2E_PG_STALL_LIBRARY="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_STALL_LIBRARY:?the target must declare the fsync stall library}"
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" e2e/read-marker-disk-stall.multiprocess.e2e.ts
    ;;
  define-recovery-committed-answer|define-recovery-single-loss)
    [[ $# == 1 ]] || exit 2
    use_layout_archive
    committed='Define ends \(g\): another process returns the committed definition after SIGKILL$'
    filter=(--grep-invert "$committed|Define ends after 3 model processes stop\$")
    if [[ $1 == define-recovery-committed-answer ]]; then filter=(--grep "$committed"); fi
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" "${filter[@]}" e2e/define-lost-answer.multiprocess.e2e.ts
    ;;
  define-repeated-recovery)
    [[ $# == 1 ]] || exit 2
    use_layout_archive
    exec bun run e2e:multiprocess:run -- \
      --project=chromium --output "$output" --grep 'Define ends after 3 model processes stop$' \
      e2e/define-lost-answer.multiprocess.e2e.ts
    ;;
  sign-in)
    [[ $# == 1 ]] || exit 2
    export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
    use_layout_archive
    export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
    exec bunx playwright test --config e2e/playwright.config.ts \
      --project=chromium --output "$output" e2e/signin.multiprocess.e2e.ts
    ;;
  personal-done)
    [[ $# == 1 || ( $# == 2 && ( $2 == refuse-person || $2 == grant-private || $2 == reopen-on-replay ) ) ]] || exit 2
    use_layout_archive
    previous="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?}"
    daemon="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PERSONAL_DONE_DAEMON:?}"
    [[ -x "$previous/envoy-dispatch" && -f "$previous/web/index.html" &&
      -x "$daemon" && "$(cat "$previous/COMMIT")" == "${PERSONAL_DONE_PREVIOUS_COMMIT:?}" ]] ||
      { echo "Personal Done requires the declared previous executable, web build, and daemon rig" >&2; exit 2; }
    export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc PERSONAL_DONE_DAEMON_TEST_BIN="$daemon"
    export DISPATCH_E2E_BINARY_B="$previous/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$previous/web"
    export DISPATCH_E2E_PERSONAL_DONE=1
    export DISPATCH_E2E_GITHUB_EVENTS=1 DISPATCH_TEST_DELIVERY_SHORT_HOLDS=1
    export DISPATCH_PARENT_STATUS_RULE_PROJECTS=DONECHILD
    if [[ ${2:-} == refuse-person || ${2:-} == grant-private ]]; then
      export DISPATCH_E2E_SERVER_BIN="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PERSONAL_DONE_SERVER:?}"
      [[ -x "$DISPATCH_E2E_SERVER_BIN" ]] || exit 2
    fi
    [[ -x "${DISPATCH_E2E_SERVER_BIN:?}" && ! "$DISPATCH_E2E_SERVER_BIN" -ef "$DISPATCH_E2E_BINARY_B" ]] ||
      { echo "Personal Done requires distinct current and previous Dispatch executables" >&2; exit 2; }
    bun -e '
      import { createHash } from "node:crypto";
      import { createReadStream } from "node:fs";
      const digests = await Promise.all(process.argv.slice(1).map(async (path) => {
        const hash = createHash("sha256");
        for await (const block of createReadStream(path)) hash.update(block);
        return hash.digest("hex");
      }));
      if (digests[0] === digests[1]) throw new Error("Dispatch A and B contain the same executable");
      console.log(`Dispatch executable SHA-256: current=${digests[0]} previous=${digests[1]} daemon=${digests[2]}`);
    ' -- "$DISPATCH_E2E_SERVER_BIN" "$DISPATCH_E2E_BINARY_B" "$PERSONAL_DONE_DAEMON_TEST_BIN"
    if [[ $# == 2 ]]; then
      test_title="a person's Close records ordinary Done between production results with a delivered repair"
      if [[ $2 == grant-private ]]; then
        test_title="Personal Done: a signed-in person without project access cannot close the eligible issue"
      fi
      status=0
      env -u XML_OUTPUT_FILE bunx playwright test --config e2e/playwright.config.ts --project=chromium \
        --output "$output" --grep "$test_title\$" e2e/close-withdraws-asks.e2e.ts || status=$?
      [[ $status == 1 ]] || { echo "The control did not produce the expected test failure" >&2; exit 1; }
      exec bun -e '
        const [file, title, fault] = process.argv.slice(1);
        const report = await Bun.file(file).json();
        function rowsIn({ specs = [], suites = [] }) { return specs.concat(suites.flatMap(rowsIn)); }
        const rows = rowsIn(report);
        const failures = rows.flatMap((row) => row.tests.flatMap((test) => test.results));
        const expected = {
          "refuse-person": ["the signed-in Close issue PATCH status", "Received: 409"],
          "grant-private": ["the unauthorized browser\u0027s v1 status PATCH", "Received: 200"],
          "reopen-on-replay": ["the daemon replay changed the stored close"],
        }[fault];
        const message = failures[0]?.error?.message ?? "";
        if (rows.length !== 1 || rows[0].title !== title || failures.length !== 1 ||
            failures[0].status !== "failed" || !expected.every((text) => message.includes(text))) {
          throw new Error("The isolated control did not reach its named assertion");
        }
        console.log(`Detected ${fault} in the named Chromium assertion`);
      ' -- "$TEST_UNDECLARED_OUTPUTS_DIR/playwright-report.json" "$test_title" "$2"
    fi
    bunx playwright test --config e2e/playwright.config.ts --project=chromium \
      --output "$output" --grep 'a sign-in started on Dispatch A completes on Dispatch B|Personal Done:|records ordinary Done between production results' \
      e2e/signin.multiprocess.e2e.ts e2e/close-withdraws-asks.e2e.ts
    exec bun -e '
      const report = await Bun.file(process.argv[1]).json();
      function rowsIn({ specs = [], suites = [] }) { return specs.concat(suites.flatMap(rowsIn)); }
      const rows = rowsIn(report);
      if (rows.length !== 26 || new Set(rows.map((row) => row.title)).size !== 26 ||
          rows.some((row) => row.tests.length !== 1 || row.tests[0].results.length !== 1 ||
            row.tests[0].results[0].status !== "passed")) {
        throw new Error("Not all 26 selected Personal Done cases ran and passed once");
      }
      console.log("26 distinct Personal Done Chromium cases ran and passed once");
    ' -- "$TEST_UNDECLARED_OUTPUTS_DIR/playwright-report.json"
    ;;
  two-builds)
    [[ $# == 3 && ($2 == --grep || $2 == --grep-invert) && -n $3 ]] || exit 2
    printf 'startup phase %s web release launcher entered\n' "$EPOCHREALTIME" >&2
    : "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
    previous="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
    [[ -d "$previous/web" && -f "$previous/COMMIT" ]] ||
      { echo "multiprocess-run: $previous holds no web directory beside a COMMIT file" >&2; exit 2; }
    bun e2e/tools/retention-pair.ts --a "${DISPATCH_E2E_WEB_DIST:?}" --b "$previous/web" \
      --out "$TEST_TMPDIR/dispatch-retention" --declared-only
    printf 'startup phase %s declared asset retention verified\n' "$EPOCHREALTIME" >&2
    export DISPATCH_E2E_WEB_DIST_B="$previous/web"
    source e2e/tools/dispatch-release-chromium.sh
    export DISPATCH_E2E_MODELS=fake
    export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_EMBEDDER=1 DISPATCH_E2E_SUPERVISED_STACK=web
    export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
    exec bun e2e/cross-build-driver.ts --config e2e/playwright.config.ts \
      --project=chromium --output "$output" "$2" "$3" e2e/two-builds.multiprocess.e2e.ts
    ;;
  verified-github-ui|verified-github-events)
    [[ $# -gt 2 && $2 =~ $shard_pattern ]] || exit 2
    export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
    if [[ $1 == verified-github-events ]]; then
      export DISPATCH_E2E_GITHUB_EVENTS=1 DISPATCH_TEST_DELIVERY_SHORT_HOLDS=1
    fi
    use_layout_archive
    shard=${2#--shard=}
    export DISPATCH_E2E_LEG_NAME=$1-shard-${shard%/*}
    export DISPATCH_E2E_LEG_ROWS_DIR=$TEST_UNDECLARED_OUTPUTS_DIR/rows
    mkdir -p "$DISPATCH_E2E_LEG_ROWS_DIR"
    bunx playwright test --config e2e/playwright.config.ts \
      --project=chromium --output "$output" "${@:2}"
    if [[ ! -s "$DISPATCH_E2E_LEG_ROWS_DIR/$DISPATCH_E2E_LEG_NAME.ran.jsonl" ]]; then
      echo "::error::$DISPATCH_E2E_LEG_NAME passed no case" >&2
      exit 1
    fi
    ;;
  *)
    echo 'usage: multiprocess-run.sh <dashboard --shard=N/M|disk-stall|define-recovery-committed-answer|define-recovery-single-loss|define-repeated-recovery|sign-in|personal-done|two-builds (--grep|--grep-invert) PATTERN|verified-github-ui|verified-github-events --shard=N/M <spec>...>' >&2
    exit 2
    ;;
esac
