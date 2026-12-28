/** @stack real
 * Dispatch stores or sends the actual Markdown written in each box, while a real browser
 * preserves native insertText undo and focus. */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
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
import { sendAskBack } from "./ask-card";
import { barAction, composer, marginCard, openSpec, selectEditorText } from "./editor";
import { askCard } from "./inbox-pane";
import { withIssuePage } from "./issue-page-option";
import { openedRecord, recordBox, threadsPath } from "./issue-page-threads";
import { answerTo, keptWrites, watchWrites, watchWritesUnder } from "./keyed-writes";
import { refPicker } from "./ref-picker";
import { requestRoundTrip } from "./round-trips";
import { holdPosts } from "./sends";
import { setExpanded } from "./settled";
import { expect, type Locator, type Page, type Response, test } from "./test";
import {
  boxes,
  caret,
  expectCaret,
  expectSent,
  openBox,
  sendsOnEnter,
  strings,
} from "./textarea-lists";
import { ANCHOR, type BoxWorld, SESSION, seedWritingBoxes } from "./writing-boxes";

const lists = [
  { kind: "bullet", parent: "- ", child: "- ", target: "- ", width: 2, targetWidth: 2 },
  { kind: "numbered", parent: "9. ", child: "1. ", target: "10. ", width: 3, targetWidth: 4 },
  { kind: "task", parent: "- [ ] ", child: "- [x] ", target: "- [ ] ", width: 2, targetWidth: 2 },
] as const;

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
      await expect(field, "Tab indents the item").toHaveValue(nested);
      await expectCaret(field, at + list.width);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(source);
      await caret(field, at);
      await field.press("Tab");
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);
      await expectCaret(field, at);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(nested);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);

      for (const [key, offset] of [
        ["Tab", source.indexOf("Parent") + 3],
        ["Shift+Tab", at],
      ] as const) {
        await caret(field, offset);
        await field.press(key);
        await expect(field).toHaveValue(source);
        await expectCaret(field, offset);
      }
      const under = " ".repeat(list.targetWidth);
      const subtree = `${source}\n${under}${list.child}Descendant\n${under}continuation`;
      const moved = `${nested}\n${indent}${under}${list.child}Descendant\n${indent}${under}continuation`;
      await field.fill(subtree);
      await caret(field, at);
      await field.press("Tab");
      await expect(field).toHaveValue(moved);
      await expectCaret(field, at + list.width);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(subtree);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(moved);
      if (list.kind === "numbered") {
        const sublist = "1. Alpha\n   1. Bravo\n   2. Charlie\n   3. Delta";
        const lifted = "1. Alpha\n   1. Bravo\n2. Charlie\n   1. Delta";
        await field.fill(sublist);
        await caret(field, sublist.indexOf("Charlie") + 3);
        await field.press("Shift+Tab");
        await expect(field, "Shift+Tab lifts the second of three sublist items").toHaveValue(
          lifted
        );
        await expectCaret(field, lifted.indexOf("Charlie") + 3);
      }

      await field.fill(`${list.parent}Parent`);
      await field.press("End");
      await field.press(sendsOnEnter(box) ? "Shift+Enter" : "Enter");
      await expect(field, "the newline key writes the next marker").toHaveValue(
        `${list.parent}Parent\n${list.target}`
      );
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(`${list.parent}Parent\n${list.target}`);
      await expect(field).toBeFocused();
      await field.press("Tab");
      const nestedEmptyMarker = list.target.replace(/^\d+/, "1");
      await expect(field).toHaveValue(`${list.parent}Parent\n${indent}${nestedEmptyMarker}`);
      await expect(field).toBeFocused();
      await field.pressSequentially("Typed words");
      const typed = `${list.parent}Parent\n${indent}${nestedEmptyMarker}Typed words`;
      await expect(field, "the words typed after Tab land in the indented item").toHaveValue(typed);
      await expectCaret(field, typed.length);

      for (const text of ["Plain text", "# A heading", "> A quote"]) {
        for (const key of ["Tab", "Shift+Tab"]) {
          await field.fill(text);
          await field.focus();
          await field.press(key);
          await expect(field, `${key} at the end of "${text}"`).not.toBeFocused();
          await expect(field).toHaveValue(text);
        }
      }
      if (list.kind === "bullet") {
        await field.fill("Steps:\n-");
        await caret(field, "Steps:\n-".length);
        await field.press("Tab");
        await expect(field, "Tab on a bare - under Steps: leaves the box").not.toBeFocused();
        await expect(field).toHaveValue("Steps:\n-");
        for (const key of ["Tab", "Shift+Tab"]) {
          await field.fill("- ");
          await caret(field, "- ".length);
          await field.press(key);
          await expect(field, `${key} in a box holding only "- "`).toHaveValue("- ");
          await expectCaret(field, "- ".length);
        }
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
      await expectSent(page, world, box, field, nested);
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
test("decline note: Tab from plain text reaches Cancel", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "decline note");
  await field.fill("Plain text");
  await field.focus();
  await field.press("Tab");
  await expect(scope.getByRole("button", { exact: true, name: "Cancel" })).toBeFocused();
});

const CODE = "\n    code\n1) b  \n";
const LIST = "   - a\n   - b";
const BTW = " /btw x";
const SLASH = " /compact";
const SHELL = " !ls";
const BLANK = " \n\t\n ";

const TREES = { headers: { "Dispatch-Trees": "1" } };

const AGENT = { actor: { id: SESSION.session_id, kind: "session" as const }, as: "agent" as const };

function listItem(words: string) {
  return { content: [{ content: [words], type: "paragraph" }], type: "list_item" };
}

const CODE_TREE = {
  content: [
    { content: ["code"], type: "code_block" },
    { content: [listItem("b")], order: 1, type: "ordered_list" },
  ],
  type: "doc",
};

const TRIMMED_CODE_TREE = {
  content: [
    { content: ["code"], type: "paragraph" },
    { content: [listItem("b")], order: 1, type: "ordered_list" },
  ],
  type: "doc",
};

const LIST_TREE = {
  content: [{ content: [listItem("a"), listItem("b")], type: "bullet_list" }],
  type: "doc",
};

interface TreeNode {
  readonly attrs?: { readonly order?: unknown };
  readonly content?: readonly TreeNode[];
  readonly text?: string;
  readonly type: string;
}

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

function expectStored(text: unknown, tree: unknown, written: string, reading: unknown): void {
  expect(text, "the stored text").toBe(written);
  expect(readingOf(tree), "the tree Dispatch serves the stored text as").toEqual(reading);
}

async function pasteAtCaret(field: Locator, text: string): Promise<void> {
  const page = field.page();
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.evaluate((value) => navigator.clipboard.writeText(value), text);
  await field.press("ControlOrMeta+V");
}

async function pasteOver(field: Locator, text: string): Promise<void> {
  await field.press("ControlOrMeta+A");
  await pasteAtCaret(field, text);
  await expect(field).toHaveValue(text);
}

async function pressRefused(control: Locator): Promise<void> {
  await expect(control).toHaveAttribute("aria-disabled", "true");
  await control.scrollIntoViewIfNeeded();
  await control.click({ force: true });
}

async function pastAnySend(page: Page): Promise<void> {
  await requestRoundTrip(page);
}

async function createdId(answer: Promise<Response>): Promise<string> {
  const response = await answer;
  expect(response.ok(), `the answer to ${new URL(response.url()).pathname}`).toBe(true);
  const { id } = (await response.json()) as { readonly id: string };
  return id;
}

async function sessionMessage(id: string) {
  const rows = await listAgentMessages(SESSION.session_id, TREES);
  return rows.find((row) => row.message.id === id)?.message;
}

function commentBodyPath(id: string): string {
  return `/api/v2/comments/${id}/body`;
}

interface CommentBody {
  readonly blocks: readonly { readonly id: string; readonly text: string }[] | null;
  readonly body: string;
}

async function readCommentBody(id: string): Promise<CommentBody> {
  const response = await fetch(new URL(commentBodyPath(id), baseUrl), {
    headers: { ...(await userHeaders("alice")), ...TREES.headers },
  });
  expect(response.status, `GET ${commentBodyPath(id)}`).toBe(200);
  return (await response.json()) as CommentBody;
}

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

async function newThreadBox(page: Page, world: BoxWorld) {
  const { field, scope } = await openBox(page, world, "message");
  return { field, send: scope.getByRole("button", { exact: true, name: CONTROL_LABELS.send }) };
}

async function messageThreadFoot(page: Page, world: BoxWorld) {
  await withIssuePage(page.context(), "alice");
  await page.goto(threadsPath(world.host, world.message));
  await expect(openedRecord(page)).toHaveAttribute("data-thread-record", world.message);
  const box = recordBox(page, "foot");
  const field = box.getByRole("textbox", { exact: true, name: CONTROL_LABELS.reply });
  await expect(field).toBeVisible();
  return { field, send: box.getByRole("button", { exact: true, name: CONTROL_LABELS.send }) };
}

function askTurn(page: Page, world: BoxWorld): Locator {
  return page.locator(`[data-turn="ask:${world.ask}"]`);
}

async function openAskReply(turn: Locator) {
  await turn.getByRole("button", { exact: true, name: "Write a reply" }).click();
  const field = turn.getByRole("textbox", { name: "Reply" });
  await expect(field).toBeVisible();
  return { field, send: turn.getByRole("button", { exact: true, name: "Reply" }) };
}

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
test("S5: Save stores a comment's edit that opens with indented code trimmed, as the build before this one saves it", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, save } = await editAnchored(page, world);
  await pasteOver(field, CODE);
  const saved = answerTo(page, "PUT", commentBodyPath(world.anchored));
  await save.click();
  expect((await saved).ok()).toBe(true);
  const { comment } = await getComment(world.anchored, TREES);
  expectStored(comment.body, comment.body_tree, CODE.trim(), TRIMMED_CODE_TREE);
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
  await expect.poll(() => keptWrites(page)).toBe(0);
  await page.reload();
  const again = await openAskReply(askTurn(page, world));
  await expect(again.field, "the Reply box after a reload").toHaveValue("");
});

// SLOW(>=2s): Seeds the writing world, asks back with the Inbox card's split action, and reads the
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
test("S12: Save stores indented code and a new paragraph put before a comment's changed words trimmed, and the words keep their block id", async ({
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
  expect((await getComment(world.anchored, TREES)).comment.body).toBe(edited.trim());
  await expect
    .poll(async () => (await blocks()).find((block) => block.text === changed)?.id, {
      message: "the id of the block that holds the comment's words",
    })
    .toBe(kept?.id);
});

// SLOW(>=2s): Seeds the writing world, sends from New thread on the issue page, and reads the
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
test("K1: an edit kept with leading spaces over a comment saved since as its words goes back in the field with nothing offered, and Save saves it trimmed", async ({
  page,
  playwright,
}) => {
  const world = await seedWritingBoxes();
  const written = "    new";
  const first = await editAnchored(page, world);
  await pasteOver(first.field, written);
  await page.goto("/");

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
  await expect(field).toHaveValue(written);
  await expect(field).toBeEditable();
  await expect(
    card.getByRole("status").filter({ hasText: "This comment changed since you wrote your edit." })
  ).toHaveCount(0);
  await expect(card.getByRole("button", { name: "Use my edit" })).toHaveCount(0);
  const saved = answerTo(page, "PUT", commentBodyPath(world.anchored));
  await save.click();
  const answer = await saved;
  expect(answer.ok()).toBe(true);
  expect(answer.request().postDataJSON()).toMatchObject({ body: "new" });
  expect((await getComment(world.anchored, TREES)).comment.body).toBe("new");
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

// SLOW(>=2s): Seeds the writing world, and presses the Inbox card's split action, Ask back.
test("W9: Ask back sends no question back of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = `/api/v1/issues/${world.host}/comments`;
  const sent = watchWrites(page, "POST", path);
  const { field, scope } = await openBox(page, world, "ask answer");
  await pasteOver(field, BLANK);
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
