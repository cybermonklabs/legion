import { expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { groupWatchedBy } from "@legion/envoy-client/process-group";
import { markRow, useRowGuard } from "@legion/test-fixtures/deadline";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { settled } from "@legion/test-fixtures/wait";

import {
  chromiumStubProjectNames,
  type ListedRow,
  type Listing,
  projectsOnCommandLine,
  rowsOfListing,
  stubProjectNames,
  stubSpecs,
} from "./configurations";
import realConfig from "./playwright.config";
import { recordingFor } from "./stub/recordings";
import { stubSelection } from "./stub/selection";
import { stackDeclaration } from "./stub/stack-declaration";

const dispatch = fileURLToPath(new URL("..", import.meta.url));
const environmentCommand = hostTool("env");

async function listRows(projects: readonly string[], files: readonly string[]) {
  if (environmentCommand === null) throw new Error("the Playwright listing needs env on PATH");
  const environment = { HOME: process.env.HOME, PATH: process.env.PATH };
  const [command, ...args] = groupWatchedBy([
    environmentCommand,
    "-i",
    ...Object.entries(environment).flatMap(([name, value]) =>
      value === undefined ? [] : [`${name}=${value}`]
    ),
    "bunx",
    "playwright",
    "test",
    "--config=e2e/playwright.config.ts",
    ...projects.map((project) => `--project=${project}`),
    ...files.map((file) => `e2e/${file}`),
    "--list",
    "--reporter=json",
  ]);
  const child = spawn(command, args, {
    cwd: dispatch,
    env: environment,
    detached: true,
    stdio: ["pipe", "pipe", "pipe"],
  });
  const completion = Promise.withResolvers<number | null>();
  child.on("error", completion.reject);
  child.stdin?.on("error", completion.reject);
  const stdout: Buffer[] = [];
  const stderr: Buffer[] = [];
  const maxBuffer = 4 * 1024 * 1024;
  for (const [name, stream, chunks] of [
    ["stdout", child.stdout, stdout],
    ["stderr", child.stderr, stderr],
  ] as const) {
    let bytes = 0;
    stream?.on("data", (chunk: Buffer) => {
      if (bytes > maxBuffer) return;
      bytes += chunk.byteLength;
      if (bytes <= maxBuffer) {
        chunks.push(chunk);
        return;
      }
      const overflow = new Error(`bunx ${name} exceeded maxBuffer of ${maxBuffer} bytes`);
      completion.reject(Object.assign(overflow, { code: "ENOBUFS" }));
    });
    stream?.on("error", completion.reject);
  }
  child.once("close", completion.resolve);
  let outcome: { rows: ListedRow[] } | { error: unknown };
  try {
    const status = await settled("the real Playwright JSON listing to finish", completion.promise);
    const result = {
      status,
      stdout: Buffer.concat(stdout).toString("utf8"),
      stderr: Buffer.concat(stderr).toString("utf8"),
    };
    expect(result.status, result.stderr || result.stdout).toBe(0);
    outcome = { rows: rowsOfListing(JSON.parse(result.stdout) as Listing) };
  } catch (error) {
    outcome = { error };
  }
  const cleanupErrors: unknown[] = [];
  for (const stream of [child.stdin, child.stdout, child.stderr]) {
    try {
      stream?.destroy();
    } catch (error) {
      cleanupErrors.push(error);
    }
  }
  if (cleanupErrors.length > 0) {
    throw new AggregateError(
      [...("error" in outcome ? [outcome.error] : []), ...cleanupErrors],
      "the Playwright listing could not close its owned pipes"
    );
  }
  if ("error" in outcome) throw outcome.error;
  return outcome.rows;
}

const specs = ["stub-engines.stub.e2e.ts", "nav.stub.e2e.ts"];
const engineProjects = ["stub-webkit", "stub-webkit-iphone", "stub-firefox"];
const engines = "stub-engines.stub.e2e.ts › ";
const navIssue =
  "nav.stub.e2e.ts › issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes";
const safariOnly = `${engines}the issue page draws in Desktop Safari from the recording Desktop Safari made @webkit @engine-only`;
const firefoxOnly = `${engines}the issue page draws in Desktop Firefox from the recording Desktop Firefox made @firefox @engine-only`;
const phoneOnly = `${engines}on a phone the issue page a recording answers draws in WebKit on an iPhone @engine-only`;
const navBadge =
  "nav.stub.e2e.ts › the Inbox count is the same badge in the phone top bar and the drawer @phone @phone-only";

function rowsIn(rows: readonly ListedRow[], project: string): string[] {
  return rows
    .filter((row) => row.project === project)
    .map((row) => `${row.file} › ${row.title}`)
    .sort();
}

test("each twin lists its own engine's rows, and no Chromium project lists an @engine-only row", async () => {
  markRow();
  useRowGuard(35_000);
  const rows = await listRows(["stub", "stub-phone", ...engineProjects], specs);
  const desktop = rowsIn(rows, "stub");
  const rowsFor = (project: string) => rowsIn(rows, project);
  expect(new Set(desktop.map((row) => row.split(" › ")[0])), desktop.join(" | ")).toEqual(
    new Set(["nav.stub.e2e.ts"])
  );
  expect(desktop).toContain(navIssue);
  expect(rowsFor("stub-webkit")).toEqual([safariOnly]);
  expect(rowsFor("stub-firefox")).toEqual([firefoxOnly]);
  expect(rowsFor("stub-webkit-iphone")).toEqual([navBadge, phoneOnly].sort());
  expect(rowsFor("stub-phone")).toContain(navBadge);
  for (const project of ["stub", "stub-phone"]) {
    expect(
      rowsFor(project).filter((row) => row.includes("@engine-only")),
      project
    ).toEqual([]);
  }
}, 35_000);

function engineOnlyTitles(): { file: string; title: string }[] {
  const e2e = fileURLToPath(new URL(".", import.meta.url));
  return readdirSync(e2e)
    .filter((file) => stubSpecs.test(file))
    .flatMap((file) =>
      [
        ...readFileSync(join(e2e, file), "utf8").matchAll(
          /\btest(?:\.\w+)?\(\s*(["`])([^"`\n]*\s@engine-only(?=[\s"`])[^"`\n]*)\1/g
        ),
      ].map((match) => ({ file, title: match[2] ?? "" }))
    );
}

test("every @engine-only row of a stubbed spec runs in a twin and in no Chromium project", async () => {
  markRow();
  useRowGuard(35_000);
  const tagged = engineOnlyTitles();
  expect(tagged.length).toBeGreaterThan(0);
  const listed = await listRows(stubProjectNames, [...new Set(tagged.map((row) => row.file))]);
  for (const { file, title } of tagged) {
    const projects = listed
      .filter((row) => row.file === file && row.title.includes(title))
      .map((row) => row.project);
    expect(
      projects.filter((project) => engineProjects.includes(project)),
      `${file} › ${title}: no twin runs it`
    ).not.toEqual([]);
    expect(
      projects.filter((project) => chromiumStubProjectNames.includes(project)),
      `${file} › ${title}`
    ).toEqual([]);
  }
}, 35_000);

test("a moved WebKit-iPhone row keeps its engine", () => {
  const title =
    "Attach file adds a saved file to the live draft before Send delivers its reference @phone";
  for (const name of ["webkit-iphone", "stub-webkit-iphone"]) {
    const grep = realConfig.projects?.find((project) => project.name === name)?.grep;
    const patterns = grep === undefined ? [] : Array.isArray(grep) ? grep : [grep];
    expect(
      patterns.some((pattern) => pattern.test(title)),
      name
    ).toBe(true);
  }
});

test("a run of only one of the three is a stubbed run, which starts no stack", () => {
  for (const project of engineProjects) {
    const env: NodeJS.ProcessEnv = {};
    const selection = stubSelection({
      argv: [`--project=${project}`],
      env,
      processes: 1,
      projects: stubProjectNames,
    });
    expect(selection, project).toEqual({
      declared: true,
      holdsStubRow: true,
      onlyStub: true,
      recording: false,
    });
    expect(env.DISPATCH_E2E_STUB_ONLY, project).toBe("1");
  }
});

test("the package's stub command selects every stub project and never starts the stack", () => {
  const manifest = JSON.parse(readFileSync(join(dispatch, "package.json"), "utf8"));
  const argv = manifest.scripts["e2e:stub"].split(/\s+/);
  expect(projectsOnCommandLine(argv)).toEqual([...stubProjectNames]);
  expect(stubSelection({ argv, env: {}, processes: 1, projects: stubProjectNames }).onlyStub).toBe(
    true
  );
});

test("a real-stack declaration on a stub spec names all five stub projects", () => {
  expect(stackDeclaration(specs[0], "/** @stack real needs a server */")).toEqual({
    fault: expect.stringMatching(
      /@stack real.*projects \(stub, stub-phone, stub-webkit, stub-webkit-iphone, stub-firefox\)/
    ),
  });
});

test("each twin records and replays its own rows, in a directory named for it", () => {
  for (const project of engineProjects) {
    expect(recordingFor({ file: specs[0], project, title: "a row @webkit" }, ".har")).toBe(
      `${project}/stub-engines/a-row-webkit.har`
    );
  }
});
