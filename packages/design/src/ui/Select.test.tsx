import { expect, mock, test } from "bun:test";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { Select, SelectItem, SelectPopup, SelectTrigger, SelectValue } from "./Select";

const STEPS = ["Backlog", "Todo", "Testing", "Triage"];

async function renderSteps() {
  const picked = mock((_step: string | null) => {});
  const keys = mock((_key: string) => {});
  render(
    <Select<string> defaultValue="Backlog" onValueChange={(step) => picked(step)}>
      <SelectTrigger aria-label="Step" onKeyDown={(event) => keys(event.key)}>
        <SelectValue />
      </SelectTrigger>
      <SelectPopup aria-label="Step">
        {STEPS.map((step) => (
          <SelectItem key={step} value={step}>
            {step}
          </SelectItem>
        ))}
      </SelectPopup>
    </Select>
  );
  const trigger = screen.getByRole("combobox", { name: "Step" });
  await act(async () => trigger.focus());
  return { keys, picked, trigger };
}

test.each([
  ["isComposing", { isComposing: true }],
  ["key code 229", { keyCode: 229 }],
] as const)(
  "a letter that an input method takes, marked by %s, picks nothing over a closed list and stays the browser's",
  async (_mark, mark) => {
    const { keys, picked, trigger } = await renderSteps();
    expect(fireEvent.keyDown(trigger, { ...mark, key: "t" })).toBe(true);
    expect(picked).not.toHaveBeenCalled();
    expect(keys).not.toHaveBeenCalled();
    fireEvent.keyDown(trigger, { key: "t" });
    expect(picked.mock.calls).toEqual([["Todo"]]);
    expect(keys.mock.calls).toEqual([["t"]]);
  }
);

test("a letter held down over a closed list picks once", async () => {
  const { picked, trigger } = await renderSteps();
  fireEvent.keyDown(trigger, { key: "t" });
  for (let held = 0; held < 3; held += 1) fireEvent.keyDown(trigger, { key: "t", repeat: true });
  expect(picked.mock.calls).toEqual([["Todo"]]);
});

test("an arrow key held down still opens a closed list", async () => {
  const { picked, trigger } = await renderSteps();
  fireEvent.keyDown(trigger, { key: "ArrowDown", repeat: true });
  await waitFor(() => expect(trigger.getAttribute("aria-expanded")).toBe("true"));
  expect(picked).not.toHaveBeenCalled();
});
