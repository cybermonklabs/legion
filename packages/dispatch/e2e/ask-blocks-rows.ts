import { expect, type Locator } from "@playwright/test";

export function hostedCard(block: Locator): Locator {
  return block.locator("article[data-testid^=ask-]");
}

export async function expectHosted(block: Locator): Promise<Locator> {
  const card = hostedCard(block);
  await expect(card).toBeVisible();
  return card;
}
