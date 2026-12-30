import { afterEach, expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import { type QuoteTarget, useQuoteTarget } from "./quote-reply";
import { SelectedWordsBar, stepAsideFromSelection } from "./SelectedWordsBar";

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  cleanup();
});

function Quotable({ children }: { children: ReactNode }): ReactNode {
  const ref = useRef<HTMLDivElement>(null);
  const target: QuoteTarget = { quote: () => {} };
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

test("the bar that stepped aside from words stays aside when the same words are selected again after they moved", async () => {
  render(
    <>
      <Quotable>
        <p>Ship it.</p>
      </Quotable>
      <SelectedWordsBar />
    </>
  );
  await barLayer();
  const selected = window.getSelection()?.getRangeAt(0);
  act(() => stepAsideFromSelection());
  expect(screen.queryByRole("toolbar", { name: "Selected words" })).toBeNull();
  selected?.collapse(true);
  select();
  await act(() => new Promise((read) => setTimeout(read, 20)));
  expect(screen.queryByRole("toolbar", { name: "Selected words" })).toBeNull();
});
