import type { Locator } from "@playwright/test";

import { pressMenuItem } from "./ask-card";

export async function handTo(card: Locator, login: string): Promise<void> {
  await pressMenuItem(card, "hand-on");
  await handOnPerson(
    card.page().getByRole("dialog", { name: "Hand this question to" }),
    login
  ).click();
}

export function handOnPerson(list: Locator, login: string): Locator {
  return list.getByRole("option", {
    name: new RegExp(`^${login}(?: \\(the issue's assignee\\))?$`),
  });
}
