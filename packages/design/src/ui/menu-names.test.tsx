import { expect, test } from "bun:test";
import { act, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import {
  Menu,
  MenuCheckboxItem,
  MenuItem,
  MenuPopup,
  MenuRadioGroup,
  MenuRadioItem,
  MenuSub,
  MenuSubTrigger,
  MenuTrigger,
} from "./index";

function menuWith(item: ReactNode, onClose: () => void) {
  return (
    <Menu open>
      <MenuTrigger>Actions</MenuTrigger>
      <MenuPopup aria-label="Actions">
        <MenuItem closeOnClick={false} onClick={onClose}>
          Close issue
        </MenuItem>
        {item}
      </MenuPopup>
    </Menu>
  );
}

function type(name: string) {
  for (const key of name) fireEvent.keyDown(document.activeElement ?? document.body, { key });
}

async function drawn() {
  const { promise, resolve } = Promise.withResolvers<number>();
  requestAnimationFrame(resolve);
  await act(() => promise);
}

const ITEMS = {
  menuitem: (words: string) => <MenuItem>{words}</MenuItem>,
  menuitemcheckbox: (words: string) => <MenuCheckboxItem>{words}</MenuCheckboxItem>,
  menuitemradio: (words: string) => (
    <MenuRadioGroup value="one">
      <MenuRadioItem value="one">{words}</MenuRadioItem>
    </MenuRadioGroup>
  ),
  "menuitem that opens a menu": (words: string) => (
    <MenuSub>
      <MenuSubTrigger>{words}</MenuSubTrigger>
    </MenuSub>
  ),
};

for (const [kind, item] of Object.entries(ITEMS)) {
  test(`a ${kind} whose words change while the menu is open is found by its new name, and the typed space presses nothing`, async () => {
    let presses = 0;
    const view = render(menuWith(item("Set parent"), () => presses++));
    act(() => screen.getByRole("menuitem", { name: "Close issue" }).focus());
    view.rerender(menuWith(item("Edit parent"), () => presses++));
    type("Edit parent");
    await drawn();
    expect(presses).toBe(0);
    expect(document.activeElement).toBe(screen.getByText("Edit parent"));
  });
}

test("a menu item is found by the label its caller gives, not by its words", async () => {
  render(menuWith(<MenuItem label="Archive">Put away</MenuItem>, () => {}));
  act(() => screen.getByRole("menuitem", { name: "Close issue" }).focus());
  type("Arc");
  await drawn();
  expect(document.activeElement).toBe(screen.getByText("Put away"));
});
