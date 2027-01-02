/** @stack real two people edit one document, each page pinned to a different Dispatch process on
 *  one Postgres, and each sees the other's text and cursor over its own live document socket within
 *  a second */
import { baseUrl, createIssue, createProject } from "./api";
import { documentFrame } from "./document-frames";
import {
  connectedDot,
  countDocumentSockets,
  cursorLabel,
  documentEditor,
  placeCaret,
  typeAtEnd,
} from "./editor";
import { type DispatchProcess, processPinCookie } from "./harness-processes";
import type { ProxiedSocket } from "./round-robin-proxy";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";
import { signIn } from "./users";

const liveWithin = 1000;

const samplingInterval = 100;

const spec = "Use SQLite for the cache.\n\nEnd of spec.\n";

test.beforeEach(async () => {
  const reset = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(reset.status, "POST /_proxy/reset").toBe(204);
});

async function pinnedUser(
  browser: Browser,
  login: string,
  process: DispatchProcess
): Promise<BrowserContext> {
  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: process }]);
  await signIn(context, login);
  return context;
}

async function documentSockets(): Promise<ProxiedSocket[]> {
  const response = await fetch(new URL("/_proxy/sockets", baseUrl));
  expect(response.status, "GET /_proxy/sockets").toBe(200);
  const sockets = (await response.json()) as ProxiedSocket[];
  return sockets.filter(({ path }) => path.startsWith("/ws/doc/"));
}

interface ConnectionReading {
  readonly at: number;
  readonly label: string;
}

interface ConnectionReadings {
  readonly samples: number;
  readonly outages: ConnectionReading[];
}

interface ConnectionWatch {
  samples: number;
  outages: ConnectionReading[];
  stop(): void;
}

async function watchConnection(page: Page): Promise<{ stop(): Promise<ConnectionReadings> }> {
  const watch = await page.evaluateHandle((interval): ConnectionWatch => {
    const states = [
      "connected",
      "offline",
      "Connecting to the document…",
      "The document could not load",
    ];
    const started = performance.now();
    const label = () => {
      for (const element of document.querySelectorAll<HTMLElement>('[role="status"][title]')) {
        if (states.includes(element.title.split(" · ")[0] ?? "")) return element.title;
      }
      return "absent";
    };
    const watching: ConnectionWatch = {
      outages: [],
      samples: 0,
      stop: () => {
        window.clearInterval(timer);
        observer.disconnect();
      },
    };
    const read = (sampled: boolean) => {
      if (sampled) watching.samples += 1;
      const current = label();
      if (current.split(" · ")[0] !== "connected") {
        watching.outages.push({ at: Math.round(performance.now() - started), label: current });
      }
    };
    const timer = window.setInterval(() => read(true), interval);
    const observer = new MutationObserver(() => read(false));
    observer.observe(document.body, {
      attributeFilter: ["title"],
      attributes: true,
      childList: true,
      subtree: true,
    });
    read(true);
    return watching;
  }, samplingInterval);
  return {
    stop: () =>
      watch.evaluate((watching) => {
        watching.stop();
        return { outages: watching.outages, samples: watching.samples };
      }),
  };
}

async function traceSecondEdit(page: Page) {
  const incoming: { at: number; payload: Buffer }[] = [];
  const outgoing: { at: number; payload: Buffer }[] = [];
  page.on("websocket", (socket) => {
    if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
    socket.on("framereceived", ({ payload }) => {
      if (Buffer.isBuffer(payload)) incoming.push({ at: Date.now(), payload });
    });
    socket.on("framesent", ({ payload }) => {
      if (Buffer.isBuffer(payload)) outgoing.push({ at: Date.now(), payload });
    });
  });
  await page.addInitScript(() => {
    const readings: { at: number; text: string | null; data?: string | null }[] = [];
    Object.defineProperty(window, "__coeditDiagnostic", { value: readings });
    const editor = () => document.querySelector('[role="textbox"][aria-label="Document editor"]');
    document.addEventListener("input", (event) => {
      if (event.target instanceof Node && editor()?.contains(event.target)) {
        readings.push({ at: Date.now(), data: (event as InputEvent).data, text: editor()?.textContent ?? null });
      }
    });
    let text: string | null = null;
    new MutationObserver(() => {
      const current = editor()?.textContent ?? null;
      if (current !== text) {
        text = current;
        readings.push({ at: Date.now(), text });
      }
    }).observe(document, { characterData: true, childList: true, subtree: true });
  });
  return async (from: number) => {
    const clocks = (messages: typeof incoming, direction: "page" | "server") =>
      messages.flatMap(({ at, payload }, index) => {
        if (at < from) return [];
        const { clocks, deletes, status, sync } = documentFrame(payload, direction, index, 0);
        return sync || status !== undefined ? [{ at, clocks, deletes, status, sync }] : [];
      });
    return {
      dom: await page.evaluate((after) =>
        Reflect.get(window, "__coeditDiagnostic").filter(({ at }: { at: number }) => at >= after),
      from),
      incoming: clocks(incoming, "server"),
      outgoing: clocks(outgoing, "page"),
    };
  };
}

test("two people on two processes see each other's typing and cursor within a second, on one socket each that stays connected", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "Cache decision" });
  const alice = await pinnedUser(browser, "alice", "a");
  const bob = await pinnedUser(browser, "bob", "b");

  try {
    const alicePage = await alice.newPage();
    const aliceSockets = countDocumentSockets(alicePage);
    const aliceTrace = await traceSecondEdit(alicePage);
    await alicePage.goto(`/issues/${issue.key}/spec`);
    const aliceEditor = documentEditor(alicePage);
    await expect(aliceEditor).toContainText("Use SQLite");
    await expect(connectedDot(alicePage)).toHaveText("connected");
    const aliceConnection = await watchConnection(alicePage);

    const bobPage = await bob.newPage();
    const bobSockets = countDocumentSockets(bobPage);
    const bobTrace = await traceSecondEdit(bobPage);
    await bobPage.goto(`/issues/${issue.key}/spec`);
    const bobEditor = documentEditor(bobPage);
    await expect(bobEditor).toContainText("Use SQLite");
    await expect(connectedDot(bobPage)).toHaveText("connected");
    const bobConnection = await watchConnection(bobPage);

    await expect.poll(async () => (await documentSockets()).length).toBeGreaterThanOrEqual(2);
    const opened = await documentSockets();
    const onePerPage = [
      { open: true, upstream: "a" },
      { open: true, upstream: "b" },
    ];
    expect
      .soft(
        opened.map(({ open, upstream }) => ({ open, upstream })),
        "once both pages are connected: one open document socket on A (alice's page) and one on " +
          "B (bob's page)"
      )
      .toEqual(onePerPage);
    expect.soft(aliceSockets(), "document sockets alice's page opened").toBe(1);
    expect.soft(bobSockets(), "document sockets bob's page opened").toBe(1);

    await typeAtEnd(alicePage, "Alice types on A.");
    await expect
      .soft(bobEditor, "bob's page on B shows alice's typing within 1 s of her last keystroke")
      .toContainText("Alice types on A.", { timeout: liveWithin });
    await expect
      .soft(cursorLabel(bobPage, "alice"), "bob's page on B shows alice's cursor within 1 s")
      .toBeVisible({ timeout: liveWithin });

    await placeCaret(bobPage, "after", "Use SQLite");
    await bobPage.keyboard.type(" and Postgres");
    await expect
      .soft(aliceEditor, "alice's page on A shows bob's typing within 1 s of his last keystroke")
      .toContainText("Use SQLite and Postgres", { timeout: liveWithin });
    await expect
      .soft(cursorLabel(alicePage, "bob"), "alice's page on A shows bob's cursor within 1 s")
      .toBeVisible({ timeout: liveWithin });

    const secondEditStarted = Date.now();
    await alicePage.keyboard.type(" Then Bob answers.");
    const secondEditTyped = Date.now();
    await expect
      .soft(bobEditor, "bob's page on B shows alice's second edit within 1 s")
      .toContainText("Alice types on A. Then Bob answers.", { timeout: liveWithin });
    const secondEditChecked = Date.now();
    await bobPage.keyboard.type(" everywhere");
    await expect
      .soft(aliceEditor, "alice's page on A shows bob's second edit within 1 s")
      .toContainText("Use SQLite and Postgres everywhere", { timeout: liveWithin });
    await expect
      .soft(cursorLabel(bobPage, "alice"), "bob's page on B still shows alice's cursor")
      .toBeVisible({ timeout: liveWithin });
    await expect
      .soft(cursorLabel(alicePage, "bob"), "alice's page on A still shows bob's cursor")
      .toBeVisible({ timeout: liveWithin });

    for (const [who, connection] of [
      ["alice's page on A", aliceConnection],
      ["bob's page on B", bobConnection],
    ] as const) {
      const { outages, samples } = await connection.stop();
      expect.soft(samples, `${who}: connection dot samples`).toBeGreaterThan(1);
      expect
        .soft(
          outages,
          `${who}: the connection dot, read every ${samplingInterval} ms and on every change from ` +
            'its first connect, always reads "connected" (never offline, connecting or absent)'
        )
        .toEqual([]);
    }

    const closing = await documentSockets();
    expect
      .soft(
        closing.map(({ open, upstream }) => ({ open, upstream })),
        "at the end: one open document socket on A (alice's page) and one on B (bob's page)"
      )
      .toEqual(onePerPage);
    expect
      .soft(closing, "the document sockets at the end are the ones open at the start")
      .toEqual(opened);
    expect.soft(aliceSockets(), "document sockets alice's page opened, start to end").toBe(1);
    expect.soft(bobSockets(), "document sockets bob's page opened, start to end").toBe(1);
    console.error("coedit second edit", JSON.stringify({
      started: secondEditStarted,
      typed: secondEditTyped,
      checked: secondEditChecked,
      alice: await aliceTrace(secondEditStarted),
      bob: await bobTrace(secondEditStarted),
    }));
  } finally {
    await bob.close();
    await alice.close();
  }
});
