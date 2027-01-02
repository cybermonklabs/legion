/** @stack real the Conversation outline on a touch screen 800 px wide: the Contents pane cuts a
 *  long entry with an ellipsis, an answer keeps the question drawn and moves no row, Answer sends
 *  by a tap and by a click from the row's place for it, once, a letter the tree does not use stays
 *  in the tree, the act buttons are drawn as in the prototype, a waiting row keeps its words beside
 *  them, and an arriving or saved row is drawn at its full height at once; on a phone 390 px wide
 *  one tap on the blank line or on the words of an own row puts the caret there within the tap,
 *  and what is written there is stored once and kept */

import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { nextFrames } from "./frames";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { arrivalsAboveMoveNothing } from "./tree-arrivals";
import { markStep, stepFaults, stillFaults, takeFrames, watchRow } from "./tree-still";

const PROJECT = "TOUCH";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const OPTIONS = [
  { description: "In the morning.", label: "Before noon" },
  { description: "After lunch.", label: "After noon" },
] as const;

interface Written {
  readonly address: string;
  readonly revision: string;
}

interface Frame {
  readonly at: number;
  readonly answer: boolean;
  readonly options: number;
  readonly pressed: boolean;
}

let made = false;

test.use({ hasTouch: true, isMobile: true, viewport: { height: 1100, width: 800 } });

test.beforeEach(async () => {
  made = false;
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The outline on a touch screen" });
    made = true;
  }
  return (await createIssue({ project: PROJECT, title })).key;
}

async function send(path: string, body: object, as: "session" | string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string, as = "alice"): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(key: string, under: string, question: string): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: OPTIONS, question, under },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

async function operate(key: string, op: object, as: "session" | string): Promise<Written> {
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, as);
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const [written] = ((await response.json()) as { readonly nodes: readonly Written[] }).nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written;
}

function propose(key: string, under: string, text: string): Promise<Written> {
  return operate(key, { kind: "requirement", op: "create", text, under }, "session");
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function nodeRow(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

async function tapWords(page: Page, row: Locator, words: string): Promise<void> {
  const start = await row.getByText(words).boundingBox();
  if (start === null) throw new Error(`the words "${words}" are not drawn`);
  await page.touchscreen.tap(start.x + 3, start.y + start.height / 2);
}

async function questionAbovePost(page: Page, title: string): Promise<{ id: string; post: string }> {
  const key = await newIssue(title);
  const top = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const id = await ask(key, `dispatch://${key}/comment/${top}`, "When do we meet?");
  const post = await comment(key, `dispatch://${key}`, "A post below the question.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${post}`)).toBeVisible();
  await expect(rowOf(page, `ask/${id}`).locator("[data-ask-answer]")).toBeVisible();
  return { id, post };
}

async function recordFrames(page: Page, id: string): Promise<void> {
  await page.evaluate(
    ({ id }) => {
      const frames: Frame[] = [];
      const read = () => {
        const question = document.querySelector(`[data-tree-row="ask/${id}"]`);
        frames.push({
          answer: document.querySelector(`[data-tree-row="ask/${id}/answer"]`) !== null,
          at: performance.now(),
          options: question?.querySelectorAll("[data-ask-option], li[data-selected]").length ?? 0,
          pressed:
            question?.querySelector("[data-ask-action]")?.textContent?.startsWith("Answering") ??
            false,
        });
        requestAnimationFrame(read);
      };
      requestAnimationFrame(read);
      Object.assign(window, { treeFrames: frames });
    },
    { id }
  );
}

async function pressAnswer(page: Page, id: string): Promise<number> {
  const question = rowOf(page, `ask/${id}`);
  await question.locator("label:has(> [data-ask-option])").filter({ hasText: "After noon" }).tap();
  await expect(question.getByRole("radio", { name: "After noon" })).toBeChecked();
  const action = question.locator("[data-ask-action]");
  await expect(action).toBeVisible();
  await action.evaluate((button) => {
    button.addEventListener(
      "click",
      () => Object.assign(window, { treePressedAt: performance.now() }),
      { capture: true, once: true }
    );
  });
  await action.tap();
  return page.evaluate(() => (window as unknown as { treePressedAt: number }).treePressedAt);
}

async function framesSince(page: Page): Promise<readonly Frame[]> {
  return page.evaluate(() => (window as unknown as { treeFrames: Frame[] }).treeFrames.slice());
}

// SLOW(>=2s): one page load with three long posts.
test("tree-touch-map: the Contents pane cuts each long entry with an ellipsis and does not scroll sideways", async ({
  page,
}) => {
  const key = await newIssue("Contents that fit the pane");
  for (const words of [
    "A first post whose words run far wider than the Contents pane can draw on one line.",
    "A second post, also long enough that the pane must cut it short with an ellipsis.",
  ]) {
    await comment(key, `dispatch://${key}`, words);
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const map = page.getByRole("navigation", { name: "Contents" });
  await expect(map.locator("[data-tree-map]").first()).toBeVisible();
  const read = await map.evaluate((nav) => {
    let pane: Element | null = nav;
    while (pane !== null && !/(auto|scroll)/.test(getComputedStyle(pane).overflowY)) {
      pane = pane.parentElement;
    }
    const entries = [...nav.querySelectorAll<HTMLElement>("[data-tree-map]")].map((link) => {
      const words = link.querySelector<HTMLElement>(".truncate");
      const item = link.closest("li");
      return {
        cut: words !== null && words.scrollWidth > words.clientWidth,
        ellipsis: words === null ? "" : getComputedStyle(words).textOverflow,
        fits:
          item !== null &&
          link.getBoundingClientRect().right <= item.getBoundingClientRect().right + 0.5,
      };
    });
    return {
      entries,
      sideways: pane === null ? -1 : pane.scrollWidth - pane.clientWidth,
    };
  });
  expect(read.entries.length, "the pane draws the posts").toBeGreaterThan(0);
  expect(read.sideways, "the pane does not scroll sideways").toBeLessThanOrEqual(0);
  for (const entry of read.entries) {
    expect(entry, "each entry fits its line and is cut with an ellipsis").toEqual({
      cut: true,
      ellipsis: "ellipsis",
      fits: true,
    });
  }
});

// SLOW(>=2s): one page load; one answer sent by touch while every frame is read.
test("tree-touch-answer-drawn: after Answer the button shows the press within 200 ms, the question keeps its options drawn until the read-only list replaces them, and the answer row is drawn once the answer is stored", async ({
  page,
}) => {
  const { id } = await questionAbovePost(page, "An answer that blanks nothing");
  await recordFrames(page, id);
  const stored = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      /\/asks\/[^/]+\/answer$/.test(new URL(response.url()).pathname)
  );
  const pressedAt = await pressAnswer(page, id);
  expect((await stored).ok(), "the server stored the answer").toBe(true);
  await expect(rowOf(page, `ask/${id}/answer`)).toBeVisible();
  await page.waitForTimeout(500);
  const frames = (await framesSince(page)).filter((frame) => frame.at >= pressedAt);
  expect(frames.length, "frames were read after the press").toBeGreaterThan(5);
  const blank = frames.filter((frame) => frame.options === 0).map((frame) => frame.at - pressedAt);
  expect(blank, "no frame after the press draws the question without its options").toEqual([]);
  const shown = frames.find((frame) => frame.pressed || frame.answer);
  expect(
    shown === undefined ? Number.POSITIVE_INFINITY : shown.at - pressedAt,
    "the button shows the press within 200 ms"
  ).toBeLessThanOrEqual(200);
});

// SLOW(>=2s): one page load; one answer sent by touch while every frame is read.
test("tree-touch-answer-still: on a touch screen an answer moves no row below the question in any frame", async ({
  page,
}) => {
  const { id, post } = await questionAbovePost(page, "An answer that moves nothing on touch");
  const below = `[data-tree-row="comment/${post}"]`;
  const before = await page.locator(below).evaluate((row) => row.getBoundingClientRect().top);
  await watchRow(page, below);
  await pressAnswer(page, id);
  await expect(rowOf(page, `ask/${id}/answer`)).toBeVisible();
  await expect(rowOf(page, `ask/${id}`).locator("[data-ask-answer]")).toHaveCount(0);
  await page.waitForTimeout(500);
  expect(
    stillFaults(await takeFrames(page), before),
    "the row below stood still in every frame from the press until the answer row stood"
  ).toEqual([]);
});

// SLOW(>=2s): one page load; one answer sent by touch and refused by the server, then sent again.
test("tree-touch-answer-refused: when the server refuses an answer, the question's form comes back with the chosen option, the typed words and the refusal, and the row below moves once, by the refusal's own line, in the frame that draws it; sent again and stored, the refusal goes and the row moves once back to where it stood", async ({
  page,
}) => {
  const answers = "**/api/v1/asks/*/answer";
  await page.route(answers, (route) =>
    route.fulfill({
      body: JSON.stringify({ code: "ASK_INPUT", error: "Dispatch refused the answer" }),
      contentType: "application/json",
      status: 400,
    })
  );
  const { id, post } = await questionAbovePost(page, "An answer the server refuses");
  const question = rowOf(page, `ask/${id}`);
  await question.locator("label:has(> [data-ask-option])").filter({ hasText: "After noon" }).tap();
  const field = question.locator("[data-ask-answer]");
  await field.fill("Only after lunch.");
  const below = `[data-tree-row="comment/${post}"]`;
  const refusal = `[data-tree-row="ask/${id}"] :has(> [role="alert"])`;
  const before = await page.locator(below).evaluate((row) => row.getBoundingClientRect().top);
  await watchRow(page, below, { mark: refusal });
  await question.locator("[data-ask-action]").tap();
  await expect(question.getByRole("alert"), "the refusal stands in the question").toBeVisible();
  await expect(rowOf(page, `ask/${id}/answer`), "no answer row stands").toHaveCount(0);
  await expect(question.getByRole("radio", { name: "After noon" })).toBeChecked();
  await expect(field, "the typed words come back").toHaveValue("Only after lunch.");
  await expect(
    question.locator("[data-tree-answer-actions] [data-ask-action]"),
    "after the refusal the focus stays on Answer, so the reader can send again"
  ).toBeFocused();
  await page.waitForTimeout(300);
  const refused = await takeFrames(page);
  const drawn = markStep(refused, "drawn");
  expect(drawn, "a frame draws the refusal").toBeDefined();
  expect(
    stepFaults(refused, before, drawn ?? { at: -1, size: 0 }),
    "from the press the row below stands still, moves once by the refusal's line in the frame that draws it, and stands still after"
  ).toEqual([]);

  await page.unroute(answers);
  await watchRow(page, below, { mark: refusal });
  await question.locator("[data-ask-action]").tap();
  await expect(rowOf(page, `ask/${id}/answer`)).toBeVisible();
  await expect(field).toHaveCount(0);
  await expect(question.getByRole("alert"), "the refusal goes with the stored answer").toHaveCount(
    0
  );
  await page.waitForTimeout(500);
  const stored = await takeFrames(page);
  const gone = markStep(stored, "gone");
  expect(gone, "a frame draws the question without the refusal").toBeDefined();
  expect(
    stepFaults(stored, before + (drawn?.size ?? 0), gone ?? { at: -1, size: 0 }),
    "the row below moves once, back by the refusal's line, in the frame without it, and stands still after"
  ).toEqual([]);
  expect(
    Math.abs((stored.at(-1)?.place ?? Number.NaN) - before),
    "the row below ends where it stood before the first press"
  ).toBeLessThan(1);
});

// SLOW(>=2s): two page loads and two reloads; one answer tapped at 390 px, one clicked at 1440 px.
test("tree-touch-answer-press: Answer, drawn in the row's place outside the answer form, sends by a tap at 390 px and by a click at 1440 px, once however often it is pressed while the answer is on its way, and the answer reads back after a reload", async ({
  page,
}) => {
  let sent = 0;
  let release = Promise.withResolvers<void>();
  await page.route("**/api/v1/asks/*/answer", async (route) => {
    sent += 1;
    await release.promise;
    await route.continue();
  });
  const tap = (target: Locator, force = false) => target.tap({ force });
  const click = (target: Locator, force = false) => target.click({ force });
  for (const [width, press] of [
    [390, tap],
    [1440, click],
  ] as const) {
    await page.setViewportSize({ height: 900, width });
    const { id } = await questionAbovePost(page, `An answer pressed at ${width} px`);
    const question = rowOf(page, `ask/${id}`);
    await press(
      question.locator("label:has(> [data-ask-option])").filter({ hasText: "After noon" })
    );
    const words = `Only after lunch, at ${width} px.`;
    await question.locator("[data-ask-answer]").fill(words);
    const action = question.locator("[data-tree-answer-actions] [data-ask-action]");
    const before = sent;
    await press(action);
    await expect.poll(() => sent, `at ${width} px the press sends the answer`).toBe(before + 1);
    await press(action, true);
    await page.waitForTimeout(300);
    expect(sent, `at ${width} px a second press on the way sends nothing`).toBe(before + 1);
    release.resolve();
    await expect(rowOf(page, `ask/${id}/answer`)).toContainText(words);
    release = Promise.withResolvers<void>();
    await page.reload();
    await expect(
      rowOf(page, `ask/${id}/answer`),
      `at ${width} px the answer reads back after a reload`
    ).toContainText(words);
  }
  expect(sent, "each question's answer was sent once").toBe(2);
});

// SLOW(>=2s): one page load; letters typed while an option of the answer form holds the focus.
test("tree-touch-answer-keys: letters typed while an answer option holds the focus stay in the tree: the tab, the title and the choice stand, and the focus stays in the question, while n and Shift+A open their dialogs, Escape gives the focus back and r asks for a rewrite", async ({
  page,
}) => {
  const { id } = await questionAbovePost(page, "Letters that stay in the answer");
  const question = rowOf(page, `ask/${id}`);
  await question.locator("label:has(> [data-ask-option])").filter({ hasText: "After noon" }).tap();
  const chosen = question.getByRole("radio", { name: "After noon" });
  await expect(chosen).toBeChecked();
  await chosen.focus();
  const address = page.url();
  const title = await page.getByRole("heading", { level: 1 }).innerText();
  const rewrites: string[] = [];
  await page.route(`**/api/v2/asks/${id}/rewrite`, (route) => {
    rewrites.push(route.request().method());
    return route.abort();
  });
  await page.keyboard.type("cdefghijklmopqstuvwxyz");
  await expect(page, "no letter moved the reader").toHaveURL(address);
  await expect(page.getByRole("tab", { name: "Conversation", selected: true })).toBeVisible();
  expect(await page.getByRole("heading", { level: 1 }).innerText(), "the title stands").toBe(title);
  await expect(question.locator(":focus"), "the focus stays in the question").toHaveCount(1);
  await expect(chosen, "the choice stands").toBeChecked();
  const dialogs = page.getByRole("dialog");
  await expect(dialogs, "no letter but n and Shift+A opens a dialog").toHaveCount(0);
  expect(rewrites, "a letter other than r asked for a rewrite").toEqual([]);
  for (const [letter, name, field] of [
    ["n", "Decline to answer", "Note (optional)"],
    ["Shift+A", "Hand this question to", undefined],
  ] as const) {
    await page.keyboard.press(letter);
    const opened = page.getByRole("dialog", { name });
    await expect(opened).toBeVisible();
    if (field !== undefined) await expect(opened.getByLabel(field)).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialogs).toHaveCount(0);
    await expect(chosen, "Escape gives the focus back to the option").toBeFocused();
    await expect(chosen, "the choice stands").toBeChecked();
  }
  await page.keyboard.press("r");
  await expect.poll(() => rewrites, "r asked for no rewrite").toEqual(["PUT"]);
});

// SLOW(>=2s): one page load with an open question.
test("tree-touch-question-a: a on an open question's option, on its card or on its row sends nothing, opens nothing and leaves the focus and the address where they were", async ({
  page,
}) => {
  const { id } = await questionAbovePost(page, "A key the question leaves alone");
  const question = rowOf(page, `ask/${id}`);
  const writes: string[] = [];
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (request.method() !== "GET" && pathname.startsWith("/api/")) {
      writes.push(`${request.method()} ${pathname}`);
    }
  });
  const address = page.url();
  const card = question.locator(`[data-ask-card="${id}"]`);
  await card.evaluate((element) => {
    if (!element.hasAttribute("tabindex")) element.setAttribute("tabindex", "-1");
  });
  for (const [name, held] of [
    ["an option", question.getByRole("radio", { name: "After noon" })],
    ["the card", card],
    ["the row", question],
  ] as const) {
    await held.focus();
    await expect(held, `${name} holds the focus`).toBeFocused();
    await page.keyboard.press("a");
    await nextFrames(page);
    await expect(held, `a on ${name} kept the focus`).toBeFocused();
    await expect(page.getByRole("dialog"), `a on ${name} opened nothing`).toHaveCount(0);
    await expect(page, `a on ${name} moved the reader`).toHaveURL(address);
  }
  expect(writes, "a sent a write").toEqual([]);
});

// SLOW(>=2s): one page load with an open question.
test("tree-touch-answer-size: on a touch screen each option of the answer form is at least 44 px tall", async ({
  page,
}) => {
  const { id } = await questionAbovePost(page, "Options a finger can take");
  const lines = rowOf(page, `ask/${id}`).locator("label:has(> [data-ask-option])");
  await expect(lines).toHaveCount(OPTIONS.length);
  const heights = await lines.evaluateAll((elements) =>
    elements.map((element) => element.getBoundingClientRect().height)
  );
  expect(
    heights.filter((height) => height < 44),
    "no option of the answer form is under 44 px"
  ).toEqual([]);
});

// SLOW(>=2s): one page load; a whole sentence typed on a rejected requirement.
test("tree-touch-keys: a tap at the start of a row's words takes the row, and a sentence typed there with every letter but f, o, r and z, whose t and g each end a word and so complete no chord, leaves the tab, the title and the tree as they were, while ? and the search key still reach the app", async ({
  page,
}) => {
  const key = await newIssue("Letters that stay in the tree");
  const post = await comment(key, `dispatch://${key}`, "A post that holds a proposal.", "bob");
  const words = "The store keeps one order.";
  const proposal = await propose(key, `dispatch://${key}/comment/${post}`, words);
  await operate(
    key,
    { node: proposal.address, op: "delete", revision: proposal.revision },
    "alice"
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, nodeRow(proposal.address));
  await expect(row).toHaveAttribute("data-tree-state", "rejected");
  await tapWords(page, row, words);
  await expect(row, "a tap at the start of the words takes the row").toBeFocused();
  await expect(page.locator("[data-tree-menu], [role=menu]")).toHaveCount(0);
  const address = page.url();
  const title = await page.getByRole("heading", { level: 1 }).innerText();
  const rows = page.locator("[data-tree-row]");
  const before = await rows.allInnerTexts();
  await page.keyboard.type(
    "a quick lynx jumps by a damp wasp, which is a big cat, and we saved it"
  );
  await expect(page, "no letter moved the reader").toHaveURL(address);
  await expect(page.getByRole("tab", { name: "Conversation", selected: true })).toBeVisible();
  await expect(page.locator("[data-tree-row]:focus"), "the focus stays in the tree").toHaveCount(1);
  expect(await page.getByRole("heading", { level: 1 }).innerText(), "the title stands").toBe(title);
  expect(
    await page.locator("[data-tree-editor], [data-tree-menu], [role=menu], [role=dialog]").count(),
    "no field, menu or dialog opened"
  ).toBe(0);
  await row.focus();
  expect(await rows.allInnerTexts(), "no row came, went or gained words").toEqual(before);
  await page.keyboard.press("?");
  const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  await expect(help, "? still reaches the app").toBeVisible();
  await page.keyboard.press("Escape");
  await expect(help).toHaveCount(0);
  await row.focus();
  await page.keyboard.press("ControlOrMeta+k");
  await expect(
    page.getByRole("dialog").or(page.getByRole("combobox")).first(),
    "the search key still reaches the app"
  ).toBeVisible();
});

// SLOW(>=2s): one page load, and the menus of two rows opened with a finger.
test("tree-touch-menu-other: with one row's menu open, a tap on another row's bullet opens that row's menu with the focus in it, and that row is the chosen one", async ({
  page,
}) => {
  const key = await newIssue("Two menus and one finger");
  const above = await comment(key, `dispatch://${key}`, "The post above it.");
  const below = await comment(key, `dispatch://${key}`, "The post whose menu is open.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, `comment/${below}`);
  const other = rowOf(page, `comment/${above}`);
  const menu = page.locator("[data-tree-menu]");
  await row.locator("[data-tree-bullet]").tap();
  await expect(menu.getByRole("menuitem").first()).toBeFocused();
  const bullet = await other.locator("[data-tree-bullet]").boundingBox();
  if (bullet === null) throw new Error("the other row's bullet is not drawn");
  await page.touchscreen.tap(bullet.x + bullet.width / 2, bullet.y + bullet.height / 2);
  await expect(menu).toHaveCount(1);
  await expect(other.locator("[data-tree-bullet]")).toHaveAttribute("aria-expanded", "true");
  await page.evaluate(
    () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
  );
  await expect(menu.getByRole("menuitem").first(), "the menu keeps the focus").toBeFocused();
  await expect(other, "the row of the open menu is the chosen one").toHaveAttribute(
    "aria-selected",
    "true"
  );
});

async function partsOutside(label: Locator): Promise<readonly string[]> {
  return label.evaluate((element) => {
    const row = element.closest("[data-tree-row]")?.getBoundingClientRect();
    const right = Math.min(row?.right ?? window.innerWidth, document.documentElement.clientWidth);
    return ["data-node-tag", "data-node-state", "data-tree-acts"].flatMap((part) => {
      const box = element.querySelector(`[${part}]`)?.getBoundingClientRect();
      return box !== undefined && box.right > right + 0.5 ? [part] : [];
    });
  });
}

// SLOW(>=2s): one page load with a requirement and a check that wait.
test("tree-touch-waits-fit: on a touch screen a waiting requirement and a waiting check keep their kind word and Accept, Edit and Reject whole in their label", async ({
  page,
}) => {
  const key = await newIssue("Waiting rows that keep their words");
  const post = await comment(key, `dispatch://${key}`, "A post that holds a proposal.");
  const rule = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "The store keeps one order."
  );
  const check = await operate(
    key,
    {
      fields: { negative_control: "Swap the two writes." },
      kind: "check",
      op: "create",
      serves: [rule.address],
      text: "Two writes read back in the order they were made.",
      under: rule.address,
    },
    "session"
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  for (const [written, kind] of [
    [rule, "requirement"],
    [check, "check"],
  ] as const) {
    const row = rowOf(page, nodeRow(written.address));
    const label = row.locator("[data-tree-label]");
    await expect(label.locator("[data-tree-acts] [data-tree-act]")).toHaveCount(3);
    await expect.soft(label.locator("[data-node-tag]"), `${kind}: the kind word`).toHaveText(kind);
    expect
      .soft(await partsOutside(label), `${kind}: no part of the label leaves the row`)
      .toEqual([]);
  }
});

// SLOW(>=2s): forty long posts seeded, then one page load at each of two widths.
test("tree-touch-opens-here: a long tree opens with its 'you are here' row inside the window, at 800 and at 390 px", async ({
  page,
}) => {
  const key = await newIssue("A long tree that opens where the reader is");
  const words =
    "A reader on a slow line keeps the words they typed, and the page keeps its place while the rest arrives, so nothing they read moves away from them.";
  for (let index = 1; index <= 40; index += 1) {
    await comment(key, `dispatch://${key}`, `Post ${index}. ${words}`);
  }
  const id = await ask(key, `dispatch://${key}`, "Which store keeps the order?");
  for (const width of [800, 390]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const here = rowOf(page, `ask/${id}`);
    await expect(here).toHaveAttribute("data-tree-here", "");
    await expect(here).toBeFocused();
    await page.waitForTimeout(500);
    const place = await here.evaluate((element) => ({
      bottom: Math.round(element.getBoundingClientRect().bottom),
      top: Math.round(element.getBoundingClientRect().top),
      window: window.innerHeight,
    }));
    expect(
      place.top >= 0 && place.top < place.window,
      `at ${width} px the row where the reader is stands in the window: ${JSON.stringify(place)}`
    ).toBe(true);
  }
});

// SLOW(>=2s): one page load with a proposal that waits.
test("tree-touch-acts: each act button has a hairline border; Accept takes the requirement colour, Reject the fail colour; a tap at the foot of the words above them opens the row's words to edit and accepts nothing", async ({
  page,
}) => {
  const key = await newIssue("Act buttons as in the prototype");
  const post = await comment(key, `dispatch://${key}`, "A post that holds a proposal.");
  const words = "The store keeps one order.";
  const proposal = await propose(key, `dispatch://${key}/comment/${post}`, words);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, nodeRow(proposal.address));
  await expect(row.getByRole("button", { name: "Accept" })).toBeVisible();
  const box = await row.getByText(words).boundingBox();
  if (box === null) throw new Error("the row's words are not drawn");
  await page.touchscreen.tap(box.x + 12, box.y + box.height - 3);
  const editor = row.locator("[data-tree-editor]");
  await expect(editor, "a tap at the foot of the words opens them to edit").toBeFocused();
  await page.waitForTimeout(300);
  await expect(row, "a tap on the words accepts nothing").toHaveAttribute(
    "data-tree-state",
    "proposed"
  );
  await page.keyboard.press("Escape");
  await expect(editor).toHaveCount(0);
  const look = await row.evaluate((element) => {
    const colour = (name: string, property: "color" | "borderTopColor") => {
      const probe = document.createElement("span");
      probe.className = name;
      element.append(probe);
      const found = getComputedStyle(probe)[property];
      probe.remove();
      return found;
    };
    const buttons = Object.fromEntries(
      [...element.querySelectorAll("button")]
        .filter((button) => ["Accept", "Edit", "Reject"].includes(button.textContent?.trim() ?? ""))
        .map((button) => {
          const style = getComputedStyle(button);
          return [
            button.textContent?.trim() ?? "",
            {
              border: `${style.borderTopWidth} ${style.borderTopStyle}`,
              borderColour: style.borderTopColor,
              colour: style.color,
            },
          ];
        })
    );
    return {
      buttons,
      fail: colour("text-page-failed", "color"),
      hair: colour("border border-page-hair", "borderTopColor"),
      ink: colour("text-page-ink", "color"),
      requirement: colour("text-page-statement", "color"),
    };
  });
  expect(look.buttons.Accept).toEqual({
    border: "1px solid",
    borderColour: look.requirement,
    colour: look.requirement,
  });
  expect(look.buttons.Edit).toEqual({
    border: "1px solid",
    borderColour: look.hair,
    colour: look.ink,
  });
  expect(look.buttons.Reject).toEqual({
    border: "1px solid",
    borderColour: look.hair,
    colour: look.fail,
  });
});

// SLOW(>=2s): one page load; two edits of a session's proposal.
test("tree-touch-edit-enter: in a proposal's Edit field Enter saves and leaves, Shift+Enter writes a new line, and Ctrl+Enter saves and leaves", async ({
  page,
}) => {
  const key = await newIssue("Enter saves an edit");
  const post = await comment(key, `dispatch://${key}`, "A post that holds a proposal.");
  const words = "The store keeps one order.";
  const proposal = await propose(key, `dispatch://${key}/comment/${post}`, words);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, nodeRow(proposal.address));
  const field = row.locator("[data-tree-editor]");
  await row.getByRole("button", { name: "Edit" }).tap();
  await expect(field).toBeFocused();
  await page.keyboard.type(" It holds.");
  await page.keyboard.press("Enter");
  await expect(field, "Enter leaves the field").toHaveCount(0);
  await expect(row, "Enter gives the row back").toBeFocused();
  await expect(row).toContainText(`${words} It holds.`);
  await page.keyboard.press("e");
  await expect(field).toBeFocused();
  await page.keyboard.press("Shift+Enter");
  await page.keyboard.type("A second line.");
  await expect(field, "Shift+Enter writes a new line").toHaveValue(
    `${words} It holds.\nA second line.`
  );
  await page.keyboard.press("ControlOrMeta+Enter");
  await expect(field, "Ctrl+Enter leaves the field").toHaveCount(0);
  await expect(row).toBeFocused();
  await page.reload();
  await expect(
    rowOf(page, nodeRow(proposal.address)),
    "the server stored both edits"
  ).toContainText("A second line.");
});

// SLOW(>=2s): one page load; one edit of the person's own post, then a reload.
test("tree-touch-edit-own: one tap on the words of the person's own post opens its Edit field, where Shift+Enter writes a new line, and Enter saves and starts the next row after it", async ({
  page,
}) => {
  const key = await newIssue("Enter after an own post");
  const words = "A post of my own.";
  const post = await comment(key, `dispatch://${key}`, words);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, `comment/${post}`);
  const field = row.locator("[data-tree-editor]");
  await tapWords(page, row, words);
  await expect(field).toBeFocused();
  await page.keyboard.press("Shift+Enter");
  await page.keyboard.type("A second line.");
  await expect(field, "Shift+Enter writes a new line").toHaveValue(`${words}\nA second line.`);
  await page.keyboard.press("Enter");
  await expect(field, "Enter leaves the field").toHaveCount(0);
  const line = page.locator("[data-tree-line]");
  await expect(line, "Enter starts one new row").toHaveCount(1);
  await expect(line.locator("textarea"), "the caret stands in the new row").toBeFocused();
  await expect(line, "the new row stands beside the post, not under it").not.toHaveAttribute(
    "data-tree-parent"
  );
  const [postTop, lineTop] = await Promise.all([
    row.evaluate((element) => element.getBoundingClientRect().top),
    line.evaluate((element) => element.getBoundingClientRect().top),
  ]);
  expect(lineTop, "the new row comes after the post").toBeGreaterThan(postTop);
  await page.keyboard.press("Escape");
  await page.reload();
  await expect(rowOf(page, `comment/${post}`), "the server stored the edit").toContainText(
    "A second line."
  );
});

// SLOW(>=2s): one page load with a one-line post and a one-line proposal.
test("tree-touch-line: on a touch screen the words of a one-line row take one line, and its bullet is no taller than the line", async ({
  page,
}) => {
  const key = await newIssue("Rows one line tall");
  const post = await comment(key, `dispatch://${key}`, "A short post.");
  const proposal = await propose(key, `dispatch://${key}/comment/${post}`, "One order.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  for (const id of [`comment/${post}`, nodeRow(proposal.address)]) {
    const row = rowOf(page, id);
    await expect(row.locator("[data-tree-words]")).toBeVisible();
    const read = await row.evaluate((element) => {
      const words = element.querySelector<HTMLElement>("[data-tree-words]");
      const bullet = element.querySelector<HTMLElement>("[data-tree-bullet]");
      return {
        bullet: bullet?.getBoundingClientRect().height ?? Number.NaN,
        line: words === null ? Number.NaN : Number.parseFloat(getComputedStyle(words).lineHeight),
        words: words?.getBoundingClientRect().height ?? Number.NaN,
      };
    });
    expect(Math.round(read.words), `${id}: the words take one line`).toBe(Math.round(read.line));
    expect(read.bullet, `${id}: the bullet is no taller than the line`).toBeLessThanOrEqual(
      read.line
    );
  }
});

// SLOW(>=2s): one page load of the requirements view with one proposal.
test("tree-touch-view-bullet: on a touch screen a view's bullet is no taller than its line, and a finger above or below it still opens its place", async ({
  page,
}) => {
  const key = await newIssue("A view row one line tall");
  const post = await comment(key, `dispatch://${key}`, "A short post.");
  await propose(key, `dispatch://${key}/comment/${post}`, "One order.");
  await page.goto(`/issues/${key}/spec?conversation=tree`);
  const bullet = page.locator(
    '#issue-spec-panel a[data-view-open]:not(.dispatch-inline-link)[aria-label*="One order."]'
  );
  await expect(bullet).toHaveCount(1);
  await expect(bullet).toBeVisible();
  const read = await bullet.evaluate((element) => {
    const box = element.getBoundingClientRect();
    const x = box.x + box.width / 2;
    const middle = box.y + box.height / 2;
    const reaches = (y: number) => element.contains(document.elementFromPoint(x, y));
    return { above: reaches(middle - 18), below: reaches(middle + 18), height: box.height };
  });
  expect(read.height, "the bullet keeps its drawn height").toBeLessThanOrEqual(22);
  expect(read.above, "a finger 18 px above the bullet's middle opens its place").toBe(true);
  expect(read.below, "a finger 18 px below the bullet's middle opens its place").toBe(true);
});

async function recordHeights(page: Page): Promise<void> {
  await page.evaluate(() => {
    const heights: Record<string, number[]> = {};
    const read = () => {
      for (const row of document.querySelectorAll<HTMLElement>("[data-tree-row]")) {
        const id = row.getAttribute("data-tree-row") ?? "";
        const box = row.querySelector<HTMLElement>(":scope > [data-tree-line]") ?? row;
        heights[id] ??= [];
        heights[id].push(Math.round(box.getBoundingClientRect().height));
      }
      requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
    Object.assign(window, { treeHeights: heights });
  });
}

async function heightsOf(page: Page, id: string): Promise<readonly number[]> {
  return page.evaluate(
    (id) => (window as unknown as { treeHeights: Record<string, number[]> }).treeHeights[id] ?? [],
    id
  );
}

// SLOW(>=2s): one page load; a session's proposal arrives, then the person writes and saves a post.
test("tree-touch-arrive: a row a session writes, and a post the person saves, is drawn at its full height in its first frame", async ({
  page,
}) => {
  const key = await newIssue("Rows drawn whole");
  const post = await comment(key, `dispatch://${key}`, "A post that will hold a proposal.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const postRow = rowOf(page, `comment/${post}`);
  await expect(postRow).toBeVisible();
  await recordHeights(page);
  const proposal = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "The store keeps one order."
  );
  const arrived = nodeRow(proposal.address);
  await expect(rowOf(page, arrived)).toBeVisible();
  await page.waitForTimeout(800);
  const arriving = await heightsOf(page, arrived);
  expect(arriving.length, "the arriving row was read in frames").toBeGreaterThan(5);
  expect(
    [...new Set(arriving)],
    "the arriving row keeps one height from its first frame"
  ).toHaveLength(1);

  await tapWords(page, postRow, "A post that will hold a proposal.");
  await expect(postRow.locator("[data-tree-editor]")).toBeFocused();
  await page.keyboard.press("Enter");
  const field = page.getByRole("textbox", { name: "Row words" });
  await expect(field).toBeFocused();
  await page.keyboard.type("A post the person writes and saves.");
  await page.keyboard.press("Escape");
  const saved = page.locator('[data-tree-row^="comment/"]').filter({
    hasText: "A post the person writes and saves.",
  });
  await expect(saved).toBeVisible();
  await expect
    .poll(async () => (await saved.getAttribute("data-tree-row")) ?? "")
    .toMatch(/^comment\/[^/]+$/);
  const id = (await saved.getAttribute("data-tree-row")) ?? "";
  await page.waitForTimeout(800);
  const savedHeights = await heightsOf(page, id);
  expect(savedHeights.length, "the saved row was read in frames").toBeGreaterThan(5);
  expect(
    [...new Set(savedHeights)],
    "the saved row keeps one height from its first frame"
  ).toHaveLength(1);
});

// SLOW(>=2s): three trees of 40 posts on a touch screen, and three rows a session writes in each.
test("tree-touch-arrive-above: rows a session writes far above the reader move no row in the window, by a pixel", async ({
  page,
}) => {
  await page.setViewportSize({ height: 1000, width: 800 });
  await arrivalsAboveMoveNothing(page, [
    { project: "TOUCHABOVE" },
    { project: "TOUCHSLOW", slowReads: true },
    { lateGrowth: true, project: "TOUCHLATE", select: false },
  ]);
});

const TYPED = ["A first line typed on a phone.", "A second line typed after Enter."] as const;

const PASTED = "A pasted first line.\nA pasted second line.\nA pasted third line.";

function watchCreates(page: Page): string[] {
  const bodies: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() !== "POST" || !/^\/api\/v2\/issues\/[^/]+\/comments$/.test(path)) return;
    bodies.push((request.postDataJSON() as { readonly body: string }).body);
  });
  return bodies;
}

async function nothingFocused(page: Page): Promise<void> {
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  expect(
    await page.evaluate(() => document.activeElement === document.body),
    "nothing holds the focus before the tap"
  ).toBe(true);
}

async function watchTapFocus(page: Page): Promise<void> {
  await page.evaluate(() => {
    const seen: string[] = [];
    window.addEventListener("click", () => seen.push(document.activeElement?.tagName ?? ""));
    Object.assign(window, { focusInTap: seen });
  });
}

async function focusInTap(page: Page): Promise<string | undefined> {
  return page.evaluate(() => (window as unknown as { focusInTap: string[] }).focusInTap.at(-1));
}

async function leaveField(page: Page): Promise<void> {
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
}

async function lineWords(line: Locator): Promise<string> {
  return line.evaluate((element) => {
    const field = element.querySelector("textarea");
    return field === null ? (element as HTMLElement).innerText : field.value;
  });
}

function rowSaying(page: Page, words: string): Locator {
  return page.locator("[data-tree-row]").filter({ hasText: words });
}

async function writeThreeRows(page: Page): Promise<void> {
  const blank = page.locator("[data-tree-blank]");
  await expect(blank).toBeVisible();
  await nothingFocused(page);
  await watchTapFocus(page);
  await blank.tap();
  expect(await focusInTap(page), "the caret is in the new row within the tap's own event").toBe(
    "TEXTAREA"
  );
  const field = page.getByRole("textbox", { name: "Row words" });
  await expect(field).toBeFocused();
  await page.keyboard.type(TYPED[0]);
  await page.keyboard.press("Enter");
  await expect(field).toBeFocused();
  await page.keyboard.type(TYPED[1]);
  await page.keyboard.press("Enter");
  await expect(field).toBeFocused();
  await page.evaluate((text) => navigator.clipboard.writeText(text), PASTED);
  await page.keyboard.press("ControlOrMeta+V");
  await expect(field).toHaveValue(PASTED);
  await leaveField(page);
}

async function readBack(page: Page, created: readonly string[]): Promise<void> {
  await expect.poll(() => created.length, { message: "one create for each new row" }).toBe(3);
  await expect(page.locator("[data-tree-line]"), "every new row is stored").toHaveCount(0);
  await page.waitForTimeout(500);
  expect([...created].sort(), "exactly one create for each new row, holding its words").toEqual(
    [...TYPED, PASTED].sort()
  );
  await page.reload();
  for (const words of TYPED) await expect(rowSaying(page, words)).toHaveCount(1);
  const pasted = rowSaying(page, "A pasted first line.");
  await expect(pasted).toHaveCount(1);
  await expect(pasted).toContainText("A pasted second line.");
  await expect(pasted).toContainText("A pasted third line.");
}

test.describe("on a phone 390 px wide", () => {
  test.use({ conversation: "rule", viewport: { height: 844, width: 390 } });

  // SLOW(>=2s): one page load of an empty tree; three rows written by touch and keys, then a reload.
  test("tree-touch-blank-empty: in an empty tree one tap on the blank line puts the caret in a new row within the tap; two typed rows and a pasted one are each created once and read back after a reload", async ({
    context,
    page,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const key = await newIssue("An empty tree written on a phone");
    const created = watchCreates(page);
    await page.goto(`/issues/${key}/conversation`);
    await expect(page.locator("[data-tree-row]"), "the tree holds no row").toHaveCount(0);
    await writeThreeRows(page);
    await readBack(page, created);
  });

  // SLOW(>=2s): one page load of a tree with two posts; three rows written by touch and keys, then a reload.
  test("tree-touch-blank-full: in a tree that holds rows one tap on the blank line puts the caret in a new row at its end within the tap; two typed rows and a pasted one are each created once and read back after a reload", async ({
    context,
    page,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const key = await newIssue("A full tree written on a phone");
    await comment(key, `dispatch://${key}`, "A post somebody else wrote.", "bob");
    const last = await comment(key, `dispatch://${key}`, "A post of my own.");
    const created = watchCreates(page);
    await page.goto(`/issues/${key}/conversation`);
    await expect(rowOf(page, `comment/${last}`)).toBeVisible();
    await writeThreeRows(page);
    await readBack(page, created);
    const rows = await page.locator("[data-tree-row]").allInnerTexts();
    expect(rows.at(-1), "the new rows stand at the end of the tree").toContain("A pasted");
  });

  // SLOW(>=2s): one page load; one tap on an own post's words, words typed, then a reload.
  test("tree-touch-own-tap: one tap on the words of the person's own post puts the caret at their end within the tap; the words typed there are stored and read back after a reload", async ({
    page,
  }) => {
    const key = await newIssue("An own post edited on a phone");
    const words = "A post of my own.";
    const post = await comment(key, `dispatch://${key}`, words);
    await page.goto(`/issues/${key}/conversation`);
    const row = rowOf(page, `comment/${post}`);
    await expect(row).toBeVisible();
    await nothingFocused(page);
    await watchTapFocus(page);
    await tapWords(page, row, words);
    expect(await focusInTap(page), "the caret is in the post within the tap's own event").toBe(
      "TEXTAREA"
    );
    const field = row.locator("[data-tree-editor]");
    await expect(field).toBeFocused();
    const saved = page.waitForResponse(
      (response) =>
        response.request().method() !== "GET" &&
        new URL(response.url()).pathname.endsWith(`/comments/${post}`)
    );
    await page.keyboard.type(" And more words.");
    await leaveField(page);
    expect((await saved).ok(), "the server stored the edit").toBe(true);
    await page.reload();
    await expect(rowOf(page, `comment/${post}`)).toContainText(`${words} And more words.`);
  });

  // SLOW(>=2s): one page load; words typed by touch, a tap on another row, then a reload.
  test("tree-touch-tap-away: words typed by touch in the person's own post are stored when a tap on another row leaves it, before the pause in the typing ends, and read back after a reload", async ({
    page,
  }) => {
    const key = await newIssue("An own post left by a tap on a phone");
    const words = "A post of my own.";
    const post = await comment(key, `dispatch://${key}`, words);
    const other = "A post somebody else wrote.";
    const theirs = await comment(key, `dispatch://${key}`, other, "bob");
    await page.goto(`/issues/${key}/conversation`);
    const row = rowOf(page, `comment/${post}`);
    await expect(rowOf(page, `comment/${theirs}`)).toBeVisible();
    await tapWords(page, row, words);
    const field = row.locator("[data-tree-editor]");
    await expect(field).toBeFocused();
    await page.keyboard.type(" Typed on a phone.");
    const saved = page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" &&
        new URL(response.url()).pathname.endsWith(`/comments/${post}`),
      { timeout: 5_000 }
    );
    await tapWords(page, rowOf(page, `comment/${theirs}`), other);
    const inPost = `[data-tree-row="comment/${post}"] [data-tree-editor]`;
    await expect
      .poll(
        () => page.evaluate((editor) => document.activeElement?.matches(editor) === true, inPost),
        {
          message: "the tap on another row leaves the post",
        }
      )
      .toBe(false);
    const response = await saved;
    expect(response.ok(), "the server stored the edit").toBe(true);
    expect(response.request().postDataJSON(), "the edit holds the typed words").toMatchObject({
      body: `${words} Typed on a phone.`,
    });
    await page.reload();
    await expect(rowOf(page, `comment/${post}`)).toContainText(`${words} Typed on a phone.`);
    await expect(
      page.locator("[data-tree-unsaved]"),
      "no row says its words are unsaved"
    ).toHaveCount(0);
  });

  // SLOW(>=2s): one page load; a new row refused by the server, two tab moves, then a save and a reload.
  test("tree-touch-kept: words not yet stored stay in their row when the reader goes to another tab and back, and when the server refuses them; they are stored once it takes them", async ({
    page,
  }) => {
    const key = await newIssue("Words kept on a phone");
    await comment(key, `dispatch://${key}`, "A post of my own.");
    const words = "Words the server refuses at first.";
    await page.route("**/api/v2/issues/*/comments", (route) =>
      route.request().method() === "POST"
        ? route.fulfill({
            json: { code: "COMMENT_INPUT", error: "Dispatch refused the words" },
            status: 400,
          })
        : route.fallback()
    );
    await page.goto(`/issues/${key}/conversation`);
    await page.locator("[data-tree-blank]").tap();
    const field = page.getByRole("textbox", { name: "Row words" });
    await expect(field).toBeFocused();
    await page.keyboard.type(words);
    const tabs = page.getByRole("tablist", { exact: true, name: "Issue detail" });
    await tabs.getByRole("tab", { exact: true, name: "Spec" }).tap();
    await expect(tabs.getByRole("tab", { exact: true, name: "Spec" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await tabs.getByRole("tab", { exact: true, name: "Conversation" }).tap();
    const line = page.locator("[data-tree-line]");
    await expect
      .poll(() => lineWords(line), { message: "the row keeps the words" })
      .toContain(words);
    await expect(line.locator("[data-tree-unsaved]"), "the row says it was refused").toBeVisible();
    await tabs.getByRole("tab", { exact: true, name: "Spec" }).tap();
    await tabs.getByRole("tab", { exact: true, name: "Conversation" }).tap();
    await expect
      .poll(() => lineWords(line), { message: "the refused words stay after a second trip" })
      .toContain(words);

    await page.unroute("**/api/v2/issues/*/comments");
    await tapWords(page, line, words);
    await expect(field, "a tap on the refused words opens them again").toBeFocused();
    await expect(field).toHaveValue(words);
    await leaveField(page);
    await expect(
      rowSaying(page, words).and(page.locator('[data-tree-row^="comment/"]'))
    ).toHaveCount(1);
    await page.reload();
    await expect(rowSaying(page, words)).toHaveCount(1);
  });
});
