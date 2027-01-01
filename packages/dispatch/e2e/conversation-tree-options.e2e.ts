/** @stack real the options of the author's open question in the conversation tree, written in
 *  place with a keyboard at 1440 px and with touch at 390 px: a press makes an option a field of
 *  the same size, drawn within 200 ms while the row below stands still; Enter, Backspace and Tab
 *  add, take out and turn lines into options; the list is saved in one reword, a refusal shows
 *  under the option and keeps the words; the server holds the list after a reload and a second
 *  reader reads it */

import type { Browser, BrowserContextOptions } from "@playwright/test";
import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { outage } from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { type StillFrame, stillFaults, takeFrames, watchRow } from "./tree-still";
import { signIn } from "./users";

const PROJECT = "OPTIONS";
const QUESTION = "How wide should the map be on a phone?";
const NARROW = "A narrow column";
const QUARTER = "A quarter of the screen";
const WHOLE = "The whole width";
const BELOW = "A post after the question.";
const WIDE = { height: 900, width: 1440 };
const TOUCH: BrowserContextOptions = {
  hasTouch: true,
  isMobile: true,
  viewport: { height: 844, width: 390 },
};

interface Asked {
  readonly key: string;
  readonly ask: string;
  readonly below: string;
}

interface StoredAsk {
  readonly id: string;
  readonly options: readonly { readonly label: string }[];
}

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly state: string;
  readonly text?: string;
}

declare global {
  interface Window {
    actAt?: number;
  }
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function send(path: string, body: object): Promise<Response> {
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(body),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
}

async function askWithOptions(page: Page, title: string): Promise<Asked> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The options of a question written in place" });
    made = true;
  }
  const { key } = await createIssue({ project: PROJECT, title });
  const under = `dispatch://${key}`;
  const asked = await send(`/api/v2/issues/${key}/asks`, {
    options: [{ label: NARROW }, { label: QUARTER }],
    question: QUESTION,
    under,
  });
  expect(asked.status, `the question: ${await asked.clone().text()}`).toBe(201);
  const ask = ((await asked.json()) as { readonly id: string }).id;
  const posted = await send(`/api/v2/issues/${key}/comments`, { body: BELOW, under });
  expect(posted.ok, `the post: ${await posted.clone().text()}`).toBe(true);
  const below = ((await posted.json()) as { readonly id: string }).id;
  await page.goto(treePath(key));
  await expect(rowOf(page, `comment/${below}`)).toBeVisible();
  await expect(optionOf(page, ask, 1)).toBeVisible();
  return { ask, below, key };
}

const treePath = (key: string) => `/issues/${key}/conversation?conversation=tree`;

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function optionOf(page: Page, ask: string, at: number): Locator {
  return page.locator(`[data-tree-options="${ask}"] [data-tree-option="${at}"]`);
}

function fieldOf(page: Page, ask: string, at: number): Locator {
  return page.locator(`[data-tree-options="${ask}"] [data-tree-option-field="${at}"] textarea`);
}

async function storedOptions(key: string, ask: string): Promise<readonly string[]> {
  const response = await fetch(new URL(`/api/v1/issues/${key}/asks`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the asks of ${key}: ${await response.clone().text()}`).toBe(200);
  const asks = (await response.json()) as readonly StoredAsk[];
  return asks.find((each) => each.id === ask)?.options.map((option) => option.label) ?? [];
}

async function livePosts(key: string): Promise<readonly string[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const { nodes } = (await response.json()) as { readonly nodes: readonly ReadNode[] };
  return nodes
    .filter((node) => node.kind === "comment" && node.state === "live")
    .map((node) => node.text ?? "");
}

function drawnOptions(page: Page, ask: string): Promise<readonly string[]> {
  return page.evaluate((ask) => {
    const list = document.querySelector(`[data-tree-options="${ask}"]`);
    return [...(list?.querySelectorAll("li") ?? [])].flatMap((row) => {
      const field = row.querySelector<HTMLTextAreaElement>("[data-tree-option-field] textarea");
      if (field !== null) return [field.value.trim()];
      const mark = row.querySelector("[data-tree-option]");
      const label = mark?.querySelector("[data-ask-option-label] > span:last-child");
      return label === null || label === undefined ? [] : [label.textContent?.trim() ?? ""];
    });
  }, ask);
}

async function box(locator: Locator) {
  const found = await locator.boundingBox();
  if (found === null) throw new Error("the element is not drawn");
  return found;
}

async function markAct(page: Page): Promise<void> {
  await page.evaluate(() => {
    delete window.actAt;
    const heard = () => {
      window.actAt ??= performance.now();
    };
    window.addEventListener("pointerdown", heard, { capture: true });
    window.addEventListener("touchstart", heard, { capture: true });
  });
}

function drawnAfterAct(frames: readonly StillFrame[], actAt: number): number {
  const first = frames.find(({ place }) => place !== null);
  return first === undefined ? Number.NaN : first.at - actAt;
}

async function secondReader(
  browser: Browser,
  key: string,
  ask: string,
  options: BrowserContextOptions = { viewport: WIDE }
): Promise<readonly string[]> {
  const context = await browser.newContext(options);
  try {
    await signIn(context, "bob");
    const page = await context.newPage();
    await page.goto(new URL(treePath(key), baseUrl).href);
    const row = rowOf(page, `ask/${ask}`);
    await expect(row).toBeVisible();
    await expect(row.locator("[data-tree-option]"), "bob may not write in the list").toHaveCount(0);
    await expect(row).toContainText(QUESTION);
    return await row.evaluate((element) => [element.textContent ?? ""]);
  } finally {
    await context.close();
  }
}

/** Presses an option and reads the press: the field is drawn where the words were, as large, in
 *  the first paint within 200 ms, and the row below does not move. */
async function pressWithoutMoving(
  page: Page,
  { ask, below }: Asked,
  at: number,
  press: (option: Locator) => Promise<void>
): Promise<readonly string[]> {
  const option = optionOf(page, ask, at);
  const before = await box(option);
  const belowRow = rowOf(page, `comment/${below}`);
  const belowTop = (await box(belowRow)).y;
  await watchRow(page, `[data-tree-row="comment/${below}"]`, { name: "below" });
  await watchRow(page, `[data-tree-options="${ask}"] [data-tree-option-field="${at}"]`, {
    name: "field",
  });
  await page.waitForFunction(() => (window.stillFrames?.below?.length ?? 0) > 0);
  await markAct(page);
  await press(option);
  const field = fieldOf(page, ask, at);
  await expect(field).toBeFocused();
  await page.waitForTimeout(500);
  const after = await box(
    page.locator(`[data-tree-options="${ask}"] [data-tree-option-field="${at}"]`)
  );
  const faults: string[] = [];
  for (const side of ["x", "y", "height"] as const) {
    if (Math.abs(after[side] - before[side]) >= 1) {
      faults.push(`the field's ${side} is ${after[side]}, the words' was ${before[side]}`);
    }
  }
  const actAt = await page.evaluate(() => window.actAt ?? Number.NaN);
  const drawn = drawnAfterAct(await takeFrames(page, "field"), actAt);
  if (!(drawn <= 200))
    faults.push(`the field was first drawn ${Math.round(drawn)} ms after the press`);
  faults.push(...stillFaults(await takeFrames(page, "below"), belowTop).map((f) => `below: ${f}`));
  return faults;
}

test.describe("with a keyboard", () => {
  test.use({ viewport: WIDE });

  // SLOW(>=2s): a reword through the server, a reload and a second browser.
  test("options-press: a press on an option of the author's open question makes it a field of the same size in the first paint while the row below stands still; Escape saves the list in one reword; the server holds it after a reload and a second reader reads it", async ({
    browser,
    page,
  }) => {
    const asked = await askWithOptions(page, "Write an option in place");
    const { ask, key } = asked;
    let rewords = 0;
    page.on("request", (request) => {
      if (
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v2/asks/${ask}`
      ) {
        rewords += 1;
      }
    });
    const question = rowOf(page, `ask/${ask}`);
    await question.click({ position: { x: 4, y: 6 } });
    await expect(question).toHaveAttribute("aria-selected", "true");
    const faults = await pressWithoutMoving(page, asked, 0, (option) => option.click());
    expect(faults, "the press opens the field in place and moves nothing").toEqual([]);
    await expect(fieldOf(page, ask, 0)).toHaveValue(NARROW);
    await page.keyboard.press("End");
    await page.keyboard.type(" on a phone");
    await page.keyboard.press("Escape");
    await expect(rowOf(page, `ask/${ask}`)).toBeFocused();
    await expect
      .poll(() => storedOptions(key, ask), { timeout: 20_000 })
      .toEqual([`${NARROW} on a phone`, QUARTER]);
    expect(rewords, "the list went out in one reword").toBe(1);
    await page.reload();
    await expect.poll(() => drawnOptions(page, ask)).toEqual([`${NARROW} on a phone`, QUARTER]);
    const read = await secondReader(browser, key, ask);
    expect(read.join(" ")).toContain(`${NARROW} on a phone`);
  });

  // SLOW(>=2s): three rewords, a post made and deleted through the server.
  test("options-keys: Enter opens a new option, Backspace at the start of an option makes its words a post right after the question, and u puts them back; the server holds each list", async ({
    page,
  }) => {
    const { ask, key } = await askWithOptions(page, "The keys of an option");
    await optionOf(page, ask, 1).click();
    await expect(fieldOf(page, ask, 1)).toBeFocused();
    await page.keyboard.press("End");
    await page.keyboard.press("Enter");
    await expect(fieldOf(page, ask, 2)).toBeFocused();
    await page.keyboard.type(WHOLE);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => storedOptions(key, ask), { timeout: 20_000 })
      .toEqual([NARROW, QUARTER, WHOLE]);

    await optionOf(page, ask, 1).click();
    await expect(fieldOf(page, ask, 1)).toBeFocused();
    await page.keyboard.press("Home");
    await page.keyboard.press("Backspace");
    const line = page.locator(`[role="treeitem"]:focus-within textarea`);
    await expect(line).toBeFocused();
    await expect(line).toHaveValue(QUARTER);
    expect(await line.evaluate((field: HTMLTextAreaElement) => field.selectionStart)).toBe(0);
    await expect.poll(() => drawnOptions(page, ask)).toEqual([NARROW, WHOLE]);
    await page.keyboard.press("Escape");
    await expect.poll(() => storedOptions(key, ask), { timeout: 20_000 }).toEqual([NARROW, WHOLE]);
    await expect.poll(() => livePosts(key), { timeout: 20_000 }).toEqual([QUARTER, BELOW]);

    await page.keyboard.press("u");
    await expect
      .poll(() => storedOptions(key, ask), { timeout: 20_000 })
      .toEqual([NARROW, QUARTER, WHOLE]);
    await expect.poll(() => livePosts(key), { timeout: 20_000 }).toEqual([BELOW]);
  });

  // SLOW(>=2s): a reword through the server.
  test("options-tab: Tab on a new line right after the author's open question makes it the last option; no post is made", async ({
    page,
  }) => {
    const { ask, key } = await askWithOptions(page, "Tab makes an option");
    const question = rowOf(page, `ask/${ask}`);
    await question.locator("[data-tree-words]").click();
    await expect(question).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("e");
    await expect(question.locator("textarea").first()).toBeFocused();
    await page.keyboard.press("End");
    await page.keyboard.press("Enter");
    await page.keyboard.type(WHOLE);
    await page.keyboard.press("Tab");
    await expect(fieldOf(page, ask, 2)).toBeFocused();
    await page.keyboard.press("Escape");
    await expect
      .poll(() => storedOptions(key, ask), { timeout: 20_000 })
      .toEqual([NARROW, QUARTER, WHOLE]);
    expect(await livePosts(key)).toEqual([BELOW]);
  });

  // SLOW(>=2s): a refused reword, then one the server stores.
  test("options-refused: a refused reword shows why under the option and keeps the words; written again, the list is saved", async ({
    page,
  }) => {
    const { ask, key } = await askWithOptions(page, "A refused list");
    await page.route(`**/api/v2/asks/${ask}`, (route) =>
      route.request().method() === "PATCH"
        ? route.fulfill({
            body: JSON.stringify({ code: "ASK_NOT_OPEN", error: "The question is not open." }),
            contentType: "application/json",
            status: 409,
          })
        : route.fallback()
    );
    await optionOf(page, ask, 0).click();
    await page.keyboard.press("End");
    await page.keyboard.type(" on a phone");
    await page.keyboard.press("Escape");
    await expect(
      page.locator(`[data-tree-options="${ask}"] [data-tree-option-note]`)
    ).toBeVisible();
    await expect.poll(() => drawnOptions(page, ask)).toEqual([`${NARROW} on a phone`, QUARTER]);
    expect(await storedOptions(key, ask)).toEqual([NARROW, QUARTER]);
    await page.unroute(`**/api/v2/asks/${ask}`);
    await optionOf(page, ask, 0).click();
    await page.keyboard.press("End");
    await page.keyboard.type("!");
    await page.keyboard.press("Escape");
    await expect
      .poll(() => storedOptions(key, ask), { timeout: 20_000 })
      .toEqual([`${NARROW} on a phone!`, QUARTER]);
    await expect(page.locator(`[data-tree-options="${ask}"] [data-tree-option-note]`)).toHaveCount(
      0
    );
  });
});

test.describe("with a keyboard, offline", () => {
  test.use({ viewport: WIDE });

  // SLOW(>=2s): a reword held back by a lost network, then stored, and a reload.
  test("options-offline: while the network is gone the words stay in the list; once it is back the list is saved, and a reload draws it", async ({
    page,
  }) => {
    const { ask, key } = await askWithOptions(page, "An offline list");
    const down = await outage(page, `**/api/v2/asks/${ask}`, "PATCH");
    await optionOf(page, ask, 0).click();
    await page.keyboard.press("End");
    await page.keyboard.type(" on a phone");
    await page.keyboard.press("Escape");
    await page.waitForTimeout(3000);
    expect(await drawnOptions(page, ask)).toEqual([`${NARROW} on a phone`, QUARTER]);
    expect(await storedOptions(key, ask), "nothing reached the server").toEqual([NARROW, QUARTER]);
    down.end();
    await expect
      .poll(() => storedOptions(key, ask), { timeout: 60_000 })
      .toEqual([`${NARROW} on a phone`, QUARTER]);
    await page.reload();
    await expect.poll(() => drawnOptions(page, ask)).toEqual([`${NARROW} on a phone`, QUARTER]);
  });
});

test.describe("with touch", () => {
  test.use(TOUCH);

  // SLOW(>=2s): a reword through the server, a reload and a second browser.
  test("options-touch: a tap makes an option a field of the same size at 16 px, so the page does not zoom, while the row below stands still; a tap elsewhere saves the list; the server holds it after a reload and a second reader reads it", async ({
    browser,
    page,
  }) => {
    const asked = await askWithOptions(page, "Write an option with touch");
    const { ask, below, key } = asked;
    const faults = await pressWithoutMoving(page, asked, 0, (option) => option.tap());
    expect(faults, "the tap opens the field in place and moves nothing").toEqual([]);
    const field = fieldOf(page, ask, 0);
    expect(
      await field.evaluate((element) => Number.parseFloat(getComputedStyle(element).fontSize))
    ).toBeGreaterThanOrEqual(16);
    await page.keyboard.press("End");
    await page.keyboard.type(" on a phone");
    expect(await page.evaluate(() => window.visualViewport?.scale ?? 1)).toBe(1);
    await expect(rowOf(page, `ask/${ask}`)).toHaveAttribute("aria-selected", "true");
    await optionOf(page, ask, 1).tap();
    await expect(
      fieldOf(page, ask, 1),
      "a tap on an option of the selected question"
    ).toBeFocused();
    await rowOf(page, `comment/${below}`).locator("[data-tree-words]").tap();
    await expect
      .poll(() => storedOptions(key, ask), { timeout: 20_000 })
      .toEqual([`${NARROW} on a phone`, QUARTER]);
    await page.reload();
    await expect.poll(() => drawnOptions(page, ask)).toEqual([`${NARROW} on a phone`, QUARTER]);
    const read = await secondReader(browser, key, ask, TOUCH);
    expect(read.join(" ")).toContain(`${NARROW} on a phone`);
  });
});
