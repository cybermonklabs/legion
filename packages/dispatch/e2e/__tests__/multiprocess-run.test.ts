/** The launcher must run both dashboard shards at once, isolate their outputs, and only then
 *  run the sign-in. The stand-ins report what each command actually sees. */

import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { processRunning } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { masked, rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const scratch = temporaryDirectories("multiprocess-run");

test.each([
  { name: "the explicit image", image: "fixture-postgres", bin: "", tool: true, missing: "" },
  { name: "the explicit binaries", image: "", bin: "/explicit/pg bin", tool: true, missing: "" },
  { name: "the declared binaries", image: "", bin: "", tool: true, missing: "" },
  {
    name: "a declared tree missing pg_restore",
    image: "",
    bin: "",
    tool: true,
    missing: "pg_restore",
  },
  { name: "no provider", image: "", bin: "", tool: false, missing: "PGBIN" },
])("the multiprocess launcher handles $name", async ({ image, bin, tool, missing }) => {
  const root = scratch();
  const commands = join(root, "commands");
  const pg = join(root, "declared pg bin");
  const record = join(root, "providers");
  mkdirSync(commands);
  mkdirSync(pg);
  for (const executable of ["initdb", "pg_ctl", "psql", "pg_dump", "pg_restore"]) {
    if (executable === missing) continue;
    writeFileSync(join(pg, executable), "#!/bin/sh\nexit 91\n", { mode: 0o755 });
  }
  writeFileSync(
    join(commands, "bun"),
    '#!/bin/sh\ncase " $* " in *" --shard=1/2 "*) printf "%s\\n%s\\n" "$DISPATCH_E2E_PG_IMAGE" "$DISPATCH_E2E_PG_BIN" > "$RECORD";; esac\n',
    { mode: 0o755 }
  );
  writeFileSync(join(commands, "bunx"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  const { code, stderr } = await runBounded({
    argv: ["bash", join(dispatchPackage, "e2e/multiprocess-run.sh")],
    bound: "short",
    cwd: root,
    env: {
      PATH: `${commands}:${process.env.PATH ?? ""}`,
      RUNNER_TEMP: root,
      RECORD: record,
      DISPATCH_E2E_PG_IMAGE: image,
      DISPATCH_E2E_PG_BIN: bin,
      PGBIN: tool ? pg : "",
    },
    from: import.meta.url,
  });
  expect(code, stderr).toBe(missing ? 2 : 0);
  if (missing) {
    expect(existsSync(record)).toBe(false);
    expect(stderr).toContain(missing);
  } else {
    expect(readFileSync(record, "utf8")).toBe(`${image}\n${bin || (image ? "" : pg)}\n`);
  }
}, rowLimit("short"));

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
[[ "$FAIL_SHARD" != "$shard" ]] || exit "$((72 + shard))"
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
      DISPATCH_E2E_PG_IMAGE: "fixture-postgres",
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
  expect(stderr).toBe(
    fail === 0 ? "" : `dashboard shard ${fail}/2 failed (status ${72 + fail})\n`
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

test.each([
  { when: "before registration", registered: "0" },
  { when: "between launches", registered: "1" },
  { when: "after registration", registered: "2" },
])("terminating the launcher $when leaves no dashboard runner alive", ({ when, registered }) => {
  const root = scratch();
  const bin = join(root, "bin");
  const stall = join(root, "stall");
  mkdirSync(bin);
  mkdirSync(stall);
  writeFileSync(
    join(bin, "bun"),
    `#!/bin/bash
case " $* " in
  *" --shard=1/2 "*) shard=1 ;;
  *" --shard=2/2 "*) shard=2 ;;
  *) exit 0 ;;
esac
exec >/dev/null 2>&1
printf '%s\\n' "$$" > "$RECORD/pid-$shard"
exec sleep 15
`,
    { mode: 0o755 }
  );
  const inject = join(root, "inject.sh");
  writeFileSync(
    inject,
    `plant_term() {
  [[ $BASHPID == "$$" ]] || return 0
  case "$WHEN:$BASH_COMMAND" in
    "before registration:pids"+=*) ;;
    "between launches:shard_env=()") [[ $shard == 2 ]] || return 0 ;;
    "between launches:pids"+=*)
      if [[ $shard == 2 ]]; then printf '%s\\n' "$!" > "$RECORD/unwanted-launch"; fi
      return 0 ;;
    "after registration:wait "*) ;;
    *) return 0 ;;
  esac
  if [[ $WHEN != "between launches" ]]; then trap - DEBUG; fi
  for ((n=0; n<200; n++)); do
    if [[ -s "$RECORD/pid-1" && ( $WHEN != "after registration" || -s "$RECORD/pid-2" ) ]]; then
      printf '%s\\n' "\${#pids[@]}" > "$RECORD/registered"
      kill -TERM "$$"
      return
    fi
    sleep 0.02
  done
  exit 84
}
set -T
trap plant_term DEBUG
`
  );

  // Inspect live child PIDs before any harness cleanup could hide a leaked process.
  const result = Bun.spawnSync(["bash", "e2e/multiprocess-run.sh"], {
    cwd: dispatchPackage,
    timeout: 6000,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      RUNNER_TEMP: root,
      DISPATCH_E2E_PG_IMAGE: "fixture-postgres",
      DISPATCH_E2E_PG_STALL_DIR: stall,
      RECORD: root,
      WHEN: when,
      BASH_ENV: inject,
    },
  });
  const survivors = [1, 2].flatMap((shard) => {
    const record = join(root, `pid-${shard}`);
    if (!existsSync(record)) return [];
    const pid = Number(readFileSync(record, "utf8"));
    if (!processRunning(pid)) return [];
    process.kill(pid, "SIGKILL"); // Clean up only after observing the leak.
    return [{ shard, pid }];
  });
  expect(readFileSync(join(root, "registered"), "utf8").trim()).toBe(registered);
  expect(existsSync(join(root, "unwanted-launch"))).toBe(false);
  expect(survivors).toEqual([]);
  expect(result.exitCode ?? (result.signalCode === "SIGTERM" ? 143 : null)).toBe(143);
  expect(readdirSync(stall)).toEqual([]);
});
