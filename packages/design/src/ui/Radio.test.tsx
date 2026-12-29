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

test("Enter on a radio presses the submit button of its form, as on a native radio, unless the caller takes the key", () => {
  const presses: string[] = [];
  let takes = false;
  render(
    <form
      onSubmit={(event) => {
        event.preventDefault();
        presses.push("submit");
      }}
    >
      <RadioGroup label="Urgency" value="low">
        <Radio
          label="Low"
          onKeyDown={(event) => {
            if (takes) event.preventDefault();
          }}
          value="low"
        />
      </RadioGroup>
      <button onClick={() => presses.push("cancel")} type="button">
        Cancel
      </button>
      <button onClick={() => presses.push("save")} type="submit">
        Save
      </button>
    </form>
  );
  const low = screen.getByRole("radio", { name: "Low" });
  fireEvent.keyDown(low, { key: "Enter" });
  expect(presses).toEqual(["save", "submit"]);
  fireEvent.keyDown(low, { ctrlKey: true, key: "Enter" });
  takes = true;
  fireEvent.keyDown(low, { key: "Enter" });
  expect(presses).toEqual(["save", "submit"]);
});

test("Enter on a radio presses a form's plain button, which submits as a native radio does", () => {
  const presses: string[] = [];
  render(
    <form
      onSubmit={(event) => {
        event.preventDefault();
        presses.push("submit");
      }}
    >
      <RadioGroup label="Urgency" value="low">
        <Radio label="Low" value="low" />
      </RadioGroup>
      <button onClick={() => presses.push("clear")} type="reset">
        Clear
      </button>
      {/* biome-ignore lint/a11y/useButtonType: a button with no type is the case under test */}
      <button onClick={() => presses.push("create")}>Create</button>
    </form>
  );
  fireEvent.keyDown(screen.getByRole("radio", { name: "Low" }), { key: "Enter" });
  expect(presses).toEqual(["create", "submit"]);
});

test("a radio group held read-only keeps its choice, and its radios can take the focus", () => {
  const changes: unknown[] = [];
  render(
    <RadioGroup label="Urgency" onValueChange={(value) => changes.push(value)} readOnly value="low">
      <Radio aria-disabled label="Low" value="low" />
      <Radio aria-disabled label="High" value="high" />
    </RadioGroup>
  );
  const high = screen.getByRole("radio", { name: "High" });
  high.focus();
  fireEvent.click(high);
  expect(document.activeElement).toBe(high);
  expect(high.getAttribute("aria-disabled")).toBe("true");
  expect(changes).toEqual([]);
});
