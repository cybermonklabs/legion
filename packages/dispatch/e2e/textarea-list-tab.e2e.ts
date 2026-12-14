/** @stack real
 * Dispatch stores or sends the actual Markdown written in each box, while a real browser
 * preserves native insertText undo and focus. */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { getSentMessages } from "./agents";
import {
  answerAsk,
  baseUrl,
  createAsk,
  getArtifactText,
  getAsk,
  getComment,
  getMessage,
  listAgentMessages,
  listComments,
  userHeaders,
} from "./api";
import { pressMenuItem, sendAskBack } from "./ask-card";
import { barAction, composer, marginCard, openSpec, selectEditorText } from "./editor";
import { askCard } from "./inbox-pane";
import { withIssuePage } from "./issue-page-option";
import { openedRecord, recordBox, threadsPath } from "./issue-page-threads";
import { answerTo, keptWrites, watchWrites, watchWritesUnder } from "./keyed-writes";
import { refPicker } from "./ref-picker";
import { holdPosts } from "./sends";
import { setExpanded } from "./settled";
import { expect, type Locator, type Page, type Response, test } from "./test";
import { ANCHOR, type BoxWorld, SESSION, seedWritingBoxes } from "./writing-boxes";

const boxes = [
  "comment",
  "reply",
  "ask answer",
  "decline note",
  "reason",
  "broadcast",
  "message",
  "agent live composer",
] as const;
type Box = (typeof boxes)[number];
const lists = [
  { kind: "bullet", parent: "- ", child: "- ", target: "- ", width: 2 },
  { kind: "numbered", parent: "10. ", child: "1. ", target: "11. ", width: 4 },
  { kind: "task", parent: "- [ ] ", child: "- [x] ", target: "- [ ] ", width: 2 },
] as const;

async function openBox(page: Page, world: BoxWorld, box: Box) {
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

async function caret(field: Locator, at: number) {
  await field.focus();
  await field.evaluate((element, offset) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    element.setSelectionRange(offset, offset);
  }, at);
}

async function expectCaret(field: Locator, at: number) {
  await expect(field).toBeFocused();
  expect(
    await field.evaluate((element) => {
      if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      return [element.selectionStart, element.selectionEnd];
    })
  ).toEqual([at, at]);
}

function strings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (value === null || typeof value !== "object") return [];
  return Object.values(value).flatMap(strings);
}

for (const box of boxes) {
  for (const list of lists) {
    // SLOW(>=2s): Opens the real writing surface, edits and undoes lists, then reads its stored or delivered write.
    test(`${box}: ${list.kind} list keys, native undo, exit and sent Markdown`, async ({
      page,
    }, info) => {
      const world = await seedWritingBoxes();
      const { field, scope } = await openBox(page, world, box);
      const indent = " ".repeat(list.width);
      const source = `${list.parent}Parent\n${indent}${list.child}Child\n${list.target}Target`;
      const nested = source.replace(`\n${list.target}Target`, `\n${indent}${list.target}Target`);
      const at = source.indexOf("Target") + 3;
      await field.fill(source);
      await caret(field, at);
      await field.press("Tab");
      await expect(field).toHaveValue(nested);
      await expectCaret(field, at + list.width);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(source);
      // Native undo restores the replaced range's selection. Place the next caret explicitly.
      await caret(field, at);
      await field.press("Tab");
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);
      await expectCaret(field, at);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(nested);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);

      // Neither boundary no-op lets the next typed letter reach a page shortcut.
      for (const [key, offset] of [
        ["Tab", source.indexOf("Parent") + 3],
        ["Shift+Tab", at],
      ] as const) {
        await caret(field, offset);
        await field.press(key);
        await expect(field).toHaveValue(source);
        await expectCaret(field, offset);
      }
      const subtree = `${source}\n${indent}${list.child}Descendant\n${indent}continuation`;
      const moved = `${nested}\n${indent}${indent}${list.child}Descendant\n${indent}${indent}continuation`;
      await field.fill(subtree);
      await caret(field, at);
      await field.press("Tab");
      await expect(field).toHaveValue(moved);
      await expectCaret(field, at + list.width);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(subtree);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(moved);

      // Enter is still Send in the live composer. Its existing newline is Shift+Enter.
      await field.fill(`${list.parent}Parent`);
      await field.press("End");
      await field.press(box === "agent live composer" ? "Shift+Enter" : "Enter");
      await field.pressSequentially(list.target);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(`${list.parent}Parent\n${list.target}`);
      await expect(field).toBeFocused();
      await field.press("Tab");
      const nestedEmptyMarker = list.target.replace(/^\d+/, "1");
      await expect(field).toHaveValue(`${list.parent}Parent\n${indent}${nestedEmptyMarker}`);
      await expect(field).toBeFocused();

      for (const key of ["Tab", "Shift+Tab"]) {
        await field.fill("Plain text");
        await field.focus();
        await field.press(key);
        await expect(field).not.toBeFocused();
        await expect(field).toHaveValue("Plain text");
      }
      for (const key of ["Tab", "Shift+Tab"]) {
        await field.fill(source);
        await caret(field, at);
        await field.press("Control+m");
        await field.press(key);
        await expect(field).not.toBeFocused();
        await expect(field).toHaveValue(source);
      }
      if (box !== "message") {
        await field.fill("- Parent\n- ");
        await field.pressSequentially("@zephyr");
        await expect(refPicker(page).getByRole("option", { name: /^Zephyr bot/ })).toBeVisible();
        await field.press("Tab");
        const mention = `- Parent\n- [@${SESSION.title}](dispatch://agent/${SESSION.session_id})`;
        await expect(field).toHaveValue(box === "agent live composer" ? `${mention} ` : mention);
        await expect(field).toBeFocused();
      }
      if (box === "ask answer") {
        await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
      }
      await field.fill(source);
      await caret(field, at);
      await field.press("Tab");
      await expect(field).toHaveValue(nested);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(nested);
      // A rerender after blur must keep the browser's undo in React/assistant-ui's draft.
      await field.blur();
      await field.focus();
      await expect(field).toHaveValue(nested);
      await caret(field, at + list.width);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);
      await expectCaret(field, at);
      await field.press("Tab");
      await expect(field).toHaveValue(nested);
      await expectCaret(field, at + list.width);
      const screenshot = info.outputPath(`${box.replaceAll(" ", "-")}-${list.kind}.png`);
      await page.screenshot({ path: screenshot });
      await expectCaret(field, at + list.width);
      await info.attach("List edit", { contentType: "image/png", path: screenshot });
      const endpoint =
        box === "ask answer"
          ? `/asks/${world.ask}/answer`
          : box === "decline note"
            ? `/asks/${world.ask}/decline`
            : box === "broadcast"
              ? "/broadcasts"
              : box === "message" || box === "agent live composer"
                ? "/messages"
                : "/comments";
      const response = page.waitForResponse(
        (answer) =>
          answer.request().method() === "POST" && new URL(answer.url()).pathname.endsWith(endpoint)
      );
      await field.press(box === "agent live composer" ? "Enter" : "ControlOrMeta+Enter");
      expect((await response).ok()).toBe(true);
      if (box === "ask answer" || box === "decline note") {
        await expect.poll(async () => strings(await getAsk(world.ask))).toContain(nested);
      } else if (box === "broadcast" || box === "message" || box === "agent live composer") {
        await expect
          .poll(async () => (await getSentMessages()).map((sent) => sent.message))
          .toContain(nested);
      } else {
        await expect.poll(async () => strings(await listComments(world.host))).toContain(nested);
      }
    });
  }
}

// SLOW(>=2s): Opens a real comment and checks native maxlength boundaries without truncating its text.
test("list indentation respects maxLength without truncating text", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const source = "- Parent\n- Target";
  const nested = "- Parent\n  - Target";
  const at = source.indexOf("Target") + 3;
  await field.fill(source);
  await field.evaluate(
    (element, maximum) => element.setAttribute("maxlength", maximum),
    String(nested.length)
  );
  await caret(field, at);
  await field.press("Tab");
  await expect(field).toHaveValue(nested);
  await expectCaret(field, at + 2);

  await field.evaluate(
    (element, maximum) => element.setAttribute("maxlength", maximum),
    String(source.length)
  );
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(source);
  await expectCaret(field, at);
  await field.press("Tab");
  await expect(field).toHaveValue(source);
  await expectCaret(field, at);
});

// SLOW(>=2s): Holds a real comment request while both Tab keys leave its frozen draft unchanged.
test("a held comment keeps list text and permits native Tab", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "comment");
  const body = "- Parent\n- Target";
  await field.fill(body);
  const held = await holdPosts(page, `**/api/v1/issues/${world.host}/comments`);
  try {
    await field.press("ControlOrMeta+Enter");
    await expect.poll(held.posts).toBe(1);
    await expect(scope.locator('fieldset[aria-disabled="true"]')).toBeVisible();
    for (const key of ["Tab", "Shift+Tab"]) {
      await caret(field, body.indexOf("Target") + 3);
      await field.press(key);
      await expect(field).toHaveValue(body);
      await expect(field).not.toBeFocused();
    }
  } finally {
    held.release();
    await held.settled();
  }
  await expect.poll(async () => strings(await listComments(world.host))).toContain(body);
});

for (const box of ["decline note", "reason"] as const) {
  // SLOW(>=2s): Opens a dialog or anchored suggestion and checks its existing draft-close contract.
  test(`Escape keeps its existing close action in a list: ${box}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    await field.fill("- Parent\n- Target");
    await field.press("Tab");
    await field.press("Escape");
    if (box === "decline note") {
      await expect(page.getByRole("dialog", { name: "Decline to answer" })).toHaveCount(0);
    } else {
      const confirmation = page.getByRole("alert").filter({ hasText: "Discard draft?" });
      await expect(confirmation).toBeVisible();
      await confirmation.getByRole("button", { exact: true, name: "Keep" }).click();
      await expect(field).toHaveValue("- Parent\n  - Target");
      await expect(field).toBeFocused();
    }
  });
}

// SLOW(>=2s): Arms the keyboard exit in a real comment, then presses another key or leaves the box.
test("the keyboard exit arms only the next key", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const source = "- Parent\n- Target";
  const nested = "- Parent\n  - Target";
  for (const between of ["a key", "leaving the box"] as const) {
    await field.fill(source);
    await caret(field, source.length);
    await field.press("Control+m");
    if (between === "a key") await field.press("ArrowLeft");
    else {
      await field.blur();
      await caret(field, source.length);
    }
    await field.press("Tab");
    await expect(field, between).toHaveValue(nested);
    await expect(field, between).toBeFocused();
  }
});

// SLOW(>=2s): Opens a real comment and moves a bare marker, with no space after it, in and out.
// Nested on the line after its parent's words, `-` is no list item to CommonMark but a heading's
// underline. Shift+Tab still outdents it, rather than letting the browser move the focus out.
test("Tab and Shift+Tab move a bare marker and keep the focus", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const source = "- Parent\n-";
  const nested = "- Parent\n  -";
  await field.fill(source);
  await caret(field, source.length);
  await field.press("Tab");
  await expect(field).toHaveValue(nested);
  await expectCaret(field, nested.length);
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(source);
  await expectCaret(field, source.length);
});

// SLOW(>=2s): Opens the real decline dialog and presses Tab in plain text, outside any list.
// Outside a list, Tab moves from the note to Cancel.
test("decline note: Tab from plain text reaches Cancel", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "decline note");
  await field.fill("Plain text");
  await field.focus();
  await field.press("Tab");
  await expect(scope.getByRole("button", { exact: true, name: "Cancel" })).toBeFocused();
});

// Each box below sends the text of its field as written, sends nothing for whitespace alone, and
// still acts on a command after leading whitespace. A body's opening indent carries meaning: four
// columns open indented code, and fewer set a list's indent.
const CODE = "\n    code\n1) b  \n";
const LIST = "   - a\n   - b";
const BTW = " /btw x";
const SLASH = " /compact";
const SHELL = " !ls";
const BLANK = " \n\t\n ";

/** What a read sends to be served the tree of each stored text it reads. */
const TREES = { headers: { "Dispatch-Trees": "1" } };

/** The world's session, writing as the agent it is. */
const AGENT = { actor: { id: SESSION.session_id, kind: "session" as const }, as: "agent" as const };

function listItem(words: string) {
  return { content: [{ content: [words], type: "paragraph" }], type: "list_item" };
}

/** How CODE reads: a code block `code`, then an ordered list from 1 whose one item is `b`. Without
 *  its opening indent, `code` is a paragraph. */
const CODE_TREE = {
  content: [
    { content: ["code"], type: "code_block" },
    { content: [listItem("b")], order: 1, type: "ordered_list" },
  ],
  type: "doc",
};

/** How LIST reads: one bullet list of `a` and `b`, neither inside the other. Without its opening
 *  indent, `b` is a list inside `a`. */
const LIST_TREE = {
  content: [{ content: [listItem("a"), listItem("b")], type: "bullet_list" }],
  type: "doc",
};

/** A node of a tree Dispatch serves a stored text as (pmdoc.ReadForDisplay), as far as these rows
 *  read one. */
interface TreeNode {
  readonly attrs?: { readonly order?: unknown };
  readonly content?: readonly TreeNode[];
  readonly text?: string;
  readonly type: string;
}

/** What a served tree reads as: each text node's words, and each other node's type, an ordered
 *  list's first number, and what the node holds. The tree leaves out an ordered list's `order`
 *  where it is 1, the default (`orderedListFields` in packages/envoy/internal/dispatch/pmdoc). */
function readingOf(tree: unknown): unknown {
  if (typeof tree !== "object" || tree === null) return tree;
  const node = tree as TreeNode;
  if (node.type === "text") return node.text;
  return {
    ...(node.content === undefined ? {} : { content: node.content.map(readingOf) }),
    ...(node.type === "ordered_list" ? { order: node.attrs?.order ?? 1 } : {}),
    type: node.type,
  };
}

/** Holds a stored text to `written`, and the tree Dispatch serves it as to `reading`. */
function expectStored(text: unknown, tree: unknown, written: string, reading: unknown): void {
  expect(text, "the stored text").toBe(written);
  expect(readingOf(tree), "the tree Dispatch serves the stored text as").toEqual(reading);
}

/** Pastes `text` from the clipboard at the caret of `field`, as a reader's paste puts it there:
 *  every space and line break at its ends with it. */
async function pasteAtCaret(field: Locator, text: string): Promise<void> {
  const page = field.page();
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.evaluate((value) => navigator.clipboard.writeText(value), text);
  await field.press("ControlOrMeta+V");
}

/** Pastes `text` over everything `field` holds. */
async function pasteOver(field: Locator, text: string): Promise<void> {
  await field.press("ControlOrMeta+A");
  await pasteAtCaret(field, text);
  await expect(field).toHaveValue(text);
}

/** Presses `control`, which refuses the press. Playwright waits for an `aria-disabled` control to
 *  be pressable, so the press is forced: the press is the claim. */
async function pressRefused(control: Locator): Promise<void> {
  await expect(control).toHaveAttribute("aria-disabled", "true");
  await control.scrollIntoViewIfNeeded();
  await control.click({ force: true });
}

/** Waits past where a press that sends would have shown its request. */
async function pastAnySend(page: Page): Promise<void> {
  // Nothing being sent cannot be awaited: a press that sends does so in the task of its gesture,
  // so half a second of real time is many frames past where its request would show.
  await page.waitForTimeout(500);
}

/** The id of what a write made, from Dispatch's answer to it. */
async function createdId(answer: Promise<Response>): Promise<string> {
  const response = await answer;
  expect(response.ok(), `the answer to ${new URL(response.url()).pathname}`).toBe(true);
  const { id } = (await response.json()) as { readonly id: string };
  return id;
}

/** The message `id` among those sent to the world's session, as Dispatch serves it. */
async function sessionMessage(id: string) {
  const rows = await listAgentMessages(SESSION.session_id, TREES);
  return rows.find((row) => row.message.id === id)?.message;
}

/** The route of a comment's body as its editor reads and saves it. */
function commentBodyPath(id: string): string {
  return `/api/v2/comments/${id}/body`;
}

interface CommentBody {
  readonly blocks: readonly { readonly id: string; readonly text: string }[] | null;
  readonly body: string;
}

/** The comment's body, and each block's id and words, as its body route answers them. */
async function readCommentBody(id: string): Promise<CommentBody> {
  const response = await fetch(new URL(commentBodyPath(id), baseUrl), {
    headers: { ...(await userHeaders("alice")), ...TREES.headers },
  });
  expect(response.status, `GET ${commentBodyPath(id)}`).toBe(200);
  return (await response.json()) as CommentBody;
}

/** The Edit of the reader's own comment in the spec's margin (`margin-comment-edit` in
 *  e2e/writing-drivers.ts), once the editor has read the comment's body: Save waits for that read,
 *  and is named Save only once it is in. */
async function editAnchored(page: Page, world: BoxWorld) {
  await openSpec(page, world.host, ANCHOR);
  const card = marginCard(page, world.anchored);
  const toggle = card.getByRole("button", { expanded: false }).first();
  await setExpanded("the margin thread", toggle, "open", card);
  await card.getByRole("button", { exact: true, name: "Edit" }).click();
  const field = card.getByRole("textbox", { name: "Edit comment" });
  const save = card.getByRole("button", { exact: true, name: "Save" });
  await expect(field).toBeVisible();
  await expect(save).toBeVisible();
  return { card, field, save };
}

/** The margin's compose opened as an ask over the spec's anchor paragraph (`margin-composer` and
 *  `ask-option-description` in e2e/writing-drivers.ts). The kind switch above the field holds a
 *  control named Ask too, so the submit is the last. */
async function marginAsk(page: Page) {
  await selectEditorText(page, ANCHOR);
  await barAction(page, "Ask");
  const form = composer(page);
  const question = form.getByRole("textbox", { name: "Question" });
  await expect(question).toBeVisible();
  return {
    description: form.getByRole("textbox", { name: "Option 1 description" }),
    label: form.getByRole("textbox", { name: "Option 1 label" }),
    question,
    submit: form.getByRole("button", { exact: true, name: "Ask" }).last(),
  };
}

/** New thread's Message box, with the world's session chosen (`openBox`). */
async function newThreadBox(page: Page, world: BoxWorld) {
  const { field, scope } = await openBox(page, world, "message");
  return { field, send: scope.getByRole("button", { exact: true, name: CONTROL_LABELS.send }) };
}

/** The box at the foot of the reader's own message thread on the new issue page's Threads, which
 *  writes a reply in it (`MessageBox`). */
async function messageThreadFoot(page: Page, world: BoxWorld) {
  await withIssuePage(page.context(), "alice");
  await page.goto(threadsPath(world.host, world.message));
  await expect(openedRecord(page)).toHaveAttribute("data-thread-record", world.message);
  const box = recordBox(page, "foot");
  const field = box.getByRole("textbox", { exact: true, name: CONTROL_LABELS.reply });
  await expect(field).toBeVisible();
  return { field, send: box.getByRole("button", { exact: true, name: CONTROL_LABELS.send }) };
}

/** The ask's own turn in the Conversation, which draws the reply box of an answered ask. */
function askTurn(page: Page, world: BoxWorld): Locator {
  return page.locator(`[data-turn="ask:${world.ask}"]`);
}

/** Opens the reply box under the answered ask (`ask-thread-reply` in e2e/writing-drivers.ts). */
async function openAskReply(turn: Locator) {
  await turn.getByRole("button", { exact: true, name: "Write a reply" }).click();
  const field = turn.getByRole("textbox", { name: "Reply" });
  await expect(field).toBeVisible();
  return { field, send: turn.getByRole("button", { exact: true, name: "Reply" }) };
}

/** The Create issue dialog, opened on the world's project (`create-issue-spec` in
 *  e2e/writing-drivers.ts). */
async function createIssueDialog(page: Page) {
  await page.goto("/projects/CORE");
  await page
    .getByRole("complementary", { name: "Navigation" })
    .getByRole("button", { name: "New issue" })
    .click();
  const dialog = page.getByRole("dialog", { name: "Create issue" });
  const spec = dialog.getByRole("textbox", { name: "Spec (optional)" });
  await expect(spec).toBeVisible();
  return {
    create: dialog.getByRole("button", { exact: true, name: "Create" }),
    spec,
    title: dialog.getByRole("textbox", { exact: true, name: "Title" }),
  };
}

// SLOW(>=2s): Seeds the writing world, answers its ask from the Inbox card, and reads the answer.
test("S1: Answer stores an answer that opens with indented code as written", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "ask answer");
  await scope.getByRole("radio", { name: "Other" }).check();
  await pasteOver(field, CODE);
  const answered = answerTo(page, "POST", `/api/v1/asks/${world.ask}/answer`);
  await scope.getByRole("button", { exact: true, name: "Answer" }).click();
  expect((await answered).ok()).toBe(true);
  const { answer } = (await getAsk(world.ask, TREES)).ask;
  expectStored(answer?.text, answer?.text_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, sends from New thread on the issue page, and reads the
// stored message.
test("S2: Send stores a new thread's message that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, send } = await newThreadBox(page, world);
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/messages`);
  await send.click();
  const { message } = await getMessage(world.host, await createdId(posted), TREES);
  expectStored(message.body, message.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, replies at the foot of a message thread on the issue page,
// and reads the stored reply.
test("S3: Send stores a reply in an issue thread that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, send } = await messageThreadFoot(page, world);
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/messages`);
  await send.click();
  const { message } = await getMessage(world.host, await createdId(posted), TREES);
  expect(message.in_reply_to, "the thread the reply is in").toBe(world.message);
  expectStored(message.body, message.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, sends from the agent live view, and reads the stored message.
test("S4: Enter in the agent live view stores a message that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "agent live composer");
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/agents/${SESSION.session_id}/messages`);
  await field.press("Enter");
  const message = await sessionMessage(await createdId(posted));
  expectStored(message?.body, message?.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, edits a comment in the spec's margin, and reads it back.
test("S5: Save stores a comment's edit that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, save } = await editAnchored(page, world);
  await pasteOver(field, CODE);
  const saved = answerTo(page, "PUT", commentBodyPath(world.anchored));
  await save.click();
  expect((await saved).ok()).toBe(true);
  const { comment } = await getComment(world.anchored, TREES);
  expectStored(comment.body, comment.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, asks from the spec's margin, and reads the stored ask.
test("S6: Ask stores a question that opens with indented code as written", async ({ page }) => {
  const world = await seedWritingBoxes();
  await openSpec(page, world.host, ANCHOR);
  const ask = await marginAsk(page);
  await pasteOver(ask.question, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/asks`);
  await ask.submit.click();
  const stored = (await getAsk(await createdId(posted), TREES)).ask;
  expectStored(stored.question, stored.question_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, asks with one option from the spec's margin, and reads the
// stored ask.
test("S7: Ask stores an option's description that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await openSpec(page, world.host, ANCHOR);
  const ask = await marginAsk(page);
  await ask.question.fill("Which way does the release go?");
  await ask.label.fill("Ship");
  await pasteOver(ask.description, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/asks`);
  await ask.submit.click();
  const stored = (await getAsk(await createdId(posted), TREES)).ask;
  expect(stored.options?.map((option) => option.label)).toEqual(["Ship"]);
  const option = stored.options?.[0];
  expectStored(option?.description, option?.description_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world and an answer, replies under the ask in the Conversation,
// reads the reply, and reloads the page to read the box again.
test("S8: Reply stores a reply in an ask's thread that opens with indented code as written, and empties its box", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await answerAsk(world.ask, { expected_edited_at: null, selected: ["Ship"] });
  await page.goto(`/issues/${world.host}/conversation`);
  const { field, send } = await openAskReply(askTurn(page, world));
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/comments`);
  await send.click();
  const { comment } = await getComment(await createdId(posted), TREES);
  expect(comment.ask_id, "the ask the reply is under").toBe(world.ask);
  expectStored(comment.body, comment.body_tree, CODE, CODE_TREE);
  await expect(field, "the Reply box after the send").toHaveValue("");
  // A reload while the page still holds the write asks to confirm leaving, which Playwright
  // answers by staying.
  await expect.poll(() => keptWrites(page)).toBe(0);
  await page.reload();
  const again = await openAskReply(askTurn(page, world));
  await expect(again.field, "the Reply box after a reload").toHaveValue("");
});

// SLOW(>=2s): Seeds the writing world, asks back from the Inbox card's menu, and reads the comment.
test("S9: Ask back stores a question back that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "ask answer");
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/comments`);
  await sendAskBack(scope);
  const { comment } = await getComment(await createdId(posted), TREES);
  expect(comment.ask_id, "the ask the question back is on").toBe(world.ask);
  expectStored(comment.body, comment.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, creates an issue from the dialog, and reads its spec's text.
test("S10: Create stores a new issue's spec that opens with indented code as code", async ({
  page,
}) => {
  await seedWritingBoxes();
  const dialog = await createIssueDialog(page);
  await dialog.title.fill("Keep the code block");
  await pasteOver(dialog.spec, CODE);
  const posted = answerTo(page, "POST", "/api/v1/issues");
  await dialog.create.click();
  const created = await posted;
  expect(created.ok(), "the create").toBe(true);
  const issue = (await created.json()) as { readonly primary_artifact_id: string };
  await expect
    .poll(
      async () =>
        readingOf((await getArtifactText(issue.primary_artifact_id, TREES)).markdown_tree),
      { message: "the tree Dispatch serves the new spec as" }
    )
    .toEqual(CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, answers its ask from the Inbox card, and reads the answer.
test("S11: Answer stores an answer that is an indented list as written, its items side by side", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "ask answer");
  await scope.getByRole("radio", { name: "Other" }).check();
  await pasteOver(field, LIST);
  const answered = answerTo(page, "POST", `/api/v1/asks/${world.ask}/answer`);
  await scope.getByRole("button", { exact: true, name: "Answer" }).click();
  expect((await answered).ok()).toBe(true);
  const { answer } = (await getAsk(world.ask, TREES)).ask;
  expectStored(answer?.text, answer?.text_tree, LIST, LIST_TREE);
});

// SLOW(>=2s): Seeds the writing world, edits a comment in the spec's margin, and reads its body
// and its blocks back. The edit also puts a new paragraph before the words and changes them. A
// save that carries no block ids has the server give the stored paragraph's id to the first
// paragraph of the new body, the new one (`itemblocks.Align`), so the words keep their id only
// through the id Save carries.
test("S12: Save stores indented code and a new paragraph put before a comment's changed words as written, and the words keep their block id", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const words = (await readCommentBody(world.anchored)).body;
  const blocks = async () => (await readCommentBody(world.anchored)).blocks ?? [];
  await expect
    .poll(async () => (await blocks()).map((block) => block.text), {
      message: "the comment's one block",
    })
    .toEqual([words]);
  const [kept] = await blocks();
  const { field, save } = await editAnchored(page, world);
  await expect(field).toHaveValue(words);
  await field.press("Control+Home");
  await pasteAtCaret(field, `${CODE}\nA new paragraph.\n\n`);
  await field.press("Control+End");
  await page.keyboard.type(" Then more.");
  const changed = `${words} Then more.`;
  const edited = `${CODE}\nA new paragraph.\n\n${changed}`;
  await expect(field).toHaveValue(edited);
  const saved = answerTo(page, "PUT", commentBodyPath(world.anchored));
  await save.click();
  expect((await saved).ok()).toBe(true);
  expect((await getComment(world.anchored, TREES)).comment.body).toBe(edited);
  await expect
    .poll(async () => (await blocks()).find((block) => block.text === changed)?.id, {
      message: "the id of the block that holds the comment's words",
    })
    .toBe(kept?.id);
});

// SLOW(>=2s): Seeds the writing world, sends from New thread on the issue page, and reads the
// stored message and its delivery.
test("C1: a thread message that opens with a space and /btw goes as a BTW", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, send } = await newThreadBox(page, world);
  await pasteOver(field, BTW);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/messages`);
  await send.click();
  const id = await createdId(posted);
  await expect
    .poll(async () => {
      const { message } = await getMessage(world.host, id, TREES);
      return {
        body: message.body,
        delivery: message.deliveries?.[0]?.delivery,
        target: message.target,
      };
    })
    .toEqual({ body: "x", delivery: "btw", target: `session:${SESSION.session_id}` });
});

for (const [id, body, command] of [
  ["C2", SLASH, "/compact"],
  ["C3", SHELL, "!ls"],
] as const) {
  // SLOW(>=2s): Seeds the writing world, sends from the agent live view, and reads the message.
  test(`${id}: the agent live view sends ${command} after a leading space as the command`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "agent live composer");
    await pasteOver(field, body);
    const posted = answerTo(page, "POST", `/api/v1/agents/${SESSION.session_id}/messages`);
    await field.press("Enter");
    expect((await sessionMessage(await createdId(posted)))?.body).toBe(command);
  });
}

// SLOW(>=2s): Seeds the writing world, opens a comment's edit, leaves the page, saves the comment
// from another session, and opens the edit again to save the kept edit.
test("K1: an edit kept with leading spaces over a comment saved since is offered, and Use my edit saves it as written", async ({
  page,
  playwright,
}) => {
  const world = await seedWritingBoxes();
  const written = "    new";
  const first = await editAnchored(page, world);
  await pasteOver(first.field, written);
  await page.goto("/");

  // The comment's author saves through a separate API request context, not through the page.
  const otherSession = await playwright.request.newContext({
    baseURL: baseUrl,
    extraHTTPHeaders: await userHeaders("alice"),
  });
  try {
    const changed = await otherSession.patch(`/api/v1/comments/${world.anchored}`, {
      data: { body: "new" },
    });
    expect(changed.ok()).toBe(true);
  } finally {
    await otherSession.dispose();
  }

  const { card, field, save } = await editAnchored(page, world);
  await expect(
    card.getByRole("status").filter({ hasText: "This comment changed since you wrote your edit." })
  ).toContainText("new");
  await expect(field).toHaveValue("new");
  await expect(field).not.toBeEditable();
  await card.getByRole("button", { name: "Use my edit" }).click();
  await expect(field).toHaveValue(written);
  await expect(field).toBeEditable();
  const saved = answerTo(page, "PUT", commentBodyPath(world.anchored));
  await save.click();
  expect((await saved).ok()).toBe(true);
  expect((await getComment(world.anchored, TREES)).comment.body).toBe(written);
});

// SLOW(>=2s): Seeds the writing world and a second ask, and answers both from their Inbox cards.
test("W1: an answer with an option picked carries no text for whitespace alone, and carries a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const second = await createAsk(
    world.host,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which way does it go next?" },
    AGENT
  );
  const blankPath = `/api/v1/asks/${world.ask}/answer`;
  const blank = watchWrites(page, "POST", blankPath);
  const { field, scope } = await openBox(page, world, "ask answer");
  await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
  await pasteOver(field, BLANK);
  const blankLanded = answerTo(page, "POST", blankPath);
  await scope.getByRole("button", { exact: true, name: "Answer" }).click();
  expect((await blankLanded).ok()).toBe(true);
  expect(blank).toHaveLength(1);
  expect(blank[0]?.input).toHaveProperty("selected", ["Ship"]);
  expect(blank[0]?.input).not.toHaveProperty("text");

  const wordPath = `/api/v1/asks/${second.id}/answer`;
  const word = watchWrites(page, "POST", wordPath);
  const card = await askCard(page, second.id);
  await card.getByRole("radio", { exact: true, name: "Ship" }).check();
  await pasteOver(card.locator("[data-ask-answer]"), "word");
  const wordLanded = answerTo(page, "POST", wordPath);
  await card.getByRole("button", { exact: true, name: "Answer" }).click();
  expect((await wordLanded).ok()).toBe(true);
  expect(word).toHaveLength(1);
  expect(word[0]?.input).toHaveProperty("selected", ["Ship"]);
  expect(word[0]?.input).toHaveProperty("text", "word");
});

for (const [id, where] of [
  ["W2", "a new thread's Message box"],
  ["W3", "a reply in an issue thread"],
] as const) {
  // SLOW(>=2s): Seeds the writing world, opens a message box on the issue page, and presses Send.
  test(`${id}: ${where} sends nothing for whitespace alone, and sends a word as written`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const path = `/api/v1/issues/${world.host}/messages`;
    const sent = watchWrites(page, "POST", path);
    const { field, send } =
      id === "W2" ? await newThreadBox(page, world) : await messageThreadFoot(page, world);
    await pasteOver(field, BLANK);
    await expect(send).toBeDisabled();
    await field.press("ControlOrMeta+Enter");
    await pastAnySend(page);
    expect(sent, "what whitespace alone sent").toEqual([]);

    await pasteOver(field, "word");
    const landed = answerTo(page, "POST", path);
    await send.click();
    expect((await landed).ok()).toBe(true);
    expect(sent).toHaveLength(1);
    expect(sent[0]?.input).toHaveProperty("body", "word");
  });
}

// SLOW(>=2s): Seeds the writing world, and presses Enter in the agent live view twice.
test("W4: the agent live view sends nothing for whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = `/api/v1/agents/${SESSION.session_id}/messages`;
  const sent = watchWrites(page, "POST", path);
  const { field } = await openBox(page, world, "agent live composer");
  await pasteOver(field, BLANK);
  await field.press("Enter");
  await pastAnySend(page);
  expect(sent, "what whitespace alone sent").toEqual([]);

  await pasteOver(field, "word");
  const landed = answerTo(page, "POST", path);
  await field.press("Enter");
  expect((await landed).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("body", "word");
});

// SLOW(>=2s): Seeds the writing world, edits a comment in the spec's margin, and presses Save.
test("W5: Save sends no comment edit of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = commentBodyPath(world.anchored);
  const writes = watchWritesUnder(page, [
    `/api/v1/comments/${world.anchored}`,
    `/api/v2/comments/${world.anchored}`,
  ]);
  const saves = watchWrites(page, "PUT", path);
  const { field, save } = await editAnchored(page, world);
  await pasteOver(field, BLANK);
  await pressRefused(save);
  await pastAnySend(page);
  expect(writes, "what whitespace alone sent").toEqual([]);

  await pasteOver(field, "word");
  const landed = answerTo(page, "PUT", path);
  await save.click();
  expect((await landed).ok()).toBe(true);
  expect(writes.map((write) => write.path)).toEqual([path]);
  expect(saves[0]?.input).toHaveProperty("body", "word");
});

// SLOW(>=2s): Seeds the writing world, opens an ask in the spec's margin, and presses Ask.
test("W6: Ask sends no question of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = `/api/v1/issues/${world.host}/asks`;
  const sent = watchWrites(page, "POST", path);
  await openSpec(page, world.host, ANCHOR);
  const ask = await marginAsk(page);
  await pasteOver(ask.question, BLANK);
  await pressRefused(ask.submit);
  await pastAnySend(page);
  expect(sent, "what whitespace alone sent").toEqual([]);

  await pasteOver(ask.question, "word");
  const landed = answerTo(page, "POST", path);
  await ask.submit.click();
  expect((await landed).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("question", "word");
});

// SLOW(>=2s): Seeds the writing world, and sends two asks with one option from the spec's margin.
test("W7: Ask sends no option description of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = `/api/v1/issues/${world.host}/asks`;
  const sent = watchWrites(page, "POST", path);
  await openSpec(page, world.host, ANCHOR);
  const first = await marginAsk(page);
  await first.question.fill("Which way does the release go?");
  await first.label.fill("Ship");
  await pasteOver(first.description, BLANK);
  const blankLanded = answerTo(page, "POST", path);
  await first.submit.click();
  expect((await blankLanded).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("options", [{ label: "Ship" }]);

  // A send closes the margin's compose once it lands, and the selection bar opens no new compose
  // while one is still out.
  await expect(first.question).toBeHidden();
  const second = await marginAsk(page);
  await second.question.fill("Which way does the next release go?");
  await second.label.fill("Ship");
  await pasteOver(second.description, "word");
  const wordLanded = answerTo(page, "POST", path);
  await second.submit.click();
  expect((await wordLanded).ok()).toBe(true);
  expect(sent).toHaveLength(2);
  expect(sent[1]?.input).toHaveProperty("options", [{ description: "word", label: "Ship" }]);
});

// SLOW(>=2s): Seeds the writing world and an answer, and presses Reply under the ask in the
// Conversation.
test("W8: Reply sends no reply in an ask's thread of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await answerAsk(world.ask, { expected_edited_at: null, selected: ["Ship"] });
  const path = `/api/v1/issues/${world.host}/comments`;
  const sent = watchWrites(page, "POST", path);
  await page.goto(`/issues/${world.host}/conversation`);
  const { field, send } = await openAskReply(askTurn(page, world));
  await pasteOver(field, BLANK);
  await pressRefused(send);
  await pastAnySend(page);
  expect(sent, "what whitespace alone sent").toEqual([]);

  await pasteOver(field, "word");
  const landed = answerTo(page, "POST", path);
  await send.click();
  expect((await landed).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("ask_id", world.ask);
  expect(sent[0]?.input).toHaveProperty("body", "word");
});

// SLOW(>=2s): Seeds the writing world, and presses the Inbox card menu's Ask back.
test("W9: Ask back sends no question back of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = `/api/v1/issues/${world.host}/comments`;
  const sent = watchWrites(page, "POST", path);
  const { field, scope } = await openBox(page, world, "ask answer");
  await pasteOver(field, BLANK);
  // With no option picked, the split button's own action is Ask back.
  const askBack = scope.locator("[data-ask-action]");
  await expect(askBack).toHaveText("Ask back");
  await pressRefused(askBack);
  await pastAnySend(page);
  expect(sent, "what whitespace alone sent").toEqual([]);

  await pasteOver(field, "word");
  const landed = answerTo(page, "POST", path);
  await sendAskBack(scope);
  expect((await landed).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("ask_id", world.ask);
  expect(sent[0]?.input).toHaveProperty("body", "word");
});

// SLOW(>=2s): Seeds the writing world, and creates two issues from two Create dialogs.
test("W10: Create sends no spec of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  await seedWritingBoxes();
  const path = "/api/v1/issues";
  const sent = watchWrites(page, "POST", path);
  const first = await createIssueDialog(page);
  await first.title.fill("Rotate the backup keys");
  await pasteOver(first.spec, BLANK);
  const blankLanded = answerTo(page, "POST", path);
  await first.create.click();
  const created = await blankLanded;
  expect(created.ok(), "the first create").toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("title", "Rotate the backup keys");
  expect(sent[0]?.input).not.toHaveProperty("spec");

  // The dialog opens the new issue once the create lands; leaving while the page still holds the
  // write asks to confirm, which Playwright answers by staying.
  const { key } = (await created.json()) as { readonly key: string };
  await expect(page).toHaveURL(new RegExp(`/issues/${key}(?:[/?#]|$)`));
  await expect.poll(() => keptWrites(page)).toBe(0);
  const second = await createIssueDialog(page);
  await second.title.fill("Paint the lobby walls");
  await pasteOver(second.spec, "word");
  const wordLanded = answerTo(page, "POST", path);
  await second.create.click();
  expect((await wordLanded).ok(), "the second create").toBe(true);
  expect(sent).toHaveLength(2);
  expect(sent[1]?.input).toHaveProperty("spec", "word");
});

/** Tester probe: a comment edit's save held at a reload, then let through to the reloaded page,
 *  which resumes it under its key. `stripMark` takes the `asWritten` mark off every kept record
 *  first, as the build before this one kept it. Answers the kept records' mark and the body stored. */
async function heldEditOverReload(page: Page, world: BoxWorld, text: string, stripMark: boolean) {
  page.on("dialog", (dialog) => void dialog.accept());
  const { field, save } = await editAnchored(page, world);
  await pasteOver(field, text);
  const path = commentBodyPath(world.anchored);
  let held = 0;
  let holding = true;
  // Every PUT before the reload is held, never answered and never let through, so the old page's
  // attempt dies with the page; the reloaded page's resumed PUT goes through.
  const hold: Parameters<Page["route"]>[1] = async (route) => {
    if (route.request().method() !== "PUT" || !holding) return route.continue();
    held += 1;
  };
  await page.route(`**${path}`, hold);
  await save.click();
  await expect.poll(() => held, { message: "the save went out and is held" }).toBeGreaterThan(0);
  expect(await keptWrites(page), "the held save is kept in the tab").toBeGreaterThan(0);
  const marks = await page.evaluate((strip) => {
    const found: string[] = [];
    const visit = (value: unknown): void => {
      if (value === null || typeof value !== "object") return;
      const record = value as Record<string, unknown>;
      if ("asWritten" in record) {
        found.push(String(record.asWritten));
        if (strip) delete record.asWritten;
      }
      for (const inner of Object.values(record)) visit(inner);
    };
    for (const [name, raw] of Object.entries(window.sessionStorage)) {
      if (!name.startsWith("dispatch.write:")) continue;
      const kept: unknown = JSON.parse(raw);
      visit(kept);
      if (strip) window.sessionStorage.setItem(name, JSON.stringify(kept));
    }
    return found;
  }, stripMark);
  holding = false;
  const landed = answerTo(page, "PUT", path);
  await page.reload();
  const resumed = await landed;
  expect(resumed.status(), "the resumed save's status").toBe(200);
  expect(held, "PUTs held before the reload").toBeGreaterThan(0);
  const posted: unknown = JSON.parse(resumed.request().postData() ?? "null");
  const sent =
    posted !== null && typeof posted === "object" && "body" in posted ? posted.body : undefined;
  return { body: (await getComment(world.anchored, TREES)).comment.body, marks, sent };
}

// SLOW(>=2s): Tester probe. Holds a comment edit's save over a reload and reads the stored body.
test("P1: a comment edit opening with indented code, held over a reload, is saved as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const words = (await readCommentBody(world.anchored)).body;
  const text = `${CODE}\n${words}`;
  const { body, marks, sent } = await heldEditOverReload(page, world, text, false);
  expect(marks, "the kept record's mark").toEqual(["true"]);
  expect(sent, "the body the resumed save sent").toBe(text);
  expect(body, "the stored body").toBe(text);
});

// SLOW(>=2s): Tester probe. The same with the mark taken off, as the build before kept it.
test("P2: a held comment edit kept without the mark is saved trimmed, as the build before saved it", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const words = (await readCommentBody(world.anchored)).body;
  const text = `${words}\n\n    tail  \n`;
  const { body, marks, sent } = await heldEditOverReload(page, world, text, true);
  expect(marks, "the kept record's mark before it was taken off").toEqual(["true"]);
  expect(sent, "the body the resumed save sent").toBe(text.trim());
  expect(body, "the stored body").toBe(text.trim());
});
