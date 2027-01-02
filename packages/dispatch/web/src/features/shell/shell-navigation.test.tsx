import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import {
  type ShellNavigation,
  ShellNavigationButton,
  ShellNavigationContext,
} from "./shell-navigation";

test("the navigation button shows the drawer's state, opens it from the pressed button, and holds that button while it is drawn", async () => {
  const held: string[] = [];
  const opened: string[] = [];
  let button: HTMLElement | null = null;
  const name = (element: HTMLElement) => (element === button ? "the button" : "another element");
  const navigation = (open: boolean): ShellNavigation => ({
    hold: (element) => {
      held.push(`held ${name(element)}`);
      return () => held.push(`released ${name(element)}`);
    },
    onOpen: ({ currentTarget }) => opened.push(name(currentTarget)),
    open,
  });
  const page = (open: boolean, drawn = true) => (
    <ShellNavigationContext value={navigation(open)}>
      {drawn ? <ShellNavigationButton /> : null}
    </ShellNavigationContext>
  );
  const view = render(page(false));
  try {
    button = screen.getByRole("button", { expanded: false, name: "Open navigation" });
    expect(held.length).toBe(1);
    held.length = 0;
    await userEvent.setup().click(button);
    expect(opened).toEqual(["the button"]);
    view.rerender(page(true));
    expect(button).toHaveAttribute("aria-expanded", "true");
    expect(held.at(-1)).toBe("held the button");
    view.rerender(page(true, false));
    expect(held.at(-1)).toBe("released the button");
  } finally {
    view.unmount();
  }
});
