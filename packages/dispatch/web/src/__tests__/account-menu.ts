import { screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

export async function openAccountSignOut(user: UserEvent): Promise<HTMLElement> {
  const trigger = await screen.findByRole("button", { name: /^Dispatch$/ });
  if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
  return waitFor(() => {
    const item = screen.getByRole("menuitem", { name: /^Sign out$/ });
    for (let node: HTMLElement | null = item; node !== null; node = node.parentElement) {
      if (getComputedStyle(node).pointerEvents === "none") {
        throw new Error("The account menu has not finished opening");
      }
    }
    return item;
  });
}
