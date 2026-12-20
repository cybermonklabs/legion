/**
 * The writing boxes the textarea list specs (`textarea-list-*.e2e.ts`,
 * `textarea-box-heights.e2e.ts`) drive: each box's name, how a row opens it, how a row sets and
 * reads its caret, and where its send goes and how a row reads what Dispatch stored or delivered
 * for it.
 */

import { getSentMessages } from "./agents";
import { getAsk, listComments } from "./api";
import { pressMenuItem } from "./ask-card";
import { barAction, openSpec, selectEditorText } from "./editor";
import { askCard } from "./inbox-pane";
import { expectIssuePageDrawn } from "./issue-page-g";
import { composer, composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page } from "./test";
import { ANCHOR, type BoxWorld, SESSION } from "./writing-boxes";

/** Every textarea where a person writes, the new issue page's line at the foot of its outline
 *  last. The Message box and that line set the new issue page for the context
 *  (`withIssuePage`), so a row that opens the boxes one after another in one page opens them in
 *  this order: the boxes of the default issue page before both. */
export const boxes = [
  "comment",
  "reply",
  "ask answer",
  "decline note",
  "reason",
  "broadcast",
  "message",
  "agent live composer",
  "issue page composer",
] as const;
export type Box = (typeof boxes)[number];

/** Enter sends in the live composer and on the new issue page's line, so their newline key is
 *  Shift+Enter. Every other box, the default issue page's comment box among them, sends on
 *  Ctrl/Cmd+Enter and adds a line on Enter. */
export function sendsOnEnter(box: Box): boolean {
  return box === "agent live composer" || box === "issue page composer";
}

/** The box's newline key: Shift+Enter where Enter sends, else Enter. */
export function newlineKey(box: Box): "Enter" | "Shift+Enter" {
  return sendsOnEnter(box) ? "Shift+Enter" : "Enter";
}

/** Writes `text` into `field` as a restored draft does, in one write of the box's value: `fill`
 *  types it as input, which on a text of the box's size outlasts Playwright's 45 s action
 *  timeout. */
export async function load(field: Locator, text: string): Promise<void> {
  await field.evaluate((textarea, value) => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
      textarea,
      value
    );
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  }, text);
  await expect(field).toHaveValue(text);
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

/** Focuses `field` and puts its caret at `at`. */
export async function caret(field: Locator, at: number) {
  await field.focus();
  await field.evaluate((element, offset) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    element.setSelectionRange(offset, offset);
  }, at);
}

/** `field` keeps the focus, with its caret at `at`. */
export async function expectCaret(field: Locator, at: number) {
  await expect(field).toBeFocused();
  expect(
    await field.evaluate((element) => {
      if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      return [element.selectionStart, element.selectionEnd];
    })
  ).toEqual([at, at]);
}

/** Every string in `value`, however deep. */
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
