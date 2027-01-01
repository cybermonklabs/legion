import { afterEach, expect, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { createRef } from "react";

import { KeptReading } from "./KeptReading";

const COLUMN_HEIGHT = 400;
const ABOVE = 100;
const REPLY = 300;

let restore: (() => void)[] = [];

afterEach(() => {
  for (const each of restore) each();
  restore = [];
});

function draw({ busy = false, scrollTop = 0 } = {}) {
  const scroller = createRef<HTMLDivElement>();
  const card = (replies: readonly string[]) => (
    <div data-height={COLUMN_HEIGHT} ref={scroller}>
      <KeptReading replies={replies} scroller={scroller}>
        <div data-inbox-pane-content="">
          <h1 data-height={ABOVE}>Ship the mirror?</h1>
          <section data-ask-thread="">
            {replies.map((reply) => (
              <p data-height={REPLY} key={reply}>
                {reply}
              </p>
            ))}
          </section>
          <div aria-busy={busy ? "true" : undefined}>
            <p data-height={1_000}>The plan of the ledger</p>
          </div>
        </div>
      </KeptReading>
    </div>
  );
  const heightOf = (element: Element): number => {
    const own = element.getAttribute("data-height");
    if (own !== null) return Number(own);
    return [...element.children].reduce((sum, child) => sum + heightOf(child), 0);
  };
  const topOf = (element: Element): number => {
    const column = scroller.current;
    if (column === null || element === column || !column.contains(element)) return 0;
    const parent = element.parentElement;
    let top = parent === column ? -column.scrollTop : parent === null ? 0 : topOf(parent);
    for (let at = element.previousElementSibling; at !== null; at = at.previousElementSibling) {
      top += heightOf(at);
    }
    return top;
  };
  const boxOf = (element: Element) => new DOMRect(0, topOf(element), 100, heightOf(element));
  const rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return boxOf(this);
  });
  const hits = spyOn(document, "elementFromPoint").mockImplementation(
    (_x, y) =>
      [...(scroller.current?.querySelectorAll("[data-height]") ?? [])].find((element) => {
        const { bottom, top } = boxOf(element);
        return top <= y && y < bottom;
      }) ?? null
  );
  restore = [() => rects.mockRestore(), () => hits.mockRestore()];
  const view = render(card([]));
  const column = scroller.current;
  if (column === null) throw new Error("the card draws no column");
  column.scrollTop = scrollTop;
  return { arrive: (...replies: string[]) => view.rerender(card(replies)), column };
}

test("replies that arrive above the words in the middle move the column by their height, also from the very top", () => {
  const { arrive, column } = draw();
  arrive("First", "Second");
  expect(column.scrollTop).toBe(2 * REPLY);
  arrive("First", "Second", "Third");
  expect(column.scrollTop).toBe(3 * REPLY);
});

test("replies that arrive below the words in the middle move nothing", () => {
  const { arrive, column } = draw();
  arrive("First");
  column.scrollTop = 0;
  arrive("First", "Second");
  expect(column.scrollTop).toBe(0);
});

test("a wheel that turns while replies arrive keeps the column to the reader", async () => {
  const { arrive, column } = draw({ scrollTop: 40 });
  column.dispatchEvent(new Event("wheel", { bubbles: true }));
  arrive("First");
  expect(column.scrollTop).toBe(40);
  await act(async () => {
    for (let frame = 0; frame < 5; frame += 1) {
      await new Promise((drawn) => requestAnimationFrame(drawn));
    }
  });
  column.scrollTop = ABOVE + REPLY;
  arrive("First", "Second");
  expect(column.scrollTop).toBe(ABOVE + 2 * REPLY);
});

test("a document that still loads holds no place, so the card opens at its top", () => {
  const { arrive, column } = draw({ busy: true });
  arrive("First");
  expect(column.scrollTop).toBe(0);
});
