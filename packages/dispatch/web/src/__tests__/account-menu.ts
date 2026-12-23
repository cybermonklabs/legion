import { screen } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

export async function openAccountSignOut(user: UserEvent): Promise<HTMLElement> {
  const trigger = await screen.findByRole("button", { name: "Dispatch", exact: true });
  if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
  return screen.findByRole("menuitem", { name: "Sign out", exact: true });
}
