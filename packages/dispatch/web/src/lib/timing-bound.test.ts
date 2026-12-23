import { expect, jest, type Mock, spyOn, test } from "bun:test";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import {
  QueryClient,
  QueryClientProvider,
  type QueryKey,
  QueryObserver,
} from "@tanstack/react-query";
import { act, render, renderHook } from "@testing-library/react";
import { createElement, type ReactNode, useLayoutEffect, useState } from "react";

import { appQueryClient } from "../__tests__/app-query-client";
import { settle } from "../__tests__/fake-clock";
import { elementPaint, mockFirstScreen } from "../__tests__/first-screen-timing";
import { api, createApiClient } from "../api/client";
import { askThreadQuery } from "../api/queries";
import {
  InboxOpenContext,
  type InboxOpenTiming,
  useInboxOpenResult,
  useInboxOpenTiming,
} from "../features/inbox/inbox-open-timing";
import { useInboxAskRead } from "../features/inbox/inbox-row-reads";
import {
  holdFirstScreenWithoutContent,
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
  timeInboxRead,
} from "./browser-timings";
import { inboxOpenPrefix } from "./inbox-open-end";
import type { rumMark } from "./rum";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "./timing-contract";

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
    ({ selected }: { selected?: string }) =>
      useInboxOpenTiming(selected, { current: pane }, selected),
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
        const press = {
          element_timing: "unsupported",
          over_bound_ms: 15_000,
          press_to_mark_ms: 15_000,
        } as const;
        if (outcome === "read answered") {
          expect(mark.mock.calls).toEqual([
            [
              "dispatch.inbox.open",
              {
                ...press,
                request_id: timingId,
                request_ms: 500,
                request_route: route,
                request_start_ms: 0,
              },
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

interface InboxOpenPage {
  readonly attempts: () => number;
  readonly mark: Mock<typeof rumMark>;
  readonly paint: (element: Element, renderTime: number) => void;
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
  {
    cached,
    elementTiming = false,
  }: { cached?: (client: QueryClient) => void; elementTiming?: boolean } = {}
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
    if (elementTiming) {
      unmounts.push(holdFirstScreenWithoutContent("inbox"));
      screen.observe("/", observeBrowserTimings);
    } else {
      history.replaceState(null, "", "/");
    }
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
      paint: (element, renderTime) => act(() => screen.emit([elementPaint(element, renderTime)])),
      pane,
      refresh: (queryKey) =>
        act(async () => {
          void client.invalidateQueries({ queryKey });
          await settle();
        }),
      reselect: async (at) => {
        let stop = () => {};
        act(() => {
          stop = new QueryObserver(client, askThreadQuery("row-1")).subscribe(() => {});
        });
        act(() => to(at));
        opens.open("row-2", at);
        view.rerender(readingPane(undefined));
        view.rerender(readingPane(opens.open("row-1", at)));
        await act(settle);
        act(stop);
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

function lateAnswerPane() {
  const row = { ask: { id: "row-1" } };
  let fromRead = () => {};
  function Pane(): ReactNode {
    const { open, thread } = useInboxAskRead("row-1");
    const [read, setRead] = useState(false);
    useLayoutEffect(() => {
      fromRead = () => setRead(true);
    });
    useInboxOpenResult(
      open,
      thread.data === undefined ? undefined : row,
      "row-1",
      "ask",
      read ? thread.data : undefined
    );
    if (thread.data === undefined) return null;
    return createElement(
      "div",
      { "data-ask-card": "row-1", ref: laidOut },
      createElement(
        "p",
        {
          elementtiming: `${inboxOpenPrefix("0", "row-1")}:question`,
          [INBOX_OPEN_BODY_ATTRIBUTE]: "",
          ref: laidOut,
        },
        "Ready?"
      )
    );
  }
  return { Pane, drawnFromRead: () => act(() => fromRead()) };
}

test("an Inbox open whose result is said to be drawn from its read after its frame estimate ends at its paint, naming that read", async () => {
  const timingId = "0d5b1f7e-8c1a-4f53-9a0e-6f2c1b9d4e21";
  const first = Promise.withResolvers<Response>();
  const { Pane, drawnFromRead } = lateAnswerPane();
  await withInboxOpen(
    Pane,
    [first.promise],
    async ({ mark, paint, pane, runFrame, to }) => {
      first.resolve(Response.json(ASK, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId } }));
      await to(400);
      runFrame(500);
      runFrame(516);
      await to(530);
      drawnFromRead();
      await to(560);
      expect(mark).not.toHaveBeenCalled();
      const question = pane.querySelector("[data-ask-card] p");
      if (question === null) throw new Error("The card's question is not drawn.");
      paint(question, 520);
      expect(mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 420,
            element_timing: "supported",
            estimate_ms: 416,
            press_to_mark_ms: 460,
            render_source: "element",
            request_id: timingId,
            request_ms: 300,
            request_route: "/api/v1/asks/{id}",
            request_start_ms: 0,
          },
        ],
      ]);
    },
    { elementTiming: true }
  );
});

test("an Inbox open whose first attempt answers with no timing ID names no request in its measured mark, only the attempt's start", async () => {
  const answer = Promise.withResolvers<Response>();
  await withAskOpen([answer.promise], async ({ attempts, mark, runFrame, to }) => {
    answer.resolve(Response.json(ASK));
    await to(900);
    expect(attempts()).toBe(1);
    runFrame(1_000);
    runFrame(1_016);
    expect(mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 916,
          element_timing: "unsupported",
          press_to_mark_ms: 916,
          render_bound_ms: 16,
          render_source: "frame_bound",
          request_start_ms: 0,
        },
      ],
    ]);
  });
});
