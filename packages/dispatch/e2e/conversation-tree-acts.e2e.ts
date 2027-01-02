/** @stack real the person's acts in the Conversation outline keep their place: after Answer the
 *  focus stays on the answer while a session's proposals arrive under it, keys alone choose an
 *  option and send it, Ctrl+Z takes back the person's own post, Delete and Ctrl+Z open the
 *  person's own question and post again as they stood, no state word is cut seven levels down at
 *  800 and 390 px, a session's own title names its rows, the tree mode's views carry no margin,
 *  a tab pulled up the tab bar by an answer moves nothing under it, a row's open menu is
 *  drawn whole, takes a real pointer, is worked with the keys alone and closes under Search, a
 *  second press while the first write is out sends nothing, Retry of a tree that never loaded keeps
 *  the focus, and a post whose mention failed says so with Retry, as does a reply in an open thread
 *  of the Threads tab, on today's issue page and on the new one */

import { boxSession, setLiveSessions, setSessionSendStatus } from "./agents";
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  e2eAgentToken,
  requestApproval,
  retryCommentDelivery,
  userHeaders,
} from "./api";
import { afterPress, holdRequests } from "./held-press";
import { withIssuePage } from "./issue-page-option";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { stillFaults, takeFrames, watchRow } from "./tree-still";
import {
  FIELD_STATES,
  topOf,
  wordsPlace,
  writeUntilLines,
  writeUntilTwoLines,
} from "./tree-words-place";
import { asUser } from "./users";

const PROJECT = "ACTS";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const PERSON = "a-person-with-a-long-login-name";

const OPTIONS = ["The first way", "The second way", "The third way"] as const;

interface Written {
  readonly address: string;
  readonly revision: string;
}

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly state: string;
  readonly author?: readonly {
    readonly kind: string;
    readonly id: string;
    readonly origin?: { readonly session_title?: string };
  }[];
  readonly answer?: { readonly selected?: readonly string[]; readonly text?: string } | null;
  readonly failed_deliveries?: readonly { readonly target: string; readonly state: string }[];
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function ensureMadeProject(): Promise<void> {
  if (!made) {
    await createProject({ key: PROJECT, name: "Acts that keep their place" });
    made = true;
  }
}

async function newIssue(title: string): Promise<string> {
  await ensureMadeProject();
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

async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly nodes: readonly ReadNode[] }).nodes;
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function nodeRow(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

interface TabWrap {
  readonly rows: readonly (readonly string[])[];
  readonly short: number;
  readonly room: number;
  readonly pill: number;
  readonly secondTop: number;
  readonly secondHeight: number;
}

function tabWrap(bar: Locator): Promise<TabWrap> {
  return bar.evaluate((list) => {
    const tabs = [...list.querySelectorAll<HTMLElement>('[role="tab"]')].map((tab) => ({
      box: tab.getBoundingClientRect(),
      name: tab.getAttribute("aria-label") ?? (tab.textContent ?? "").trim(),
      tab,
    }));
    const rows: (typeof tabs)[] = [];
    for (const each of tabs) {
      const row = rows.at(-1);
      if (row !== undefined && Math.abs((row[0]?.box.top ?? 0) - each.box.top) < 1) row.push(each);
      else rows.push([each]);
    }
    const [first = [], second = []] = rows;
    const last = first.at(-1);
    const next = second[0];
    const gap = (first[1]?.box.left ?? 0) - (first[0]?.box.right ?? 0);
    const holder = list.parentElement ?? list;
    const style = getComputedStyle(holder);
    const right =
      holder.getBoundingClientRect().right -
      Number.parseFloat(style.paddingRight) -
      Number.parseFloat(style.borderRightWidth);
    const threads = tabs.find(({ name }) => /^Threads \d+$/.test(name))?.tab;
    const count = [...(threads?.querySelectorAll("*") ?? [])].find(
      (element) => element.childElementCount === 0 && /^\d+$/.test(element.textContent ?? "")
    );
    return {
      pill: count?.getBoundingClientRect().width ?? 0,
      rows: rows.map((row) => row.map(({ name }) => name)),
      room: last === undefined ? 0 : right - last.box.right,
      secondHeight: next?.box.height ?? 0,
      secondTop: (next?.box.top ?? 0) + window.scrollY,
      short:
        last === undefined
          ? 0
          : next === undefined
            ? last.box.right - right
            : last.box.right + gap + next.box.width - right,
    };
  });
}

async function cutWords(row: Locator): Promise<readonly string[]> {
  return row.evaluate((element) => {
    const fields = element.querySelector("[data-tree-fields]");
    if (fields === null) return ["the row draws no fields"];
    const right = Math.min(
      fields.getBoundingClientRect().right,
      element.getBoundingClientRect().right,
      document.documentElement.clientWidth
    );
    const unseen = (from: Element | null): boolean => {
      for (let each = from; each !== null && each !== element; each = each.parentElement) {
        const style = getComputedStyle(each);
        if (style.display === "none" || style.visibility === "hidden") return true;
        if (style.textOverflow === "ellipsis") return true;
        const tiny = Number.parseFloat(style.width) <= 1 && style.overflow === "hidden";
        if (style.position === "absolute" && tiny) return true;
      }
      return false;
    };
    const cut: string[] = [];
    const walker = document.createTreeWalker(fields, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const words = node.textContent?.trim() ?? "";
      if (words === "" || unseen(node.parentElement)) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      if ([...range.getClientRects()].some((box) => box.width > 0 && box.right > right + 0.5)) {
        cut.push(words);
      }
    }
    return cut;
  });
}

// SLOW(>=2s): one page load; a person answers by mouse while a session writes two proposals.
test("tree-answer-focus: after Answer the focus stays on the answer row, and the session's proposals arriving under it move nothing", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Answer and keep the place");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const id = await ask(key, `dispatch://${key}/comment/${post}`, "Which way first?", OPTIONS);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  await question.locator("label:has(> [data-ask-option])").filter({ hasText: OPTIONS[0] }).click();
  await expect(question.getByRole("radio", { name: OPTIONS[0] })).toBeChecked();
  const field = question.locator("[data-ask-answer]");
  await field.fill("The first, for now.");
  await question.locator("[data-ask-action]").click();
  const answer = rowOf(page, `ask/${id}/answer`);
  await expect(answer).toBeVisible();
  await expect(answer, "the answer row has the focus after Answer").toBeFocused();
  await expect(answer).toHaveAttribute("aria-selected", "true");
  const before = await topOf(answer);
  const under = `dispatch://${key}/ask/${id}`;
  const first = await propose(key, under, "Readers agree on the first way.");
  const second = await propose(key, under, "A reader that lags says so.");
  await expect(rowOf(page, nodeRow(first.address))).toBeVisible();
  await expect(rowOf(page, nodeRow(second.address))).toBeVisible();
  await page.waitForTimeout(300);
  expect(Math.abs((await topOf(answer)) - before), "the answer row did not move").toBeLessThan(1);
  await expect(answer, "the focus stays on the answer row").toBeFocused();
  const proposal = rowOf(page, nodeRow(first.address));
  await proposal.getByRole("button", { exact: true, name: "Accept" }).click();
  await expect(proposal).toHaveAttribute("data-tree-state", "settled");
  await expect(proposal, "Accept by mouse leaves the focus on its row").toBeFocused();
});

const DESCRIBED = [
  { description: "09:00 in my time zone, before the first build of the day", label: "Morning" },
  { description: "17:00 in my time zone, after the last build of the day", label: "Evening" },
] as const;

const SHAPES = [
  { option: DESCRIBED[1].label, shape: "an option only", words: "" },
  { option: undefined, shape: "words only", words: "Neither; at noon." },
  { option: DESCRIBED[0].label, shape: "an option and words", words: "The first, for now." },
] as const;

// SLOW(>=2s): one page load; three answers sent, one of each shape, while every frame is measured.
test("tree-answer-still: an open question draws its answer field at load, so pressing an option moves nothing, and its answer row takes the field's place at the same height, for an option only, words only, and both", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("An answer that keeps its place");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const ids: string[] = [];
  for (const { shape } of SHAPES) {
    const response = await send(
      `/api/v2/issues/${key}/asks`,
      {
        options: DESCRIBED,
        question: `When do we meet, for ${shape}?`,
        under: `dispatch://${key}/comment/${post}`,
      },
      "session"
    );
    expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
    ids.push(((await response.json()) as { readonly id: string }).id);
  }
  const after = await comment(key, `dispatch://${key}`, "A post after the questions.");
  await page.goto(`/issues/${key}/conversation?conversation=tree&threads=1`);
  const below = rowOf(page, `comment/${after}`);
  await expect(below).toBeVisible();
  for (const id of ids) {
    const field = rowOf(page, `ask/${id}`).locator("[data-ask-answer]");
    await expect(field, "the field is drawn before any press").toBeVisible();
    await expect(field, "the field takes no focus at load").not.toBeFocused();
  }
  await watchRow(page, `[data-tree-row="comment/${after}"]`);
  for (const [index, { option, shape, words }] of SHAPES.entries()) {
    const id = ids[index] ?? "";
    const question = rowOf(page, `ask/${id}`);
    const field = question.locator("[data-ask-answer]");
    await question.evaluate((element) => element.scrollIntoView({ block: "nearest" }));
    await page.waitForTimeout(100);
    const before = await topOf(below);
    await takeFrames(page);
    if (option !== undefined) {
      const line = question.locator("label:has(> [data-ask-option])").filter({ hasText: option });
      await expect(line, "the option's description stands on its line").toContainText(
        DESCRIBED.find((each) => each.label === option)?.description ?? ""
      );
      const label = line.locator("[data-ask-option-label]");
      const width = await label.evaluate((element) => element.getBoundingClientRect().width);
      await line.click();
      await expect(question.getByRole("radio", { name: option })).toBeChecked();
      expect(
        await label.evaluate((element) => element.getBoundingClientRect().width),
        `the chosen label keeps its width (${shape})`
      ).toBe(width);
      await page.keyboard.press("Enter");
    } else {
      await question.getByRole("radio", { name: "Other" }).click();
    }
    await expect(field).toBeFocused();
    await page.waitForTimeout(200);
    expect(
      Math.abs((await topOf(below)) - before),
      `starting the answer moved nothing (${shape})`
    ).toBeLessThan(1);
    if (words !== "") await field.fill(words);
    await field.press("Control+Enter");
    const answer = rowOf(page, `ask/${id}/answer`);
    await expect(answer).toBeVisible();
    const answerLine = answer.locator("[data-tree-answer-line]");
    for (const part of [option ?? "", words]) {
      if (part !== "") await expect(answerLine).toContainText(part);
    }
    await expect(field).toHaveCount(0);
    await page.waitForTimeout(300);
    expect(
      stillFaults(await takeFrames(page), before),
      `the row below stood still in every frame from the press until the answer row stood (${shape})`
    ).toEqual([]);
  }
});

/** The room between a question's answer field and what its row draws next: the line under the
 *  words where one is drawn, else the end of the row. */
async function roomUnderField(question: Locator): Promise<number> {
  return question.evaluate((row) => {
    const field = row.querySelector("[data-ask-answer]");
    const under = row.querySelector("[data-tree-fields]");
    if (field === null || under === null) throw new Error("the question draws no answer field");
    const line = under.getBoundingClientRect();
    const next = line.height > 0 ? line.top : row.getBoundingClientRect().bottom;
    return next - field.getBoundingClientRect().bottom;
  });
}

for (const { height, line, touch, width } of FIELD_STATES) {
  test.describe(`${touch ? "with a finger" : "with a mouse"} at ${width} px`, () => {
    test.use({ hasTouch: touch, viewport: { height, width } });

    // SLOW(>=2s): one page load; an answer started, grown, refused by the server and sent.
    test("tree-answer-place: the answer's field is one line high with no empty band under it, grows by one line, and keeps its words in their place when the server refuses them; sending them leaves the rows above and below where they stand", async ({
      page,
    }) => {
      await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
      const key = await newIssue(`An answer that stays put at ${width} px`);
      const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
      const id = await ask(key, `dispatch://${key}/comment/${post}`, "When do we meet?", OPTIONS);
      const later = await comment(key, `dispatch://${key}`, "A post after the question.");
      await ask(key, `dispatch://${key}/comment/${later}`, "And where do we meet?", OPTIONS);
      await page.route("**/api/v1/asks/*/answer", (route) =>
        route.fulfill({
          json: { code: "ASK_INPUT", error: "Dispatch refused the answer" },
          status: 400,
        })
      );
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const above = rowOf(page, `comment/${post}`);
      const question = rowOf(page, `ask/${id}`);
      const below = rowOf(page, `comment/${later}`);
      const field = question.locator("[data-ask-answer]");
      await expect(field).toBeVisible();
      await expect(below).toBeVisible();
      const drawn = await wordsPlace(field);
      const [aboveTop, belowTop] = [await topOf(above), await topOf(below)];
      expect(drawn, "the field is as high as one line of text").toMatchObject({
        height: line,
        line,
      });
      expect(
        await roomUnderField(question),
        "no empty band stands under the field: the Answer button keeps no line of its own"
      ).toBeLessThanOrEqual(12);

      await question.getByRole("radio", { name: "Other" }).click();
      await expect(field).toBeFocused();
      expect(await wordsPlace(field), "starting the answer moved the field").toEqual(drawn);
      expect(await topOf(below), "starting the answer moved the row below").toBe(belowTop);

      const words = await writeUntilTwoLines(field);
      const grown = { ...drawn, height: drawn.height + line };
      expect(await wordsPlace(field), "the field grew by one line, downwards").toEqual(grown);
      expect(await topOf(above), "the second line moved the row above").toBe(aboveTop);
      expect(await topOf(below), "the row below went down by one line").toBe(belowTop + line);

      await field.press("Control+Enter");
      await expect(question.getByRole("alert")).toContainText("Dispatch refused the answer");
      await expect(field).toHaveValue(words);
      expect(await wordsPlace(field), "the refusal moved the words").toEqual(grown);
      expect(await topOf(above), "the refusal moved the row above").toBe(aboveTop);
      expect(await topOf(below), "the refusal's own line moves the row below").toBe(
        belowTop + line + (touch ? 48 : 24)
      );

      await page.unroute("**/api/v1/asks/*/answer");
      await field.press("Control+Enter");
      const answer = rowOf(page, `ask/${id}/answer`).locator(".dispatch-markdown");
      await expect(answer).toHaveText(words);
      await expect(field).toHaveCount(0);
      expect((await wordsPlace(answer)).height, "the answer is as high as its field").toBe(
        grown.height
      );
      expect(await topOf(above), "sending moved the row above").toBe(aboveTop);
      expect(await topOf(below), "sending moved the row below").toBe(belowTop + line);
    });
  });
}

// SLOW(>=2s): one page load; the window is set so that the count's width decides whether a tab
// stands in the tab bar's first row, and every frame is measured.
test("tree-answer-tabs: an answer that takes the Threads count away leaves its room, so no tab moves between the tab bar's rows and nothing under the tab bar moves", async ({
  page,
}) => {
  await page.setViewportSize({ height: 600, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("A count that leaves the tab bar");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const id = await ask(key, `dispatch://${key}/comment/${post}`, "When do we meet?", OPTIONS);
  const after = await comment(key, `dispatch://${key}`, "A post after the question.");
  for (const later of ["A second post.", "A third post.", "A fourth post.", "A fifth post."]) {
    await comment(key, `dispatch://${key}`, later);
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree&threads=1`);
  const below = rowOf(page, `comment/${after}`);
  await expect(below).toBeVisible();
  const bar = page.getByRole("tablist", { name: "Issue detail" });
  await expect(bar.getByRole("tab", { name: "Threads 1" })).toBeVisible();
  const loaded = await tabWrap(bar);
  expect(loaded.rows[0], "the Threads tab stands in the tab bar's first row").toContain(
    "Threads 1"
  );
  let width = 800;
  let set = loaded;
  for (
    let step = 0;
    step < 6 && !((set.rows[1]?.length ?? 0) > 1 && set.short > 0 && set.short < set.pill);
    step += 1
  ) {
    width +=
      (set.rows[1]?.length ?? 0) > 1
        ? Math.round(set.short - set.pill / 2)
        : -Math.round(set.room + set.pill / 2);
    await page.setViewportSize({ height: 600, width });
    set = await tabWrap(bar);
  }
  const pulled = set.rows[1]?.[0] ?? "";
  expect(set.rows[0], `at ${width} px the Threads tab stands in the first row`).toContain(
    "Threads 1"
  );
  expect(set.short, `at ${width} px ${pulled} misses the first row`).toBeGreaterThan(0);
  expect(set.short, `by less than the count's width, ${set.pill} px`).toBeLessThan(set.pill);
  expect(
    set.rows[1]?.length ?? 0,
    `at ${width} px a tab stands after ${pulled} in the second row, so the row stays`
  ).toBeGreaterThan(1);
  const cut = Math.round(set.secondTop + set.secondHeight / 2);
  await page.evaluate((top) => window.scrollTo(0, top), cut);
  expect(
    await page.evaluate(() => window.scrollY),
    "the page scrolls to cut the tab bar's second row"
  ).toBe(cut);
  const question = rowOf(page, `ask/${id}`);
  const field = question.locator("[data-ask-answer]");
  await expect(field, "the field is on screen, so no press scrolls to it").toBeInViewport();
  const before = await topOf(below);
  await watchRow(page, `[data-tree-row="comment/${after}"]`);
  await question.getByRole("radio", { name: "Other" }).click();
  await expect(field).toBeFocused();
  await field.fill("Neither; at noon.");
  await field.press("Control+Enter");
  await expect(rowOf(page, `ask/${id}/answer`)).toBeVisible();
  await expect(bar.getByRole("tab", { exact: true, name: "Threads" })).toBeVisible();
  await expect(field).toHaveCount(0);
  await page.waitForTimeout(300);
  expect(
    (await tabWrap(bar)).rows,
    `the count's room stayed, so ${pulled} stays in the second row`
  ).toEqual(set.rows.map((row) => row.map((name) => (name === "Threads 1" ? "Threads" : name))));
  expect(
    stillFaults(await takeFrames(page), before),
    "the row below stood still in every frame from the press until the answer row stood"
  ).toEqual([]);
});

// SLOW(>=2s): one page load, answered with keys only.
test("tree-keys-option: keys alone answer as in the Inbox: a digit chooses an option, the arrows move the choice, Enter puts the caret in the field and Ctrl+Enter sends; the views in tree mode carry no margin", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Choose by keys alone");
  const post = await comment(key, `dispatch://${key}`, "A queue that keeps its order.");
  const id = await ask(
    key,
    `dispatch://${key}/comment/${post}`,
    "Which way should it keep?",
    OPTIONS
  );
  for (const view of ["spec", "verification", "decisions"]) {
    await page.goto(`/issues/${key}/${view}?conversation=tree`);
    await expect(page.locator(`#issue-${view}-panel`)).toBeVisible();
    await expect(
      page.getByText(/^Review \(\d+\)$/),
      `the ${view} view in tree mode has no margin drawer`
    ).toHaveCount(0);
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  await expect(question).toBeFocused();
  const radio = (name: string) => question.getByRole("radio", { name });
  await page.keyboard.press("2");
  await expect(radio(OPTIONS[1]), "2 chooses the second option").toBeFocused();
  await expect(radio(OPTIONS[1])).toBeChecked();
  await page.keyboard.press("ArrowUp");
  await expect(radio(OPTIONS[0])).toBeFocused();
  await expect(radio(OPTIONS[0])).toBeChecked();
  await expect(question, "the arrows stay in the question").toHaveAttribute(
    "aria-selected",
    "true"
  );
  await page.keyboard.press("Enter");
  const field = question.locator("[data-ask-answer]");
  await expect(field, "Enter on the chosen option puts the caret in the field").toBeFocused();
  await page.emulateMedia({ forcedColors: "active" });
  const button = await question
    .locator("[data-ask-action]")
    .evaluate((element) => element.getBoundingClientRect().toJSON() as DOMRect);
  const frame = await field.evaluate((element) => {
    const { outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(element);
    const width = Number.parseFloat(outlineWidth);
    const out = Number.parseFloat(outlineOffset) + width;
    const box = element.getBoundingClientRect();
    const around = getComputedStyle(element.parentElement as Element).outlineStyle;
    return {
      around,
      box: {
        bottom: box.bottom + out,
        left: box.left - out,
        right: box.right + out,
        top: box.top - out,
      },
      style: outlineStyle,
      width,
    };
  });
  expect(frame, "in forced colours the field has a focus frame of one colour").toMatchObject({
    around: "none",
    style: "solid",
    width: 2,
  });
  const overlaps =
    frame.box.left < button.right &&
    button.left < frame.box.right &&
    frame.box.top < button.bottom &&
    button.top < frame.box.bottom;
  expect(overlaps, "the frame runs into no part of the Answer button").toBe(false);
  await page.emulateMedia({ forcedColors: null });
  await page.keyboard.press("Control+Enter");
  await expect
    .poll(
      async () =>
        (await readNodes(key)).find((node) => node.kind === "ask" && node.id === id)?.answer
          ?.selected ?? [],
      { message: "the stored answer chose the first option" }
    )
    .toEqual([OPTIONS[0]]);
});

// SLOW(>=2s): one page load; the person writes a post, a session writes under it, Ctrl+Z.
test("tree-undo-post: Ctrl+Z takes back the person's own post even with a session's proposals under it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Take back a post");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const words = "A post the person takes back.";
  await expect(page.getByRole("textbox", { name: "Row words" })).toBeFocused();
  await page.keyboard.type(words);
  await page.keyboard.press("Escape");
  let post = "";
  await expect
    .poll(async () => {
      post = (await readNodes(key)).find((node) => node.kind === "comment")?.id ?? "";
      return post;
    })
    .not.toBe("");
  const postRow = rowOf(page, `comment/${post}`);
  await expect(postRow).toBeVisible();
  const under = `dispatch://${key}/comment/${post}`;
  const first = await propose(key, under, "The post holds a first requirement.");
  const second = await propose(key, under, "The post holds a second requirement.");
  await expect(rowOf(page, nodeRow(second.address))).toBeVisible();
  await expect(postRow, "the saved post keeps the focus while proposals arrive").toBeFocused();
  await page.keyboard.press("Control+z");
  await expect(postRow, "the post is taken back").toHaveAttribute("data-tree-state", "deleted");
  await expect(rowOf(page, nodeRow(first.address))).toBeVisible();
  await expect
    .poll(async () => (await readNodes(key)).find((node) => node.id === post)?.state)
    .toBe("deleted");
});

// SLOW(>=2s): one page load; the person writes a post after another, then takes it back by Ctrl+Z.
test("tree-undo-focus: after Ctrl+Z takes back a post with nothing under it, the focus stays in the tree and the keys still work", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Keys after a take back");
  const kept = await comment(key, `dispatch://${key}`, "A post that stays.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const keptRow = rowOf(page, `comment/${kept}`);
  await expect(keptRow).toBeFocused();
  await page.keyboard.press("Enter");
  const field = page.getByRole("textbox", { name: "Row words" });
  await expect(field).toBeFocused();
  await page.keyboard.type("A post taken back at once.");
  await page.keyboard.press("Escape");
  let post = "";
  await expect
    .poll(async () => {
      post =
        (await readNodes(key)).find((node) => node.id !== kept && node.kind === "comment")?.id ??
        "";
      return post;
    })
    .not.toBe("");
  const postRow = rowOf(page, `comment/${post}`);
  await expect(postRow).toBeFocused();
  await page.keyboard.press("Control+z");
  await expect
    .poll(async () => (await readNodes(key)).find((node) => node.id === post)?.state ?? "gone")
    .not.toBe("live");
  const focused = () =>
    page.evaluate(() => {
      const active = document.activeElement;
      return active?.getAttribute("data-tree-row") ?? active?.tagName ?? "";
    });
  await expect.poll(focused, { message: "the focus stays on a row of the tree" }).not.toBe("BODY");
  await expect.poll(focused).toMatch(/^comment\//);
  await page.keyboard.press("Home");
  await expect(keptRow, "the keys still move in the tree").toBeFocused();
});

interface StoredAsk {
  readonly id: string;
  readonly state: string;
  readonly [field: string]: unknown;
}

async function storedAsks(key: string): Promise<readonly StoredAsk[]> {
  const response = await fetch(new URL(`/api/v1/issues/${key}/asks`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the asks of ${key}: ${await response.clone().text()}`).toBe(200);
  return (await response.json()) as readonly StoredAsk[];
}

async function storedComment(id: string): Promise<Record<string, unknown>> {
  const response = await fetch(new URL(`/api/v1/comments/${id}`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the comment ${id}: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly comment: Record<string, unknown> }).comment;
}

const asked = (ask: StoredAsk) => ({
  asked_of: ask.asked_of,
  author: ask.author,
  kind: ask.kind,
  multiple: ask.multiple,
  options: (
    ask.options as readonly { readonly label: string; readonly description?: string }[]
  ).map(({ description, label }) => ({ description, label })),
  question: ask.question,
  urgency: ask.urgency,
});

const posted = (comment: Record<string, unknown>) => ({
  author: comment.author,
  body: comment.body,
  mentions: (
    comment.mentions as readonly { readonly delivery: string; readonly target: string }[]
  ).map(({ delivery, target }) => ({ delivery, target })),
});

async function deleteThenUndo(page: Page, row: Locator): Promise<void> {
  await row.locator("[data-tree-bullet]").click();
  await page.locator('[data-tree-menu-act="delete"]').click();
  await expect
    .poll(() =>
      row.evaluateAll((rows) =>
        rows[0] === undefined ? "gone" : rows[0].getAttribute("data-tree-state")
      )
    )
    .toMatch(/^(deleted|gone)$/);
  await page.keyboard.press("Control+z");
}

interface PostEvent {
  readonly type: string;
  readonly payload: {
    readonly body?: string;
    readonly mentions?: readonly { readonly target: string }[];
  };
}

const WORDS_EVENTS = ["comment.created", "comment.edited"];

async function postEvents(key: string): Promise<readonly object[]> {
  const response = await fetch(new URL(`/api/v1/issues/${key}/events?limit=50`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the issue's events: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as readonly PostEvent[])
    .filter((each) => WORDS_EVENTS.includes(each.type))
    .map(({ payload, type }) => ({
      body: payload.body,
      told: (payload.mentions ?? []).map((mention) => mention.target),
      type,
    }));
}

// SLOW(>=11s): eleven real seconds without a key, then a reload.
test("tree-whole-post: a post that names a session and is broken off for more than ten seconds, and by a reload, reaches the session once and whole", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1200 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("A reply with a pause in the middle");
  const post = await comment(key, `dispatch://${key}`, "The build is ready.");
  const seeded = { body: "The build is ready.", told: [], type: "comment.created" };
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await rowOf(page, `comment/${post}`).focus();
  await page.keyboard.press("Enter");
  const field = page.locator("[data-tree-line] textarea");
  await expect(field).toBeFocused();
  await page.keyboard.type("@Architect");
  await expect(page.getByRole("option", { name: /^Architect\b/u }).first()).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(field, "Enter took the session from the list").toHaveValue(
    /^\[@Architect\]\(dispatch:\/\/\S+\)$/u
  );
  await page.keyboard.type(" Ship it only");
  const half = await field.inputValue();
  await page.waitForTimeout(11_000);
  expect(await postEvents(key), "the pause sent half of the post").toEqual([seeded]);

  await page.reload();
  await expect(field, "the words are still there after the reload").toHaveValue(half);
  await expect(field).toBeFocused();
  await page.keyboard.type(" if the gate holds.");
  await page.keyboard.press("Enter");
  await expect
    .poll(() => postEvents(key))
    .toEqual([
      seeded,
      {
        body: `${half} if the gate holds.`,
        told: [`session:${sessionIds.planner}`],
        type: "comment.created",
      },
    ]);
});

// SLOW(>=2s): one page load; the person deletes their own question and post from the menu, then Ctrl+Z each.
test("tree-remake: Delete and Ctrl+Z open the person's own question and post again with every field they held, at their place", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1200 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Delete and put back");
  const post = await comment(key, `dispatch://${key}`, "A post that holds a question.");
  const under = `dispatch://${key}/comment/${post}`;
  const askResponse = await send(
    `/api/v2/issues/${key}/asks`,
    {
      asked_of: "bob",
      kind: "question",
      multiple: true,
      options: [
        { description: "Leaves the outline room.", label: "A narrow column" },
        { label: "A quarter of the screen" },
      ],
      question: "How wide should the map be?",
      under,
      urgency: "high",
    },
    "alice"
  );
  expect(askResponse.status, `the person's ask: ${await askResponse.clone().text()}`).toBe(201);
  const question = ((await askResponse.json()) as { readonly id: string }).id;
  const replyResponse = await send(
    `/api/v2/issues/${key}/comments`,
    {
      after: `dispatch://${key}/ask/${question}`,
      body: "The planner should read this before the morning run.",
      delivery: "btw",
      mentions: [{ target: `session:${sessionIds.planner}` }],
      under,
    },
    "alice"
  );
  expect(replyResponse.status, `the person's reply: ${await replyResponse.clone().text()}`).toBe(
    201
  );
  const reply = ((await replyResponse.json()) as { readonly id: string }).id;
  const before = asked((await storedAsks(key)).find((each) => each.id === question) as StoredAsk);
  const beforeReply = posted(await storedComment(reply));
  expect(beforeReply.mentions, "the post holds its mention with its delivery").toEqual([
    { delivery: "btw", target: `session:${sessionIds.planner}` },
  ]);

  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${reply}`)).toBeVisible();

  await deleteThenUndo(page, rowOf(page, `ask/${question}`));
  let again: StoredAsk | undefined;
  await expect
    .poll(
      async () => {
        again = (await storedAsks(key)).find(
          (each) => each.id !== question && each.state === "open"
        );
        return again === undefined ? undefined : asked(again);
      },
      { message: "the question opened again holds every field it held" }
    )
    .toEqual(before);
  await expect(
    rowOf(page, `ask/${again?.id}`),
    "the page places the reply after the question it shows"
  ).toBeVisible();

  await deleteThenUndo(page, rowOf(page, `comment/${reply}`));
  let replyAgain = "";
  await expect
    .poll(async () => {
      replyAgain =
        (await readNodes(key)).find(
          (node) =>
            node.kind === "comment" &&
            node.id !== post &&
            node.id !== reply &&
            node.state === "live"
        )?.id ?? "";
      return replyAgain;
    })
    .not.toBe("");
  await expect
    .poll(async () => posted(await storedComment(replyAgain)), {
      message: "the post written again holds its mention",
    })
    .toEqual(beforeReply);

  const order = (await readNodes(key))
    .filter((node) => node.id !== question && node.id !== reply)
    .map((node) => `${node.kind}/${node.id}`);
  expect(order, "each stands where the deleted one stood").toEqual([
    `comment/${post}`,
    `ask/${again?.id}`,
    `comment/${replyAgain}`,
  ]);
});

const HEADER_SHAPES = [
  { login: PERSON, shape: "the status line already wraps" },
  { login: "a-person-with-a-name", shape: "the approval actions just fill the status line" },
] as const;

for (const { login, shape } of HEADER_SHAPES) {
  test.describe(`assigned to ${login}`, () => {
    test.use({ signedIn: login });

    // SLOW(>=2s): thirty posts so the page can scroll, one page load at 800 px, a session's approval request, then Approve.
    test(`tree-header-still: at 800 px the tree stays where it is when ${shape}, both when an approval request arrives and when the person approves`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width: 800 });
      await page.goto("/");
      await ensureMadeProject();
      const issue = await createIssue({
        assignee: login,
        project: PROJECT,
        spec: "The plan.",
        title: "Approve while open",
      });
      const posts: string[] = [];
      for (let index = 1; index <= 30; index += 1) {
        posts.push(await comment(issue.key, `dispatch://${issue.key}`, `Post number ${index}.`));
      }
      await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
      const row = rowOf(page, `comment/${posts[0]}`);
      await expect(row).toBeVisible();
      await page.evaluate(() => window.scrollTo(0, 0));
      await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
      await page.waitForTimeout(300);
      const state = page.getByTestId("issue-state");
      const heights = () =>
        page.evaluate(() =>
          [...document.querySelectorAll('[data-testid^="issue-state"]')]
            .map(
              (each) =>
                `${each.getAttribute("data-testid")}:${Math.round(each.getBoundingClientRect().height)}`
            )
            .join(" ")
        );
      const before = await topOf(row);
      const first = await heights();
      await requestApproval(
        issue.primary_artifact_id,
        {},
        {
          actor: {
            id: sessionIds.planner,
            kind: "session",
            origin: { session_title: "Architect" },
          },
          as: "agent",
        }
      );
      await expect(page.getByTestId("issue-whose-turn")).toBeVisible();
      await expect(
        state.getByRole("button", { exact: true, name: "Request changes" })
      ).toBeVisible();
      await page.waitForTimeout(300);
      const asked = await heights();
      expect(
        Math.abs((await topOf(row)) - before),
        `the request moved nothing under the header (${first} -> ${asked})`
      ).toBeLessThan(1);
      await state.getByRole("button", { exact: true, name: "Approve" }).click();
      await expect(state.getByRole("button", { name: "Approved v1" })).toBeVisible();
      await expect(page.getByTestId("issue-whose-turn")).toHaveCount(0);
      await page.waitForTimeout(300);
      expect(
        Math.abs((await topOf(row)) - before),
        `Approve moved nothing under the header (${asked} -> ${await heights()})`
      ).toBeLessThan(1);
    });
  });
}

const DEPTHS = [
  { height: 900, title: "Seven levels at a desk", width: 800 },
  { height: 844, title: "Seven levels on a phone", width: 390 },
] as const;

test.describe("signed in with a long login", () => {
  test.use({ signedIn: PERSON });

  // SLOW(>=2s): two widths, each an issue seven levels deep and a page load.
  test("tree-depth-words: seven levels down, no state word and no kind word is cut, at 800 and 390 px", async ({
    page,
  }) => {
    await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect of the deep log" }]);
    for (const size of DEPTHS) {
      await test.step(`${size.width} px`, async () => {
        await page.setViewportSize({ height: size.height, width: size.width });
        const key = await newIssue(size.title);
        let under = `dispatch://${key}`;
        for (let level = 1; level <= 6; level += 1) {
          under = `dispatch://${key}/comment/${await comment(key, under, `Level ${level}.`)}`;
        }
        const proposed = await propose(key, under, "This one waits.");
        const accepted = await propose(key, under, "This one is accepted.");
        await operate(key, { node: accepted.address, op: "settle" }, PERSON);
        const rejected = await propose(key, under, "This one is rejected by a long name.");
        await operate(key, { node: rejected.address, op: "delete" }, PERSON);
        const onPage = await propose(key, under, "This one is rejected on the page.");
        const open = await ask(key, under, "Is this one open?", []);
        const closed = await ask(key, under, "Is this one closed?", []);
        const resolved = await send(
          `/api/v1/asks/${closed}/resolve`,
          { kind: "resolved", reason: "Answered elsewhere." },
          "session"
        );
        expect(resolved.ok, `the session closes its ask: ${await resolved.clone().text()}`).toBe(
          true
        );
        const gone = await comment(key, under, "A post deleted at once.");
        await comment(key, `dispatch://${key}/comment/${gone}`, "A reply that keeps it drawn.");
        const deleted = await fetch(new URL(`/api/v2/comments/${gone}`, baseUrl), {
          body: "{}",
          headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
          method: "DELETE",
        });
        expect(deleted.ok, `the person deletes the post: ${await deleted.clone().text()}`).toBe(
          true
        );
        await page.goto(`/issues/${key}/conversation?conversation=tree`);
        const pageRow = rowOf(page, nodeRow(onPage.address));
        await pageRow.getByRole("button", { exact: true, name: "Reject" }).click();
        await expect(pageRow).toHaveAttribute("data-tree-state", "rejected");
        await expect(pageRow.locator('[data-tree-label] [data-node-state="rejected"]')).toHaveText(
          "Rejected"
        );
        const rows: Record<string, Locator> = {
          accepted: rowOf(page, nodeRow(accepted.address)),
          closed: rowOf(page, `ask/${closed}`),
          deleted: rowOf(page, `comment/${gone}`),
          open: rowOf(page, `ask/${open}`),
          "page-rejected": pageRow,
          proposed: rowOf(page, nodeRow(proposed.address)),
          rejected: rowOf(page, nodeRow(rejected.address)),
        };
        await expect(rows.deleted ?? pageRow).toHaveAttribute("data-tree-state", "deleted");
        const soft = expect.configure({ soft: true });
        for (const [name, row] of Object.entries(rows)) {
          await expect(row, `${name} is drawn`).toBeVisible();
          await soft(row, `${name} stands seven levels down`).toHaveAttribute("aria-level", "7");
          await soft
            .poll(() => cutWords(row), { message: `${name}: nothing in its lines is cut` })
            .toEqual([]);
        }
      });
    }
  });
});

// SLOW(>=2s): one page load with no agent registry.
test("tree-origin-title: a session's own title on its write names its row in the row's menu when no registry knows it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1280 });
  await setLiveSessions([]);
  const key = await newIssue("A title the writer brings");
  const title = "Architect who names itself";
  const post = await comment(key, `dispatch://${key}`, "A post for the session to answer.");
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({
      actor: { ...SESSION, origin: { session_title: title } },
      body: "A reply that carries its writer's title.",
      under: `dispatch://${key}/comment/${post}`,
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `the session's reply: ${await response.clone().text()}`).toBe(true);
  const reply = ((await response.json()) as { readonly id: string }).id;
  const stored = (await readNodes(key)).find((node) => node.id === reply);
  expect(stored?.author?.[0]?.origin?.session_title, "the read keeps the writer's title").toBe(
    title
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await rowOf(page, `comment/${reply}`).locator("[data-tree-bullet]").click();
  const head = page.locator("[data-tree-menu-head]");
  await expect(head, "the menu names the session by the title its write carried").toContainText(
    title
  );
  await expect(head).not.toContainText("An agent");
});

// SLOW(>=2s): one page load at 1440 px with a mouse; the bullet menu of a post that holds a proposal.
test("tree-menu-whole: a row's open menu is drawn whole over the rows below it, and a real pointer reaches each item", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("A menu drawn whole");
  const post = await comment(key, `dispatch://${key}`, "A post that holds a proposal.");
  const proposal = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "The store keeps one order."
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, nodeRow(proposal.address))).toBeVisible();
  const row = rowOf(page, `comment/${post}`);
  await row.locator("[data-tree-bullet]").click();
  const menu = page.locator("[data-tree-menu]");
  await expect(menu).toBeVisible();
  const items = menu.getByRole("menuitem");
  expect(await items.count(), "the menu offers its acts").toBeGreaterThanOrEqual(3);
  const hidden = await menu.evaluate((element) =>
    [...element.querySelectorAll<HTMLElement>('[role="menuitem"]')].flatMap((item) => {
      const box = item.getBoundingClientRect();
      const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
      return hit !== null && item.contains(hit) ? [] : [item.textContent ?? ""];
    })
  );
  expect(hidden, "no item of the open menu is covered or cut").toEqual([]);
  await items.last().hover();
  await items.last().click();
  await expect(menu).toHaveCount(0);
  await expect(page.locator("[data-tree-crumbs]"), "Zoom in, the last item, ran").toBeVisible();
});

// SLOW(>=2s): one page load; a row's menu opened seven times and worked with the keys.
test("tree-menu-keys: in a row's open menu the arrows, Home, End and a first letter move the focus, Escape, Tab and Shift+Tab give it back to the row, a second press on the bullet closes it the same way, and an act keeps the focus where the act puts it", async ({
  page,
}) => {
  const key = await newIssue("A menu worked with the keys");
  const post = await comment(key, `dispatch://${key}`, "A post with a menu.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, `comment/${post}`);
  const menu = page.locator("[data-tree-menu]");
  const act = (name: string) => menu.locator(`[data-tree-menu-act="${name}"]`);
  const items = menu.getByRole("menuitem");
  const open = async () => {
    await row.locator("[data-tree-bullet]").click();
    await expect(items.first(), "the menu opens on its first act").toBeFocused();
  };

  await open();
  await items.last().hover();
  await expect(items.first(), "the pointer over an act moves no focus").toBeFocused();
  await page.keyboard.press("End");
  await expect(items.last(), "End").toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(items.first(), "ArrowDown on the last act").toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(items.last(), "ArrowUp on the first act").toBeFocused();
  await page.keyboard.press("Home");
  await expect(items.first(), "Home").toBeFocused();
  await page.keyboard.press("e");
  await expect(act("edit"), "the first letter of Edit").toBeFocused();

  for (const close of ["Escape", "Tab", "Shift+Tab"]) {
    if ((await menu.count()) === 0) await open();
    await page.keyboard.press(close);
    await expect(menu, `${close} closes the menu`).toHaveCount(0);
    await expect(row, `${close} gives the row the focus`).toBeFocused();
  }

  await open();
  await row.locator("[data-tree-bullet]").click();
  await expect(menu, "a second press on the bullet closes the menu").toHaveCount(0);
  await expect(row, "a second press on the bullet gives the row the focus").toBeFocused();

  for (const name of ["beside", "write"]) {
    await open();
    await act(name).focus();
    await page.keyboard.press("Enter");
    await expect(menu, `${name} closes the menu`).toHaveCount(0);
    const field = page.locator("[data-tree-line]").getByRole("textbox", { name: "Row words" });
    await expect(field, `${name} opens a row with the caret in it`).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page.locator("[data-tree-line]")).toHaveCount(0);
  }
});

// SLOW(>=2s): one page load; a row's menu opened three times, and Search opened over it.
test("tree-menu-leaves: Search opened over a row's menu closes the menu, and Escape then closes Search and gives the row the focus; a press on another row's bullet opens that row's menu with the focus in it; a right click on the bullet closes its menu", async ({
  page,
}) => {
  const key = await newIssue("A menu that other things open over");
  const above = await comment(key, `dispatch://${key}`, "The post above it.");
  const below = await comment(key, `dispatch://${key}`, "The post whose menu is open.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, `comment/${below}`);
  const other = rowOf(page, `comment/${above}`);
  const menus = page.locator("[data-tree-menu]");
  const firstItem = menus.getByRole("menuitem").first();

  await row.locator("[data-tree-bullet]").click();
  await expect(firstItem).toBeFocused();
  await page.keyboard.press("ControlOrMeta+k");
  const search = page.getByRole("dialog", { name: "Search" });
  await expect(search.getByRole("combobox"), "Search has the focus").toBeFocused();
  await expect(menus, "the menu closes under Search").toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(search, "one Escape closes Search").toHaveCount(0);
  await expect(row, "the row has the focus again").toBeFocused();

  await row.locator("[data-tree-bullet]").click();
  await expect(firstItem).toBeFocused();
  await other.locator("[data-tree-bullet]").click();
  await expect(menus, "one menu is open").toHaveCount(1);
  await expect(other.locator("[data-tree-bullet]")).toHaveAttribute("aria-expanded", "true");
  await page.evaluate(() => new Promise(requestAnimationFrame));
  await expect(firstItem, "the other row's menu keeps the focus").toBeFocused();

  await other.locator("[data-tree-bullet]").click({ button: "right" });
  await expect(menus, "a right click on the bullet closes its menu").toHaveCount(0);
});

const MANY = ["Waiting on me first", "Waiting on the reader", "Waiting on the build"] as const;

async function brokenWords(line: Locator): Promise<readonly string[]> {
  return line.evaluate((element) => {
    const walk = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    const broken: string[] = [];
    while (walk.nextNode() !== null) {
      const node = walk.currentNode;
      const words = node.textContent ?? "";
      const owner = node.parentElement;
      const where =
        owner === null
          ? "?"
          : `${owner.tagName.toLowerCase()}${owner.className === "" ? "" : `.${String(owner.className).split(" ").join(".")}`}`;
      for (const found of words.matchAll(/\S+/gu)) {
        const at = found.index;
        const range = document.createRange();
        range.setStart(node, at);
        range.setEnd(node, at + found[0].length);
        const tops = new Set(
          [...range.getClientRects()]
            .filter((box) => box.width > 0.5)
            .map((box) => Math.round(box.top))
        );
        if (tops.size > 1) broken.push(`${found[0]} in ${where}`);
      }
    }
    return broken;
  });
}

// SLOW(>=2s): two widths, each a page load with an answer that chose three options and wrote a note.
test("tree-answer-words: no word of an answer that chose three options and wrote a note is drawn in two pieces", async ({
  page,
}) => {
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("An answer whose words stay whole");
  const post = await comment(key, `dispatch://${key}`, "A queue that keeps its order.");
  const asked = await send(
    `/api/v2/issues/${key}/asks`,
    {
      multiple: true,
      options: MANY.map((label) => ({ label })),
      question: "What are we waiting for?",
      under: `dispatch://${key}/comment/${post}`,
    },
    "session"
  );
  expect(asked.status, `the ask: ${await asked.clone().text()}`).toBe(201);
  const id = ((await asked.json()) as { readonly id: string }).id;
  const answered = await send(
    `/api/v1/asks/${id}/answer`,
    {
      expected_edited_at: null,
      selected: [...MANY],
      text: "Waiting on me first, then the reader.",
    },
    "alice"
  );
  expect(answered.status, `the answer: ${await answered.clone().text()}`).toBe(200);
  for (const width of [800, 390]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const answer = rowOf(page, `ask/${id}/answer`);
    await expect(answer).toBeVisible();
    const line = answer.locator("[data-tree-answer-line]");
    await expect(line).toContainText("Waiting on me first");
    expect(await brokenWords(line), `${width} px: words drawn in two pieces`).toEqual([]);
  }
  const answer = rowOf(page, `ask/${id}/answer`).locator("[data-tree-answer-line]");
  const broken: string[] = [];
  for (let width = 380; width <= 1440; width += 6) {
    await page.setViewportSize({ height: 900, width });
    const words = await brokenWords(answer);
    if (words.length > 0) broken.push(`${width} px: ${words.join(" ")}`);
  }
  expect(broken, "widths where a word of the note is drawn in two pieces").toEqual([]);
});

// SLOW(>=2s): one page load; a move by key and Accept by mouse, each pressed twice on a held write.
test("tree-second-press: Shift+Tab by key and Accept by mouse, pressed again while the write is out, send nothing more and leave the focus on the row", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("One press, one write");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const id = await ask(key, `dispatch://${key}/comment/${post}`, "Which way first?", OPTIONS);
  const answered = await send(
    `/api/v1/asks/${id}/answer`,
    { expected_edited_at: null, selected: [], text: "The first, for now." },
    "alice"
  );
  expect(answered.ok, `an answer: ${await answered.clone().text()}`).toBe(true);
  const rule = await propose(key, `dispatch://${key}/ask/${id}`, "Readers agree on one way.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, nodeRow(rule.address));
  await row.click();
  await expect(row).toHaveAttribute("aria-selected", "true");
  const writes = new RegExp(`/api/v2/issues/${key}/node-operations$`);

  const moving = await holdRequests(page, "POST", writes);
  await page.keyboard.press("Shift+Tab");
  await expect.poll(() => moving.count()).toBe(1);
  await page.keyboard.press("Shift+Tab");
  await afterPress(page);
  await expect(row, "a second Shift+Tab stays in the tree").toBeFocused();
  expect(moving.count(), "one move is sent").toBe(1);
  await moving.release();
  await expect(row).toHaveAttribute("aria-level", "2");
  await expect(row).toBeFocused();

  const accepting = await holdRequests(page, "POST", writes);
  const accept = row.locator('[data-tree-act="accept"]');
  await accept.click();
  await expect(accept).toHaveText("Accepting…");
  await expect(accept).toHaveAttribute("aria-disabled", "true");
  await expect(row, "the first press leaves the focus on the row").toBeFocused();
  const box = await accept.boundingBox();
  if (box === null) throw new Error("Accept is not drawn");
  await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
  await afterPress(page);
  await expect(row, "the second press leaves the focus on the row").toBeFocused();
  expect(accepting.count(), "one acceptance is sent").toBe(1);
  await accepting.release();
  await expect(row).toHaveAttribute("data-tree-state", "settled");
  await expect(row, "the accepted row keeps the focus").toBeFocused();
});

// SLOW(>=2s): wait for two reads of the tree to fail with their retries, then for one that answers.
test("tree-first-read: Retry of a tree that never loaded keeps the focus, says Retrying… and reads once for two presses, also after a second failure, and the tree it brings leaves the focus on the page", async ({
  page,
}) => {
  const key = await newIssue("A tree that loads late");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  let answers = false;
  let reads = 0;
  let gate: Promise<void> | undefined;
  await page.route(
    ({ pathname }) => pathname === `/api/v2/issues/${key}/tree`,
    async (route) => {
      reads += 1;
      const answered = answers;
      await gate;
      await (answered
        ? route.fallback()
        : route.fulfill({ json: { code: "FAILED", error: "no tree" }, status: 503 }));
    }
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const failed = page.getByRole("alert").filter({ hasText: "The tree could not be read." });
  const retry = failed.getByRole("button");
  await expect(retry).toHaveText("Retry");
  for (const next of [false, true]) {
    answers = next;
    const held = Promise.withResolvers<void>();
    gate = held.promise;
    const before = reads;
    await retry.focus();
    await page.keyboard.press("Enter");
    await expect(retry).toHaveText("Retrying…");
    await expect(retry).toHaveAttribute("aria-disabled", "true");
    await page.keyboard.press("Enter");
    await afterPress(page);
    expect(reads, "two presses read once").toBe(before + 1);
    await expect(retry, "the pressed Retry keeps the focus").toBeFocused();
    gate = undefined;
    held.resolve();
    if (next) break;
    await expect(retry).toHaveText("Retry");
    await expect(retry, "a second failure leaves the focus on Retry").toBeFocused();
  }
  await expect(rowOf(page, `comment/${post}`)).toBeVisible();
  await expect(failed).toHaveCount(0);
  await expect.poll(() => page.evaluate(() => document.activeElement?.tagName)).not.toBe("BODY");
});

// SLOW(>=2s): two page loads, at 1440 and 800 px, of a post whose mention the session refused, then its Retry.
test("tree-failed-mention: a post whose mention failed says so on its row with Retry, at 1440 and 800 px, and Retry sends it again", async ({
  page,
}) => {
  const marlin = boxSession("marlin-session", "Marlin", { capabilities: ["steer"] });
  await setLiveSessions([marlin]);
  await setSessionSendStatus(marlin.session_id, 404);
  const key = await newIssue("A mention the session refused");
  const post = await comment(
    key,
    `dispatch://${key}`,
    `Is the rollout green? [@${marlin.title}](dispatch://agent/${marlin.session_id})`
  );
  await expect
    .poll(async () => (await readNodes(key)).find((node) => node.id === post)?.failed_deliveries, {
      message: "the tree read carries the failed mention",
    })
    .toEqual([
      expect.objectContaining({ state: "failed", target: `session:${marlin.session_id}` }),
    ]);
  const row = rowOf(page, `comment/${post}`);
  const line = row.getByRole("list", { name: "Mention deliveries" });
  for (const width of [1440, 800]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(line, `${width} px: the row names the failure`).toContainText(
      `${marlin.title} · failed · `
    );
    await expect(line.getByRole("button", { name: "Retry" })).toBeVisible();
    expect(await cutWords(row), `${width} px: nothing in the row's lines is cut`).toEqual([]);
    const hidden = await line.evaluate((element) =>
      [element, ...element.querySelectorAll("*")].flatMap((each) => {
        const style = getComputedStyle(each);
        return style.textOverflow === "ellipsis" || each.scrollWidth > each.clientWidth + 1
          ? [each.textContent ?? ""]
          : [];
      })
    );
    expect(hidden, `${width} px: no part of the failure is cut or hidden`).toEqual([]);
    const ends = await line.evaluate((element) => {
      const item = element.querySelector("li");
      const retry = item?.querySelector("button");
      if (item === null || item === undefined || retry === null || retry === undefined) return 999;
      return Math.abs(item.getBoundingClientRect().bottom - retry.getBoundingClientRect().bottom);
    });
    expect(ends, `${width} px: Retry stands on the last line of the words`).toBeLessThanOrEqual(2);
  }
  await setSessionSendStatus(marlin.session_id, 200);
  const retried = page.waitForRequest(
    (request) =>
      request.method() === "POST" &&
      new URL(request.url()).pathname === `/api/v1/comments/${post}/deliveries`
  );
  await line.getByRole("button", { name: "Retry" }).click();
  await retried;
  await expect(line, "the line goes once the session takes the mention").toHaveCount(0);
});

// SLOW(>=2s): two threads opened in the Threads tab of both issue pages, each with a reply whose mention the session refused.
test("threads-failed-mention: a reply in an open thread says that its mention failed, on both issue pages, and the line goes when somebody else sends it again", async ({
  browser,
  page,
}) => {
  const marlin = boxSession("marlin-session", "Marlin", { capabilities: ["steer"] });
  await setLiveSessions([marlin]);
  const key = await newIssue("A reply whose mention the session refused");
  const root = await comment(key, `dispatch://${key}`, "The canary is out.");
  const question = await ask(key, `dispatch://${key}`, "Is the rollout green?", OPTIONS);
  const body = `Can you look? [@${marlin.title}](dispatch://agent/${marlin.session_id})`;
  const outline = await asUser(browser, "alice");
  await withIssuePage(outline, "alice");
  const newPage = await outline.newPage();
  for (const shown of [page, newPage]) await shown.setViewportSize({ height: 900, width: 800 });
  for (const [shown, thread, parent, turn] of [
    [page, root, { reply_to: root }, "[data-inbox-thread-turn]"],
    [page, question, { ask_id: question }, "[data-reply]"],
    [newPage, root, { reply_to: root }, "[data-thread-entry]"],
    [newPage, question, { ask_id: question }, "[data-thread-entry]"],
  ] as const) {
    await setSessionSendStatus(marlin.session_id, 404);
    const reply = await createComment(key, { body, ...parent });
    await shown.goto(`/issues/${key}/threads/${thread}?threads=1`);
    const line = shown
      .locator(turn, { hasText: "Can you look?" })
      .getByRole("list", { name: "Mention deliveries" });
    await expect(line, `the reply in the thread of ${thread}`).toContainText(
      `${marlin.title} · failed · `
    );
    await expect(line.getByRole("button", { name: "Retry" })).toBeVisible();
    await setSessionSendStatus(marlin.session_id, 200);
    await retryCommentDelivery(
      reply.id,
      { delivery: "steer", target: `session:${marlin.session_id}` },
      { login: "bob" }
    );
    await expect(line, `the thread of ${thread} after another person's Retry`).toHaveCount(0);
  }
  await outline.close();
});

interface TextBox {
  readonly left: number;
  readonly lines: number;
  readonly width: number;
}

/** Where a field's or an answer's words stand: the left edge and width of their text, and how many lines they take. */
function textBox(words: Locator): Promise<TextBox> {
  return words.evaluate((element) => {
    const style = getComputedStyle(element);
    const box = element.getBoundingClientRect();
    const inset = (side: "Left" | "Right") =>
      Number.parseFloat(style[`padding${side}`]) + Number.parseFloat(style[`border${side}Width`]);
    const left = Math.round(box.left + inset("Left"));
    const width = Math.round(box.width - inset("Left") - inset("Right"));
    if (element instanceof HTMLTextAreaElement) {
      const inner =
        box.height -
        Number.parseFloat(style.paddingTop) -
        Number.parseFloat(style.paddingBottom) -
        Number.parseFloat(style.borderTopWidth) -
        Number.parseFloat(style.borderBottomWidth);
      return { left, lines: Math.round(inner / Number.parseFloat(style.lineHeight)), width };
    }
    // Only the text's own boxes: a range over the element also returns each paragraph's box,
    // whose top is not any line's.
    const tops = new Set<number>();
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
      const range = document.createRange();
      range.selectNodeContents(text);
      for (const rect of range.getClientRects()) {
        if (rect.width > 0) tops.add(Math.round(rect.top));
      }
    }
    return { left, lines: tops.size, width };
  });
}

const ANSWER_WIDTHS = [
  { touch: true, width: 390 },
  { touch: false, width: 800 },
  { touch: true, width: 1024 },
  { touch: false, width: 1440 },
] as const;

for (const { touch, width } of ANSWER_WIDTHS) {
  test.describe(`${touch ? "with a finger" : "with a mouse"} at ${width} px, answers of several lines`, () => {
    test.use({ hasTouch: touch, viewport: { height: 1300, width } });

    // SLOW(>=2s): one page load; two answers sent, of two lines and of three.
    test("tree-answer-lines: an answer whose words fill two or three lines of its field takes as many lines, at the field's left edge and width, and the row below moves by nothing", async ({
      page,
    }) => {
      await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
      const key = await newIssue(`Answers as wide as their field at ${width} px`);
      const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
      const sizes = [2, 3] as const;
      const asked: string[] = [];
      for (const lines of sizes) {
        asked.push(
          await ask(
            key,
            `dispatch://${key}/comment/${post}`,
            `Answered in ${lines} lines?`,
            OPTIONS
          )
        );
      }
      const later = await comment(key, `dispatch://${key}`, "A post after the questions.");
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const below = rowOf(page, `comment/${later}`);
      await expect(below).toBeVisible();
      await watchRow(page, `[data-tree-row="comment/${later}"]`);
      for (const [index, lines] of sizes.entries()) {
        const id = asked[index] ?? "";
        const question = rowOf(page, `ask/${id}`);
        const field = question.locator("[data-ask-answer]");
        await question.getByRole("radio", { name: "Other" }).click();
        await expect(field).toBeFocused();
        const words = await writeUntilLines(field, lines);
        const typed = await textBox(field);
        expect(typed.lines, `the field holds ${lines} lines`).toBe(lines);
        const before = await topOf(below);
        await takeFrames(page);
        await field.press("Control+Enter");
        const answer = rowOf(page, `ask/${id}/answer`).locator(".dispatch-markdown");
        await expect(answer).toHaveText(words);
        await expect(field).toHaveCount(0);
        await page.waitForTimeout(300);
        expect(
          await textBox(answer),
          `the answer of ${lines} lines stands as its field did`
        ).toEqual(typed);
        expect(
          stillFaults(await takeFrames(page), before),
          `the row below stood still in every frame from the press until the answer of ${lines} lines stood`
        ).toEqual([]);
      }
    });
  });
}
