/** @stack real
 * Dispatch serves each seeded box and stores a comment once its held send goes out, while a real
 * browser draws the box and takes its keys. These rows read what a box keeps around its list
 * keys: no key instruction or help control, the new issue page's description and Send,
 * maxLength, a held comment, Escape in the decline note and the reason, and the keyboard exit. */
import { listComments } from "./api";
import { holdPosts } from "./sends";
import { expect, test } from "./test";
import { caret, expectCaret, openBox, strings } from "./textarea-lists";
import { SESSION, seedWritingBoxes } from "./writing-boxes";

// A box carries no key instruction and no help control of its own: the app's Keyboard shortcuts
// and the docs explain the keys. Each row names the instruction its box's hint carried at rest,
// and the help button the live view drew under its box. The live view's accessible name still
// names its delivery mode and recipient.
for (const { box, controls, instruction, recipients } of [
  {
    box: "agent live composer",
    controls: ["What the message box does"],
    instruction: "/ for send modes",
    recipients: [SESSION.title],
  },
  { box: "issue page composer", controls: [], instruction: "(Enter sends)", recipients: [] },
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
      expect((await field.getAttribute(attribute)) ?? "").not.toContain(instruction);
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
