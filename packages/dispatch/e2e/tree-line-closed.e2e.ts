/** @stack real On a phone, another person closes an issue while two lines of its conversation are
 *  not saved. Both lines keep their words on the page. The closed issue takes the post, which is
 *  saved once. It refuses the question, which waits under a quiet note and is sent once after the
 *  issue is reopened, also with the issue open in two tabs and a server that answers late: the
 *  second tab sends nothing while the first has no answer. */

import { spawn } from "node:child_process";

import { createIssue, createProject, listComments, listIssueAsks, patchIssue } from "./api";
import { type BrowserContext, expect, type Page, test } from "./test";

const POST = "The log keeps each write in the place it was written.";
const QUESTION = "Which photo comes first?";
const LATE_MS = 1_500;
const WAITS = "Not saved: this issue is closed. It is sent when the issue is reopened.";

test.use({
  conversation: "rule",
  hasTouch: true,
  isMobile: true,
  viewport: { height: 844, width: 390 },
});

async function holdWrites(page: Page): Promise<() => void> {
  let isHeld = true;
  await page.route(/\/api\/v2\/issues\/[^/]+\/(comments|asks)$/, (route) =>
    isHeld && route.request().method() === "POST" ? route.abort() : route.fallback()
  );
  return () => {
    isHeld = false;
  };
}

interface Asked {
  readonly at: number;
  readonly key: string;
  readonly tab: "first" | "other";
}

async function answerLate(context: BrowserContext, first: Page): Promise<readonly Asked[]> {
  const asked: Asked[] = [];
  await context.route(/\/api\/v2\/issues\/[^/]+\/asks$/, async (route) => {
    if (route.request().method() === "POST") {
      const key = route.request().headers()["idempotency-key"] ?? "";
      const tab = route.request().frame().page() === first ? "first" : "other";
      asked.push({ at: Date.now(), key, tab });
      await new Promise((resolve) => setTimeout(resolve, LATE_MS));
    }
    await route.fallback();
  });
  return asked;
}

function logDoors(): void {
  const log: unknown[] = [];
  Object.assign(globalThis, {
    __ltlog: log,
    __lt: (name: string, data: unknown) => log.push([Date.now(), name, JSON.parse(JSON.stringify(data ?? null))]),
  });
  const said = (event: FocusEvent) => {
    const at = event.target instanceof Element ? event.target : null;
    const to = event.relatedTarget instanceof Element ? event.relatedTarget.outerHTML.slice(0, 80) : null;
    log.push([Date.now(), event.type, `${at?.tagName} ${at?.getAttribute("aria-label")}`, to]);
  };
  addEventListener("focusin", said, true);
  addEventListener("focusout", said, true);
  addEventListener("blur", (event) => event.target === window && log.push([Date.now(), "window blur"]));
  addEventListener("focus", (event) => event.target === window && log.push([Date.now(), "window focus"]));
  document.addEventListener("visibilitychange", () => log.push([Date.now(), document.visibilityState]));
  const { locks } = navigator;
  const ask = locks.request.bind(locks) as (...args: unknown[]) => Promise<unknown>;
  Object.assign(locks, {
    request: (...args: unknown[]) => {
      const name = String(args[0]);
      if (!name.startsWith("dispatch.tree-lines")) return ask(...args);
      const run = args.at(-1) as (lock: unknown) => unknown;
      log.push([Date.now(), "lock asked"]);
      const held = async (lock: unknown) => {
        const inStorage = () => JSON.stringify(Object.entries(localStorage).filter(([, v]) => v.includes("Which photo")));
        log.push([Date.now(), "lock granted", inStorage()]);
        try {
          return await run(lock);
        } finally {
          log.push([Date.now(), "lock left", inStorage()]);
        }
      };
      return ask(...args.slice(0, -1), held);
    },
  });
}

async function slow(page: Page, rate: number): Promise<void> {
  const session = await page.context().newCDPSession(page);
  await session.send("Emulation.setCPUThrottlingRate", { rate });
}

const isShownClosed = (page: Page) =>
  expect(page.getByRole("button", { name: "Status Done" })).toBeVisible();

const MODES = [
  { burn: 0, first: 1, other: 1 },
  { burn: 0, first: 8, other: 1 },
  { burn: 0, first: 1, other: 8 },
  { burn: 0, first: 4, other: 4 },
  { burn: 4, first: 1, other: 1 },
  { burn: 4, first: 6, other: 1 },
  { burn: 4, first: 1, other: 6 },
  { burn: 8, first: 1, other: 1 },
];

// SLOW(>=2s): one issue that is closed and reopened, in two tabs, and three page loads.
for (let round = 0; round < 48; round += 1) {
test(`line-closed round ${round}`, async ({
  context,
  page,
}) => {
  const mode = MODES[round % MODES.length] ?? { burn: 0, first: 1, other: 1 };
  await context.addInitScript(logDoors);
  const release = await holdWrites(page);
  await createProject({ key: "SHUT", name: "Issues that close" });
  const { key } = await createIssue({ project: "SHUT", title: "Close while two lines are open" });
  const stored = async () => ({
    posts: (await listComments(key)).map(({ body }) => body),
    questions: (await listIssueAsks(key)).map(({ question }) => question),
  });
  const line = page.locator("[data-tree-line]");
  const field = page.getByRole("textbox", { name: "Row words" });
  await page.goto(`/issues/${key}/conversation`);
  await page.getByRole("button", { name: "Write a new line" }).tap();
  await expect(field).toBeFocused();
  await page.keyboard.type(POST);
  await page.keyboard.press("Enter");
  await expect(line).toHaveCount(2);
  await page.keyboard.type(`#question ${QUESTION}`);
  await expect(field).toHaveValue(QUESTION);

  await patchIssue(key, { status: "done" }, { login: "bob" });
  await isShownClosed(page);
  await expect(line.filter({ hasText: POST })).toBeVisible();
  await expect(field).toHaveValue(QUESTION);
  expect(await stored()).toEqual({ posts: [], questions: [] });

  release();
  await page.reload();
  const other = await context.newPage();
  await other.goto(`/issues/${key}/conversation`);
  for (const tab of [page, other]) {
    await isShownClosed(tab);
    await expect(tab.getByRole("tree").getByText(POST)).toBeVisible();
    await expect(tab.locator("[data-tree-line]")).toContainText([QUESTION]);
    await expect(tab.locator("[data-tree-line]")).toContainText([WAITS]);
  }
  await expect.poll(stored, "the closed issue takes the post").toEqual({
    posts: [POST],
    questions: [],
  });

  const asked = await answerLate(context, page);
  await slow(page, mode.first);
  await slow(other, mode.other);
  const burners = Array.from({ length: mode.burn }, () =>
    spawn(process.execPath, ["-e", "for(;;){}"], { stdio: "ignore" })
  );
  try {
  const opened = Date.now();
  await patchIssue(key, { status: "todo" }, { login: "bob" });
  await expect
    .poll(stored, "the question is sent")
    .toEqual({ posts: [POST], questions: [QUESTION] });
  const seen = Date.now();
  const atCheck = asked.length;
  await page.waitForTimeout(4_000);
  const at = (each: Asked) => `${each.tab}+${each.at - opened}`;
  console.log(`LT round ${round} ${JSON.stringify(mode)} stored seen +${seen - opened} at the check ${atCheck} in all ${asked.length}: ${asked.map(at).join(" ")}`);
  if (asked.length > 1 || round < 2) {
    for (const [name, tab] of [["first", page], ["other", other]] as const) {
      const log = await tab.evaluate(() => (globalThis as unknown as { __ltlog: unknown[][] }).__ltlog);
      for (const [when, ...rest] of log) {
        if (Number(when) < opened - 3_000) continue;
        console.log(`LT ${round} ${name} +${Number(when) - opened} ${JSON.stringify(rest).slice(0, 900)}`);
      }
    }
  }
  expect(asked.length, "LT one request").toBe(round === 0 ? -1 : 1);
  } finally {
    for (const each of burners) each.kill("SIGKILL");
  }
});
}
