import { afterEach, expect, spyOn, test } from "bun:test";

import { lineAt } from "./readers-line";

const HEIGHT = 400;
const MIDDLE = HEIGHT / 2;

let restore: (() => void)[] = [];

afterEach(() => {
  for (const each of restore) each();
  restore = [];
  document.body.replaceChildren();
});

function threadOf(turn: string): HTMLElement {
  const thread = document.createElement("div");
  thread.setAttribute("data-box", `0 ${HEIGHT}`);
  thread.innerHTML = `<div data-box="-900 1800"><div data-message-id="a" ${turn}</div></div>`;
  document.body.append(thread);
  thread.scrollTop = 900;
  const boxOf = (element: Element): DOMRect => {
    const [top = 0, height = 0] = (element.getAttribute("data-box") ?? "0 0")
      .split(" ")
      .map(Number);
    return new DOMRect(0, top, 100, height);
  };
  const rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return boxOf(this);
  });
  const hits = spyOn(document, "elementFromPoint").mockImplementation(
    (_x, y) =>
      [...thread.querySelectorAll("[data-box]:not([data-narrow])")]
        .filter((element) => {
          const { bottom, top } = boxOf(element);
          return top <= y && y < bottom;
        })
        .at(-1) ?? null
  );
  restore = [() => rects.mockRestore(), () => hits.mockRestore()];
  return thread;
}

function heldName(turn: string): string | null {
  return nameOf(lineAt(threadOf(turn)));
}

function nameOf(line: ReturnType<typeof lineAt>): string | null {
  if (line === null || line === "top") throw new Error(`no line is held: ${line}`);
  return line[0]?.element.getAttribute("data-name") ?? null;
}

test("a paragraph across the middle is the line", () => {
  expect(
    heldName(`data-name="turn" data-box="-900 1800">
      <p data-name="above" data-box="0 90">Above</p>
      <p data-name="across" data-box="106 200">Across</p>`)
  ).toBe("across");
});

test("the middle in the gap between two paragraphs takes the one below, whose top moves as the text above wraps", () => {
  expect(
    heldName(`data-name="turn" data-box="-900 1800">
      <p data-name="above" data-box="0 ${MIDDLE - 2}">Above</p>
      <p data-name="below" data-box="${MIDDLE + 14} 90">Below</p>`)
  ).toBe("below");
});

test("a dialog over the thread does not hide the paragraph across the middle", () => {
  const thread = threadOf(`data-name="turn" data-box="-900 1800">
      <p data-name="above" data-box="0 90">Above</p>
      <p data-name="across" data-box="106 200">Across</p>`);
  const dialog = document.body.appendChild(document.createElement("dialog"));
  spyOn(document, "elementFromPoint").mockReturnValue(dialog);
  expect(nameOf(lineAt(thread))).toBe("across");
});

test("the middle in a list's gap takes the item below", () => {
  expect(
    heldName(`data-name="turn" data-box="-900 1800">
      <ul data-name="list" data-box="0 400">
        <li data-name="above" data-box="0 ${MIDDLE - 4}">Above</li>
        <li data-name="below" data-box="${MIDDLE + 4} 90">Below</li>
      </ul>`)
  ).toBe("below");
});

test("a paragraph is the line where its own words are, below a word drawn apart in it", () => {
  expect(
    heldName(`data-name="turn" data-box="-900 1800">
      <p data-name="across" data-box="${MIDDLE - 60} 68">
        <code data-name="code" data-box="${MIDDLE - 60} 20">parse</code> and its own words
      </p>
      <p data-name="below" data-box="${MIDDLE + 14} 90">Below</p>`)
  ).toBe("across");
});

test("a block across the middle that is too narrow to be under it is the line, not the turn around it", () => {
  expect(
    heldName(`data-name="turn" data-box="-900 1800">
      <p data-name="above" data-box="0 90">Above</p>
      <div data-name="scroller" data-narrow data-box="106 200">
        <table data-name="table" data-narrow data-box="106 200"></table>
      </div>`)
  ).toBe("table");
});

test("a box whose first child starts below the middle is the line", () => {
  expect(
    heldName(`data-name="turn" data-box="-900 1800">
      <div data-name="card" data-box="${MIDDLE - 10} 200">
        <span hidden data-name="hidden">Hidden</span>
        <p data-name="below" data-box="${MIDDLE + 6} 90">Below</p>
      </div>`)
  ).toBe("card");
});

test("a gap too deep to see past keeps the box it is in", () => {
  expect(
    heldName(`data-name="turn" data-box="-900 1800">
      <p data-name="above" data-box="0 ${MIDDLE - 2}">Above</p>`)
  ).toBe("turn");
});
