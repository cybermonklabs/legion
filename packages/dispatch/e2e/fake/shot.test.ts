import { afterEach, expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { existsSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { failures, parseShotArgs, pickLauncher, USAGE } from "./shot";
import { type Report, reportChecks, SIZES } from "./shot-page";
import { type Launcher, launcherFile, publishLauncher, readLauncher, writeState } from "./ui-state";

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

  expect(pickLauncher(dir, undefined)).toEqual(launcher(5173));
  expect(pickLauncher(dir, 5174)).toMatch(
    /^no bun run ui of yours serves page port 5174; start one/u
  );
});

test("no launch, or two, tells the owner to start bun run ui or pass --port", () => {
  const dir = scratch();
  expect(pickLauncher(dir, undefined)).toBe(
    "no bun run ui of yours is running; start `bun run ui` in packages/dispatch, or pass --port with the page port of one that runs"
  );
  publishLauncher(launcher(5173), dir);
  publishLauncher(launcher(5174), dir);

  expect(pickLauncher(dir, undefined)).toBe(
    "2 bun run ui launches of yours are running (page ports 5173, 5174); pass --port with one of them"
  );
  expect(pickLauncher(dir, 5174)).toEqual(launcher(5174));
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

test("the report passes a run the fake checked answers in, with nothing new unanswered or off contract", () => {
  expect(
    reportChecks(report(4, ["GET /a: x"]), report(9, ["GET /a: x"])).every((check) => check.ok)
  ).toBe(true);
});

test("the report fails a run in which the fake checked nothing", () => {
  const checks = reportChecks(report(4), report(4));

  expect(checks.filter((check) => !check.ok).map((check) => check.text)).toEqual([
    "the fake checked no answer against the API contract during this run, so nothing was checked",
  ]);
});

test("the report fails on what joined its lists during the run, and not on what was there before", () => {
  const checks = reportChecks(
    report(1, ["GET /old: x"], ["GET /old 200: y"]),
    report(3, ["GET /old: x", "GET /new: x"], ["GET /old 200: y", "GET /new 200: y"])
  );

  expect(checks.filter((check) => !check.ok).map((check) => check.text)).toEqual([
    "the fake could not answer GET /new: x",
    "the fake answered off the API contract: GET /new 200: y",
  ]);
});

test("a fake that restarted during the run fails the report, which no longer covers the run", () => {
  const [check] = reportChecks(report(9, ["GET /a: x"]), report(2));

  expect(check?.ok).toBe(false);
  expect(check?.text).toMatch(/^the fake restarted during this run/u);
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
