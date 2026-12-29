import type { Page } from "@playwright/test";

import { pickReference } from "./ref-picker";

export async function selectMention(page: Page, text: string, option: string): Promise<void> {
  const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
  await pickReference(field, text, option);
}
