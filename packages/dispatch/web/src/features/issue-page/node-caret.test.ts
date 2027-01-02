import { afterEach, expect, test } from "bun:test";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { confineKey } from "./node-caret";

afterEach(() => {
  document.body.replaceChildren();
  window.getSelection()?.removeAllRanges();
});

function heldRow(): { control: HTMLButtonElement; editable: HTMLElement; row: HTMLElement } {
  const row = document.body.appendChild(document.createElement("div"));
  const editable = row.appendChild(document.createElement("div"));
  editable.contentEditable = "true";
  const held = editable.appendChild(document.createElement("p"));
  held.setAttribute(BLOCK_ID_ATTRIBUTE, "held");
  held.textContent = "The held block";
  const diagram = editable.appendChild(document.createElement("div"));
  diagram.setAttribute(BLOCK_ID_ATTRIBUTE, "diagram");
  const frame = diagram.appendChild(document.createElement("div"));
  frame.contentEditable = "false";
  const control = frame.appendChild(document.createElement("button"));
  control.textContent = "Show whole diagram";
  const other = editable.appendChild(document.createElement("p"));
  other.textContent = "Another block";
  const text = other.firstChild;
  if (text === null) throw new Error("the other block has no text");
  window.getSelection()?.setBaseAndExtent(text, 0, text, 0);
  return { control, editable, row };
}

function press(target: HTMLElement, key: string): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key });
  target.dispatchEvent(event);
  return event;
}

test("Enter and Space on a control inside the held text reach the control, while a key in the text outside the held block is still stopped", () => {
  const { control, editable, row } = heldRow();
  row.addEventListener("keydown", (event) => confineKey(row, "held", event), { capture: true });

  expect(press(control, "Enter").defaultPrevented, "Enter presses the control").toBe(false);
  expect(press(control, " ").defaultPrevented, "Space presses the control").toBe(false);
  expect(
    press(editable, "Enter").defaultPrevented,
    "Enter in the text, with the caret outside the held block, edits nothing"
  ).toBe(true);
});
