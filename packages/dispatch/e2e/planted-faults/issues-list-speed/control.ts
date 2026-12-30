import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { isAbsolute, join, resolve } from "node:path";
import { stripVTControlCharacters } from "node:util";
import { type JsonReport, reportRows } from "../../tools/row-identity";
import expectations from "./expected.json";

const root = resolve(import.meta.dir, "../../../../..");
const dispatch = join(root, "packages/dispatch");
const [action, argument, head, directory] = process.argv.slice(2);
if (!Object.hasOwn(expectations, argument) || !/^[0-9a-f]{40}$/.test(head ?? "") ||
    directory === undefined || !isAbsolute(directory)) {
  throw new Error("usage: bun e2e/planted-faults/issues-list-speed/control.ts prepare|run <fault> <reviewed tree> <absolute arm directory>");
}
const fault = argument as keyof typeof expectations;
const { suite, grep, rows, red } = expectations[fault];
const patch = join(import.meta.dir, `${fault}.patch`);
const scratch = existsSync(patch) ? createHash("sha256").update(readFileSync(patch)).digest("hex") : "";
const spec = suite === "tree" ? "e2e/issues-list-speed-tree.e2e.ts" : "e2e/issues-list-speed.e2e.ts";
const receipt = join(directory, "fault-source.json");
const source = { fault, head, scratch };

interface SpeedCell {
  readonly position: "first" | "deep" | "terminal";
  readonly depth: number;
}

function requireDepthFailures(fault: string, width: string, assertion: string, messages: readonly string[], output: string) {
  let cells: string[];
  if (fault === "a-subtree-server") {
    const summary = JSON.parse(readFileSync(join(output, `tree-pages-summary-subtree-${width}.json`), "utf8")) as {
      positions: SpeedCell[];
    };
    if (summary.positions.length !== 3) throw new Error("expected each of the three subtree positions");
    cells = summary.positions.map(({ position, depth }) => `subtree ${width} ${position} depth=${depth}`);
  } else {
    const summary = JSON.parse(readFileSync(join(output, `pages-summary-${width}.json`), "utf8")) as {
      pages: SpeedCell[];
      lists: { list: string; positions: SpeedCell[] }[];
    };
    const names = new Set(summary.lists.map(({ list }) => list));
    if (summary.lists.length !== 16 || names.size !== 16 || summary.pages.length < 2) {
      throw new Error("expected all 16 distinct lists and at least two positions per list");
    }
    cells = summary.lists.flatMap(({ list }) =>
      summary.pages
        .filter(({ position }) => fault === "c-validator" || position !== "first")
        .map(({ position, depth }) => `${list} at ${width}, the ${position} page (depth ${depth})`)
    );
  }
  for (const cell of cells) {
    if (!messages.some((message) => message.includes(`${cell}: ${assertion}`))) {
      throw new Error(`${cell} did not fail ${assertion}`);
    }
  }
}

if (action === "prepare") {
  if (!scratch) throw new Error(`fault ${fault} is injected by the browser fixture`);
  mkdirSync(directory, { recursive: true });
  if (readdirSync(directory).length !== 0) throw new Error(`scratch arm must be empty: ${directory}`);
  const kind = Bun.spawnSync(["git", "cat-file", "-t", head], { cwd: root });
  if (!kind.success || kind.stdout.toString().trim() !== "tree") {
    throw new Error(`${head} does not name a git tree in ${root}`);
  }
  const checkout = join(directory, "source");
  mkdirSync(checkout);
  const archive = Bun.spawn(["git", "archive", "--format=tar", head], { cwd: root, stdout: "pipe", stderr: "inherit" });
  const extract = Bun.spawn(["tar", "-xf", "-"], { cwd: checkout, stdin: archive.stdout, stderr: "inherit" });
  const exits = await Promise.all([archive.exited, extract.exited]);
  if (exits.some((code) => code !== 0)) throw new Error(`could not extract ${head}: ${exits}`);
  const applied = Bun.spawnSync(["patch", "--batch", "--forward", "-p1", "--fuzz=0", "-i", patch], {
    cwd: checkout, stdout: "inherit", stderr: "inherit",
  });
  if (!applied.success) throw new Error(`could not apply ${patch}`);
  writeFileSync(receipt, `${JSON.stringify(source)}\n`, { flag: "wx" });
  console.log(JSON.stringify({ ...source, checkout }));
} else if (action === "run") {
  if (process.env.DISPATCH_E2E_REUSE_SERVERS !== "1") throw new Error("apply the seeded harness exports first");
  if (scratch && readFileSync(receipt, "utf8").trim() !== JSON.stringify(source)) {
    throw new Error("fault preparation used another reviewed tree or patch");
  }
  const output = join(directory, "readings");
  mkdirSync(output);
  const reportPath = join(directory, "playwright.json");
  const env = {
    ...process.env,
    DISPATCH_E2E_SPEED_HEAD: head,
    DISPATCH_E2E_SPEED_SCRATCH: scratch,
    DISPATCH_E2E_SPEED_CONTROL: suite === "base" ? fault : "",
    DISPATCH_E2E_SPEED_TREE_CONTROL: suite === "tree" ? fault : "",
    DISPATCH_E2E_SPEED_OUT: output,
    PLAYWRIGHT_JSON_OUTPUT_FILE: reportPath,
  };
  const run = Bun.spawn([
    "bunx", "--no-install", "playwright", "test", "--config=e2e/playwright.config.ts",
    "--project=chromium", "--workers=1", "--retries=0", "--reporter=json", spec, "--grep", grep,
  ], { cwd: dispatch, env, stdout: "inherit", stderr: "inherit" });
  const exit = await run.exited;
  const report = JSON.parse(readFileSync(reportPath, "utf8")) as JsonReport;
  const actual = reportRows(report);
  if ((report.errors?.length ?? 0) !== 0 || actual.length !== rows ||
      actual.some((row) => row.parts.spec !== spec || row.parts.project !== "chromium" || row.results.length !== 1)) {
    throw new Error(`expected ${rows} Chromium rows with one attempt each in ${reportPath}`);
  }
  for (const row of actual) {
    const [result] = row.results;
    const title = row.parts.titlePath.at(-1) ?? "";
    const assertions = fault === "a-whole-list" ? [title.startsWith("work") ? red[1]! : red[0]!] : red;
    const messages = result!.errors.map(({ message }) => stripVTControlCharacters(message ?? ""));
    if (assertions.length === 0) {
      if (exit !== 0 || result!.status !== "passed" || messages.length !== 0) throw new Error(`${title} did not pass`);
    } else {
      const mayFail = fault === "a-whole-list" || fault === "c-rank-blocks-first-row"
        ? [...assertions, "largest contentful paint p75"] : assertions;
      if (exit !== 1 || result!.status !== "failed" ||
          !assertions.every((text) => messages.some((message) => message.includes(text))) ||
          messages.some((message) => !mayFail.some((text) => message.includes(text)))) {
        throw new Error(`${title} did not fail solely with the expected assertion ${assertions.join(", ")} in ${reportPath}`);
      }
      const width = title.match(/1440x900|390x844/)?.[0];
      if (!width) throw new Error(`no sampled width in ${title}`);
      if (["a-subtree-server", "b-server", "b-browser", "c-validator"].includes(fault)) {
        requireDepthFailures(fault, width, assertions[0]!, messages, output);
      } else if (fault !== "b-all-loaded-keys") {
        for (const visit of ["first", "later"]) {
          if (!messages.some((message) => message.includes(`${width}, ${visit} visits: ${assertions[0]}`))) {
            throw new Error(`${title} has no verdict for ${visit} visits`);
          }
        }
      }
    }
    console.log(JSON.stringify({ ...source, row: row.identity, verdict: assertions.length === 0 ? "passed" : "failed-as-expected", messages }));
  }
} else {
  throw new Error(`unknown scale fault action ${action}`);
}
