import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Collapsible } from "./Collapsible";

test("a collapsible's button opens and closes its panel", () => {
  render(
    <Collapsible label="Details">
      <p>The panel</p>
    </Collapsible>
  );
  const button = screen.getByRole("button", { name: "Details" });
  expect(button.getAttribute("aria-expanded")).toBe("false");
  expect(screen.queryByText("The panel")).toBeNull();
  const arrow = button.querySelector("svg");
  expect(arrow?.getAttribute("data-icon")).toBe("chevron-right");
  fireEvent.click(button);
  expect(arrow?.getAttribute("data-icon")).toBe("chevron-down");
  expect(button.getAttribute("aria-expanded")).toBe("true");
  expect(screen.getByText("The panel")).toBeDefined();
  fireEvent.click(button);
  expect(button.getAttribute("aria-expanded")).toBe("false");
  expect(screen.queryByText("The panel")).toBeNull();
});

test("a collapsible drawn open shows its panel", () => {
  render(
    <Collapsible defaultOpen label="Details">
      <p>The panel</p>
    </Collapsible>
  );
  expect(screen.getByRole("button", { name: "Details" }).getAttribute("aria-expanded")).toBe(
    "true"
  );
  expect(screen.getByText("The panel")).toBeDefined();
});

test("a collapsible tells its caller only whether it opens", () => {
  const change = mock((_open: boolean) => {});
  render(
    <Collapsible label="Details" onOpenChange={change}>
      <p>The panel</p>
    </Collapsible>
  );
  const button = screen.getByRole("button", { name: "Details" });
  fireEvent.click(button);
  fireEvent.click(button);
  expect(change.mock.calls).toEqual([[true], [false]]);
});

test("a heading beside the arrow leaves the fold to the arrow, which keeps a name of its own", () => {
  render(
    <Collapsible
      defaultOpen
      heading={<a href="/projects">Projects</a>}
      label="Projects"
      triggerLabel="Hide projects"
      variant="navigation"
    >
      <p>The list</p>
    </Collapsible>
  );
  const arrow = screen.getByRole("button", { name: "Hide projects" });
  const word = screen.getByRole("link", { name: "Projects" });
  expect(arrow.textContent).toBe("");
  expect(arrow.contains(word)).toBe(false);
  fireEvent.click(word);
  expect(screen.getByText("The list")).toBeDefined();
  fireEvent.click(arrow);
  expect(screen.queryByText("The list")).toBeNull();
  expect(screen.getByRole("link", { name: "Projects" })).toBe(word);
});

test("an arrow with no name of its own takes the label of its heading", () => {
  render(
    <Collapsible heading={<a href="/projects">Projects</a>} label="Projects" variant="navigation">
      <p>The list</p>
    </Collapsible>
  );
  expect(screen.getByRole("button", { name: "Projects" }).textContent).toBe("");
});
