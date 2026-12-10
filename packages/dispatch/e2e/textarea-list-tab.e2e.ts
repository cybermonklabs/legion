/** @stack real
 * Dispatch stores or sends the actual Markdown written in each box, while a real browser
 * preserves native insertText undo and focus. */
import { fromMarkdown } from "mdast-util-from-markdown";
import {
  blockWords,
  type GfmItem,
  gfmItems,
  type MarkdownNode,
  markdownItems,
} from "../web/src/__tests__/markdown-list-items";
import { getSentMessages } from "./agents";
import { createComment, createIssue, getArtifactText, getAsk, listComments } from "./api";
import { pressMenuItem } from "./ask-card";
import { barAction, documentEditor, openSpec, placeCaretIn, selectEditorText } from "./editor";
import { askCard } from "./inbox-pane";
import { expectIssuePageDrawn } from "./issue-page-g";
import { composer, composerField, wordsInField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { listItems, selectionInEditor } from "./list-items";
import { refPicker } from "./ref-picker";
import { holdPosts } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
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
/** The eight boxes of `boxes`, and the new issue page's line at the foot of its outline
 *  (`withIssuePage`), which sends on Enter as the live composer does. */
type Box = (typeof boxes)[number] | "issue page composer";
const lists = [
  { kind: "bullet", parent: "- ", child: "- ", target: "- ", width: 2 },
  { kind: "numbered", parent: "10. ", child: "1. ", target: "11. ", width: 4 },
  { kind: "task", parent: "- [ ] ", child: "- [x] ", target: "- [ ] ", width: 2 },
] as const;

/** Enter sends in the live composer and on the new issue page's line, so their newline key is
 *  Shift+Enter. Every other box, the default issue page's comment box among them, sends on
 *  Ctrl/Cmd+Enter and adds a line on Enter. */
function sendsOnEnter(box: Box): boolean {
  return box === "agent live composer" || box === "issue page composer";
}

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

async function caret(field: Locator, at: number) {
  await select(field, at, at);
}

async function expectCaret(field: Locator, at: number) {
  await expectSelected(field, at, at);
}

/** Focuses `field` and selects `start`..`end`. */
async function select(field: Locator, start: number, end: number) {
  await field.focus();
  await field.evaluate(
    (element, [from, to]) => {
      if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      element.setSelectionRange(from, to);
    },
    [start, end]
  );
}

/** `field` keeps the focus, with `start`..`end` selected. */
async function expectSelected(field: Locator, start: number, end: number) {
  await expect(field).toBeFocused();
  expect(
    await field.evaluate((element) => {
      if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      return [element.selectionStart, element.selectionEnd];
    })
  ).toEqual([start, end]);
}

function strings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (value === null || typeof value !== "object") return [];
  return Object.values(value).flatMap(strings);
}

/** The blocks CommonMark reads in `markdown`, in order: at its top level, or inside the node that
 *  `path`, the index of each child down from the top, reaches. A paragraph reads as its words,
 *  and any other block as its type. */
function markdownBlocks(markdown: string, ...path: number[]): string[] {
  let node: MarkdownNode | undefined = fromMarkdown(markdown);
  for (const index of path) node = node?.children?.[index];
  return blockWords(node);
}

/** Where `box` sends its draft: the end of the path its send POSTs to, and a read of what
 *  Dispatch stored or delivered for it. */
function sendTarget(world: BoxWorld, box: Box) {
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

/** The sends `page` makes from now on to `box`'s endpoint (`sendTarget`), each as its URL. */
function recordSends(page: Page, world: BoxWorld, box: Box): string[] {
  const { endpoint } = sendTarget(world, box);
  const sent: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname.endsWith(endpoint)) {
      sent.push(request.url());
    }
  });
  return sent;
}

/** Sends `field`'s draft with its box's send key, and reads `markdown` in what Dispatch stored or
 *  delivered for it. */
async function expectSent(page: Page, world: BoxWorld, box: Box, field: Locator, markdown: string) {
  const { endpoint, readSent } = sendTarget(world, box);
  const response = page.waitForResponse(
    (answer) =>
      answer.request().method() === "POST" && new URL(answer.url()).pathname.endsWith(endpoint)
  );
  await field.press(sendsOnEnter(box) ? "Enter" : "ControlOrMeta+Enter");
  expect((await response).ok()).toBe(true);
  await expect.poll(readSent).toContain(markdown);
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

      // The box's newline key alone makes the new empty item: Enter, or Shift+Enter where Enter
      // sends. Shift+Tab leaves an item at the first level where it is, and Tab nests it.
      const newline = sendsOnEnter(box) ? "Shift+Enter" : "Enter";
      await field.fill(`${list.parent}Parent`);
      await field.press("End");
      await field.press(newline);
      await expect(field).toHaveValue(`${list.parent}Parent\n${list.target}`);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(`${list.parent}Parent\n${list.target}`);
      await expect(field).toBeFocused();
      await field.press("Tab");
      const nestedEmptyMarker = list.target.replace(/^\d+/, "1");
      const nestedEmpty = `${list.parent}Parent\n${indent}${nestedEmptyMarker}`;
      await expect(field).toHaveValue(nestedEmpty);
      await expect(field).toBeFocused();
      // Right after its parent's words CommonMark can read a bare nested marker as more of those
      // words, yet the newline key still moves the empty item out to the first level, as Shift+Tab
      // does, with the number Shift+Tab gives it. On the empty item there the key ends the list:
      // the marker goes, and a blank line parts the line from Parent. Each key is an undo step of
      // its own.
      const lifted = `${list.parent}Parent\n${nestedEmptyMarker}`;
      const ended = `${list.parent}Parent\n\n`;
      await field.press(newline);
      await expect(field).toHaveValue(lifted);
      await expectCaret(field, lifted.length);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(nestedEmpty);
      // Undo selects again the text the key replaced, so the caret goes back to the item's end.
      await caret(field, nestedEmpty.length);
      await field.press(newline);
      await expect(field).toHaveValue(lifted);
      await field.press(newline);
      await expect(field).toHaveValue(ended);
      await expectCaret(field, ended.length);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(lifted);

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
      await expectSent(page, world, box, field, nested);
    });
  }
}

/** Each kind of list as the newline key continues it: the first item typed, the item the key makes
 *  after it, the second item once Tab nested it under the first, the items the key makes after
 *  the second (`afterTwo`) and the third (`afterThree`), and the marker of that last empty item
 *  once the key moved it out to the first level (`outdented`). `box` is an item's box as GFM reads
 *  it, and `split` is what the key makes of `alpha` after `Br`. */
const continuations = [
  {
    kind: "bullet",
    first: "- ",
    next: "- ",
    child: "  - ",
    afterTwo: "  - ",
    afterThree: "  - ",
    outdented: "- ",
    box: null,
    alpha: "- Alpha\n- Bravo",
    split: "- Alpha\n- Br\n- avo",
  },
  {
    kind: "numbered",
    first: "1. ",
    next: "2. ",
    child: "   1. ",
    afterTwo: "   2. ",
    afterThree: "   3. ",
    outdented: "3. ",
    box: null,
    alpha: "1. Alpha\n2. Bravo",
    split: "1. Alpha\n2. Br\n3. avo",
  },
  {
    kind: "task",
    first: "- [ ] ",
    next: "- [ ] ",
    child: "  - [ ] ",
    afterTwo: "  - [ ] ",
    afterThree: "  - [ ] ",
    outdented: "- [ ] ",
    box: false,
    alpha: "- [ ] Alpha\n- [ ] Bravo",
    split: "- [ ] Alpha\n- [ ] Br\n- [ ] avo",
  },
] as const;

for (const box of [...boxes, "issue page composer"] as const) {
  for (const list of continuations) {
    // SLOW(>=2s): Opens the real writing surface, types a list with its newline key and Tab, undoes each key, then reads its stored or delivered write.
    test(`${box}: ${list.kind} list continues on the newline key, with native undo and sent Markdown`, async ({
      page,
    }) => {
      const world = await seedWritingBoxes();
      const { field, scope } = await openBox(page, world, box);
      if (box === "ask answer") {
        await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
      }
      // Enter is Send in the live composer and on the new issue page's line: Shift+Enter is their
      // newline key.
      const newline = sendsOnEnter(box) ? "Shift+Enter" : "Enter";
      const one = `${list.first}One`;
      const two = `${one}\n${list.child}Two`;
      const three = `${two}\n${list.afterTwo}Three`;
      const empty = `${three}\n${list.afterThree}`;
      const lifted = `${three}\n${list.outdented}`;
      const ended = `${three}\n\n`;
      /** The newline key at the end of `before` makes `after`, with the caret at its end. One undo
       *  takes back the key alone, with the words typed before it kept, and the key then makes
       *  `after` again. Where the key only added text, undo leaves the caret at the end of
       *  `before`; where it replaced some, undo selects that text again, and the caret goes back. */
      const continueList = async (before: string, after: string) => {
        await field.press(newline);
        await expect(field).toHaveValue(after);
        await expectCaret(field, after.length);
        await field.press("ControlOrMeta+z");
        await expect(field).toHaveValue(before);
        if (after.startsWith(before)) await expectCaret(field, before.length);
        else await caret(field, before.length);
        await field.press(newline);
        await expect(field).toHaveValue(after);
      };
      // No key the row presses before its send key sends anything.
      const sent = recordSends(page, world, box);
      await field.focus();
      if (!sendsOnEnter(box)) {
        // Shift+Enter is no newline key where Enter adds a line: it adds a plain line, with no
        // marker. Placing the caret ends the typing before it, so one undo takes back the line
        // alone.
        await field.pressSequentially(one);
        await caret(field, one.length);
        await field.press("Shift+Enter");
        await expect(field).toHaveValue(`${one}\n`);
        await field.press("ControlOrMeta+z");
        await expect(field).toHaveValue(one);
        await caret(field, one.length);
        await field.press("Shift+Enter");
        await field.pressSequentially("Two");
        await expect(field).toHaveValue(`${one}\nTwo`);
        await field.fill("");
      }
      // Real typing before each key, so the undo after it has typing to keep apart from the key.
      await field.pressSequentially(one);
      await continueList(one, `${one}\n${list.next}`);
      await field.pressSequentially("Two");
      await field.press("Tab");
      await expect(field).toHaveValue(two);
      await expectCaret(field, two.length);
      await continueList(two, `${two}\n${list.afterTwo}`);
      await field.pressSequentially("Three");
      await expect(field).toHaveValue(three);
      await continueList(three, empty);
      // On the empty last item of the sublist the newline key moves the item out to the first
      // level, as Shift+Tab does. On the empty item there it ends the list: the marker goes, and a
      // blank line parts the line from the list.
      await continueList(empty, lifted);
      await continueList(lifted, ended);
      // The words written there are a paragraph after the list, which keeps its three items. React
      // writes a controlled box's defaultValue on each change, which ends the browser's run of
      // typing, so each typed character would be an undo step of its own: one insertText is one.
      const four = `${ended}Four`;
      await page.keyboard.insertText("Four");
      await expect(field).toHaveValue(four);
      const items = [
        ["One", null, 1, list.box],
        ["Two", "One", 2, list.box],
        ["Three", "One", 2, list.box],
      ];
      expect(gfmItems(three)).toEqual(items);
      expect(gfmItems(four)).toEqual(items);
      expect(markdownBlocks(four)).toEqual(["list", "Four"]);
      // Each key is an undo step of its own, after the words and before the step of the key that
      // made the empty item.
      for (const step of [ended, lifted, empty, three]) {
        await field.press("ControlOrMeta+z");
        await expect(field).toHaveValue(step);
      }
      await expectCaret(field, three.length);

      // Inside an item's words the newline key splits the item there: the next item, a number
      // counting on and a task getting an empty box, takes the rest of the line, and the words
      // typed next go before it.
      const inWords = list.alpha.indexOf("Bravo") + "Br".length;
      await field.fill(list.alpha);
      await caret(field, inWords);
      await field.press(newline);
      await expect(field).toHaveValue(list.split);
      await expectCaret(field, list.split.indexOf("avo"));
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(list.alpha);
      await caret(field, inWords);
      await field.press(newline);
      const zed = list.split.replace("avo", "Zedavo");
      await field.pressSequentially("Zed");
      await expect(field).toHaveValue(zed);
      expect(gfmItems(zed)).toEqual([
        ["Alpha", null, 1, list.box],
        ["Br", null, 1, list.box],
        ["Zedavo", null, 1, list.box],
      ]);

      // At the end of a list item, Enter still sends where it sends, and Ctrl/Cmd+Enter elsewhere.
      // Each earlier key is long past the task a send of its own would have left in.
      await field.fill(three);
      expect(sent).toEqual([]);
      await expectSent(page, world, box, field, three);
      // The record holds this send, so it would have held a send an earlier key made.
      expect(sent).not.toEqual([]);
    });
  }
}

// The newline key on an empty item and inside an item's words, in the comment box, as the
// document editor's Enter does there. On an empty item of the first level with an item after it,
// the key ends the list there: the marker goes, and a blank line goes between the line and each
// item before and after it, so the words typed there are a paragraph between two lists. On an
// empty item of a sublist with an item after it, the marker goes and the line stays in the parent
// item at its content column, with a blank line before and after it, so the words typed there are
// a paragraph of the parent between its two sublists. On the empty last item of a sublist the key
// moves the item out to the first level, as Shift+Tab does. Inside an item's words the key splits
// the item there: the next item takes the rest of the line, a number counting on and a task
// getting an empty box, the items after it keep their numbers, and the words typed next go before
// the moved words. The box keeps the focus, and one undo takes back the key. `path` leads from the
// top of the typed Markdown to the node whose `blocks` CommonMark reads.
for (const { after, at, before, blocks, items, path, rule, to, typed, word } of [
  {
    rule: "on an empty item of the first level between two items ends the list there",
    before: "- One\n- \n- Three",
    at: "- One\n- ".length,
    after: "- One\n\n\n\n- Three",
    to: "- One\n\n".length,
    word: "Two",
    typed: "- One\n\nTwo\n\n- Three",
    items: [
      ["One", null, 1, null],
      ["Three", null, 1, null],
    ],
    path: [],
    blocks: ["list", "Two", "list"],
  },
  {
    rule: "on an empty item of a sublist with an item after it leaves a paragraph of the parent",
    before: "- Parent\n  - Before\n  - \n  - Tail",
    at: "- Parent\n  - Before\n  - ".length,
    after: "- Parent\n  - Before\n\n  \n\n  - Tail",
    to: "- Parent\n  - Before\n\n  ".length,
    word: "Zed",
    typed: "- Parent\n  - Before\n\n  Zed\n\n  - Tail",
    items: [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Tail", "Parent", 2, null],
    ],
    path: [0, 0],
    blocks: ["Parent", "list", "Zed", "list"],
  },
  {
    rule: "on the empty last item of a sublist moves it out to the first level",
    before: "- Parent\n  - Before\n  - ",
    at: "- Parent\n  - Before\n  - ".length,
    after: "- Parent\n  - Before\n- ",
    to: "- Parent\n  - Before\n- ".length,
    word: "Zed",
    typed: "- Parent\n  - Before\n- Zed",
    items: [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Zed", null, 1, null],
    ],
    path: [],
    blocks: ["list"],
  },
  {
    rule: "inside a numbered item's words splits it",
    before: "1. Bravo\n2. Tail",
    at: "1. Br".length,
    after: "1. Br\n2. avo\n2. Tail",
    to: "1. Br\n2. ".length,
    word: "Zed",
    typed: "1. Br\n2. Zedavo\n2. Tail",
    items: [
      ["Br", null, 1, null],
      ["Zedavo", null, 1, null],
      ["Tail", null, 1, null],
    ],
    path: [],
    blocks: ["list"],
  },
  {
    rule: "inside a checked task's words splits it into a checked and an unchecked task",
    before: "- [x] Bravo",
    at: "- [x] Br".length,
    after: "- [x] Br\n- [ ] avo",
    to: "- [x] Br\n- [ ] ".length,
    word: "Zed",
    typed: "- [x] Br\n- [ ] Zedavo",
    items: [
      ["Br", null, 1, true],
      ["Zedavo", null, 1, false],
    ],
    path: [],
    blocks: ["list"],
  },
] as const) {
  // SLOW(>=2s): Opens a real comment, presses Enter in a list, undoes it, and types where it left the caret.
  test(`comment: the newline key ${rule}: ${JSON.stringify(before)}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await expectCaret(field, to);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
    // Undo selects again what the key's edit replaced, which can reach past the caret, so the
    // caret goes back where it was.
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await field.pressSequentially(word);
    await expect(field).toHaveValue(typed);
    expect(gfmItems(typed)).toEqual(items);
    expect(markdownBlocks(typed, ...path)).toEqual(blocks);
  });
}

// Words typed at the start of the outer item's words on a line of two markers, right before the
// inner marker, go on the outer item's own line, and the inner marker moves to a line of its own
// at the outer item's content column, as the document editor's outer item holds an empty
// paragraph before its sublist. The literal start of that line stands at the start of the outer
// item's words, as the editor has no place before them: words typed there go in at that start
// and the line keeps its outer marker. One character typed there, or a whole word inserted as one
// input, goes in with the new line and indent as one native insertText. The caret ends after
// those words, and one undo restores the text before that input. The box keeps the focus.
for (const typing of ["pressSequentially", "insertText"] as const) {
  // SLOW(>=2s): Opens a real comment, types at the start of a line of two markers and before its inner marker, and undoes each typing.
  test(`comment: words typed at the start of a line of two markers or before its inner marker go on the outer item's line: ${typing}`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    const before = "- Alpha\n- - Bravo";
    await field.fill(before);
    await expect(field).toHaveValue(before);
    expect(gfmItems(before)).toEqual([
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ]);
    const word = typing === "pressSequentially" ? "Z" : "Zed";
    const typed = `- Alpha\n- ${word}\n  - Bravo`;
    expect(gfmItems(typed)).toEqual([
      ["Alpha", null, 1, null],
      [word, null, 1, null],
      ["Bravo", word, 2, null],
    ]);
    for (const at of ["- Alpha\n".length, "- Alpha\n- ".length]) {
      await caret(field, at);
      await expectCaret(field, at);
      if (typing === "pressSequentially") await field.pressSequentially(word);
      else await page.keyboard.insertText(word);
      await expect(field).toHaveValue(typed);
      await expectCaret(field, `- Alpha\n- ${word}`.length);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(before);
      await expect(field).toBeFocused();
    }
  });
}

// SLOW(>=2s): Opens a real comment and composes a word with an input method at the start of a
// line of two markers and before its inner marker. Words an input method composes are typed words
// too, so they go on the outer item's line as the words typed above do, and the inner item stays
// under them: `- Zed- Bravo` reads as one item.
test("comment: words an input method composes at the start of a line of two markers or before its inner marker go on the outer item's line", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "- Alpha\n- - Bravo";
  const typed = "- Alpha\n- Zed\n  - Bravo";
  const cdp = await page.context().newCDPSession(page);
  for (const at of ["- Alpha\n".length, "- Alpha\n- ".length]) {
    await field.fill(before);
    await caret(field, at);
    await cdp.send("Input.imeSetComposition", { selectionEnd: 3, selectionStart: 3, text: "Zed" });
    await cdp.send("Input.insertText", { text: "Zed" });
    await expect(field).toHaveValue(typed);
    expect(gfmItems(await field.inputValue())).toEqual([
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
    ]);
    await expect(field).toBeFocused();
  }
});

/** The line of two markers the rows below put words into: the text before, the places they put
 *  them, at the line's start and before the inner marker, the text `Zed` gives, and the items GFM
 *  reads in it, Bravo under the outer item Zed. */
const TWO_MARKERS = {
  before: "- Alpha\n- - Bravo",
  items: [
    ["Alpha", null, 1, null],
    ["Zed", null, 1, null],
    ["Bravo", "Zed", 2, null],
  ],
  places: ["- Alpha\n".length, "- Alpha\n- ".length],
  typed: "- Alpha\n- Zed\n  - Bravo",
} as const;

// SLOW(>=2s): Opens a real comment and pastes a word from the clipboard with the paste key at the
// start of a line of two markers and before its inner marker. Pasted words are words put in at the
// caret too, so they go on the outer item's line as typed words do, as one native insertText: the
// caret ends after them, and one undo restores the text before the paste.
test("comment: words pasted at the start of a line of two markers or before its inner marker go on the outer item's line", async ({
  context,
  page,
}) => {
  const { before, items, places, typed } = TWO_MARKERS;
  expect(gfmItems(typed)).toEqual(items);
  const world = await seedWritingBoxes();
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const { field } = await openBox(page, world, "comment");
  await page.evaluate(() => navigator.clipboard.writeText("Zed"));
  for (const at of places) {
    await field.fill(before);
    await caret(field, at);
    await field.press("ControlOrMeta+V");
    await expect(field).toHaveValue(typed);
    await expectCaret(field, "- Alpha\n- Zed".length);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
    await expect(field).toBeFocused();
  }
});

// SLOW(>=2s): Opens a real spec and a real comment and pastes ` Zed`, words that start with a blank,
// into the outer item of a line of two markers: in the editor into the item's empty paragraph
// above Bravo, in the box at the line's start and before the inner marker. The editor keeps Bravo
// under the outer item, as words typed there key by key do in the box; the box keeps the same
// items, depths and words, and the focus.
test("comment: words pasted with a blank before them on a line of two markers keep the inner item, as the editor does", async ({
  context,
  page,
}) => {
  const { before } = TWO_MARKERS;
  const world = await seedWritingBoxes();
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const issue = await createIssue({ project: "CORE", spec: `${before}\n`, title: "Paste a blank" });
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await openSpec(page, issue.key, "Bravo");
  const editor = documentEditor(page);
  await placeCaretIn(editor, "before", "Bravo");
  await page.keyboard.press("ArrowUp");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["", 0], focus: ["", 0] });
  await page.evaluate(() => navigator.clipboard.writeText(" Zed"));
  const unpasted = gfmItems(await stored());
  await page.keyboard.press("ControlOrMeta+V");
  let editorItems = unpasted;
  await expect
    .poll(async () => {
      editorItems = gfmItems(await stored());
      return editorItems;
    })
    .not.toEqual(unpasted);
  expect(editorItems).toEqual([
    ["Alpha", null, 1, null],
    ["Zed", null, 1, null],
    ["Bravo", "Zed", 2, null],
  ]);

  const { field } = await openBox(page, world, "comment");
  await page.evaluate(() => navigator.clipboard.writeText(" Zed"));
  for (const at of TWO_MARKERS.places) {
    await field.fill(before);
    await caret(field, at);
    await field.press("ControlOrMeta+V");
    expect(gfmItems(await field.inputValue())).toEqual(editorItems);
    await expect(field).toBeFocused();
  }
});

// SLOW(>=2s): Opens a real comment and puts ` Zed`, words that start with a blank, at the start of a
// line of two markers and before its inner marker: typed key by key, as one inserted text, and
// written with an input method (Chrome DevTools, so Chromium only). Each way keeps Bravo under the
// outer item Zed, as the row above reads the editor's paste, and the focus stays in the box.
for (const way of ["pressSequentially", "insertText", "composition"] as const) {
  test(`comment: words with a blank before them on a line of two markers keep the inner item: ${way}`, async ({
    page,
  }) => {
    const { before, items, places } = TWO_MARKERS;
    const words = " Zed";
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    const cdp = way === "composition" ? await page.context().newCDPSession(page) : undefined;
    for (const at of places) {
      await field.fill(before);
      await caret(field, at);
      if (way === "pressSequentially") await field.pressSequentially(words);
      else if (way === "insertText") await page.keyboard.insertText(words);
      else {
        await cdp?.send("Input.imeSetComposition", {
          selectionEnd: words.length,
          selectionStart: words.length,
          text: words,
        });
        await cdp?.send("Input.insertText", { text: words });
      }
      expect(gfmItems(await field.inputValue())).toEqual(items);
      await expect(field).toBeFocused();
    }
  });
}

// SLOW(>=2s): Opens a real spec and a real comment where the line of two markers has more under
// it: Kid, a sublist of the inner item Bravo, or Second, an item after Bravo in the outer item's
// sublist. It pastes ` Zed`, words that start with a blank, into the editor's outer item, in its
// empty paragraph above Bravo, and puts the same words into the box at the line's start and
// before the inner marker, typed key by key and pasted. The editor keeps Kid under Bravo and
// Second beside Bravo under Zed; the box keeps the same items, depths and words, and the focus.
for (const [before, items] of [
  [
    "- Alpha\n- - Bravo\n    - Kid",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
      ["Kid", "Bravo", 3, null],
    ],
  ],
  [
    "- Alpha\n- - Bravo\n  - Second",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
      ["Second", "Zed", 2, null],
    ],
  ],
] as const) {
  test(`comment: words with a blank before them on a line of two markers keep what is under it, as the editor does: ${JSON.stringify(before)}`, async ({
    context,
    page,
  }) => {
    const words = " Zed";
    const world = await seedWritingBoxes();
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const issue = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: "A blank before a sublist",
    });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Bravo");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "before", "Bravo");
    await page.keyboard.press("ArrowUp");
    expect(await selectionInEditor(editor)).toEqual({ anchor: ["", 0], focus: ["", 0] });
    await page.evaluate((text) => navigator.clipboard.writeText(text), words);
    const unpasted = gfmItems(await stored());
    await page.keyboard.press("ControlOrMeta+V");
    let editorItems = unpasted;
    await expect
      .poll(async () => {
        editorItems = gfmItems(await stored());
        return editorItems;
      })
      .not.toEqual(unpasted);
    expect(editorItems).toEqual(items);

    const { field } = await openBox(page, world, "comment");
    await page.evaluate((text) => navigator.clipboard.writeText(text), words);
    for (const way of ["typed", "pasted"] as const) {
      for (const at of TWO_MARKERS.places) {
        await field.fill(before);
        await caret(field, at);
        if (way === "typed") await field.pressSequentially(words);
        else await field.press("ControlOrMeta+V");
        expect(gfmItems(await field.inputValue()), `${way} at ${at}`).toEqual(editorItems);
        await expect(field).toBeFocused();
      }
    }
  });
}

// SLOW(>=2s): Opens a real spec and a real comment holding a line of two markers indented under
// Alpha, and presses Shift+Tab with the caret at the start of Bravo's words, the inner item, in
// each one. The editor lifts Bravo beside the emptied outer item under Alpha and writes a blank
// line before that empty item, which cannot interrupt Alpha's words; the box must keep the same
// items, depths and words, Alpha's words among them, keep the focus, and one undo takes back the
// key.
test("comment: Shift+Tab on the inner item of an indented line of two markers keeps the items, as the editor does", async ({
  page,
}) => {
  const before = "- Alpha\n  - - Bravo\n  - Charlie\n- Delta";
  const world = await seedWritingBoxes();
  const issue = await createIssue({
    project: "CORE",
    spec: `${before}\n`,
    title: "Lift the inner item of two markers",
  });
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await openSpec(page, issue.key, "Delta");
  const editor = documentEditor(page);
  await placeCaretIn(editor, "before", "Bravo");
  const unmoved = gfmItems(await stored());
  await page.keyboard.press("Shift+Tab");
  let editorItems = unmoved;
  await expect
    .poll(async () => {
      editorItems = gfmItems(await stored());
      return editorItems;
    })
    .not.toEqual(unmoved);
  expect(editorItems).toEqual([
    ["Alpha", null, 1, null],
    ["", "Alpha", 2, null],
    ["Bravo", "Alpha", 2, null],
    ["Charlie", "Alpha", 2, null],
    ["Delta", null, 1, null],
  ]);

  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, before.indexOf("Bravo"));
  await field.press("Shift+Tab");
  expect(gfmItems(await field.inputValue())).toEqual(editorItems);
  await expect(field).toBeFocused();
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
});

for (const before of [
  "- Alpha\n- Zed\n\n  - \n- Charlie",
  "- Alpha\n- Zed\n\n  2. Kid\n- Charlie",
] as const) {
  // SLOW(>=2s): Opens a real spec and a real comment and presses Enter at the end of Zed's words
  // in each one. Zed goes on after a blank line with a sublist whose first item cannot interrupt
  // a paragraph. The editor's Enter gives the new item that sublist, and right after the key
  // CommonMark reads the box's text as the items, depths and words of the Markdown the editor
  // stores; the box keeps the focus, and one undo takes back the key.
  test(`comment: the newline key at the end of an item's words that a blank line and a sublist follow gives the new item that sublist, as the editor does: ${JSON.stringify(before)}`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const issue = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: "Split before a sublist after a blank line",
    });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Charlie");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", "Zed");
    const unsplit = gfmItems(await stored());
    await page.keyboard.press("Enter");
    let editorItems = unsplit;
    await expect
      .poll(async () => {
        editorItems = gfmItems(await stored());
        return editorItems;
      })
      .not.toEqual(unsplit);

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("Zed") + "Zed".length);
    await field.press("Enter");
    expect(gfmItems(await field.inputValue())).toEqual(editorItems);
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

// SLOW(>=2s): Opens a real comment and drags the word of a comment on the page, selected, with the
// mouse to the start of a line of two markers and to the place before its inner marker. Dropped
// words are words put in at the caret too, so they go on the outer item's line as typed words do.
// The box reads them once the browser has dropped them, so the browser's drop is one undo step
// and the box's change a second: the first undo gives the browser's own dropped text, and the
// next the text before the drop. The word is dragged out of text no one can edit, so the drop
// copies it and leaves the comment as it was.
test("comment: words dropped at the start of a line of two markers or before its inner marker go on the outer item's line", async ({
  page,
}) => {
  const { before, items, places, typed } = TWO_MARKERS;
  expect(gfmItems(typed)).toEqual(items);
  const world = await seedWritingBoxes();
  await createComment(world.host, { body: "Zed" });
  const { field } = await openBox(page, world, "comment");
  const word = page.getByRole("list", { name: "Conversation turns" }).getByText("Zed", {
    exact: true,
  });
  await expect(word).toHaveCount(1);
  for (const at of places) {
    await field.fill(before);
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
    await expect(field).toHaveValue(typed);
    await expect(word).toHaveText("Zed");
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(`${before.slice(0, at)}Zed${before.slice(at)}`);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  }
});

// SLOW(>=2s): Opens a real spec and a real comment, presses Enter on the empty last task of a
// sublist in each one, types the moved item's words, and compares the items GFM reads in the
// Markdown the document stores and in the box's text. Markdown reads no empty task back as a
// task, so the spec's last task holds Tail, which the editor's own Backspace deletes. The editor's
// Enter moves the empty task out to the first level and keeps it a task with an unchecked box,
// as Shift+Tab keeps it a task and as the box's newline key writes it; the box keeps the focus.
test("comment: the newline key on the empty last task of a sublist moves it out to the first level as an unchecked task, as the editor does", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const issue = await createIssue({
    project: "CORE",
    spec: "- [ ] Parent\n  - [ ] Before\n  - [ ] Tail\n",
    title: "Lift an empty task",
  });
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await openSpec(page, issue.key, "Tail");
  const editor = documentEditor(page);
  expect(gfmItems(await stored())).toEqual([
    ["Parent", null, 1, false],
    ["Before", "Parent", 2, false],
    ["Tail", "Parent", 2, false],
  ]);
  await placeCaretIn(editor, "after", "Tail");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["Tail", 4], focus: ["Tail", 4] });
  for (let press = 0; press < "Tail".length; press += 1) await page.keyboard.press("Backspace");
  // The last item of the sublist is empty, still a task, and holds the caret.
  await expect
    .poll(() => listItems(editor))
    .toEqual([
      ["Parent", null],
      ["Before", "Parent"],
      ["", "Parent"],
    ]);
  await expect(editor.locator("li").nth(2)).toHaveAttribute("data-item-type", "task");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["", 0], focus: ["", 0] });
  await page.keyboard.press("Enter");
  await page.keyboard.type("Zed");
  // The document stores the edit a moment after the keys, and GFM then reads an item Zed.
  let editorItems: readonly GfmItem[] = [];
  await expect
    .poll(async () => {
      editorItems = gfmItems(await stored());
      return editorItems.some(([words]) => words === "Zed");
    })
    .toBe(true);
  expect(editorItems).toEqual([
    ["Parent", null, 1, false],
    ["Before", "Parent", 2, false],
    ["Zed", null, 1, false],
  ]);

  const { field } = await openBox(page, world, "comment");
  const before = "- [ ] Parent\n  - [ ] Before\n  - [ ] ";
  await field.fill(before);
  await caret(field, before.length);
  await field.press("Enter");
  await expect(field).toHaveValue("- [ ] Parent\n  - [ ] Before\n- [ ] ");
  await expect(field).toBeFocused();
  await field.pressSequentially("Zed");
  const typed = "- [ ] Parent\n  - [ ] Before\n- [ ] Zed";
  await expect(field).toHaveValue(typed);
  expect(gfmItems(typed)).toEqual(editorItems);
});

// A ten-digit number is no list marker, so the newline key adds a plain line and the list keeps
// its one item.
// SLOW(>=2s): Opens a real comment and presses Enter after the largest number CommonMark reads.
test("comment: after item 999999999 the newline key adds a plain line", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.focus();
  await field.pressSequentially("999999999. One");
  await field.press("Enter");
  await expect(field).toHaveValue("999999999. One\n");
  await expectCaret(field, "999999999. One\n".length);
});

for (const box of ["agent live composer", "issue page composer"] as const) {
  // The picker leaves a modified Enter to the box, so Shift+Enter, the box's newline key, starts
  // the next item there too, keeps the focus and sends nothing.
  // SLOW(>=2s): Opens a real box that sends on Enter, opens its reference picker in a list item, and waits out the window a send would land in.
  test(`${box}: Shift+Enter with the reference picker open continues the list and sends nothing`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    const posts: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (request.method() === "POST" && /\/(messages|comments)$/.test(path)) posts.push(path);
    });
    await field.fill("- Parent\n- ");
    await field.pressSequentially("@zephyr");
    const zephyr = refPicker(page).getByRole("option", { name: /Zephyr bot/ });
    await expect(zephyr.first()).toBeVisible();
    await field.press("Shift+Enter");
    const continued = "- Parent\n- @zephyr\n- ";
    await expect(field).toHaveValue(continued);
    await expectCaret(field, continued.length);
    // A send leaves in the task of the key that made it, so 500 ms of real time is many frames
    // past where its request would show.
    await page.waitForTimeout(500);
    expect(posts).toEqual([]);
  });
}

// A box carries no key instruction and no help control of its own: the app's Keyboard shortcuts
// and the docs explain the keys. Each row names the instruction its box's placeholder carried at
// rest, and the help button the live view drew under its box. The live view's placeholder still
// names its recipient.
for (const { box, controls, instruction, recipients } of [
  {
    box: "agent live composer",
    controls: ["What the message box does"],
    instruction: "/ for send modes",
    recipients: [SESSION.title],
  },
  { box: "issue page composer", controls: [], instruction: "(Enter sends)", recipients: [] },
] as const) {
  // SLOW(>=2s): Opens a real box at rest at 1280 px and reads its placeholder and the page's buttons.
  test(`${box}: the box carries no key instruction and no help control of its own`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width: 1280 });
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    for (const recipient of recipients) {
      await expect(field).toHaveAttribute("placeholder", new RegExp(recipient));
    }
    expect(await field.getAttribute("placeholder")).not.toContain(instruction);
    for (const name of controls) {
      await expect(page.getByRole("button", { name })).toHaveCount(0);
    }
  });
}

// SLOW(>=2s): Opens the default comment form and checks the two instruction paragraphs it used to draw.
test("comment: the form carries no attachment or send-key instruction", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "comment");
  await field.fill("Agreed");
  for (const instruction of [
    "Paste or drop a picture to show it inline, or any other file to attach it.",
    "Ctrl/Cmd+Enter to send · Enter for a new line",
  ]) {
    await expect(scope.getByText(instruction, { exact: true })).toHaveCount(0);
  }
});

// SLOW(>=2s): Opens the new issue page's field and reads its real description references, including off-screen text.
test("issue page composer: the field's accessible description carries no keyboard instruction", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "issue page composer");
  const instruction =
    /\bEnter (?:sends|saves)\b|\bShift\+Enter\b|@ links|# an issue|\[\[ anything/u;
  await expect(field).toHaveAccessibleName(/^Comment\b/u);
  await expect(field).toBeEnabled();
  await expect(field).not.toHaveAccessibleDescription(instruction);
  expect(
    await field.evaluate((element) =>
      (element.getAttribute("aria-describedby") ?? "")
        .split(/\s+/u)
        .filter((id) => id !== "")
        .map((id) => element.ownerDocument.getElementById(id)?.textContent ?? "")
        .join(" ")
    )
  ).not.toMatch(instruction);
});

// SLOW(>=2s): Opens the new issue page's Send, refuses an empty press, then types and clears without sending.
test("issue page composer: Send describes its refusal at rest, after a refused press and after clearing", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "issue page composer");
  const send = scope.getByRole("button", { exact: true, name: "Send" });
  const refusal = "Type a message first.";
  const pressedReason = scope.getByRole("status").filter({ hasText: refusal });
  // Null exposes a dangling reference; an empty target stays empty rather than passing as a reason.
  const describedLines = () =>
    send.evaluate((button) =>
      (button.getAttribute("aria-describedby") ?? "")
        .split(/\s+/u)
        .filter((id) => id !== "")
        .map((id) => button.ownerDocument.getElementById(id)?.textContent?.trim() ?? null)
    );

  await expect(field).toHaveValue("");
  await expect(send).toBeDisabled();
  await expect(send).toHaveAccessibleDescription(refusal);
  await expect.poll(describedLines).toEqual([refusal]);
  await expect(pressedReason).toHaveCount(0);

  // Playwright treats aria-disabled as disabled; force makes the refused press a person can make.
  await send.click({ force: true });
  await expect(pressedReason).toHaveText(refusal);
  await expect(send).toBeDisabled();
  await expect(send).toHaveAccessibleDescription(refusal);
  await expect.poll(describedLines).toEqual([refusal]);

  await field.fill("Agreed");
  await expect(send).toBeEnabled();
  await expect(send).not.toHaveAttribute("aria-describedby");
  await expect(send).toHaveAccessibleDescription("");
  await expect.poll(describedLines).toEqual([]);
  await expect(pressedReason).toHaveCount(0);

  await field.fill("");
  await expect(send).toBeDisabled();
  await expect(send).toHaveAccessibleDescription(refusal);
  await expect.poll(describedLines).toEqual([refusal]);
  await expect(pressedReason).toHaveCount(0);
});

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

// SLOW(>=2s): Opens a real comment and presses Tab, Shift+Tab and Enter with the caret before an
// item's bold words, inside an autolink and inside a numbered marker, and Tab with the caret at
// the line start of an item whose words open bold. Tab and Shift+Tab move the item the caret
// stands in. A caret inside the words, at their start before `**` included, stays where it was,
// moved only by the indent the key adds or takes away; one before the words on their line, at the
// line's start or in the marker, goes where the document editor's stands: at the start of the
// words, past the opening delimiters of the marks they open with, also where the key moves
// nothing. The newline key there still puts its caret where the editor's stands: past the opening
// delimiters of the new item's words, before an autolink the split leaves whole, and at the start
// of the new item's words. `|` marks the caret before and after each key.
test("comment: Tab and Shift+Tab keep a caret inside the words and move one before them to their start, and the newline key puts it where the editor's stands", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  for (const [key, before, after] of [
    ["Tab", "- Alpha\n- |**Bravo**", "- Alpha\n  - |**Bravo**"],
    ["Shift+Tab", "- Alpha\n  - |**Bravo**", "- Alpha\n- |**Bravo**"],
    ["Enter", "- Alpha\n- |**Bravo**", "- Alpha\n- \n- **|Bravo**"],
    ["Tab", "- Alpha\n- a <ht|tps://example.com>", "- Alpha\n  - a <ht|tps://example.com>"],
    ["Shift+Tab", "- Alpha\n  - a <ht|tps://example.com>", "- Alpha\n- a <ht|tps://example.com>"],
    ["Enter", "- Alpha\n- a <ht|tps://example.com>", "- Alpha\n- a \n- |<https://example.com>"],
    ["Tab", "1. Alpha\n2|. Bravo", "1. Alpha\n   1. |Bravo"],
    ["Shift+Tab", "1. Alpha\n   1|. Bravo", "1. Alpha\n1. |Bravo"],
    ["Enter", "1. Alpha\n2|. Bravo", "1. Alpha\n2. \n3. |Bravo"],
    ["Tab", "|- **Bold text** Alpha", "- **|Bold text** Alpha"],
    ["Tab", "- |**Bold text** Alpha", "- |**Bold text** Alpha"],
  ] as const) {
    await field.fill(before.replace("|", ""));
    await caret(field, before.indexOf("|"));
    await field.press(key);
    await expect(field).toHaveValue(after.replace("|", ""));
    await expectCaret(field, after.indexOf("|"));
  }
});

// SLOW(>=2s): Opens a real comment and moves a selection of two list items in and out.
// A selection that touches two items moves both, as the document editor moves them, and keeps
// the same words selected; one undo takes back the last press.
test("comment: Tab and Shift+Tab move every list item a selection touches", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const flat = "- One\n- Two\n- Three";
  const nested = "- One\n  - Two\n  - Three";
  await field.fill(flat);
  await select(field, flat.indexOf("Two"), flat.length);
  await field.press("Tab");
  await expect(field).toHaveValue(nested);
  await expectSelected(field, nested.indexOf("Two"), nested.length);
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(flat);
  await expectSelected(field, flat.indexOf("Two"), flat.length);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(nested);
});

// SLOW(>=2s): Opens a real comment and presses Tab and Shift+Tab on a selection from a first item.
// Tab leaves a list's first item in place and moves the selected items after it under it, as the
// document editor does, and Shift+Tab moves them back. A selection inside the first item alone
// moves nothing, and the key still keeps the focus and adds no undo step.
test("comment: Tab on a selection that starts on a list's first item moves the items after it", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const flat = "- One\n- Two\n- Three";
  const nested = "- One\n  - Two\n  - Three";
  await field.fill(flat);
  await select(field, flat.indexOf("One"), flat.length);
  await field.press("Tab");
  await expect(field).toHaveValue(nested);
  await expectSelected(field, nested.indexOf("One"), nested.length);
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(flat);
  await expectSelected(field, flat.indexOf("One"), flat.length);
  await select(field, flat.indexOf("One"), flat.indexOf("One") + "One".length);
  await field.press("Tab");
  await expect(field).toHaveValue(flat);
  await expectSelected(field, flat.indexOf("One"), flat.indexOf("One") + "One".length);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(nested);
});

// SLOW(>=2s): Opens a real comment and moves a selection over items at two depths in and out.
// Tab leaves the selected first item of a sublist in place and moves the next selected item, with
// its child, under the item before it. Shift+Tab then lifts both selected items out of their
// sublist, and the child stays under its item. One undo takes back the Shift+Tab.
test("comment: Tab and Shift+Tab on a selection over items at different depths move what the editor moves", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "- One\n  - Two\n- Three\n  - Four";
  const indented = "- One\n  - Two\n  - Three\n    - Four";
  const outdented = "- One\n- Two\n- Three\n  - Four";
  const words = (text: string): [number, number] => [
    text.indexOf("Two"),
    text.indexOf("Three") + "Three".length,
  ];
  await field.fill(before);
  await select(field, ...words(before));
  await field.press("Tab");
  await expect(field).toHaveValue(indented);
  await expectSelected(field, ...words(indented));
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(outdented);
  await expectSelected(field, ...words(outdented));
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(indented);
});

// SLOW(>=2s): Opens a real document and a real comment, and in each one extends a caret at the
// start of Two's words with Shift+ArrowDown, which ends the selection where Three's words start.
// The selection holds none of Three's words, so the document editor moves Two alone; the comment
// box moves the same items, keeps the focus, and one undo takes back the key.
for (const [key, before, editorMoved, textareaMoved] of [
  [
    "Tab",
    "- One\n- Two\n- Three\n- Four",
    [
      ["One", null],
      ["Two", "One"],
      ["Three", null],
      ["Four", null],
    ],
    "- One\n  - Two\n- Three\n- Four",
  ],
  [
    "Shift+Tab",
    "- One\n  - Two\n  - Three\n- Four",
    [
      ["One", null],
      ["Two", null],
      ["Three", "Two"],
      ["Four", null],
    ],
    "- One\n- Two\n  - Three\n- Four",
  ],
] as const) {
  test(`comment: ${key} after Shift+ArrowDown from an item's first word moves what the editor moves`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { key: issue } = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: `Arrow boundary ${key}`,
    });
    await openSpec(page, issue, "Four");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "before", "Two");
    await page.keyboard.press("Shift+ArrowDown");
    await page.keyboard.press(key);
    expect(await listItems(editor)).toEqual(editorMoved);
    await expect(editor).toBeFocused();

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("Two"));
    await field.press("Shift+ArrowDown");
    await expectSelected(field, before.indexOf("Two"), before.indexOf("Three"));
    await field.press(key);
    await expect(field).toHaveValue(textareaMoved);
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const [key, before, moved] of [
  ["Tab", "- One\n- Two\n- Three", "- One\n  - Two\n- Three"],
  ["Shift+Tab", "- One\n  - Two\n- Three", "- One\n- Two\n- Three"],
] as const) {
  // SLOW(>=2s): Opens a real spec and a real comment, presses the key in each one and compares
  // their items. The document editor has no selectable marker, so the comment box reads both ends
  // of a selection from the start of Two's line to the start of Two's words as standing at those
  // words, and moves Two as the editor does with its caret there. The box keeps the focus, and
  // one undo takes back the key.
  test(`comment: ${key} on a selection of only Two's marker moves what the editor moves`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { key: issue } = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: `Marker selection ${key}`,
    });
    await openSpec(page, issue, "Three");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "before", "Two");
    await page.keyboard.press(key);
    const editorItems = await listItems(editor);
    await expect(editor).toBeFocused();

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await select(field, before.indexOf("\n") + 1, before.indexOf("Two"));
    await field.press(key);
    await expect(field).toHaveValue(moved);
    // CommonMark reads the box's Markdown as the editor's items; it reads no item numbers.
    expect(markdownItems(moved)).toEqual(editorItems.map((item) => item.slice(0, 2)));
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

// SLOW(>=2s): Opens a real spec and a real comment, and presses Tab on a selection in each one.
// The comment box's selection runs from inside One's words to inside Two's marker, and the
// editor's from the same place in One's words to the start of Two's words. Neither holds any of
// Two's words, so each moves One alone. The row passes whether or not the box reads an end
// inside a marker as standing at the start of that item's words, and guards that this reading
// does not pull Two in.
test("comment: Tab on a selection from One's words into Two's marker moves One alone, as the editor does", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const before = "- Zero\n- One\n- Two\n- Three";
  const { key: issue } = await createIssue({
    project: "CORE",
    spec: `${before}\n`,
    title: "Selection into a marker",
  });
  await openSpec(page, issue, "Three");
  const editor = documentEditor(page);
  // After One's first letter, then over its two other letters and the line break to Two's words.
  await placeCaretIn(editor, "after", "O");
  for (let press = 0; press < 3; press += 1) await page.keyboard.press("Shift+ArrowRight");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["One", 1], focus: ["Two", 0] });
  await page.keyboard.press("Tab");
  const editorItems = await listItems(editor);
  await expect(editor).toBeFocused();

  const moved = "- Zero\n  - One\n- Two\n- Three";
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await select(field, before.indexOf("One") + 1, before.indexOf("- Two") + 1);
  await field.press("Tab");
  await expect(field).toHaveValue(moved);
  expect(markdownItems(moved)).toEqual(editorItems.map((item) => item.slice(0, 2)));
  await expect(field).toBeFocused();
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
});

for (const [kind, before, after, editorItems] of [
  [
    "bullet",
    "- Parent\n  - First\n  - \n  - Tail",
    "- Parent\n- First\n\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "numbered",
    "1. Parent\n   1. First\n   2. \n   3. Tail",
    "1. Parent\n1. First\n\n   1. \n   2. Tail",
    [
      ["Parent", null, 1],
      ["First", null, 2],
      ["", "First", 1],
      ["Tail", "First", 2],
    ],
  ],
] as const) {
  // SLOW(>=2s): Opens a real spec and a real comment, presses Shift+Tab in each one and compares
  // their items. The comment box keeps the focus, and one undo takes back the key.
  test(`comment: Shift+Tab adopts an empty ${kind} item as the document editor does`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { key: issue } = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: `Adopted empty ${kind} item`,
    });
    await openSpec(page, issue, "Tail");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", "Fir");
    await page.keyboard.press("Shift+Tab");
    const movedItems = await listItems(editor);
    expect(movedItems).toEqual(editorItems);

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("First") + 3);
    await field.press("Shift+Tab");
    await expect(field).toHaveValue(after);
    // CommonMark reads the box's Markdown as the editor's items; it reads no item numbers.
    expect(markdownItems(after)).toEqual(movedItems.map((item) => item.slice(0, 2)));
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const { after, before, keys, paragraph, quote } of [
  {
    after: "- \n- [ ]\n  words",
    before: "- [ ]\n  words",
    keys: [],
    paragraph: "words",
    quote: "words",
  },
  {
    after: "- \n- \n  - B",
    before: "- \n  - B",
    keys: ["ArrowUp"],
    paragraph: "",
    quote: "B",
  },
] as const) {
  // SLOW(>=2s): Opens a real spec and a real comment, presses Enter at the same place in each one
  // and compares their items. On a blank marker line whose item still holds content below it,
  // the newline key splits the item as the editor's Enter does: the line keeps an empty item, and
  // the new item takes the task's box and the content. An empty task cannot be written in
  // Markdown, and the editor writes the empty item it makes as a plain item, so the box's text is
  // compared with the Markdown the document stores, as GFM reads both: each item's words, parent,
  // depth and box. The box keeps the focus, and one undo takes back the key.
  test(`comment: Enter on a blank marker line splits an item that holds more as the editor does: ${JSON.stringify(before)}`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const issue = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: "Split a blank marker line",
    });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, quote);
    const editor = documentEditor(page);
    // The editor's caret stands where the box's will, at the start of the item's words: before
    // the task's words, or in the empty paragraph the editor gives an item that opens with its
    // sublist, one line above B.
    await placeCaretIn(editor, "before", quote);
    for (const key of keys) await page.keyboard.press(key);
    expect(await selectionInEditor(editor)).toEqual({
      anchor: [paragraph, 0],
      focus: [paragraph, 0],
    });
    const unsplit = gfmItems(await stored());
    await page.keyboard.press("Enter");
    // The document stores the split a moment after the key, and GFM then reads other items.
    let editorItems = unsplit;
    await expect
      .poll(async () => {
        editorItems = gfmItems(await stored());
        return editorItems;
      })
      .not.toEqual(unsplit);

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("\n"));
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    expect(gfmItems(after)).toEqual(editorItems);
    await expect(field).toBeFocused();
    // The caret ends at the end of the new item's marker line, after its box where it has one.
    await expectCaret(field, after.indexOf("\n", after.indexOf("\n") + 1));
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const { before, last, word } of [
  { before: "1. One\n\n   More of one\n2. Two", last: "Two", word: "One" },
  { before: "- One\n\n  - Kid\n- Two", last: "Two", word: "One" },
] as const) {
  // SLOW(>=2s): Opens a real spec and a real comment, presses Enter at the end of One's words in
  // each one and compares the items GFM reads in the box's text and in the Markdown the document
  // stores. One's later content follows a blank line. The editor's Enter splits the item there, and
  // the new item takes that content and keeps every later item; the box's newline key must do so
  // too, keep the focus, and one undo takes back the key.
  test(`comment: Enter at the end of an item whose later content follows a blank line splits it as the editor does: ${JSON.stringify(before)}`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const issue = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: "Split an item before a blank line",
    });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, last);
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", word);
    const unsplit = gfmItems(await stored());
    await page.keyboard.press("Enter");
    let editorItems = unsplit;
    await expect
      .poll(async () => {
        editorItems = gfmItems(await stored());
        return editorItems;
      })
      .not.toEqual(unsplit);

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("\n"));
    await field.press("Enter");
    expect(gfmItems(await field.inputValue())).toEqual(editorItems);
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

// SLOW(>=2s): Opens a real spec and a real comment, presses Enter at the end of a checked task's
// words in each one, writes the new item's words, and compares the items GFM reads in the box's
// text and in the Markdown the document stores. The editor's Enter starts an unchecked task, as
// the box's newline key does; the box keeps the focus, one undo takes back the words, and one
// more takes back the key.
test("comment: Enter at the end of a checked task's words starts an unchecked task, as the editor does", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const before = "- [x] One\n- [ ] Two";
  const issue = await createIssue({
    project: "CORE",
    spec: `${before}\n`,
    title: "Split a checked task",
  });
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await openSpec(page, issue.key, "Two");
  const editor = documentEditor(page);
  expect(gfmItems(await stored())).toEqual([
    ["One", null, 1, true],
    ["Two", null, 1, false],
  ]);
  await placeCaretIn(editor, "after", "One");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["One", 3], focus: ["One", 3] });
  await page.keyboard.press("Enter");
  await page.keyboard.type("Zed");
  // The document stores the edit a moment after the keys, and GFM then reads an item Zed.
  let editorItems: readonly GfmItem[] = [];
  await expect
    .poll(async () => {
      editorItems = gfmItems(await stored());
      return editorItems.some(([words]) => words === "Zed");
    })
    .toBe(true);
  expect(editorItems).toEqual([
    ["One", null, 1, true],
    ["Zed", null, 1, false],
    ["Two", null, 1, false],
  ]);

  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, before.indexOf("\n"));
  await field.press("Enter");
  const split = "- [x] One\n- [ ] \n- [ ] Two";
  await expect(field).toHaveValue(split);
  // One insertText is one undo step, where React's write of the box's defaultValue would make
  // each typed character a step of its own.
  await page.keyboard.insertText("Zed");
  const typed = "- [x] One\n- [ ] Zed\n- [ ] Two";
  await expect(field).toHaveValue(typed);
  expect(gfmItems(typed)).toEqual(editorItems);
  await expect(field).toBeFocused();
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(split);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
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
