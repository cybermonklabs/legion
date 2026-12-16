/**
 * The writing boxes the textarea list specs (`textarea-list-*.e2e.ts`) drive: each box's name, how
 * a row opens it, how a row sets and reads its caret and selection, and where its send goes and
 * how a row reads what Dispatch stored or delivered for it.
 */

import { getSentMessages } from "./agents";
import { getAsk, listComments } from "./api";
import { pressMenuItem } from "./ask-card";
import { barAction, openSpec, selectEditorText } from "./editor";
import { askCard } from "./inbox-pane";
import { expectIssuePageDrawn } from "./issue-page-g";
import { composer, composerField, wordsInField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { type CDPSession, expect, type Locator, type Page } from "./test";
import { ANCHOR, type BoxWorld, SESSION } from "./writing-boxes";

export const boxes = [
  "comment",
  "reply",
  "ask answer",
  "decline note",
  "reason",
  "broadcast",
  "message",
  "agent live composer",
] as const;
/** The eight boxes of `boxes`, and the new issue page's line at the foot of its outline
 *  (`withIssuePage`), which sends on Enter as the live composer does. */
export type Box = (typeof boxes)[number] | "issue page composer";

/** Enter sends in the live composer and on the new issue page's line, so their newline key is
 *  Shift+Enter. Every other box, the default issue page's comment box among them, sends on
 *  Ctrl/Cmd+Enter and adds a line on Enter. */
export function sendsOnEnter(box: Box): boolean {
  return box === "agent live composer" || box === "issue page composer";
}

export async function openBox(page: Page, world: BoxWorld, box: Box) {
  let field: Locator;
  let scope: Locator;
  if (box === "agent live composer") {
    await page.goto(`/agents/${SESSION.session_id}/live`);
    scope = page.getByTestId("agent-composer");
    field = scope.locator("textarea");
  } else if (box === "ask answer" || box === "decline note") {
    await page.goto("/");
    scope = await askCard(page, world.ask);
    if (box === "decline note") {
      // The card offers Decline to answer in the menu its split button's chevron opens.
      await pressMenuItem(scope, "decline");
      scope = page.getByRole("dialog", { name: "Decline to answer" });
      field = scope.getByRole("textbox", { name: "Note (optional)" });
    } else field = scope.locator("[data-ask-answer]");
  } else if (box === "broadcast") {
    await page.goto("/agents");
    await page.getByRole("checkbox", { name: `Select ${SESSION.title} for broadcast` }).check();
    scope = page.getByRole("region", { name: "Broadcast" });
    field = scope.getByRole("textbox", { name: "Broadcast message" });
  } else if (box === "message") {
    await withIssuePage(page.context(), "alice");
    await page.goto(`/issues/${world.host}/threads`);
    await page.getByRole("button", { exact: true, name: "New thread" }).click();
    await page.locator(`[data-thread-party="session:${SESSION.session_id}"]`).click();
    scope = page.locator('[data-thread-box="new"]');
    field = scope.getByRole("textbox", { exact: true, name: "Message" });
  } else if (box === "issue page composer") {
    await withIssuePage(page.context(), "alice");
    await page.goto(`/issues/${world.host}/conversation`);
    await expectIssuePageDrawn(page);
    scope = composer(page);
    field = composerField(page);
  } else if (box === "reply") {
    await openSpec(page, world.host, ANCHOR);
    const card = page.locator(`[data-margin-item="${world.anchored}"]`);
    await card.getByRole("button", { expanded: false }).first().click();
    scope = card.getByRole("form", { name: "Comment composer" });
    field = scope.getByRole("textbox", { exact: true, name: "Reply" });
  } else if (box === "reason") {
    await openSpec(page, world.host, ANCHOR);
    await selectEditorText(page, ANCHOR);
    await barAction(page, "Suggest");
    scope = page.getByRole("form", { name: "Comment composer" });
    field = scope.getByRole("textbox", { exact: true, name: "Reason" });
    await scope.getByRole("textbox", { name: "Replacement" }).fill("A revised anchor paragraph.");
  } else {
    await page.goto(`/issues/${world.host}/conversation`);
    scope = page.getByRole("form", { name: "Comment composer" });
    field = scope.getByRole("textbox", { exact: true, name: "Comment" });
  }
  await expect(field).toBeVisible();
  return { field, scope };
}

export async function caret(field: Locator, at: number) {
  await select(field, at, at);
}

export async function expectCaret(field: Locator, at: number) {
  await expectSelected(field, at, at);
}

/** Focuses `field` and selects `start`..`end`. */
export async function select(
  field: Locator,
  start: number,
  end: number,
  direction: "backward" | "forward" | "none" = "none"
) {
  await field.focus();
  await field.evaluate(
    (element, [from, to, way]) => {
      if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      element.setSelectionRange(from, to, way);
    },
    [start, end, direction] as const
  );
}

/** `field` keeps the focus, with `start`..`end` selected, and `direction` where it is given. */
export async function expectSelected(
  field: Locator,
  start: number,
  end: number,
  direction?: "backward" | "forward" | "none"
) {
  await expect(field).toBeFocused();
  expect(
    await field.evaluate((element) => {
      if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      return [element.selectionStart, element.selectionEnd, element.selectionDirection];
    })
  ).toEqual([start, end, direction ?? expect.any(String)]);
}

export function strings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (value === null || typeof value !== "object") return [];
  return Object.values(value).flatMap(strings);
}

/** Where `box` sends its draft: the end of the path its send POSTs to, and a read of what
 *  Dispatch stored or delivered for it. */
export function sendTarget(world: BoxWorld, box: Box) {
  if (box === "ask answer" || box === "decline note") {
    return {
      endpoint: `/asks/${world.ask}/${box === "ask answer" ? "answer" : "decline"}`,
      readSent: async (): Promise<unknown[]> => strings(await getAsk(world.ask)),
    };
  }
  if (box === "broadcast" || box === "message" || box === "agent live composer") {
    return {
      endpoint: box === "broadcast" ? "/broadcasts" : "/messages",
      readSent: async (): Promise<unknown[]> =>
        (await getSentMessages()).map((sent) => sent.message),
    };
  }
  return {
    endpoint: "/comments",
    readSent: async (): Promise<unknown[]> => strings(await listComments(world.host)),
  };
}

/** Sends `field`'s draft with its box's send key, and reads `markdown` in what Dispatch stored or
 *  delivered for it. */
export async function expectSent(
  page: Page,
  world: BoxWorld,
  box: Box,
  field: Locator,
  markdown: string
) {
  const { endpoint, readSent } = sendTarget(world, box);
  const response = page.waitForResponse(
    (answer) =>
      answer.request().method() === "POST" && new URL(answer.url()).pathname.endsWith(endpoint)
  );
  await field.press(sendsOnEnter(box) ? "Enter" : "ControlOrMeta+Enter");
  expect((await response).ok()).toBe(true);
  await expect.poll(readSent).toContain(markdown);
}

/** Puts `words` in at the caret as an input method does, through Chrome DevTools: one
 *  composition of them, `during` while it is open, then its commit. */
export async function composeText(
  page: Page,
  words: string,
  during?: (cdp: CDPSession) => Promise<void>
) {
  const cdp = await page.context().newCDPSession(page);
  try {
    await cdp.send("Input.imeSetComposition", {
      selectionEnd: words.length,
      selectionStart: words.length,
      text: words,
    });
    await during?.(cdp);
    await cdp.send("Input.insertText", { text: words });
  } finally {
    await cdp.detach();
  }
}

/** Drags `word`, selected, with the mouse to the place `at` of `field`'s text. */
export async function dragOnto(field: Locator, word: Locator, at: number) {
  const page = field.page();
  const before = await field.inputValue();
  await field.scrollIntoViewIfNeeded();
  await expect(word).toBeInViewport();
  // The place `at` of the box's text on the screen, from the box's own padding, border, line
  // height and scroll, and the width of the text before it on its line in the box's font: half
  // a line down that line, and one pixel past that width, inside the next character's first
  // half, so the drop lands at `at`.
  const { width } = await wordsInField(
    field,
    before.slice(before.lastIndexOf("\n", at - 1) + 1, at)
  );
  const text = await field.evaluate((element) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    const style = getComputedStyle(element);
    const box = element.getBoundingClientRect();
    const lineHeight =
      style.lineHeight === "normal"
        ? Number.parseFloat(style.fontSize) * 1.2
        : Number.parseFloat(style.lineHeight);
    const left = box.left + element.clientLeft + Number.parseFloat(style.paddingLeft);
    const top = box.top + element.clientTop + Number.parseFloat(style.paddingTop);
    return { left: left - element.scrollLeft, lineHeight, top: top - element.scrollTop };
  });
  const lines = before.slice(0, at).split("\n").length;
  const place = { x: text.left + width + 1, y: text.top + text.lineHeight * (lines - 0.5) };
  await word.selectText();
  const from = await word.evaluate((element) => {
    const box = element.getBoundingClientRect();
    return { x: box.left + box.width / 2, y: box.top + box.height / 2 };
  });
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(place.x, place.y, { steps: 5 });
  await page.mouse.up();
}
