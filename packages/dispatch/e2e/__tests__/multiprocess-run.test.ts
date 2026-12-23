import { expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";

import { processRunning } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("multiprocess-run-");

function previousRelease(root: string): string {
  const previous = join(root, "previous release");
  mkdirSync(join(previous, "web"), { recursive: true });
  writeFileSync(join(previous, "COMMIT"), `${"a".repeat(40)}\n`);
  return previous;
}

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
])("the multiprocess launcher handles $name", ({ image, bin, tool, missing }) => {
  const root = makeDirectory();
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
    '#!/bin/sh\ncase " $* " in *" two-builds.multiprocess "*) printf "%s\\n%s\\n" "$DISPATCH_E2E_PG_IMAGE" "$DISPATCH_E2E_PG_BIN" > "$RECORD";; esac\n',
    { mode: 0o755 }
  );
  writeFileSync(join(commands, "bunx"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  const script = join(import.meta.dir, "../multiprocess-run.sh");
  const result = Bun.spawnSync(["bash", script, previousRelease(root)], {
    cwd: root,
    env: {
      PATH: `${commands}:${process.env.PATH ?? ""}`,
      TEST_TMPDIR: root,
      RECORD: record,
      DISPATCH_E2E_PG_IMAGE: image,
      DISPATCH_E2E_PG_BIN: bin,
      PGBIN: tool ? pg : "",
    },
  });
  expect(result.exitCode).toBe(missing ? 2 : 0);
  if (missing) {
    expect(existsSync(record)).toBe(false);
    expect(result.stderr.toString()).toContain(missing);
  } else {
    expect(readFileSync(record, "utf8")).toBe(`${image}\n${bin || (image ? "" : pg)}\n`);
  }
});

test.each([
  { web: "/runfiles/dispatch web/dist", expected: "/runfiles/dispatch web/dist" },
  { web: "", expected: "web/dist" },
])("retention compares the dashboard being served: $expected", ({ web, expected }) => {
  const root = makeDirectory();
  const dispatch = join(root, "packages/dispatch");
  const e2e = join(dispatch, "e2e");
  const bin = join(root, "bin");
  const temp = join(root, "temp");
  for (const dir of [e2e, bin, temp]) mkdirSync(dir, { recursive: true });
  copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
  writeFileSync(
    join(bin, "bun"),
    '#!/bin/bash\nif [ "$1" = e2e/tools/retention-pair.ts ]; then printf "%s\\n" "$3" > "$RECORD"; printf "\\n"; fi\n',
    { mode: 0o755 }
  );
  writeFileSync(join(bin, "bunx"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  const record = join(root, "record");
  const result = Bun.spawnSync(["bash", "e2e/multiprocess-run.sh", previousRelease(root)], {
    cwd: dispatch,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      TEST_TMPDIR: temp,
      DISPATCH_E2E_WEB_DIST: web,
      DISPATCH_E2E_PG_IMAGE: "fixture-postgres",
      RECORD: record,
    },
  });
  expect(result.exitCode).toBe(0);
  expect(readFileSync(record, "utf8")).toBe(`${expected}\n`);
});

test.each([0, 1, 2])(
  "dashboard shards run in separate concurrent stacks and report failure of shard %i",
  (fail) => {
    const root = makeDirectory();
    const dispatch = join(root, "packages/dispatch");
    const e2e = join(dispatch, "e2e");
    const bin = join(root, "bin");
    const temp = join(root, "temp");
    const stall = join(temp, "pg-stall");
    const reports = join(root, "reports");
    for (const dir of [e2e, bin, temp, reports]) mkdirSync(dir, { recursive: true });
    copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
    writeFileSync(
      join(bin, "bun"),
      `#!/bin/bash
case " $* " in
  *" --shard=1/2 "*) shard=1 ;;
  *" --shard=2/2 "*) shard=2 ;;
  *) exit 0 ;;
esac
printf '%s\\n' "$*" > "$RECORD/args-$shard"
printf '%s\\n' "\${DISPATCH_E2E_PG_STALL_DIR:-}" > "$RECORD/stall-$shard"
printf '%s\\n' "\${TEST_UNDECLARED_OUTPUTS_DIR:-}" > "$RECORD/reports-$shard"
touch "$RECORD/ready-$shard"
for ((n=0; n<200; n++)); do
  [[ -e "$RECORD/ready-1" && -e "$RECORD/ready-2" ]] && break
  sleep 0.05
done
[[ -e "$RECORD/ready-1" && -e "$RECORD/ready-2" ]] || exit 71
[[ "$FAIL_SHARD" != "$shard" ]] || exit "$((72 + shard))"
`,
      { mode: 0o755 }
    );
    writeFileSync(join(bin, "bunx"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    const result = Bun.spawnSync(["bash", "e2e/multiprocess-run.sh", previousRelease(root)], {
      cwd: dispatch,
      env: {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
        TEST_TMPDIR: temp,
        DISPATCH_E2E_PG_IMAGE: "fixture-postgres",
        TEST_UNDECLARED_OUTPUTS_DIR: reports,
        FAIL_SHARD: String(fail),
        RECORD: root,
      },
    });
    expect(result.exitCode).toBe(fail === 0 ? 0 : 1);
    expect(result.stderr.toString()).toBe(
      fail === 0 ? "" : `dashboard shard ${fail}/2 failed (status ${fail === 1 ? 73 : 74})\n`
    );
    expect(readFileSync(join(root, "args-1"), "utf8")).toContain("--shard=1/2");
    expect(readFileSync(join(root, "args-2"), "utf8")).toContain("--shard=2/2");
    const first = readFileSync(join(root, "stall-1"), "utf8").trim();
    const second = readFileSync(join(root, "stall-2"), "utf8").trim();
    expect(first.startsWith(`${stall}/`)).toBe(true);
    expect(second.startsWith(`${stall}/`)).toBe(true);
    const report1 = readFileSync(join(root, "reports-1"), "utf8").trim();
    const report2 = readFileSync(join(root, "reports-2"), "utf8").trim();
    expect(report1.startsWith(`${reports}/`)).toBe(true);
    expect(report2.startsWith(`${reports}/`)).toBe(true);
    expect(report1).not.toBe(report2);
    expect(first).not.toBe(second);
  }
);

test.each([
  { when: "before registration", registered: "0" },
  { when: "between launches", registered: "1" },
  { when: "after registration", registered: "2" },
])("terminating the launcher $when leaves no dashboard runner alive", ({ when, registered }) => {
  const root = makeDirectory();
  const bin = join(root, "bin");
  const stall = join(root, "pg-stall");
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

  const script = join(import.meta.dir, "../multiprocess-run.sh");
  const result = Bun.spawnSync(["bash", script, previousRelease(root)], {
    cwd: root,
    timeout: 6000,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      TEST_TMPDIR: root,
      DISPATCH_E2E_PG_IMAGE: "fixture-postgres",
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
