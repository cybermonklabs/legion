import { getConfig, screen } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { importAccountActions } from "../features/sidebar/account-actions-loader";

export async function signOutItem(user: UserEvent) {
  const trigger = screen.getByRole("button", { name: "Dispatch" });
  await getConfig().asyncWrapper(async () => {
    await importAccountActions();
    if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
    await screen.findByRole("menuitem", { name: "Sign out" });
  });
  return screen.getByRole("menuitem", { name: "Sign out" });
}
