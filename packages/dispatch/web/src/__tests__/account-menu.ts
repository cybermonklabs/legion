import { getConfig, screen } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

export async function signOutItem(user: UserEvent) {
  const trigger = screen.getByRole("button", { name: "Dispatch" });
  await getConfig().asyncWrapper(async () => {
    if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
    await screen.findByRole("menuitem", { name: "Sign out" });
  });
  return screen.getByRole("menuitem", { name: "Sign out" });
}
