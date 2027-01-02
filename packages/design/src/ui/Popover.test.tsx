import { afterEach, expect, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import { type ComponentProps, useEffect, useState } from "react";
import { Dialog, DialogPopup } from "./Dialog";
import { PopupContainer } from "./layers";
import { Popover, PopoverPopup, PopoverTrigger } from "./Popover";

test("a popover's trigger is a button by default and a round pill with a look of its own while open when asked", () => {
  render(
    <>
      <Popover>
        <PopoverTrigger>Filters</PopoverTrigger>
      </Popover>
      <Popover open>
        <PopoverTrigger shape="pill">To-dos</PopoverTrigger>
      </Popover>
    </>
  );
  const button = screen.getByRole("button", { name: "Filters" });
  expect(button.classList.contains("rounded-md")).toBe(true);
  expect(button.classList.contains("rounded-full")).toBe(false);
  const pill = screen.getByText("To-dos");
  expect(pill.classList.contains("rounded-full")).toBe(true);
  expect(pill.classList.contains("any-pointer-coarse:before:min-h-[min(44px,2.75rem)]")).toBe(true);
  expect(pill.hasAttribute("data-popup-open")).toBe(true);
  expect(pill.classList.contains("data-[popup-open]:border-accent")).toBe(true);
});

type Anchor = ComponentProps<typeof PopoverPopup>["anchor"];

function Search({ seen }: { seen: string[] }) {
  useEffect(() => {
    seen.push("drawn");
  }, [seen]);
  return <input aria-label="Search" />;
}

function openedByCode(anchor: Anchor) {
  const seen: string[] = [];
  let open = () => {};
  function Page() {
    const [shown, setShown] = useState(false);
    open = () => setShown(true);
    return (
      <>
        <button onBlur={() => seen.push("focus left")} type="button">
          Elsewhere
        </button>
        <Popover
          onOpenChange={(next) => {
            seen.push(next ? "opens" : "closes");
            setShown(next);
          }}
          open={shown}
        >
          <PopoverPopup anchor={anchor}>
            <Search seen={seen} />
          </PopoverPopup>
        </Popover>
      </>
    );
  }
  render(<Page />);
  act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
  act(() => open());
  return seen;
}

const focusInPanel = () => screen.queryByRole("dialog")?.contains(document.activeElement) === true;

const NOT_DRAWN = () => [] as unknown as DOMRectList;

let anchored: HTMLElement | undefined;

afterEach(() => anchored?.remove());

function buttonInPage(): HTMLElement {
  anchored = document.body.appendChild(document.createElement("button"));
  anchored.getClientRects = NOT_DRAWN;
  return anchored;
}

for (const [where, anchorOf] of Object.entries({
  "in the page but not drawn": () => ({ current: buttonInPage() }),
  "not in the page": () => ({ current: null }),
  "missing from the function that names it": () => () => null,
})) {
  test(`a popover opened by code whose button is ${where} draws nothing, leaves the focus where it is and says that it closes`, async () => {
    const seen = openedByCode(anchorOf());
    await waitFor(() => expect(seen).toContain("closes"));
    expect(seen).toEqual(["closes"]);
    expect(document.activeElement?.textContent).toBe("Elsewhere");
    expect(screen.queryAllByRole("dialog")).toHaveLength(0);
  });
}

test("a popover whose button is drawn one frame after it opens still opens, with the focus in it", async () => {
  const button = buttonInPage();
  requestAnimationFrame(() => Reflect.deleteProperty(button, "getClientRects"));
  const seen = openedByCode({ current: button });
  await waitFor(() => expect(focusInPanel()).toBe(true));
  expect(seen).toEqual(["drawn", "focus left"]);
});

test.each([
  ["without a contextElement", {}],
  ["with an undefined contextElement", { contextElement: undefined }],
])(
  "a popover at a place %s names no button and opens there, with the focus in it",
  async (_, named) => {
    const seen = openedByCode({
      ...named,
      getBoundingClientRect: () => new DOMRect(10, 10, 0, 0),
    });
    await waitFor(() => expect(focusInPanel()).toBe(true));
    expect(seen).toEqual(["drawn", "focus left"]);
  }
);

test("a popover is drawn in the element that its part of the page gives its popups, and in a dialog there with the dialog", async () => {
  const container = document.body.appendChild(document.createElement("div"));
  const popover = (name: string) => (
    <Popover open>
      <PopoverTrigger>{name}</PopoverTrigger>
      <PopoverPopup aria-label={name}>Rows</PopoverPopup>
    </Popover>
  );
  try {
    render(
      <PopupContainer.Provider value={container}>
        {popover("On the page")}
        <Dialog open>
          <DialogPopup aria-label="Filters">{popover("In the dialog")}</DialogPopup>
        </Dialog>
      </PopupContainer.Provider>
    );
    const labelled = (name: string) =>
      waitFor(() => {
        const popup = document.querySelector(`[role="dialog"][aria-label="${name}"]`);
        if (popup === null) throw new Error(`no popup ${name}`);
        return popup;
      });
    expect(container.contains(await labelled("On the page"))).toBe(true);
    expect(container.contains(await labelled("In the dialog"))).toBe(false);
  } finally {
    container.remove();
  }
});
