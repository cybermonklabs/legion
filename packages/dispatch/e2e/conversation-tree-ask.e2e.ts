/** @stack real a question in the Conversation outline is answered with the Inbox's own ask
 *  component: an answer worded as a question gets the Inbox's choice and sends, a digit picks
 *  an option, Ask back and Decline are there, the question's earlier replies show, Define takes
 *  words of the question its row draws, and one press of Rewrite sends one request */

import { appendFileSync } from "node:fs";

import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { askNow, defineRule, keptRewrite, rewriteRule, selectWords } from "./ask-card";
import { setModelRules } from "./fake-model-helpers";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "ASKS";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const SHAPED = "When the writer leaves the row";

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly answer?: { readonly selected?: readonly string[]; readonly text?: string } | null;
  readonly resolution?: { readonly reason?: string } | null;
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

async function comment(key: string, under: string, body: string): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, "alice");
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(
  key: string,
  under: string,
  question: string,
  options: readonly string[]
): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: options.map((label) => ({ label })), question, under },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly nodes: readonly ReadNode[] }).nodes;
}

async function replies(id: string): Promise<readonly string[]> {
  const response = await fetch(new URL(`/api/v1/asks/${id}`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the ask read: ${await response.clone().text()}`).toBe(200);
  const read = (await response.json()) as { readonly replies?: readonly { body: string }[] };
  return (read.replies ?? []).map((reply) => reply.body);
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

async function seeded(page: Page, title: string, options: readonly string[]) {
  await page.setViewportSize({ height: 900, width: 1440 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  await createProject({ key: PROJECT, name: "Questions answered in place" });
  const key = (await createIssue({ project: PROJECT, title })).key;
  const post = await comment(key, `dispatch://${key}`, "Rows save without a button.");
  const id = await ask(key, `dispatch://${key}/comment/${post}`, "When does a row save?", options);
  return { id, key };
}

// SLOW(>=2s): one page load and two presses on a question with no options.
test("tree-ask-shaped: an answer worded as a question, on a question with no options, sends after the Inbox's choice", async ({
  page,
}) => {
  const { id, key } = await seeded(page, "Save a row when the writer leaves", []);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  const field = question.locator("[data-ask-answer]");
  await field.click();
  await field.fill(SHAPED);
  await question.locator("[data-ask-action]").click();
  const anyway = question.getByRole("button", { name: "Answer with it anyway" });
  await expect(anyway, "the press shows the Inbox's choice").toBeVisible();
  await expect(question.getByRole("button", { name: "Ask back instead" })).toBeVisible();
  await anyway.click();
  await expect
    .poll(async () => (await readNodes(key)).find((node) => node.id === id)?.answer?.text ?? "")
    .toBe(SHAPED);
  await expect(rowOf(page, `ask/${id}/answer`)).toContainText(SHAPED);
});

// SLOW(>=2s): one page load; a digit, Ask back and Decline on one question.
test("tree-ask-inbox: a digit picks an option, Ask back and Decline work, and earlier replies show in the outline", async ({
  page,
}) => {
  const { id, key } = await seeded(page, "Pick, ask back and decline in place", [
    "On leave",
    "After a pause",
  ]);
  const earlier = "An earlier reply on this question.";
  const replied = await send(
    `/api/v1/issues/${key}/comments`,
    { ask_id: id, body: earlier },
    "session"
  );
  expect(replied.ok, `a reply on the ask: ${await replied.clone().text()}`).toBe(true);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  const replyRow = (words: string) =>
    page.locator('[data-tree-row^="comment/"]').filter({ hasText: words });
  await expect(replyRow(earlier), "the earlier reply stands in its own row").toHaveCount(1);
  await expect(
    question.locator("[data-ask-answer-thread]"),
    "the card draws no thread of its own: the rows under the question are the thread"
  ).toHaveCount(0);
  await expect(page.getByText(earlier), "the earlier reply is drawn once").toHaveCount(1);

  await question.getByText("When does a row save?").click();
  await expect(question).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("2");
  await expect(question.getByRole("radio", { name: /^After a pause/ })).toBeChecked();
  await expect(question.getByRole("radio", { name: /^On leave/ })).not.toBeChecked();

  await question.locator("[data-ask-menu-button]").click();
  await expect(page.locator('[data-ask-menu] [data-ask-menu-item="decline"]')).toBeVisible();
  await expect(page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]')).toBeVisible();
  await page.keyboard.press("Escape");

  const back = "Does a pause mean five seconds?";
  await question.locator("[data-ask-answer]").fill(back);
  await question.locator("[data-ask-menu-button]").click();
  await page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]').click();
  await expect.poll(() => replies(id)).toContain(back);
  await expect(replyRow(back), "the reply asked back stands in its own row").toHaveCount(1);
  await expect(page.getByText(back), "the reply asked back is drawn once").toHaveCount(1);
  await expect(
    question.locator("[data-ask-answer-thread]"),
    "the card still draws no thread once the person has asked back"
  ).toHaveCount(0);

  await question.locator("[data-ask-menu-button]").click();
  await page.locator('[data-ask-menu] [data-ask-menu-item="decline"]').click();
  const dialog = page.getByRole("dialog", { name: "Decline to answer" });
  await expect(dialog.getByLabel(/note/i)).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog, "one Escape in the note closes the dialog").toHaveCount(0);

  await question.locator("[data-ask-menu-button]").click();
  await page.locator('[data-ask-menu] [data-ask-menu-item="decline"]').click();
  await dialog.getByLabel(/note/i).fill("The architect decides this one.");
  await dialog.getByRole("button", { exact: true, name: "Decline to answer" }).click();
  await expect
    .poll(
      async () => (await readNodes(key)).find((node) => node.id === id)?.resolution?.reason ?? ""
    )
    .toContain("The architect decides this one.");
});

async function rowBoxes(page: Page): Promise<readonly (readonly [string, number, number])[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>('[role="treeitem"]')].map((each) => {
      const box = each.getBoundingClientRect();
      return [each.getAttribute("data-tree-row") ?? each.id, box.top, box.height] as const;
    })
  );
}

async function movedOnlyByNewRow(
  page: Page,
  before: readonly (readonly [string, number, number])[],
  shape: string
): Promise<void> {
  const after = await rowBoxes(page);
  const known = new Set(before.map(([id]) => id));
  const added = after.findIndex(([id]) => !known.has(id));
  expect(added, `${shape}: a new row stands in the tree`).toBeGreaterThan(-1);
  const [, top, height] = after[added] ?? ["", 0, 0];
  const next = after[added + 1];
  const room = next === undefined ? height : next[1] - top;
  const drawn = new Set(after.map(([id]) => id));
  const gone = before.filter(([id]) => !drawn.has(id)).map(([id]) => `${id} is no longer drawn`);
  const wrong = after.flatMap(([id, now, tall], index) => {
    const was = before.find(([each]) => each === id);
    if (was === undefined) return [];
    const wanted = index > added ? room : 0;
    const moved = Math.round((now - was[1]) * 10) / 10;
    const grew = Math.round((tall - was[2]) * 10) / 10;
    return [
      ...(Math.abs(moved - wanted) < 1 ? [] : [`${id} moved ${moved}, not ${wanted}`]),
      ...(Math.abs(grew) < 1 ? [] : [`${id} grew ${grew}`]),
    ];
  });
  expect(
    [...gone, ...wrong],
    `${shape}: no row moved or grew but by the room of the new row, ${room} px`
  ).toEqual([]);
  expect(room - height, `${shape}: the new row takes no more room than its own row`).toBeLessThan(
    12
  );
}

for (const [width, height] of [
  [800, 900],
  [390, 844],
] as const) {
  // SLOW(>=2s): one page load; the person asks back, then the session replies.
  test(`tree-ask-back-still at ${width} px: asking back and the reply move no row but by the new row's own height, and the label says asked back until the reply`, async ({
    page,
  }) => {
    const { id, key } = await seeded(page, `Ask back at ${width} px`, [
      "On leave",
      "After a pause",
    ]);
    for (let at = 0; at < 6; at += 1) {
      await comment(key, `dispatch://${key}`, `A row below the question, the ${at + 1} of them.`);
    }
    await page.setViewportSize({ height, width });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const question = rowOf(page, `ask/${id}`);
    const state = question.locator("[data-tree-label] [data-node-state]");
    await expect(state).toHaveAttribute("data-node-state", "unanswered");
    const waits = page.locator(`aside [data-tree-map="ask/${id}"] [role=img]`);
    await expect(waits, "Contents marks the question as waiting").toHaveCount(1);

    const back = "Does a pause mean five seconds?";
    await question.locator("[data-ask-answer]").fill(back);
    await page.waitForTimeout(300);
    const asked = await rowBoxes(page);
    await question.getByRole("button", { exact: true, name: "Ask back" }).click();
    await expect(page.locator('[data-tree-row^="comment/"]').filter({ hasText: back })).toHaveCount(
      1
    );
    await expect(state, "the label says the person asked back").toHaveAttribute(
      "data-node-state",
      "asked-back"
    );
    await expect(state).toHaveText(/Asked back$/u);
    await expect(waits, "Contents marks a question that waits for the agent").toHaveCount(0);
    await page.waitForTimeout(300);
    await movedOnlyByNewRow(page, asked, "asking back");

    const reply = "Five seconds after the last key.";
    const replied = await rowBoxes(page);
    const sent = await send(
      `/api/v1/issues/${key}/comments`,
      { ask_id: id, body: reply },
      "session"
    );
    expect(sent.ok, `the session's reply: ${await sent.clone().text()}`).toBe(true);
    await expect(
      page.locator('[data-tree-row^="comment/"]').filter({ hasText: reply })
    ).toHaveCount(1);
    await expect(state, "the label says open again").toHaveAttribute(
      "data-node-state",
      "unanswered"
    );
    await expect(waits, "Contents marks the question again").toHaveCount(1);
    await page.waitForTimeout(300);
    await movedOnlyByNewRow(page, replied, "the session's reply");
  });
}

const DEFINED = "row save";
const MEANING = "The moment Dispatch keeps the words a writer left in a row.";

interface Box {
  readonly top: number;
  readonly bottom: number;
}

interface ProbeState {
  readonly words: Box;
  readonly selection: Box | null;
  readonly scrollY: number;
  readonly scrollers: readonly string[];
}

function probeState(scope: Locator, wanted: string): Promise<ProbeState> {
  return scope.evaluate((root, text) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    let words = { bottom: Number.NaN, top: Number.NaN };
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const at = node.textContent?.indexOf(text) ?? -1;
      if (at < 0) continue;
      const range = document.createRange();
      range.setStart(node, at);
      range.setEnd(node, at + text.length);
      const { bottom, top } = range.getBoundingClientRect();
      words = { bottom, top };
      break;
    }
    const picked = window.getSelection();
    const selection =
      picked === null || picked.rangeCount === 0 || picked.isCollapsed
        ? null
        : (({ bottom, top }) => ({ bottom, top }))(picked.getRangeAt(0).getBoundingClientRect());
    const scrollers: string[] = [];
    for (let el: Element | null = root; el !== null; el = el.parentElement) {
      if (el.scrollHeight > el.clientHeight && el.scrollTop !== 0) {
        scrollers.push(
          `${el.tagName.toLowerCase()}.${String(el.className).slice(0, 40)}=${el.scrollTop}`
        );
      }
    }
    return { scrollY: window.scrollY, scrollers, selection, words };
  }, wanted);
}

async function scrollAround(scope: Locator, by: number): Promise<void> {
  await scope.evaluate((root, step) => {
    const top = () => root.getBoundingClientRect().top;
    const was = top();
    for (const sign of [1, -1]) {
      for (let el: Element | null = root.parentElement; el !== null; el = el.parentElement) {
        if (el.scrollHeight > el.clientHeight) el.scrollTop += sign * step;
        if (top() !== was) return;
      }
      window.scrollBy(0, sign * step);
      if (top() !== was) return;
    }
  }, by);
}

function selectionBox(page: Page): Promise<Box | null> {
  return page.evaluate(() => {
    const selection = window.getSelection();
    if (selection === null || selection.rangeCount === 0 || selection.isCollapsed) return null;
    const { bottom, top } = selection.getRangeAt(0).getBoundingClientRect();
    return { bottom, top };
  });
}

async function dragOver(page: Page, scope: Locator, words: string): Promise<void> {
  const ends = await scope.evaluate((root, wanted) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const at = node.textContent?.indexOf(wanted) ?? -1;
      if (at < 0) continue;
      const range = document.createRange();
      range.setStart(node, at);
      range.setEnd(node, at + wanted.length);
      const lines = [...range.getClientRects()];
      const first = lines[0];
      const last = lines.at(-1);
      if (first === undefined || last === undefined) break;
      return {
        end: { x: last.right - 1, y: (last.top + last.bottom) / 2 },
        start: { x: first.left + 1, y: (first.top + first.bottom) / 2 },
      };
    }
    throw new Error(`no drawn text under the scope holds ${JSON.stringify(wanted)}`);
  }, words);
  await page.mouse.move(ends.start.x, ends.start.y);
  await page.mouse.down();
  await page.mouse.move(ends.end.x, ends.end.y, { steps: 8 });
  await page.mouse.up();
}

for (const [width, height, touch] of [
  [1440, 900, false],
  [390, 844, true],
] as const) {
  test.describe(`${touch ? "with a finger" : "with a mouse"} at ${width} px`, () => {
    test.use({ hasTouch: touch, isMobile: touch });

    // SLOW(>=2s): one page load; words of the question selected and defined from its menu.
    test(`tree-ask-define at ${width} px: words selected in the question its row draws are defined from the question's menu, sent as the card sends them, and the definition opens at those words`, async ({
      page,
    }) => {
      await setModelRules([defineRule(DEFINED, MEANING, [])]);
      const { id, key } = await seeded(page, `Define in place at ${width} px`, [
        "On leave",
        "After a pause",
      ]);
      await page.setViewportSize({ height, width });
      const posted: unknown[] = [];
      page.on("request", (request) => {
        if (
          request.method() === "POST" &&
          new URL(request.url()).pathname === "/api/v2/definitions"
        ) {
          posted.push(request.postDataJSON());
        }
      });
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const question = rowOf(page, `ask/${id}`);
      const press = (target: Locator) => (touch ? target.tap() : target.click());
      await press(question.getByRole("radio", { name: /^On leave/ }));
      const words = question.getByText("When does a row save?");
      if (touch) {
        // A phone selects words with a long press, which Playwright cannot make: the range is set
        // as a long press leaves it, and the menu is then opened with a tap.
        await selectWords(words, DEFINED);
      } else {
        await dragOver(page, words, DEFINED);
      }
      await expect
        .poll(() => page.evaluate(() => window.getSelection()?.toString() ?? ""))
        .toBe(DEFINED);
      const probe = process.env.TREE_PROBE ?? "";
      const selected = await selectionBox(page);
      const before = await probeState(words, DEFINED);
      if (probe.endsWith("-scroll")) await scrollAround(words, 120);
      const moved = await probeState(words, DEFINED);
      await press(question.locator("[data-ask-menu-button]"));
      const item = page.locator('[data-ask-menu] [data-ask-menu-item="define"]');
      await expect(
        item,
        "the selection in the row counts as words of the question"
      ).toHaveAttribute("aria-disabled", "false");
      await press(item);
      const popover = page.locator("[data-define-popover]");
      await expect(popover).toContainText(MEANING);
      expect(posted, "what the card sends: the selected words and the ask").toEqual([
        { ask_id: id, words: [DEFINED] },
      ]);
      const shown = await popover.boundingBox();
      const after = await probeState(words, DEFINED);
      if (selected === null || shown === null) throw new Error("no selection or no popover box");
      const mark = probe.startsWith("fixed") ? after.words : selected;
      const below = shown.y - mark.bottom;
      const above = mark.top - (shown.y + shown.height);
      const ok = (below >= 0 && below <= 16) || (above >= 0 && above <= 16);
      if (process.env.TREE_PROBE_OUT) {
        appendFileSync(
          process.env.TREE_PROBE_OUT,
          `${JSON.stringify({ above, after, before, below, moved, ok, probe, repeat: test.info().repeatEachIndex, selected, shown, width })}\n`
        );
      }
      expect(
        ok,
        `the definition opens just under or just over the selected words, as on the card (${Math.round(below)} px under, ${Math.round(above)} px over)`
      ).toBe(true);
      expect(shown.x, "the definition stands in the page").toBeGreaterThanOrEqual(0);
      expect(shown.x + shown.width, "the definition stands in the page").toBeLessThanOrEqual(width);
    });
  });
}

// SLOW(>=2s): one page load; one Rewrite press, the rewrite run to its end, then a second's wait.
test("tree-ask-rewrite-once: one press of Rewrite in the question's menu sends one request, and the question is rewritten", async ({
  page,
}) => {
  const { id, key } = await seeded(page, "Rewrite once in place", ["On leave", "After a pause"]);
  await setModelRules([
    rewriteRule(
      await keptRewrite(id, (question) =>
        question.replace("When does a row save?", "At what moment does a row save?")
      )
    ),
  ]);
  const sent: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() === "POST" && path.startsWith(`/api/v2/asks/${id}/`)) sent.push(path);
  });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  await question.getByRole("radio", { name: /^On leave/ }).click();
  await question.locator("[data-ask-menu-button]").click();
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v2/asks/${id}/rewrites`
  );
  await page.locator('[data-ask-menu] [data-ask-menu-item="rewrite"]').click();
  expect((await answered).status()).toBe(202);
  await expect
    .poll(async () => (await askNow(id)).rewrite?.state, { timeout: 30_000 })
    .toBe("rewritten");
  await page.waitForTimeout(1_000);
  expect(sent, "one press, one request").toEqual([`/api/v2/asks/${id}/rewrites`]);
});
