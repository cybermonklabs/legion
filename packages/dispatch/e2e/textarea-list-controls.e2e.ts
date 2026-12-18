/** @stack real
 * Dispatch serves each seeded box, while a real browser draws it. These rows read that no box
 * carries help text that names or explains a key, nor a help control of its own, that each box's
 * close key still acts with the caret in a list item, that the app's list of keys names the list
 * keys and the way out, and the new issue page's Send. */

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { marginCard } from "./editor";
import { inboxRow } from "./inbox-pane";
import { filterRow } from "./issue-page";
import { expectIssuePageDrawn, expectOpeningLanded, focusRow, rowAct } from "./issue-page-g";
import { composerTarget } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./textarea-list-test";
import { boxes, caret, openBox } from "./textarea-lists";
import { SESSION, seedWritingBoxes } from "./writing-boxes";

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

/** Words of help text that name a key or explain one: a key's name, or a reference trigger and
 *  what it opens, as "/ for commands", "@ links", "# an issue" or "[[ anything" would. */
const KEY_HELP =
  /\b(?:Enter|Tab|Shift|Ctrl|Control|Cmd|Command|Esc|Escape)\b|⌘|(?:^|[\s,(])(?:[/!@#]|\[\[) (?:for|links?|an? issue|anything)\b/u;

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
  // SLOW(>=2s): Opens the real box, reads its description, its attributes and every word of its area, at rest and with the caret in a list item.
  test(`${box}: no help text on the box or in its area names or explains a key`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field, scope } = await openBox(page, world, box);
    for (const state of ["at rest", "with the caret in a list item"] as const) {
      if (state !== "at rest") {
        await field.fill("- One");
        await caret(field, "- One".length);
      }
      await expect(
        field,
        `${state}: the box's accessible description`
      ).not.toHaveAccessibleDescription(KEY_HELP);
      // What the box's description points to is read whether it is drawn or not. The area's text
      // is read one text node at a time, shown or visually hidden, so words of two elements side
      // by side stay two words.
      const words = await field.evaluate((element) => [
        ...(element.getAttribute("aria-describedby") ?? "")
          .split(/\s+/u)
          .filter((id) => id !== "")
          .map((id) => element.ownerDocument.getElementById(id)?.textContent ?? ""),
        ...["aria-description", "aria-label", "placeholder", "title"].map(
          (name) => element.getAttribute(name) ?? ""
        ),
      ]);
      words.push(
        ...(await scope.evaluate((area) => {
          const texts: string[] = [];
          const walker = area.ownerDocument.createTreeWalker(area, NodeFilter.SHOW_TEXT);
          while (walker.nextNode()) texts.push(walker.currentNode.textContent ?? "");
          return texts;
        }))
      );
      expect(
        words.filter((text) => KEY_HELP.test(text)),
        `${state}: help text that names or explains a key`
      ).toEqual([]);
    }
  });
}

// SLOW(>=2s): Opens the live view's box at rest at 1280 px and reads its accessible name and the page's buttons.
test("agent live composer: the box has no help control of its own", async ({ page }) => {
  await page.setViewportSize({ height: 844, width: 1280 });
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "agent live composer");
  await expect(field).toHaveAccessibleName(
    new RegExp(`^Delivered as Send — Message ${SESSION.title}`)
  );
  await expect(page.getByRole("button", { name: "What the message box does" })).toHaveCount(0);
});

// SLOW(>=2s): Opens the default comment form, types a word and reads that it draws no attachment instruction.
test("comment: the form carries no attachment instruction", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "comment");
  await field.fill("Agreed");
  await expect(
    scope.getByText("Paste or drop a picture to show it inline, or any other file to attach it.", {
      exact: true,
    })
  ).toHaveCount(0);
});

// The broadcast, Message and live view boxes have no close key, so no row here presses one.
// BroadcastComposer.tsx hands its box the send key alone (`submitOnModifiedEnter`), and the
// Agents page binds Escape only inside an agent row's composer (`inAgentComposer` in
// features/agents/keyboard.ts). New thread hands its MessageBox no `onLeave` (NewThread.tsx), the
// one act MessageBox.tsx's Escape runs. The live view's box binds no Escape of its own
// (AgentThread.tsx), and assistant-ui's Escape cancels only a send or a run in progress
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
