import { describe, expect, spyOn, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

import { runCensus } from "../../../scripts/data-census/kinds";
import { formatReport, parseCliArgs, runCli, USAGE } from "../../../scripts/data-census/main";
import { quietConsoleError } from "../act-warnings";
import { createVirtualTree } from "./virtual-tree";

const scratch = temporaryDirectories("data-census-cli");
const GIT = hostTool("git");
const AGAINST = join(import.meta.dir, "../../../scripts/data-census/against.ts");

/** Runs the command and returns its exit code with what it printed to stdout. */
async function runPrinting(
  argv: readonly string[],
  packageDir: string
): Promise<{ readonly code: number; readonly out: string }> {
  const printed = spyOn(console, "log").mockImplementation(() => {});
  try {
    const code = await runCli(argv, packageDir);
    return { code, out: printed.mock.calls.map((call) => call.join(" ")).join("\n") };
  } finally {
    printed.mockRestore();
  }
}

/** Writes a package of one production file at `root/packages/dispatch`, beside a
 *  `packages/contracts/schemas` holding the OpenAPI documents `openapi` names, and returns the
 *  package's directory. */
function writePackage(root: string, openapi: Readonly<Record<string, string>>): string {
  const packageDir = join(root, "packages/dispatch");
  mkdirSync(join(packageDir, "web/src"), { recursive: true });
  writeFileSync(
    join(packageDir, "tsconfig.json"),
    JSON.stringify({ compilerOptions: { noLib: true, types: [] }, include: ["web/src"] })
  );
  writeFileSync(join(packageDir, "web/src/main.tsx"), "export const ok = 1;\n");
  const schemas = join(root, "packages/contracts/schemas");
  mkdirSync(schemas, { recursive: true });
  for (const [name, text] of Object.entries(openapi)) writeFileSync(join(schemas, name), text);
  return packageDir;
}

describe("data census CLI arguments and formatting", () => {
  test("parseCliArgs requires --group wire|reads and refuses unknown flags or groups, which runCli prints with the usage and exits 2", async () => {
    expect(parseCliArgs(["--group", "wire"])).toEqual({
      ok: true,
      options: { against: undefined, baseline: false, group: "wire", json: false },
    });
    expect(parseCliArgs(["--group=reads", "--baseline", "--against", "main", "--json"])).toEqual({
      ok: true,
      options: { against: "main", baseline: true, group: "reads", json: true },
    });

    const missing = parseCliArgs([]);
    expect(missing.ok).toBe(false);
    const badGroup = parseCliArgs(["--group", "other"]);
    expect(badGroup.ok).toBe(false);
    const badFlag = parseCliArgs(["--group", "wire", "--bogus"]);
    expect(badFlag.ok).toBe(false);
    const missingAgainst = parseCliArgs(["--group", "wire", "--against"]);
    expect(missingAgainst.ok).toBe(false);

    const errors = quietConsoleError();
    expect(await runCli(["--group", "other"])).toBe(2);
    const printed = errors.mock.calls.map((call) => call.join(" ")).join("\n");
    expect(printed).toContain('error: invalid --group "other"');
    expect(printed).toContain(USAGE);
  });

  test("formatReport prints file count, hits with file/line/symbol, count lines, inventory, and exits 1 when a breach is above 0", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          export function bad(x: unknown, url: string) {
            const a = x as string;
            const b = fetch(url);
            return [a, b];
          }
        `,
      },
    });
    const census = runCensus(tree, "wire");
    const report = formatReport(census, { json: false });

    expect(report.exitCode).toBe(1);
    const text = report.lines.join("\n");
    expect(text).toContain("files read: 1");
    expect(text).toContain("assertion-of-any-or-unknown");
    expect(text).toContain("web/src/main.tsx:3");
    expect(text).toContain("x as string");
    expect(text).toContain("count assertion-of-any-or-unknown 1");
    expect(text).toContain("count zod-import 0");
    expect(text).toContain("fetch-url-not-read");
    expect(text).toContain("web/src/main.tsx:4");
  });

  test("formatReport exits 0 when only inventory hits (timer-read) are above 0 and no breach kind is above 0", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          export function poll(queryClient: { fetchQuery: () => void }) {
            return setInterval(() => queryClient.fetchQuery(), 15_000);
          }
        `,
      },
    });
    const census = runCensus(tree, "reads");
    const report = formatReport(census, { json: false });
    expect(census.counts["timer-read"]).toBe(1);
    expect(report.exitCode).toBe(0);
    expect(report.lines.join("\n")).toContain("count timer-read 1");
  });

  test("formatReport prints UNKNOWN and exits 2 when no files were read or an import is unresolved", () => {
    const emptyTree = createVirtualTree({ files: {} });
    const emptyReport = formatReport(runCensus(emptyTree, "wire"), { json: false });
    expect(emptyReport.exitCode).toBe(2);
    expect(emptyReport.lines.join("\n")).toContain("UNKNOWN");

    const brokenTree = createVirtualTree({
      files: {
        "web/src/main.tsx": `import { x } from "./missing"; export const y = x;`,
      },
    });
    const brokenReport = formatReport(runCensus(brokenTree, "wire"), { json: false });
    expect(brokenReport.exitCode).toBe(2);
    expect(brokenReport.lines.join("\n")).toContain("UNKNOWN");
  });

  test("runCli prints UNKNOWN and exits 2, before it builds anything, when the baseline file cannot be read", async () => {
    const { code, out } = await runPrinting(["--group", "wire", "--baseline"], scratch());

    expect(code).toBe(2);
    expect(out).toContain("UNKNOWN: data census (wire) could not complete");
    expect(out).toContain("web/src/api/data-census-baseline.json");
    expect(out).not.toContain("no TypeScript files found");
  });

  test("runCli prints UNKNOWN and exits 2 when an OpenAPI document is missing, does not parse or is not an object, rather than counting hand-written-wire-type 0", async () => {
    const unread = await runPrinting(
      ["--group", "wire"],
      writePackage(scratch(), { "dispatch-openapi.json": "{ not json" })
    );
    expect(unread.code).toBe(2);
    expect(unread.out).toContain("UNKNOWN: data census (wire) could not complete");
    expect(unread.out).toMatch(/cannot read OpenAPI document \S*\/dispatch-openapi\.json: /);
    expect(unread.out).toMatch(/cannot read OpenAPI document \S*\/dispatch-openapi-v2\.json: /);
    expect(unread.out).not.toContain("count hand-written-wire-type");

    const notObject = await runPrinting(
      ["--group", "wire"],
      writePackage(scratch(), { "dispatch-openapi-v2.json": "null", "dispatch-openapi.json": "{}" })
    );
    expect(notObject.code).toBe(2);
    expect(notObject.out).toMatch(
      /OpenAPI document \S*\/dispatch-openapi-v2\.json is not a JSON object/
    );

    const read = await runPrinting(
      ["--group", "wire"],
      writePackage(scratch(), { "dispatch-openapi-v2.json": "{}", "dispatch-openapi.json": "{}" })
    );
    expect(read.code).toBe(0);
    expect(read.out).toContain("count hand-written-wire-type 0");
  });

  test("verifyRef refuses HEAD in a directory of no repository, though its process starts with a GIT_DIR naming one", () => {
    if (GIT === null) throw new Error("this host has no git");
    const repo = scratch();
    const env = { PATH: process.env.PATH ?? "", ...versionControlEnvironment(scratch()) };
    for (const args of [
      ["init", "-q"],
      [
        "-c",
        "user.name=Legion Test",
        "-c",
        "user.email=legion-test@example.invalid",
        "commit",
        "--allow-empty",
        "-qm",
        "base",
      ],
    ]) {
      const ran = Bun.spawnSync([GIT, ...args], { cwd: repo, env, stderr: "pipe" });
      if (!ran.success) throw new Error(`git ${args.join(" ")}: ${ran.stderr.toString()}`);
    }
    // Bun.spawnSync with no `env` hands its child the environment this process started with, and
    // no later write to `process.env`, so verifyRef runs in a process started with the GIT_DIR.
    const [accepted, refused] = [repo, scratch()].map((dir) =>
      Bun.spawnSync(
        [
          process.execPath,
          "-e",
          `import { verifyRef } from ${JSON.stringify(AGAINST)}; verifyRef("HEAD", ${JSON.stringify(dir)});`,
        ],
        { env: { ...process.env, GIT_DIR: join(repo, ".git") }, stderr: "pipe", stdout: "pipe" }
      )
    );
    expect(accepted?.stderr.toString()).toBe("");
    expect(accepted?.exitCode).toBe(0);
    expect(refused?.stderr.toString()).toContain('--against: git cannot resolve "HEAD"');
    expect(refused?.exitCode).toBe(1);
  });
});
