import { afterEach, expect, test } from "bun:test";
import { act, fireEvent, render, renderHook, screen } from "@testing-library/react";
import { useState } from "react";
import {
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

for (const key of [" ", "Enter"]) {
  for (const role of ["menuitem", "menuitemcheckbox"]) {
    test(`a ${role} takes ${key === " " ? "Space" : key} once however long it is held, and what gets the focus next takes none of it`, () => {
      let presses = 0;
      const press = () => presses++;
      render(
        <>
          <Menu open>
            <MenuTrigger>Actions</MenuTrigger>
            <MenuPopup aria-label="Actions">
              {role === "menuitem" ? (
                <MenuItem closeOnClick={false} onClick={press}>
                  Pin
                </MenuItem>
              ) : (
                <MenuCheckboxItem onClick={press}>Pin</MenuCheckboxItem>
              )}
            </MenuPopup>
          </Menu>
          <input aria-label="Title" />
        </>
      );
      const item = screen.getByRole(role, { name: "Pin" });
      const title = screen.getByLabelText("Title");
      fireEvent.keyDown(item, { key, repeat: true });
      expect(presses, "a key held since before the menu opened").toBe(0);
      fireEvent.keyDown(item, { key });
      fireEvent.keyDown(item, { key, repeat: true });
      expect(presses).toBe(1);
      expect(fireEvent.keyDown(title, { key, repeat: true }), "the same hold").toBe(false);
      fireEvent.keyUp(title, { key });
      expect(fireEvent.keyDown(title, { key }), "a new press").toBe(true);
      expect(fireEvent.keyDown(title, { key, repeat: true }), "a new hold").toBe(true);
      fireEvent.keyDown(item, { key });
      expect(presses).toBe(2);
    });
  }
}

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
