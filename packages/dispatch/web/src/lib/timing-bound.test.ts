import { expect, jest, type Mock, spyOn, test } from "bun:test";
import { IDEMPOTENCY_REPLAYED_HEADER } from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_TIMING_GET_ROUTES,
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider, type QueryKey, useQuery } from "@tanstack/react-query";
import { act, render, renderHook } from "@testing-library/react";
import { createElement, type ReactNode, use } from "react";

import { appQueryClient } from "../__tests__/app-query-client";
import { settle } from "../__tests__/fake-clock";
import { elementPaint, mockFirstScreen } from "../__tests__/first-screen-timing";
import { api, createApiClient } from "../api/client";
import {
  InboxOpenContext,
  type InboxOpenTiming,
  useInboxAskRead,
  useInboxOpenRead,
  useInboxOpenResult,
  useInboxOpenTiming,
} from "../features/inbox/inbox-open-timing";
import type * as BrowserTimings from "./browser-timings";
import { identifyBrowserUser, startBrowserVisit, timeInboxRead } from "./browser-timings";
import type { rumMark } from "./rum";

function heldClock(now: Mock<() => number>): (at: number) => void {
  let clock = 0;
  return (at) => {
    now.mockReturnValue(at);
    jest.advanceTimersByTime(at - clock);
    clock = at;
  };
}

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
  ["retry still out", "shown"],
  ["retry answered", "shown"],
  ["refused", "shown"],
  ["answered", "left"],
  ["answered", "hidden at 10 s, shown at 12 s"],
] as const)(
  "a comment whose result has not drawn at its bound sends one over-bound mark unless its write was refused or its view was not shown throughout (request %s, view %s)",
  async (request, view) => {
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
      const first =
        request === "not yet sent" ? undefined : timings.timeNamedWrite("comment", route);
      let out = first;
      if (first !== undefined) {
        expect(first.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
        to(600);
        if (request === "answered") answer(first);
        if (request !== "answered" && request !== "still out") first.failed();
        if (request === "refused") timings.endNamedWrite("comment");
        if (request === "retry still out" || request === "retry answered") {
          to(1_600);
          out = timings.timeNamedWrite("comment", route);
          if (out === undefined) throw new Error("The comment's retry was not timed");
          expect(out.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
          to(1_900);
          if (request === "retry answered") answer(out);
        }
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
      if (view !== "shown" || request === "refused") {
        expect(mark).not.toHaveBeenCalled();
      } else if (request === "answered" || request === "retry answered") {
        const ms = request === "answered" ? 500 : 300;
        expect(mark.mock.calls).toEqual([
          [
            "dispatch.issue.comment",
            { ...press, request_id: timingId, request_ms: ms, request_route: route },
          ],
        ]);
      } else {
        expect(mark.mock.calls).toEqual([
          ["dispatch.issue.comment", { ...press, request_pending: true, request_route: route }],
        ]);
      }

      if ((request === "still out" || request === "retry still out") && out !== undefined) {
        answer(out);
      }
      to(20_000);
      expect(mark).toHaveBeenCalledTimes(view === "shown" && request !== "refused" ? 1 : 0);
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

test.each(["with its timing ID", "as Dispatch's replay"] as const)(
  "a comment whose first attempt fails and whose retry is answered %s sends one measured mark naming the retry",
  async (answered) => {
    const timings: typeof BrowserTimings = await import(`./browser-timings.ts?retried-${answered}`);
    const main = document.createElement("main");
    main.id = "main-content";
    const screen = mockFirstScreen(main);
    const { mark, now } = screen;
    const to = heldClock(now);
    const issueKey = "EXAMPLE-1";
    const path = `/issues/${issueKey}`;
    const route = "/api/v1/issues/{key}/comments";
    const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
    const saved = "00000000-0000-4000-8000-000000000021";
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
      const first = timings.timeNamedWrite("comment", route);
      if (first === undefined) throw new Error("The comment's first attempt was not timed");
      expect(first.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
      to(600);
      first.failed();
      to(1_600);
      const retry = timings.timeNamedWrite("comment", route);
      if (retry === undefined) throw new Error("The comment's retry was not timed");
      expect(retry.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
      to(1_900);
      const response = new Response(null, {
        headers:
          answered === "with its timing ID"
            ? { [DISPATCH_TIMING_ID_HEADER]: timingId }
            : { [IDEMPOTENCY_REPLAYED_HEADER]: "?1" },
      });
      retry.received(response);
      retry.answered(response, { id: saved });
      const row = document.createElement("div");
      row.dataset.issueCommentResult = saved;
      row.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
      main.append(row);
      screen.runFrame(2_000);
      screen.runFrame(2_016);
      expect(mark.mock.calls).toEqual([
        [
          "dispatch.issue.comment",
          {
            duration_ms: 1_916,
            issue_key: issueKey,
            press_to_mark_ms: 1_916,
            render_bound_ms: 16,
            render_source: "frame_bound",
            request_attempts: 2,
            request_ms: 300,
            request_route: route,
            ...(answered === "with its timing ID"
              ? { request_id: timingId }
              : { request_replayed: true }),
          },
        ],
      ]);
      to(20_000);
      expect(mark).toHaveBeenCalledTimes(1);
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

type ReadAnswer = "refused" | "the ask" | Promise<Response>;

const ASK = { ask: { id: "row-1" } };

function refusal(): Response {
  return Response.json({ code: "INTERNAL", error: "Refused." }, { status: 500 });
}

function laidOut(element: HTMLElement | null): void {
  if (element !== null) element.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
}

function AskPane(): ReactNode {
  const { open, thread } = useInboxAskRead("row-1");
  useInboxOpenResult(open, thread.data, "row-1", "ask");
  if (thread.isError) return createElement("p", { role: "alert" }, "The ask could not be read.");
  if (thread.data === undefined) return null;
  return createElement("div", { "data-ask-card": "row-1", ref: laidOut }, "Ready?");
}

const MESSAGES_KEY = ["issue-messages", "EXAMPLE-1"] as const;
const WITH_ROOT = [{ message: { id: "row-1" } }];
const WITHOUT_ROOT = [{ message: { id: "another-thread" } }];

function cachedList(list: readonly object[], stale: boolean): (client: QueryClient) => void {
  return (client) => {
    client.setQueryData(MESSAGES_KEY, list);
    if (stale) void client.invalidateQueries({ queryKey: MESSAGES_KEY, refetchType: "none" });
  };
}

function belowTheFold(element: HTMLElement | null): void {
  if (element !== null) {
    element.getBoundingClientRect = () => new DOMRect(0, window.innerHeight, 20, 20);
  }
}

function MessageThreadPane(): ReactNode {
  useInboxOpenResult(use(InboxOpenContext), undefined, "row-1", "ask");
  return createElement(MessageThread);
}

function MessageThread(): ReactNode {
  const timing = useInboxOpenRead(MESSAGES_KEY, DISPATCH_TIMING_GET_ROUTES.issueMessages);
  const messages = useQuery({
    queryKey: MESSAGES_KEY,
    queryFn: () => timing.read((press) => api.listIssueMessages("EXAMPLE-1", press)),
  });
  const root = messages.data?.find((read) => read.message.id === "row-1");
  useInboxOpenResult(
    timing.open,
    messages.isSuccess && root !== undefined ? messages.data : undefined,
    "row-1"
  );
  if (messages.isError) {
    return createElement("p", { role: "alert" }, "The thread could not be read.");
  }
  if (root === undefined) return null;
  return createElement("div", { "data-inbox-thread": "row-1", ref: belowTheFold }, "Hello.");
}

interface InboxOpenPage {
  readonly attempts: () => number;
  readonly mark: Mock<typeof rumMark>;
  readonly pane: HTMLElement;
  readonly refresh: (queryKey: QueryKey) => Promise<void>;
  readonly reselect: (at: number) => Promise<void>;
  readonly runFrame: (at: number) => void;
  readonly to: (at: number) => Promise<void>;
}

async function withInboxOpen(
  Pane: () => ReactNode,
  answers: readonly ReadAnswer[],
  body: (page: InboxOpenPage) => Promise<void>,
  cached?: (client: QueryClient) => void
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
    if (answer === undefined) throw new Error(`The open's read was attempted ${attempts} times`);
    if (answer === "refused") return refusal();
    return answer === "the ask" ? Response.json(ASK) : answer;
  });
  const getAsk = spyOn(api, "getAsk").mockImplementation((id, press) =>
    transport.getAsk(id, press)
  );
  const listIssueMessages = spyOn(api, "listIssueMessages").mockImplementation((key, press) =>
    transport.listIssueMessages(key, press)
  );
  const readingPane = (open: InboxOpenTiming | undefined) =>
    createElement(
      QueryClientProvider,
      { client },
      open === undefined
        ? null
        : createElement(InboxOpenContext, { value: open }, createElement(Pane))
    );
  const unmounts: (() => void)[] = [];
  try {
    identifyBrowserUser(undefined);
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    history.replaceState(null, "", "/");
    startBrowserVisit("/", "/", "inbox", undefined);
    to(100);
    cached?.(client);
    const opens = inboxOpens(client, pane);
    unmounts.push(opens.hook.unmount);
    const view = render(readingPane(opens.open("row-1", 100)), { container: pane });
    unmounts.push(view.unmount);
    await act(settle);
    await body({
      attempts: () => attempts,
      mark: screen.mark,
      pane,
      refresh: (queryKey) =>
        act(async () => {
          void client.invalidateQueries({ queryKey });
          await settle();
        }),
      reselect: async (at) => {
        act(() => to(at));
        opens.open("row-2", at);
        view.rerender(readingPane(undefined));
        view.rerender(readingPane(opens.open("row-1", at)));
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
    listIssueMessages.mockRestore();
    client.clear();
    identifyBrowserUser(undefined);
    screen.restore();
  }
}

function withAskOpen(
  answers: readonly ReadAnswer[],
  body: (page: InboxOpenPage) => Promise<void>
): Promise<void> {
  return withInboxOpen(AskPane, answers, body);
}

test("an Inbox open whose first attempt answers with its timing ID sends one measured mark that names it and no attempt count", async () => {
  const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
  const first = Promise.withResolvers<Response>();
  await withAskOpen([first.promise], async ({ attempts, mark, runFrame, to }) => {
    first.resolve(Response.json(ASK, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId } }));
    await to(400);
    expect(attempts()).toBe(1);
    runFrame(500);
    runFrame(516);
    expect(mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 416,
          press_to_mark_ms: 416,
          render_bound_ms: 16,
          render_source: "frame_bound",
          request_id: timingId,
          request_ms: 300,
          request_route: "/api/v1/asks/{id}",
        },
      ],
    ]);
    await to(20_000);
    expect(mark).toHaveBeenCalledTimes(1);
  });
});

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
          request_attempts: 2,
          request_route: "/api/v1/asks/{id}",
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
    await to(16_000);
    expect(pane.querySelector("[data-ask-card]")).not.toBeNull();
    runFrame(16_100);
    runFrame(16_116);
    await to(20_000);
    expect(mark).toHaveBeenCalledTimes(1);
  });
});

test("an Inbox open whose retry answers with its timing ID sends one measured mark that joins the retry", async () => {
  const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
  const retry = Promise.withResolvers<Response>();
  await withAskOpen(["refused", retry.promise], async ({ attempts, mark, runFrame, to }) => {
    await to(600);
    expect(attempts()).toBe(2);
    retry.resolve(Response.json(ASK, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId } }));
    await to(900);
    runFrame(1_000);
    runFrame(1_016);
    expect(mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 916,
          press_to_mark_ms: 916,
          render_bound_ms: 16,
          render_source: "frame_bound",
          request_attempts: 2,
          request_id: timingId,
          request_ms: 300,
          request_route: "/api/v1/asks/{id}",
        },
      ],
    ]);
    await to(20_000);
    expect(mark).toHaveBeenCalledTimes(1);
  });
});

test.each(["still out at its bound", "answered before its bound"] as const)(
  "an Inbox open pressed while its row's read is out, a read %s, names that read only while it is out",
  async (read) => {
    const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
    const first = Promise.withResolvers<Response>();
    await withAskOpen([first.promise], async ({ attempts, mark, reselect, runFrame, to }) => {
      await reselect(300);
      expect(attempts()).toBe(1);
      if (read === "answered before its bound") {
        first.resolve(Response.json(ASK, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId } }));
        await to(400);
        runFrame(500);
        runFrame(516);
        expect(mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 216,
              press_to_mark_ms: 216,
              render_bound_ms: 16,
              render_source: "frame_bound",
            },
          ],
        ]);
      } else {
        await to(15_299);
        expect(mark).not.toHaveBeenCalled();
        await to(15_300);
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
        first.resolve(Response.json(ASK));
      }
      await to(20_000);
      expect(mark).toHaveBeenCalledTimes(1);
    });
  }
);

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

test.each(["its own read", "the cache"] as const)(
  "an Inbox open whose result came from %s and has not drawn at its bound sends one over-bound mark naming no refresh still out",
  async (source) => {
    const first = Promise.withResolvers<Response>();
    const again = Promise.withResolvers<Response>();
    const own = source === "its own read";
    await withInboxOpen(
      MessageThreadPane,
      own ? [first.promise, again.promise] : [again.promise],
      async ({ attempts, mark, pane, refresh, runFrame, to }) => {
        if (own) {
          first.resolve(Response.json(WITH_ROOT));
          await to(400);
        }
        expect(pane.querySelector('[data-inbox-thread="row-1"]')).not.toBeNull();
        runFrame(500);
        runFrame(516);
        await to(1_000);
        await refresh(MESSAGES_KEY);
        expect(attempts()).toBe(own ? 2 : 1);
        await to(15_099);
        expect(mark).not.toHaveBeenCalled();
        await to(15_100);
        expect(mark.mock.calls).toEqual([
          ["dispatch.inbox.open", { over_bound_ms: 15_000, press_to_mark_ms: 15_000 }],
        ]);
        again.resolve(Response.json(WITH_ROOT));
        await to(20_000);
        expect(mark).toHaveBeenCalledTimes(1);
      },
      own ? undefined : cachedList(WITH_ROOT, false)
    );
  }
);

test.each(["still out at its bound", "refused to the end"] as const)(
  "an Inbox open whose cached list lacks its thread's root waits on the list's refetch, a refetch %s",
  async (refetch) => {
    const again = Promise.withResolvers<Response>();
    const out = refetch === "still out at its bound";
    await withInboxOpen(
      MessageThreadPane,
      out ? [again.promise] : ["refused", "refused", "refused"],
      async ({ attempts, mark, pane, to }) => {
        expect(attempts()).toBe(1);
        if (out) {
          await to(15_099);
          expect(mark).not.toHaveBeenCalled();
          await to(15_100);
          expect(mark.mock.calls).toEqual([
            [
              "dispatch.inbox.open",
              {
                over_bound_ms: 15_000,
                press_to_mark_ms: 15_000,
                request_pending: true,
                request_route: "/api/v1/issues/{key}/messages",
              },
            ],
          ]);
          again.resolve(Response.json(WITH_ROOT));
          await to(16_000);
          expect(pane.querySelector('[data-inbox-thread="row-1"]')).not.toBeNull();
        } else {
          await to(600);
          await to(1_100);
          expect(attempts()).toBe(3);
          await to(15_100);
          expect(pane.querySelector("[role=alert]")?.textContent).toBe(
            "The thread could not be read."
          );
          expect(mark).not.toHaveBeenCalled();
        }
        await to(20_000);
        expect(mark).toHaveBeenCalledTimes(out ? 1 : 0);
      },
      cachedList(WITHOUT_ROOT, true)
    );
  }
);

test("a comment whose result cannot be told apart among more than 32 new rows sends no mark at its bound", async () => {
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

test.each(["an Inbox open", "a comment"] as const)(
  "%s whose result watcher a 33rd watcher stopped sends no mark at its bound",
  async (kind) => {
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
          if (open === 0) {
            timings.armInboxOpenBound(
              press,
              () => true,
              () => undefined
            );
          }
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
        const answer = (timing: BrowserTimings.BrowserRequestTiming) => {
          const response = new Response(null, {
            headers: { [DISPATCH_TIMING_ID_HEADER]: "6b8adbc8-9422-4055-9250-4d858c646d17" },
          });
          timing.received(response);
          timing.answered(response, { id: "00000000-0000-4000-8000-000000000021" });
        };
        press("first");
        press("evicted");
        const evicted = attempt("evicted");
        const first = attempt("first");
        to(200);
        answer(first);
        for (let other = 1; other <= 31; other++) {
          press(`other-${other}`);
          attempt(`other-${other}`);
        }
        for (let other = 1; other <= 31; other++) timings.endNamedWrite(`other-${other}`);
        to(600);
        answer(evicted);
      }
      to(15_100);
      expect(mark).not.toHaveBeenCalled();
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

test.each(["before its attempt", "with its attempt out"] as const)(
  "a live Send whose write ends %s sends no mark, even at its bound",
  async (when) => {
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
      const timing =
        when === "with its attempt out" ? timings.timeNamedWrite("send", route) : undefined;
      if (when === "with its attempt out") {
        if (timing === undefined) throw new Error("The Send's request was not timed");
        expect(timing.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
      }
      timings.endNamedWrite("send");
      to(600);
      if (timing !== undefined) {
        const response = new Response(null, {
          headers: { [DISPATCH_TIMING_ID_HEADER]: "6b8adbc8-9422-4055-9250-4d858c646d17" },
        });
        timing.received(response);
        timing.answered(response, { id: "00000000-0000-4000-8000-000000000031" });
      }
      to(15_100);
      expect(mark).not.toHaveBeenCalled();
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

test.each(["shown", "hidden", "left"] as const)(
  "a first screen with no draw at its bound sends one over-bound mark there only on a page still shown (%s)",
  async (page) => {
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

test.each(["a load whose watcher starts at 4 s", "a replace 3 s into the load"] as const)(
  "a first screen's bound counts from its start, not from its watcher (%s)",
  async (start) => {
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
