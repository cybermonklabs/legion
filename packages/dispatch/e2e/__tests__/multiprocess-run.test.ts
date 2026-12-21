/** The launcher must run both dashboard shards at once, isolate their outputs, and only then
 *  run the sign-in. The stand-ins report what each command actually sees. */

import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { masked, rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const scratch = temporaryDirectories("multiprocess-run");

const standIn = `#!/usr/bin/env bash
set -eu
case " $* " in
  *" --shard=1/2 "*) shard=1 ;;
  *" --shard=2/2 "*) shard=2 ;;
  *) shard=sign-in ;;
esac
printf '%s\\n' "\${0##*/} $*" "\${DISPATCH_E2E_PG_STALL_DIR:-}" \\
  "\${TEST_UNDECLARED_OUTPUTS_DIR:-}" "\${DISPATCH_E2E_PROCESSES:-}" \\
  "\${DISPATCH_E2E_SIGNIN:-}" > "$RECORD/$shard"
if [[ "$shard" == sign-in ]]; then
  [[ -e "$RECORD/done-1" && -e "$RECORD/done-2" ]]
  exit
fi
touch "$RECORD/ready-$shard"
for ((n=0; n<200; n++)); do
  [[ -e "$RECORD/ready-1" && -e "$RECORD/ready-2" ]] && break
  sleep 0.05
done
[[ -e "$RECORD/ready-1" && -e "$RECORD/ready-2" ]] || exit 71
touch "$RECORD/done-$shard"
[[ "$FAIL_SHARD" != "$shard" ]] || exit 72
`;

async function launch(fromRunner: boolean, fail: number) {
  const directory = scratch();
  const bin = join(directory, "bin");
  mkdirSync(bin);
  for (const tool of ["bun", "bunx"]) {
    writeFileSync(join(bin, tool), standIn, { mode: 0o755 });
  }
  const stall = join(directory, fromRunner ? "job-stall" : "pg-stall");
  const reports = join(directory, "reports");
  const { code, stderr } = await runBounded({
    argv: ["bash", "e2e/multiprocess-run.sh"],
    bound: "short",
    cwd: dispatchPackage,
    env: {
      HOME: process.env.HOME ?? "",
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      RECORD: directory,
      FAIL_SHARD: String(fail),
      TEST_UNDECLARED_OUTPUTS_DIR: reports,
      ...(fromRunner
        ? { DISPATCH_E2E_PG_STALL_DIR: stall, RUNNER_TEMP: directory }
        : { TEST_TMPDIR: directory }),
    },
    from: import.meta.url,
  });
  expect(code, `e2e/multiprocess-run.sh stderr:\n${masked(stderr) || "(nothing)"}`).toBe(
    fail === 0 ? 0 : 1
  );
  const read = (name: string) => readFileSync(join(directory, name), "utf8").split("\n");
  const stalls = [1, 2].map((shard) => {
    const [command, pgStall, report, processes, signIn] = read(String(shard));
    expect(command).toBe(
      `bun run e2e:multiprocess:run -- --output e2e/test-results/e2e_multiprocess/two-processes-${shard} --shard=${shard}/2`
    );
    expect(pgStall.startsWith(`${stall}/`)).toBe(true);
    expect(report).toBe(join(reports, `dashboard-shard-${shard}`));
    expect([processes, signIn]).toEqual(["", ""]);
    return pgStall;
  });
  expect(stalls[0]).not.toBe(stalls[1]);
  if (fail !== 0) {
    expect(() => read("sign-in")).toThrow();
    return;
  }
  const [command, , , processes, signIn] = read("sign-in");
  expect(command).toBe(
    "bunx playwright test --config e2e/playwright.config.ts --output " +
      "e2e/test-results/e2e_multiprocess/sign-in e2e/signin.multiprocess.e2e.ts"
  );
  expect([processes, signIn]).toEqual(["2", "oidc"]);
}

test(
  "without RUNNER_TEMP, both dashboard shards use their own stall directory under TEST_TMPDIR",
  () => launch(false, 0),
  rowLimit("short")
);

test.each([0, 1, 2])(
  "dashboard shards use separate concurrent stacks under RUNNER_TEMP: failing shard %i",
  (fail) => launch(true, fail),
  rowLimit("short")
);
