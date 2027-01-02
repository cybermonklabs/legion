import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import { signIn } from "@legion/dispatch-e2e/users";
import { type Browser, expect, type Locator, type Page, test } from "@playwright/test";

import {
  agentHost,
  broker,
  dispatch,
  machineLoginPath,
  operator,
  printed,
  reason,
  rigState,
} from "./flow";

const here = dirname(fileURLToPath(import.meta.url));
const rawDir = process.env.WALKTHROUGH_RAW_DIR ?? join(here, "walkthrough/raw");
const takeFiles = [
  "t1-login.cast",
  "b1-machine.webm",
  "t2-session.cast",
  "t3-request.cast",
  "b2-approve.webm",
  "t4-ran.cast",
  "b3-grants.webm",
  "sections.json",
  ".video",
];
const cols = 80;
const rows = 20;
const tmuxSocket = "legion-docs-broker-walkthrough";
const shell = "agent";

interface Section {
  file: string;
  wallSeconds: number;
  actSeconds?: number;
  resultSimilarityAtEnd?: number;
  resultSimilarityBeforeEnd?: number;
  marks: Record<string, number>;
}
const sections: Section[] = [];

type Mark = (name: string) => void;

function marker(file: string): { mark: Mark; seconds: (zeroMs: number) => Record<string, number> } {
  const wall = new Map<string, number>();
  return {
    mark: (name) => {
      if (wall.has(name)) throw new Error(`${file}: the mark ${name} is set twice`);
      wall.set(name, Date.now());
    },
    seconds: (zeroMs) =>
      Object.fromEntries(
        [...wall].map(([name, at]) => [name, Math.round(at - zeroMs) / 1000] as const)
      ),
  };
}

function tmux(...args: string[]): string {
  return execFileSync("tmux", ["-L", tmuxSocket, "-f", "/dev/null", ...args], {
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
  });
}

function screen(): string {
  return tmux("capture-pane", "-p", "-J", "-t", shell);
}

async function waitForScreen(
  pattern: RegExp,
  what: string,
  timeoutMs = 90_000
): Promise<RegExpMatchArray> {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const match = screen().match(pattern);
    if (match !== null) return match;
    await sleep(100);
  }
  throw new Error(`the agent's terminal never showed ${what}:\n${screen()}`);
}

async function type(text: string): Promise<void> {
  for (const character of text) {
    tmux("send-keys", "-t", shell, "-l", character);
    await sleep(38 + Math.floor(Math.random() * 30));
  }
}

async function enter(): Promise<void> {
  await sleep(350);
  tmux("send-keys", "-t", shell, "Enter");
}

function castEnd(cast: string): number {
  const lines = readFileSync(cast, "utf8").trimEnd().split("\n");
  if (lines.length < 2) throw new Error(`${cast} recorded no event`);
  return Number(JSON.parse(lines[lines.length - 1])[0]);
}

async function terminalSection(file: string, act: (mark: Mark) => Promise<void>): Promise<void> {
  const cast = join(rawDir, file);
  const recorder = `rec-${file.replace(/\W/g, "-")}`;
  const marks = marker(file);
  const started = Date.now();
  tmux(
    "new-session",
    "-d",
    "-s",
    recorder,
    "-x",
    String(cols),
    "-y",
    String(rows),
    "env",
    "-u",
    "TMUX",
    "asciinema",
    "rec",
    "--overwrite",
    "--quiet",
    "--cols",
    String(cols),
    "--rows",
    String(rows),
    "--command",
    `tmux -L ${tmuxSocket} attach -t ${shell}`,
    cast
  );
  await waitForAttached();
  await sleep(1_200);
  await act(marks.mark);
  const detached = Date.now();
  tmux("detach-client", "-s", shell);
  const ended = Date.now();
  const deadline = Date.now() + 15_000;
  while (Date.now() < deadline && hasSession(recorder)) await sleep(100);
  if (hasSession(recorder)) throw new Error(`${file}: the recorder never exited`);
  sections.push({
    file,
    marks: marks.seconds(detached - castEnd(cast) * 1000),
    wallSeconds: (ended - started) / 1000,
  });
}

function hasSession(name: string): boolean {
  try {
    tmux("has-session", "-t", name);
    return true;
  } catch {
    return false;
  }
}

async function waitForAttached(): Promise<void> {
  const deadline = Date.now() + 15_000;
  while (Date.now() < deadline) {
    if (tmux("list-clients", "-t", shell, "-F", "#{client_name}").trim() !== "") return;
    await sleep(100);
  }
  throw new Error("the agent's shell never gained its recording client");
}

const pointer = `
  addEventListener("DOMContentLoaded", () => {
    const saved = JSON.parse(sessionStorage.getItem("walkthrough-pointer") ?? "[640,360]");
    let x = saved[0], y = saved[1];
    const dot = document.createElement("div");
    const place = (scale) => { dot.style.transform = "translate(" + x + "px," + y + "px) scale(" + scale + ")"; };
    dot.style.cssText = "position:fixed;left:0;top:0;width:22px;height:22px;margin:-11px 0 0 -11px;" +
      "border-radius:50%;background:rgba(37,99,235,.35);border:2px solid rgba(37,99,235,.9);" +
      "pointer-events:none;z-index:2147483647;transition:transform .12s ease-out";
    place(1);
    document.body.appendChild(dot);
    addEventListener("mousemove", (e) => { x = e.clientX; y = e.clientY; place(1);
      sessionStorage.setItem("walkthrough-pointer", JSON.stringify([x, y])); }, true);
    addEventListener("mousedown", () => place(0.7), true);
    addEventListener("mouseup", () => place(1), true);
  });
`;

const viewport = { height: 720, width: 1280 };

const resultHoldMs = 5_000;
const resultOnCameraSeconds = 2.5;
const resultMinSimilarity = 0.95;

interface ResultFrame {
  clip: { height: number; width: number; x: number; y: number };
  reference: string;
}

async function holdOnResult(
  page: Page,
  result: Locator,
  reference: string,
  mark: Mark
): Promise<ResultFrame> {
  await expect(result).toBeVisible();
  await expect(result).toBeInViewport({ ratio: 1 });
  mark("result");
  const text = await result.evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const { x, y, width, height } = range.getBoundingClientRect();
    return { connected: element.isConnected, height, width, x, y };
  });
  if (
    !text.connected ||
    text.width <= 0 ||
    text.height <= 0 ||
    text.x < 0 ||
    text.y < 0 ||
    text.x + text.width > viewport.width ||
    text.y + text.height > viewport.height
  ) {
    throw new Error(
      `the result's text measures ${JSON.stringify(text)}, not a box inside the ` +
        `${viewport.width}x${viewport.height} viewport: ${result}`
    );
  }
  await page.mouse.move(text.x + Math.min(text.width / 2, 120), text.y + text.height + 48, {
    steps: 12,
  });
  await sleep(400);
  const x = Math.max(0, Math.floor(text.x) - 4);
  const y = Math.max(0, Math.floor(text.y) - 4);
  const clip = {
    height: Math.min(viewport.height - y, Math.ceil(text.height) + 8),
    width: Math.min(viewport.width - x, Math.ceil(text.width) + 8),
    x,
    y,
  };
  await page.screenshot({ path: reference });
  await sleep(resultHoldMs);
  return { clip, reference };
}

function similarity(video: string, at: number, result: ResultFrame): number {
  const box = `crop=${result.clip.width}:${result.clip.height}:${result.clip.x}:${result.clip.y}`;
  const run = spawnSync(
    "ffmpeg",
    [
      "-nostats",
      "-ss",
      at.toFixed(3),
      "-i",
      video,
      "-i",
      result.reference,
      "-lavfi",
      `[0:v]format=gray,${box}[seen];[1:v]format=gray,${box}[shown];[seen][shown]ssim`,
      "-frames:v",
      "1",
      "-f",
      "null",
      "-",
    ],
    { encoding: "utf8" }
  );
  const all = run.stderr.match(/SSIM .*All:([0-9.]+)/);
  if (run.status !== 0 || all === null) {
    throw new Error(`ffmpeg could not compare ${video} at ${at}s:\n${run.stderr}`);
  }
  return Number(all[1]);
}

async function browserSection(
  browser: Browser,
  file: string,
  baseURL: string,
  act: (page: Page, hold: (result: Locator) => Promise<void>, mark: Mark) => Promise<void>
): Promise<void> {
  const context = await browser.newContext({
    baseURL,
    recordVideo: { dir: join(rawDir, ".video"), size: viewport },
    viewport,
  });
  await signIn(context, operator);
  await context.addInitScript(pointer);
  const marks = marker(file);
  const created = Date.now();
  const page = await context.newPage();
  await page.mouse.move(viewport.width / 2, viewport.height / 2);
  const acting = Date.now();
  let result: ResultFrame | undefined;
  await act(
    page,
    async (locator) => {
      if (result !== undefined) throw new Error(`${file}: a section holds on one result, its last`);
      result = await holdOnResult(
        page,
        locator,
        join(rawDir, ".video", `${file}.result.png`),
        marks.mark
      );
    },
    marks.mark
  );
  if (result === undefined) throw new Error(`${file}: the section never held on its result`);
  const actSeconds = (Date.now() - acting) / 1000;
  await context.close();
  const wallSeconds = (Date.now() - created) / 1000;
  const video = join(rawDir, file);
  await page.video()?.saveAs(video);
  const length = Number(
    execFileSync(
      "ffprobe",
      ["-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", video],
      { encoding: "utf8" }
    ).trim()
  );
  const resultSimilarityAtEnd = similarity(video, length - 0.1, result);
  const resultSimilarityBeforeEnd = similarity(video, length - resultOnCameraSeconds, result);
  sections.push({
    actSeconds,
    file,
    marks: marks.seconds(created),
    resultSimilarityAtEnd,
    resultSimilarityBeforeEnd,
    wallSeconds,
  });
  if (Math.min(resultSimilarityAtEnd, resultSimilarityBeforeEnd) < resultMinSimilarity) {
    throw new Error(
      `${file}: its last ${resultOnCameraSeconds}s do not show the result the page showed ` +
        `(similarity ${resultSimilarityBeforeEnd}, then ${resultSimilarityAtEnd}; need ` +
        `${resultMinSimilarity}); the page's frame is ${result.reference}; re-record it`
    );
  }
}

async function pointAt(page: Page, locator: Locator): Promise<void> {
  const box = await locator.boundingBox();
  if (box === null) throw new Error("pointAt: the target has no box");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2, { steps: 25 });
}

async function clickVisibly(page: Page, locator: Locator): Promise<void> {
  await pointAt(page, locator);
  await sleep(400);
  await page.mouse.down();
  await sleep(90);
  await page.mouse.up();
}

test("record the broker walkthrough's raw footage", async ({ browser }) => {
  test.setTimeout(900_000);
  const rig = rigState();
  for (const file of takeFiles) rmSync(join(rawDir, file), { force: true, recursive: true });
  mkdirSync(rawDir, { recursive: true });

  tmux(
    "new-session",
    "-d",
    "-s",
    shell,
    "-x",
    String(cols),
    "-y",
    String(rows),
    rig.agentExec,
    "bash"
  );
  tmux("set-option", "-g", "status", "off");
  await waitForScreen(new RegExp(`${agentHost}:~/demo[#$] $`, "m"), "its prompt");
  tmux("send-keys", "-t", shell, "clear", "Enter");
  await sleep(500);

  try {
    let code = "";
    await terminalSection("t1-login.cast", async (mark) => {
      mark("typing");
      await type("agent-secrets machine login");
      await enter();
      code = (await waitForScreen(printed.loginCode, "a login code"))[1];
      mark("code");
      await waitForScreen(
        /approve only if the code matches this terminal/,
        "where to enter the code"
      );
      await sleep(4_000);
    });

    await browserSection(browser, "b1-machine.webm", rig.dispatchUrl, async (page, hold, mark) => {
      await page.goto(machineLoginPath);
      await expect(dispatch.machineLoginHeading(page)).toBeVisible();
      mark("page");
      await sleep(1_200);
      const field = dispatch.codeField(page);
      await clickVisibly(page, field);
      mark("typing");
      await field.pressSequentially(code, { delay: 140 });
      await sleep(500);
      await clickVisibly(page, dispatch.lookUp(page));
      await expect(dispatch.machineLoginRecord(page)).toBeVisible();
      mark("record");
      await sleep(3_500);
      await clickVisibly(page, dispatch.approve(page));
      mark("approve");
      await hold(dispatch.machineLoginApproved(page));
    });

    await waitForScreen(
      new RegExp(
        `approve only if the code matches this terminal\\n(?:.*\\n)*?${agentHost}:~/demo[#$] $`,
        "m"
      ),
      "the login returning"
    );
    await terminalSection("t2-session.cast", async (mark) => {
      mark("status-typing");
      await type("agent-secrets machine login-status");
      await enter();
      await waitForScreen(/^issued$/m, "issued");
      mark("issued");
      await sleep(1_500);
      mark("register-typing");
      await type("agent-secrets register --wait 10 --exec -- bash");
      await enter();
      await sleep(1_500);
      mark("self-typing");
      await type("agent-secrets self");
      await enter();
      await waitForScreen(new RegExp(`operator: ${operator}`), "the session's operator");
      mark("self");
      await sleep(6_500);
    });

    tmux("send-keys", "-t", shell, "clear", "Enter");
    await sleep(500);
    let requestId = "";
    await terminalSection("t3-request.cast", async (mark) => {
      mark("typing");
      await type(`agent-secrets DEMO_API_KEY --reason "${reason}" -- ./check-demo-key.sh`);
      await enter();
      requestId = (await waitForScreen(printed.requestWaiting, "the pending request"))[1];
      await waitForScreen(printed.approvePage, "the request's page on the broker");
      mark("waiting");
      await sleep(3_500);
    });

    await terminalSection("t4-ran.cast", async (markTerminal) => {
      let keyShownAt = 0;
      const keyShown = waitForScreen(printed.keyReached, "the command's output", 180_000).then(
        () => {
          keyShownAt = Date.now();
          markTerminal("key");
        }
      );
      await browserSection(
        browser,
        "b2-approve.webm",
        rig.dispatchUrl,
        async (page, hold, mark) => {
          await page.goto("/");
          const row = dispatch.inboxRequest(page);
          await expect(row).toBeVisible();
          mark("inbox");
          await sleep(5_000);
          await row.evaluate((link) => link.removeAttribute("target"));
          await clickVisibly(page, row);
          await expect(broker.requestReason(page)).toBeVisible();
          await expect(broker.signedIn(page)).toBeVisible();
          mark("record");
          await sleep(11_000);
          await clickVisibly(page, broker.approve(page));
          mark("approve");
          markTerminal("approve");
          await hold(broker.requestGranted(page));
        }
      );
      await keyShown;
      await sleep(Math.max(0, keyShownAt + 4_500 - Date.now()));
      markTerminal("status-typing");
      await type("agent-secrets status ");
      markTerminal("status-word");
      await type(requestId);
      markTerminal("status-typed");
      await enter();
      await waitForScreen(new RegExp(`decided_by: ${operator}`), "who decided");
      markTerminal("decided");
      await sleep(3_500);
    });

    await browserSection(browser, "b3-grants.webm", rig.dispatchUrl, async (page, hold, mark) => {
      await page.goto("/");
      await expect(dispatch.settings(page)).toBeVisible();
      mark("inbox");
      await sleep(1_500);
      await clickVisibly(page, dispatch.settings(page));
      mark("settings");
      const grants = dispatch.liveGrants(page);
      await expect(grants.getByText("DEMO_API_KEY")).toBeVisible();
      mark("grants");
      await sleep(1_000);
      await grants.evaluate((section) =>
        section.scrollIntoView({ behavior: "smooth", block: "start" })
      );
      const grantRow = grants.getByRole("row", { name: /DEMO_API_KEY/ });
      await expect(grantRow).toBeInViewport({ ratio: 1 });
      mark("row");
      await sleep(1_000);
      await pointAt(
        page,
        grants.getByRole("cell", { name: `Approved by ${operator}`, exact: true })
      );
      await sleep(2_000);
      mark("revoke");
      await pointAt(page, grants.getByRole("button", { name: "Revoke" }));
      await sleep(3_000);
      await hold(grantRow);
    });
    rmSync(join(rawDir, ".video"), { force: true, recursive: true });
  } finally {
    tmux("kill-server");
    writeFileSync(join(rawDir, "sections.json"), `${JSON.stringify(sections, null, 2)}\n`);
  }
});
