import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("multiprocess-run-");

test.each([
  { web: "/runfiles/dispatch web/dist", expected: "/runfiles/dispatch web/dist" },
  { web: "", expected: "web/dist" },
])("retention compares the dashboard being served: $expected", ({ web, expected }) => {
  const root = makeDirectory();
  const dispatch = join(root, "packages/dispatch");
  const e2e = join(dispatch, "e2e");
  const previous = join(root, "previous release");
  const bin = join(root, "bin");
  const temp = join(root, "temp");
  for (const dir of [e2e, join(previous, "web"), bin, temp]) mkdirSync(dir, { recursive: true });
  copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
  writeFileSync(join(previous, "COMMIT"), `${"a".repeat(40)}\n`);
  writeFileSync(
    join(bin, "bun"),
    '#!/bin/bash\nif [ "$1" = e2e/tools/retention-pair.ts ]; then printf "%s\\n" "$3" > "$RECORD"; printf "\\n"; fi\n',
    { mode: 0o755 }
  );
  writeFileSync(join(bin, "bunx"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  const record = join(root, "record");
  const result = Bun.spawnSync(["bash", "e2e/multiprocess-run.sh", previous], {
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

test.each([
  { fail: 0, expectedExit: 0 },
  { fail: 1, expectedExit: 1 },
  { fail: 2, expectedExit: 1 },
  { fail: 3, expectedExit: 19 },
  { fail: 4, expectedExit: 23 },
])(
  "the browser phases stay ordered and failure $fail controls the exit",
  ({ fail, expectedExit }) => {
    const root = makeDirectory();
    const dispatch = join(root, "packages/dispatch");
    const e2e = join(dispatch, "e2e");
    const previous = join(root, "previous release");
    const bin = join(root, "bin");
    const temp = join(root, "temp");
    const stall = join(temp, "pg-stall");
    const reports = join(root, "reports");
    for (const dir of [e2e, join(previous, "web"), bin, temp, reports]) {
      mkdirSync(dir, { recursive: true });
    }
    copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
    writeFileSync(join(previous, "COMMIT"), `${"a".repeat(40)}\n`);
    writeFileSync(
      join(bin, "bun"),
      `#!/bin/bash
if [[ "$1" == e2e/tools/retention-pair.ts ]]; then
  printf '%s\\n' "$5" > "$RECORD/previous"
  printf '%s\\n' "$7" > "$RECORD/retention"
  if [[ "$FAIL_SHARD" == 3 ]]; then exit 19; fi
  printf '%s\\n' "$RECORD/retained"
  exit 0
fi
case " $* " in
  *" two-builds.multiprocess "*)
    printf '%s\\n' "\${DISPATCH_E2E_WEB_DIST_B:-}" > "$RECORD/two-builds"
    exit 0 ;;
  *" --shard=1/2 "*) shard=1 ;;
  *" --shard=2/2 "*) shard=2 ;;
  *) exit 73 ;;
esac
[[ -e "$RECORD/two-builds" ]] || exit 74
printf '%s\\n' "$*" > "$RECORD/args-$shard"
printf '%s\\n' "\${DISPATCH_E2E_PG_STALL_DIR:-}" > "$RECORD/stall-$shard"
printf '%s\\n' "\${TEST_UNDECLARED_OUTPUTS_DIR:-}" > "$RECORD/reports-$shard"
printf '%s\\n' "\${DISPATCH_E2E_PG_BIN:-}" > "$RECORD/pgbin-$shard"
printf '%s\\n' "\${DISPATCH_E2E_RETENTION_BUILD:-}" > "$RECORD/retention-$shard"
touch "$RECORD/ready-$shard"
for ((n=0; n<200; n++)); do
  [[ -e "$RECORD/ready-1" && -e "$RECORD/ready-2" ]] && break
  sleep 0.05
done
[[ -e "$RECORD/ready-1" && -e "$RECORD/ready-2" ]] || exit 71
[[ "$FAIL_SHARD" != "$shard" ]] || exit 72
touch "$RECORD/done-$shard"
`,
      { mode: 0o755 }
    );
    writeFileSync(
      join(bin, "bunx"),
      '#!/bin/bash\n[[ -e "$RECORD/done-1" && -e "$RECORD/done-2" && "${DISPATCH_E2E_SIGNIN:-}" == oidc && "${DISPATCH_E2E_PROCESSES:-}" == 2 ]] || exit 75\ntouch "$RECORD/sign-in"\n',
      { mode: 0o755 }
    );
    writeFileSync(
      join(bin, "tee"),
      '#!/bin/bash\nif [[ "$FAIL_SHARD" == 4 ]]; then exit 23; fi\nexec /usr/bin/tee "$@"\n',
      { mode: 0o755 }
    );
    const result = Bun.spawnSync(["bash", "e2e/multiprocess-run.sh", "previous release"], {
      cwd: dispatch,
      env: {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
        TEST_SRCDIR: root,
        TEST_TMPDIR: temp,
        PGBIN: join(root, "pgbin"),
        TEST_UNDECLARED_OUTPUTS_DIR: reports,
        FAIL_SHARD: String(fail),
        RECORD: root,
      },
    });
    expect(result.exitCode).toBe(expectedExit);
    expect(existsSync(join(root, "sign-in"))).toBe(fail === 0);
    if (fail === 3 || fail === 4) {
      if (fail === 3) {
        expect(result.stderr.toString()).toContain("retention-pair.ts exited 19");
        expect(result.stderr.toString()).not.toContain("lack a witness");
      }
      expect(existsSync(join(root, "two-builds"))).toBe(false);
      expect(existsSync(join(root, "ready-1"))).toBe(false);
      expect(existsSync(join(root, "ready-2"))).toBe(false);
      return;
    }
    expect(readFileSync(join(root, "two-builds"), "utf8")).toBe(`${join(previous, "web")}\n`);
    expect(readFileSync(join(root, "previous"), "utf8")).toBe(`${join(previous, "web")}\n`);
    expect(readFileSync(join(root, "retention"), "utf8")).toBe(
      `${join(temp, "dispatch-retention")}\n`
    );
    expect(readFileSync(join(root, "pgbin-1"), "utf8")).toBe(`${join(root, "pgbin")}\n`);
    expect(readFileSync(join(root, "pgbin-2"), "utf8")).toBe(`${join(root, "pgbin")}\n`);
    expect(readFileSync(join(root, "retention-1"), "utf8")).toBe(`${join(root, "retained")}\n`);
    expect(readFileSync(join(root, "retention-2"), "utf8")).toBe(`${join(root, "retained")}\n`);
    expect(readFileSync(join(root, "args-1"), "utf8")).toContain("--shard=1/2");
    expect(readFileSync(join(root, "args-2"), "utf8")).toContain("--shard=2/2");
    expect(readFileSync(join(root, "args-1"), "utf8")).toContain(
      `--output ${join(reports, "test-results/two-processes-1")}`
    );
    expect(readFileSync(join(root, "args-2"), "utf8")).toContain(
      `--output ${join(reports, "test-results/two-processes-2")}`
    );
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
