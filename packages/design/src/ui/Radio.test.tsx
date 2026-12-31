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

test("Enter on a radio whose group names a form elsewhere presses that form's submit button", () => {
  const presses: string[] = [];
  render(
    <>
      <RadioGroup form="elsewhere" label="Urgency" value="low">
        <Radio label="Low" value="low" />
      </RadioGroup>
      <form
        id="elsewhere"
        onSubmit={(event) => {
          event.preventDefault();
          presses.push("submit");
        }}
      >
        <button type="submit">Send</button>
      </form>
    </>
  );
  fireEvent.keyDown(screen.getByRole("radio", { name: "Low" }), { key: "Enter" });
  expect(presses).toEqual(["submit"]);
});

test("a held Enter on a radio presses the submit button of its form once", () => {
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
      <button type="submit">Save</button>
    </form>
  );
  const low = screen.getByRole("radio", { name: "Low" });
  fireEvent.keyDown(low, { key: "Enter" });
  fireEvent.keyDown(low, { key: "Enter", repeat: true });
  fireEvent.keyDown(low, { key: "Enter", repeat: true });
  expect(presses).toEqual(["submit"]);
  fireEvent.keyDown(low, { key: "Enter" });
  expect(presses, "a second press of Enter").toEqual(["submit", "submit"]);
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

const HOLDS = {
  "aria-disabled": { group: {}, own: { "aria-disabled": true } },
  "its group's readOnly": { group: { readOnly: true }, own: {} },
  "its own readOnly": { group: {}, own: { readOnly: true } },
} as const;

for (const [hold, { group, own }] of Object.entries(HOLDS)) {
  for (const labelHidden of [false, true]) {
    const radio = labelHidden ? "a radio with a hidden label" : "a radio";
    const renderHeld = (calls: string[]) =>
      render(
        <form
          onSubmit={(event) => {
            event.preventDefault();
            calls.push("submit");
          }}
        >
          <RadioGroup
            {...group}
            defaultValue="low"
            label="Urgency"
            onValueChange={(value) => calls.push(`chose ${value}`)}
          >
            {["Low", "High"].map((name) => (
              <Radio
                {...own}
                key={name}
                label={name}
                labelHidden={labelHidden}
                onClick={() => calls.push(`pressed ${name}`)}
                value={name.toLowerCase()}
              />
            ))}
          </RadioGroup>
          <button type="submit">Send</button>
        </form>
      );

    test(`Enter on ${radio} held by ${hold} sends no form`, () => {
      const calls: string[] = [];
      renderHeld(calls);
      for (const name of ["Low", "High"]) {
        fireEvent.keyDown(screen.getByRole("radio", { name }), { key: "Enter" });
      }
      expect(calls).toEqual([]);
    });

    test(`a press on ${radio} held by ${hold} calls nothing and chooses nothing, on the chosen one too`, () => {
      const calls: string[] = [];
      renderHeld(calls);
      for (const name of ["Low", "High"]) {
        fireEvent.click(screen.getByRole("radio", { name }));
      }
      expect(calls).toEqual([]);
      expect(screen.getByRole("radio", { name: "Low" }).getAttribute("aria-checked")).toBe("true");
    });
  }
}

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

test("a radio with a hidden label draws its circle alone, with the label as its name", () => {
  const { container } = render(
    <RadioGroup label="Answer" labelHidden value="ship">
      <Radio label="Ship it" labelHidden value="ship" />
    </RadioGroup>
  );
  const ship = screen.getByRole("radio", { name: "Ship it" });
  expect(container.querySelector("label")).toBeNull();
  expect(container.textContent).toBe("");
  expect(ship.hasAttribute("data-radio-alone")).toBe(true);
});

test("a radio with a hidden label takes its caller's rich words as its name, and a press on the chosen one reaches the caller", () => {
  const presses: string[] = [];
  render(
    <RadioGroup
      defaultValue="wait"
      label="Answer"
      labelHidden
      onValueChange={(value) => presses.push(`chose ${value}`)}
    >
      <Radio
        aria-labelledby="ship-words"
        data-key="1"
        label="Ship it"
        labelHidden
        onClick={() => presses.push("pressed")}
        value="ship"
      />
      <span id="ship-words">
        <b>Ship</b> it today
      </span>
      <Radio label="Wait" value="wait" />
    </RadioGroup>
  );
  const ship = screen.getByRole("radio", { name: "Ship it today" });
  expect(ship.dataset["key"]).toBe("1");
  fireEvent.click(ship);
  expect(presses).toEqual(["pressed", "chose ship"]);
  expect(ship.getAttribute("aria-checked")).toBe("true");
  fireEvent.click(ship);
  expect(presses).toEqual(["pressed", "chose ship", "pressed"]);
});
