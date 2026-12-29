import { within } from "@testing-library/react";

export function ownReplies(turn: Element | null): number | undefined {
  if (!(turn instanceof HTMLElement)) return undefined;
  return within(turn)
    .queryAllByRole("button", { name: "Reply" })
    .filter((button) => button.closest("[data-turn]") === turn).length;
}
