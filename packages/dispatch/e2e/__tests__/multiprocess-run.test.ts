import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("multiprocess-run-");

function previousRelease(root: string): string {
  const previous = join(root, "previous release");
  mkdirSync(join(previous, "web"), { recursive: true });
  writeFileSync(join(previous, "COMMIT"), `${"a".repeat(40)}\n`);
  return previous;
}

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
      PGBIN: join(root, "pgbin"),
      DISPATCH_E2E_WEB_DIST: web,
      RECORD: record,
    },
  });
  expect(result.exitCode).toBe(0);
  expect(readFileSync(record, "utf8")).toBe(`${expected}\n`);
});

test.each([0, 1, 2])(
  "dashboard shards run in separate concurrent stacks and shard $fail controls the exit",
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
[[ "$FAIL_SHARD" != "$shard" ]] || exit 72
`,
      { mode: 0o755 }
    );
    writeFileSync(join(bin, "bunx"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    const result = Bun.spawnSync(["bash", "e2e/multiprocess-run.sh", previousRelease(root)], {
      cwd: dispatch,
      env: {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
        TEST_TMPDIR: temp,
        PGBIN: join(root, "pgbin"),
        TEST_UNDECLARED_OUTPUTS_DIR: reports,
        FAIL_SHARD: String(fail),
        RECORD: root,
      },
    });
    expect(result.exitCode).toBe(fail === 0 ? 0 : 1);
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
