import { afterEach, expect, test } from "bun:test";
import { act, fireEvent, render, renderHook, screen } from "@testing-library/react";
import { useState } from "react";
import { Menu, MenuItem, MenuPopup, MenuTrigger, Tab, TabList, TabPanel, Tabs } from "./index";
import { type RestoreFocus, usePopupFinalFocus } from "./layers";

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

const staged: HTMLElement[] = [];

function scene() {
  const panel = (...children: HTMLElement[]) => {
    const section = document.createElement("section");
    section.setAttribute("data-anchored-panel", "");
    section.append(...children);
    return section;
  };
  const button = (name: string) => {
    const element = document.createElement("button");
    element.textContent = name;
    return element;
  };
  const invoker = button("Actions");
  const successor = document.createElement("div");
  successor.setAttribute("data-dialog-return", "");
  successor.tabIndex = -1;
  successor.append(invoker);
  const outside = document.createElement("input");
  const inside = button("Assign");
  const target = button("Caller's target");
  const besideInvoker = document.createElement("input");
  const parent = panel(besideInvoker);
  const stage = document.createElement("div");
  stage.append(successor, outside, panel(inside), target, parent);
  document.body.append(stage);
  staged.push(stage);
  return { invoker, successor, outside, inside, target, parent, besideInvoker };
}

function opened(invoker: HTMLElement, restoreFocusTo?: RestoreFocus) {
  const view = renderHook(({ open }) => usePopupFinalFocus(open, restoreFocusTo), {
    initialProps: { open: false },
  });
  act(() => invoker.focus());
  view.rerender({ open: true });
  return view;
}

afterEach(() => {
  for (const stage of staged.splice(0)) stage.remove();
});

test("final focus inside the popup asks Base UI for its default return", () => {
  const { invoker, inside } = scene();
  const view = opened(invoker);
  act(() => inside.focus());
  expect(view.result.current()).toBe(true);
});

test("final focus lost to the page's body asks Base UI for its default return", () => {
  const { invoker, inside } = scene();
  const view = opened(invoker);
  act(() => inside.focus());
  act(() => inside.blur());
  expect(view.result.current()).toBe(true);
});

test("final focus that a press or an action put on a control outside every popup stays there", () => {
  const { invoker, outside } = scene();
  const view = opened(invoker);
  act(() => outside.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus on a control in the panel that holds the trigger stays there", () => {
  const { parent, besideInvoker } = scene();
  const trigger = document.createElement("button");
  parent.append(trigger);
  const view = opened(trigger);
  act(() => besideInvoker.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus the reader moved outside wins over the caller's target and the successor", () => {
  const { invoker, outside, target } = scene();
  const view = opened(invoker, () => target);
  act(() => outside.focus());
  invoker.remove();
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
  const { invoker, inside, successor, target } = scene();
  if (restore === "gone") target.remove();
  const view = opened(invoker, () =>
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
  const view = opened(first.invoker);
  act(() => first.inside.focus());
  first.invoker.remove();
  expect(view.result.current()).toBe(first.successor);
  view.rerender({ open: false });
  act(() => second.invoker.focus());
  view.rerender({ open: true });
  act(() => second.inside.focus());
  second.invoker.remove();
  expect(view.result.current()).toBe(second.successor);
});
