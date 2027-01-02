import { beforeAll, expect, test } from "bun:test";
import type { AskRead } from "@legion/contracts";
import { onlineManager } from "@tanstack/react-query";
import { act, cleanup, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectKept, noAnswer } from "../../__tests__/kept-page";
import { savePriority } from "../../__tests__/save-priority";
import { answerIssueComments } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymapScope } from "../../hooks/keymap";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NoTooltips } from "../issue-page/NoTooltips";
import { framesByHand } from "../issue-page/outline-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { askQuery } from "../refs/reference-target";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { AskCard } from "./AskCard";
import {
  answeredAsk,
  installAskCardApiMocks,
  openAsk,
  renderCard,
  thread,
} from "./ask-card-fixture";
import { postedComment } from "./inbox-fixture";

installAskCardApiMocks();
beforeAll(warmMarkdownRenderer);

const QUESTION = "Does the ledger recover without moving the reader?";
const QUOTE = `> ${QUESTION}\n\n`;

function QuotePage({ children }: { children: ReactNode }): ReactNode {
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  return children;
}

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

async function deferredQuote() {
  const user = userEvent.setup();
  const ask = answeredAsk({ question: QUESTION });
  const cached = thread(ask);
  const recovery = Promise.withResolvers<AskRead>();
  let reads = 0;
  const load = async () => {
    reads += 1;
    if (reads === 1) throw new ApiError(404, { error: "Thread unavailable" });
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

test("Write a reply says whether its box is open, and Enter held down opens it once", async () => {
  const user = userEvent.setup();
  const ask = answeredAsk({ question: QUESTION });
  const cached = thread(ask);
  const card = renderCard(
    <AskCard
      ask={ask}
      getAskThread={async () => cached}
      initialThread={cached}
      thread="collapsed"
    />
  );
  try {
    const toggle = await card.view.findByRole("button", { name: "Write a reply" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    act(() => toggle.focus());
    await user.keyboard("{Enter>4/}");
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(document.getElementById(toggle.getAttribute("aria-controls") ?? "")).not.toBeNull();
    expect(toggle).toHaveFocus();
  } finally {
    act(cleanup);
  }
});

test("where the page shows no tooltips, a failed read of the replies says what failed, and Retry is described by it", async () => {
  const ask = answeredAsk({ question: QUESTION });
  const card = (tooltips: boolean) => {
    const drawn = (
      <AskCard
        ask={ask}
        getAskThread={async () => {
          throw new Error("Thread unavailable");
        }}
        thread="collapsed"
      />
    );
    return renderCard(tooltips ? drawn : <NoTooltips>{drawn}</NoTooltips>).view;
  };
  const name = "Replies unavailable — retry";
  try {
    const page = card(false);
    const retry = await page.findByRole("button", { name });
    expect(page.getByText("Thread unavailable")).toBeVisible();
    expect(retry).toHaveAccessibleDescription("Thread unavailable");
    expect(retry).not.toHaveAttribute("title");
    act(cleanup);
    const elsewhere = card(true);
    expect(await elsewhere.findByRole("button", { name })).toHaveAttribute(
      "title",
      "Thread unavailable"
    );
    expect(elsewhere.queryByText("Thread unavailable")).toBeNull();
  } finally {
    act(cleanup);
  }
});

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

test("Reply keeps the focus, and the replies, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const ask = answeredAsk();
  answerIssueComments().mockResolvedValue(postedComment("CORE-1", ask.id, "Raise it."));
  const stopFixup = emulateChromiumFocusFixup();
  const { view } = renderCard(
    <AskCard
      ask={ask}
      getAskThread={() => Promise.reject(noAnswer())}
      initialThread={thread(ask)}
      thread="collapsed"
    />
  );
  try {
    await user.click(await view.findByRole("button", { name: "Write a reply" }));
    const box = await view.findByRole("textbox", { name: "Reply" });
    act(() => box.focus());
    await user.paste("Raise it.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await view.findByText("Could not refresh the replies. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("the replies", box, "Reply");
  } finally {
    act(cleanup);
    stopFixup();
  }
});

test("replies that Dispatch refuses after a save hand the focus of a control among them to their retry", async () => {
  const ask = answeredAsk();
  const stopFixup = emulateChromiumFocusFixup();
  let read = (): Promise<AskRead> => Promise.resolve(thread(ask));
  const { queryClient, view } = renderCard(
    <AskCard
      ask={ask}
      getAskThread={() => read()}
      initialThread={thread(ask)}
      thread="collapsed"
    />,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  try {
    const write = await view.findByRole("button", { name: "Write a reply" });
    act(() => write.focus());
    await savePriority(queryClient);
    read = () => Promise.reject(new ApiError(403, { error: "Not yours" }));
    await act(() => queryClient.refetchQueries({ queryKey: ["ask-thread", ask.id] }));
    const retry = await view.findByRole("button", { name: "Replies unavailable — retry" });
    await waitFor(() => expect(retry).toHaveFocus());
  } finally {
    act(cleanup);
    queryClient.clear();
    stopFixup();
  }
});

async function refusedReplies() {
  const ask = answeredAsk({ question: QUESTION });
  const answers = [Promise.withResolvers<AskRead>(), Promise.withResolvers<AskRead>()];
  let reads = 0;
  const load = () => {
    reads += 1;
    return answers[reads - 1]?.promise ?? Promise.reject(noAnswer());
  };
  const stopFixup = emulateChromiumFocusFixup();
  const card = renderCard(
    <KeymapProvider>
      <QuotePage>
        <main>
          <button type="button">Before the question</button>
          <section data-turn={`ask:${ask.id}`}>
            <AskCard ask={ask} getAskThread={load} thread="collapsed" />
          </section>
        </main>
      </QuotePage>
    </KeymapProvider>,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  await act(async () => answers[0]?.reject(new ApiError(403, { error: "Not yours" })));
  const retry = await card.view.findByRole("button", { name: "Replies unavailable — retry" });
  return {
    answer: () => act(async () => answers[1]?.resolve(thread(ask))),
    fail: () => act(async () => answers[1]?.reject(noAnswer())),
    readAgain: () =>
      act(async () => {
        void card.queryClient.refetchQueries({ queryKey: ["ask-thread", ask.id] });
      }),
    reads: () => reads,
    restore: () => {
      act(() => onlineManager.setOnline(true));
      act(cleanup);
      card.queryClient.clear();
      stopFixup();
    },
    retry,
    view: card.view,
  };
}

test.each([
  ["with its read out", true],
  ["with no network", false],
])(
  "Replies unavailable — retry, pressed %s, is held with busy words, sends one read, and gives the focus to Write a reply once it is answered",
  async (_how, online) => {
    const user = userEvent.setup();
    const replies = await refusedReplies();
    const { retry } = replies;
    try {
      act(() => onlineManager.setOnline(online));
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(retry).toHaveAccessibleName("Replies unavailable — retrying…");
      expect(retry).toHaveAttribute("aria-disabled", "true");
      await user.keyboard("{Enter}");
      await user.click(retry);
      expect(retry).toHaveFocus();
      expect(replies.reads()).toBe(online ? 2 : 1);

      act(() => onlineManager.setOnline(true));
      await replies.answer();
      expect(retry).not.toBeInTheDocument();
      await afterFrameAndTasks();
      expect(replies.reads()).toBe(2);
      expect(replies.view.getByRole("button", { name: "Write a reply" })).toHaveFocus();
    } finally {
      replies.restore();
    }
  }
);

test("Replies unavailable — retrying…, pressed while the page reads the replies again by itself, sends no read and gives the focus to Write a reply once it is answered", async () => {
  const user = userEvent.setup();
  const replies = await refusedReplies();
  try {
    await replies.readAgain();
    expect(replies.retry).toHaveAccessibleName("Replies unavailable — retrying…");
    act(() => replies.retry.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(replies.reads()).toBe(2);
    await replies.answer();
    expect(replies.retry).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(replies.reads()).toBe(2);
    expect(replies.view.getByRole("button", { name: "Write a reply" })).toHaveFocus();
  } finally {
    replies.restore();
  }
});

test("Replies unavailable — retry keeps the focus and takes a press again when its read gets no answer", async () => {
  const user = userEvent.setup();
  const replies = await refusedReplies();
  try {
    act(() => replies.retry.focus());
    await user.keyboard("{Enter}");
    await replies.fail();
    await afterFrameAndTasks();
    expect(replies.retry).toHaveFocus();
    expect(replies.retry).toHaveAccessibleName("Replies unavailable — retry");
    expect(replies.retry).not.toHaveAttribute("aria-disabled");
  } finally {
    replies.restore();
  }
});

test.each(["one tap", "a second tap while its read is out"])(
  "a quote taken while the replies are refused gets the focus in the reply box once %s on Retry brings them back",
  async (taps) => {
    const user = userEvent.setup();
    const replies = await refusedReplies();
    const { retry, view } = replies;
    const tap = () =>
      act(() => {
        const at = { bubbles: true, button: 0, pointerType: "touch" };
        retry.dispatchEvent(new PointerEvent("pointerdown", at));
        retry.dispatchEvent(retryTouch(retry, "touchstart"));
        retry.dispatchEvent(retryTouch(retry, "touchend"));
        retry.dispatchEvent(new PointerEvent("pointerup", at));
        retry.click();
      });
    try {
      const record = view.getByText(QUESTION, { exact: true });
      act(() => {
        const range = document.createRange();
        range.selectNodeContents(record);
        window.getSelection()?.removeAllRanges();
        window.getSelection()?.addRange(range);
      });
      await user.keyboard("q");
      act(() => retry.focus());
      tap();
      await waitFor(() => expect(replies.reads()).toBe(2));
      if (taps !== "one tap") tap();
      await replies.answer();
      const field = await view.findByRole("textbox", { name: "Reply" });
      await waitFor(() => expect(field).toHaveValue(QUOTE));
      await afterFrameAndTasks();
      expect(field).toHaveFocus();
    } finally {
      replies.restore();
    }
  }
);

test("a question whose own read was refused draws the replies that came with its row only once its thread's read answers", async () => {
  const ask = answeredAsk({ question: QUESTION });
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  await client
    .fetchQuery({
      queryFn: () => Promise.reject(new ApiError(403, { error: "Not yours" })),
      queryKey: askQuery(ask.id).queryKey,
    })
    .catch(() => undefined);
  const answer = Promise.withResolvers<AskRead>();
  const reply = postedComment("CORE-1", ask.id, "Kept from the reader.");
  const { view } = renderCard(
    <AskCard
      ask={ask}
      getAskThread={() => answer.promise}
      initialThread={{ ...thread(ask), replies: [reply] }}
      thread="collapsed"
    />,
    client
  );
  try {
    expect(view.queryByText("Kept from the reader.")).toBeNull();
    await act(async () => answer.reject(new ApiError(403, { error: "Not yours" })));
    await view.findByRole("button", { name: "Replies unavailable — retry" });
    expect(view.queryByText("Kept from the reader.")).toBeNull();
  } finally {
    act(cleanup);
    client.clear();
  }
});

const EMPTY_REPLY_READ_WAIT = { onTimeout: (error: Error) => error };

test.each([
  ["no answer", false],
  ["access refusal", true],
] as const)(
  "empty reply access: an open question keeps Retry after Ask back and a replies refresh with %s",
  async (_ending, refused) => {
    const user = userEvent.setup();
    const ask = openAsk();
    const posted = postedComment("CORE-1", ask.id, "Which migration needs the extra week?");
    const saved = Promise.withResolvers<typeof posted>();
    answerIssueComments().mockReturnValue(saved.promise);
    const recovery = Promise.withResolvers<AskRead>();
    let read = () =>
      Promise.reject<AskRead>(refused ? new ApiError(403, { error: "Not yours" }) : noAnswer());
    let reads = 0;
    const card = renderCard(
      <AskCard
        ask={ask}
        getAskThread={() => {
          reads += 1;
          return read();
        }}
        initialThread={thread(ask)}
        thread="collapsed"
      />,
      new DispatchQueryClient({
        defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
      })
    );
    try {
      await waitFor(
        () => expect(card.view.queryByLabelText("Ask a question back") !== null).toBe(true),
        EMPTY_REPLY_READ_WAIT
      );
      const box = card.view.queryByLabelText("Ask a question back");
      if (box === null) throw new Error("The open question has no Ask back field");
      await user.click(box);
      await user.paste(posted.body);
      const send = card.view.queryByRole("button", { name: "Ask back" });
      if (send === null) throw new Error("The open question has no Ask back action");
      await user.click(send);
      await act(async () => saved.resolve(posted));
      await waitFor(
        () => expect(card.queryClient.getQueryState(["ask-thread", ask.id])?.status).toBe("error"),
        EMPTY_REPLY_READ_WAIT
      );
      expect(
        card.view.queryByRole("button", {
          name: refused ? "Replies unavailable — retry" : "Retry",
        }) !== null
      ).toBe(true);
      if (!refused) {
        expect(
          card.view.queryAllByText("Could not refresh the replies. Showing what was last loaded.")
            .length
        ).toBe(1);
      }
      expect(card.view.queryAllByText(posted.body).length).toBe(0);
      const retry = card.view.queryByRole("button", {
        name: refused ? "Replies unavailable — retry" : "Retry",
      });
      if (retry === null) throw new Error("The failed empty replies read has no Retry");
      read = () => recovery.promise;
      const before = reads;
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(reads).toBe(before + 1), EMPTY_REPLY_READ_WAIT);
      expect({
        held: retry.getAttribute("aria-disabled"),
        disabled: retry.hasAttribute("disabled"),
        focused: document.activeElement === retry,
      }).toEqual({ held: "true", disabled: false, focused: true });
      await user.keyboard("{Enter}");
      expect(reads).toBe(before + 1);
      await act(async () => recovery.resolve({ ...thread(ask), replies: [posted] }));
      await waitFor(
        () => expect(card.view.queryAllByText(posted.body).length).toBe(1),
        EMPTY_REPLY_READ_WAIT
      );
      expect(retry.isConnected).toBe(false);
    } finally {
      act(cleanup);
      card.queryClient.clear();
    }
  }
);
