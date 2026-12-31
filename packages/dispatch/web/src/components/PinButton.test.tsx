import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import { PinButton } from "./PinButton";

for (const [look, inCard, pin] of [
  ["shared", false, (node: React.ReactNode) => node],
  ["new issue page's", false, (node: React.ReactNode) => <NoTooltips>{node}</NoTooltips>],
  ["Inbox card's", true, (node: React.ReactNode) => node],
] as const) {
  test(`a pin in the ${look} look says what a press does, and no pressed state beside it`, () => {
    const { rerender, unmount } = render(
      pin(<PinButton inCard={inCard} label="Pin issue" onClick={() => {}} pinned={false} />)
    );
    try {
      expect(screen.getByRole("button", { name: "Pin issue" })).not.toHaveAttribute("aria-pressed");
      rerender(pin(<PinButton inCard={inCard} label="Unpin issue" onClick={() => {}} pinned />));
      const unpin = screen.getByRole("button", { name: "Unpin issue" });
      expect(unpin).not.toHaveAttribute("aria-pressed");
      expect(unpin.querySelector("svg")).toHaveAttribute("fill", "currentColor");
    } finally {
      unmount();
    }
  });
}
