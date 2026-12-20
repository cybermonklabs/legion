/** @stack real
 * Dispatch stores or sends the Markdown written in each box, while a real browser keeps native
 * undo and focus. These rows press the box's newline key, Enter or Shift+Enter where Enter
 * sends, in each textarea where a person writes: it continues the caret's list item line, splits
 * an item's words, ends a list on an emptied item, and makes a plain new line anywhere else. In
 * an ask's option label Enter still adds an option. */
import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools";
import { fromMarkdown } from "mdast-util-from-markdown";

import { itemWords, type MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import { barAction, composer, openSpec, selectEditorText } from "./editor";
import { refPicker } from "./ref-picker";
import { expect, type Page, test } from "./textarea-list-test";
import {
  type Box,
  boxes,
  caret,
  expectCaret,
  expectSent,
  load,
  newlineKey,
  openBox,
  sendsOnEnter,
  sendTarget,
} from "./textarea-lists";
import {
  ANCHOR,
  type BoxWorld,
  keyboardOnly,
  SESSION_MENTION,
  seedWritingBoxes,
} from "./writing-boxes";

/** Each list item line the rows type, and the start of the line the newline key makes after it. */
const CONTINUED = [
  ["- One", "- "],
  ["1. One", "2. "],
  ["9) One", "10) "],
  ["* One", "* "],
  ["+ One", "+ "],
  ["- [x] One", "- [ ] "],
  ["  - One", "  - "],
  ["> - One", "> - "],
] as const;

/** Each list whose last item the rows empty: the text before the key, the text the key leaves,
 *  with the emptied line blank and the caret on a new line below it, and what CommonMark reads in
 *  that text with `Thanks` typed at the caret (`reading`). */
const EMPTIED = [
  { before: "- One\n- ", ended: "- One\n\n", read: [{ list: ["One"] }, "Thanks"] },
  { before: "- One\n  - ", ended: "- One\n\n", read: [{ list: ["One"] }, "Thanks"] },
  { before: "1. One\n1. ", ended: "1. One\n\n", read: [{ list: ["One"] }, "Thanks"] },
  { before: "- [ ] One\n- [ ] ", ended: "- [ ] One\n\n", read: [{ list: ["[ ] One"] }, "Thanks"] },
  {
    before: "> - One\n> - ",
    ended: "> - One\n> \n> ",
    read: [{ quote: [{ list: ["One"] }, "Thanks"] }],
  },
] as const;

/** The blocks CommonMark reads in `node`, in order: a list as its items' words, a quote as the
 *  blocks it holds, a paragraph as its words, and any other block as its type. */
function reading(node: MarkdownNode): unknown[] {
  return (node.children ?? []).map((block) => {
    if (block.type === "list") return { list: (block.children ?? []).map(itemWords) };
    if (block.type === "blockquote") return { quote: reading(block) };
    if (block.type === "paragraph")
      return (block.children ?? []).map((n) => n.value ?? "").join("");
    return block.type;
  });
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

for (const box of boxes) {
  // SLOW(>=2s): Opens the real writing box, then types each list item line and presses its newline key, undoes it and presses it again.
  test(`${box}: the newline key continues each list item form`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    const newline = newlineKey(box);
    for (const [line, next] of CONTINUED) {
      const continued = `${line}\n${next}`;
      await field.fill("");
      await field.pressSequentially(line);
      await field.press(newline);
      await expect(
        field,
        `the newline key continues the list after ${JSON.stringify(line)}`
      ).toHaveValue(continued);
      await expectCaret(field, continued.length);
      await field.press("ControlOrMeta+z");
      await expect(
        field,
        `one undo takes back the newline key after ${JSON.stringify(line)}`
      ).toHaveValue(line);
      await expectCaret(field, line.length);
      await field.press(newline);
      await field.pressSequentially("Two");
      await expect(field).toHaveValue(`${continued}Two`);
    }
  });

  // SLOW(>=2s): Opens the real writing box, presses its newline key inside an item's words, after a fence, on a plain line and before a marker, undoing each list key, then picks a reference with Enter and sends.
  test(`${box}: the newline key splits an item's words, reads only the caret's line and makes a plain line elsewhere, and Enter picks and sends as before`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field, scope } = await openBox(page, world, box);
    const newline = newlineKey(box);
    const sent = recordSends(page, world, box);
    // Each press of the newline key at `at` in `before` gives `after` with the caret at `to`, and
    // one undo takes back each press that continues a list; a plain new line is undone as at
    // `main`, with the typing before it. A fence that opens above the item leaves the item's line a
    // list item line to the key, which reads no other line.
    for (const [before, at, after, to, listed] of [
      ["- Alpha", "- Al".length, "- Al\n- pha", "- Al\n- ".length, true],
      ["```\n- b", "```\n- b".length, "```\n- b\n- ", "```\n- b\n- ".length, true],
      ["Plain words", "Plain".length, "Plain\n words", "Plain\n".length, false],
      ["- One", 0, "\n- One", 1, false],
    ] as const) {
      await field.fill(before);
      await caret(field, at);
      await field.press(newline);
      await expect(field, `the newline key at ${at} of ${JSON.stringify(before)}`).toHaveValue(
        after
      );
      await expectCaret(field, to);
      if (!listed) continue;
      await field.press("ControlOrMeta+z");
      await expect(
        field,
        `one undo after the newline key in ${JSON.stringify(before)}`
      ).toHaveValue(before);
      await expectCaret(field, at);
    }

    if (box !== "message") {
      // The new thread's Message box has no reference picker: `@` there is a letter.
      await field.fill("- Parent\n- ");
      await keyboardOnly(field);
      await caret(field, "- Parent\n- ".length);
      await field.pressSequentially("@zephyr");
      await expect(refPicker(page).getByRole("option", { name: /^Zephyr bot/ })).toBeVisible();
      await field.press("Enter");
      await expect(field, "Enter picks the reference and adds no line").toHaveValue(
        new RegExp(`^- Parent\\n- ${SESSION_MENTION.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")} ?$`)
      );
      await expect(field).toBeFocused();
    }

    if (sendsOnEnter(box)) {
      expect(sent, "no key before the send sent anything").toEqual([]);
      await field.fill("- One");
      await caret(field, "- One".length);
      await expectSent(page, world, box, field, "- One");
      return;
    }
    // Where Enter is the newline key, Shift+Enter makes a plain new line.
    await field.fill("- One");
    await caret(field, "- One".length);
    await field.press("Shift+Enter");
    await expect(field, "Shift+Enter after - One").toHaveValue("- One\n");
    await field.pressSequentially("Two");
    await expect(field).toHaveValue("- One\nTwo");
    expect(sent, "no key sent anything").toEqual([]);
    if (box === "ask answer") await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
    await expectSent(page, world, box, field, "- One\nTwo");
  });

  for (const { before, ended, read } of EMPTIED) {
    const emptied = before.slice(before.lastIndexOf("\n") + 1);
    // SLOW(>=2s): Opens the real writing box, presses its newline key on an emptied item, undoes it, types below it and reads what Dispatch stored or delivered.
    test(`${box}: on an emptied ${JSON.stringify(emptied)} item the newline key ends the list, and words typed below are a paragraph after it`, async ({
      page,
    }) => {
      const world = await seedWritingBoxes();
      const { field, scope } = await openBox(page, world, box);
      if (box === "ask answer") {
        await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
      }
      const newline = newlineKey(box);
      await field.fill(before);
      await caret(field, before.length);
      await field.press(newline);
      await expect(field, `the newline key on the emptied ${JSON.stringify(emptied)}`).toHaveValue(
        ended
      );
      await expectCaret(field, ended.length);
      await field.press("ControlOrMeta+z");
      await expect(field, "one undo takes back the newline key").toHaveValue(before);
      await expectCaret(field, before.length);
      await field.press(newline);
      await expect(field).toHaveValue(ended);
      await field.pressSequentially("Thanks");
      const written = `${ended}Thanks`;
      await expect(field).toHaveValue(written);
      expect(reading(fromMarkdown(written)), "what CommonMark reads in the box's text").toEqual(
        read
      );
      // Dispatch's composers send no draft whose every line is quoted: a quote is the words a
      // message answers (`ownWords` in `web/src/features/threads/quote-reply.ts`).
      if (written.split("\n").some((line) => !/^ {0,3}>/.test(line))) {
        await expectSent(page, world, box, field, written);
      }
    });
  }
}

// SLOW(>=2s): Opens the real decline dialog, loads an item one character under the note's length limit and presses the newline key at its end.
test(`decline note: one character under the note's ${DISPATCH_EVENT_BODY_MAX}-character limit, the newline key after "- One" writes only the line break that fits`, async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "decline note");
  await expect(field, "the note's length limit").toHaveAttribute(
    "maxlength",
    String(DISPATCH_EVENT_BODY_MAX)
  );
  const item = "- One ".padEnd(DISPATCH_EVENT_BODY_MAX - 1, "a");
  await load(field, item);
  await caret(field, item.length);
  await field.press("Enter");
  // The next item's marker does not fit, so the key leaves the press to the browser, whose own
  // newline does (`textareaListNewline`).
  await expect(field, "the newline key at the note's length limit").toHaveValue(`${item}\n`);
});

// SLOW(>=2s): Opens the spec's margin compose as an ask, types a list item in the first option's label and presses Enter, then Shift+Enter, there.
// The label adds an option on Enter, with Shift or without, as at `main`: the host takes the key
// before the newline key's list edit would (`MentionComposer`'s option label).
test("ask option label: Enter and Shift+Enter each add an option, and the label keeps its list item", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await openSpec(page, world.host, ANCHOR);
  await selectEditorText(page, ANCHOR);
  await barAction(page, "Ask");
  const label = (option: number) =>
    composer(page).getByRole("textbox", { exact: true, name: `Option ${option} label` });
  await label(1).pressSequentially("- One");
  await expect(label(2)).toHaveCount(0);
  for (const [key, added] of [
    ["Enter", 2],
    ["Shift+Enter", 3],
  ] as const) {
    await caret(label(1), "- One".length);
    await label(1).press(key);
    await expect(label(added), `${key} in the option label adds option ${added}`).toBeVisible();
    await expect(label(1), `${key} leaves the option label's text`).toHaveValue("- One");
  }
});
