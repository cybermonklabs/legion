import { expect, mock, test } from "bun:test";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { Select, SelectItem, SelectPopup, SelectTrigger, SelectValue } from "./Select";

const STEPS = ["Backlog", "Todo", "Testing", "Triage"];

const INPUT_METHOD_MARKS = [
  ["isComposing", { isComposing: true }],
  ["key code 229", { keyCode: 229 }],
] as const;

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

async function openStepsOnTodo() {
  const { picked, trigger } = await renderSteps();
  fireEvent.keyDown(trigger, { key: "ArrowDown" });
  const list = await screen.findByRole("listbox", { name: "Step" });
  const row = (name: string) => within(list).getByRole("option", { name });
  await waitFor(() => expect(focusedWords()).toBe("Backlog"));
  fireEvent.keyDown(row("Backlog"), { key: "ArrowDown" });
  await waitFor(() => expect(focusedWords()).toBe("Todo"));
  return { list, picked, row, trigger };
}

const focusedWords = () => document.activeElement?.textContent;

async function nextFrames() {
  await act(async () => {
    const frames = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
    await frames.promise;
  });
}

test.each(INPUT_METHOD_MARKS)(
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

test.each(
  INPUT_METHOD_MARKS.flatMap(([mark, marked]) =>
    (["b", "Enter", " "] as const).map((key) => [key, mark, marked] as const)
  )
)(
  "%j that an input method takes, marked by %s, moves and picks nothing in an open list, and an ordinary Enter then picks",
  async (key, _mark, marked) => {
    const { picked, row, trigger } = await openStepsOnTodo();
    const todo = row("Todo");
    const leftToBrowser = fireEvent.keyDown(todo, { ...marked, key });
    fireEvent.keyUp(todo, { ...marked, key });
    await nextFrames();
    expect(picked.mock.calls).toEqual([]);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(focusedWords()).toBe("Todo");
    expect(leftToBrowser).toBe(true);

    fireEvent.keyDown(row("Todo"), { key: "Enter" });
    await waitFor(() => expect(trigger.getAttribute("aria-expanded")).toBe("false"));
    expect(picked.mock.calls).toEqual([["Todo"]]);
  }
);

test.each(INPUT_METHOD_MARKS)(
  "a letter that an input method takes, marked by %s, moves to no row as it reaches the open list itself; the same letter alone does",
  async (_mark, marked) => {
    const { list } = await openStepsOnTodo();
    const leftToBrowser = fireEvent.keyDown(list, { ...marked, key: "b" });
    await nextFrames();
    expect(focusedWords()).toBe("Todo");
    expect(leftToBrowser).toBe(true);

    fireEvent.keyDown(list, { key: "b" });
    await waitFor(() => expect(focusedWords()).toBe("Backlog"));
  }
);
