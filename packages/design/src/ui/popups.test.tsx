import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import {
  Dialog,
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

test("a dialog given a container stands inside it, its backdrop too", async () => {
  const container = document.createElement("div");
  document.body.append(container);
  try {
    render(
      <Dialog defaultOpen>
        <DialogPopup aria-label="Subagents" container={container} placement="bottom">
          Rows
        </DialogPopup>
      </Dialog>
    );
    const sheet = await screen.findByRole("dialog", { name: "Subagents" });
    expect(container.contains(sheet)).toBe(true);
    const placed = [...container.querySelectorAll(".inset-0, .inset-x-0")];
    expect(placed).toHaveLength(2);
    expect(placed.map((element) => element.classList.contains("absolute"))).toEqual([true, true]);
    expect(container.querySelector(".fixed")).toBeNull();
  } finally {
    container.remove();
  }
});
