import { afterEach, expect, test } from "bun:test";
import { act, fireEvent, render, renderHook, screen } from "@testing-library/react";
import { useState } from "react";
import {
  Combobox,
  ComboboxClear,
  ComboboxInput,
  Dialog,
  DialogClose,
  DialogPopup,
  Menu,
  MenuCheckboxItem,
  MenuItem,
  MenuPopup,
  MenuTrigger,
  Tab,
  TabList,
  TabPanel,
  Tabs,
} from "./index";
import { type RestoreFocus, usePopupFinalFocus } from "./layers";

test("by default a tab list moves the focus with an arrow key and selects a tab only when it is pressed", async () => {
  render(
    <Tabs defaultValue="overview">
      <TabList aria-label="Sections">
        <Tab value="overview">Overview</Tab>
        <Tab value="notes">Notes</Tab>
      </TabList>
    </Tabs>
  );
  const overview = screen.getByRole("tab", { name: "Overview" });
  const notes = screen.getByRole("tab", { name: "Notes" });
  act(() => overview.focus());
  await act(async () => {
    fireEvent.keyDown(overview, { key: "ArrowRight" });
  });
  expect(document.activeElement).toBe(notes);
  expect(overview.getAttribute("aria-selected")).toBe("true");
  expect(notes.getAttribute("aria-selected")).toBe("false");
  fireEvent.click(notes);
  expect(notes.getAttribute("aria-selected")).toBe("true");
});

test("the button that empties a combobox is a Tab stop unless the page says otherwise", () => {
  render(
    <>
      <Combobox defaultValue="Ada" items={["Ada"]}>
        <ComboboxInput aria-label="Owner" />
        <ComboboxClear>Clear</ComboboxClear>
      </Combobox>
      <Combobox defaultValue="Ada" items={["Ada"]}>
        <ComboboxInput aria-label="Reviewer" />
        <ComboboxClear tabIndex={-1}>Clear</ComboboxClear>
      </Combobox>
    </>
  );
  const clears = screen.getAllByRole("button", { name: "Clear" });
  expect(clears.map((clear) => clear.tabIndex)).toEqual([0, -1]);
});

function HeldMenu() {
  const [held, setHeld] = useState(true);
  return (
    <>
      <button type="button" onClick={() => setHeld(false)}>
        Enable actions
      </button>
      <Menu held={held}>
        <MenuTrigger>Actions</MenuTrigger>
        <MenuPopup aria-label="Actions">
          <MenuItem>Assign</MenuItem>
        </MenuPopup>
      </Menu>
    </>
  );
}

test("a held menu keeps its trigger and refuses to open until released", async () => {
  render(<HeldMenu />);
  const trigger = screen.getByRole("button", { name: "Actions" });
  expect(trigger.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(trigger);
  expect(trigger.getAttribute("aria-expanded")).toBe("false");
  expect(screen.queryByRole("menu")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Enable actions" }));
  expect(trigger.getAttribute("aria-disabled")).not.toBe("true");
  fireEvent.click(trigger);
  expect(await screen.findByRole("menuitem", { name: "Assign" })).toBeDefined();
});

for (const [key, name] of [
  [" ", "Space"],
  ["Enter", "Enter"],
] as const) {
  for (const role of ["menuitem", "menuitemcheckbox"]) {
    test(`a ${role} takes ${name} once however long it is held`, () => {
      let presses = 0;
      const Item = role === "menuitem" ? MenuItem : MenuCheckboxItem;
      render(
        <Menu open>
          <MenuTrigger>Actions</MenuTrigger>
          <MenuPopup aria-label="Actions">
            <Item closeOnClick={false} onClick={() => presses++}>
              Pin
            </Item>
          </MenuPopup>
        </Menu>
      );
      const item = screen.getByRole(role, { name: "Pin" });
      fireEvent.keyDown(item, { key, repeat: true });
      expect(presses, "a key held since before the menu opened").toBe(0);
      fireEvent.keyDown(item, { key });
      fireEvent.keyDown(item, { key, repeat: true });
      expect(presses).toBe(1);
      fireEvent.keyUp(item, { key });
      fireEvent.keyDown(item, { key });
      expect(presses, "a new press").toBe(2);
    });
  }
}

test("the button of a menu refuses a held Enter, and takes a new one", () => {
  render(
    <Menu>
      <MenuTrigger>Actions</MenuTrigger>
      <MenuPopup aria-label="Actions">
        <MenuItem>Pin</MenuItem>
      </MenuPopup>
    </Menu>
  );
  const trigger = screen.getByRole("button", { name: "Actions" });
  expect(fireEvent.keyDown(trigger, { key: "Enter", repeat: true })).toBe(false);
  expect(fireEvent.keyDown(trigger, { key: "Enter" })).toBe(true);
});

function RowsMenu({ rows }: { rows: readonly string[] }) {
  return (
    <Menu open>
      <MenuTrigger>Actions</MenuTrigger>
      <MenuPopup aria-label="Actions">
        {rows.map((row) => (
          <MenuItem key={row}>{row}</MenuItem>
        ))}
      </MenuPopup>
    </Menu>
  );
}

test("the row with the focus is the highlighted row after the rows change, and the keys count from it", async () => {
  const view = render(<RowsMenu rows={["Read", "Mute", "Last"]} />);
  const row = (name: string) => screen.getByRole("menuitem", { name });
  const highlighted = () =>
    screen
      .getAllByRole("menuitem")
      .filter((item) => item.hasAttribute("data-highlighted"))
      .map((item) => item.textContent);
  const change = (...rows: string[]) => act(async () => view.rerender(<RowsMenu rows={rows} />));
  const press = (key: string) =>
    act(async () => {
      fireEvent.keyDown(document.activeElement ?? document.body, { key });
    });
  const expectRow = (name: string, when: string) => {
    expect(document.activeElement?.textContent, when).toBe(name);
    expect(highlighted(), when).toEqual([name]);
  };
  await act(async () => row("Read").focus());
  expectRow("Read", "at first");
  await change("View", "Done", "Read", "Mute", "Last");
  expectRow("Read", "two rows come before it");
  await press("ArrowDown");
  expectRow("Mute", "ArrowDown");
  await change("Mute", "Last");
  expectRow("Mute", "the rows before it go");
  await press("ArrowDown");
  expectRow("Last", "ArrowDown again");
  await change("View", "Last", "Done");
  expectRow("Last", "one row comes on each side");
  await press("Home");
  expectRow("View", "Home");
  await change("Read", "View", "Done");
  await press("End");
  expectRow("Done", "End");
});

test("a tab controls the panel id its caller supplies", () => {
  render(
    <Tabs defaultValue="notes">
      <TabList aria-label="Project sections">
        <Tab value="notes">Notes</Tab>
      </TabList>
      <TabPanel value="notes" id="project-notes">
        Notes for the next review
      </TabPanel>
    </Tabs>
  );
  const tab = screen.getByRole("tab", { name: "Notes" });
  const panel = screen.getByRole("tabpanel", { name: "Notes" });
  expect(panel.id).toBe("project-notes");
  expect(tab.getAttribute("aria-controls")).toBe(panel.id);
  expect(panel.getAttribute("aria-labelledby")).toBe(tab.id);
});

function backdropClasses() {
  const backdrop = screen
    .getAllByRole("presentation", { hidden: true })
    .find((element) => element.hasAttribute("data-open"));
  if (!backdrop) throw new Error("The open Dialog has no backdrop.");
  return [...backdrop.classList];
}

test("a Dialog backdrop of 50 replaces the default background classes", () => {
  const { rerender } = render(
    <Dialog defaultOpen>
      <DialogPopup>
        <DialogClose>Dismiss fixture</DialogClose>
      </DialogPopup>
    </Dialog>
  );
  const defaults = backdropClasses();
  const structural = defaults.filter((token) => !token.includes("bg-"));
  expect(structural.length).toBeLessThan(defaults.length);

  rerender(
    <Dialog defaultOpen>
      <DialogPopup backdrop={50}>
        <DialogClose>Dismiss fixture</DialogClose>
      </DialogPopup>
    </Dialog>
  );
  const custom = backdropClasses();
  expect(custom.sort()).toEqual([...structural, "bg-backdrop/50"].sort());
});

test.each(["center", "top", "top-card", "left", "right", "bottom"] as const)(
  "a Dialog at %s without a surface keeps its position and height bound and drops panel styling",
  (placement) => {
    const { rerender } = render(
      <Dialog defaultOpen>
        <DialogPopup placement={placement}>
          <DialogClose>Dismiss fixture</DialogClose>
        </DialogPopup>
      </Dialog>
    );
    const defaults = [...screen.getByRole("dialog").classList];
    const panelStyle = /^(?:xl:)?(?:rounded|border|bg-|p-|text-|shadow|w-|max-w-)/;
    const structural = defaults.filter((token) => !panelStyle.test(token));
    expect(structural.length).toBeLessThan(defaults.length);

    const className = "custom-panel";
    rerender(
      <Dialog defaultOpen>
        <DialogPopup placement={placement} surface="none" className={className}>
          <DialogClose>Dismiss fixture</DialogClose>
        </DialogPopup>
      </Dialog>
    );
    const custom = [...screen.getByRole("dialog").classList];
    expect(custom.sort()).toEqual([...structural, className].sort());
  }
);

test("a tab list draws the line below its tabs unless its caller draws one", () => {
  render(
    <Tabs defaultValue="notes">
      <TabList aria-label="Lined">
        <Tab value="notes">Notes</Tab>
      </TabList>
      <TabList aria-label="Unlined" lineBelow={false}>
        <Tab value="notes">Notes</Tab>
      </TabList>
    </Tabs>
  );
  expect(screen.getByRole("tablist", { name: "Lined" }).classList.contains("border-b")).toBe(true);
  expect(screen.getByRole("tablist", { name: "Unlined" }).classList.contains("border-b")).toBe(
    false
  );
});

const staged: HTMLElement[] = [];

function stage(...children: HTMLElement[]) {
  const holder = document.createElement("div");
  holder.append(...children);
  document.body.append(holder);
  staged.push(holder);
  return holder;
}

function panel(...children: HTMLElement[]) {
  const section = document.createElement("section");
  section.setAttribute("data-anchored-panel", "");
  section.append(...children);
  return section;
}

function button(name: string) {
  const element = document.createElement("button");
  element.textContent = name;
  return element;
}

function scene() {
  const invoker = button("Actions");
  const successor = document.createElement("div");
  successor.setAttribute("data-dialog-return", "");
  successor.tabIndex = -1;
  successor.append(invoker);
  const outside = document.createElement("input");
  const inside = button("Assign");
  const popup = panel(inside);
  popup.setAttribute("data-closed", "");
  const target = button("Caller's target");
  const besideInvoker = document.createElement("input");
  const parent = panel(besideInvoker);
  const elsewhere = document.createElement("input");
  stage(successor, outside, popup, target, parent, panel(elsewhere));
  return { invoker, successor, outside, inside, popup, target, parent, besideInvoker, elsewhere };
}

function opened(
  { invoker, popup }: { invoker: HTMLElement; popup: HTMLElement },
  restoreFocusTo?: RestoreFocus
) {
  const view = renderHook(({ open }) => usePopupFinalFocus(open, restoreFocusTo), {
    initialProps: { open: false },
  });
  act(() => invoker.focus());
  view.rerender({ open: true });
  popup.removeAttribute("data-closed");
  return view;
}

afterEach(() => {
  for (const holder of staged.splice(0)) holder.remove();
});

test("final focus inside the popup asks Base UI for its default return", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.inside.focus());
  expect(view.result.current()).toBe(true);
});

test("final focus lost to the page's body asks Base UI for its default return", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.inside.focus());
  act(() => opening.inside.blur());
  expect(view.result.current()).toBe(true);
});

test("final focus still on the opener, as in a combobox's input, takes the caller's target", () => {
  const opening = scene();
  const view = opened(opening, () => opening.target);
  expect(view.result.current()).toBe(opening.target);
});

test("final focus back on the control that had it at opening, without a caller's target, stays there", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.inside.focus());
  act(() => opening.invoker.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus that a press or an action put on a control outside every popup stays there", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.outside.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus on a control in the panel that holds the trigger stays there", () => {
  const opening = scene();
  const trigger = document.createElement("button");
  opening.parent.append(trigger);
  const view = opened({ invoker: trigger, popup: opening.popup });
  act(() => opening.besideInvoker.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus in another popup that was open before this one stays there", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.elsewhere.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus in a popup opened from this one asks Base UI for its default return", () => {
  const opening = scene();
  const view = opened(opening);
  const nested = button("Snooze until Monday");
  stage(panel(nested));
  act(() => nested.focus());
  expect(view.result.current()).toBe(true);
});

test("final focus in a panel that this popup kept mounted while closed asks Base UI for its default return", () => {
  const opening = scene();
  const list = button("Ari");
  opening.popup.append(panel(list));
  const view = opened(opening);
  act(() => list.focus());
  expect(view.result.current()).toBe(true);
});

test("final focus the reader moved outside wins over the caller's target and the successor", () => {
  const opening = scene();
  const view = opened(opening, () => opening.target);
  act(() => opening.outside.focus());
  opening.invoker.remove();
  expect(view.result.current()).toBe(false);
});

test.each([
  {
    name: "a connected caller's target wins",
    removeInvoker: false,
    restore: "target",
    expected: "target",
  },
  {
    name: "a caller's veto moves no focus",
    removeInvoker: false,
    restore: "veto",
    expected: false,
  },
  {
    name: "no caller's target asks for the default return",
    removeInvoker: false,
    restore: "none",
    expected: true,
  },
  {
    name: "a disconnected caller's target asks for the default return",
    removeInvoker: false,
    restore: "gone",
    expected: true,
  },
  {
    name: "a removed invoker hands the focus to its marked successor",
    removeInvoker: true,
    restore: "none",
    expected: "successor",
  },
  {
    name: "a disconnected caller's target falls back to the successor",
    removeInvoker: true,
    restore: "gone",
    expected: "successor",
  },
] as const)("final focus inside the popup: $name", ({ removeInvoker, restore, expected }) => {
  const opening = scene();
  const { invoker, inside, successor, target } = opening;
  if (restore === "gone") target.remove();
  const view = opened(opening, () =>
    restore === "veto" ? false : restore === "none" ? undefined : target
  );
  act(() => inside.focus());
  if (removeInvoker) invoker.remove();
  expect(view.result.current()).toBe(
    expected === "target" ? target : expected === "successor" ? successor : expected
  );
});

test("final focus captures a new invoker and successor for every opening", () => {
  const first = scene();
  const second = scene();
  const view = opened(first);
  act(() => first.inside.focus());
  first.invoker.remove();
  expect(view.result.current()).toBe(first.successor);
  view.rerender({ open: false });
  first.popup.setAttribute("data-closed", "");
  act(() => second.invoker.focus());
  view.rerender({ open: true });
  second.popup.removeAttribute("data-closed");
  act(() => second.inside.focus());
  second.invoker.remove();
  expect(view.result.current()).toBe(second.successor);
});

for (const [mark, marked] of [
  ["isComposing", { isComposing: true }],
  ["key code 229", { keyCode: 229 }],
] as const) {
  for (const key of [" ", "Enter"]) {
    test(`${key === " " ? "Space" : key} that an input method takes, marked by ${mark}, presses no item of a menu; the same key alone does`, () => {
      const presses: string[] = [];
      render(
        <Menu open>
          <MenuTrigger>Actions</MenuTrigger>
          <MenuPopup aria-label="Actions">
            <MenuItem closeOnClick={false} onClick={() => presses.push("Pin")}>
              Pin
            </MenuItem>
            <MenuCheckboxItem onClick={() => presses.push("Watch")}>Watch</MenuCheckboxItem>
          </MenuPopup>
        </Menu>
      );
      const items = [
        screen.getByRole("menuitem", { name: "Pin" }),
        screen.getByRole("menuitemcheckbox", { name: "Watch" }),
      ];
      for (const item of items) fireEvent.keyDown(item, { ...marked, key });
      expect(presses).toEqual([]);
      for (const item of items) fireEvent.keyDown(item, { key });
      expect(presses).toEqual(["Pin", "Watch"]);
    });
  }
}
