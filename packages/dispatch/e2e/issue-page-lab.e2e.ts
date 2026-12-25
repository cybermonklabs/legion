/*
 * Scratch, never committed: the Conversation rows of t-measure-lab's lab (branch
 * INFRA-5939/measure-lab at 1a8c84a3, e2e/issue-page-load.e2e.ts and e2e/page-reads.ts) on the seed
 * of INFRA-1196's workload, run at #12990's merge base and at its head. Rows 1, 3, 4 and 7 as the lab
 * writes them, for the Conversation view; and the plan's Conversation acts (t-conversation-pages,
 * "Row 4's older-page act and Row 7's anchoring case"): scrolled to the oldest drawn thread until
 * the older page draws, with its three limits of 200 ms, and the thread in view kept at its place.
 */
import { spawn } from "node:child_process";
import { mkdtempSync, readdirSync } from "node:fs";
import { homedir, tmpdir } from "node:os";
import { join } from "node:path";

import {
  type Browser,
  type Cookie,
  devices,
  expect,
  type Page,
  type TestInfo,
  test,
} from "@playwright/test";

import { baseUrl } from "./api";
import {
  type FirstLoadPlan,
  installObservers,
  judgeReading,
  LOADS,
  type PageReading,
  PRESS_BOUND_MS,
  readFirstLoad,
} from "./page-reads";
import { SEED_READER, seedIssue1196Workload, seedProjectInfraShape } from "./page-reads-seed";
import { resetDatabase } from "./reset";
import { signIn } from "./users";

let workload: { key: string };
let shape: { project: string; issueKey: string };

test.beforeAll(async () => {
  test.setTimeout(1_800_000);
  const started = Date.now();
  await resetDatabase();
  shape = await seedProjectInfraShape();
  workload = await seedIssue1196Workload(shape.project);
  console.log(`LAB seeds written in ${Math.round((Date.now() - started) / 1000)} s`);
});

function cpuRateOf(testInfo: TestInfo): number {
  const { metadata } = testInfo.project;
  return typeof metadata === "object" &&
    metadata !== null &&
    "cpuRate" in metadata &&
    typeof metadata.cpuRate === "number"
    ? metadata.cpuRate
    : 1;
}

function widthOf(testInfo: TestInfo): number {
  return testInfo.project.use.viewport?.width ?? 1440;
}

function contextOf(browser: Browser, testInfo: TestInfo) {
  return async () => {
    const context = await browser.newContext(testInfo.project.use);
    await signIn(context, SEED_READER);
    return context;
  };
}

function report(reading: PageReading): void {
  const judged = judgeReading(reading, { held: true, timesAdvisory: false });
  console.log(judged.line);
  expect
    .soft(judged.fails, `${judged.line} broke ${judged.broken.join(", ") || "no bound"}`)
    .toBe(false);
}

function issueUrl(tab: "dashboard" | "conversation"): string {
  return new URL(`/issues/${workload.key}/${tab}`, baseUrl).toString();
}

function planOf(browser: Browser, testInfo: TestInfo): FirstLoadPlan {
  return {
    cpuRate: cpuRateOf(testInfo),
    kind: "issue",
    newContext: contextOf(browser, testInfo),
    placeholders: [
      [workload.key, "{key}"],
      [shape.project, "{project}"],
    ],
    url: issueUrl("conversation"),
    view: "conversation",
    width: widthOf(testInfo),
  };
}

async function pressConversation(page: Page): Promise<void> {
  await page.getByRole("tab", { exact: true, name: "Conversation" }).click();
}

function holding(held: RegExp, ms: number) {
  return async (page: Page) => {
    await page.route(
      (url) => held.test(url.pathname),
      async (route) => {
        const { promise, resolve } = Promise.withResolvers<void>();
        setTimeout(resolve, ms);
        await promise;
        await route.continue();
      }
    );
  };
}

test("Row 1, 3, 4 and 7 for Conversation: its first load and its press, bytes, first screen, press, shift and late answers", async ({
  browser,
}, testInfo) => {
  test.setTimeout(3_600_000);
  const plan = planOf(browser, testInfo);
  report(await readFirstLoad(plan, testInfo.outputDir));
  report(
    await readFirstLoad(
      { ...plan, press: pressConversation, url: issueUrl("dashboard"), view: "conversation-press" },
      testInfo.outputDir
    )
  );
  report(
    await readFirstLoad(
      {
        ...plan,
        prepare: holding(/\.(woff2?|ttf|otf)$/, 3_000),
        view: "conversation-font-late",
      },
      testInfo.outputDir
    )
  );
  report(
    await readFirstLoad(
      {
        ...plan,
        press: pressConversation,
        pressDuringLoad: true,
        url: issueUrl("dashboard"),
        view: "conversation-press-loading",
      },
      testInfo.outputDir
    )
  );
  report(
    await readFirstLoad(
      {
        ...plan,
        prepare: holding(
          /\/api\/v1\/(issues\/[^/]+\/(results|coverage|decisions|references|events|messages)|reference-targets)/,
          3_000
        ),
        view: "conversation-late-answer",
      },
      testInfo.outputDir
    )
  );
});

interface OlderPageRecord {
  edgeAt?: number;
  statusAt?: number;
  drawnAt?: number;
  readStart?: number;
  answerEnd?: number;
  anchorBefore?: number;
  anchorAfter?: number;
  before?: number;
  after?: number;
}

declare global {
  interface Window {
    __olderPage?: OlderPageRecord;
  }
}

function ranked(values: readonly (number | null)[], rank: number): number | null {
  const sorted = [...values].sort(
    (a, b) => (a ?? Number.POSITIVE_INFINITY) - (b ?? Number.POSITIVE_INFINITY)
  );
  return sorted[rank - 1] ?? null;
}

test("Row 4 and 7 for Conversation's older page: scrolled to the oldest drawn thread, the page shows it took the act, starts the read and draws the answer within 200 ms each, and the thread in view keeps its place", async ({
  browser,
}, testInfo) => {
  test.setTimeout(1_800_000);
  const loads: OlderPageRecord[] = [];
  for (let load = 0; load < LOADS; load += 1) {
    const context = await contextOf(browser, testInfo)();
    try {
      const page = await context.newPage();
      const cdp = await context.newCDPSession(page);
      await cdp.send("Emulation.setCPUThrottlingRate", { rate: cpuRateOf(testInfo) });
      await page.goto(issueUrl("conversation"));
      await expect(
        page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li").first()
      ).toBeVisible({ timeout: 30_000 });
      await page.waitForLoadState("networkidle");
      const edge = page.getByRole("button", { name: "Load older conversations" });
      if ((await edge.count()) === 0) {
        console.log(
          "LAB older-page: this build draws no older-page control: Conversation read every thread on its load"
        );
        return;
      }
      await page.evaluate(() => {
        const record: OlderPageRecord = {};
        window.__olderPage = record;
        const list = document.querySelector('ol[aria-label="Conversation turns"]');
        const button = Array.from(document.querySelectorAll("button")).find(
          (candidate) => candidate.textContent?.trim() === "Load older conversations"
        );
        const edgeBox = button?.parentElement;
        if (list === null || edgeBox === undefined || edgeBox === null) return;
        let anchor: Element | null = null;
        new IntersectionObserver((entries, observer) => {
          const seen = entries.find((entry) => entry.isIntersecting);
          if (seen === undefined || record.edgeAt !== undefined) return;
          record.edgeAt = seen.time;
          record.before = list.childElementCount;
          anchor = list.lastElementChild;
          record.anchorBefore = anchor?.getBoundingClientRect().top;
          observer.disconnect();
        }).observe(edgeBox);
        new MutationObserver(() => {
          if (record.edgeAt === undefined || record.statusAt !== undefined) return;
          if (edgeBox.querySelector('[role="status"]') !== null) {
            requestAnimationFrame((frame) => {
              record.statusAt ??= frame;
            });
          }
        }).observe(edgeBox, { childList: true, subtree: true });
        const listObserver = new MutationObserver(() => {
          if (record.before === undefined || list.childElementCount <= record.before) return;
          listObserver.disconnect();
          requestAnimationFrame((frame) => {
            record.drawnAt = frame;
            record.after = list.childElementCount;
            record.anchorAfter = anchor?.getBoundingClientRect().top;
          });
        });
        listObserver.observe(list, { childList: true });
      });
      const installedAt = await page.evaluate(() => performance.now());
      await edge.evaluate((button) => button.parentElement?.scrollIntoView({ block: "end" }));
      try {
        await page.waitForFunction(() => window.__olderPage?.drawnAt !== undefined, undefined, {
          polling: 100,
          timeout: 30_000,
        });
      } catch (error) {
        const stalled = await page.evaluate((installed) => {
          const list = document.querySelector('ol[aria-label="Conversation turns"]');
          const button = Array.from(document.querySelectorAll("button")).find(
            (candidate) => candidate.textContent?.trim() === "Load older conversations"
          );
          const box = button?.parentElement?.getBoundingClientRect();
          return {
            button: button === undefined ? "gone" : button.disabled ? "disabled" : "enabled",
            edge: box === undefined ? null : { bottom: box.bottom, top: box.top },
            installed,
            reads: performance
              .getEntriesByType("resource")
              .filter((entry) => entry.name.includes("before="))
              .map((entry) => ({
                end: Math.round((entry as PerformanceResourceTiming).responseEnd),
                kind: entry.name.includes("/asks?") ? "asks" : "comments",
                start: Math.round(entry.startTime),
              })),
            record: window.__olderPage,
            status:
              button?.parentElement?.querySelector('[role="status"], [role="alert"]')
                ?.textContent ?? null,
            turns: list?.childElementCount ?? null,
            viewport: { height: window.innerHeight, scrollY: window.scrollY },
          };
        }, installedAt);
        console.log(`LAB older-page stalled load ${load + 1}: ${JSON.stringify(stalled)}`);
        throw error;
      }
      const record = await page.evaluate(() => {
        const result = { ...(window.__olderPage ?? {}) };
        const edgeAt = result.edgeAt ?? 0;
        const read = performance
          .getEntriesByType("resource")
          .filter((entry) => entry.name.includes("before=") && entry.startTime >= edgeAt - 1)
          .map((entry) => entry as PerformanceResourceTiming)
          .sort((a, b) => a.startTime - b.startTime)[0];
        result.readStart = read?.startTime;
        result.answerEnd = read?.responseEnd;
        return result;
      });
      loads.push(record);
      console.log(`LAB older-page load ${load + 1}: ${JSON.stringify(record)}`);
    } finally {
      await context.close();
    }
  }
  const of = (figure: (record: OlderPageRecord) => number | null) => ranked(loads.map(figure), 4);
  const control = of((record) =>
    record.statusAt === undefined || record.edgeAt === undefined
      ? null
      : record.statusAt - record.edgeAt
  );
  const readStarts = of((record) =>
    record.readStart === undefined || record.edgeAt === undefined
      ? null
      : record.readStart - record.edgeAt
  );
  const drawn = of((record) =>
    record.drawnAt === undefined || record.answerEnd === undefined
      ? null
      : record.drawnAt - record.answerEnd
  );
  const moved = of((record) =>
    record.anchorAfter === undefined || record.anchorBefore === undefined
      ? null
      : Math.abs(record.anchorAfter - record.anchorBefore)
  );
  const shown = (value: number | null) => (value === null ? "none" : String(Math.round(value)));
  console.log(
    `page-reads view=conversation-older-page width=${widthOf(testInfo)} control_ms=${shown(control)} read_start_ms=${shown(readStarts)} drawn_after_answer_ms=${shown(drawn)} anchor_moved_px=${shown(moved)}`
  );
  expect
    .soft(control ?? Number.POSITIVE_INFINITY, "the control shows it took the act")
    .toBeLessThanOrEqual(PRESS_BOUND_MS);
  expect
    .soft(readStarts ?? Number.POSITIVE_INFINITY, "the read starts")
    .toBeLessThanOrEqual(PRESS_BOUND_MS);
  expect
    .soft(drawn ?? Number.POSITIVE_INFINITY, "the answer is drawn")
    .toBeLessThanOrEqual(PRESS_BOUND_MS);
  expect
    .soft(moved ?? Number.POSITIVE_INFINITY, "the thread in view keeps its place")
    .toBeLessThanOrEqual(1);
});

type CdpMessage = {
  id?: number;
  method?: string;
  params?: Record<string, unknown>;
  sessionId?: string;
  result?: unknown;
  error?: unknown;
};

class BareCdp {
  readonly #ws: WebSocket;
  #id = 0;
  readonly #pending = new Map<
    number,
    { resolve: (value: unknown) => void; reject: (error: Error) => void }
  >();
  readonly #listeners = new Set<(message: CdpMessage) => void>();

  static async open(url: string): Promise<BareCdp> {
    const ws = new WebSocket(url);
    const opened = Promise.withResolvers<void>();
    ws.onopen = () => opened.resolve();
    ws.onerror = () => opened.reject(new Error(`no DevTools socket at ${url}`));
    await opened.promise;
    return new BareCdp(ws);
  }

  constructor(ws: WebSocket) {
    this.#ws = ws;
    ws.onmessage = (event) => {
      const message = JSON.parse(String(event.data)) as CdpMessage;
      if (message.id !== undefined) {
        const waiting = this.#pending.get(message.id);
        this.#pending.delete(message.id);
        if (message.error !== undefined) waiting?.reject(new Error(JSON.stringify(message.error)));
        else waiting?.resolve(message.result);
        return;
      }
      for (const listener of this.#listeners) listener(message);
    };
  }

  send<T = Record<string, unknown>>(
    method: string,
    params: Record<string, unknown> = {},
    sessionId?: string
  ): Promise<T> {
    this.#id += 1;
    const id = this.#id;
    this.#ws.send(JSON.stringify({ id, method, params, sessionId }));
    const answer = Promise.withResolvers<T>();
    this.#pending.set(id, {
      reject: answer.reject,
      resolve: (value) => answer.resolve(value as T),
    });
    return answer.promise;
  }

  next(method: string, sessionId: string, timeoutMs: number): Promise<void> {
    const seen = Promise.withResolvers<void>();
    const listener = (message: CdpMessage) => {
      if (message.method !== method || message.sessionId !== sessionId) return;
      clearTimeout(timer);
      this.#listeners.delete(listener);
      seen.resolve();
    };
    const timer = setTimeout(() => {
      this.#listeners.delete(listener);
      seen.reject(new Error(`no ${method} within ${timeoutMs} ms`));
    }, timeoutMs);
    this.#listeners.add(listener);
    return seen.promise;
  }

  close(): void {
    this.#ws.close();
  }
}

function headlessShell(): string {
  const root = process.env.PLAYWRIGHT_BROWSERS_PATH ?? join(homedir(), ".cache", "ms-playwright");
  const dir = readdirSync(root).find((name) => name.startsWith("chromium_headless_shell-"));
  if (dir === undefined) throw new Error(`no chromium headless shell under ${root}`);
  return join(root, dir, "chrome-headless-shell-linux64", "chrome-headless-shell");
}

async function launchBare(): Promise<{ cdp: BareCdp; stop: () => void }> {
  const profile = mkdtempSync(join(tmpdir(), "bare-chrome-"));
  const child = spawn(
    headlessShell(),
    [
      "--remote-debugging-port=0",
      `--user-data-dir=${profile}`,
      "--no-first-run",
      "--no-default-browser-check",
      "--no-sandbox",
      "--disable-background-timer-throttling",
      "--disable-backgrounding-occluded-windows",
      "--disable-renderer-backgrounding",
      "about:blank",
    ],
    { stdio: ["ignore", "ignore", "pipe"] }
  );
  const listening = Promise.withResolvers<string>();
  let text = "";
  child.stderr?.on("data", (data: Buffer) => {
    text += data.toString();
    const found = text.match(/DevTools listening on (ws:\/\/\S+)/);
    if (found?.[1] !== undefined) listening.resolve(found[1]);
  });
  child.on("exit", (code) =>
    listening.reject(new Error(`the headless shell exited ${code}: ${text}`))
  );
  const url = await listening.promise;
  const cdp = await BareCdp.open(url);
  return {
    cdp,
    stop: () => {
      cdp.close();
      child.kill("SIGKILL");
    },
  };
}

interface BareLoad {
  url: string;
  phone: boolean;
  cpuRate: number;
  agents: number;
  duringLoad: boolean;
  cookies: Cookie[];
}

async function barePress(cdp: BareCdp, load: BareLoad): Promise<number | null> {
  const { browserContextId } = await cdp.send<{ browserContextId: string }>(
    "Target.createBrowserContext",
    { disposeOnDetach: true }
  );
  try {
    await cdp.send("Storage.setCookies", {
      browserContextId,
      cookies: load.cookies.map(
        ({ domain, expires, httpOnly, name, path, sameSite, secure, value }) => ({
          domain,
          ...(expires > 0 ? { expires } : {}),
          httpOnly,
          name,
          path,
          sameSite,
          secure,
          value,
        })
      ),
    });
    const { targetId } = await cdp.send<{ targetId: string }>("Target.createTarget", {
      browserContextId,
      url: "about:blank",
    });
    const { sessionId } = await cdp.send<{ sessionId: string }>("Target.attachToTarget", {
      flatten: true,
      targetId,
    });
    const page = <T = Record<string, unknown>>(
      method: string,
      params: Record<string, unknown> = {}
    ) => cdp.send<T>(method, params, sessionId);
    for (let agent = 0; agent < load.agents; agent += 1) {
      const extra = await cdp.send<{ sessionId: string }>("Target.attachToTarget", {
        flatten: true,
        targetId,
      });
      await cdp.send("Network.enable", {}, extra.sessionId);
    }
    await page("Page.enable");
    await page("Page.addScriptToEvaluateOnNewDocument", {
      source: `(${installObservers.toString()})()`,
    });
    if (load.phone) {
      await page("Emulation.setDeviceMetricsOverride", {
        deviceScaleFactor: 3,
        height: 844,
        mobile: true,
        width: 390,
      });
      await page("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
      await page("Emulation.setUserAgentOverride", { userAgent: devices["iPhone 13"].userAgent });
    } else {
      await page("Emulation.setDeviceMetricsOverride", {
        deviceScaleFactor: 1,
        height: 900,
        mobile: false,
        width: 1440,
      });
    }
    await page("Emulation.setCPUThrottlingRate", { rate: load.cpuRate });
    const loaded = cdp.next("Page.loadEventFired", sessionId, 60_000);
    await page("Page.navigate", { url: load.url });
    await loaded;
    if (!load.duringLoad) await new Promise((resolve) => setTimeout(resolve, 10_000));
    const evaluate = async <T>(expression: string): Promise<T> =>
      (
        await page<{ result: { value: T } }>("Runtime.evaluate", {
          expression,
          returnByValue: true,
        })
      ).result.value;
    let box: { x: number; y: number } | null = null;
    for (let waited = 0; box === null && waited < 15_000; waited += 20) {
      box = await evaluate<{ x: number; y: number } | null>(`(() => {
        const tab = Array.from(document.querySelectorAll('[role="tab"]')).find((element) => (element.getAttribute("aria-label") ?? element.textContent ?? "").trim() === "Conversation");
        if (tab === undefined) return null;
        const rect = tab.getBoundingClientRect();
        if (rect.width === 0 || rect.height === 0) return null;
        return { x: rect.x + rect.width / 2, y: rect.y + rect.height / 2 };
      })()`);
      if (box === null) await new Promise((resolve) => setTimeout(resolve, 20));
    }
    if (box === null) return null;
    await page("Input.dispatchMouseEvent", { type: "mouseMoved", x: box.x, y: box.y });
    await page("Input.dispatchMouseEvent", {
      button: "left",
      clickCount: 1,
      type: "mousePressed",
      x: box.x,
      y: box.y,
    });
    await page("Input.dispatchMouseEvent", {
      button: "left",
      clickCount: 1,
      type: "mouseReleased",
      x: box.x,
      y: box.y,
    });
    await new Promise((resolve) => setTimeout(resolve, 3_000));
    return await evaluate<number | null>(`(() => {
      const side = window.__pageReads;
      if (side === undefined || side.lastPress === undefined) return null;
      const durations = side.events.filter((event) => event.at >= side.lastPress - 1).map((event) => event.duration);
      return durations.length === 0 ? null : Math.max(...durations);
    })()`);
  } finally {
    await cdp.send("Target.disposeBrowserContext", { browserContextId }).catch(() => {});
  }
}

test("the Conversation press with no DevTools network agent, against 1 and 3 agents (the lab attaches 3 during its press)", async ({
  browser,
}, testInfo) => {
  test.setTimeout(3_600_000);
  const phone = widthOf(testInfo) < 800;
  const context = await browser.newContext(testInfo.project.use);
  await signIn(context, SEED_READER);
  await context.request.get(issueUrl("dashboard"));
  const cookies = await context.cookies();
  await context.close();
  const bare = await launchBare();
  try {
    for (const duringLoad of [true, false]) {
      for (const agents of [0, 1, 3]) {
        const readings: (number | null)[] = [];
        for (let load = 0; load < LOADS; load += 1) {
          readings.push(
            await barePress(bare.cdp, {
              agents,
              cookies,
              cpuRate: cpuRateOf(testInfo),
              duringLoad,
              phone,
              url: issueUrl("dashboard"),
            })
          );
        }
        const shown = readings
          .map((value) => (value === null ? "none" : String(Math.round(value))))
          .join(",");
        const fourth = ranked(readings, 4);
        console.log(
          `page-reads bare view=${duringLoad ? "conversation-press-loading" : "conversation-press"} width=${widthOf(testInfo)} network_agents=${agents} inp_ms=${fourth === null ? "none" : Math.round(fourth)} loads=${shown}`
        );
      }
    }
  } finally {
    bare.stop();
  }
  for (const duringLoad of [true, false]) {
    const readings: (number | null)[] = [];
    for (let load = 0; load < LOADS; load += 1) {
      const own = await browser.newContext(testInfo.project.use);
      try {
        await signIn(own, SEED_READER);
        await own.addInitScript(installObservers);
        const page = await own.newPage();
        const throttle = await own.newCDPSession(page);
        await throttle.send("Emulation.setCPUThrottlingRate", { rate: cpuRateOf(testInfo) });
        await page.goto(issueUrl("dashboard"));
        if (!duringLoad) await page.waitForTimeout(10_000);
        await pressConversation(page);
        await page.waitForTimeout(3_000);
        readings.push(
          await page.evaluate(() => {
            const side = window.__pageReads;
            if (side === undefined || side.lastPress === undefined) return null;
            const last = side.lastPress;
            const durations = side.events
              .filter((event) => event.at >= last - 1)
              .map((event) => event.duration);
            return durations.length === 0 ? null : Math.max(...durations);
          })
        );
      } finally {
        await own.close();
      }
    }
    const shown = readings
      .map((value) => (value === null ? "none" : String(Math.round(value))))
      .join(",");
    const fourth = ranked(readings, 4);
    console.log(
      `page-reads playwright-only view=${duringLoad ? "conversation-press-loading" : "conversation-press"} width=${widthOf(testInfo)} inp_ms=${fourth === null ? "none" : Math.round(fourth)} loads=${shown}`
    );
  }
});
