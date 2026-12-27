/** @stack real
 * Dispatch serves each seeded box, while a real browser draws it. These rows read that no box
 * carries help text or a help control of its own, that each box's close key still acts with the
 * caret in a list item, that the app's list of keys names the list keys and the way out, and the
 * new issue page's Send. */

import { COMPOSER_WORDS } from "../web/src/features/conversation/composer-words";
import { expect, test } from "./textarea-list-test";
import { openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

// SLOW(>=2s): Opens the new issue page's Send, refuses an empty press, then types and clears without sending.
// If this test fails because it is brittle, delete it.
test("issue page composer: Send describes its refusal at rest, after a refused press and after clearing", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "issue page composer");
  const send = scope.getByRole("button", { exact: true, name: "Send" });
  const refusal = COMPOSER_WORDS.refusals.empty;
  const pressedReason = scope.getByRole("status").filter({ hasText: refusal });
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
