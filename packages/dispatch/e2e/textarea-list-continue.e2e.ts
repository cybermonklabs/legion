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
import { expect, type Locator, type Page, test } from "./textarea-list-test";
import {
  type Box,
  boxes,
  caret,
  expectCaret,
  expectSent,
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

declare global {
  interface Window {
    /** Each press of the newline key the timing row makes: its keydown's time, and the time of a
     *  task queued in the first animation frame after the press changed the box's text. */
    __newlineAnswers?: { pressed: number[]; shown: number[] };
  }
}

/** A made-up text of 31,990 characters, which leaves room under the boxes' 32,000 for what the key
 *  writes: an item `* a…` and then a block of lines again and again, its last line `\t1)` an empty
 *  list item. The key on that line reads it alone, however much text stands above it. */
const LONG_BLOCK = "\n  *\n   > - -\n\ta\n\t1)";
const LONG_BLOCKS = LONG_BLOCK.repeat(Math.floor((31_990 - "* a".length) / LONG_BLOCK.length));
const LONG_TEXT = `* ${"a".repeat(31_990 - "* ".length - LONG_BLOCKS.length)}${LONG_BLOCKS}`;

/** The key answers within this long at the ninth-fastest of `PRESSES` presses. */
const ANSWER_MS = 200;
const PRESSES = 10;
/** The longest a press of the newline key may take to return. The browser answers a press once
 *  the page's handlers for it have run, so a handler that runs longer holds the page, and the
 *  timing row fails at its own assertion rather than at its timeout (`pressWithin`). */
const PRESS_MS = 2_000;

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

function newlineKey(box: Box): "Enter" | "Shift+Enter" {
  return sendsOnEnter(box) ? "Shift+Enter" : "Enter";
}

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

/** Writes `text` into `field` as a restored draft does, in one write of the box's value: `fill`
 *  types it as input, which on a text of the box's size outlasts Playwright's 45 s action
 *  timeout. */
async function load(field: Locator, text: string): Promise<void> {
  await field.evaluate((textarea, value) => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
      textarea,
      value
    );
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  }, text);
  await expect(field).toHaveValue(text);
}

/** Presses `key` in `field`, and fails the row where the press has not returned within
 *  `PRESS_MS`. A press left running when the row fails ends with its page. */
async function pressWithin(field: Locator, key: string, press: number): Promise<void> {
  const timeUp = Promise.withResolvers<boolean>();
  const timer = setTimeout(() => timeUp.resolve(false), PRESS_MS);
  const returned = await Promise.race([field.press(key).then(() => true), timeUp.promise]);
  clearTimeout(timer);
  expect(returned, `the newline key's press ${press} returned within ${PRESS_MS / 1000} s`).toBe(
    true
  );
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

for (const box of boxes) {
  // SLOW(>=2s): Opens the real writing box, loads a text of the box's size and presses its newline key ten times at its end, undoing each press.
  test(`${box}: the newline key at the end of a long text's last list item answers within ${ANSWER_MS} ms at the ninth-fastest of ${PRESSES} presses`, async ({
    page,
  }, info) => {
    test.setTimeout(180_000);
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    const newline = newlineKey(box);
    // Each press's keydown time, caught in the capture phase before the box sees the key, and
    // the time of a task queued in the first animation frame after the box's text changed, which
    // runs once that frame is drawn. Both are the page's clock. The load and the undo between
    // presses change the text too, so only the change a press makes counts.
    await field.evaluate((textarea) => {
      const record = { pressed: [] as number[], shown: [] as number[] };
      window.__newlineAnswers = record;
      let pressed = false;
      window.addEventListener(
        "keydown",
        (event) => {
          if (event.key !== "Enter" || event.target !== textarea) return;
          record.pressed.push(event.timeStamp);
          pressed = true;
        },
        { capture: true }
      );
      textarea.addEventListener("input", () => {
        if (!pressed) return;
        pressed = false;
        requestAnimationFrame(() => setTimeout(() => record.shown.push(performance.now()), 0));
      });
    });
    const ended = `${LONG_TEXT.slice(0, LONG_TEXT.lastIndexOf("\n") + 1)}\n`;
    await load(field, LONG_TEXT);
    const results: boolean[] = [];
    for (let press = 1; press <= PRESSES; press += 1) {
      await caret(field, LONG_TEXT.length);
      await pressWithin(field, newline, press);
      await expect
        .poll(() => page.evaluate(() => window.__newlineAnswers?.shown.length ?? 0), {
          message: `the newline key's press ${press} landed in the box`,
          timeout: 15_000,
        })
        .toBe(press);
      results.push((await field.inputValue()) === ended);
      await field.press("ControlOrMeta+z");
      await expect(field, `one undo takes back press ${press}`).toHaveValue(LONG_TEXT);
    }
    const record = await page.evaluate(() => window.__newlineAnswers);
    const answers = (record?.shown ?? []).map((at, index) => at - (record?.pressed[index] ?? at));
    await info.attach("newline key answers in ms", {
      body: JSON.stringify(answers),
      contentType: "application/json",
    });
    const ninthFastest = [...answers].sort((one, two) => one - two)[PRESSES - 2];
    expect(
      ninthFastest,
      `the newline key answered within ${ANSWER_MS} ms at the ninth-fastest of ${PRESSES} presses: ${answers.map(Math.round).join(", ")} ms`
    ).toBeLessThanOrEqual(ANSWER_MS);
    expect(results, "each press ended the list on the text's last line").toEqual(
      Array(PRESSES).fill(true)
    );
  });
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
