import { expect, jest, type Mock, spyOn, test } from "bun:test";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { appQueryClient } from "../__tests__/app-query-client";
import { settle } from "../__tests__/fake-clock";
import { elementPaint, mockFirstScreen } from "../__tests__/first-screen-timing";
import { api, createApiClient } from "../api/client";
import {
  InboxOpenContext,
  type InboxOpenTiming,
  useInboxAskRead,
  useInboxOpenResult,
  useInboxOpenTiming,
} from "../features/inbox/inbox-open-timing";
import type * as BrowserTimings from "./browser-timings";
import { identifyBrowserUser, startBrowserVisit, timeInboxRead } from "./browser-timings";
import type { rumMark } from "./rum";

/** Moves the harness's held clock (`now`, its `performance.now()`), which starts at 0:
 *  `performance.now()` reads `at`, and every timer due by `at` runs. */
function heldClock(now: Mock<() => number>): (at: number) => void {
  let clock = 0;
  return (at) => {
    now.mockReturnValue(at);
    jest.advanceTimersByTime(at - clock);
    clock = at;
  };
}

/** The Inbox's own open timing (`useInboxOpenTiming`) under `client`, with no row selected yet.
 *  `open(id, at)` presses the row `id` with a trusted click at `at` ms, selects it and gives the
 *  open it times. */
function inboxOpens(client: QueryClient, pane: HTMLElement) {
  const hook = renderHook(
    ({ selected }: { selected?: string }) => useInboxOpenTiming(selected, { current: pane }),
    {
      initialProps: {},
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  return {
    hook,
    open(id: string, at: number): InboxOpenTiming {
      const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
      Object.defineProperty(click, "isTrusted", { value: true });
      Object.defineProperty(click, "timeStamp", { value: at });
      hook.result.current.start(id, click);
      hook.rerender({ selected: id });
      const open = hook.result.current.slot.current?.timing;
      if (open === undefined) throw new Error(`The open of ${id} was not timed`);
      return open;
    },
  };
}

test.each([
  ["answered", "shown"],
  ["still out", "shown"],
  ["not yet sent", "shown"],
  ["failed", "shown"],
  ["answered", "left"],
  ["answered", "hidden at 10 s, shown at 12 s"],
] as const)(
  "a comment whose result has not drawn at its bound sends one over-bound mark only while its view stayed shown (request %s, view %s)",
  async (request, view) => {
    // Each case needs its own page-lifetime state.
    const timings: typeof BrowserTimings = await import(
      `./browser-timings.ts?write-bound-${request}-${view}`
    );
    const main = document.createElement("main");
    main.id = "main-content";
    const screen = mockFirstScreen(main);
    const { mark, now } = screen;
    const to = heldClock(now);
    const issueKey = "EXAMPLE-1";
    const path = `/issues/${issueKey}`;
    const route = "/api/v1/issues/{key}/comments";
    const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
    const answer = (timing: BrowserTimings.BrowserRequestTiming) => {
      const response = new Response(null, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId } });
      timing.received(response);
      timing.answered(response, { id: "00000000-0000-4000-8000-000000000021" });
    };
    try {
      Object.defineProperty(document, "hidden", { configurable: true, value: false });
      history.replaceState(null, "", path);
      timings.startBrowserVisit(path, "/issues/:key/*", "issue", issueKey);
      to(100);
      timings.registerNamedWrite(
        "comment",
        timings.beginNamedPress(
          "dispatch.issue.comment",
          { isTrusted: true, target: main, timeStamp: 100, type: "click" },
          issueKey
        )
      );
      const timing =
        request === "not yet sent" ? undefined : timings.timeNamedWrite("comment", route);
      if (timing !== undefined) {
        expect(timing.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
        to(600);
        if (request === "answered") answer(timing);
        if (request === "failed") timing.failed();
      }
      if (view === "left") {
        history.replaceState(null, "", "/");
        timings.startBrowserVisit("/", "/", undefined, undefined);
      }
      if (view === "hidden at 10 s, shown at 12 s") {
        to(10_000);
        Object.defineProperty(document, "hidden", { configurable: true, value: true });
        document.dispatchEvent(new Event("visibilitychange"));
        to(12_000);
        Object.defineProperty(document, "hidden", { configurable: true, value: false });
        document.dispatchEvent(new Event("visibilitychange"));
      }
      to(15_099);
      expect(mark).not.toHaveBeenCalled();
      to(15_100);
      const press = {
        issue_key: issueKey,
        over_bound_ms: 15_000,
        press_to_mark_ms: 15_000,
      } as const;
      if (view !== "shown" || request === "failed") {
        expect(mark).not.toHaveBeenCalled();
      } else if (request === "answered") {
        expect(mark.mock.calls).toEqual([
          [
            "dispatch.issue.comment",
            { ...press, request_id: timingId, request_ms: 500, request_route: route },
          ],
        ]);
      } else {
        expect(mark.mock.calls).toEqual([
          ["dispatch.issue.comment", { ...press, request_pending: true, request_route: route }],
        ]);
      }

      // An answer after the bound gives the run no second mark.
      if (request === "still out" && timing !== undefined) answer(timing);
      to(20_000);
      expect(mark).toHaveBeenCalledTimes(view === "shown" && request !== "failed" ? 1 : 0);
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

test.each([
  "read answered",
  "read still out",
  "read failed",
  "no read",
  "selection moved on",
] as const)(
  "an Inbox open whose result has not drawn at its bound sends one over-bound mark unless the selection moved on (%s)",
  async (outcome) => {
    const main = document.createElement("main");
    main.id = "main-content";
    const screen = mockFirstScreen(main);
    const { mark, now } = screen;
    const to = heldClock(now);
    const route = "/api/v1/asks/{id}";
    const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
    const pane = document.createElement("section");
    const client = new QueryClient();
    try {
      // This visit starts no first-screen watcher: no load or press opened it.
      identifyBrowserUser(undefined);
      Object.defineProperty(document, "hidden", { configurable: true, value: false });
      history.replaceState(null, "", "/");
      startBrowserVisit("/", "/", "inbox", undefined);
      to(100);
      const opens = inboxOpens(client, pane);
      try {
        const open = opens.open("row-1", 100);
        if (outcome !== "no read" && outcome !== "selection moved on") {
          const timing = timeInboxRead(route, open.press);
          if (timing === undefined) throw new Error("The open's read was not timed");
          expect(timing.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
          to(600);
          if (outcome === "read answered") {
            const response = new Response(null, {
              headers: { [DISPATCH_TIMING_ID_HEADER]: timingId },
            });
            timing.received(response);
            timing.answered(response, { ask: { id: "row-1" } });
          }
          // A failed attempt leaves the open to the read's retry, which goes out untimed.
          if (outcome === "read failed") timing.failed();
        }
        if (outcome === "selection moved on") opens.hook.rerender({ selected: "row-2" });
        to(15_099);
        expect(mark).not.toHaveBeenCalled();
        to(15_100);
        const press = { over_bound_ms: 15_000, press_to_mark_ms: 15_000 } as const;
        if (outcome === "read answered") {
          expect(mark.mock.calls).toEqual([
            [
              "dispatch.inbox.open",
              { ...press, request_id: timingId, request_ms: 500, request_route: route },
            ],
          ]);
        } else if (outcome === "read still out") {
          expect(mark.mock.calls).toEqual([
            ["dispatch.inbox.open", { ...press, request_pending: true, request_route: route }],
          ]);
        } else if (outcome === "no read" || outcome === "read failed") {
          expect(mark.mock.calls).toEqual([["dispatch.inbox.open", press]]);
        } else {
          expect(mark).not.toHaveBeenCalled();
        }
        to(20_000);
        expect(mark).toHaveBeenCalledTimes(outcome === "selection moved on" ? 0 : 1);
      } finally {
        opens.hook.unmount();
      }
    } finally {
      identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

/** The answer to one attempt of the ask's read: a refusal the page's query client asks again
 *  (`queryRetry`), the ask itself, or an answer the row gives later. */
type AskAnswer = "refused" | "the ask" | Promise<Response>;

const ASK = { ask: { id: "row-1" } };

/** A refusal of the ask's read that the page asks again after (`isRetryableQueryError`). */
function refusal(): Response {
  return Response.json({ code: "INTERNAL", error: "Refused." }, { status: 500 });
}

/** happy-dom lays nothing out, so the card gets a box on the page, where a draw can see it. */
function laidOut(element: HTMLElement | null): void {
  if (element !== null) element.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
}

/** The reading pane of the ask `row-1` as the Inbox draws it for its open: the ask's card once
 *  its read has the ask, and an alert in its place once that read has failed for good. */
function AskPane(): ReactNode {
  const { open, thread } = useInboxAskRead("row-1");
  useInboxOpenResult(open, thread.data, "row-1", "ask");
  if (thread.isError) return createElement("p", { role: "alert" }, "The ask could not be read.");
  if (thread.data === undefined) return null;
  return createElement("div", { "data-ask-card": "row-1", ref: laidOut }, "Ready?");
}

/** Runs `body` on an Inbox visit whose open of the ask `row-1`, pressed at 100 ms, reads the ask
 *  as the page does: through the Inbox's own hooks, the page's query client with its two retries
 *  500 ms apart (`appQueryClient`), and the API client's transport, which times the read's first
 *  attempt. Each attempt takes the next of `answers`. `to` moves the held clock inside `act` and
 *  lets the read and the pane go on as far as they can. `reselect(at)` selects the row `row-2` at
 *  `at`, which takes the ask's pane away, and presses `row-1` again at once. */
async function withAskOpen(
  answers: readonly AskAnswer[],
  body: (page: {
    readonly attempts: () => number;
    readonly mark: Mock<typeof rumMark>;
    readonly pane: HTMLElement;
    readonly reselect: (at: number) => Promise<void>;
    readonly runFrame: (at: number) => void;
    readonly to: (at: number) => Promise<void>;
  }) => Promise<void>
): Promise<void> {
  const main = document.createElement("main");
  main.id = "main-content";
  const pane = document.createElement("section");
  pane.id = "inbox-pane";
  main.append(pane);
  const screen = mockFirstScreen(main);
  const to = heldClock(screen.now);
  const client = appQueryClient();
  let attempts = 0;
  const transport = createApiClient(async () => {
    const answer = answers[attempts++];
    if (answer === undefined) throw new Error(`The ask's read was attempted ${attempts} times`);
    if (answer === "refused") return refusal();
    return answer === "the ask" ? Response.json(ASK) : answer;
  });
  const getAsk = spyOn(api, "getAsk").mockImplementation((id, press) =>
    transport.getAsk(id, press)
  );
  /** The ask's pane drawn for `open`, or no pane. */
  const askPane = (open: InboxOpenTiming | undefined) =>
    createElement(
      QueryClientProvider,
      { client },
      open === undefined
        ? null
        : createElement(InboxOpenContext, { value: open }, createElement(AskPane))
    );
  const unmounts: (() => void)[] = [];
  try {
    // This visit starts no first-screen watcher: no load or press opened it.
    identifyBrowserUser(undefined);
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    history.replaceState(null, "", "/");
    startBrowserVisit("/", "/", "inbox", undefined);
    to(100);
    const opens = inboxOpens(client, pane);
    unmounts.push(opens.hook.unmount);
    const view = render(askPane(opens.open("row-1", 100)), { container: pane });
    unmounts.push(view.unmount);
    // The read's first attempt answers before the clock moves.
    await act(settle);
    await body({
      attempts: () => attempts,
      mark: screen.mark,
      pane,
      reselect: async (at) => {
        act(() => to(at));
        opens.open("row-2", at);
        view.rerender(askPane(undefined));
        view.rerender(askPane(opens.open("row-1", at)));
        await act(settle);
      },
      runFrame: screen.runFrame,
      to: (at) =>
        act(async () => {
          to(at);
          await settle();
        }),
    });
  } finally {
    for (const unmount of unmounts.reverse()) unmount();
    getAsk.mockRestore();
    client.clear();
    identifyBrowserUser(undefined);
    screen.restore();
  }
}

// A read the page asks again after a failed attempt still draws the open's result: the retry
// goes out untimed, so the open's mark names no read.
test("an Inbox open whose read fails once and whose retry draws its result before the bound sends one measured mark", async () => {
  await withAskOpen(["refused", "the ask"], async ({ attempts, mark, pane, runFrame, to }) => {
    await to(600);
    expect(attempts()).toBe(2);
    expect(pane.querySelector("[data-ask-card]")).not.toBeNull();
    runFrame(700);
    runFrame(716);
    expect(mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 616,
          press_to_mark_ms: 616,
          render_bound_ms: 16,
          render_source: "frame_bound",
        },
      ],
    ]);
    await to(20_000);
    expect(mark).toHaveBeenCalledTimes(1);
  });
});

test("an Inbox open whose read fails once and whose retry draws its result past the bound sends one over-bound mark", async () => {
  const retry = Promise.withResolvers<Response>();
  await withAskOpen(["refused", retry.promise], async ({ attempts, mark, pane, runFrame, to }) => {
    await to(600);
    expect(attempts()).toBe(2);
    await to(15_099);
    expect(mark).not.toHaveBeenCalled();
    await to(15_100);
    expect(mark.mock.calls).toEqual([
      ["dispatch.inbox.open", { over_bound_ms: 15_000, press_to_mark_ms: 15_000 }],
    ]);

    // The retry answers and the card draws after the bound: the run has sent its one mark.
    retry.resolve(Response.json(ASK));
    await to(16_000);
    expect(pane.querySelector("[data-ask-card]")).not.toBeNull();
    runFrame(16_100);
    runFrame(16_116);
    await to(20_000);
    expect(mark).toHaveBeenCalledTimes(1);
  });
});

// c-telemetry-local asks that the result mark of a named press whose result waited for a request
// give that request's id or route, which joins it to the request's line. When the first attempt
// fails, the result waits for the retry, so the mark names the retry's read; and at the bound,
// precision 2 of dispatch://LINUX-2409/comment/41d14eb2-d2ea-41af-be43-9620c41c4d85 asks the mark
// to say that read is still out.
test("an Inbox open whose retry draws its result before the bound names the retry's read in its mark", async () => {
  await withAskOpen(["refused", "the ask"], async ({ attempts, mark, runFrame, to }) => {
    await to(600);
    expect(attempts()).toBe(2);
    runFrame(700);
    runFrame(716);
    expect(mark).toHaveBeenCalledTimes(1);
    expect(mark.mock.calls[0]?.[1]).toMatchObject({ request_route: "/api/v1/asks/{id}" });
  });
});

test("an Inbox open whose retry is still out at its bound says so in its over-bound mark", async () => {
  const retry = Promise.withResolvers<Response>();
  await withAskOpen(["refused", retry.promise], async ({ attempts, mark, to }) => {
    await to(600);
    expect(attempts()).toBe(2);
    await to(15_100);
    expect(mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          over_bound_ms: 15_000,
          press_to_mark_ms: 15_000,
          request_pending: true,
          request_route: "/api/v1/asks/{id}",
        },
      ],
    ]);
    retry.resolve(Response.json(ASK));
    await to(20_000);
  });
});

test("an Inbox open whose read is refused on its first attempt and on both retries sends no mark, even at its bound with the error shown", async () => {
  await withAskOpen(["refused", "refused", "refused"], async ({ attempts, mark, pane, to }) => {
    await to(600);
    await to(1_100);
    expect(attempts()).toBe(3);
    await to(15_100);
    expect(pane.querySelector("[role=alert]")?.textContent).toBe("The ask could not be read.");
    expect(mark).not.toHaveBeenCalled();
    await to(20_000);
    expect(attempts()).toBe(3);
    expect(mark).not.toHaveBeenCalled();
  });
});

// An open pressed while its row's read is still out waits on that read without timing it: when
// the page gives the read up, the open has nothing to draw.
test("an Inbox open pressed while its row's read is still out, a read then refused to the end, sends no mark", async () => {
  const first = Promise.withResolvers<Response>();
  await withAskOpen(
    [first.promise, "refused", "refused"],
    async ({ attempts, mark, pane, reselect, to }) => {
      await reselect(300);
      expect(attempts()).toBe(1);
      first.resolve(refusal());
      await to(400);
      await to(900);
      await to(1_400);
      expect(attempts()).toBe(3);
      await to(15_300);
      expect(pane.querySelector("[role=alert]")?.textContent).toBe("The ask could not be read.");
      expect(mark).not.toHaveBeenCalled();
      await to(20_000);
      expect(mark).not.toHaveBeenCalled();
    }
  );
});

// The result watch keeps at most 32 candidate rows: past them it cannot tell which is the
// comment's, so the comment may have drawn in time.
test("a comment whose result cannot be told apart among more than 32 new rows sends no mark at its bound", async () => {
  // A static import would share the page-lifetime state across rows.
  const tag = "write-bound-overflow";
  const timings: typeof BrowserTimings = await import(`./browser-timings.ts?${tag}`);
  const main = document.createElement("main");
  main.id = "main-content";
  const screen = mockFirstScreen(main);
  const { mark, now } = screen;
  const to = heldClock(now);
  const issueKey = "EXAMPLE-1";
  const path = `/issues/${issueKey}`;
  try {
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    history.replaceState(null, "", path);
    timings.startBrowserVisit(path, "/issues/:key/*", "issue", issueKey);
    to(100);
    timings.registerNamedWrite(
      "comment",
      timings.beginNamedPress(
        "dispatch.issue.comment",
        { isTrusted: true, target: main, timeStamp: 100, type: "click" },
        issueKey
      )
    );
    const timing = timings.timeNamedWrite("comment", "/api/v1/issues/{key}/comments");
    if (timing === undefined) throw new Error("The comment's request was not timed");
    expect(timing.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
    for (let row = 1; row <= 33; row++) {
      const result = document.createElement("div");
      result.dataset.issueCommentResult = `00000000-0000-4000-8000-${String(row).padStart(12, "0")}`;
      result.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
      main.append(result);
    }
    screen.runFrame(600);
    to(15_100);
    expect(mark).not.toHaveBeenCalled();
  } finally {
    timings.identifyBrowserUser(undefined);
    screen.restore();
  }
});

// Past 32 live result watchers the oldest stops. A result nothing watches any more can draw in
// time unseen, so that watcher's press gives no mark at its bound.
test.each(["an Inbox open", "a comment"] as const)(
  "%s whose result watcher a 33rd watcher stopped sends no mark at its bound",
  async (kind) => {
    // Each case needs its own page-lifetime state.
    const timings: typeof BrowserTimings = await import(`./browser-timings.ts?evicted-${kind}`);
    const main = document.createElement("main");
    main.id = "main-content";
    const screen = mockFirstScreen(main);
    const { mark, now } = screen;
    const to = heldClock(now);
    const issueKey = "EXAMPLE-1";
    const route = "/api/v1/issues/{key}/comments";
    const event = { isTrusted: true, target: main, timeStamp: 100, type: "click" };
    try {
      Object.defineProperty(document, "hidden", { configurable: true, value: false });
      if (kind === "an Inbox open") {
        history.replaceState(null, "", "/");
        timings.startBrowserVisit("/", "/", "inbox", undefined);
        to(100);
        for (let open = 0; open <= 32; open++) {
          const press = timings.beginNamedPress("dispatch.inbox.open", event);
          if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
          // The first open's bound is the one armed: the other 32 only watch for their results.
          if (open === 0) timings.armInboxOpenBound(press, () => true);
          timings.drawInboxOpenResult(press, `[data-open="${open}"]`, () => true, false);
        }
      } else {
        const path = `/issues/${issueKey}`;
        history.replaceState(null, "", path);
        timings.startBrowserVisit(path, "/issues/:key/*", "issue", issueKey);
        to(100);
        const press = (key: string) =>
          timings.registerNamedWrite(
            key,
            timings.beginNamedPress("dispatch.issue.comment", event, issueKey)
          );
        const attempt = (key: string) => {
          const timing = timings.timeNamedWrite(key, route);
          if (timing === undefined) throw new Error(`The ${key} request was not timed`);
          expect(timing.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
          return timing;
        };
        // "first" arms its bound before "evicted" and starts its watcher after it, so the 33rd
        // press's bound ends the bound of "first", and its watcher stops the watcher of "evicted".
        press("first");
        press("evicted");
        const evicted = attempt("evicted");
        attempt("first");
        const others: BrowserTimings.BrowserRequestTiming[] = [];
        for (let other = 1; other <= 31; other++) {
          press(`other-${other}`);
          others.push(attempt(`other-${other}`));
        }
        for (const other of others) other.failed();
        to(600);
        const response = new Response(null, {
          headers: { [DISPATCH_TIMING_ID_HEADER]: "6b8adbc8-9422-4055-9250-4d858c646d17" },
        });
        evicted.received(response);
        evicted.answered(response, { id: "00000000-0000-4000-8000-000000000021" });
      }
      to(15_100);
      expect(mark).not.toHaveBeenCalled();
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

// A held Send the person discards before its first attempt never goes out (`HeldSends.discard`).
// One whose attempt is out has taken its press, and that attempt is still timed.
test.each(["before its attempt", "with its attempt out"] as const)(
  "dropping a live Send's held write %s ends its run only if no attempt took its press",
  async (when) => {
    // Each case needs its own page-lifetime state.
    const timings: typeof BrowserTimings = await import(`./browser-timings.ts?dropped-${when}`);
    const main = document.createElement("main");
    main.id = "main-content";
    const front = document.createElement("section");
    front.dataset.front = "true";
    front.dataset.sessionId = "planner-session";
    main.append(front);
    const screen = mockFirstScreen(main);
    const { mark, now } = screen;
    const to = heldClock(now);
    const path = "/agents/planner-session/live";
    const route = "/api/v1/agents/{session_id}/messages";
    try {
      Object.defineProperty(document, "hidden", { configurable: true, value: false });
      history.replaceState(null, "", path);
      timings.startBrowserVisit(path, "/agents/:sessionId/live", "live", undefined);
      to(100);
      timings.registerNamedWrite(
        "send",
        timings.beginNamedPress("dispatch.agent-live.send", {
          isTrusted: true,
          target: front,
          timeStamp: 100,
          type: "click",
        })
      );
      if (when === "with its attempt out") {
        const timing = timings.timeNamedWrite("send", route);
        if (timing === undefined) throw new Error("The Send's request was not timed");
        expect(timing.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
      }
      timings.dropNamedWriteKey("send");
      to(15_100);
      if (when === "before its attempt") {
        expect(mark).not.toHaveBeenCalled();
      } else {
        expect(mark.mock.calls).toEqual([
          [
            "dispatch.agent-live.send",
            {
              over_bound_ms: 15_000,
              press_to_mark_ms: 15_000,
              request_pending: true,
              request_route: route,
            },
          ],
        ]);
      }
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

test.each(["shown", "hidden", "left"] as const)(
  "a first screen with no draw at its bound sends one over-bound mark there only on a page still shown (%s)",
  async (page) => {
    // A static import would share the page-lifetime observer across cases.
    const timings: typeof BrowserTimings = await import(`./browser-timings.ts?bound-${page}`);
    const main = document.createElement("main");
    main.id = "main-content";
    const screen = mockFirstScreen(main);
    const { mark, now } = screen;
    const path = "/issues/EXAMPLE-1";
    try {
      screen.observe(path, timings.observeBrowserTimings);
      timings.startBrowserVisit(path, "/issues/:key/*", "issue", "EXAMPLE-1");
      screen.runFrame(16);
      jest.advanceTimersByTime(10_000);
      if (page === "hidden") {
        Object.defineProperty(document, "hidden", { configurable: true, value: true });
        document.dispatchEvent(new Event("visibilitychange"));
      } else if (page === "left") {
        history.replaceState(null, "", "/settings");
        timings.startBrowserVisit("/settings", "/settings", undefined, undefined);
      }
      jest.advanceTimersByTime(4_999);
      expect(mark).not.toHaveBeenCalled();
      jest.advanceTimersByTime(1);
      expect(mark.mock.calls).toEqual(
        page === "shown"
          ? [["dispatch.first-screen", { issue_key: "EXAMPLE-1", over_bound_ms: 15_000 }]]
          : []
      );

      // The page draws after the bound: the run has sent its one mark, or none.
      const content = document.createElement("h1");
      content.setAttribute("elementtiming", "issue-page-content");
      content.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
      main.append(content);
      await Promise.resolve();
      screen.runFrame(16_000);
      screen.runFrame(16_016);
      now.mockReturnValue(16_100);
      screen.emit([elementPaint(content, 16_000)]);
      jest.advanceTimersByTime(5_000);
      expect(mark).toHaveBeenCalledTimes(page === "shown" ? 1 : 0);
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

// A direct load is timed from 0, though the app's script may start the watcher seconds later. A
// route that replaces its own address hands its start to the page it lands on, and with it what
// is left of that start's bound.
test.each(["a load whose watcher starts at 4 s", "a replace 3 s into the load"] as const)(
  "a first screen's bound counts from its start, not from its watcher (%s)",
  async (start) => {
    // A static import would share the page-lifetime observer across cases.
    const timings: typeof BrowserTimings = await import(`./browser-timings.ts?bound-${start}`);
    const main = document.createElement("main");
    main.id = "main-content";
    const screen = mockFirstScreen(main);
    const { mark, now } = screen;
    try {
      if (start === "a load whose watcher starts at 4 s") {
        now.mockReturnValue(4_000);
        screen.observe("/", timings.observeBrowserTimings);
        timings.startBrowserVisit("/", "/", "inbox", undefined);
        jest.advanceTimersByTime(10_999);
      } else {
        screen.observe("/replies", timings.observeBrowserTimings);
        timings.startBrowserVisit("/replies", "/replies", "inbox", undefined);
        now.mockReturnValue(3_000);
        jest.advanceTimersByTime(3_000);
        history.replaceState(null, "", "/");
        timings.startBrowserVisit("/", "/", "inbox", undefined, true);
        jest.advanceTimersByTime(11_999);
      }
      expect(mark).not.toHaveBeenCalled();
      jest.advanceTimersByTime(1);
      expect(mark.mock.calls).toEqual([["dispatch.first-screen", { over_bound_ms: 15_000 }]]);
      jest.advanceTimersByTime(5_000);
      expect(mark).toHaveBeenCalledTimes(1);
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

test("a frame bound saved before the bound and still waiting for its paint there is sent as the measured draw", async () => {
  // A static import would share the page-lifetime observer across cases.
  const tag = "frame-bound-at-bound";
  const timings: typeof BrowserTimings = await import(`./browser-timings.ts?${tag}`);
  const main = document.createElement("main");
  main.id = "main-content";
  const content = document.createElement("p");
  content.setAttribute("elementtiming", "inbox-content");
  content.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
  const screen = mockFirstScreen(main);
  const { mark } = screen;
  try {
    screen.observe("/", timings.observeBrowserTimings);
    timings.startBrowserVisit("/", "/", "inbox", undefined);
    jest.advanceTimersByTime(14_600);
    main.append(content);
    await Promise.resolve();
    screen.runFrame(14_600);
    screen.runFrame(14_616);
    jest.advanceTimersByTime(400);
    expect(mark).not.toHaveBeenCalled();
    jest.advanceTimersByTime(600);
    expect(mark.mock.calls).toEqual([
      [
        "dispatch.first-screen",
        { duration_ms: 14_616, render_bound_ms: 16, render_source: "frame_bound" },
      ],
    ]);
  } finally {
    timings.identifyBrowserUser(undefined);
    screen.restore();
  }
});
