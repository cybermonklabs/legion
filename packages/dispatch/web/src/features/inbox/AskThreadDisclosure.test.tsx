import { beforeAll, expect, test } from "bun:test";
import { act, cleanup, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import type { AskRead } from "../../api/types";
import { framesByHand } from "../issue-page/outline-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { AskCard } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";

installAskCardApiMocks();
beforeAll(warmMarkdownRenderer);

const QUESTION = "Does the ledger recover without moving the reader?";
const QUOTE = `> ${QUESTION}\n\n`;

/** The Conversation's selection keys, above the real collapsed ask card. */
function QuotePage({ children }: { children: ReactNode }): ReactNode {
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  return children;
}

/** One finger's native touch events; user-event's pointer API sends no TouchEvent. */
function retryTouch(
  retry: Element,
  type: "touchstart" | "touchend" | "touchmove",
  identifiers = [1]
): TouchEvent {
  const contacts: Touch[] = identifiers.map((identifier) => ({
    clientX: 0,
    clientY: 0,
    force: 1,
    identifier,
    pageX: 0,
    pageY: 0,
    radiusX: 1,
    radiusY: 1,
    rotationAngle: 0,
    screenX: 0,
    screenY: 0,
    target: retry,
  }));
  const active = type === "touchend" ? [] : contacts;
  return new TouchEvent(type, {
    bubbles: true,
    changedTouches: contacts,
    targetTouches: active,
    touches: active,
  });
}

/** A cached ask whose background read fails, with its own Retry's answer held after Quote reply. */
async function deferredQuote() {
  const user = userEvent.setup();
  const ask = answeredAsk({ question: QUESTION });
  const cached = thread(ask);
  const recovery = Promise.withResolvers<AskRead>();
  let reads = 0;
  const load = async () => {
    reads += 1;
    if (reads === 1) throw new Error("Thread unavailable");
    return recovery.promise;
  };
  const drawn = (control: "shown" | "removed" | "disabled" | "hidden" = "shown") => (
    <KeymapProvider>
      <QuotePage>
        <section data-turn={`ask:${ask.id}`}>
          <AskCard ask={ask} getAskThread={load} initialThread={cached} thread="collapsed" />
          {control === "removed" ? null : (
            <button disabled={control === "disabled"} hidden={control === "hidden"} type="button">
              Turn action
            </button>
          )}
        </section>
        <textarea aria-label="Comment" />
      </QuotePage>
    </KeymapProvider>
  );
  const card = renderCard(drawn());
  try {
    await card.view.findByRole("button", { name: "Write a reply" });
    await act(async () => {
      await card.queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
    });
    const retry = await card.view.findByRole("button", { name: "Replies unavailable — retry" });
    expect(card.queryClient.getQueryState(["ask-thread", ask.id])?.data).toBe(cached);
    expect(card.queryClient.getQueryState(["ask-thread", ask.id])?.status).toBe("error");
    const record = card.view.getByText(QUESTION, { exact: true });
    act(() => {
      const range = document.createRange();
      range.selectNodeContents(record);
      window.getSelection()?.removeAllRanges();
      window.getSelection()?.addRange(range);
    });
    await user.keyboard("q");
    expect(card.view.queryByRole("textbox", { name: "Reply" })).toBeNull();
    act(() => retry.focus());
    expect(document.activeElement, "SETUP: the deferred quote stays beside Retry").toBe(retry);
    const beginTouch = () => {
      retry.dispatchEvent(
        new PointerEvent("pointerdown", { bubbles: true, button: 0, pointerType: "touch" })
      );
      retry.dispatchEvent(retryTouch(retry, "touchstart"));
    };
    const finishTouch = () => {
      retry.dispatchEvent(retryTouch(retry, "touchend"));
      retry.dispatchEvent(
        new PointerEvent("pointerup", { bubbles: true, button: 0, pointerType: "touch" })
      );
      retry.click();
    };
    const readStarted = async () => {
      await waitFor(() => expect(reads).toBe(2));
      expect(card.view.queryByRole("textbox", { name: "Reply" })).toBeNull();
    };
    return {
      view: card.view,
      retry,
      beginTouch: () => act(beginTouch),
      finishTouch: async () => {
        act(finishTouch);
        await readStarted();
      },
      start: async (by: "pointer" | "Enter" | "Space" | "touch" = "pointer") => {
        if (by === "pointer") await user.click(retry);
        else if (by === "touch") {
          act(() => {
            beginTouch();
            finishTouch();
          });
        } else await user.keyboard(by === "Enter" ? "{Enter}" : " ");
        await readStarted();
      },
      recover: async () => {
        await act(async () => recovery.resolve(cached));
        const field = (await card.view.findByRole("textbox", {
          name: "Reply",
        })) as HTMLTextAreaElement;
        await waitFor(() =>
          expect(field.value, "the deferred quote enters the actual draft").toBe(QUOTE)
        );
        return field;
      },
      changeControl: (control: "removed" | "disabled" | "hidden") => card.rerender(drawn(control)),
    };
  } catch (error) {
    act(cleanup);
    throw error;
  }
}

for (const by of ["pointer", "Enter", "Space", "touch"] as const) {
  test(`a reader who stays on Retry keeps the deferred quote landing after ${by}`, async () => {
    const pending = await deferredQuote();
    try {
      await pending.start(by);
      const field = await pending.recover();
      expect(document.activeElement, "a live Retry keeps the deferred quote focus").toBe(field);
      expect(
        [field.selectionStart, field.selectionEnd],
        "Retry leaves the caret after the quote"
      ).toEqual([QUOTE.length, QUOTE.length]);
    } finally {
      act(cleanup);
    }
  });
}

for (const type of ["keydown", "pointerdown", "wheel", "touchstart"] as const) {
  test(`an outside ${type} before Retry never revives the deferred quote landing`, async () => {
    const pending = await deferredQuote();
    try {
      // No focus move: this row isolates the reader-act gate from the focus-leaving gate. The
      // page's keymap reads a keydown's `key`, so the act is a real KeyboardEvent.
      act(() => {
        window.dispatchEvent(
          type === "keydown" ? new KeyboardEvent(type, { key: "x" }) : new Event(type)
        );
      });
      await pending.start();
      const field = await pending.recover();
      expect(field.value).toBe(QUOTE);
      expect(
        document.activeElement,
        "Retry must not revive a quote after an outside reader act"
      ).toBe(document.body);
    } finally {
      act(cleanup);
    }
  });
}

for (const type of ["keydown", "wheel", "touchstart"] as const) {
  test(`a ${type} while Retry is out ends the deferred quote landing even inside its turn`, async () => {
    const pending = await deferredQuote();
    try {
      await pending.start();
      act(() => {
        const event =
          type === "keydown"
            ? new KeyboardEvent(type, { bubbles: true, key: "x" })
            : new Event(type, { bubbles: true });
        pending.retry.dispatchEvent(event);
      });
      await pending.recover();
      expect(document.activeElement, "typing or scrolling must end deferred quote focus").toBe(
        document.body
      );
    } finally {
      act(cleanup);
    }
  });
}

test("scripted focus outside the ask turn ends the deferred quote landing", async () => {
  const pending = await deferredQuote();
  try {
    await pending.start();
    const outside = pending.view.getByRole("textbox", { name: "Comment" });
    act(() => outside.focus());
    expect(document.activeElement).toBe(outside);
    await pending.recover();
    expect(
      document.activeElement,
      "a deferred quote must leave scripted outside focus where it is"
    ).toBe(outside);
  } finally {
    act(cleanup);
  }
});

test("scripted focus outside the turn and back to Retry does not renew the quote landing", async () => {
  const pending = await deferredQuote();
  try {
    const outside = pending.view.getByRole("textbox", { name: "Comment" });
    act(() => {
      outside.focus();
      pending.retry.focus();
    });
    await pending.start();
    await pending.recover();
    expect(
      document.activeElement,
      "returning to Retry must not revive a quote after outside focus"
    ).toBe(document.body);
  } finally {
    act(cleanup);
  }
});

for (const loss of ["removed", "disabled", "hidden"] as const) {
  for (const timing of ["during", "before", "before touch"] as const) {
    const beforeRetry = timing !== "during";
    const suffix = timing === "before touch" ? " by touch" : "";
    const title = beforeRetry
      ? `Retry cannot renew the quote after an uncaused ${loss} control in its turn${suffix}`
      : `an uncaused ${loss} control inside the turn ends the deferred quote landing`;
    test(title, async () => {
      const pending = await deferredQuote();
      try {
        if (!beforeRetry) await pending.start();
        const control = pending.view.getByRole("button", { name: "Turn action" });
        act(() => control.focus());
        expect(document.activeElement).toBe(control);
        act(() => {
          pending.changeControl(loss);
          // happy-dom does not implement every native focus fixup for disabled/hidden controls.
          control.blur();
        });
        expect(document.activeElement, "SETUP: the uncaused loss leaves body focus").toBe(
          document.body
        );
        if (beforeRetry) {
          act(() => pending.retry.focus());
          await pending.start(timing === "before touch" ? "touch" : "pointer");
        }
        await pending.recover();
        expect(
          document.activeElement,
          beforeRetry
            ? "Retry must not revive the quote after an earlier uncaused loss"
            : "a deferred quote must preserve body focus after an uncaused loss"
        ).toBe(document.body);
      } finally {
        act(cleanup);
      }
    });
  }
}

test("an outside act before a Retry tap never revives the deferred quote landing", async () => {
  const pending = await deferredQuote();
  try {
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "x" }));
    });
    await pending.start("touch");
    await pending.recover();
    expect(
      document.activeElement,
      "a Retry tap must not revive a quote after an outside reader act"
    ).toBe(document.body);
  } finally {
    act(cleanup);
  }
});

for (const cancel of ["touchcancel", "pointercancel", "scroll", "contextmenu", "second touch"]) {
  test(`a Retry ${cancel} ends the pending quote before a later activation`, async () => {
    const pending = await deferredQuote();
    try {
      pending.beginTouch();
      act(() => {
        pending.retry.dispatchEvent(
          cancel === "second touch"
            ? retryTouch(pending.retry, "touchstart", [1, 2])
            : new Event(cancel, { bubbles: true })
        );
      });
      await pending.finishTouch();
      await pending.recover();
      expect(document.activeElement, "a canceled Retry gesture must not revive quote focus").toBe(
        document.body
      );
    } finally {
      act(cleanup);
    }
  });
}

for (const end of ["held", "released without click", "moved without activation"]) {
  test(`a Retry touch ${end} when recovery arrives takes no quote focus`, async () => {
    const pending = await deferredQuote();
    try {
      await pending.start();
      pending.beginTouch();
      if (end !== "held") {
        act(() => {
          if (end === "moved without activation") {
            pending.retry.dispatchEvent(retryTouch(pending.retry, "touchmove"));
          }
          pending.retry.dispatchEvent(retryTouch(pending.retry, "touchend"));
        });
      }
      await pending.recover();
      expect(document.activeElement, "an unactivated Retry touch must not take quote focus").toBe(
        document.body
      );
    } finally {
      act(cleanup);
    }
  });
}

test("a quiet recovered quote holds only its turn list through intake", async () => {
  const pending = await deferredQuote();
  const frames = framesByHand();
  try {
    await pending.start();
    const outside = pending.view.getByRole("textbox", { name: "Comment" });
    act(() => outside.focus());
    const region = pending.retry.closest("[data-turn]")?.parentElement;
    if (region == null) throw new Error("the ask has no turn-list container");
    const before = region.style.getPropertyValue("overflow-anchor");
    await pending.recover();
    expect(
      region.style.getPropertyValue("overflow-anchor"),
      "quiet quote recovery must block the list's native anchoring"
    ).toBe("none");
    expect(document.activeElement, "quiet recovery keeps the reader's outside focus").toBe(outside);
    await frames.run();
    expect(region.style.getPropertyValue("overflow-anchor")).toBe("none");
    await frames.run();
    expect(region.style.getPropertyValue("overflow-anchor")).toBe(before);
  } finally {
    act(cleanup);
    frames.restore();
  }
});

test("a quiet recovered quote keeps focus outside its card inside the same turn", async () => {
  const pending = await deferredQuote();
  const frames = framesByHand();
  try {
    await pending.start();
    const sibling = pending.view.getByRole("button", { name: "Turn action" });
    const card = pending.retry.closest("[data-ask-card]");
    const turn = pending.retry.closest("[data-turn]");
    const region = turn?.parentElement;
    if (card == null || turn == null || region == null) {
      throw new Error("the recovering card has no enclosing turn list");
    }
    expect(turn, "SETUP: the sibling control stays inside the same turn").toContainElement(sibling);
    expect(
      card,
      "SETUP: the sibling control stays outside the recovering card"
    ).not.toContainElement(sibling);
    act(() => sibling.focus());
    expect(document.activeElement, "SETUP: code moves focus without a reader act").toBe(sibling);
    const before = region.style.getPropertyValue("overflow-anchor");
    await pending.recover();
    expect(document.activeElement, "quiet intake must not take focus from the sibling").toBe(
      sibling
    );
    expect(
      region.style.getPropertyValue("overflow-anchor"),
      "quiet intake still holds the enclosing turn list"
    ).toBe("none");
    await frames.run();
    expect(region.style.getPropertyValue("overflow-anchor")).toBe("none");
    await frames.run();
    expect(region.style.getPropertyValue("overflow-anchor")).toBe(before);
    expect(document.activeElement, "releasing the list's anchoring keeps sibling focus").toBe(
      sibling
    );
  } finally {
    act(cleanup);
    frames.restore();
  }
});
