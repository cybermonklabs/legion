import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Radio, RadioGroup } from "./Radio";

test("a radio group is named by its label, and each radio by its own", () => {
  const { rerender } = render(
    <RadioGroup label="Urgency" value="low">
      <Radio label="Low" value="low" />
      <Radio label="High" value="high" />
    </RadioGroup>
  );
  expect(screen.getByRole("radiogroup", { name: "Urgency" })).toBeDefined();
  const low = screen.getByRole("radio", { name: "Low" });
  const high = screen.getByRole("radio", { name: "High" });
  expect([low.getAttribute("aria-checked"), high.getAttribute("aria-checked")]).toEqual([
    "true",
    "false",
  ]);
  rerender(
    <RadioGroup label="Urgency" value="high">
      <Radio label="Low" value="low" />
      <Radio label="High" value="high" />
    </RadioGroup>
  );
  expect([low.getAttribute("aria-checked"), high.getAttribute("aria-checked")]).toEqual([
    "false",
    "true",
  ]);
});

test("a radio group draws its label above its radios, and that label names it", () => {
  render(
    <RadioGroup label="Urgency" value="low">
      <Radio label="Low" value="low" />
    </RadioGroup>
  );
  const group = screen.getByRole("radiogroup", { name: "Urgency" });
  const label = screen.getByText("Urgency");
  expect(group.hasAttribute("aria-label")).toBe(false);
  expect(label.id).not.toBe("");
  expect(group.getAttribute("aria-labelledby")).toBe(label.id);
  expect(label.compareDocumentPosition(group) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});

test("Ctrl+Enter and Cmd+Enter on a radio reach the page around it; Enter alone does not", () => {
  const keys: [string, boolean][] = [];
  render(
    <RadioGroup label="Urgency" value="low">
      <Radio
        label="Low"
        onKeyDown={(event) => keys.push([event.key, event.baseUIHandlerPrevented === true])}
        value="low"
      />
    </RadioGroup>
  );
  const low = screen.getByRole("radio", { name: "Low" });
  fireEvent.keyDown(low, { key: "Enter", ctrlKey: true });
  fireEvent.keyDown(low, { key: "Enter", metaKey: true });
  expect(fireEvent.keyDown(low, { key: "Enter" })).toBe(false);
  expect(keys).toEqual([
    ["Enter", true],
    ["Enter", true],
    ["Enter", false],
  ]);
});

test("an input method's Enter on a radio is left to the input method", () => {
  render(
    <RadioGroup label="Urgency" value="low">
      <Radio label="Low" value="low" />
    </RadioGroup>
  );
  const low = screen.getByRole("radio", { name: "Low" });
  expect(fireEvent.keyDown(low, { isComposing: true, key: "Enter" })).toBe(true);
  expect(fireEvent.keyDown(low, { key: "Enter" })).toBe(false);
});

test("a list of radios can hide its label, which still names it, and draws a radio's detail after its label", () => {
  render(
    <RadioGroup label="View" labelHidden layout="list" value="spec">
      <Radio detail={<b>3 open</b>} label="Spec" value="spec" />
      <Radio label="Plan" value="plan" />
    </RadioGroup>
  );
  expect(screen.getByRole("radiogroup", { name: "View" })).toBeDefined();
  expect(screen.queryByText("View")).toBeNull();
  expect(screen.getByRole("radio", { name: "Spec 3 open" })).toBeDefined();
  expect(screen.getByRole("radio", { name: "Plan" })).toBeDefined();
});
