/** @stack real
 * Dispatch serves each seeded box, while a real browser draws it. These rows read that a box
 * carries no key instruction or help control of its own, that the app's list of keys names the
 * list keys and the way out, and the new issue page's description and Send. */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { filterRow } from "./issue-page";
import { expectIssuePageDrawn } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./textarea-list-test";
import { openBox } from "./textarea-lists";
import { SESSION, seedWritingBoxes } from "./writing-boxes";

/** The list keys and the way out as the app's list of keys names them, with their keys. */
const LIST_KEYS = [
  ["After a list item's marker, start the next item", ["Enter", "Shift+Enter"]],
  ["On a list item that holds only its marker, end the list", ["Enter", "Shift+Enter"]],
  ["Indent a list item", ["Tab"]],
  ["Outdent a list item", ["Shift+Tab"]],
  ["Leave a list to the next control", ["Control+M", "Tab"]],
  ["Leave a list to the previous control", ["Control+M", "Shift+Tab"]],
] as const;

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

for (const { box, controls, instruction, recipients } of [
  {
    box: "agent live composer",
    controls: ["What the message box does"],
    instruction: /(?:^|[, ])[/!] for /u,
    recipients: [SESSION.title],
  },
  { box: "issue page composer", controls: [], instruction: /\(Enter sends\)/u, recipients: [] },
] as const) {
  // SLOW(>=2s): Opens a real box at rest at 1280 px and reads its accessible name, placeholder, title and the page's buttons.
  test(`${box}: the box carries no key instruction and no help control of its own`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width: 1280 });
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    for (const recipient of recipients) {
      await expect(field).toHaveAccessibleName(
        new RegExp(`^Delivered as Send — Message ${recipient}`)
      );
    }
    for (const attribute of ["placeholder", "aria-label", "title"]) {
      expect((await field.getAttribute(attribute)) ?? "").not.toMatch(instruction);
    }
    for (const name of controls) {
      await expect(page.getByRole("button", { name })).toHaveCount(0);
    }
  });
}

// SLOW(>=2s): Opens the default comment form, types a word and reads that it draws no attachment or send-key instruction.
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
