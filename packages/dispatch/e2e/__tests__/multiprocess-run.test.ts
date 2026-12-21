import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { rowLimit, runBounded } from "./bounded-subprocess";

const makeDirectory = temporaryDirectories("multiprocess-run-");

test.each([
  { web: "/runfiles/dispatch web/dist", expected: "/runfiles/dispatch web/dist" },
  { web: "", expected: "web/dist" },
])(
  "retention compares the dashboard being served: $expected",
  async ({ web, expected }) => {
    const root = makeDirectory();
    const dispatch = join(root, "packages/dispatch");
    const e2e = join(dispatch, "e2e");
    const builder = join(root, "packages/envoy/scripts");
    const bin = join(root, "bin");
    const temp = join(root, "temp");
    for (const dir of [e2e, builder, bin, temp]) mkdirSync(dir, { recursive: true });
    copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
    writeFileSync(join(builder, "dispatch-build-prepare.sh"), "#!/bin/sh\nexit 0\n", {
      mode: 0o755,
    });
    writeFileSync(
      join(bin, "bun"),
      '#!/bin/bash\nif [ "$1" = e2e/tools/retention-pair.ts ]; then printf "%s\\n" "$3" > "$RECORD"; printf "\\n"; fi\n',
      { mode: 0o755 }
    );
    writeFileSync(join(bin, "node"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    const record = join(root, "record");
    const result = await runBounded({
      argv: ["bash", "e2e/multiprocess-run.sh"],
      bound: "short",
      from: import.meta.url,
      cwd: dispatch,
      env: {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
        TEST_TMPDIR: temp,
        DISPATCH_E2E_WEB_DIST: web,
        RECORD: record,
      },
    });
    expect(result.code).toBe(0);
    expect(readFileSync(record, "utf8")).toBe(`${expected}\n`);
  },
  rowLimit("short")
);

test.each(["", "two-builds", "two-processes-1", "two-processes-2", "sign-in"])(
  "all four runs overlap and a failure from %j fails the target",
  async (fail) => {
    const root = makeDirectory();
    const dispatch = join(root, "packages/dispatch");
    const e2e = join(dispatch, "e2e");
    const bin = join(root, "bin");
    const temp = join(root, "temp");
    const stall = join(root, "stall");
    const reports = join(root, "reports");
    for (const dir of [e2e, bin, temp, stall, reports]) mkdirSync(dir, { recursive: true });
    copyFileSync(join(import.meta.dir, "../multiprocess-run.sh"), join(e2e, "multiprocess-run.sh"));
    const runner = join(bin, "node");
    writeFileSync(
      runner,
      `#!/bin/bash
while [[ $# -gt 0 && "$1" != --output ]]; do
  shift
done
[[ $# -ge 2 ]] || exit 70
phase=\${2##*/}
shift 2
mkdir "$RECORD/$phase"
printf '%s\\n' "$@" > "$RECORD/$phase/args"
printf '%s\\n' "\${DISPATCH_E2E_PG_STALL_DIR:-}" > "$RECORD/$phase/stall"
printf '%s\\n' "\${DISPATCH_E2E_WEB_DIST_B:-}" > "$RECORD/$phase/build-b"
printf '%s\\n' "$DISPATCH_E2E_WEB_DIST" > "$RECORD/$phase/build-a"
printf '%s\\n' "\${DATABASE_URL:-}" > "$RECORD/$phase/database"
printf '%s\\n' "\${DISPATCH_E2E_REUSE_SERVERS:-}" > "$RECORD/$phase/reuse"
printf '%s\\n' "\${DISPATCH_E2E_SIGNIN:-}" > "$RECORD/$phase/signin"
printf '%s\\n' "\${DISPATCH_E2E_PROCESSES:-}" > "$RECORD/$phase/processes"
printf '%s\\n' "\${DISPATCH_E2E_EMBEDDER:-}" > "$RECORD/$phase/embedder"
printf '%s\\n' "\${TEST_UNDECLARED_OUTPUTS_DIR:-}" > "$RECORD/$phase/report"
touch "$RECORD/$phase/ready"
for ((n=0; n<400; n++)); do
  ready=("$RECORD"/*/ready)
  if ((\${#ready[@]} == 4)); then
    touch "$RECORD/$phase/finished"
    [[ "$FAIL_PHASE" != "$phase" ]] || exit 72
    exit 0
  fi
  sleep 0.025
done
echo "$phase did not overlap the other Playwright runs" >&2
exit 71
`,
      { mode: 0o755 }
    );
    const result = await runBounded({
      argv: ["bash", "e2e/multiprocess-run.sh"],
      bound: "short",
      from: import.meta.url,
      cwd: dispatch,
      env: {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
        RUNNER_TEMP: temp,
        DISPATCH_E2E_PG_STALL_DIR: stall,
        TEST_UNDECLARED_OUTPUTS_DIR: reports,
        DISPATCH_E2E_WEB_DIST: "/built/current web",
        DATABASE_URL: "postgres://fixture/shared",
        DISPATCH_E2E_REUSE_SERVERS: "1",
        FAIL_PHASE: fail,
        RECORD: root,
      },
    });
    expect(result.stderr).not.toContain("did not overlap");
    expect(result.code).toBe(fail === "" ? 0 : 1);
    const read = (phase: string, file: string) =>
      readFileSync(join(root, phase, file), "utf8").trim();
    const phases = ["two-builds", "two-processes-1", "two-processes-2", "sign-in"];
    for (const phase of phases) {
      expect(read(phase, "finished")).toBe("");
      expect(read(phase, "build-a")).toBe("/built/current web");
      expect(read(phase, "database")).toBe("");
      expect(read(phase, "reuse")).toBe("");
      expect(read(phase, "processes")).toBe("2");
    }
    expect(phases.map((phase) => read(phase, "args"))).toEqual([
      "two-builds.multiprocess",
      "--shard=1/2",
      "--shard=2/2",
      "e2e/signin.multiprocess.e2e.ts",
    ]);
    expect(phases.map((phase) => read(phase, "build-b"))).toEqual([
      join(temp, "dispatch-previous/web"),
      "",
      "",
      "",
    ]);
    expect(phases.map((phase) => read(phase, "signin"))).toEqual(["", "", "", "oidc"]);
    expect(phases.map((phase) => read(phase, "embedder"))).toEqual(["1", "1", "1", ""]);
    const [twoBuilds, first, second, signIn] = phases.map((phase) => read(phase, "stall"));
    expect(twoBuilds).toBe("");
    expect(signIn).toBe("");
    expect(first?.startsWith(`${stall}/`)).toBe(true);
    expect(second?.startsWith(`${stall}/`)).toBe(true);
    expect(first).not.toBe(second);
    const reportDirs = phases.map((phase) => read(phase, "report"));
    expect(read("sign-in", "report")).toBe(reports);
    expect(reportDirs.every((dir) => dir === reports || dir.startsWith(`${reports}/`))).toBe(true);
    expect(new Set(reportDirs).size).toBe(4);
  },
  rowLimit("short")
);
