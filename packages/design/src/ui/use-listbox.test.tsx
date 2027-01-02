import { expect, spyOn, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { type ListboxKeys, useListbox, useListboxRows } from "./index";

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
  startOn?: string | null;
  startQuery?: string;
  taken?: ListboxKeys;
}) {
  const [picked, setPicked] = useState<readonly string[]>([]);
  const [shown, setShown] = useState<readonly string[]>([]);
  const [left, setLeft] = useState<readonly string[]>([]);
  const list = useListbox({
    id: "fruit",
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
      <button onClick={() => list.search("", "Cherry")} type="button">
        All, at Cherry
      </button>
      <output aria-label="Marked id">{list.activeId}</output>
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

test("a list that starts on no row marks none until words or an arrow mark one", () => {
  render(<Fruit startOn={null} />);
  expect(says("Marked")).toBe("");
  type("an");
  expect(says("Marked")).toBe("Banana");
});

test("words show the row that they mark, and nothing where no row is left", () => {
  render(<Fruit />);
  press("ArrowUp");
  type("a");
  expect(says("Shown")).toBe("Cherry,Apple");
  type("q");
  expect(says("Shown")).toBe("Cherry,Apple");
});

test("words set with a row to mark leave the mark on that row and show it", () => {
  render(<Fruit />);
  type("an");
  fireEvent.click(screen.getByRole("button", { name: "All, at Cherry" }));
  expect(says("Rows")).toBe("Apple,Banana,Cherry");
  expect(says("Marked")).toBe("Cherry");
  expect(says("Shown")).toBe("Banana,Cherry");
});

test("a row's id begins with the list's and holds the row in a form that an id can have", () => {
  render(<Fruit options={["Blood orange", "Apple"]} />);
  expect(says("Marked id")).toBe("fruit-option-Blood%20orange");
  fireEvent.click(screen.getByRole("button", { name: "Unmark" }));
  expect(says("Marked id")).toBe("");
});

test.each(["altKey", "ctrlKey", "metaKey"])(
  "a key pressed with %s is left to the text box and to the caller",
  (held) => {
    render(<Fruit taken={{ ends: true, space: true }} />);
    for (const key of ["ArrowDown", "ArrowUp", "Home", "End", "Enter", " "]) {
      expect(press(key, { [held]: true }), key).toBe(true);
    }
    expect(says("Marked")).toBe("Apple");
    expect(says("Picked")).toBe("");
    expect(says("Left")).toBe("ArrowDown,ArrowUp,Home,End,Enter, ");
  }
);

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

function Plain({ onMark, startOn }: { onMark?: (row: string) => void; startOn?: string }) {
  const [picked, setPicked] = useState("");
  const list = useListbox({
    id: "plain",
    labelOf: (option) => option,
    normalize: (words) => words.toLowerCase(),
    onMark,
    onPick: setPicked,
    options: FRUIT,
    startOn,
  });
  return (
    <div data-testid="panel" style={{ overflowY: "auto" }}>
      <input aria-label="Words" {...list.searchProps} />
      <div aria-label="Fruit" id={list.optionsId} role="listbox">
        {list.visible.map((row) => (
          <div aria-selected={false} id={list.rowId(row)} key={row} role="option" tabIndex={-1}>
            {row}
          </div>
        ))}
      </div>
      <output aria-label="Picked">{picked}</output>
    </div>
  );
}

test("the search box takes its id, its words, its keys and the names of the list and the marked row from the hook", () => {
  render(<Plain />);
  const box = words();
  expect(box.id).toBe("plain-search");
  expect(box.getAttribute("aria-controls")).toBe(screen.getByRole("listbox").id);
  const marked = () => box.getAttribute("aria-activedescendant");
  expect(marked()).toBe(screen.getByRole("option", { name: "Apple" }).id);
  expect(press("ArrowDown")).toBe(false);
  expect(marked()).toBe(screen.getByRole("option", { name: "Banana" }).id);
  type("ch");
  expect((box as HTMLInputElement).value).toBe("ch");
  expect(screen.getAllByRole("option").map((row) => row.textContent)).toEqual(["Cherry"]);
  press("Enter");
  expect(says("Picked")).toBe("Cherry");
  type("q");
  expect(marked()).toBeNull();
});

function rowsOf20(run: (panel: () => HTMLElement) => void) {
  const rect = spyOn(Element.prototype, "getBoundingClientRect");
  const height = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  if (height === undefined) throw new Error("this DOM keeps clientHeight somewhere else");
  const panel = () => screen.getByTestId("panel");
  rect.mockImplementation(function (this: Element) {
    const row = screen.queryAllByRole("option").indexOf(this as HTMLElement);
    return row < 0
      ? new DOMRect(0, 0, 100, 30)
      : new DOMRect(0, row * 20 - panel().scrollTop, 100, 20);
  });
  Object.defineProperty(HTMLElement.prototype, "clientHeight", { ...height, get: () => 30 });
  try {
    run(panel);
  } finally {
    rect.mockRestore();
    Object.defineProperty(HTMLElement.prototype, "clientHeight", height);
  }
}

const WALK = ["ArrowDown", "ArrowDown", "ArrowDown", "ArrowUp"];

test.each([
  ["without a caller's onMark", false],
  ["beside a caller's onMark", true],
])("%s the panel scrolls until the marked row is in it", (_, told) => {
  rowsOf20((panel) => {
    const marks: string[] = [];
    render(<Plain onMark={told ? (row) => marks.push(row) : undefined} />);
    const shown = WALK.map((key) => {
      press(key);
      return panel().scrollTop;
    });
    expect(shown, "Banana, Cherry, Apple, Cherry").toEqual([10, 30, 0, 30]);
    expect(marks).toEqual(told ? ["Banana", "Cherry", "Apple", "Cherry"] : []);
  });
});

test("a list that opens with a row marked far down shows that row, and tells the caller of no move", () => {
  rowsOf20((panel) => {
    const marks: string[] = [];
    render(<Plain onMark={(row) => marks.push(row)} startOn="Cherry" />);
    expect(panel().scrollTop).toBe(30);
    expect(marks).toEqual([]);
    panel().scrollTop = 0;
    fireEvent.keyDown(words(), { key: "Shift" });
    expect(panel().scrollTop, "a reader's own scroll stays").toBe(0);
  });
});

function Ready({
  hold,
  marksFirst,
  picks = true,
  rows,
  taken,
}: {
  hold?: boolean;
  marksFirst?: boolean;
  picks?: boolean;
  rows: readonly string[];
  taken?: ListboxKeys;
}) {
  const [picked, setPicked] = useState<readonly string[]>([]);
  const list = useListboxRows({
    hold,
    marksFirst,
    onPick: picks ? (row) => setPicked((was) => [...was, row]) : undefined,
    rows,
  });
  return (
    <>
      <input aria-label="Words" onKeyDown={(event) => list.keys(event, taken)} />
      <button onClick={() => list.move("ArrowDown")} type="button">
        Next
      </button>
      <output aria-label="Marked">{list.active}</output>
      <output aria-label="Picked">{picked.join()}</output>
    </>
  );
}

test("ready rows: the mark goes to the first row when its own leaves, and stays there", () => {
  const view = render(<Ready rows={["a", "b", "c"]} />);
  press("ArrowDown");
  expect(says("Marked")).toBe("b");
  view.rerender(<Ready rows={["a", "c"]} />);
  expect(says("Marked")).toBe("a");
  view.rerender(<Ready rows={["new", "a", "b", "c"]} />);
  expect(says("Marked")).toBe("a");
});

test("ready rows: a marked row that leaves is forgotten, and is not marked when it comes back", () => {
  const view = render(<Ready marksFirst={false} rows={["a", "b"]} />);
  press("ArrowUp");
  expect(says("Marked")).toBe("b");
  view.rerender(<Ready marksFirst={false} rows={["a"]} />);
  expect(says("Marked")).toBe("");
  view.rerender(<Ready marksFirst={false} rows={["a", "b"]} />);
  expect(says("Marked")).toBe("");
  expect(press("Enter")).toBe(true);
  expect(says("Picked")).toBe("");
});

test("ready rows: when all rows leave, the first of the new ones is marked", () => {
  const view = render(<Ready rows={["a", "b"]} />);
  press("ArrowDown");
  view.rerender(<Ready rows={[]} />);
  expect(says("Marked")).toBe("");
  view.rerender(<Ready rows={["a", "b"]} />);
  expect(says("Marked")).toBe("a");
});

test("ready rows: until the caller holds the first row, one that comes before it takes the mark", () => {
  const view = render(<Ready hold={false} rows={["b"]} />);
  view.rerender(<Ready hold={false} rows={["a", "b"]} />);
  expect(says("Marked")).toBe("a");
  press("ArrowDown");
  view.rerender(<Ready hold={false} rows={["c", "a", "b"]} />);
  expect(says("Marked")).toBe("b");
});

test("ready rows: where the first row takes no mark, Enter picks nothing until an arrow marks one", () => {
  render(<Ready marksFirst={false} rows={["a", "b", "c"]} />);
  expect(says("Marked")).toBe("");
  expect(press("Enter")).toBe(true);
  press("ArrowUp");
  expect(says("Marked")).toBe("c");
  expect(press("Enter")).toBe(false);
  expect(says("Picked")).toBe("c");
});

test("ready rows: the arrows go round inside the rows that the caller names", () => {
  render(<Ready rows={["a", "b", "later"]} taken={{ within: 2 }} />);
  press("ArrowUp");
  expect(says("Marked")).toBe("b");
  press("ArrowDown");
  expect(says("Marked")).toBe("a");
});

test("ready rows: from a row beyond those that the caller names, an arrow goes back inside them", () => {
  const view = render(<Ready rows={["a", "b", "c", "later"]} />);
  press("ArrowUp");
  expect(says("Marked")).toBe("later");
  view.rerender(<Ready rows={["a", "b", "c", "later"]} taken={{ within: 2 }} />);
  press("ArrowUp");
  expect(says("Marked")).toBe("b");
  view.rerender(<Ready rows={["a", "b", "c", "later"]} />);
  press("ArrowDown");
  press("ArrowDown");
  view.rerender(<Ready rows={["a", "b", "c", "later"]} taken={{ within: 2 }} />);
  press("ArrowDown");
  expect(says("Marked")).toBe("a");
});

test("ready rows: with no row, Home and End are still taken where the caller asks for them", () => {
  const view = render(<Ready rows={[]} taken={{ ends: true }} />);
  for (const key of ["Home", "End"]) expect(press(key), key).toBe(false);
  view.rerender(<Ready rows={[]} />);
  for (const key of ["Home", "End"]) expect(press(key), key).toBe(true);
});

test("ready rows: a caller that hears the keys itself moves the mark by name and picks by its own rules", () => {
  render(<Ready picks={false} rows={["a", "b"]} />);
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  expect(says("Marked")).toBe("b");
  expect(press("Enter")).toBe(true);
});
