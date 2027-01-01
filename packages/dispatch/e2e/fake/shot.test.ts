import { afterEach, expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import {
  claimStart,
  failures,
  parseShotArgs,
  pickLauncher,
  releaseStart,
  serverVersion,
  USAGE,
} from "./shot";
import {
  type Answer,
  answerChecks,
  freshEntries,
  LOADING_LINE,
  LOADING_TEXTS,
  NOTHING_FRESH,
  type Report,
  reportChecks,
  SIZES,
} from "./shot-page";
import { type Launcher, launcherFile, publishLauncher, readLauncher, writeState } from "./ui-state";

const WEB_SRC = fileURLToPath(new URL("../../web/src", import.meta.url));
const dirs: string[] = [];

function scratch(): string {
  const dir = mkdtempSync(join(tmpdir(), "ui-shot-state-"));
  dirs.push(dir);
  return dir;
}

afterEach(() => {
  for (const dir of dirs.splice(0)) rmSync(dir, { force: true, recursive: true });
});

function launcher(port: number, pid = process.pid): Launcher {
  return {
    fakeUrl: "http://127.0.0.1:4000",
    pageUrl: `http://127.0.0.1:${port}`,
    pid,
    token: `t${port}`,
  };
}

const answering = async () => true;

async function endedPid(): Promise<number> {
  const child = spawn(process.execPath, ["-e", "0"]);
  await new Promise((resolve) => child.once("exit", resolve));
  if (child.pid === undefined) throw new Error("no pid");
  return child.pid;
}

test("the arguments name a route and each option", () => {
  expect(
    parseShotArgs([
      "/issues/CORE-1",
      "--port",
      "5173",
      "--expect",
      "Plan",
      "--expect",
      "Steps",
      "--dark",
      "--only",
      "phone",
      "--out",
      "shots",
    ])
  ).toEqual({
    dark: true,
    expects: ["Plan", "Steps"],
    only: "phone",
    out: "shots",
    port: 5173,
    route: "/issues/CORE-1",
  });
  expect(parseShotArgs(["/"])).toEqual({
    dark: false,
    expects: [],
    only: undefined,
    out: undefined,
    port: undefined,
    route: "/",
  });
});

test("a missing route, a route that is not a path, a bad port or size is a usage error", () => {
  expect(parseShotArgs([])).toBe(USAGE);
  expect(parseShotArgs(["/", "/two"])).toBe(USAGE);
  expect(parseShotArgs(["issues/CORE-1"])).toMatch(/is a path on the page/u);
  expect(parseShotArgs(["/", "--port", "0"])).toMatch(/--port must be a TCP port/u);
  expect(parseShotArgs(["/", "--only", "tablet"])).toMatch(/--only takes desktop or phone/u);
  expect(parseShotArgs(["/", "--expect", " "])).toBe("--expect needs a text");
  expect(parseShotArgs(["/", "--wide"])).toMatch(/Unknown option/u);
});

test("a launch is kept under its page port and this user, and its stop removes it", () => {
  const dir = scratch();
  const stop = publishLauncher(launcher(5173), dir);
  const other = publishLauncher(launcher(5174), dir);

  expect(readLauncher(launcherFile(5173, dir))).toEqual(launcher(5173));
  expect(readLauncher(launcherFile(5174, dir))).toEqual(launcher(5174));
  expect(launcherFile(5173, dir)).toContain(`-${process.getuid?.() ?? ""}-5173.json`);
  stop();
  expect(existsSync(launcherFile(5173, dir))).toBe(false);
  expect(existsSync(launcherFile(5174, dir))).toBe(true);
  other();
});

test("a stop does not remove the file of a later launch on the same port", () => {
  const dir = scratch();
  const stop = publishLauncher({ ...launcher(5173), pid: 1 }, dir);
  writeState(launcherFile(5173, dir), launcher(5173));

  stop();

  expect(readLauncher(launcherFile(5173, dir))).toEqual(launcher(5173));
});

test("the one running launch is found, and a launch whose process ended is not", async () => {
  const dir = scratch();
  writeState(launcherFile(5174, dir), launcher(5174, await endedPid()));
  publishLauncher(launcher(5173), dir);

  expect(await pickLauncher(dir, undefined, answering)).toEqual(launcher(5173));
  expect(await pickLauncher(dir, 5174, answering)).toMatch(
    /^no bun run ui of yours serves page port 5174; start one/u
  );
});

test("a record whose process lives but whose fake does not answer is not a running launch", async () => {
  const dir = scratch();
  publishLauncher(launcher(5173), dir);
  publishLauncher(launcher(5174), dir);
  const only5173 = async (found: Launcher) => found.pageUrl.endsWith(":5173");

  expect(await pickLauncher(dir, undefined, only5173)).toEqual(launcher(5173));
  expect(await pickLauncher(dir, 5174, only5173)).toBe(
    `the fake of the bun run ui on http://127.0.0.1:5174 (process ${process.pid}) does not answer; start bun run ui again`
  );
});

test("no launch, or two, tells the owner to start bun run ui or pass --port", async () => {
  const dir = scratch();
  expect(await pickLauncher(dir, undefined, answering)).toBe(
    "no bun run ui of yours is running; start `bun run ui` in packages/dispatch, or pass --port with the page port of one that runs"
  );
  publishLauncher(launcher(5173), dir);
  publishLauncher(launcher(5174), dir);

  expect(await pickLauncher(dir, undefined, answering)).toBe(
    "2 bun run ui launches of yours are running (page ports 5173, 5174); pass --port with one of them"
  );
  expect(await pickLauncher(dir, 5174, answering)).toEqual(launcher(5174));
});

test("one run claims the start of the shot server; a claim of a process that ended is taken over", async () => {
  const lock = join(scratch(), "start");

  expect(claimStart(lock)).toBe(true);
  expect(claimStart(lock)).toBe(false);
  releaseStart(lock);
  expect(existsSync(lock)).toBe(false);
  writeFileSync(lock, `${await endedPid()}\n`);
  expect(claimStart(lock)).toBe(true);
  expect(readFileSync(lock, "utf8").trim()).toBe(String(process.pid));
  releaseStart(lock);
});

test("the shot server's version follows every file it imports, and no other", () => {
  const dir = scratch();
  writeFileSync(join(dir, "entry.ts"), 'import { b } from "./b";\nexport const a = b;\n');
  writeFileSync(join(dir, "b.ts"), 'import type { C } from "./c";\nexport const b = 1;\n');
  writeFileSync(join(dir, "c.ts"), "export type C = number;\n");
  writeFileSync(join(dir, "other.ts"), "export const other = 1;\n");
  const first = serverVersion(join(dir, "entry.ts"));

  writeFileSync(join(dir, "other.ts"), "export const other = 2;\n");
  expect(serverVersion(join(dir, "entry.ts"))).toBe(first);
  writeFileSync(join(dir, "c.ts"), "export type C = string;\n");
  expect(serverVersion(join(dir, "entry.ts"))).not.toBe(first);
});

test("the shot server's version covers the page checks it runs", () => {
  expect(serverVersion()).toMatch(/^[0-9a-f]{16}$/u);
});

const report = (
  checked: number,
  unanswered: string[] = [],
  offContract: string[] = []
): Report => ({
  checked,
  offContract,
  unanswered,
});

function failed(checks: readonly { ok: boolean; text: string }[]): string[] {
  return checks.filter((check) => !check.ok).map((check) => check.text);
}

test("the report passes a run the fake checked answers in, with nothing new unanswered or off contract", () => {
  expect(
    failed(reportChecks(freshEntries(report(4, ["GET /a: x"]), report(9, ["GET /a: x"]))))
  ).toEqual([]);
});

test("the report fails a run in which the fake checked nothing", () => {
  expect(failed(reportChecks(freshEntries(report(4), report(4))))).toEqual([
    "the fake checked no answer against the API contract during this run, so nothing was checked",
  ]);
});

test("the report fails on what joined its lists during the run, and not on what was there before", () => {
  const fresh = freshEntries(
    report(1, ["GET /old: x"], ["GET /old 200: y"]),
    report(3, ["GET /new: x", "GET /old: x"], ["GET /new 200: y", "GET /old 200: y"])
  );

  expect(failed(reportChecks(fresh))).toEqual([
    "the fake could not answer GET /new: x",
    "the fake answered off the API contract: GET /new 200: y",
  ]);
});

test("a report whose entries were replaced by as many new ones is a restart, not a clean run", () => {
  const fresh = freshEntries(report(1, ["GET /old: x"]), report(5, ["GET /new: x"]));

  expect(fresh.restarted).toBe(true);
  expect(failed(reportChecks(fresh))[0]).toMatch(/^the fake restarted during this run/u);
  expect(failed(reportChecks(freshEntries(report(9, ["GET /a: x"]), report(2))))[0]).toMatch(
    /^the fake restarted during this run/u
  );
});

test("what a size already names is not repeated for the run, and the rest still fails the run", () => {
  const fresh = freshEntries(report(1), report(3, ["GET /mine: x", "GET /theirs: x"]));

  expect(
    failed(reportChecks(fresh, { offContract: new Set(), unanswered: new Set(["GET /mine: x"]) }))
  ).toEqual(["the fake could not answer GET /theirs: x"]);
  expect(
    reportChecks(fresh, {
      offContract: new Set(),
      unanswered: new Set(["GET /mine: x", "GET /theirs: x"]),
    }).map((check) => check.text)
  ).toContain("the fake reported no other request it could not answer");
});

function answer(path: string, status = 200, body?: unknown, search = ""): Answer {
  return {
    body: body === undefined ? undefined : Buffer.from(JSON.stringify(body)),
    contentType: "application/json",
    method: "GET",
    name: `GET ${path}${search}`,
    path,
    status,
  };
}

test("a size whose page sent the fake nothing, or nothing the contract covers, checked nothing", () => {
  expect(failed(answerChecks([], report(0), NOTHING_FRESH).checks)).toEqual([
    "the page sent no request to the fake, so nothing was checked against the API contract",
  ]);
  expect(failed(answerChecks([answer("/auth/whoami")], report(0), NOTHING_FRESH).checks)).toEqual([
    "the fake checked none of this page's answers against the API contract, so nothing was checked",
  ]);
  expect(
    failed(
      answerChecks([answer("/auth/whoami"), answer("/api/v1/projects")], report(0), NOTHING_FRESH)
        .checks
    )
  ).toEqual([]);
});

test("a size names each request the fake refused on its page, under /api or /auth, every run", () => {
  const refused = (path: string) =>
    answer(path, 501, {
      code: "FAKE_UNANSWERED",
      error: `GET ${path}: no endpoint takes this request`,
    });
  const answered = answerChecks(
    [answer("/api/v1/projects"), refused("/auth/shot"), refused("/api/v1/none")],
    report(0),
    NOTHING_FRESH
  );

  expect(failed(answered.checks)).toEqual([
    "the fake could not answer GET /auth/shot: no endpoint takes this request; GET /api/v1/none: no endpoint takes this request",
  ]);
});

test("a size takes the new report entries its own requests made, and leaves the others", () => {
  const fresh = freshEntries(
    report(0),
    report(2, [], ["GET /api/v1/projects/CORE 200: not a project", "GET /api/v1/other 200: no"])
  );
  const answered = answerChecks(
    [answer("/api/v1/projects"), answer("/api/v1/projects/CORE")],
    report(0),
    fresh
  );

  expect(failed(answered.checks)).toEqual([
    "the fake answered off the API contract: GET /api/v1/projects/CORE 200: not a project",
  ]);
  expect([...answered.offContract]).toEqual(["GET /api/v1/projects/CORE 200: not a project"]);
});

test("each failure names its size, and a failure of the report names the run", () => {
  const [desktop, phone] = SIZES;
  if (desktop === undefined || phone === undefined) throw new Error("no sizes");
  expect(
    failures({
      report: [{ ok: false, text: "the fake checked no answer" }],
      sizes: [
        { checks: [{ ok: true, text: "fine" }], png: "a.png", settledMs: 1, size: desktop },
        {
          checks: [{ ok: false, text: 'still shows "Loading issue…"' }],
          png: "b.png",
          settledMs: undefined,
          size: phone,
        },
      ],
    })
  ).toEqual(['phone: still shows "Loading issue…"', "this run: the fake checked no answer"]);
});

function webSources(): string[] {
  return [...new Bun.Glob("**/*.{ts,tsx}").scanSync({ cwd: WEB_SRC })]
    .filter((name) => !/\.(?:test|spec|stories)\.tsx?$/u.test(name))
    .map((name) => readFileSync(join(WEB_SRC, name), "utf8"));
}

test("every loading line the web app writes is one the check sees, and each reconnect text is the app's", () => {
  const sources = webSources();
  const written = new Set(
    sources.flatMap((text) => text.match(/Loading(?:[^"`<>{}\n\\…]|\$?\{[^{}\n]*\})*…/gu) ?? [])
  );
  const drawn = [...written].map((line) => line.replace(/\$?\{[^{}\n]*\}/gu, "words"));

  expect(drawn.length).toBeGreaterThan(20);
  expect(drawn.filter((line) => !LOADING_LINE.test(line))).toEqual([]);
  expect(LOADING_LINE.test("Projects ready")).toBe(false);
  for (const text of LOADING_TEXTS) {
    expect(sources.some((source) => source.includes(text))).toBe(true);
  }
  expect(sources.some((source) => source.includes("data-view-loading"))).toBe(true);
});
