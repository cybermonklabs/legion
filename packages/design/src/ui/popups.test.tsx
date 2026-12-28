import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import {
  Dialog,
  DialogClose,
  DialogPopup,
  Menu,
  MenuItem,
  MenuPopup,
  MenuTrigger,
  Tab,
  TabList,
  TabPanel,
  Tabs,
} from "./index";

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

function backdropClasses() {
  const backdrop = screen
    .getAllByRole("presentation", { hidden: true })
    .find((element) => element.hasAttribute("data-open"));
  if (!backdrop) throw new Error("The open Dialog has no backdrop.");
  return [...backdrop.classList];
}

test("a custom Dialog backdrop replaces the default background classes", () => {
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

  const backdropClassName = "custom-backdrop";
  rerender(
    <Dialog defaultOpen>
      <DialogPopup backdropClassName={backdropClassName}>
        <DialogClose>Dismiss fixture</DialogClose>
      </DialogPopup>
    </Dialog>
  );
  const custom = backdropClasses();
  expect(custom.sort()).toEqual([...structural, backdropClassName].sort());
});

test("a Dialog without a surface keeps its position and drops panel styling", () => {
  const { rerender } = render(
    <Dialog defaultOpen>
      <DialogPopup placement="left">
        <DialogClose>Dismiss fixture</DialogClose>
      </DialogPopup>
    </Dialog>
  );
  const defaults = [...screen.getByRole("dialog").classList];
  const panelStyle = /^(?:rounded|border|bg-|p-|text-|shadow-|w-|max-w-)/;
  const structural = defaults.filter((token) => !panelStyle.test(token));
  expect(structural.length).toBeLessThan(defaults.length);

  const className = "custom-panel";
  rerender(
    <Dialog defaultOpen>
      <DialogPopup placement="left" surface="none" className={className}>
        <DialogClose>Dismiss fixture</DialogClose>
      </DialogPopup>
    </Dialog>
  );
  const custom = [...screen.getByRole("dialog").classList];
  expect(custom.sort()).toEqual([...structural, className].sort());
});
