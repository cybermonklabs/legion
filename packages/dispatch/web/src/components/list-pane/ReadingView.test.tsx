import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import { useAnswerFocusAcrossInboxSplit } from "./ReadingView";

function Card({ label }: { label: string }): ReactNode {
  return (
    <div data-ask-card="ask-1">
      <form data-ask-answer-form="ask-1">
        <textarea aria-label={label} data-ask-answer="" defaultValue="keep these words" />
      </form>
    </div>
  );
}

function Split({ columns }: { columns: boolean }): ReactNode {
  const view = useRef<HTMLDivElement>(null);
  const before = useAnswerFocusAcrossInboxSplit(columns, "ask-1", view);
  return (
    <>
      {before}
      {columns ? (
        <>
          <aside>
            <Card label="Answer beside the view" />
          </aside>
          <div ref={view}>
            <Card label="Answer in the column" />
          </div>
        </>
      ) : (
        <section>
          <div ref={view}>
            <Card label="Answer in the reading view" />
          </div>
        </section>
      )}
    </>
  );
}

function selection(box: HTMLTextAreaElement) {
  return [box.selectionStart, box.selectionEnd, box.selectionDirection];
}

test("an answer focused in the view as the split flips lands in the same answer of the new view with its selection", () => {
  const { rerender, unmount } = render(<Split columns />);
  try {
    const column = screen.getByRole<HTMLTextAreaElement>("textbox", {
      name: "Answer in the column",
    });
    act(() => {
      column.focus();
      column.setSelectionRange(2, 7, "backward");
    });
    rerender(<Split columns={false} />);
    const reading = screen.getByRole<HTMLTextAreaElement>("textbox", {
      name: "Answer in the reading view",
    });
    const narrowed = { focused: document.activeElement === reading, selection: selection(reading) };
    act(() => reading.setSelectionRange(4, 9, "forward"));
    rerender(<Split columns />);
    const again = screen.getByRole<HTMLTextAreaElement>("textbox", {
      name: "Answer in the column",
    });
    expect({
      narrowed,
      widened: { focused: document.activeElement === again, selection: selection(again) },
    }).toEqual({
      narrowed: { focused: true, selection: [2, 7, "backward"] },
      widened: { focused: true, selection: [4, 9, "forward"] },
    });
  } finally {
    unmount();
  }
});

test("an answer focused outside the view as the split flips hands no focus into the new view", () => {
  const { rerender, unmount } = render(<Split columns />);
  try {
    act(() => screen.getByRole("textbox", { name: "Answer beside the view" }).focus());
    rerender(<Split columns={false} />);
    expect(document.activeElement?.getAttribute("aria-label") ?? null).toBeNull();
  } finally {
    unmount();
  }
});
