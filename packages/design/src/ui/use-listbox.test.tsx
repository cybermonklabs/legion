import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { type ListboxKeys, useListbox } from "./index";

const FRUIT = ["Apple", "Banana", "Cherry"];

function Fruit({
  creates = false,
  options = FRUIT,
  startOn,
  startQuery,
  taken,
}: {
  creates?: boolean;
  options?: readonly string[];
  startOn?: string;
  startQuery?: string;
  taken?: ListboxKeys;
}) {
  const [picked, setPicked] = useState<readonly string[]>([]);
  const [shown, setShown] = useState<readonly string[]>([]);
  const [left, setLeft] = useState<readonly string[]>([]);
  const list = useListbox({
    extraRow: (words) => (creates && words !== "" ? words : undefined),
    labelOf: (option) => option,
    normalize: (words) => words.toLowerCase(),
    onMark: (row) => setShown((was) => [...was, row]),
    onPick: (row) => setPicked((was) => [...was, row]),
    options,
    startOn,
    startQuery,
  });
  return (
    <>
      <input
        aria-label="Words"
        onChange={(event) => list.search(event.target.value)}
        onKeyDown={(event) => {
          if (!list.keys(event, taken)) setLeft((was) => [...was, event.key]);
        }}
        value={list.query}
      />
      <button onClick={() => list.setActive(null)} type="button">
        Unmark
      </button>
      <output aria-label="Marked">{list.active}</output>
      <output aria-label="Rows">{list.rows.join()}</output>
      <output aria-label="Created">{list.extra}</output>
      <output aria-label="Shown">{shown.join()}</output>
      <output aria-label="Picked">{picked.join()}</output>
      <output aria-label="Left">{left.join()}</output>
    </>
  );
}

const words = () => screen.getByRole("textbox", { name: "Words" });
const says = (name: string) => screen.getByRole("status", { name }).textContent;
const press = (key: string, init = {}) => fireEvent.keyDown(words(), { key, ...init });
const type = (value: string) => fireEvent.change(words(), { target: { value } });

test("the arrows mark the rows in turn, go round at both ends and show each row they mark", () => {
  render(<Fruit />);
  expect(says("Marked")).toBe("Apple");
  expect(press("ArrowDown")).toBe(false);
  press("ArrowDown");
  press("ArrowDown");
  expect(says("Marked")).toBe("Apple");
  press("ArrowUp");
  expect(says("Marked")).toBe("Cherry");
  expect(says("Shown")).toBe("Banana,Cherry,Apple,Cherry");
});

test("with no row marked, ArrowDown marks the first and ArrowUp the last, and Enter is left to the caller", () => {
  render(<Fruit />);
  fireEvent.click(screen.getByRole("button", { name: "Unmark" }));
  expect(says("Marked")).toBe("");
  expect(press("Enter")).toBe(true);
  expect(says("Left")).toBe("Enter");
  press("ArrowUp");
  expect(says("Marked")).toBe("Cherry");
  fireEvent.click(screen.getByRole("button", { name: "Unmark" }));
  press("ArrowDown");
  expect(says("Marked")).toBe("Apple");
});

test("words keep the rows that hold them, and mark the first", () => {
  render(<Fruit />);
  press("ArrowUp");
  type(" AN ");
  expect(says("Rows")).toBe("Banana");
  expect(says("Marked")).toBe("Banana");
  type("");
  expect(says("Rows")).toBe("Apple,Banana,Cherry");
  expect(says("Marked")).toBe("Apple");
});

test("a list that opens with words shows them, keeps the rows that hold them and marks the first", () => {
  render(<Fruit startQuery="an" />);
  expect((words() as HTMLInputElement).value).toBe("an");
  expect(says("Rows")).toBe("Banana");
  expect(says("Marked")).toBe("Banana");
  type("");
  expect(says("Rows")).toBe("Apple,Banana,Cherry");
});

test("the mark stays on its row when the options come in another order or spelling", () => {
  const view = render(<Fruit startOn="Banana" />);
  expect(says("Marked")).toBe("Banana");
  view.rerender(<Fruit options={["Cherry", "banana", "Apple"]} startOn="Banana" />);
  expect(says("Marked")).toBe("banana");
  press("ArrowDown");
  expect(says("Marked")).toBe("Apple");
});

test("a row marked because the list opened keeps the mark when another comes before it", () => {
  const view = render(<Fruit options={["Banana"]} />);
  view.rerender(<Fruit />);
  expect(says("Marked")).toBe("Banana");
});

test("the extra row stands last, and Enter picks it as any other", () => {
  render(<Fruit creates />);
  expect(says("Created")).toBe("");
  type("an");
  expect(says("Rows")).toBe("Banana,an");
  expect(says("Marked")).toBe("Banana");
  type("Cherry pie ");
  expect(says("Rows")).toBe("Cherry pie");
  expect(says("Created")).toBe("Cherry pie");
  expect(press("Enter")).toBe(false);
  expect(says("Picked")).toBe("Cherry pie");
});

test("a key held down picks the marked row once, and its repeats are not left to the caller", () => {
  render(<Fruit taken={{ space: true }} />);
  for (const key of ["Enter", " "]) {
    expect(press(key)).toBe(false);
    expect(press(key, { repeat: true })).toBe(false);
  }
  expect(says("Picked")).toBe("Apple,Apple");
  expect(says("Left")).toBe("");
});

test("Home, End and Space are left to the caller unless it asks for them", () => {
  const view = render(<Fruit />);
  for (const key of ["End", "Home", " "]) expect(press(key)).toBe(true);
  expect(says("Left")).toBe("End,Home, ");
  expect(says("Picked")).toBe("");
  view.rerender(<Fruit taken={{ ends: true, space: true }} />);
  press("End");
  expect(says("Marked")).toBe("Cherry");
  press("Home");
  expect(says("Marked")).toBe("Apple");
  expect(press(" ")).toBe(false);
  expect(says("Picked")).toBe("Apple");
  expect(says("Left")).toBe("End,Home, ");
});

test("with no rows, the arrows and Enter are left to the caller", () => {
  render(<Fruit options={[]} />);
  for (const key of ["ArrowDown", "ArrowUp", "Enter"]) expect(press(key)).toBe(true);
  expect(says("Left")).toBe("ArrowDown,ArrowUp,Enter");
});

test.each([
  ["isComposing", { isComposing: true }],
  ["key code 229", { keyCode: 229 }],
])("a key of an input method (%s) does nothing, and is not left to the caller", (_, init) => {
  render(<Fruit taken={{ ends: true, space: true }} />);
  for (const key of ["ArrowDown", "End", "Enter", " "]) expect(press(key, init)).toBe(true);
  expect(says("Marked")).toBe("Apple");
  expect(says("Picked")).toBe("");
  expect(says("Left")).toBe("");
});
