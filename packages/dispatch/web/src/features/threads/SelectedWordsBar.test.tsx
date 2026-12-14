import { expect, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";

import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { setPeriodForTests } from "../../lib/periods";
import { QuotableText, SelectedWordsBar } from "./SelectedWordsBar";

test.each([true, false])(
  "a touch selection shows its bar only after the injected settle when its text takes a reply (%s)",
  async (takesReply) => {
    const settleMs = 43;
    setPeriodForTests("selectedWordsTouchSettle", settleMs);
    await onFakeClock(async () => {
      const view = render(
        <>
          <QuotableText onQuote={takesReply ? () => {} : undefined}>
            <p>One lease per shard.</p>
          </QuotableText>
          <SelectedWordsBar />
        </>
      );
      const words = view.getByText("One lease per shard.");
      const selection = window.getSelection();
      const range = document.createRange();
      range.selectNodeContents(words);
      try {
        act(() => {
          selection?.removeAllRanges();
          selection?.addRange(range);
          words.dispatchEvent(
            new PointerEvent("pointerdown", { bubbles: true, pointerType: "touch" })
          );
          words.dispatchEvent(
            new PointerEvent("pointerup", { bubbles: true, pointerType: "touch" })
          );
        });
        await jump(settleMs - 2);
        expect(screen.queryByRole("toolbar", { name: "Selected words" })).toBeNull();
        await jump(0);
        const bar = screen.queryByRole("toolbar", { name: "Selected words" });
        if (takesReply) {
          expect(bar).not.toBeNull();
          expect(
            within(bar as HTMLElement).getByRole("button", { name: /Quote reply/ })
          ).toBeTruthy();
        } else {
          expect(bar).toBeNull();
        }
      } finally {
        view.unmount();
        selection?.removeAllRanges();
      }
    });
  }
);
