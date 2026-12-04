// Job: Check dispatch-browser-merge-reports.sh merges real leg blobs and runs the report gate.
import { beforeAll, describe, expect, test } from "bun:test";
import {
  copyFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import type { JSONReport } from "@playwright/test/reporter";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatch = fileURLToPath(new URL("../..", import.meta.url));
const checkout = fileURLToPath(new URL("../../../..", import.meta.url));
const scripts = join(checkout, ".github/scripts");
const scratch = temporaryDirectory("playwright-merge-");
const selected = join(scratch, "selected-blobs");
const reportFile = join(scratch, "report.json");
let report: JSONReport;
let uploadedBlobs: string[];

const jq = hostTool("jq");
const git = hostTool("git");

function run(argv: string[], env: Record<string, string> = {}, cwd = dispatch) {
  return runBounded({
    argv,
    bound: "short",
    cwd,
    env: {
      HOME: process.env.HOME,
      PATH: process.env.PATH,
      TMPDIR: scratch,
      RUNNER_TEMP: scratch,
      GITHUB_WORKSPACE: checkout,
      ...env,
    },
    from: import.meta.url,
  });
}

beforeAll(
  async () => {
    symlinkSync(join(dispatch, "node_modules"), join(scratch, "node_modules"), "dir");
    for (const part of ["", "signin"]) {
      const root = join(scratch, part || "first");
      mkdirSync(root);
      for (const file of ["merge-roots.config.ts", "merge-roots.fixture.ts"]) {
        copyFileSync(new URL(`./fixtures/${file}`, import.meta.url), join(root, file));
      }
      const env: Record<string, string> = part
        ? { DISPATCH_E2E_REPORT_TAG: "@job-multiprocess", MERGE_FIXTURE_SIGNIN: "1" }
        : {};
      const result = await run(
        [
          "bash",
          join(scripts, "dispatch-browser-record-blob.sh"),
          scratch,
          "multiprocess",
          part,
          "bunx",
          "playwright",
          "test",
          "-c",
          join(root, "merge-roots.config.ts"),
          "--add-reporter=blob",
        ],
        env
      );
      expect(result.code, result.stdout + result.stderr).toBe(part ? 1 : 0);
    }
    renameSync(join(scratch, "leg-report"), selected);
    // merge-reports extracts files alongside its input zips. Read the uploaded shape first.
    uploadedBlobs = readdirSync(join(selected, "blob-report")).sort();

    // Run the merge step's Playwright command without the separate report gate that reads real specs.
    const mergeScript = readFileSync(join(scripts, "dispatch-browser-merge-reports.sh"), "utf8");
    const command = mergeScript
      .match(/^bunx playwright merge-reports .+/m)?.[0]
      .split(" || ", 1)[0];
    if (!command) throw new Error("The merge script has no Playwright merge-reports command");
    const merged = await run(["bash", "-c", command], {
      blobs: join(selected, "blob-report"),
      PLAYWRIGHT_HTML_OUTPUT_DIR: join(scratch, "report-html"),
      PLAYWRIGHT_HTML_OPEN: "never",
      PLAYWRIGHT_JSON_OUTPUT_NAME: reportFile,
    });
    expect(merged.code, merged.stdout + merged.stderr).toBe(0);
    report = JSON.parse(readFileSync(reportFile, "utf8")) as JSONReport;
  },
  rowLimit("short", "short", "short")
);

test("blobs from two roots merge into rows whose file is relative to e2e/", () => {
  expect(report.config.rootDir).toBe(join(dispatch, "e2e"));
  expect(report.suites.map((suite) => suite.title)).toEqual(["merge-roots.fixture.ts"]);
  expect(
    report.suites.flatMap((suite) => suite.specs.map((spec) => [spec.file, spec.title])).sort()
  ).toEqual([
    ["merge-roots.fixture.ts", "first run row"],
    ["merge-roots.fixture.ts", "shared row"],
    ["merge-roots.fixture.ts", "shared row"],
    ["merge-roots.fixture.ts", "sign-in row"],
  ]);
});

test("both blobs of one leg reach the report, and the leg writes one summed count", () => {
  expect(readdirSync(selected).sort()).toEqual(["blob-report", "rows"]);
  expect(uploadedBlobs).toEqual(["report-multiprocess.signin.zip", "report-multiprocess.zip"]);
  expect(readFileSync(join(selected, "rows/multiprocess.txt"), "utf8")).toBe("4\n");
  expect(report.stats).toMatchObject({ expected: 3, unexpected: 1, skipped: 0, flaky: 0 });
});

test("a tagged run's rows carry the job tag beside the untagged copies", () => {
  const specs = report.suites.flatMap((suite) => suite.specs);
  expect(
    specs
      .filter((spec) => spec.tags.includes("job-multiprocess"))
      .map((spec) => spec.title)
      .sort()
  ).toEqual(["shared row", "sign-in row"]);
  expect(
    specs
      .filter((spec) => !spec.tags.length)
      .map((spec) => spec.title)
      .sort()
  ).toEqual(["first run row", "shared row"]);
});

test(
  "the README's cost command totals only untagged rows",
  async () => {
    requireHostTools("jq");
    const readme = readFileSync(join(dispatch, "README.md"), "utf8");
    const costSection = readme.split("## What a spec costs the browser lane\n", 2)[1];
    const program = costSection?.match(/^jq -er '([\s\S]+?)^' "\$dir\/report\.json"$/m)?.[1];
    if (!program) throw new Error("The README's browser cost example has no jq program");

    // Fix the attempt durations so an accidental sum of both legs cannot round to the same cost.
    const costReport = structuredClone(report);
    for (const spec of costReport.suites.flatMap((suite) => suite.specs)) {
      for (const test of spec.tests) {
        for (const attempt of test.results) attempt.duration = spec.tags.length ? 90_000 : 2000;
      }
    }
    const path = join(scratch, "cost-report.json");
    writeFileSync(path, JSON.stringify(costReport));
    const result = await run([jq ?? "jq", "-er", program, path]);
    expect(result.code, result.stderr).toBe(0);
    expect(result.stdout.trim().split("\n")).toEqual([
      "seconds\trows\tshare\tprojects\tfile",
      "4\t2\t100%\t\tmerge-roots.fixture.ts",
    ]);
  },
  rowLimit("short")
);

test(
  "reading three counts a failed multiprocess row from the leg's second blob",
  async () => {
    const stepSummary = join(scratch, "leg-exits.md");
    writeFileSync(
      join(scratch, "jobs.json"),
      JSON.stringify([
        {
          id: 1,
          name: "dispatch-browser / multiprocess",
          leg: "multiprocess",
          conclusion: "failure",
        },
      ])
    );
    const result = await run(["bash", join(scripts, "dispatch-browser-reading-leg-exits.sh")], {
      GITHUB_STEP_SUMMARY: stepSummary,
    });
    expect(result.code, result.stdout + result.stderr).toBe(0);
    const summary = readFileSync(stepSummary, "utf8");
    expect(summary).toContain(
      "multiprocess) ended failure with 1 failed rows in the merged report"
    );
    expect(summary).not.toContain("died outside the suite");
    const legReport = JSON.parse(
      readFileSync(join(scratch, "leg-multiprocess/report.json"), "utf8")
    ) as JSONReport;
    expect(legReport.stats).toMatchObject({ expected: 3, unexpected: 1 });
    expect(
      legReport.suites
        .flatMap((suite) => suite.specs)
        .filter((spec) => !spec.ok)
        .map((spec) => spec.title)
    ).toEqual(["sign-in row"]);
  },
  rowLimit("short")
);

test(
  "the verdict fails on a tagged job's failed row in the merged report alone",
  async () => {
    const result = await run([
      "bash",
      join(scripts, "dispatch-browser-verdict.sh"),
      ...Array<string>(6).fill("success"),
    ]);
    expect(result.code, result.stdout + result.stderr).toBe(1);
    expect(result.stdout).toContain("the merged report holds 1 failed rows");
  },
  rowLimit("short")
);

describe("the merge step's report gate", () => {
  const repo = join(scratch, "repo");
  const pkg = join(repo, "packages/dispatch");
  const source = join(pkg, "e2e");
  const lists = join(source, "report-gate");
  const added = JSON.stringify(["merge-roots.fixture.ts", "shared row"]);
  let gitEnv: Record<string, string>;

  beforeAll(async () => {
    requireHostTools("git");
    gitEnv = versionControlEnvironment(join(scratch, "git-home"));
    gitEnv.PATH = `${dirname(git ?? "git")}:${process.env.PATH}`;
    mkdirSync(lists, { recursive: true });
    mkdirSync(join(repo, ".github"));
    symlinkSync(scripts, join(repo, ".github/scripts"), "dir");
    symlinkSync(join(dispatch, "node_modules"), join(pkg, "node_modules"), "dir");
    symlinkSync(join(dispatch, "e2e/tools"), join(source, "tools"), "dir");
    copyFileSync(join(dispatch, "e2e/merge.config.ts"), join(source, "merge.config.ts"));
    const first = join(scratch, "first");
    copyFileSync(join(first, "merge-roots.config.ts"), join(source, "playwright.config.ts"));
    // One real blob and its two matching rows keep the gate's listings small.
    const spec = readFileSync(join(first, "merge-roots.fixture.ts"), "utf8");
    writeFileSync(
      join(source, "merge-roots.fixture.ts"),
      spec.replaceAll(/^test\(/gm, "// SLOW(>=2s): Ignore fixture timing in the base tests.\ntest(")
    );
    writeFileSync(join(lists, "slowest.json"), '{"rows":{}}\n');

    const result = await run(
      [
        "bash",
        "-ec",
        `
git init -q -b main
git config user.name 'Legion Test'
git config user.email legion-test@example.invalid
git remote add origin .
git commit --allow-empty -qm 'Main without lists'
git tag unlisted
add_lists() {
  touch packages/dispatch/e2e/report-gate/{slow-rows,timeouts}.txt
  git add packages/dispatch/e2e/report-gate/{slow-rows,timeouts}.txt
  git commit -qm "$1"
}
add_key() {
  printf '%s\\n' "$1" > packages/dispatch/e2e/report-gate/slow-rows.txt
  git commit -qam "$2"
}
add_lists 'Add empty lists'
add_key "$1" 'Add a slow-row key'
git switch -qc topic
git commit --allow-empty -qm 'First topic change'
git commit --allow-empty -qm 'Second topic change'
git switch -qc pr main
git merge -q --no-ff topic -m 'Pull request merge'
git switch -qc queue
git commit --allow-empty -qm 'Merge-group entry'
git switch -qc bootstrap unlisted
# Different messages keep these commits distinct even when git writes them in the same second.
add_lists 'Add empty lists on bootstrap'
add_key "$1" 'Add a slow-row key on bootstrap'
        `,
        "fixture",
        added,
      ],
      gitEnv,
      repo
    );
    expect(result.code, result.stdout + result.stderr).toBe(0);
  }, rowLimit("short"));

  for (const [event, name, head, base, verdict, migrationBase = ""] of [
    ["pull_request", "uses the merge commit's first parent", "pr", "main", "pass"],
    ["pull_request_review", "uses the same merge commit", "pr", "main", "pass"],
    ["merge_group", "uses the entry's first parent", "queue", "pr", "pass"],
    ["schedule", "checks main against its first parent", "main", "main^1", "added"],
    ["workflow_dispatch", "uses the branch merge base, not HEAD^1", "topic", "main", "pass"],
    ["workflow_dispatch", "uses main's named base", "main", "unlisted", "unlisted", "unlisted"],
    ["workflow_dispatch", "main skips without migration-base", "main", "", "no base"],
    ["workflow_dispatch", "accepts a key without base lists", "bootstrap", "unlisted", "unlisted"],
  ]) {
    test(
      `${event}: ${name}`,
      async () => {
        const setup = await run(
          [
            "bash",
            "-ec",
            `
git switch --detach -q "$1"
git rev-parse HEAD
if [ -n "$2" ]; then git rev-parse "$2"; else echo; fi
if [ -n "$3" ]; then git rev-parse "$3"; else echo; fi
            `,
            "fixture",
            head,
            base,
            migrationBase,
          ],
          gitEnv,
          repo
        );
        expect(setup.code, setup.stdout + setup.stderr).toBe(0);
        const [sha, baseSha, migrationSha] = setup.stdout.split("\n");
        const runnerTemp = join(scratch, `${event}-${name.replaceAll(/[^a-z0-9]+/gi, "-")}`);
        const blobs = join(runnerTemp, "selected-blobs/blob-report");
        mkdirSync(blobs, { recursive: true });
        const blob = "report-multiprocess.zip";
        copyFileSync(join(selected, "blob-report", blob), join(blobs, blob));
        const result = await run(
          ["bash", join(scripts, "dispatch-browser-merge-reports.sh")],
          {
            ...gitEnv,
            GITHUB_WORKSPACE: repo,
            GITHUB_EVENT_NAME: event,
            GITHUB_SHA: sha,
            GITHUB_REF: `refs/heads/${head}`,
            MIGRATION_BASE: migrationSha,
            RUNNER_TEMP: runnerTemp,
          },
          pkg
        );
        expect(result.code, result.stdout + result.stderr).toBe(verdict === "added" ? 1 : 0);
        expect(result.stdout).toContain("Resolved: 2 (2 job/project observations)");
        if (baseSha) expect(result.stderr).toContain(`edited-migrations base: ${baseSha},`);
        if (verdict === "unlisted") expect(result.stdout).toContain(`${baseSha} holds no list.`);
        if (verdict === "no base") {
          expect(result.stdout).toContain(
            "The only-shrink check did not run: no --base was given."
          );
        }
        if (verdict === "added") expect(result.stdout).toContain(`only-shrink: ${added}`);
        else expect(result.stdout).not.toContain("::error::");
      },
      rowLimit("short", "short")
    );
  }
});
