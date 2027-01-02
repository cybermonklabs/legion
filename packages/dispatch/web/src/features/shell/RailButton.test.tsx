import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { KeymapPersonContext } from "../../hooks/keymap";
import { RailButton } from "./RailButton";

test("RailButton announces its keys without permanent keycaps and opens its action", async () => {
  const user = userEvent.setup();
  let opened = 0;
  const view = render(
    <RailButton action="global.create" icon="plus" label="New issue" onOpen={() => (opened += 1)} />
  );

  try {
    const button = screen.getByRole("button", { name: /new issue/i });
    expect(button).toHaveAttribute("aria-keyshortcuts", "C");
    expect(button.querySelector("kbd")).toBeNull();
    await user.click(button);
    expect(opened).toBe(1);
  } finally {
    view.unmount();
  }
});

test("RailButton announces the keys a person gave its action, and none once they took every key from it", () => {
  const rail = (keys: readonly string[]) => (
    <KeymapPersonContext
      value={{
        change: () => {},
        login: "alice",
        personKeys: { "global.create": keys },
        resetAll: () => {},
      }}
    >
      <RailButton action="global.create" icon="plus" label="New issue" onOpen={() => {}} />
    </KeymapPersonContext>
  );
  const view = render(rail(["n", "$mod+Shift+n"]));
  try {
    const button = screen.getByRole("button", { name: /new issue/i });
    expect(button.getAttribute("aria-keyshortcuts")).toMatch(/^N (Control|Meta)\+Shift\+N$/);
    view.rerender(rail([]));
    expect(button).not.toHaveAttribute("aria-keyshortcuts");
  } finally {
    view.unmount();
  }
});
