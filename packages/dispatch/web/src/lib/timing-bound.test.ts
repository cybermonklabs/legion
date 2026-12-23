import { expect, jest, type Mock, test } from "bun:test";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { mockFirstScreen } from "../__tests__/first-screen-timing";
import { type InboxOpenTiming, useInboxOpenTiming } from "../features/inbox/inbox-open-timing";
import type * as BrowserTimings from "./browser-timings";
import { identifyBrowserUser, startBrowserVisit, timeInboxRead } from "./browser-timings";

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
