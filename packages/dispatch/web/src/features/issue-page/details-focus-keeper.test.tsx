import { expect, spyOn, test } from "bun:test";
import type { Subscriber } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { statesOf } from "../../__tests__/registry-states";
import { signedInClient } from "../../__tests__/reloaded-write";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import { userOnFakeClock } from "../../__tests__/user";
<<<<<<< db616a0bcd0d98aaca3948d8afaca4383c175885
import { api } from "../../api/client";
import * as focusPlace from "../../components/focus-place";
=======
import { ApiError, api } from "../../api/client";
>>>>>>> 1e738c0c6c4c3f242c259d56a37a986543453c16
import { ACTION_BOUND_MS, ARM_ON_PRESS } from "../../components/focus-place";
import { useRetryHandOff } from "../../hooks/useFocusHandOff";
import { runningAgent } from "../credentials/agent-fixture";
import { AskRecipients } from "../inbox/AskRecipients";
import { subscriber } from "../inbox/ask-recipients-fixture";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { useDetailsFocusKeeper } from "../margin/details-focus-keeper";
import { DESKTOP_WIDTH, issue, stubViewport } from "../margin/margin-fixture";
import { buildIssuePath } from "../refs/page-routes";
import { standsFailed } from "../refs/reference-target";
import { SendStoppedError } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { DetailsDrawerShell, detailsDrawerClient } from "./details-drawer-fixture";
import { DetailsErrorLine, retryRead } from "./details-error";
import { Row } from "./details-leaves";
import {
  DETAILS_ATTRIBUTE,
  type MarginFill,
  useFillMarginSlot,
  useMarginDrawer,
} from "./margin-slot";
import { CONTROL_LABELS } from "./page-words";

const PAGE = "the page";

function layoutOf(element: Element): DOMRect | null {
  const top = element.getAttribute("data-top");
  if (top === null || !element.isConnected || element.closest("[hidden]") !== null) return null;
  return new DOMRect(0, Number(top), 300, Number(element.getAttribute("data-height") ?? 24));
}

function inPageOrder(element: Element): DOMRect | null {
  if (!element.isConnected || element.closest("[hidden]") !== null) return null;
  return new DOMRect(0, [...document.querySelectorAll("*")].indexOf(element) * 24, 300, 24);
}

function chromiumLayout(rectOf: (element: Element) => DOMRect | null = layoutOf): () => void {
  const bounds = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return rectOf(this) ?? new DOMRect();
  });
  const rects = spyOn(Element.prototype, "getClientRects").mockImplementation(function (
    this: Element
  ) {
    const rect = rectOf(this);
    return (rect === null ? [] : [rect]) as unknown as DOMRectList;
  });
  const restoreFocus = emulateChromiumFocusFixup();
  return () => {
    restoreFocus();
    rects.mockRestore();
    bounds.mockRestore();
  };
}

type Draw<S> = (state: S, set: (state: S) => void) => ReactNode;

interface Handle<S> {
  set: (state: S) => void;
}

function Fixture<S>({
  active,
  draw,
  handle,
  hidden,
  initial,
}: {
  active: boolean;
  draw: Draw<S>;
  handle: Handle<S>;
  hidden: boolean;
  initial: S;
}): ReactNode {
  const box = useRef<HTMLElement | null>(null);
  const [state, setState] = useState(initial);
  handle.set = setState;
  useDetailsFocusKeeper(box, active);
  return (
    <>
      <button data-top={0} type="button">
        Page control
      </button>
      <aside aria-label="Details" data-height={560} data-top={0} hidden={hidden} ref={box}>
        <h2 data-top={0}>Details</h2>
        <button data-top={24} type="button">
          Close
        </button>
        {draw(state, setState)}
      </aside>
    </>
  );
}

interface Drawn<S> {
  change: (state: S) => Promise<void>;
  frame: () => Promise<void>;
  land: (state: S) => Promise<void>;
  redraw: (props: { active?: boolean; hidden?: boolean }) => Promise<void>;
  unmount: () => void;
}

function drawBox<S>(active: boolean, initial: S, draw: Draw<S>): Drawn<S> {
  const handle: Handle<S> = { set: () => undefined };
  let props = { active, hidden: false };
  let asked = new Map<number, FrameRequestCallback>();
  let made = 0;
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    made += 1;
    asked.set(made, callback);
    return made;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    asked.delete(id);
  });
  const fixture = () => (
    <Fixture
      active={props.active}
      draw={draw}
      handle={handle}
      hidden={props.hidden}
      initial={initial}
    />
  );
  const view = render(fixture());
  return {
    change: async (state) => {
      await act(async () => handle.set(state));
      await settled();
    },
    frame: async () => {
      await act(async () => {
        const due = asked;
        asked = new Map();
        for (const callback of due.values()) callback(performance.now());
      });
    },
    land: async (state) => {
      await onFakeClock(async () => {
        outsideAct(() => handle.set(state));
        await reactTasks();
      });
    },
    redraw: async (next) => {
      props = { ...props, ...next };
      view.rerender(fixture());
      await settled();
    },
    unmount: () => {
      view.unmount();
      cancel.mockRestore();
      request.mockRestore();
    },
  };
}

async function settled(): Promise<void> {
  await act(async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 0);
    await promise;
  });
}

function outsideAct(update: () => void): void {
  const environment = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
  const inTest = environment.IS_REACT_ACT_ENVIRONMENT;
  environment.IS_REACT_ACT_ENVIRONMENT = false;
  try {
    update();
  } finally {
    environment.IS_REACT_ACT_ENVIRONMENT = inTest;
  }
}

async function reactTasks(): Promise<void> {
  for (let turn = 0; turn < 10; turn += 1) {
    const { promise, resolve } = Promise.withResolvers<void>();
    setImmediate(resolve);
    await promise;
  }
}

function focusName(): string {
  const focus = document.activeElement;
  if (!(focus instanceof HTMLElement) || focus === document.body) return PAGE;
  const name = focus.getAttribute("aria-label") ?? focus.textContent?.trim() ?? "";
  const entry = focus.closest("[data-history-entry]")?.getAttribute("data-history-entry") ?? null;
  return entry === null ? name : `${name} in ${entry}`;
}

type Press = "key" | "none" | "pointer";

async function take(control: HTMLElement, press: Press, key = "{Enter}"): Promise<void> {
  if (press === "pointer") {
    await userEvent.click(control);
    return;
  }
  control.focus();
  if (press === "key") await userEvent.keyboard(key);
}

function saveForm(writing: boolean): ReactNode {
  return (
    <>
      <button data-top={420} type="button">
        Edit title
      </button>
      <button data-top={500} disabled={writing} type="button">
        Save
      </button>
      <button data-top={570} type="button">
        Discard
      </button>
    </>
  );
}

async function saveWhileWriting(active: boolean, press: Press): Promise<string> {
  const box = drawBox<boolean>(active, false, saveForm);
  try {
    await take(screen.getByRole("button", { name: "Save" }), press);
    await box.change(true);
    return focusName();
  } finally {
    box.unmount();
  }
}

test("a control the reader pressed, disabled while its write is out, hands the focus to the nearest control in sight", async () => {
  const restore = chromiumLayout();
  try {
    expect(
      await saveWhileWriting(false, "pointer"),
      "with no keeper the focus falls to the page"
    ).toBe(PAGE);
    expect(await saveWhileWriting(true, "pointer"), "Discard is nearer, but out of sight").toBe(
      "Edit title"
    );
    expect(await saveWhileWriting(true, "key"), "Save pressed by keyboard").toBe("Edit title");
  } finally {
    restore();
  }
});

test("a control disabled with no press of the reader's leaves the focus on the page's body", async () => {
  const restore = chromiumLayout();
  try {
    expect(await saveWhileWriting(true, "none")).toBe(PAGE);
  } finally {
    restore();
  }
});

test("a press the reader made on a control is forgotten once the focus moves to another control", async () => {
  const restore = chromiumLayout();
  const box = drawBox<boolean>(true, false, saveForm);
  try {
    const save = screen.getByRole("button", { name: "Save" });
    await take(save, "key");
    screen.getByRole("button", { name: "Edit title" }).focus();
    save.focus();
    await box.change(true);
    expect(focusName(), "Save, back in the focus with no press, turned disabled").toBe(PAGE);
  } finally {
    box.unmount();
    restore();
  }
});

function showMore(loading: boolean, handsOn?: "layout" | "passive"): ReactNode {
  return (
    <>
      <button data-top={100} type="button">
        Collapse
      </button>
      {loading ? (
        <p data-top={140}>Loading…</p>
      ) : (
        <button data-top={140} type="button">
          Show more
        </button>
      )}
      <p data-top={170}>3 more turns</p>
      {handsOn === "layout" ? (
        <CopyLinkTakesFocus loading={loading} />
      ) : handsOn === "passive" ? (
        <CopyLinkTakesFocusAfter loading={loading} />
      ) : (
        <button data-top={300} type="button">
          Copy link
        </button>
      )}
    </>
  );
}

function CopyLinkTakesFocus({ loading }: { loading: boolean }): ReactNode {
  const button = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    if (loading) button.current?.focus();
  }, [loading]);
  return (
    <button data-top={300} ref={button} type="button">
      Copy link
    </button>
  );
}

function CopyLinkTakesFocusAfter({ loading }: { loading: boolean }): ReactNode {
  const button = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const focus = document.activeElement;
    if (loading && (focus === null || focus === document.body)) button.current?.focus();
  }, [loading]);
  return (
    <button data-top={300} ref={button} type="button">
      Copy link
    </button>
  );
}

async function showMoreLoading(active: boolean, press: Press, key = "{Enter}"): Promise<string> {
  const box = drawBox(active, false, (loading) => showMore(loading));
  try {
    await take(screen.getByRole("button", { name: "Show more" }), press, key);
    await box.change(true);
    return focusName();
  } finally {
    box.unmount();
  }
}

test("a control the reader pressed, replaced by a loading line, hands the focus to the nearest control that stays", async () => {
  const restore = chromiumLayout();
  try {
    expect(await showMoreLoading(false, "key"), "with no keeper the focus falls to the page").toBe(
      PAGE
    );
    expect(await showMoreLoading(true, "key")).toBe("Collapse");
  } finally {
    restore();
  }
});

test("a control the reader pressed, removed just before the box around it, hands the focus to the nearest control that stays", async () => {
  const restore = chromiumLayout();
  let draw: (step: "drawn" | "empty" | "gone") => void = () => undefined;
  const box = drawBox<"drawn" | "empty" | "gone">(true, "drawn", (step, set) => {
    draw = set;
    return (
      <>
        <button data-top={100} type="button">
          Collapse
        </button>
        {step === "gone" ? null : (
          <div data-top={140}>
            {step === "drawn" ? (
              <button data-top={140} type="button">
                Show more
              </button>
            ) : null}
          </div>
        )}
        <p data-top={170}>3 more turns</p>
      </>
    );
  });
  try {
    await take(screen.getByRole("button", { name: "Show more" }), "key");
    act(() => draw("empty"));
    act(() => draw("gone"));
    await waitFor(() => expect(focusName()).toBe("Collapse"));
  } finally {
    box.unmount();
    restore();
  }
});

test("a control removed with no press of the reader's leaves the focus on the page's body", async () => {
  const restore = chromiumLayout();
  try {
    expect(await showMoreLoading(true, "none"), "Show more replaced by its loading line").toBe(
      PAGE
    );
    expect(await loadOlderGone(true, "none"), "Load older gone at the log's end").toBe(PAGE);
    const box = drawBox(true, false, (loading) => showMore(loading));
    try {
      screen.getByRole("button", { name: "Show more" }).focus();
      await box.land(true);
      expect(focusName(), "Show more taken away by a change from outside an event").toBe(PAGE);
    } finally {
      box.unmount();
    }
  } finally {
    restore();
  }
});

test("a key that acts on nothing is no press: the control taken away after it leaves the focus on the page's body", async () => {
  const restore = chromiumLayout();
  try {
    expect(
      await showMoreLoading(true, "key", "{ArrowDown}"),
      "ArrowDown pressed on Show more"
    ).toBe(PAGE);
    expect(await showMoreLoading(true, "key", "{PageDown}"), "PageDown pressed on Show more").toBe(
      PAGE
    );
  } finally {
    restore();
  }
});

interface ListRow {
  readonly name: string;
  readonly top: number;
}

const ROWS: readonly ListRow[] = [
  { name: "Row one", top: 60 },
  { name: "Row two", top: 100 },
  { name: "Row three", top: 140 },
];

function rowList(rows: readonly ListRow[], set: (rows: readonly ListRow[]) => void): ReactNode {
  return (
    <ul data-height={120} data-top={60}>
      {rows.map((row) => (
        <li data-height={40} data-top={row.top} key={row.name}>
          <button
            data-top={row.top + 4}
            onKeyDown={(event) => {
              if (event.key !== "Delete") return;
              event.preventDefault();
              set(rows.filter((other) => other !== row));
            }}
            type="button"
          >
            {row.name}
          </button>
        </li>
      ))}
    </ul>
  );
}

test("a key the control takes as its act is a press that hands the focus on, and a key it leaves alone is none", async () => {
  const restore = chromiumLayout();
  try {
    const taken = drawBox<readonly ListRow[]>(true, ROWS, rowList);
    try {
      screen.getByRole("button", { name: "Row two" }).focus();
      await userEvent.keyboard("{Delete}");
      await settled();
      expect(screen.queryByRole("button", { name: "Row two" }), "Delete took no row away").toBe(
        null
      );
      expect(focusName(), "Row two took Delete and went").toBe("Row three");
    } finally {
      taken.unmount();
    }
    const left = drawBox<readonly ListRow[]>(true, ROWS, rowList);
    try {
      screen.getByRole("button", { name: "Row two" }).focus();
      await userEvent.keyboard("{Backspace}");
      await left.change(ROWS.filter((row) => row.name !== "Row two"));
      expect(focusName(), "Row two, left Backspace, then taken away by another change").toBe(PAGE);
    } finally {
      left.unmount();
    }
  } finally {
    restore();
  }
});

interface RetryDrawn {
  readonly answered: boolean;
  readonly busy: boolean;
}

function retryLine({ answered, busy }: RetryDrawn): ReactNode {
  return (
    <>
      <button data-top={100} type="button">
        Collapse
      </button>
      {answered ? (
        <p data-top={140}>The row</p>
      ) : (
        <div data-top={140}>
          <p data-top={140}>The row could not be read.</p>
          <button aria-busy={busy || undefined} data-top={164} type="button">
            Retry
          </button>
        </div>
      )}
      <button data-top={300} type="button">
        Copy link
      </button>
    </>
  );
}

async function retryThrough(steps: readonly (RetryDrawn | "two frames")[]): Promise<string> {
  const box = drawBox<RetryDrawn>(true, { answered: false, busy: false }, retryLine);
  try {
    await take(screen.getByRole("button", { name: "Retry" }), "key");
    for (const step of steps) {
      if (step !== "two frames") {
        await box.change(step);
        continue;
      }
      await box.frame();
      await box.frame();
    }
    return focusName();
  } finally {
    box.unmount();
  }
}

test("a press stands while its act is out, and is forgotten once the site answers it with the control standing", async () => {
  const restore = chromiumLayout();
  const out: RetryDrawn = { answered: false, busy: true };
  try {
    expect(
      await retryThrough([out, { answered: false, busy: false }, { answered: true, busy: false }]),
      "Retry's read failed again, and then a read that answered on its own took the line away"
    ).toBe(PAGE);
    expect(
      await retryThrough([out, "two frames", { answered: true, busy: true }]),
      "another change took Retry away while its read was out, frames after the press"
    ).toBe("Collapse");
    expect(
      await retryThrough([out, { answered: true, busy: false }]),
      "the read Retry sent answered and took the line away"
    ).toBe("Collapse");
  } finally {
    restore();
  }
});

function FailedRow({ read }: { read: () => Promise<string> }): ReactNode {
  const row = useQuery({ queryFn: read, queryKey: ["row"] });
  const collapse = useRef<HTMLButtonElement>(null);
  const handOff = useRetryHandOff(() => collapse.current);
  return (
    <>
      <button data-top={100} ref={collapse} type="button">
        Collapse
      </button>
      <div data-top={140}>
        {standsFailed(row) ? (
          <DetailsErrorLine
            error={row.error}
            failure={row.errorUpdateCount}
            message="The row could not be read."
            onRetry={retryRead(row)}
            {...handOff}
            retrying={row.isFetching}
          />
        ) : (
          <p data-top={140}>{row.data ?? "Loading…"}</p>
        )}
      </div>
      <button data-top={300} type="button">
        Copy link
      </button>
    </>
  );
}

test("a Retry whose read failed again keeps its press for the next answer: a read that answers on its own and takes the line away hands the focus on", async () => {
  const restore = chromiumLayout();
  const reads: ReturnType<typeof Promise.withResolvers<string>>[] = [];
  const read = () => {
    const answer = Promise.withResolvers<string>();
    reads.push(answer);
    return answer.promise;
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const box = drawBox(true, null, () => (
    <QueryClientProvider client={client}>
      <FailedRow read={read} />
    </QueryClientProvider>
  ));
  try {
    await act(async () => reads[0]?.reject(new Error("the row could not be read")));
    const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
    await take(retry, "key");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    await act(async () => reads[1]?.reject(new Error("the row could not be read")));
    expect(retry.isConnected, "the line went with a read that failed again").toBe(true);
    expect(retry).not.toHaveAttribute("aria-busy");
    expect(focusName(), "Retry lost the focus as its read failed again").toBe(CONTROL_LABELS.retry);

    act(() => void client.invalidateQueries({ queryKey: ["row"] }));
    await waitFor(() => expect(reads).toHaveLength(3));
    await act(async () => reads[2]?.resolve("The row"));
    await settled();
    expect(retry.isConnected, "the read that answered left the line").toBe(false);
    expect(focusName(), "the answer that Retry had asked for left the focus on the page").toBe(
      "Copy link"
    );
  } finally {
    box.unmount();
    client.clear();
    restore();
  }
});

test("a Retry of Details whose read Dispatch then refuses goes, and hands the focus on", async () => {
  const restore = chromiumLayout();
  const answers = [new Error("no answer"), new ApiError(403, { code: "FORBIDDEN" })];
  let reads = 0;
  const read = () => Promise.reject(answers[reads++]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const box = drawBox(true, null, () => (
    <QueryClientProvider client={client}>
      <FailedRow read={read} />
    </QueryClientProvider>
  ));
  try {
    const retry = await screen.findByRole("button", { name: CONTROL_LABELS.retry });
    await take(retry, "key");
    await waitFor(() => expect(retry.isConnected).toBe(false));
    await settled();
    expect(screen.getByText("The row could not be read.")).toBeTruthy();
    expect(focusName()).toBe("Collapse");
    expect(reads).toBe(2);
  } finally {
    box.unmount();
    client.clear();
    restore();
  }
});

function KeepRow({
  attempt,
  shown,
}: {
  attempt: () => Promise<unknown>;
  shown: boolean;
}): ReactNode {
  const keep = useKeyedWrite({
    inline: true,
    label: () => "Keep",
    method: "POST",
    write: () => attempt(),
  });
  return (
    <div {...ARM_ON_PRESS}>
      <button data-top={100} type="button">
        Collapse
      </button>
      {shown ? (
        <button
          aria-disabled={keep.isPending || undefined}
          data-top={140}
          onClick={() => {
            if (!keep.isPending) keep.mutate();
          }}
          type="button"
        >
          Keep
        </button>
      ) : null}
    </div>
  );
}

test("a Keep the reader pressed whose write may have been made, idle again, hands the focus on when a later read takes it away", async () => {
  const restore = chromiumLayout();
  const answer = Promise.withResolvers<never>();
  const attempt = () => answer.promise;
  const client = signedInClient();
  const box = drawBox(true, true, (shown) => (
    <QueryClientProvider client={client}>
      <KeepRow attempt={attempt} shown={shown} />
    </QueryClientProvider>
  ));
  try {
    const keep = screen.getByRole("button", { name: "Keep" });
    await take(keep, "key");
    await settled();
    expect(keep).toHaveAttribute("aria-disabled", "true");
    await act(async () => answer.reject(new SendStoppedError()));
    await box.frame();
    await box.frame();
    await settled();
    expect(keep, "Keep still refuses a press after its write ended").not.toHaveAttribute(
      "aria-disabled"
    );
    expect(focusName(), "Keep lost the focus as its write ended").toBe("Keep");

    await box.change(false);
    expect(keep.isConnected, "the later read left Keep").toBe(false);
    expect(focusName()).toBe("Collapse");
  } finally {
    box.unmount();
    client.clear();
    restore();
  }
});

test("guard: a Keep the reader pressed whose write may have been made, idle again, leaves the focus on the page's body when a read past its press's bound takes it away", async () => {
  const restore = chromiumLayout();
  const answer = Promise.withResolvers<never>();
  const attempt = () => answer.promise;
  const client = signedInClient();
  const box = drawBox(true, true, (shown) => (
    <QueryClientProvider client={client}>
      <KeepRow attempt={attempt} shown={shown} />
    </QueryClientProvider>
  ));
  try {
    const keep = screen.getByRole("button", { name: "Keep" });
    await onFakeClock(async () => {
      act(() => keep.focus());
      await userOnFakeClock().keyboard("{Enter}");
      await tick(0);
      expect(keep).toHaveAttribute("aria-disabled", "true");
      await act(async () => answer.reject(new SendStoppedError()));
      await box.frame();
      await box.frame();
      await tick(0);
      expect(keep, "Keep still refuses a press after its write ended").not.toHaveAttribute(
        "aria-disabled"
      );
      await tick(ACTION_BOUND_MS + 1_000);
    });
    expect(focusName(), "Keep lost the focus while it waited").toBe("Keep");

    await box.change(false);
    expect(keep.isConnected, "the later read left Keep").toBe(false);
    expect(focusName()).toBe(PAGE);
  } finally {
    box.unmount();
    client.clear();
    restore();
  }
});

test.each(["property", "card", "pin"] as const)(
  "a Retry removed from one Details %s gives no focus to another item's newly drawn Retry",
  async (kind) => {
    const restore = chromiumLayout();
    const scrolls: WatchedScroll[] = [];
    const stopScrolls = watchScrolls((scroll) => scrolls.push(scroll));
    const box = drawBox(true, false, (changed) =>
      ["A", "B"].map((id) => {
        const retry =
          (id === "A") !== changed ? (
            <button data-top={id === "A" ? 100 : 160} type="button">
              Retry
            </button>
          ) : null;
        if (kind === "property") {
          return (
            <Row key={id} label={id}>
              {retry}
            </Row>
          );
        }
        if (kind === "card") {
          return (
            <article data-margin-item={id} key={id}>
              {retry}
            </article>
          );
        }
        return (
          <li data-pin={id} key={id}>
            {retry}
          </li>
        );
      })
    );
    try {
      act(() => screen.getByRole("button", { name: "Retry" }).focus());
      scrolls.length = 0;
      await box.change(true);
      expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
      expect(focusName()).toBe(PAGE);
      expect(scrolls).toEqual([]);
    } finally {
      box.unmount();
      stopScrolls();
      restore();
    }
  }
);

function drawSubscriber() {
  const client = new QueryClient({ defaultOptions: { queries: { enabled: false, retry: false } } });
  return drawBox(true, { drawing: 0, session: "first" }, ({ drawing, session }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <div
          data-top={100}
          key={drawing}
          ref={(node) => {
            for (const control of node?.querySelectorAll<HTMLElement>("a, button") ?? []) {
              control.dataset.top = "100";
            }
          }}
        >
          <SubscribedAgents
            onUnsubscribe={() => undefined}
            ownerLabel="CORE-1"
            subscribers={[
              {
                last_seen: 0,
                live: false,
                removable: true,
                session_id: session,
                title: `Subscriber ${session}`,
                topics: ["notifications.dispatch.issue.CORE-1.>"],
              },
            ]}
          />
        </div>
      </MemoryRouter>
    </QueryClientProvider>
  ));
}

test("a subscriber replaced in one commit gives no focus to the new subscriber's Unsubscribe", async () => {
  const restore = chromiumLayout();
  const scrolls: WatchedScroll[] = [];
  const stopScrolls = watchScrolls((scroll) => scrolls.push(scroll));
  const box = drawSubscriber();
  try {
    const lost = screen.getByRole("button", { name: "Unsubscribe" });
    act(() => lost.focus());
    expect(document.activeElement).toBe(lost);
    scrolls.length = 0;

    await box.change({ drawing: 0, session: "next" });
    const replacement = screen.getByRole("button", { name: "Unsubscribe" });
    expect(lost.isConnected).toBe(false);
    expect(replacement).not.toBe(lost);
    expect(replacement.closest("li")?.textContent).toContain("Subscriber next");
    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    box.unmount();
    stopScrolls();
    restore();
  }
});

test("the same subscriber redrawn under a new key keeps the focus on its Unsubscribe", async () => {
  const restore = chromiumLayout();
  const scrolls: WatchedScroll[] = [];
  const stopScrolls = watchScrolls((scroll) => scrolls.push(scroll));
  const box = drawSubscriber();
  try {
    const lost = screen.getByRole("button", { name: "Unsubscribe" });
    act(() => lost.focus());
    expect(document.activeElement).toBe(lost);
    scrolls.length = 0;

    await box.change({ drawing: 1, session: "first" });
    const replacement = screen.getByRole("button", { name: "Unsubscribe" });
    expect(lost.isConnected).toBe(false);
    expect(replacement).not.toBe(lost);
    expect(replacement.closest("li")?.textContent).toContain("Subscriber first");
    expect(document.activeElement).toBe(replacement);
    expect(scrolls).toEqual([]);
  } finally {
    box.unmount();
    stopScrolls();
    restore();
  }
});

const PLANNER = subscriber("a1a1a1a1a1a1a1a1", "Planner");
const TESTER = subscriber("b2b2b2b2b2b2b2b2", "Tester");
const REVIEWER = subscriber("c3c3c3c3c3c3c3c3", "Reviewer");

interface Reached {
  readonly claimant?: Subscriber;
  readonly followers?: readonly Subscriber[];
  readonly routed?: Subscriber;
  readonly subscribers?: readonly Subscriber[];
}

function drawRecipients(first: Reached, afterWrite: Reached = first) {
  const restore = chromiumLayout(inPageOrder);
  const client = signedInClient();
  let subscribers = first.subscribers ?? [];
  const mocks = [
    spyOn(api, "listAgentStates").mockImplementation(
      statesOf(
        [PLANNER, TESTER, REVIEWER].map(({ session_id, title }) =>
          runningAgent({ session_id, title })
        )
      )
    ),
    spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({ rows: [...subscribers] })),
    spyOn(api, "unsubscribeIssueSession").mockImplementation(async () => {
      subscribers = afterWrite.subscribers ?? [];
    }),
  ];
  const box = drawBox(true, first, ({ claimant, followers = [], routed }, setReached) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AskRecipients
          askId="ask-1"
          claimant={claimant?.session_id ?? null}
          followers={followers.map(({ session_id }) => ({
            session_id,
            since: "2026-12-28T10:00:00Z",
          }))}
          owner={{ artifact_id: null, issue_key: "CORE-1" }}
          removeFollower={async () => setReached(afterWrite)}
          route={routed === undefined ? null : `session:${routed.session_id}`}
          routeHolder={null}
          routeStatus={null}
        />
      </QueryClientProvider>
    </MemoryRouter>
  ));
  return {
    buttonOf: (action: string, { session_id }: Subscriber) =>
      waitFor(() => {
        const row = screen.getAllByTitle(session_id)[0]?.closest("li") as HTMLElement;
        return within(row).getByRole("button", { name: action });
      }),
    frame: box.frame,
    read: async (next: Reached) => {
      subscribers = next.subscribers ?? [];
      await act(() => client.invalidateQueries({ queryKey: ["subscribers"] }));
      await box.change(next);
    },
    unmount: () => {
      box.unmount();
      for (const mock of mocks) mock.mockRestore();
      restore();
    },
  };
}

const TESTER_REQUESTED = { ...TESTER, unsubscribe_requested: true };

test.each([
  {
    action: "Unsubscribe",
    change: "requests it",
    first: { subscribers: [PLANNER, TESTER] },
    next: { subscribers: [PLANNER, TESTER_REQUESTED] },
  },
  {
    action: "Unsubscribe",
    change: "ends it as a third agent comes in",
    first: { subscribers: [PLANNER, TESTER] },
    next: { subscribers: [PLANNER, REVIEWER] },
  },
  {
    action: "Unfollow",
    change: "makes it as a third agent comes in",
    first: { followers: [PLANNER, TESTER] },
    next: { followers: [PLANNER, REVIEWER] },
  },
])(
  "a focused $action of a question's agent goes to no other agent's when another person $change",
  async ({ action, first, next }) => {
    const question = drawRecipients(first);
    try {
      const focused = await question.buttonOf(action, TESTER);
      act(() => focused.focus());
      expect(document.activeElement).toBe(focused);

      await question.read(next);
      expect(focused.isConnected).toBe(false);
      await question.buttonOf(action, PLANNER);
      expect(focusName()).toBe(PAGE);
    } finally {
      question.unmount();
    }
  }
);

const FOLLOWS: Reached = { followers: [TESTER], subscribers: [PLANNER, TESTER] };
const SUBSCRIBES: Reached = { subscribers: [PLANNER, TESTER] };
const FOLLOWS_AND_CLAIMS: Reached = { claimant: TESTER, followers: [PLANNER, TESTER] };
const SUBSCRIBES_AND_CLAIMS: Reached = { claimant: TESTER, subscribers: [PLANNER, TESTER] };
const CLAIMS: Reached = { claimant: TESTER, subscribers: [PLANNER] };
const FOLLOWS_AND_ROUTED: Reached = { followers: [PLANNER, TESTER], routed: TESTER };
const ROUTED: Reached = { routed: TESTER, subscribers: [PLANNER] };

test.each([
  { first: FOLLOWS, from: "followers", next: SUBSCRIBES, to: "subscribers" },
  { first: SUBSCRIBES, from: "subscribers", next: FOLLOWS, to: "followers" },
  { first: FOLLOWS_AND_CLAIMS, from: "followers", next: CLAIMS, to: "claim" },
  { first: CLAIMS, from: "claim", next: FOLLOWS_AND_CLAIMS, to: "followers" },
  { first: SUBSCRIBES_AND_CLAIMS, from: "subscribers", next: CLAIMS, to: "claim" },
  { first: CLAIMS, from: "claim", next: SUBSCRIBES_AND_CLAIMS, to: "subscribers" },
  { first: FOLLOWS_AND_ROUTED, from: "followers", next: ROUTED, to: "route" },
])(
  "the focus on an agent's name follows it when another person moves the agent from a question's $from to its $to",
  async ({ first, next }) => {
    const question = drawRecipients(first);
    const nameOf = () => screen.findByRole("link", { name: "Tester" });
    try {
      const focused = await nameOf();
      act(() => focused.focus());
      expect(document.activeElement).toBe(focused);

      await question.read(next);
      await waitFor(() => expect(focused.isConnected).toBe(false));
      expect(document.activeElement).toBe(await nameOf());
    } finally {
      question.unmount();
    }
  }
);

test.each([
  {
    action: "Unsubscribe",
    after: { subscribers: [PLANNER, TESTER_REQUESTED] },
    first: { subscribers: [PLANNER, TESTER] },
    lands: "Tester",
  },
  {
    action: "Unfollow",
    after: { followers: [PLANNER] },
    first: { followers: [PLANNER, TESTER] },
    lands: "Unfollow",
  },
])(
  "the reader's own $action of a question's agent gives the focus to $lands once its row changes",
  async ({ action, after, first, lands }) => {
    const question = drawRecipients(first, after);
    try {
      const pressed = await question.buttonOf(action, TESTER);
      act(() => pressed.focus());
      await userEvent.keyboard("{Enter}");
      const dialog = screen.getByRole("dialog", { name: action });
      act(() => within(dialog).getByRole("button", { name: "Confirm" }).focus());
      await userEvent.keyboard("{Enter}");
      await question.frame();
      await question.frame();
      await waitFor(() => expect(pressed.isConnected).toBe(false));
      await settled();
      const focused = document.activeElement as HTMLElement;
      expect(screen.getByRole("complementary", { name: "Details" })).toContainElement(focused);
      expect(focused).toHaveAccessibleName(lands);
    } finally {
      question.unmount();
    }
  }
);

function historyTurns(drawing: number, pinOf: (turn: number) => ReactNode): ReactNode {
  return (
    <ol data-height={180} data-top={60}>
      {[0, 1, 2].map((turn) => (
        <li
          data-height={60}
          data-history-entry={`turn:${turn}`}
          data-top={60 + turn * 60}
          key={turn === 1 ? `turn-1-${drawing}` : `turn-${turn}`}
        >
          <button data-top={70 + turn * 60} type="button">
            Reply
          </button>
          {pinOf(turn)}
        </li>
      ))}
    </ol>
  );
}

function middlePin(): HTMLElement {
  return within(screen.getAllByRole("listitem")[1]).getByRole("button", { name: "Pin" });
}

interface TurnsDrawn {
  readonly drawing: number;
  readonly pin: boolean;
}

function turns({ drawing, pin }: TurnsDrawn): ReactNode {
  return historyTurns(drawing, (turn) =>
    turn === 1 && !pin ? null : (
      <button data-top={94 + turn * 60} type="button">
        Pin
      </button>
    )
  );
}

async function entryRemounted(active: boolean, press: Press): Promise<readonly string[]> {
  const box = drawBox<TurnsDrawn>(active, { drawing: 0, pin: true }, turns);
  try {
    await take(middlePin(), press);
    await box.change({ drawing: 1, pin: true });
    const remounted = focusName();
    await box.change({ drawing: 1, pin: false });
    return [remounted, focusName()];
  } finally {
    box.unmount();
  }
}

test("an entry remounted under a new key gives the same control in the new entry the focus, pressed or not, and keeps the reader's press", async () => {
  const restore = chromiumLayout();
  try {
    expect(
      (await entryRemounted(false, "none"))[0],
      "with no keeper the focus falls to the page"
    ).toBe(PAGE);
    expect(
      await entryRemounted(true, "none"),
      "with no press, Pin then taken away leaves the focus on the page"
    ).toEqual(["Pin in turn:1", PAGE]);
    expect(
      await entryRemounted(true, "key"),
      "Pin pressed, then taken away, hands the focus to the nearest control"
    ).toEqual(["Pin in turn:1", "Reply in turn:1"]);
  } finally {
    restore();
  }
});

interface PinTurnsDrawn {
  readonly drawing: number;
  readonly pinned: boolean;
}

function pinTurns(state: PinTurnsDrawn, set: (state: PinTurnsDrawn) => void): ReactNode {
  return historyTurns(state.drawing, (turn) => (
    <button
      aria-label={turn === 1 && state.pinned ? "Unpin" : "Pin"}
      data-top={94 + turn * 60}
      onClick={turn === 1 ? () => set({ ...state, pinned: !state.pinned }) : undefined}
      type="button"
    />
  ));
}

async function pinRelabelledThenRemounted(press: "key" | "none"): Promise<string> {
  const box = drawBox<PinTurnsDrawn>(true, { drawing: 0, pinned: false }, pinTurns);
  try {
    const pin = middlePin();
    await take(pin, press);
    if (press === "none") await box.change({ drawing: 0, pinned: true });
    expect(pin, "the Pin was not relabelled Unpin in place").toHaveAttribute("aria-label", "Unpin");
    await box.frame();
    await box.frame();
    await box.frame();
    await box.change({ drawing: 1, pinned: true });
    expect(pin.isConnected, "the turn was not drawn anew under a new key").toBe(false);
    return focusName();
  } finally {
    box.unmount();
  }
}

test("a Pin the reader's Enter relabelled Unpin is the same control when its entry is drawn anew under a new key", async () => {
  const restore = chromiumLayout();
  try {
    expect(
      await pinRelabelledThenRemounted("key"),
      "the focus did not go to the Unpin drawn anew, though the reader's own press renamed it"
    ).toBe("Unpin in turn:1");
  } finally {
    restore();
  }
});

test("a Pin relabelled Unpin by a live change, with no press of the reader's, is the same control when its entry is drawn anew under a new key", async () => {
  const restore = chromiumLayout();
  try {
    expect(
      await pinRelabelledThenRemounted("none"),
      "the focus did not go to the Unpin drawn anew, though a live change only renamed it"
    ).toBe("Unpin in turn:1");
  } finally {
    restore();
  }
});

function logEnd(more: boolean): ReactNode {
  return (
    <>
      <ol data-height={80} data-top={60}>
        <li data-height={40} data-history-entry="turn:1" data-top={60}>
          <button data-top={64} type="button">
            Pin
          </button>
        </li>
        <li data-height={40} data-history-entry="turn:2" data-top={100}>
          <button data-top={104} type="button">
            Pin
          </button>
        </li>
      </ol>
      {more ? (
        <button data-top={148} type="button">
          Load older
        </button>
      ) : null}
    </>
  );
}

async function loadOlderGone(active: boolean, press: Press): Promise<string> {
  const box = drawBox(active, true, (more) => logEnd(more));
  try {
    await take(screen.getByRole("button", { name: "Load older" }), press);
    await box.change(false);
    return focusName();
  } finally {
    box.unmount();
  }
}

test("Load older the reader pressed, removed at the log's end, hands the focus to the control just above it, not the heading", async () => {
  const restore = chromiumLayout();
  try {
    expect(await loadOlderGone(false, "key"), "with no keeper the focus falls to the page").toBe(
      PAGE
    );
    expect(await loadOlderGone(true, "key")).toBe("Pin in turn:2");
  } finally {
    restore();
  }
});

async function retryAnsweredBesideHandle(others: boolean): Promise<string> {
  const box = drawBox(true, false, (answered) => (
    <>
      <button
        aria-label="Resize Details"
        data-height={560}
        data-top={0}
        style={{ position: "fixed" }}
        type="button"
      />
      <div data-height={500} data-top={60} style={{ overflowY: "auto" }}>
        {others ? (
          <button data-top={260} type="button">
            Collapse
          </button>
        ) : null}
        {answered ? null : (
          <button data-top={300} type="button">
            Retry
          </button>
        )}
        {others ? (
          <button data-top={420} type="button">
            Copy link
          </button>
        ) : null}
      </div>
    </>
  ));
  try {
    await take(screen.getByRole("button", { name: "Retry" }), "key");
    await box.change(true);
    return focusName();
  } finally {
    box.unmount();
  }
}

test("a control the reader pressed, gone from the box's scrolling body, hands the focus to a control of that body, never to a fixed one", async () => {
  const restore = chromiumLayout();
  try {
    expect(
      await retryAnsweredBesideHandle(true),
      "the handle stands at no distance from Retry's place, and comes first"
    ).toBe("Collapse");
    expect(
      await retryAnsweredBesideHandle(false),
      "with no other control in the body, the nearest in the rest of the box"
    ).toBe("Close");
  } finally {
    restore();
  }
});

async function movedThenLoading(move: () => void): Promise<string> {
  const box = drawBox(true, false, (loading) => showMore(loading));
  try {
    await take(screen.getByRole("button", { name: "Show more" }), "key");
    move();
    await settled();
    await box.change(true);
    return focusName();
  } finally {
    box.unmount();
  }
}

test("a focus the reader moved elsewhere stays where they put it", async () => {
  const restore = chromiumLayout();
  try {
    expect(
      await movedThenLoading(() => screen.getByRole("button", { name: "Copy link" }).focus()),
      "to another control of Details"
    ).toBe("Copy link");
    expect(
      await movedThenLoading(() => screen.getByRole("button", { name: "Page control" }).focus()),
      "to a control of the page beside Details"
    ).toBe("Page control");
    expect(
      await movedThenLoading(() => screen.getByRole("button", { name: "Show more" }).blur()),
      "to the page, by a press on no control"
    ).toBe(PAGE);
  } finally {
    restore();
  }
});

test("a site's own hand-on, made in the commit that changed the box, keeps the focus it gave", async () => {
  const restore = chromiumLayout();
  const box = drawBox(true, false, (loading) => showMore(loading, "layout"));
  try {
    await take(screen.getByRole("button", { name: "Show more" }), "key");
    await box.change(true);
    expect(focusName(), "the keeper's own choice, Collapse, is nearer").toBe("Copy link");
  } finally {
    box.unmount();
    restore();
  }
});

test("a site's own hand-on, made in a passive effect after a change from outside an event, keeps the focus it gave", async () => {
  const restore = chromiumLayout();
  const box = drawBox(true, false, (loading) => showMore(loading, "passive"));
  try {
    await take(screen.getByRole("button", { name: "Show more" }), "key");
    await box.land(true);
    expect(focusName(), "the keeper's own choice, Collapse, is nearer").toBe("Copy link");
  } finally {
    box.unmount();
    restore();
  }
});

test("the keeper does nothing while it is turned off or the box is hidden", async () => {
  const restore = chromiumLayout();
  try {
    const off = drawBox(true, false, (loading) => showMore(loading));
    try {
      await take(screen.getByRole("button", { name: "Show more" }), "key");
      await off.redraw({ active: false });
      await off.change(true);
      expect(focusName(), "turned off after it noted Show more").toBe(PAGE);
    } finally {
      off.unmount();
    }
    const hidden = drawBox(true, false, (loading) => showMore(loading));
    try {
      await take(screen.getByRole("button", { name: "Show more" }), "key");
      await hidden.redraw({ hidden: true });
      await hidden.change(true);
      expect(focusName(), "Show more removed while the box is hidden").toBe(PAGE);
    } finally {
      hidden.unmount();
    }
  } finally {
    restore();
  }
});

function DetailsPanel(): ReactNode {
  const [failed, setFailed] = useState(true);
  return (
    <>
      <button data-top={300} type="button">
        Copy link
      </button>
      {failed ? (
        <button data-top={364} onClick={() => setFailed(false)} type="button">
          Retry
        </button>
      ) : null}
    </>
  );
}

const fillDetails: MarginFill = (content) => (
  <>
    <DetailsPanel />
    {content}
  </>
);

function NewPageRoot(): ReactNode {
  useFillMarginSlot(fillDetails);
  const drawer = useMarginDrawer();
  return (
    <button onClick={() => drawer?.setOpen(true, "reader")} type="button">
      Open Details
    </button>
  );
}

test("Details' own drawer keeps the focus inside it when the control that held it goes", async () => {
  const restore = chromiumLayout();
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={detailsDrawerClient()}>
        <DetailsDrawerShell>
          <NewPageRoot />
        </DetailsDrawerShell>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Open Details" }));
    const drawer = screen.getByTestId("desktop-margin-shell");
    drawer.setAttribute("data-top", "0");
    drawer.setAttribute("data-height", "560");
    act(() => screen.getByRole("button", { name: "Retry" }).focus());
    await user.keyboard("{Enter}");
    await settled();
    expect(
      document.activeElement?.closest(`[${DETAILS_ATTRIBUTE}]`) ?? null,
      `the focus left Details for ${focusName()}`
    ).not.toBeNull();
  } finally {
    view.unmount();
    restoreMatchMedia();
    restore();
  }
});

test.each(["write", "read"] as const)(
  "recovery beside a Details Retry that starts a %s chooses a safe control",
  async (kind) => {
    const user = userEvent.setup();
    const restore = chromiumLayout(inPageOrder);
    let asked = 0;
    const view = render(
      <main>
        <button type="button">Back</button>
        <DetailsErrorLine
          message="The operation failed."
          onRetry={() => {
            asked += 1;
          }}
          retrying={kind === "read" ? false : undefined}
        />
      </main>
    );
    try {
      const retry = screen.getByRole("button", { name: "Retry" });
      const notice = document.createElement("button");
      notice.textContent = "Retry read";
      retry.parentElement?.append(notice);
      focusPlace.errorGoes(notice);
      const recover = focusPlace.returnFromPlaceOf(notice);
      act(() => {
        notice.focus();
        notice.remove();
        recover();
      });
      expect(kind === "read" ? retry : screen.getByRole("button", { name: "Back" })).toHaveFocus();
      expect(asked).toBe(0);
      await user.click(retry);
      expect(asked).toBe(1);
    } finally {
      view.unmount();
      restore();
    }
  }
);
