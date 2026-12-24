import type { Locator } from "@playwright/test";

import { pressMenuItem } from "./ask-card";

export async function handTo(card: Locator, login: string): Promise<void> {
  await pressMenuItem(card, "hand-on");
  await card
    .page()
    .getByRole("dialog", { name: "Hand this question to" })
    .locator(`[data-ask-hand-on-person="${login}"]`)
    .click();
}
