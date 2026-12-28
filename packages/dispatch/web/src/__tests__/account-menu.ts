import { screen } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

export async function signOutItem(user: UserEvent) {
  const trigger = screen.getByRole("button", { name: "Dispatch" });
  if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
  return screen.findByRole("menuitem", { name: "Sign out" });
}
