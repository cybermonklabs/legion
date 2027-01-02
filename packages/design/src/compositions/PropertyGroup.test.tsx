import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { Property, PropertyGroup, type PropertyGroupFold } from "./PropertyGroup";

function rowsOf(list: HTMLElement) {
  return [...list.children].map((row) => ({
    tag: row.tagName,
    label: row.querySelector(":scope > dt")?.textContent,
    value: row.querySelector(":scope > dd")?.textContent,
  }));
}

test("a group without a fold is a section named by its heading, with its rows in a list", () => {
  render(
    <PropertyGroup id="issue-sidebar-about" marks={{ "data-group": "about" }} title="About">
      <Property label="Opened by" marks={{ "data-row": "opened-by" }}>
        Robin Diaz
      </Property>
      <Property label="Documents and files">None</Property>
    </PropertyGroup>
  );
  const group = screen.getByRole("region", { name: "About" });
  expect(group.tagName).toBe("SECTION");
  expect(group.id).toBe("issue-sidebar-about");
  expect(group.getAttribute("data-group")).toBe("about");
  const heading = within(group).getByRole("heading", { level: 2, name: "About" });
  expect(group.getAttribute("aria-labelledby")).toBe(heading.id);
  expect(within(group).queryByRole("button")).toBeNull();
  const list = group.querySelector(":scope > dl");
  if (!(list instanceof HTMLElement)) throw new Error("the group holds no dl");
  expect(list.hidden).toBe(false);
  expect(heading.nextElementSibling).toBe(list);
  expect(rowsOf(list)).toEqual([
    { tag: "DIV", label: "Opened by", value: "Robin Diaz" },
    { tag: "DIV", label: "Documents and files", value: "None" },
  ]);
  expect(list.children[0]?.getAttribute("data-row")).toBe("opened-by");
});

test("a folded group's heading holds its control, which reports the change and shows the state", () => {
  const change = mock((_open: boolean) => {});
  const draw = (fold: PropertyGroupFold) => (
    <PropertyGroup fold={fold} title="Where it sits">
      <Property label="Repository">legion</Property>
    </PropertyGroup>
  );
  const { rerender } = render(draw({ open: false, onOpenChange: change }));
  const group = screen.getByRole("region", { name: "Where it sits" });
  const heading = within(group).getByRole("heading", { level: 2, name: "Where it sits" });
  const control = within(heading).getByRole("button", { name: "Where it sits" });
  const list = group.querySelector(":scope > dl");
  if (!(list instanceof HTMLElement)) throw new Error("the group holds no dl");
  expect(control.getAttribute("aria-expanded")).toBe("false");
  expect(control.getAttribute("aria-controls")).toBeNull();
  expect(control.hasAttribute("data-design-focus")).toBe(true);
  expect(list.hidden).toBe(true);
  const arrow = control.querySelector("svg");
  expect(arrow?.getAttribute("data-icon")).toBe("chevron-right");

  fireEvent.click(control);
  expect(change.mock.calls).toEqual([[true]]);
  expect(control.getAttribute("aria-expanded")).toBe("false");
  expect(list.hidden).toBe(true);

  rerender(draw({ open: true, onOpenChange: change }));
  expect(control.getAttribute("aria-expanded")).toBe("true");
  expect(control.getAttribute("aria-controls")).toBe(list.id);
  expect(list.hidden).toBe(false);
  expect(arrow?.getAttribute("data-icon")).toBe("chevron-down");
  expect(rowsOf(list)).toEqual([{ tag: "DIV", label: "Repository", value: "legion" }]);

  fireEvent.click(control);
  expect(change.mock.calls).toEqual([[true], [false]]);
});

test("a row draws its label in 12/16 muted and its value in 14/20, with room on a phone and a finger", () => {
  render(
    <PropertyGroup title="Code">
      <Property label="Pull requests">#19800</Property>
    </PropertyGroup>
  );
  const label = screen.getByText("Pull requests");
  const value = screen.getByText("#19800");
  const row = label.parentElement;
  expect(label.tagName).toBe("DT");
  expect(value.tagName).toBe("DD");
  expect(label.className.split(" ")).toEqual(
    expect.arrayContaining(["text-xs", "text-text-muted"])
  );
  expect(value.className.split(" ")).toEqual(
    expect.arrayContaining(["text-sm", "text-text", "wrap-anywhere", "min-w-0"])
  );
  expect(row?.className.split(" ")).toEqual(
    expect.arrayContaining(["min-h-9", "md:min-h-7", "any-pointer-coarse:min-h-11", "gap-2"])
  );
});
