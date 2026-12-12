import { expect, test } from "bun:test";
import { act, render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type {} from "../tests/jest-dom";
import { families } from "./src/families";

// Each entry renders real public-package controls over the same synthetic sample vocabulary.
test("each shared control family renders from the package's public entries: tables sort rows", async () => {
  const view = render(<families.tables />);
  const table = view.getByRole("table", { name: "Samples" });
  expect(
    within(table)
      .getAllByRole("row")
      .slice(1)
      .map((row) => within(row).getAllByRole("cell")[0]?.textContent)
  ).toEqual(["Beta", "Alpha", "Gamma"]);
  await userEvent.setup().click(within(table).getByRole("button", { name: /Name/ }));
  expect(
    within(table)
      .getAllByRole("row")
      .slice(1)
      .map((row) => within(row).getAllByRole("cell")[0]?.textContent)
  ).toEqual(["Alpha", "Beta", "Gamma"]);
  view.unmount();
});
test("each shared control family renders from the package's public entries: pager changes the visible page", async () => {
  const view = render(<families.pager />);
  expect(view.getByRole("status")).toHaveTextContent("Alpha, Beta");
  await userEvent.setup().click(view.getByRole("button", { name: "Next ›" }));
  expect(view.getByRole("status")).toHaveTextContent("Gamma");
  expect(view.getByRole("button", { name: "Next ›" })).toHaveAttribute("aria-disabled", "true");
  view.unmount();
});
test("each shared control family renders from the package's public entries: tabs move selection and focus", async () => {
  const view = render(<families.tabs />);
  act(() => view.getByRole("tab", { name: "Overview" }).focus());
  await userEvent.setup().keyboard("{ArrowRight}");
  expect(view.getByRole("tab", { name: "History" })).toHaveFocus();
  expect(view.getByRole("tab", { name: "History" })).toHaveAttribute("aria-selected", "true");
  expect(view.getByRole("tabpanel")).toHaveTextContent("Past samples");
  view.unmount();
});
test("each shared control family renders from the package's public entries: search narrows results", async () => {
  const view = render(<families.search />);
  await userEvent.setup().type(view.getByRole("searchbox", { name: "Search samples" }), "bet");
  expect(
    within(view.getByRole("list", { name: "Results" }))
      .getAllByRole("listitem")
      .map((row) => row.textContent)
  ).toEqual(["Beta"]);
  view.unmount();
});
test("each shared control family renders from the package's public entries: filters select and narrow rows", async () => {
  const view = render(<families.filters />);
  const user = userEvent.setup();
  await user.click(view.getByRole("button", { name: "Category" }));
  await user.click(view.getByRole("option", { name: "Blue" }));
  expect(view.getByRole("option", { name: "Blue" })).toHaveAttribute("aria-selected", "true");
  expect(
    within(view.getByRole("list", { name: "Results" }))
      .getAllByRole("listitem")
      .map((row) => row.textContent)
  ).toEqual(["Beta"]);
  view.unmount();
});
test("each shared control family renders from the package's public entries: segmented controls change the view", async () => {
  const view = render(<families.segmented />);
  await userEvent.setup().click(view.getByRole("button", { name: "Compact" }));
  expect(view.getByRole("button", { name: "Compact" })).toHaveAttribute("aria-pressed", "true");
  expect(view.getByRole("button", { name: "Comfortable" })).toHaveAttribute(
    "aria-pressed",
    "false"
  );
  expect(view.getByRole("status")).toHaveTextContent("Compact samples");
  view.unmount();
});
test("each shared control family renders from the package's public entries: chips remove a selected filter", async () => {
  const view = render(<families.chips />);
  await userEvent.setup().click(view.getByRole("button", { name: "Remove Blue filter" }));
  expect(view.queryByRole("button", { name: "Remove Blue filter" })).toBeNull();
  expect(view.getByRole("status")).toHaveTextContent("No filters");
  view.unmount();
});
test("each shared control family renders from the package's public entries: badges expose the current count", async () => {
  const view = render(<families.badges />);
  expect(view.getByRole("status", { name: "Attention count" })).toHaveTextContent("3");
  await userEvent.setup().click(view.getByRole("button", { name: "Resolve one" }));
  expect(view.getByRole("status", { name: "Attention count" })).toHaveTextContent("2");
  view.unmount();
});
test("each shared control family renders from the package's public entries: buttons perform actions and explain refusal", async () => {
  const view = render(<families.buttons />);
  const user = userEvent.setup();
  await user.click(view.getByRole("button", { name: "Run sample" }));
  expect(view.getByRole("status")).toHaveTextContent("Ran 1 sample");
  const refused = view.getByRole("button", { name: "Unavailable action" });
  expect(refused).toHaveAttribute("aria-disabled", "true");
  await user.click(refused);
  expect(refused).toHaveAccessibleDescription("No sample is selected.");
  expect(view.getByRole("status")).toHaveTextContent("Ran 1 sample");
  view.unmount();
});
test("each shared control family renders from the package's public entries: selection bars act on selected rows", async () => {
  const view = render(<families.selection />);
  const user = userEvent.setup();
  expect(view.queryByRole("toolbar", { name: "Selected samples" })).toBeNull();
  await user.click(view.getByRole("checkbox", { name: "Select Alpha" }));
  expect(view.getByRole("toolbar", { name: "Selected samples" })).toHaveTextContent("1 selected");
  await user.click(view.getByRole("button", { name: "Archive selected" }));
  expect(view.queryByRole("checkbox", { name: "Select Alpha" })).toBeNull();
  expect(view.queryByRole("toolbar", { name: "Selected samples" })).toBeNull();
  view.unmount();
});
test("each shared control family renders from the package's public entries: empty states offer a working recovery", async () => {
  const view = render(<families.empty />);
  expect(view.getByRole("region", { name: "No samples" })).toHaveTextContent("No samples match.");
  await userEvent.setup().click(view.getByRole("button", { name: "Reset filters" }));
  expect(view.queryByRole("region", { name: "No samples" })).toBeNull();
  expect(view.getByRole("listitem")).toHaveTextContent("Alpha");
  view.unmount();
});
test("each shared control family renders from the package's public entries: dialogs dismiss and return keyboard focus", async () => {
  const view = render(<families.dialogs />);
  const user = userEvent.setup();
  const trigger = view.getByRole("button", { name: "Open confirmation" });
  await user.click(trigger);
  const dialog = view.getByRole("dialog", { name: "Run sample?" });
  expect(dialog).toHaveAttribute("aria-modal", "true");
  expect(dialog.contains(document.activeElement)).toBe(true);
  await user.keyboard("{Escape}");
  expect(view.queryByRole("dialog")).toBeNull();
  expect(trigger).toHaveFocus();
  view.unmount();
});
