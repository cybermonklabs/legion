import { getSentMessages } from "./agents";
import { getAsk, listComments } from "./api";
import { pressMenuItem } from "./ask-card";
import { barAction, openSpec, selectEditorText } from "./editor";
import { askCard } from "./inbox-pane";
import { expectIssuePageDrawn } from "./issue-page-g";
import { composer, composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { newThreadButton, newThreadPane, threadKind, threadsAt } from "./issue-threads-pages";
import { expect, type Locator, type Page } from "./test";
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
  "issue page composer",
] as const;
export type Box = (typeof boxes)[number];

export function sendsOnEnter(box: Box): boolean {
  return box === "agent live composer" || box === "issue page composer";
}

export function newlineKey(box: Box): "Enter" | "Shift+Enter" {
  return sendsOnEnter(box) ? "Shift+Enter" : "Enter";
}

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
    await page.goto(threadsAt(world.host));
    await newThreadButton(page).click();
    await threadKind(page, "Message").click();
    const pane = newThreadPane(page);
    await pane.locator(`[data-thread-party="session:${SESSION.session_id}"]`).click();
    scope = pane.locator('[data-thread-box="new"]');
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
  await field.focus();
  await field.evaluate((element, offset) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    element.setSelectionRange(offset, offset);
  }, at);
}

export async function expectCaret(field: Locator, at: number) {
  await expect(field).toBeFocused();
  expect(
    await field.evaluate((element) => {
      if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      return [element.selectionStart, element.selectionEnd];
    })
  ).toEqual([at, at]);
}

export function strings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (value === null || typeof value !== "object") return [];
  return Object.values(value).flatMap(strings);
}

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
