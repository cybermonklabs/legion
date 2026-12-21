/** @stack real
 * Dispatch serves each seeded box, while a real browser draws it. These rows read that no box
 * carries help text or a help control of its own, that each box's close key still acts with the
 * caret in a list item, that the app's list of keys names the list keys and the way out, and the
 * new issue page's Send. */

import { COMPOSER_WORDS } from "../web/src/features/conversation/composer-words";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { marginCard } from "./editor";
import { inboxRow } from "./inbox-pane";
import { filterRow } from "./issue-page";
import { expectIssuePageDrawn, expectOpeningLanded, focusRow, rowAct } from "./issue-page-g";
import { composerTarget } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { openedRecord, recordBox, recordEntry, threadsPath } from "./issue-page-threads";
import { expect, test } from "./textarea-list-test";
import { boxes, caret, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

/** The list keys and the way out as the app's list of keys names them, with their keys. */
const LIST_KEYS = [
  [
    "With the cursor in or after a list item's words, end the line there and start the next item",
    ["Enter", "Shift+Enter"],
  ],
  [
    "With the cursor at the end of a list item that holds only its marker, end the list",
    ["Enter", "Shift+Enter"],
  ],
  ["Indent a list item", ["Tab"]],
  ["Outdent a list item", ["Shift+Tab"]],
  ["Leave a list to the next control", ["Control+M", "Tab"]],
  ["Leave a list to the previous control", ["Control+M", "Shift+Tab"]],
] as const;

/** Words of help text that name a key or explain one: a key's name or sign, or a reference
 *  trigger and what it opens, as "/ for commands", "@ links", "# an issue" or "[[ anything"
 *  would. */
const KEY_NAMES =
  /\b(?:Enter|Return|Tab|Shift|Alt|Option|Ctrl|Control|Cmd|Command|Esc|Escape)\b|[⌘⇧↵]|(?:^|[\s,(])(?:[/!@#]|\[\[) (?:for|links?|an? issue|anything)\b/u;

/** Words of a help control or a help sentence that names no key: help or the keys offered, what
 *  a part does ("What the message box does"), or how to send or attach ("Paste or drop a picture
 *  to show it inline, or any other file to attach it."). */
const HELP_WORDS =
  /\b(?:help|keys|keyboard|shortcuts?|to send|to attach|paste or drop)\b|\bwhat\b[^.?!\n]*\bdoes\b/iu;

/** A list item, and the same item after Tab nests it under the one before. */
const LIST = "- Parent\n- Target";
const NESTED = "- Parent\n  - Target";

// SLOW(>=2s): Opens the new issue page, then its list of keys with the Keys control and with `?`.
test("issue page: Keys and ? open the list of keys, which names the list keys and the way out", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await withIssuePage(page.context(), "alice");
  await page.goto(`/issues/${world.host}/conversation`);
  await expectIssuePageDrawn(page);
  const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  for (const opener of ["Keys", "?"] as const) {
    if (opener === "Keys") {
      await filterRow(page).getByRole("button", { exact: true, name: CONTROL_LABELS.keys }).click();
    } else {
      await page.locator("body").focus();
      await page.keyboard.press("?");
    }
    await expect(keys, `${opener} opens the list of keys`).toBeVisible();
    const writing = keys.getByRole("region", { exact: true, name: "Writing" });
    for (const [label, pressed] of LIST_KEYS) {
      const row = writing.getByRole("listitem").filter({ hasText: label });
      await expect(row.locator("kbd"), `${opener}: ${label}`).toHaveText([...pressed]);
    }
    await page.keyboard.press("Escape");
    await expect(keys).toBeHidden();
  }
});

for (const box of boxes) {
  // SLOW(>=2s): Opens the real box at 1280 px, reads the description, names, attributes and words of every element in its area, at rest and with the caret in a list item.
  // The area's text is read one text node at a time, shown or visually hidden, so words of two
  // elements side by side stay two words, and what a description points to is read whether it is
  // drawn or not. On a phone the live view also draws a control named Show keyboard or Hide
  // keyboard, which puts the phone's own keyboard away and explains nothing, and these words
  // would refuse it; AgentThread.tsx draws it only on a phone (`phone &&`), so not at this width.
  test(`${box}: no help text or help control on the box or in its area`, async ({ page }) => {
    await page.setViewportSize({ height: 844, width: 1280 });
    const world = await seedWritingBoxes();
    const { field, scope } = await openBox(page, world, box);
    for (const state of ["at rest", "with the caret in a list item"] as const) {
      if (state !== "at rest") {
        await field.fill("- One");
        await caret(field, "- One".length);
      }
      for (const words of [KEY_NAMES, HELP_WORDS]) {
        await expect(
          field,
          `${state}: the box's accessible description`
        ).not.toHaveAccessibleDescription(words);
      }
      const read = await scope.evaluate((area) => {
        const owner = area.ownerDocument;
        const texts: string[] = [];
        const walker = owner.createTreeWalker(area, NodeFilter.SHOW_TEXT);
        while (walker.nextNode()) texts.push(walker.currentNode.textContent ?? "");
        for (const element of [area, ...area.querySelectorAll("*")]) {
          for (const name of ["alt", "aria-description", "aria-label", "placeholder", "title"]) {
            texts.push(element.getAttribute(name) ?? "");
          }
          for (const name of ["aria-describedby", "aria-labelledby"]) {
            for (const id of (element.getAttribute(name) ?? "").split(/\s+/u)) {
              if (id !== "") texts.push(owner.getElementById(id)?.textContent ?? "");
            }
          }
        }
        return texts;
      });
      // Every element's accessible name and role, as the browser computes them.
      read.push(...(await scope.ariaSnapshot()).split("\n"));
      expect(
        read.filter((text) => KEY_NAMES.test(text) || HELP_WORDS.test(text)),
        `${state}: help text, or a help control's name, in the box's area`
      ).toEqual([]);
    }
  });
}

// The broadcast, Message and live view boxes have no close key, so no row here presses one.
// BroadcastComposer.tsx hands its box the send key alone (`submitOnModifiedEnter`), and the
// Agents page binds Escape only inside an agent row's composer (`inAgentComposer` in
// features/agents/keyboard.ts). New thread hands its MessageBox no `onLeave` (NewThread.tsx), the
// one act MessageBox.tsx's Escape runs; the row after this loop presses it in the MessageBox a
// thread record opens under an entry, which takes one. The live view's box binds no Escape of its
// own (AgentThread.tsx), and assistant-ui's Escape cancels only a send or a run in progress
// (`canCancel`), which the box at rest has neither of.
for (const box of [
  "comment",
  "reply",
  "ask answer",
  "decline note",
  "reason",
  "issue page composer",
] as const) {
  // SLOW(>=2s): Opens the real box, nests a list item with Tab and presses Escape with the caret in it.
  test(`${box}: Escape keeps its close action with the caret in a list item`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field, scope } = await openBox(page, world, box);
    if (box === "issue page composer") {
      // Escape ends the line's target, so the line first answers a row.
      await expectOpeningLanded(page);
      await rowAct(await focusRow(page, world.comment), "reply").click();
      await expect(composerTarget(page), "Reply aims the line at the row").toBeVisible();
    }
    await field.fill(LIST);
    await caret(field, LIST.length);
    await field.press("Tab");
    await expect(field, "Tab indents the item").toHaveValue(NESTED);
    await field.press("Escape");
    if (box === "decline note") {
      await expect(scope, "Escape closes the dialog").toHaveCount(0);
    } else if (box === "comment" || box === "reason") {
      const question = page.getByRole("alert").filter({ hasText: "Discard draft?" });
      await expect(question, "Escape asks before the draft goes").toBeVisible();
      await question.getByRole("button", { exact: true, name: "Keep" }).click();
      await expect(field).toHaveValue(NESTED);
      await expect(field).toBeFocused();
    } else if (box === "reply") {
      // Escape closes the thread and keeps the reply for it, which it shows again when reopened.
      const card = marginCard(page, world.anchored);
      await expect(card, "Escape closes the thread").toHaveAttribute("aria-expanded", "false");
      await card.getByRole("button", { expanded: false }).first().click();
      await expect(field).toHaveValue(NESTED);
    } else if (box === "ask answer") {
      await expect(
        inboxRow(page, world.ask),
        "Escape goes back to the question's row"
      ).toBeFocused();
      await expect(field).toHaveValue(NESTED);
    } else {
      // The reply goes to the issue whole, and the line keeps the caret.
      await expect(composerTarget(page), "Escape ends the line's target").toHaveCount(0);
      await expect(field).toHaveValue(NESTED);
      await expect(field).toBeFocused();
    }
  });
}

// SLOW(>=2s): Opens the reader's message thread on Threads, opens the reply box under its first entry, nests a list item with Tab and presses Escape with the caret in it.
// The record hands the box under an entry `onLeave` (ThreadRecord.tsx), which closes the box and
// leaves the record open; the box's words stay under its send name, so the entry's Reply brings
// them back (MessageBox.tsx).
test("thread record's reply box: Escape keeps its close action with the caret in a list item", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await withIssuePage(page.context(), "alice");
  await page.goto(threadsPath(world.host, world.message));
  await expect(openedRecord(page)).toHaveAttribute("data-thread-record", world.message);
  const reply = recordEntry(page, world.message).getByRole("button", {
    exact: true,
    name: CONTROL_LABELS.reply,
  });
  const box = recordBox(page, world.message);
  const field = box.getByRole("textbox", { exact: true, name: CONTROL_LABELS.reply });
  await reply.click();
  await field.fill(LIST);
  await caret(field, LIST.length);
  await field.press("Tab");
  await expect(field, "Tab indents the item").toHaveValue(NESTED);
  await field.press("Escape");
  await expect(box, "Escape closes the box").toHaveCount(0);
  await expect(openedRecord(page), "the record stays open").toHaveAttribute(
    "data-thread-record",
    world.message
  );
  await reply.click();
  await expect(field, "the box keeps its words").toHaveValue(NESTED);
});

// SLOW(>=2s): Opens the new issue page's Send, refuses an empty press, then types and clears without sending.
test("issue page composer: Send describes its refusal at rest, after a refused press and after clearing", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "issue page composer");
  const send = scope.getByRole("button", { exact: true, name: "Send" });
  const refusal = COMPOSER_WORDS.refusals.empty;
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
