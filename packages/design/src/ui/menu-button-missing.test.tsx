import { afterEach, expect, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import { type ComponentProps, useEffect, useState } from "react";
import { Menu, MenuItem, MenuPopup, MenuSub, MenuSubTrigger, MenuTrigger } from "./Menu";

type Anchor = ComponentProps<typeof MenuPopup>["anchor"];

function Pin({ seen }: { seen: string[] }) {
  useEffect(() => {
    seen.push("drawn");
  }, [seen]);
  return <MenuItem onFocus={() => seen.push("focused")}>Pin</MenuItem>;
}

function openedByCode(anchor: Anchor) {
  const seen: string[] = [];
  let open = () => {};
  function Page() {
    const [shown, setShown] = useState(false);
    open = () => setShown(true);
    return (
      <>
        <button type="button">Elsewhere</button>
        <Menu
          onOpenChange={(next) => {
            seen.push(next ? "opens" : "closes");
            setShown(next);
          }}
          open={shown}
        >
          <MenuPopup anchor={anchor} staysInWindow>
            <Pin seen={seen} />
          </MenuPopup>
        </Menu>
      </>
    );
  }
  render(<Page />);
  const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
  act(() => elsewhere.focus());
  act(() => open());
  return { elsewhere, seen };
}

let anchored: HTMLElement | undefined;

afterEach(() => anchored?.remove());

function buttonInPage(): HTMLElement {
  anchored = document.body.appendChild(document.createElement("button"));
  anchored.getClientRects = () => [] as unknown as DOMRectList;
  return anchored;
}

for (const [where, anchorOf] of Object.entries({
  "in the page but not drawn": () => ({ current: buttonInPage() }),
  "not in the page": () => ({ current: null }),
})) {
  test(`a menu opened by code whose button is ${where} draws nothing, leaves the focus where it is and says that it closes`, async () => {
    const { elsewhere, seen } = openedByCode(anchorOf());
    await waitFor(() => expect(seen).toContain("closes"));
    expect(seen).toEqual(["closes"]);
    expect(document.activeElement).toBe(elsewhere);
    expect(screen.queryByRole("menuitem")).toBeNull();
  });
}

test("a submenu with staysInWindow draws its items", async () => {
  render(
    <Menu defaultOpen>
      <MenuTrigger>Actions</MenuTrigger>
      <MenuPopup>
        <MenuSub defaultOpen>
          <MenuSubTrigger>Move to</MenuSubTrigger>
          <MenuPopup staysInWindow>
            <MenuItem>Icebox</MenuItem>
          </MenuPopup>
        </MenuSub>
      </MenuPopup>
    </Menu>
  );
  expect(await screen.findByRole("menuitem", { name: "Icebox" })).toBeTruthy();
});
