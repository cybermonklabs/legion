import { expect, test } from "bun:test";
import { render, within } from "@testing-library/react";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import { PinButton } from "./PinButton";

test("the pin button says whether its item is pinned", () => {
  const view = render(
    <>
      <PinButton label="Unpin CORE-1" onClick={() => undefined} pinned />
      <PinButton label="Pin CORE-1" onClick={() => undefined} pinned={false} />
      <PinButton label="Pin this turn" onClick={() => undefined} pinned={false} quiet />
      <PinButton label="Unpin this turn" onClick={() => undefined} pinned quiet />
    </>
  );
  try {
    const scope = within(view.container);
    const pinned = scope.getByRole("button", { name: "Unpin CORE-1", pressed: true });
    expect(pinned).toHaveAttribute("aria-pressed", "true");
    expect(pinned).toHaveAttribute("title", "Unpin CORE-1");

    const unpinned = scope.getByRole("button", { name: "Pin CORE-1", pressed: false });
    expect(unpinned).toHaveAttribute("aria-pressed", "false");
    expect(unpinned).toHaveAttribute("title", "Pin CORE-1");

    const quietUnpinned = scope.getByRole("button", { name: "Pin this turn", pressed: false });
    expect(quietUnpinned).toHaveAttribute("aria-pressed", "false");
    expect(quietUnpinned).toHaveAttribute("title", "Pin this turn");

    const quietPinned = scope.getByRole("button", { name: "Unpin this turn", pressed: true });
    expect(quietPinned).toHaveAttribute("aria-pressed", "true");
    expect(quietPinned).toHaveAttribute("title", "Unpin this turn");
  } finally {
    view.unmount();
  }

  const inside = render(
    <NoTooltips>
      <PinButton label="Unpin CORE-1" onClick={() => undefined} pinned />
      <PinButton label="Pin CORE-1" onClick={() => undefined} pinned={false} />
      <PinButton label="Pin this turn" onClick={() => undefined} pinned={false} quiet />
    </NoTooltips>
  );
  try {
    const scope = within(inside.container);
    const pinned = scope.getByRole("button", { name: "Unpin CORE-1", pressed: true });
    expect(pinned).not.toHaveAttribute("title");

    const unpinned = scope.getByRole("button", { name: "Pin CORE-1", pressed: false });
    expect(unpinned).not.toHaveAttribute("title");

    const quiet = scope.getByRole("button", { name: "Pin this turn", pressed: false });
    expect(quiet).not.toHaveAttribute("title");
  } finally {
    inside.unmount();
  }
});
