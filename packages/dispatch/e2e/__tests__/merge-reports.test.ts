// Job: Check what CI writes and reads when Playwright merges browser leg blobs.
import { beforeAll, expect, test } from "bun:test";
import {
  copyFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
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

function run(argv: string[], env: Record<string, string> = {}) {
  return runBounded({
    argv,
    bound: "short",
    cwd: dispatch,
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
