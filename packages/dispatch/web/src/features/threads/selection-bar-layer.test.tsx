import { afterEach, describe, expect, spyOn, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { turn } from "@legion/test-fixtures/fake-clock";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { userOnFakeClock } from "../../__tests__/user";
import { copyText } from "../../lib/clipboard";
import { type QuoteTarget, useQuoteTarget } from "./quote-reply";
import { SelectedWordsBar, stepAsideFromSelection } from "./SelectedWordsBar";

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  cleanup();
});

function Quotable({
  children,
  onQuote = () => {},
}: {
  children: ReactNode;
  onQuote?: (() => void) | null;
}): ReactNode {
  const ref = useRef<HTMLDivElement>(null);
  const target: QuoteTarget | null = onQuote === null ? null : { quote: onQuote };
  useQuoteTarget(ref, target);
  return (
    <div data-testid="words" ref={ref}>
      {children}
    </div>
  );
}

function select(): void {
  const element = screen.getByTestId("words");
  const range = document.createRange();
  range.selectNodeContents(element);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  act(() => {
    document.dispatchEvent(new Event("selectionchange"));
  });
}

async function barLayer(): Promise<string> {
  select();
  const bar = await waitFor(() => screen.getByRole("toolbar", { name: "Selected words" }));
  return bar.className;
}

test("the bar over words in a package dialog stands above it, and keeps the page's layer elsewhere", async () => {
  const page = render(
    <>
      <Quotable>
        <p>Ship it.</p>
      </Quotable>
      <SelectedWordsBar />
    </>
  );
  expect(await barLayer()).toContain("z-[190]");
  page.unmount();
  window.getSelection()?.removeAllRanges();
  render(
    <>
      <Dialog open>
        <DialogPopup aria-label="Inbox">
          <Quotable>
            <p>Ship it.</p>
          </Quotable>
        </DialogPopup>
      </Dialog>
      <SelectedWordsBar />
    </>
  );
  expect(await barLayer()).toContain("z-(--layer-popup-in-modal)");
});

const shownBar = () => screen.queryByRole("toolbar", { name: "Selected words" });

async function barSettles(): Promise<void> {
  await tick(0);
  await act(turn);
}

test("words selected while their text takes no quote get the bar once the text takes one", () =>
  onFakeClock(async () => {
    const page = (onQuote: (() => void) | null) => (
      <>
        <Quotable onQuote={onQuote}>
          <p>Ship it.</p>
        </Quotable>
        <SelectedWordsBar />
      </>
    );
    const { rerender } = render(page(null));
    select();
    await barSettles();
    expect(shownBar()).toBeNull();
    rerender(page(() => {}));
    await barSettles();
    expect(shownBar()).not.toBeNull();
  }));

describe("a bar that stepped aside from words", () => {
  const WORDS = "Ship it.";

  async function dragOverWords(user: UserEvent): Promise<void> {
    const target = screen.getByText(WORDS);
    await user.pointer([
      { keys: "[MouseLeft>]", offset: 0, target },
      { offset: WORDS.length, target },
    ]);
    await barSettles();
    expect(window.getSelection()?.toString()).toBe(WORDS);
    expect(shownBar()).toBeNull();
    await user.pointer({ keys: "[/MouseLeft]", offset: WORDS.length, target });
    await barSettles();
  }

  async function stepsAside(then: (user: UserEvent) => Promise<void>): Promise<void> {
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      render(
        <>
          <Quotable>
            <p>{WORDS}</p>
          </Quotable>
          <button onMouseDown={(event) => event.preventDefault()} type="button">
            Leaves the words selected
          </button>
          <SelectedWordsBar />
        </>
      );
      await dragOverWords(user);
      expect(shownBar()).not.toBeNull();
      act(() => stepAsideFromSelection());
      expect(shownBar()).toBeNull();
      await then(user);
    });
  }

  test("stays aside when the page takes the selection away and sets it again", () =>
    stepsAside(async () => {
      const range = window.getSelection()?.getRangeAt(0).cloneRange();
      if (range === undefined) throw new Error("no words are selected");
      window.getSelection()?.removeAllRanges();
      window.getSelection()?.addRange(range);
      await barSettles();
      expect(shownBar()).toBeNull();
    }));

  test("stays aside when a refused copy gives back words that were selected backwards", () =>
    stepsAside(async () => {
      const selection = window.getSelection();
      const words = screen.getByText(WORDS).firstChild;
      if (selection === null || words === null) throw new Error("the page draws no words");
      selection.setBaseAndExtent(words, WORDS.length, words, 0);
      act(() => stepAsideFromSelection());
      const refused = spyOn(navigator.clipboard, "writeText").mockRejectedValue(
        new DOMException("Write permission denied.", "NotAllowedError")
      );
      try {
        await copyText("Ship");
      } finally {
        refused.mockRestore();
      }
      expect([selection.anchorOffset, selection.focusOffset]).toEqual([0, WORDS.length]);
      await barSettles();
      expect(shownBar()).toBeNull();
    }));

  test("stays aside when a press elsewhere leaves the words selected", () =>
    stepsAside(async (user) => {
      await user.click(screen.getByRole("button", { name: "Leaves the words selected" }));
      await barSettles();
      expect(window.getSelection()?.toString()).toBe(WORDS);
      expect(shownBar()).toBeNull();
    }));

  test("comes back when the reader drags over the same words again", () =>
    stepsAside(async (user) => {
      await dragOverWords(user);
      expect(shownBar()).not.toBeNull();
    }));
});

test("a held Enter on Quote reply quotes the words once", async () => {
  let quotes = 0;
  render(
    <>
      <Quotable
        onQuote={() => {
          quotes += 1;
        }}
      >
        <p>Ship it.</p>
      </Quotable>
      <SelectedWordsBar />
    </>
  );
  await barLayer();
  const quote = screen.getByRole("button", { name: /^Quote reply/ });
  act(() => quote.focus());
  await userEvent.keyboard("{Enter>4/}");
  expect(quotes).toBe(1);
});
