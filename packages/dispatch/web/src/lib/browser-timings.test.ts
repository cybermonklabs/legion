import { expect, jest, type Mock, spyOn, test } from "bun:test";
import type { RumEvent } from "@datadog/browser-rum-slim";
import type { AgentStreamFrame } from "@legion/contracts";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { act } from "@testing-library/react";
import { createElement, Fragment } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../__tests__/act-warnings";
import { displayTree } from "../__tests__/display-trees";
import { elementPaint, mockFirstScreen, spyOnTimingMarks } from "../__tests__/first-screen-timing";
import { nextFrame } from "../__tests__/frames";
import { renderWithQueries } from "../__tests__/query-provider";
import { createApiClient } from "../api/client";
import type { Ask } from "../api/types";
import { InboxOpenTextBox } from "../components/InboxOpenTextBox";
import { AskCompletionCard } from "../features/ask-body/AskCompletionCard";
import { moveTheBox } from "../features/doc/readers-place";
import { MarkdownBody } from "../features/refs/MarkdownBody";
import * as markdownEngine from "../features/refs/markdown-engine";
import { buildIssuePath } from "../features/refs/page-routes";
import { WHOLE_TEXT } from "../features/refs/task-comments";
import { BrowserDraws, type Draw } from "./browser-timing-draws";
import type * as BrowserTimings from "./browser-timings";
import {
  beginNamedPress,
  identifyBrowserUser,
  recordSendPress,
  registerNamedWrite,
  startBrowserVisit,
  trackLiveDisplay,
} from "./browser-timings";
import {
  INBOX_OPEN_LATER_ATTRIBUTE,
  inboxOpenEnd,
  inboxOpenIdentifier,
  inboxOpenPrefix,
} from "./inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "./inbox-open-paint";
import { waitForInboxOpen } from "./inbox-open-watch";
import * as rum from "./rum";
import { readRumConfig, scrubRumEvent } from "./rum";
import {
  displayTiming,
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_OPEN_NAMING_ATTRIBUTE,
} from "./timing-contract";

const stamp = {
  publishedAt: 1_800_000_000_000,
  receivedAt: 41,
  relayedAt: 1_800_000_000_003,
  roundTripMs: 1.5,
};

test("display timing uses the server delta, half the RTT and the browser's own clock", () => {
  expect(displayTiming(stamp, 63)).toEqual({
    arrival_to_draw_ms: 22,
    duration_ms: 25.75,
    published_at_ms: stamp.publishedAt,
    relayed_at_ms: stamp.relayedAt,
    round_trip_ms: 1.5,
  });
});

test("missing stamps and invalid skew never become a numeric display sample", () => {
  expect(displayTiming({ ...stamp, publishedAt: undefined, relayedAt: undefined }, 63)).toEqual({
    reason: "missing_publish",
  });
  expect(displayTiming({ ...stamp, relayedAt: undefined }, 63)).toEqual({
    reason: "missing_relay",
  });
  expect(displayTiming({ ...stamp, roundTripMs: undefined }, 63)).toEqual({
    reason: "missing_rtt",
  });
  expect(displayTiming({ ...stamp, relayedAt: stamp.publishedAt - 1 }, 63)).toEqual({
    reason: "invalid_timing",
  });
  expect(displayTiming({ ...stamp, roundTripMs: Infinity }, 63)).toEqual({
    reason: "invalid_timing",
  });
  expect(displayTiming(stamp, stamp.receivedAt)).toEqual({ reason: "invalid_timing" });
});

test("the dashboard refuses missing and non-local RUM forwards", () => {
  const script = document.createElement("script");
  script.type = "application/json";
  const config = { applicationId: "app", clientToken: "test", env: "test", site: "datadoghq.com" };
  for (const proxy of [
    undefined,
    "//intake.example/rum",
    "https://intake.example/rum",
    "/\\intake.example/rum",
  ]) {
    script.textContent = JSON.stringify({ ...config, proxy });
    expect(readRumConfig(script)).toBeUndefined();
  }
  script.textContent = JSON.stringify({ ...config, proxy: "/rum" });
  expect(readRumConfig(script)).toEqual({ ...config, proxy: "/rum" });
});

function resourceContext(startTime: number): Parameters<typeof scrubRumEvent>[2] {
  return { performanceEntry: { startTime } } as Parameters<typeof scrubRumEvent>[2];
}

test("the RUM callback drops errors whole and strips credentials, queries and fragments from nested URLs", () => {
  const url = "https://someone:password@example.test/asset?secret=x#private";
  const view = { referrer: url, url };
  const clean = "https://example.test/asset";
  const scripts = [{ invoker: "callback details", source_url: url }];
  const lcp = { resource_url: url };
  const resource = { url };
  const websocket = {
    close_reason: "private",
    requested_protocols: ["private"],
    url: "wss://example.test/ws?q=f#secret",
  };
  for (const event of [
    { type: "view", view: { ...view, performance: { lcp } } },
    { resource, type: "resource", view },
    { long_task: { scripts }, type: "long_task", view },
    { type: "vital", view, vital: { type: "websocket", websocket } },
  ]) {
    expect(scrubRumEvent(event as unknown as RumEvent, 0, resourceContext(0))).toBeTrue();
    expect(event.view).toMatchObject({ referrer: clean, url: clean });
  }
  expect(lcp.resource_url).toBe(clean);
  expect(resource.url).toBe(clean);
  expect(scripts).toEqual([{ invoker: "", source_url: clean }]);
  expect(websocket).toEqual({
    close_reason: "",
    requested_protocols: [],
    url: "wss://example.test/ws",
  });
  expect(scrubRumEvent({ type: "error" } as RumEvent, 0, resourceContext(0))).toBeFalse();
});

test.each([
  "previous answer in the form",
  "completion present before the request",
  "wrong ask in the response",
  "wrong ask in the DOM",
  "different timestamp for the same ask",
  "matching completion outside Conversation",
  "new completion after editing an answer",
])("a named answer joins only the fresh completion (%s)", async (other) => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOnTimingMarks();
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  const originalURL = location.href;
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const main = document.createElement("main");
  main.id = "main-content";
  const conversation = document.createElement("section");
  conversation.id = "issue-conversation-panel";
  const margin = document.createElement("aside");
  main.append(conversation, margin);
  document.body.append(main);
  const id = "00000000-0000-4000-8000-000000000021";
  const otherId = "00000000-0000-4000-8000-000000000022";
  const at = "2026-09-10T00:01:00Z";
  const form = document.createElement("form");
  form.dataset.askAnswerForm = id;
  if (other === "previous answer in the form") form.dataset.askAnswerAt = at;
  if (other === "new completion after editing an answer") {
    form.dataset.askAnswerAt = "2026-09-10T00:00:00Z";
  }
  const button = document.createElement("button");
  form.append(button);
  conversation.append(form);
  const result = document.createElement("p");
  result.dataset.askAnswerAt =
    other === "different timestamp for the same ask" ? "2026-09-10T00:01:00.000Z" : at;
  result.dataset.askAnswerResult = other === "wrong ask in the DOM" ? otherId : id;
  result.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
  const baseline = other === "completion present before the request" ? result.cloneNode() : null;
  if (baseline !== null) conversation.append(baseline);
  const issueKey = "EXAMPLE-1";
  const path = buildIssuePath({ key: issueKey, kind: "conversation" });
  const answer = Promise.withResolvers<Response>();
  const client = createApiClient((_path, init) => {
    expect(new Headers(init?.headers).get(DISPATCH_TIMING_HEADER)).toBe("1");
    return answer.promise;
  });
  try {
    history.replaceState(null, "", path);
    startBrowserVisit(path, "/issues/:key/*", "issue", issueKey);
    registerNamedWrite(
      "answer",
      beginNamedPress(
        "dispatch.issue.answer",
        { isTrusted: true, target: button, timeStamp: performance.now() - 1, type: "click" },
        issueKey
      )
    );
    const pending = client.answerAsk(
      id,
      { expected_edited_at: null, selected: [], text: "Fixture" },
      { key: "answer" }
    );
    if (baseline !== null) conversation.removeChild(baseline);
    const host = other === "matching completion outside Conversation" ? margin : conversation;
    host.append(result);
    for (let frame = 0; frame < 4; frame++) await nextFrame();
    answer.resolve(
      Response.json(
        {
          answer: { at },
          id: other === "wrong ask in the response" ? otherId : id,
          state: "answered",
        },
        { headers: { [DISPATCH_TIMING_ID_HEADER]: "6b8adbc8-9422-4055-9250-4d858c646d17" } }
      )
    );
    await pending;
    for (let frame = 0; frame < 4; frame++) await nextFrame();
    if (other === "new completion after editing an answer") {
      expect(mark).toHaveBeenCalledTimes(1);
      expect(mark).toHaveBeenCalledWith(
        "dispatch.issue.answer",
        expect.objectContaining({ request_id: "6b8adbc8-9422-4055-9250-4d858c646d17" })
      );
    } else {
      expect(mark).not.toHaveBeenCalled();
    }
  } finally {
    identifyBrowserUser(undefined);
    main.remove();
    history.replaceState(null, "", originalURL);
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    startView.mockRestore();
    reset.mockRestore();
    mark.mockRestore();
    tracking.mockRestore();
  }
});

const commentCases = (
  [
    ["issue page", "", "main"],
    ["artifact margin", "/artifacts/notes-md", "desktop"],
    ["Spec margin", "/spec", "desktop"],
    ["phone Review sheet", "/artifacts/notes-md", "review"],
    ["phone Thread dialog", "/artifacts/notes-md", "thread"],
  ] as const
).flatMap(
  ([surface, suffix, place]) =>
    [
      [surface, "response-first", suffix, place],
      [surface, "live-first", suffix, place],
    ] as const
);

test.each(commentCases)("a named comment joins in %s (%s)", async (_, order, suffix, place) => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOnTimingMarks();
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  const originalURL = location.href;
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const main = document.createElement("main");
  main.id = "main-content";
  const margin = document.createElement("aside");
  margin.dataset.marginSheet = "";
  margin.style.position = "fixed";
  margin.style.overflowY = "auto";
  const phone = place === "review" || place === "thread";
  margin.getBoundingClientRect = () => new DOMRect(0, phone ? 200 : 0, 100, 100);
  document.body.append(main, margin);
  const dialog = document.createElement("section");
  dialog.setAttribute("role", "dialog");
  dialog.style.position = "fixed";
  const scroller = document.createElement("div");
  scroller.style.overflowY = "auto";
  scroller.getBoundingClientRect = () => new DOMRect(0, 50, 100, 100);
  if (place === "thread") {
    dialog.append(scroller);
    margin.append(dialog);
  }
  const surface = place === "thread" ? scroller : place === "main" ? main : margin;
  const top = place === "review" ? 225 : 75;
  const button = document.createElement("button");
  surface.append(button);
  const draw = (id: string, at = top) => {
    const row = document.createElement("p");
    row.dataset.issueCommentResult = id;
    row.getBoundingClientRect = () => new DOMRect(0, at, 20, 20);
    surface.append(row);
    return row;
  };
  const frames = async () => {
    for (let frame = 0; frame < 4; frame++) await nextFrame();
  };
  const issueKey = "EXAMPLE-1";
  const path = `/issues/${issueKey}${suffix}`;
  const id = "00000000-0000-4000-8000-000000000021";
  const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
  try {
    history.replaceState(null, "", path);
    startBrowserVisit(path, "/issues/:key/*", "issue", issueKey);
    registerNamedWrite(
      "comment",
      beginNamedPress(
        "dispatch.issue.comment",
        { isTrusted: true, target: button, timeStamp: performance.now() - 1, type: "click" },
        issueKey
      )
    );
    const answer = Promise.withResolvers<Response>();
    const pending = createApiClient(() => answer.promise).createComment(
      issueKey,
      { body: "Fixture" },
      { key: "comment" }
    );
    const response = Response.json(
      { id },
      { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId }, status: 201 }
    );
    const liveFirst = order === "live-first";
    if (!liveFirst) {
      answer.resolve(response);
      await pending;
    }
    draw("00000000-0000-4000-8000-000000000022");
    await frames();
    expect(mark).not.toHaveBeenCalled();
    if (phone) {
      const clipped = draw(id, 175);
      await frames();
      expect(mark).not.toHaveBeenCalled();
      clipped.remove();
    }
    draw(id);
    await frames();
    if (liveFirst) {
      expect(mark).not.toHaveBeenCalled();
      answer.resolve(response);
      await pending;
      await frames();
    }
    expect(mark).toHaveBeenCalledTimes(1);
    expect(mark).toHaveBeenCalledWith(
      "dispatch.issue.comment",
      expect.objectContaining({
        render_source: "frame_bound",
        request_id: timingId,
        request_route: "/api/v1/issues/{key}/comments",
      })
    );
  } finally {
    identifyBrowserUser(undefined);
    main.remove();
    margin.remove();
    history.replaceState(null, "", originalURL);
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    startView.mockRestore();
    reset.mockRestore();
    mark.mockRestore();
    tracking.mockRestore();
  }
});

test.each([
  ["left", "shared:reply", "shared:reply"],
  ["right", "shared:reply", "shared:reply"],
  ["background", "shared:reply", "shared:reply"],
  ["right", "dispatch:reply", "stream:dispatch:reply"],
  ["right", "stream:reply", "stream:stream:reply"],
] as const)(
  "the %s pane's Send and %s reply are timed only in their own visible session",
  async (pane, nativeId, renderedId) => {
    const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
    const mark = spyOnTimingMarks();
    const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
    const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
    const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    const originalURL = location.href;
    const main = document.createElement("main");
    main.id = "main-content";
    const sessions = { left: "left-session", right: "omp:right+session", background: "sleeping" };
    const livePane = (session: string, front: boolean) => {
      const root = document.createElement("section");
      root.dataset.front = String(front);
      root.dataset.sessionId = session;
      if (!front) root.setAttribute("aria-hidden", "true");
      main.append(root);
      return root;
    };
    const panes = {
      left: livePane(sessions.left, true),
      right: livePane(sessions.right, true),
      background: livePane(sessions.background, false),
    };
    const root = panes[pane];
    const other = pane === "left" ? panes.right : panes.left;
    const button = document.createElement("button");
    root.append(button);
    document.body.append(main);
    const draw = (host: Element, id: string, role: "assistant" | "user") => {
      const row = document.createElement("div");
      row.dataset.agentTurn = role;
      row.dataset.messageId = id;
      const text = document.createElement("p");
      text.setAttribute("elementtiming", "agent-live-content");
      text.textContent = "Result";
      text.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
      row.append(text);
      host.append(row);
    };
    const frames = async () => {
      for (const _ of [0, 1, 2, 3]) await nextFrame();
    };
    const shown = pane !== "background";
    const session = sessions[pane];
    const pattern = "/agents/:sessionId/live";
    const path = `/agents/${sessions.left}/live`;
    const messageId = "00000000-0000-4000-8000-000000000041";
    const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
    const tracker = trackLiveDisplay(session);
    const roundTrip = {
      latest: () => 2,
      waitForFirst: () => {
        throw new Error("A known round trip must not wait");
      },
    };
    try {
      history.replaceState(null, "", path);
      startBrowserVisit(path, pattern, "live", undefined);
      const press = {
        isTrusted: true,
        target: button,
        timeStamp: performance.now() - 1,
        type: "click",
      };
      recordSendPress(session, "pane-send", press.timeStamp);
      registerNamedWrite("pane-send", beginNamedPress("dispatch.agent-live.send", press));
      await createApiClient(async () =>
        Response.json(
          { id: messageId },
          { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId }, status: 201 }
        )
      ).createAgentMessage(
        session,
        { body: "Not telemetry", delivery: "steer" },
        { key: "pane-send" }
      );
      expect(mark).toHaveBeenCalledTimes(shown ? 1 : 0);
      if (shown) {
        expect(mark).toHaveBeenLastCalledWith("dispatch.send", {
          duration_ms: expect.any(Number),
          message_id: messageId,
          request_attempts: 1,
          send_view: pattern,
        });
      }
      draw(other, `dispatch:${messageId}`, "user");
      await frames();
      expect(mark).toHaveBeenCalledTimes(shown ? 1 : 0);
      draw(root, `dispatch:${messageId}`, "user");
      await frames();
      expect(mark).toHaveBeenCalledTimes(shown ? 2 : 0);
      if (shown) {
        expect(mark).toHaveBeenLastCalledWith(
          "dispatch.agent-live.send",
          expect.objectContaining({
            request_id: timingId,
            request_route: "/api/v1/agents/{session_id}/messages",
          })
        );
      }

      mark.mockClear();
      if (tracker === undefined) throw new Error("Expected live display tracking");
      const reply: AgentStreamFrame = {
        kind: "message",
        message: {
          at: 1,
          id: nativeId,
          parts: [{ text: "Reply", type: "text" }],
          role: "assistant",
          streaming: false,
        },
        publishedAt: stamp.publishedAt,
        relayedAt: stamp.relayedAt,
        seq: 1,
        v: 1,
      };
      draw(other, renderedId, "assistant");
      tracker.observe(reply, performance.now() - 1, roundTrip);
      await frames();
      expect(mark).not.toHaveBeenCalled();
      draw(root, renderedId, "assistant");
      await frames();
      expect(mark).toHaveBeenCalledTimes(shown ? 1 : 0);
      if (shown) {
        expect(mark).toHaveBeenLastCalledWith(
          "dispatch.display",
          expect.objectContaining({
            arrival_to_draw_ms: expect.any(Number),
            duration_ms: expect.any(Number),
            published_at_ms: stamp.publishedAt,
            relayed_at_ms: stamp.relayedAt,
            render_source: "frame_bound",
            round_trip_ms: 2,
          })
        );
      }

      const pending = { ...reply, message: { ...reply.message, id: "pending:reply" }, seq: 2 };
      tracker.observe(pending, performance.now() - 1, roundTrip);
      root.dataset.front = "false";
      root.setAttribute("aria-hidden", "true");
      draw(root, pending.message.id, "assistant");
      await frames();
      expect(mark).toHaveBeenCalledTimes(shown ? 1 : 0);
      root.dataset.front = "true";
      root.removeAttribute("aria-hidden");
      tracker.observe(pending, performance.now() - 1, roundTrip);
      await frames();
      expect(mark).toHaveBeenCalledTimes(shown ? 1 : 0);
    } finally {
      tracker?.cancelDraws();
      identifyBrowserUser(undefined);
      main.remove();
      history.replaceState(null, "", originalURL);
      if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
      else Object.defineProperty(document, "hidden", hidden);
      startView.mockRestore();
      reset.mockRestore();
      mark.mockRestore();
      tracking.mockRestore();
    }
  }
);

let nativeOpenCase = 0;

const PREFIX = inboxOpenPrefix("1", "row-1");
const OPEN_RESULT = '#inbox-pane [data-inbox-thread="row-1"]';
const NO_READ = () => false;

function tag(part: string): string {
  return inboxOpenIdentifier(PREFIX, part);
}

function paintedOutOfView(element: Element, renderTime: number, paintTime?: number) {
  return Object.assign(elementPaint(element, renderTime, paintTime), {
    intersectionRect: new DOMRect(0, 0, 0, 0),
  });
}

async function mutationsDelivered(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  queueMicrotask(resolve);
  await promise;
  await Promise.resolve();
}

function heldClock(now: Mock<() => number>): (at: number, reads?: number) => void {
  let clock = 0;
  return (at, reads = at) => {
    now.mockReturnValue(reads);
    jest.advanceTimersByTime(at - clock);
    clock = at;
  };
}

async function withNativeInboxOpen(
  body: (page: {
    timings: typeof BrowserTimings;
    screen: ReturnType<typeof mockFirstScreen>;
    press: BrowserTimings.NamedInboxPress;
    result: HTMLElement;
    content: HTMLElement;
    pane: HTMLElement;
    to: (at: number, reads?: number) => void;
    frame: (at: number) => void;
  }) => void | Promise<void>,
  support: { readonly entries: unknown } = { entries: ["element"] },
  armedAt = 100
) {
  const timings: typeof BrowserTimings = await import(
    `./browser-timings.ts?native-inbox-${nativeOpenCase++}`
  );
  const main = document.createElement("main");
  main.id = "main-content";
  const pane = document.createElement("section");
  pane.id = "inbox-pane";
  const result = document.createElement("div");
  result.dataset.inboxThread = "row-1";
  const content = document.createElement("p");
  content.textContent = "The selected thread's completed content";
  content.setAttribute("elementtiming", tag("root"));
  content.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
  result.append(content);
  pane.append(result);
  main.append(pane);
  for (const element of [result, content]) {
    element.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
  }
  const screen = mockFirstScreen(main);
  const to = heldClock(screen.now);
  const release = timings.holdFirstScreenWithoutContent("inbox");
  try {
    screen.observe("/", timings.observeBrowserTimings);
    Object.defineProperty(PerformanceObserver, "supportedEntryTypes", {
      configurable: true,
      value: support.entries,
    });
    timings.startBrowserVisit("/", "/", "inbox", undefined);
    to(armedAt);
    const press = timings.beginNamedPress("dispatch.inbox.open", {
      isTrusted: true,
      target: result,
      timeStamp: 100,
      type: "click",
    });
    if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
    timings.armInboxOpenBound(
      press,
      () => true,
      () => undefined
    );
    to(200);
    await body({
      content,
      frame: (at) => {
        to(at);
        screen.runFrame(at);
      },
      pane,
      press,
      result,
      screen,
      timings,
      to,
    });
  } finally {
    release();
    timings.identifyBrowserUser(undefined);
    screen.restore();
  }
}

test.each([
  ["thread", '[data-inbox-thread="row-1"]'],
  ["ask card", '[data-ask-card="row-1"]'],
  ["placed ask", '[data-ask-record="row-1"]'],
  ["approval question", '[data-inbox-approval-question="row-1"]'],
] as const)(
  "an Inbox open accepts the %s's painted text descendant before an estimate",
  async (_, target) => {
    await withNativeInboxOpen(({ timings, press, result, content, screen, to }) => {
      result.removeAttribute("data-inbox-thread");
      const attribute = target.slice(1, target.indexOf("="));
      result.setAttribute(attribute, "row-1");
      timings.drawInboxOpenResult(press, `#inbox-pane ${target}`, () => true, NO_READ, PREFIX);
      to(250);
      screen.emit([elementPaint(content, 240)]);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 140,
            element_timing: "supported",
            press_to_mark_ms: 150,
            render_source: "element",
          },
        ],
      ]);
    });
  }
);

test("an Inbox open waits past its frame estimate for native content paint and keeps the estimate diagnostic", async () => {
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    expect(screen.mark).not.toHaveBeenCalled();
    to(400);
    screen.emit([elementPaint(content, 300)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 200,
          element_timing: "supported",
          estimate_ms: 132,
          press_to_mark_ms: 300,
          render_source: "element",
        },
      ],
    ]);
    to(2_000);
    expect(screen.mark).toHaveBeenCalledTimes(1);
  });
});

test("an Inbox open takes a native paint the browser made but had not delivered when its estimate timer fires", async () => {
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    screen.queue([elementPaint(content, 300)]);
    to(1_231);
    expect(screen.mark).not.toHaveBeenCalled();
    to(1_232);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 200,
          element_timing: "supported",
          estimate_ms: 132,
          press_to_mark_ms: 1_132,
          render_source: "element",
        },
      ],
    ]);
  });
});

test.each([
  {
    wrong: "outside the result",
    entry: { check: "outside_result", id: "root", render_ms: 140 },
    incomplete: "no_body",
    targets: 0,
    unpainted: [],
    bound: { hold: "no_body", ms: 1_182 },
  },
  {
    wrong: "previous selection",
    entry: { check: "other_identifier", id: "other-open", render_ms: 140 },
    incomplete: "body_without_target",
    targets: 1,
    unpainted: ["other-open"],
    bound: { hold: "body_without_target", ms: 1_182 },
  },
  {
    wrong: "no elementtiming",
    entry: { check: "other_identifier", id: "", render_ms: 140 },
    incomplete: "body_without_target",
    targets: 0,
    unpainted: [],
    bound: { hold: "body_without_target", ms: 1_182 },
  },
  {
    wrong: "previous identifier",
    entry: { check: "identifier_changed", id: "root", render_ms: 140 },
    incomplete: "body_without_target",
    targets: 0,
    unpainted: [],
    bound: { hold: "body_without_target", ms: 1_182 },
  },
  {
    wrong: "future paint",
    entry: { check: "after_now", id: "root", render_ms: 400 },
    incomplete: "target_unpainted",
    targets: 1,
    unpainted: ["root"],
    bound: { hold: "target_unpainted", ms: 166 },
  },
  {
    wrong: "detached content",
    entry: { check: "no_element", id: "root", render_ms: 140 },
    incomplete: "no_body",
    targets: 0,
    unpainted: [],
    bound: { hold: "no_body", ms: 1_182 },
  },
  {
    wrong: "no render time",
    entry: { check: "no_render_time", id: "root" },
    incomplete: "target_unpainted",
    targets: 1,
    unpainted: ["root"],
    bound: { hold: "target_unpainted", ms: 166 },
  },
] as const)(
  "an Inbox open rejects $wrong as native content, bounds its missing-entry wait and names the entry's check",
  async ({ wrong, entry: rejected, incomplete, targets, unpainted, bound }) => {
    await withNativeInboxOpen(({ timings, press, content, result, pane, screen, frame, to }) => {
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      if (wrong === "outside the result") pane.append(content);
      if (wrong === "no elementtiming") content.removeAttribute("elementtiming");
      if (wrong === "previous selection") {
        content.setAttribute(
          "elementtiming",
          inboxOpenIdentifier(inboxOpenPrefix("0", "row-1"), "root")
        );
      }
      const entry = elementPaint(
        content,
        wrong === "future paint" ? 500 : wrong === "no render time" ? Number.NaN : 240
      );
      if (wrong === "previous identifier") content.setAttribute("elementtiming", "next-selection");
      if (wrong === "detached content") content.remove();
      to(250);
      screen.emit([entry]);
      expect(screen.mark).not.toHaveBeenCalled();
      frame(266);
      frame(282);
      expect(screen.mark).not.toHaveBeenCalled();
      to(1_281);
      expect(screen.mark).not.toHaveBeenCalled();
      to(1_282);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 182,
            element_timing: "supported",
            missed_paint: {
              changes: [],
              checked_ms: 1_182,
              checks: { [rejected.check]: 1 },
              commit_ms: 100,
              entries: [rejected],
              incomplete,
              layout_changes: 0,
              lower_bound: { ...bound, kept_view: false },
              targets,
              unpainted,
            },
            press_to_mark_ms: 1_182,
            render_bound_ms: 16,
            render_source: "frame_bound",
          },
        ],
      ]);
      result.append(content);
      to(1_300);
      screen.emit([elementPaint(content, 1_290)]);
      expect(screen.mark).toHaveBeenCalledTimes(1);
    });
  }
);

test("an Inbox open's native mark names no missed paint, though the watch turned an entry away", async () => {
  await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
    const stray = document.createElement("p");
    stray.textContent = "A paragraph of the pane outside the result";
    stray.setAttribute("elementtiming", tag("stray"));
    pane.append(stray);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(250);
    screen.emit([elementPaint(stray, 180)]);
    to(400);
    screen.emit([elementPaint(content, 300)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 200,
          element_timing: "supported",
          estimate_ms: 132,
          press_to_mark_ms: 300,
          render_source: "element",
        },
      ],
    ]);
  });
});

test("an Inbox open's missed-paint record keeps at most twenty entries and counts every entry by its check", async () => {
  await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
    const list = document.createElement("span");
    list.setAttribute("elementtiming", "inbox-content");
    list.getBoundingClientRect = () => new DOMRect(0, 50, 200, 20);
    result.append(list);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(250);
    screen.emit([
      ...Array.from({ length: 25 }, (_, index) => paintedOutOfView(content, 101 + index)),
      ...Array.from({ length: 5 }, () => elementPaint(list, 240)),
    ]);
    frame(266);
    frame(282);
    to(1_282);
    const context = screen.mark.mock.calls[0]?.[1] as { missed_paint?: Record<string, unknown> };
    const record = context.missed_paint as {
      entries: { check: string; id: string; render_ms: number }[];
    };
    expect(record.entries.map(({ render_ms }) => render_ms)).toEqual([
      1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25,
    ]);
    expect(new Set(record.entries.map(({ check, id }) => `${id} ${check}`))).toEqual(
      new Set(["root not_visible"])
    );
    expect(context.missed_paint).toMatchObject({
      checks: { not_visible: 25, other_identifier: 5 },
      entries_more: 10,
    });
  });
});

test.each([
  { label: "empty array", platform: [] },
  { label: "resource-only array", platform: ["resource"] },
])(
  "an Inbox open records platform support unsupported from $label without waiting for an entry",
  async ({ platform }) => {
    await withNativeInboxOpen(
      ({ timings, press, screen, frame }) => {
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
        frame(216);
        frame(232);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 132,
              element_timing: "unsupported",
              press_to_mark_ms: 132,
              render_bound_ms: 16,
              render_source: "frame_bound",
            },
          ],
        ]);
      },
      { entries: platform }
    );
  }
);

test.each([
  { label: "undefined", platform: undefined },
  { label: "string", platform: "element" },
  { label: "non-string array", platform: [false] },
])(
  "an Inbox open records platform support unknown from $label without waiting for an entry, with its missed paint and lower bound",
  async ({ platform }) => {
    await withNativeInboxOpen(
      ({ timings, press, screen, frame }) => {
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
        frame(216);
        frame(232);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 132,
              element_timing: "unknown",
              missed_paint: {
                changes: [],
                checked_ms: 132,
                checks: {},
                commit_ms: 100,
                entries: [],
                incomplete: "target_unpainted",
                layout_changes: 0,
                lower_bound: { hold: "target_unpainted", kept_view: false, ms: 116 },
                targets: 1,
                unpainted: ["root"],
              },
              press_to_mark_ms: 132,
              render_bound_ms: 16,
              render_source: "frame_bound",
            },
          ],
        ]);
      },
      { entries: platform }
    );
  }
);

test("an Inbox open whose missed-paint record throws where support is unknown still ends at its estimate, and reports the failure", async () => {
  await withNativeInboxOpen(
    ({ timings, press, screen, frame }) => {
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      const counted = Object.getOwnPropertyDescriptor(BrowserDraws.prototype, "layoutChanges");
      Object.defineProperty(BrowserDraws.prototype, "layoutChanges", {
        configurable: true,
        get() {
          throw new Error("the record's count failed");
        },
      });
      try {
        expect(() => frame(232)).toThrow("the record's count failed");
      } finally {
        if (counted !== undefined) {
          Object.defineProperty(BrowserDraws.prototype, "layoutChanges", counted);
        }
      }
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 132,
            element_timing: "unknown",
            press_to_mark_ms: 132,
            render_bound_ms: 16,
            render_source: "frame_bound",
          },
        ],
      ]);
    },
    { entries: undefined }
  );
});

test.each([
  {
    abandoned: "a press of another row",
    pressToMark: 1_132,
    checks: { not_current: 1 },
    received: [{ check: "not_current", id: "root", render_ms: 200 }],
    left: { holding: false },
  },
  {
    abandoned: "a hidden tab",
    pressToMark: 1_132,
    checks: { not_current: 1 },
    received: [{ check: "not_current", id: "root", render_ms: 200 }],
    left: { holding: false },
  },
  {
    abandoned: "a navigation",
    pressToMark: 132,
    checks: {},
    received: [],
    pressView: "/",
    left: { holding: false },
  },
  { abandoned: "its read given up", pressToMark: 132, checks: {}, received: [] },
] as const)(
  "an Inbox open ended by $abandoned while awaiting its native paint ends at its estimate with its missed paint, which names it left only once it is no longer current",
  async ({ abandoned, pressToMark, checks, received, ...view }) => {
    await withNativeInboxOpen(({ timings, press, screen, content, frame, to }) => {
      let current = true;
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => current, NO_READ, PREFIX);
      frame(216);
      frame(232);
      expect(screen.mark).not.toHaveBeenCalled();
      if (abandoned === "a press of another row") current = false;
      if (abandoned === "a hidden tab") {
        Object.defineProperty(document, "hidden", { configurable: true, value: true });
        document.dispatchEvent(new Event("visibilitychange"));
      }
      if (abandoned === "a navigation") {
        history.replaceState(null, "", "/settings");
        timings.startBrowserVisit("/settings", "/settings", undefined, undefined);
      }
      if (abandoned === "its read given up") timings.dropNamedPress(press);
      to(400);
      screen.emit([elementPaint(content, 300)]);
      to(1_232);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 132,
            element_timing: "supported",
            missed_paint: {
              changes: [],
              checked_ms: 132,
              checks,
              commit_ms: 100,
              entries: received,
              incomplete: "target_unpainted",
              layout_changes: 0,
              ...("left" in view ? { left: view.left } : {}),
              lower_bound: { hold: "target_unpainted", kept_view: false, ms: 116 },
              targets: 1,
              unpainted: ["root"],
            },
            press_to_mark_ms: pressToMark,
            ...("pressView" in view ? { press_view: view.pressView } : {}),
            render_bound_ms: 16,
            render_source: "frame_bound",
          },
        ],
      ]);
      to(20_000);
      expect(screen.mark).toHaveBeenCalledTimes(1);
    });
  }
);

test.each([
  { ended: "a press of another row", pressToMark: 1_132, left: { holding: true } },
  { ended: "its read given up", pressToMark: 416 },
] as const)(
  "an Inbox open ended by $ended while its result draws again after its frame estimate ends at that estimate, bounded below by the hold still holding, and names it left with that hold only where the reader left it",
  async ({ ended, pressToMark, ...reason }) => {
    await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
      let current = true;
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => current, NO_READ, PREFIX);
      frame(216);
      frame(232);
      to(500);
      result.append(pendingReply());
      await mutationsDelivered();
      frame(516);
      if (ended === "a press of another row") current = false;
      else timings.dropNamedPress(press);
      to(1_232);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 132,
            element_timing: "supported",
            missed_paint: {
              changes: [],
              checked_ms: 416,
              checks: {},
              commit_ms: 100,
              entries: [],
              incomplete: "pending_markdown",
              layout_changes: 1,
              ...reason,
              lower_bound: { hold: "pending_markdown", kept_view: true, ms: pressToMark },
              targets: 1,
              unpainted: ["root"],
            },
            press_to_mark_ms: pressToMark,
            render_bound_ms: 16,
            render_source: "frame_bound",
          },
        ],
      ]);
      to(20_000);
      expect(screen.mark).toHaveBeenCalledTimes(1);
    });
  }
);

test("an Inbox open left while its result draws again after its frame estimate has a lower bound no lower than staying would have taken by then", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    let current = true;
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => current, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(500);
    result.append(pendingReply());
    await mutationsDelivered();
    frame(516);
    to(1_231);
    expect(screen.mark).not.toHaveBeenCalled();
    current = false;
    to(1_232);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const context = screen.mark.mock.calls[0]?.[1] as {
      missed_paint?: { lower_bound?: { hold: string; kept_view: boolean; ms: number } };
    };
    expect(context.missed_paint?.lower_bound).toMatchObject({
      hold: "pending_markdown",
      kept_view: true,
    });
    expect(context.missed_paint?.lower_bound?.ms).toBeGreaterThanOrEqual(1_131);
  });
});

test("an Inbox result estimated just before the press bound remains a missing observation, not a late-content bound", async () => {
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    to(14_900);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(14_916);
    frame(14_932);
    to(15_100);
    expect(screen.mark).not.toHaveBeenCalled();
    to(15_300);
    screen.emit([elementPaint(content, 15_200)]);
    expect(screen.mark).not.toHaveBeenCalled();
    to(15_932);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 14_832,
          element_timing: "supported",
          missed_paint: {
            changes: [],
            checked_ms: 15_832,
            checks: { past_bound: 1 },
            commit_ms: 14_800,
            entries: [{ check: "past_bound", id: "root", render_ms: 15_100 }],
            incomplete: "target_unpainted",
            layout_changes: 0,
            lower_bound: { hold: "target_unpainted", kept_view: false, ms: 14_816 },
            targets: 1,
            unpainted: ["root"],
          },
          press_to_mark_ms: 15_832,
          render_bound_ms: 16,
          render_source: "frame_bound",
        },
      ],
    ]);
  });
});

test.each([
  { entries: ["element"], want: "supported" },
  { entries: [], want: "unsupported" },
  { entries: undefined, want: "unknown" },
])(
  "an over-bound Inbox open keeps platform support $want without a paint entry",
  async ({ entries, want }) => {
    await withNativeInboxOpen(
      ({ screen, to }) => {
        to(15_100);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              element_timing: want,
              over_bound_ms: 15_000,
              press_to_mark_ms: 15_000,
            },
          ],
        ]);
      },
      { entries }
    );
  }
);

test.each(["visible", "offscreen", "folded"] as const)(
  "an Inbox open waits for every visible result paint, but not an unpainted %s reply",
  async (replyVisibility) => {
    await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
      const reply = document.createElement("p");
      reply.setAttribute("elementtiming", tag("reply"));
      reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
      reply.textContent = "The reply's body";
      reply.getBoundingClientRect = () =>
        new DOMRect(0, replyVisibility === "offscreen" ? window.innerHeight + 100 : 50, 200, 40);
      if (replyVisibility === "folded") reply.hidden = true;
      const control = document.createElement("button");
      control.setAttribute("elementtiming", tag("reply-control"));
      control.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
      control.textContent = "Reply";
      control.getBoundingClientRect = () => new DOMRect(0, 100, 200, 40);
      result.append(reply, control);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      frame(232);
      to(250);
      screen.emit([elementPaint(content, 240)]);
      expect(screen.mark).not.toHaveBeenCalled();
      to(270);
      screen.emit([elementPaint(control, 260)]);
      if (replyVisibility === "visible") {
        expect(screen.mark).not.toHaveBeenCalled();
        to(310);
        screen.emit([elementPaint(reply, 300)]);
      }
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: replyVisibility === "visible" ? 200 : 160,
            element_timing: "supported",
            estimate_ms: 132,
            press_to_mark_ms: replyVisibility === "visible" ? 210 : 170,
            render_source: "element",
          },
        ],
      ]);
    });
  }
);

test.each(["pending", "untagged", "never eligible"] as const)(
  "an Inbox open does not complete from its root while another visible body is %s",
  async (state) => {
    await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
      const reply = document.createElement("div");
      reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
      if (state === "pending") reply.setAttribute("data-markdown-pending", "true");
      reply.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
      const text = document.createElement("p");
      text.textContent = "The reply is still attaching its completed body";
      text.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
      reply.append(text);
      result.append(reply);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      frame(232);
      to(250);
      screen.emit([elementPaint(content, 240)]);
      expect(screen.mark).not.toHaveBeenCalled();
      if (state === "never eligible") {
        to(1_232);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 132,
              element_timing: "supported",
              missed_paint: {
                changes: [],
                checked_ms: 1_132,
                checks: { accepted: 1 },
                commit_ms: 100,
                entries: [{ check: "accepted", id: "root", render_ms: 140 }],
                incomplete: "body_without_target",
                layout_changes: 0,
                lower_bound: { hold: "body_without_target", kept_view: false, ms: 1_132 },
                targets: 1,
                unpainted: [],
              },
              press_to_mark_ms: 1_132,
              render_bound_ms: 16,
              render_source: "frame_bound",
            },
          ],
        ]);
      } else {
        reply.removeAttribute("data-markdown-pending");
        text.setAttribute("elementtiming", tag("reply"));
        to(310);
        screen.emit([elementPaint(text, 300)]);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 200,
              element_timing: "supported",
              ...(state === "pending" ? {} : { estimate_ms: 132 }),
              press_to_mark_ms: 210,
              render_source: "element",
            },
          ],
        ]);
      }
    });
  }
);

test("an Inbox open whose body formats after the second a native paint is waited for takes that body's paint", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
    const reply = document.createElement("div");
    reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
    reply.setAttribute("data-markdown-pending", "true");
    reply.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
    const text = document.createElement("p");
    text.textContent = "The reply's long Markdown formats in the worker";
    text.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
    reply.append(text);
    result.append(reply);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(250);
    screen.emit([elementPaint(content, 240)]);
    to(1_300);
    expect(screen.mark).not.toHaveBeenCalled();
    reply.removeAttribute("data-markdown-pending");
    text.setAttribute("elementtiming", tag("reply"));
    await mutationsDelivered();
    frame(1_316);
    frame(1_332);
    to(1_340);
    screen.emit([elementPaint(text, 1_320)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 1_220,
          element_timing: "supported",
          estimate_ms: 1_232,
          press_to_mark_ms: 1_240,
          render_source: "element",
        },
      ],
    ]);
  });
});

test("an Inbox open whose result draws again after its frame bound waits for the redrawn body's paint", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    const reply = document.createElement("div");
    reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
    reply.setAttribute("data-markdown-pending", "true");
    reply.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
    const text = document.createElement("p");
    text.textContent = "A reply drawn after the bound";
    text.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
    reply.append(text);
    result.append(reply);
    await mutationsDelivered();
    frame(250);
    to(1_300);
    expect(screen.mark).not.toHaveBeenCalled();
    reply.removeAttribute("data-markdown-pending");
    text.setAttribute("elementtiming", tag("reply"));
    to(1_410);
    screen.emit([elementPaint(content, 240), elementPaint(text, 1_390)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 1_290,
          element_timing: "supported",
          estimate_ms: 132,
          press_to_mark_ms: 1_310,
          render_source: "element",
        },
      ],
    ]);
  });
});

test("an Inbox open completed by a change no watch counted ends at its native paint when the estimate timer checks", async () => {
  await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
    let replyTop = 50;
    const reply = document.createElement("div");
    reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
    reply.getBoundingClientRect = () => new DOMRect(0, replyTop, 200, 40);
    const text = document.createElement("p");
    text.textContent = "A reply the pane then lays out of view";
    text.setAttribute("elementtiming", tag("reply"));
    text.getBoundingClientRect = () => new DOMRect(0, replyTop, 200, 40);
    reply.append(text);
    result.append(reply);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(250);
    screen.emit([elementPaint(content, 240)]);
    expect(screen.mark).not.toHaveBeenCalled();
    replyTop = 5_000;
    to(1_232);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 140,
          element_timing: "supported",
          estimate_ms: 132,
          press_to_mark_ms: 1_132,
          render_source: "element",
        },
      ],
    ]);
  });
});

test("an Inbox open whose result is drawn again just before its estimate timer waits a whole wait from that draw", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(700);
    const reply = document.createElement("div");
    reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
    reply.setAttribute("data-markdown-pending", "true");
    reply.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
    const text = document.createElement("p");
    text.textContent = "A reply formatted again";
    text.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
    reply.append(text);
    result.append(reply);
    await mutationsDelivered();
    frame(716);
    to(1_200);
    reply.removeAttribute("data-markdown-pending");
    text.setAttribute("elementtiming", tag("reply"));
    await mutationsDelivered();
    frame(1_216);
    to(1_232);
    expect(screen.mark).not.toHaveBeenCalled();
    to(1_250);
    screen.emit([elementPaint(content, 1_240), elementPaint(text, 1_245)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 1_145,
          element_timing: "supported",
          estimate_ms: 132,
          press_to_mark_ms: 1_150,
          render_source: "element",
        },
      ],
    ]);
  });
});

test("an Inbox open whose result is still incomplete at its bound ends over its bound, not at an estimate", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    result.append(pendingReply());
    await mutationsDelivered();
    frame(250);
    to(15_099);
    expect(screen.mark).not.toHaveBeenCalled();
    to(15_232);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const [name, context] = screen.mark.mock.calls[0] ?? [];
    expect(name).toBe("dispatch.inbox.open");
    expect(context).toMatchObject({ over_bound_ms: 15_000 });
    expect(context).not.toHaveProperty("render_source");
    expect(context).not.toHaveProperty("missed_paint");
  });
});

test("an Inbox open whose bound is armed a fraction of a millisecond after its press ends over its bound no earlier than the bound", async () => {
  await withNativeInboxOpen(
    async ({ screen, to }) => {
      to(15_099.5);
      expect(screen.mark).not.toHaveBeenCalled();
      to(15_101);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const context = screen.mark.mock.calls[0]?.[1];
      expect(context).toMatchObject({ over_bound_ms: 15_000 });
      const pressToMark =
        context !== undefined && "press_to_mark_ms" in context ? context.press_to_mark_ms : 0;
      expect(pressToMark).toBeGreaterThanOrEqual(15_000);
    },
    undefined,
    100.3
  );
});

test("a first screen whose watcher starts a fraction of a millisecond into its load ends over its bound no earlier than the bound", async () => {
  const timings: typeof BrowserTimings = await import(
    `./browser-timings.ts?first-screen-bound-${nativeOpenCase++}`
  );
  const main = document.createElement("main");
  main.id = "main-content";
  const screen = mockFirstScreen(main);
  const to = heldClock(screen.now);
  try {
    to(4_000.3);
    screen.observe("/", timings.observeBrowserTimings);
    timings.startBrowserVisit("/", "/", "inbox", undefined);
    to(14_999.5);
    expect(screen.mark).not.toHaveBeenCalled();
    to(15_001);
    expect(screen.mark.mock.calls).toEqual([["dispatch.first-screen", { over_bound_ms: 15_000 }]]);
  } finally {
    timings.identifyBrowserUser(undefined);
    screen.restore();
  }
});

test("a comment whose bound's timer fires while the clock reads short of the bound ends over its bound only at the bound", async () => {
  const timings: typeof BrowserTimings = await import(
    `./browser-timings.ts?comment-bound-${nativeOpenCase++}`
  );
  const main = document.createElement("main");
  main.id = "main-content";
  const screen = mockFirstScreen(main);
  const to = heldClock(screen.now);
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
    to(15_100, 15_099.5);
    expect(screen.mark).not.toHaveBeenCalled();
    to(15_101);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.issue.comment",
        {
          issue_key: issueKey,
          over_bound_ms: 15_000,
          press_to_mark_ms: 15_001,
          request_pending: true,
          request_route: "/api/v1/issues/{key}/comments",
        },
      ],
    ]);
  } finally {
    timings.identifyBrowserUser(undefined);
    screen.restore();
  }
});

test("an Inbox open armed again after a frame bound ends over its bound when its result is still incomplete there", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    const first = timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    result.append(pendingReply());
    await mutationsDelivered();
    frame(250);
    first?.();
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(266);
    to(15_099);
    expect(screen.mark).not.toHaveBeenCalled();
    to(15_232);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({ over_bound_ms: 15_000 });
  });
});

test("an Inbox open armed again after a frame bound ends over its bound when a frame passes the bound before its timer", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    const first = timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    const reply = pendingReply();
    result.append(reply);
    await mutationsDelivered();
    frame(250);
    first?.();
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(266);
    to(14_800);
    reply.append(document.createTextNode(" still formatting"));
    await mutationsDelivered();
    screen.runFrame(15_150);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({ over_bound_ms: 15_000 });
  });
});

test("an Inbox open armed again after a frame bound whose timer fires while the clock reads short of the bound ends over its bound only at the bound", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    const first = timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    result.append(pendingReply());
    await mutationsDelivered();
    frame(250);
    first?.();
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(266);
    to(15_100, 15_099.5);
    expect(screen.mark).not.toHaveBeenCalled();
    to(15_101);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        { element_timing: "supported", over_bound_ms: 15_000, press_to_mark_ms: 15_001 },
      ],
    ]);
  });
});

test.each([
  {
    stopped: "its result's data turns undefined",
    armedAt: 200,
    stopAt: 500,
    drawsAgain: false,
    estimate: 132,
    commit: 100,
    lower: 116,
    pressToMark: 400,
  },
  {
    stopped: "its inputs change past the bound",
    armedAt: 14_900,
    stopAt: 15_300,
    drawsAgain: true,
    estimate: 14_832,
    commit: 14_800,
    lower: 14_816,
    pressToMark: 15_200,
  },
] as const)(
  "an Inbox open whose watch stops after its frame estimate, as $stopped, ends at that estimate with its missed paint",
  async ({ armedAt, stopAt, drawsAgain, estimate, commit, lower, pressToMark }) => {
    await withNativeInboxOpen(({ timings, press, screen, frame, to }) => {
      to(armedAt);
      const stop = timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(armedAt + 16);
      frame(armedAt + 32);
      to(stopAt);
      expect(screen.mark).not.toHaveBeenCalled();
      stop?.();
      if (drawsAgain) {
        expect(
          timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX)
        ).toBeUndefined();
      }
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: estimate,
            element_timing: "supported",
            missed_paint: {
              changes: [],
              checked_ms: estimate,
              checks: {},
              commit_ms: commit,
              entries: [],
              incomplete: "target_unpainted",
              layout_changes: 0,
              lower_bound: { hold: "target_unpainted", kept_view: false, ms: lower },
              targets: 1,
              unpainted: ["root"],
            },
            press_to_mark_ms: pressToMark,
            render_bound_ms: 16,
            render_source: "frame_bound",
          },
        ],
      ]);
      to(20_000);
      expect(screen.mark).toHaveBeenCalledTimes(1);
    });
  }
);

test("an Inbox open whose frame estimate falls at its bound ends over its bound", async () => {
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    to(14_900);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(14_916);
    content.getBoundingClientRect = () => {
      screen.now.mockReturnValue(15_100);
      return new DOMRect(0, 0, 200, 40);
    };
    frame(15_050);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        { element_timing: "supported", over_bound_ms: 15_000, press_to_mark_ms: 15_000 },
      ],
    ]);
    to(17_000);
    expect(screen.mark).toHaveBeenCalledTimes(1);
  });
});

test("an Inbox open whose watch stops while another of its watches waits past its frame estimate ends at that watch's paint", async () => {
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    to(14_900);
    const stop = timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(14_916);
    frame(14_932);
    to(15_000);
    stop?.();
    to(15_300);
    screen.emit([elementPaint(content, 15_050)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 14_950,
          element_timing: "supported",
          estimate_ms: 14_832,
          press_to_mark_ms: 15_200,
          render_source: "element",
        },
      ],
    ]);
  });
});

test("an Inbox open whose native-wait decision throws while its result draws waits on, and ends over its bound", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    const reply = pendingReply();
    result.append(reply);
    await mutationsDelivered();
    frame(250);
    const read = reply.getBoundingClientRect;
    reply.getBoundingClientRect = () => {
      throw new Error("layout read failed");
    };
    const failures: string[] = [];
    const failed = (event: ErrorEvent) => failures.push(event.message);
    window.addEventListener("error", failed);
    const quiet = quietConsoleError();
    try {
      to(1_300);
    } finally {
      quiet.mockRestore();
      window.removeEventListener("error", failed);
    }
    expect(failures).toEqual(["layout read failed"]);
    reply.getBoundingClientRect = read;
    expect(screen.mark).not.toHaveBeenCalled();
    to(15_232);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({ over_bound_ms: 15_000 });
  });
});

test("an Inbox open whose native-wait decision throws once its result is drawn ends at its estimate with its missed paint and lower bound", async () => {
  await withNativeInboxOpen(async ({ timings, press, content, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    const read = content.getBoundingClientRect;
    content.getBoundingClientRect = () => {
      throw new Error("layout read failed");
    };
    const failures: string[] = [];
    const failed = (event: ErrorEvent) => failures.push(event.message);
    window.addEventListener("error", failed);
    const quiet = quietConsoleError();
    try {
      to(1_232);
    } finally {
      quiet.mockRestore();
      window.removeEventListener("error", failed);
      content.getBoundingClientRect = read;
    }
    expect(failures).toEqual(["layout read failed"]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 132,
          element_timing: "supported",
          missed_paint: expect.objectContaining({
            checked_ms: 132,
            incomplete: "target_unpainted",
            lower_bound: { hold: "target_unpainted", kept_view: false, ms: 116 },
            targets: 1,
            unpainted: ["root"],
          }),
          press_to_mark_ms: 1_132,
          render_bound_ms: 16,
          render_source: "frame_bound",
        },
      ],
    ]);
  });
});

function pendingReply(): HTMLElement {
  const reply = document.createElement("div");
  reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
  reply.setAttribute("data-markdown-pending", "true");
  reply.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
  const text = document.createElement("p");
  text.textContent = "A reply that never formats";
  text.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
  reply.append(text);
  return reply;
}

test("an Inbox open armed after its result painted ends at that paint", async () => {
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    screen.emit([elementPaint(content, 150)]);
    to(250);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(266);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 50,
          element_timing: "supported",
          press_to_mark_ms: 166,
          render_source: "element",
        },
      ],
    ]);
  });
});

test("an Inbox open armed after its result was put into the page again does not end at the result's paint from before", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
    screen.emit([elementPaint(content, 150)]);
    result.append(content);
    await mutationsDelivered();
    to(250);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(266);
    frame(282);
    to(1_282);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({
      missed_paint: {
        checks: { before_insertion: 1 },
        entries: [{ before_watch: true, check: "before_insertion", id: "root", render_ms: 50 }],
        unpainted: ["root"],
      },
      render_source: "frame_bound",
    });
  });
});

test.each([
  { paint: "before the press", check: "before_commit", render_ms: -10 },
  { paint: "out of view", check: "clipped_earlier", render_ms: 50 },
] as const)(
  "an Inbox open armed after a paint of its result from $paint names it as held and never ends at it",
  async ({ paint, check, render_ms }) => {
    await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
      screen.emit([
        paint === "before the press" ? elementPaint(content, 90) : paintedOutOfView(content, 150),
      ]);
      to(250);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(266);
      frame(282);
      to(1_282);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 182,
            element_timing: "supported",
            missed_paint: {
              changes: [],
              checked_ms: 1_182,
              checks: { [check]: 1 },
              commit_ms: 150,
              entries: [{ before_watch: true, check, id: "root", render_ms }],
              incomplete: "target_unpainted",
              layout_changes: 0,
              lower_bound: { hold: "target_unpainted", kept_view: false, ms: 166 },
              targets: 1,
              unpainted: ["root"],
            },
            press_to_mark_ms: 1_182,
            render_bound_ms: 16,
            render_source: "frame_bound",
          },
        ],
      ]);
    });
  }
);

test("a delayed registration replays a current element's post-commit paint by the unchanged live checks", async () => {
  await withNativeInboxOpen(({ result, content, screen, frame, to }) => {
    const draws = new BrowserDraws();
    screen.observe("/", () => draws.observe());
    const root = result.parentNode as HTMLElement;
    const held = draws.holdInboxPaints(root);
    const completed: Draw[] = [];
    to(250);
    screen.emit([elementPaint(content, 240)]);
    to(300);
    const stop = waitForInboxOpen(
      draws,
      () => true,
      220,
      root,
      OPEN_RESULT,
      (draw) => completed.push(draw),
      {
        inboxOpen: {
          estimated: () => {},
          held,
          identifierPrefix: PREFIX,
          overBound: () => {},
          support: "supported",
        },
        started: 100,
        stopped: () => {},
      }
    );
    try {
      frame(316);
      expect(completed).toEqual([{ at: 240, context: { render_source: "element" } }]);
    } finally {
      stop();
      draws.releaseInboxPaints(held);
    }
  });
});

test("a watcher that throws on a batch of entries leaves the other watchers' passes run, then throws", async () => {
  await withNativeInboxOpen(({ result, content, screen, to }) => {
    const draws = new BrowserDraws();
    screen.observe("/", () => draws.observe());
    const completed: Draw[] = [];
    const watch = (done: (draw: Draw) => void) =>
      waitForInboxOpen(
        draws,
        () => true,
        220,
        result.parentNode as HTMLElement,
        OPEN_RESULT,
        done,
        {
          inboxOpen: {
            estimated: () => {},
            identifierPrefix: PREFIX,
            overBound: () => {},
            support: "supported",
          },
          started: 100,
          stopped: () => {},
        }
      );
    const stops = [
      watch(() => {
        throw new Error("the first watcher's mark failed");
      }),
      watch((draw) => completed.push(draw)),
    ];
    try {
      to(250);
      expect(() => screen.emit([elementPaint(content, 240)])).toThrow(
        "the first watcher's mark failed"
      );
      expect(completed).toEqual([{ at: 240, context: { render_source: "element" } }]);
    } finally {
      for (const stop of stops) stop();
    }
  });
});

test("an Inbox open with a stand-in in view and no body shown yet takes no frame bound", async () => {
  await withNativeInboxOpen(
    async ({ timings, press, result, content, pane, screen, frame, to }) => {
      pane.append(content);
      const later = document.createElement("div");
      later.setAttribute(INBOX_OPEN_LATER_ATTRIBUTE, "");
      later.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
      result.append(later);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      frame(232);
      to(1_300);
      expect(screen.mark).not.toHaveBeenCalled();
      later.remove();
      result.append(content);
      await mutationsDelivered();
      frame(1_316);
      frame(1_332);
      to(1_340);
      screen.emit([elementPaint(content, 1_320)]);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 1_220,
            element_timing: "supported",
            estimate_ms: 1_232,
            press_to_mark_ms: 1_240,
            render_source: "element",
          },
        ],
      ]);
    }
  );
});

test.each([
  { holder: "stand-in", attribute: INBOX_OPEN_LATER_ATTRIBUTE, hold: "later_shown", kept: true },
  {
    holder: "unsettled byline",
    attribute: INBOX_OPEN_NAMING_ATTRIBUTE,
    hold: "names_pending",
    kept: false,
  },
] as const)(
  "an Inbox open whose body is missing while a $holder is in view records the $holder's hold as its lower bound",
  async ({ attribute, hold, kept }) => {
    await withNativeInboxOpen(
      async ({ timings, press, result, content, pane, screen, frame, to }) => {
        pane.append(content);
        const holder = document.createElement("div");
        holder.setAttribute(attribute, "");
        holder.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
        result.append(holder);
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
        frame(216);
        frame(232);
        to(1_300);
        holder.remove();
        result.append(content);
        await mutationsDelivered();
        frame(1_316);
        frame(1_332);
        to(2_332);
        expect(screen.mark).toHaveBeenCalledTimes(1);
        expect(screen.mark.mock.calls[0]?.[1]).toHaveProperty("missed_paint.lower_bound", {
          hold,
          kept_view: kept,
          ms: 1_216,
        });
      }
    );
  }
);

test("an Inbox open whose picture is still loading takes no frame bound, and completes on the loaded picture's paint", async () => {
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    let loaded = false;
    const picture = document.createElement("img");
    Object.defineProperty(picture, "complete", { get: () => loaded });
    Object.defineProperty(picture, "naturalWidth", { get: () => (loaded ? 640 : 0) });
    picture.setAttribute("elementtiming", tag("picture"));
    picture.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
    content.removeAttribute("elementtiming");
    content.replaceChildren(picture);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(1_400);
    expect(screen.mark).not.toHaveBeenCalled();
    loaded = true;
    picture.dispatchEvent(new Event("load"));
    expect(screen.pendingFrame).toBeDefined();
    to(1_420);
    screen.emit([elementPaint(picture, 1_410)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 1_310,
          element_timing: "supported",
          press_to_mark_ms: 1_320,
          render_source: "element",
        },
      ],
    ]);
  });
});

test.each(["completes", "is cancelled"] as const)(
  "an Inbox open removes its load, error, transition and animation listeners when it %s",
  async (end) => {
    await withNativeInboxOpen(({ timings, press, content, screen, to }) => {
      const root = document.getElementById("main-content") as HTMLElement;
      const added = spyOn(root, "addEventListener");
      const removed = spyOn(root, "removeEventListener");
      try {
        const cancel = timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
        const types = ["load", "error", "transitionend", "animationend"];
        const listeners = types.map(
          (type) =>
            added.mock.calls.find(([name, , capture]) => name === type && capture === true)?.[1]
        );
        expect(listeners.every((listener) => listener !== undefined)).toBe(true);
        if (end === "is cancelled") {
          cancel?.();
        } else {
          to(250);
          screen.emit([elementPaint(content, 240)]);
          expect(screen.mark).toHaveBeenCalledTimes(1);
        }
        expect(
          types.map((type, index) =>
            removed.mock.calls.some(
              ([name, listener, capture]) =>
                name === type && listener === listeners[index] && capture === true
            )
          )
        ).toEqual([true, true, true, true]);
      } finally {
        added.mockRestore();
        removed.mockRestore();
      }
    });
  }
);

test("an Inbox open ends where the shared end rule says, whether or not the lab's marks and hooks are on the page", async () => {
  const hooks = ["__press", "__dispatchE2EPairIndex", "__dispatchE2EDelays"];
  const ends: unknown[] = [];
  for (const lab of [true, false]) {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      if (lab) {
        Reflect.set(window, "__press", { inputs: [], marks: [] });
        Reflect.set(window, "__dispatchE2EPairIndex", 3);
        Reflect.set(window, "__dispatchE2EDelays", 0);
        performance.mark("dispatch-lab-press");
      }
      try {
        const reply = document.createElement("p");
        reply.textContent = "A reply put in after the press";
        reply.setAttribute("elementtiming", tag("reply"));
        reply.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
        result.append(reply);
        await mutationsDelivered();
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
        frame(216);
        frame(232);
        const entries = [
          elementPaint(reply, 190),
          elementPaint(content, 240),
          elementPaint(reply, 260),
        ];
        to(270);
        screen.emit(entries);
        ends.push({
          mark: screen.mark.mock.calls,
          rule: inboxOpenEnd({
            entries,
            inView: [content, reply],
            latestInsertion: (element) => (element === reply ? 200 : undefined),
            moment: 270,
            prefix: PREFIX,
          }),
        });
      } finally {
        for (const hook of hooks) Reflect.deleteProperty(window, hook);
        performance.clearMarks("dispatch-lab-press");
      }
    });
  }
  expect(ends[0]).toEqual(ends[1]);
  expect(ends[1]).toEqual({
    mark: [
      [
        "dispatch.inbox.open",
        {
          duration_ms: 160,
          element_timing: "supported",
          estimate_ms: 132,
          press_to_mark_ms: 170,
          render_source: "element",
        },
      ],
    ],
    rule: { credited: [], end: 260 },
  });
});

async function snippetWithdrawn({
  timings,
  press,
  result,
  content,
  screen,
  frame,
  to,
}: Parameters<Parameters<typeof withNativeInboxOpen>[0]>[0]): Promise<void> {
  const reply = pendingReply();
  result.append(reply);
  await mutationsDelivered();
  timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
  frame(216);
  to(230);
  screen.emit([elementPaint(content, 220)]);
  to(250);
  const figure = document.createElement("figure");
  const header = document.createElement("div");
  header.setAttribute("data-snippet-part", "");
  header.setAttribute("elementtiming", tag("root"));
  header.textContent = "example/repo src/main.ts L1-L4";
  figure.append(header);
  content.replaceWith(figure);
  await mutationsDelivered();
  to(300);
  figure.replaceWith(content);
  await mutationsDelivered();
  const words = reply.querySelector("p") as HTMLElement;
  reply.removeAttribute("data-markdown-pending");
  words.setAttribute("elementtiming", tag("reply"));
  to(330);
  screen.emit([elementPaint(words, 320)]);
}

test("a paragraph put back after its snippet is withdrawn ends the open only at its paint after it is back", async () => {
  await withNativeInboxOpen(async (page) => {
    await snippetWithdrawn(page);
    expect(page.screen.mark).not.toHaveBeenCalled();
    page.to(350);
    page.screen.emit([elementPaint(page.content, 340)]);
    expect(page.screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 240,
          element_timing: "supported",
          press_to_mark_ms: 250,
          render_source: "element",
        },
      ],
    ]);
  });
});

test("a paragraph put back after its snippet is withdrawn and never painted again leaves a missing observation", async () => {
  await withNativeInboxOpen(async (page) => {
    await snippetWithdrawn(page);
    page.frame(346);
    page.frame(362);
    page.to(1_362);
    expect(page.screen.mark).toHaveBeenCalledTimes(1);
    expect(page.screen.mark.mock.calls[0]?.[1]).toMatchObject({
      missed_paint: {
        checks: { accepted: 1, before_insertion: 1 },
        incomplete: "target_unpainted",
        targets: 2,
        unpainted: ["root"],
      },
      render_source: "frame_bound",
    });
  });
});

test("an Inbox open with no demanded element in view is a missing observation that says so", async () => {
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    content.textContent = "";
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(250);
    screen.emit([elementPaint(content, 240)]);
    expect(screen.mark).not.toHaveBeenCalled();
    to(1_232);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 132,
          element_timing: "supported",
          missed_paint: {
            changes: [],
            checked_ms: 1_132,
            checks: { accepted: 1 },
            commit_ms: 100,
            entries: [{ check: "accepted", id: "root", render_ms: 140 }],
            incomplete: "nothing_in_view",
            layout_changes: 0,
            lower_bound: { hold: "target_unpainted", kept_view: false, ms: 116 },
            targets: 0,
            unpainted: [],
          },
          press_to_mark_ms: 1_132,
          render_bound_ms: 16,
          render_source: "frame_bound",
        },
      ],
    ]);
  });
});

test("an Inbox open ends at what is shown though another body's box reaches into view above its words", async () => {
  await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
    const reply = document.createElement("div");
    reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
    reply.getBoundingClientRect = () => new DOMRect(0, 767, 200, 40);
    const text = document.createElement("p");
    text.textContent = "A reply whose first line sits below the column's foot";
    text.setAttribute("elementtiming", tag("reply"));
    text.getBoundingClientRect = () => new DOMRect(0, 767, 200, 40);
    reply.append(text);
    result.append(reply);
    const words = spyOn(Range.prototype, "getClientRects").mockImplementation(function (
      this: Range
    ) {
      return (this.startContainer === text.firstChild
        ? [new DOMRect(0, 770, 180, 16)]
        : []) as unknown as DOMRectList;
    });
    try {
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      frame(232);
      to(250);
      screen.emit([elementPaint(content, 240)]);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 140,
            element_timing: "supported",
            estimate_ms: 132,
            press_to_mark_ms: 150,
            render_source: "element",
          },
        ],
      ]);
    } finally {
      words.mockRestore();
    }
  });
});

test("an Inbox open reads no block of a body below the fold, on any pass", async () => {
  await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
    const reads = new Map<Element, number>();
    const counted = (element: HTMLElement, box: DOMRect) => {
      element.checkVisibility = () => {
        reads.set(element, (reads.get(element) ?? 0) + 1);
        return true;
      };
      element.getBoundingClientRect = () => {
        reads.set(element, (reads.get(element) ?? 0) + 1);
        return box;
      };
    };
    const reply = document.createElement("div");
    reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
    counted(reply, new DOMRect(0, 2_000, 200, 4_000));
    const blocks = Array.from({ length: 100 }, (_, index) => {
      const block = document.createElement("p");
      block.textContent = `Block ${index} of a long reply below the fold`;
      block.setAttribute("elementtiming", tag(`reply-${index}`));
      counted(block, new DOMRect(0, 2_000 + index * 40, 200, 40));
      return block;
    });
    reply.append(...blocks);
    result.append(reply);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(250);
    screen.emit([elementPaint(content, 240)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 140,
          element_timing: "supported",
          estimate_ms: 132,
          press_to_mark_ms: 150,
          render_source: "element",
        },
      ],
    ]);
    expect(reads.get(reply), "the watch read the reply's body").toBeGreaterThan(0);
    expect(
      reads.get(reply),
      "the reply's body takes a read a pass, not one for each of its blocks"
    ).toBeLessThan(blocks.length);
    expect(
      blocks.reduce((sum, block) => sum + (reads.get(block) ?? 0), 0),
      "visibility reads of the reply's blocks"
    ).toBe(0);
  });
});

test("an entry of another selection's identifier never ends the open", async () => {
  await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
    const kept = document.createElement("p");
    kept.textContent = "A reply the earlier selection built";
    kept.setAttribute("elementtiming", inboxOpenIdentifier(inboxOpenPrefix("0", "row-1"), "reply"));
    kept.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
    result.append(kept);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(270);
    screen.emit([elementPaint(content, 240), elementPaint(kept, 260)]);
    expect(screen.mark).not.toHaveBeenCalled();
    to(1_232);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({
      missed_paint: {
        checks: { accepted: 1, other_identifier: 1 },
        incomplete: "target_unpainted",
        targets: 2,
        unpainted: ["other-open"],
      },
      render_source: "frame_bound",
    });
  });
});

test.each([
  { scroll: "the reader's wheel", reader: true },
  { scroll: "the reader's scroll key", reader: true },
  { scroll: "a key the page takes", reader: false },
  { scroll: "an input-less", reader: false },
] as const)(
  "an entry painted out of view and brought into view by $scroll scroll is a missing observation",
  async ({ scroll, reader }) => {
    await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
      let top = 900;
      content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      to(210);
      screen.emit([paintedOutOfView(content, 205)]);
      to(300);
      top = 0;
      if (scroll === "the reader's wheel")
        pane.dispatchEvent(new Event("wheel", { bubbles: true }));
      if (scroll === "the reader's scroll key" || scroll === "a key the page takes") {
        const taken = (event: Event) => event.preventDefault();
        if (scroll === "a key the page takes") pane.addEventListener("keydown", taken);
        pane.dispatchEvent(
          new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "PageDown" })
        );
        pane.removeEventListener("keydown", taken);
      }
      pane.dispatchEvent(new Event("scroll"));
      frame(316);
      frame(332);
      to(1_332);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 232,
            element_timing: "supported",
            missed_paint: {
              changes: [],
              checked_ms: 1_232,
              checks: { not_visible: 1 },
              commit_ms: 100,
              entries: [{ check: "not_visible", id: "root", render_ms: 105 }],
              incomplete: "target_unpainted",
              layout_changes: 0,
              lower_bound: { hold: "no_body", kept_view: false, ms: 216 },
              ...(reader ? { reader_scroll: { at_ms: 200 } } : {}),
              targets: 1,
              unpainted: ["root"],
            },
            press_to_mark_ms: 1_232,
            render_bound_ms: 16,
            render_source: "frame_bound",
          },
        ],
      ]);
    });
  }
);

function readingColumn(pane: HTMLElement): {
  readonly box: HTMLElement;
  readonly lift: (by: number) => void;
  readonly grow: (by: number) => void;
} {
  pane.setAttribute("data-inbox-pane-scroller", "");
  pane.getBoundingClientRect = () => new DOMRect(0, 0, 800, 768);
  Object.defineProperty(pane, "clientHeight", { configurable: true, value: 768 });
  const lead = document.createElement("div");
  let top = 100;
  let height = 40;
  lead.getBoundingClientRect = () => new DOMRect(0, top, 200, height);
  pane.prepend(lead);
  return {
    box: lead,
    grow: (by) => {
      height += by;
    },
    lift: (by) => {
      top -= by;
    },
  };
}

test.each([
  { scroll: "a script's", reader: true },
  { scroll: "the page's own placement", reader: false },
  { scroll: "the browser's anchoring", reader: false },
] as const)(
  "an entry painted out of view and brought into view by $scroll scroll of the reading column names the reader's scroll only where the page did not make it",
  async ({ scroll, reader }) => {
    await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
      const lead = readingColumn(pane);
      let top = 900;
      content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      to(210);
      screen.emit([paintedOutOfView(content, 205)]);
      to(250);
      moveTheBox(pane, 300);
      pane.dispatchEvent(new Event("scroll"));
      to(300);
      top = 0;
      if (scroll === "the page's own placement") moveTheBox(pane, 50);
      else pane.scrollTop += 50;
      if (scroll !== "the browser's anchoring") lead.lift(50);
      pane.dispatchEvent(new Event("scroll"));
      frame(316);
      frame(332);
      to(1_332);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: {
          checks: { not_visible: 1 },
          incomplete: "target_unpainted",
          unpainted: ["root"],
        },
        render_source: "frame_bound",
      });
      if (reader) expect(mark).toHaveProperty("missed_paint.reader_scroll", { at_ms: 200 });
      else expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
      expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
    });
  }
);

test.each([
  { limit: "mixed_frame", placed: true, shifted: 30, grown: 0 },
  { limit: "text_anchor", placed: true, shifted: 0, grown: 30 },
  { limit: "first_scroll", placed: false, shifted: 0, grown: 0 },
] as const)(
  "a scroll of the reading column at the watch's limit $limit names an ambiguous scroll and no reader's scroll",
  async ({ limit, placed, shifted, grown }) => {
    await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
      const lead = readingColumn(pane);
      let top = 900;
      content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      to(210);
      screen.emit([paintedOutOfView(content, 205)]);
      to(250);
      if (placed) {
        moveTheBox(pane, 300);
        pane.dispatchEvent(new Event("scroll"));
      }
      to(300);
      top = 0;
      pane.scrollTop += 50;
      lead.lift(50 - shifted);
      lead.grow(grown);
      pane.dispatchEvent(new Event("scroll"));
      frame(316);
      frame(332);
      to(1_332);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { ambiguous_scroll: { at_ms: 200, limit }, unpainted: ["root"] },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    });
  }
);

test("a reader's wheel after the reading column's content grew and was painted names the reader's scroll and no ambiguous one", async () => {
  await withNativeInboxOpen(async ({ timings, press, pane, content, screen, frame, to }) => {
    const lead = readingColumn(pane);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(210);
    screen.emit([paintedOutOfView(content, 205)]);
    to(250);
    moveTheBox(pane, 300);
    pane.dispatchEvent(new Event("scroll"));
    lead.box.append("The words drawn after the column's placement.");
    lead.grow(30);
    await mutationsDelivered();
    frame(266);
    to(300);
    top = 0;
    pane.dispatchEvent(new Event("wheel", { bubbles: true }));
    pane.scrollTop += 50;
    lead.lift(50);
    pane.dispatchEvent(new Event("scroll"));
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { reader_scroll: { at_ms: 200 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

test("the browser's anchoring made before a frame the watch samples and heard after it names neither the reader's scroll nor an ambiguous one", async () => {
  await withNativeInboxOpen(async ({ timings, press, pane, content, screen, frame, to }) => {
    const lead = readingColumn(pane);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(210);
    screen.emit([paintedOutOfView(content, 205)]);
    to(250);
    moveTheBox(pane, 300);
    pane.dispatchEvent(new Event("scroll"));
    const drawn = document.createElement("div");
    drawn.getBoundingClientRect = () => new DOMRect(0, 100, 200, 40);
    lead.box.replaceWith(drawn);
    await mutationsDelivered();
    frame(266);
    to(280);
    const above = document.createElement("div");
    above.getBoundingClientRect = () => new DOMRect(0, -60, 200, 50);
    pane.prepend(above);
    pane.scrollTop += 50;
    await mutationsDelivered();
    frame(282);
    to(300);
    top = 0;
    pane.dispatchEvent(new Event("scroll"));
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

function laidOutColumn(
  pane: HTMLElement
): (box: HTMLElement, offset: number, height: number) => { offset: number; height: number } {
  pane.setAttribute("data-inbox-pane-scroller", "");
  pane.getBoundingClientRect = () => new DOMRect(0, 0, 800, 768);
  Object.defineProperty(pane, "clientHeight", { configurable: true, value: 768 });
  Object.defineProperty(pane, "scrollHeight", { configurable: true, value: 10_000 });
  return (box, offset, height) => {
    const place = { height, offset };
    box.getBoundingClientRect = () =>
      new DOMRect(0, place.offset - pane.scrollTop, 400, place.height);
    return place;
  };
}

test.each(["textarea", "content-editable box"] as const)(
  "the browser's anchoring to a focused %s in the reading column names neither the reader's scroll nor an ambiguous one",
  async (kind) => {
    await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
      const layOut = laidOutColumn(pane);
      const lead = document.createElement("div");
      const between = document.createElement("div");
      const field = document.createElement(kind === "textarea" ? "textarea" : "div");
      if (kind === "content-editable box") field.setAttribute("contenteditable", "true");
      layOut(lead, 400, 40);
      const betweenAt = layOut(between, 440, 100);
      const fieldAt = layOut(field, 600, 40);
      pane.prepend(lead, between, field);
      let top = 900;
      content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      to(210);
      screen.emit([paintedOutOfView(content, 205)]);
      to(250);
      field.focus({ preventScroll: true });
      moveTheBox(pane, 300);
      pane.dispatchEvent(new Event("scroll"));
      to(300);
      betweenAt.height -= 50;
      fieldAt.offset -= 50;
      pane.scrollTop -= 50;
      top = 0;
      pane.dispatchEvent(new Event("scroll"));
      frame(316);
      frame(332);
      to(1_332);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
      expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
    });
  }
);

test("an anchoring scroll after the deepest box the reading column showed was replaced names no reader's scroll", async () => {
  await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
    const layOut = laidOutColumn(pane);
    const outer = document.createElement("div");
    const inner = document.createElement("div");
    const outerAt = layOut(outer, 0, 2_000);
    layOut(inner, 400, 40);
    outer.append(inner);
    pane.prepend(outer);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(210);
    screen.emit([paintedOutOfView(content, 205)]);
    to(250);
    moveTheBox(pane, 300);
    pane.dispatchEvent(new Event("scroll"));
    to(300);
    const formatted = document.createElement("div");
    layOut(formatted, 450, 40);
    inner.replaceWith(formatted);
    outerAt.height += 50;
    pane.scrollTop += 50;
    top = 0;
    pane.dispatchEvent(new Event("scroll"));
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { ambiguous_scroll: { at_ms: 200, limit: "text_anchor" }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
  });
});

test("the browser's clamp of a reading column whose content got shorter names neither the reader's scroll nor an ambiguous one", async () => {
  await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
    const layOut = laidOutColumn(pane);
    const lead = document.createElement("div");
    layOut(lead, 400, 40);
    pane.prepend(lead);
    Object.defineProperty(pane, "scrollHeight", { configurable: true, value: 2_000 });
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(210);
    screen.emit([paintedOutOfView(content, 205)]);
    to(250);
    moveTheBox(pane, 300);
    pane.dispatchEvent(new Event("scroll"));
    to(300);
    Object.defineProperty(pane, "scrollHeight", { configurable: true, value: 1_018 });
    pane.scrollTop = 250;
    top = 0;
    pane.dispatchEvent(new Event("scroll"));
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

test.each([
  { act: "the reader's scroll", field: "reader_scroll", limit: {} },
  { act: "the reader's resize of the window", field: "reader_resize", limit: {} },
  {
    act: "a scroll of the reading column the watch could not tell from anchoring",
    field: "ambiguous_scroll",
    limit: { limit: "first_scroll" },
  },
] as const)(
  "$act before the out-of-view paint of the element in view is recorded as made before that paint",
  async ({ field, limit }) => {
    await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
      if (field === "ambiguous_scroll") readingColumn(pane);
      let top = 900;
      content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      to(202);
      if (field === "reader_resize") {
        window.dispatchEvent(new Event("resize"));
      } else {
        if (field === "reader_scroll") {
          pane.dispatchEvent(new Event("wheel", { bubbles: true }));
        }
        pane.scrollTop += 50;
        pane.dispatchEvent(new Event("scroll"));
      }
      to(210);
      screen.emit([paintedOutOfView(content, 205)]);
      to(300);
      top = 0;
      frame(316);
      frame(332);
      to(1_332);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
        render_source: "frame_bound",
      });
      expect(mark).toHaveProperty(`missed_paint.${field}`, {
        at_ms: 102,
        before_paint: true,
        ...limit,
      });
      for (const other of ["reader_scroll", "reader_resize", "ambiguous_scroll"]) {
        if (other !== field) expect(mark).not.toHaveProperty(`missed_paint.${other}`);
      }
    });
  }
);

test("an act after the out-of-view paint is recorded as its cause over one made before it, and a kind of act with none after it keeps the one before", async () => {
  await withNativeInboxOpen(({ timings, press, result, pane, content, screen, frame, to }) => {
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(202);
    pane.dispatchEvent(new Event("wheel", { bubbles: true }));
    result.dispatchEvent(new Event("scroll"));
    window.dispatchEvent(new Event("resize"));
    to(210);
    screen.emit([paintedOutOfView(content, 205)]);
    to(300);
    pane.dispatchEvent(new Event("wheel", { bubbles: true }));
    pane.dispatchEvent(new Event("scroll"));
    top = 0;
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toHaveProperty("missed_paint.reader_scroll", { at_ms: 200 });
    expect(mark).toHaveProperty("missed_paint.reader_resize", { at_ms: 102, before_paint: true });
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

test("a reader's scroll after an out-of-view paint's paint phase and before its presentation is recorded as its cause", async () => {
  await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(204);
    pane.dispatchEvent(new Event("wheel", { bubbles: true }));
    pane.dispatchEvent(new Event("scroll"));
    to(210);
    screen.emit([paintedOutOfView(content, 206, 202)]);
    top = 0;
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    expect(screen.mark.mock.calls[0]?.[1]).toHaveProperty("missed_paint.reader_scroll", {
      at_ms: 104,
    });
  });
});

test("a scroll heard before the open's first frame, after its commit replaced what the reading column showed, names the reader's scroll", async () => {
  await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
    const layOut = laidOutColumn(pane);
    const before = document.createElement("div");
    layOut(before, 400, 40);
    pane.prepend(before);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    moveTheBox(pane, 300);
    pane.dispatchEvent(new Event("scroll"));
    const drawn = document.createElement("div");
    layOut(drawn, 400, 40);
    before.replaceWith(drawn);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(210);
    screen.emit([paintedOutOfView(content, 205)]);
    pane.scrollTop += 50;
    top = 0;
    pane.dispatchEvent(new Event("scroll"));
    frame(216);
    frame(232);
    to(1_232);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { reader_scroll: { at_ms: 110 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

test("a reader's wheel after the reading column's content grew before the open's commit names an ambiguous scroll and no reader's scroll", async () => {
  await withNativeInboxOpen(async ({ timings, press, pane, content, screen, frame, to }) => {
    const lead = readingColumn(pane);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    moveTheBox(pane, 300);
    pane.dispatchEvent(new Event("scroll"));
    to(201);
    screen.emit([paintedOutOfView(content, 201)]);
    lead.box.append(document.createElement("p"));
    lead.grow(30);
    await mutationsDelivered();
    to(203);
    top = 0;
    pane.dispatchEvent(new Event("wheel", { bubbles: true }));
    pane.scrollTop += 50;
    lead.lift(50);
    pane.dispatchEvent(new Event("scroll"));
    to(210);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(1_232);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { ambiguous_scroll: { at_ms: 103 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
  });
});

test("the forced anchoring sequence's two anchoring scrolls name neither the reader's scroll nor an ambiguous one", async () => {
  await withNativeInboxOpen(async ({ timings, press, pane, content, screen, frame, to }) => {
    const layOut = laidOutColumn(pane);
    const body = document.createElement("div");
    const quotable = document.createElement("div");
    const thread = document.createElement("div");
    const root = document.createElement("div");
    const replies = document.createElement("div");
    quotable.style.display = "contents";
    const bodyAt = layOut(body, 0, 1_760);
    const threadAt = layOut(thread, 0, 1_760);
    const rootAt = layOut(root, 0, 1_500);
    const repliesAt = layOut(replies, 1_508, 200);
    thread.append(root, replies);
    quotable.append(thread);
    body.append(quotable);
    pane.prepend(body);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(210);
    screen.emit([paintedOutOfView(content, 205)]);
    to(250);
    moveTheBox(pane, 1_360);
    pane.dispatchEvent(new Event("scroll"));
    to(260);
    root.append(document.createElement("p"));
    root.style.overflowAnchor = "none";
    await mutationsDelivered();
    frame(266);
    to(280);
    const block = document.createElement("div");
    root.append(block);
    for (const grown of [bodyAt, threadAt, rootAt]) grown.height += 316;
    repliesAt.offset += 316;
    pane.scrollTop = 1_676;
    await mutationsDelivered();
    frame(282);
    to(298);
    pane.dispatchEvent(new Event("scroll"));
    to(300);
    block.remove();
    for (const shrunk of [bodyAt, threadAt, rootAt]) shrunk.height -= 1_180;
    repliesAt.offset -= 1_180;
    Object.defineProperty(pane, "scrollHeight", { configurable: true, value: 496 + 768 });
    pane.scrollTop = 496;
    top = 57;
    await mutationsDelivered();
    frame(316);
    to(330);
    pane.dispatchEvent(new Event("scroll"));
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

function forcedThread(pane: HTMLElement): {
  readonly root: HTMLElement;
  readonly grow: (grown: number) => void;
  readonly attach: (grown: number) => void;
} {
  const layOut = laidOutColumn(pane);
  const body = document.createElement("div");
  const quotable = document.createElement("div");
  const thread = document.createElement("div");
  const root = document.createElement("div");
  const byline = document.createElement("p");
  const words = document.createElement("div");
  const paragraph = document.createElement("p");
  const replies = document.createElement("div");
  quotable.style.display = "contents";
  const boxes = [layOut(body, 0, 1_760), layOut(thread, 0, 1_760), layOut(root, 0, 1_500)];
  layOut(byline, 20, 40);
  const wordsAt = layOut(words, 68, 1_432);
  const paragraphAt = layOut(paragraph, 1_300, 40);
  const repliesAt = layOut(replies, 1_508, 200);
  words.append(paragraph);
  root.append(byline, words);
  thread.append(root, replies);
  quotable.append(thread);
  body.append(quotable);
  pane.prepend(body);
  const pushed = (grown: number) => {
    for (const box of [...boxes, wordsAt]) box.height += grown;
    repliesAt.offset += grown;
  };
  return {
    attach: (grown) => {
      words.append(document.createElement("p"));
      pushed(grown);
    },
    grow: (grown) => {
      paragraph.before(document.createElement("p"));
      pushed(grown);
      paragraphAt.offset += grown;
    },
    root,
  };
}

test("the browser's anchoring after the commit's placement and before the first frame names neither the reader's scroll nor an ambiguous one", async () => {
  await withNativeInboxOpen(async ({ timings, press, pane, content, screen, frame, to }) => {
    const thread = forcedThread(pane);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    moveTheBox(pane, 10);
    pane.dispatchEvent(new Event("scroll"));
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    moveTheBox(pane, 1_250);
    await mutationsDelivered();
    to(203);
    thread.grow(100);
    pane.scrollTop = 1_360;
    await mutationsDelivered();
    to(205);
    pane.dispatchEvent(new Event("scroll"));
    to(210);
    screen.emit([paintedOutOfView(content, 207)]);
    to(300);
    top = 0;
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

function listBeside(pane: HTMLElement): HTMLElement {
  const list = document.createElement("div");
  list.getBoundingClientRect = () => new DOMRect(0, 0, 300, 768);
  Object.defineProperty(list, "clientHeight", { configurable: true, value: 768 });
  Object.defineProperty(list, "clientWidth", { configurable: true, value: 290 });
  Object.defineProperty(list, "scrollHeight", { configurable: true, value: 5_000 });
  pane.before(list);
  return list;
}

test.each([
  { input: "with no input of the reader's", act: (_list: HTMLElement) => {} },
  {
    input: "after a wheel in the list",
    act: (list: HTMLElement) => list.dispatchEvent(new Event("wheel", { bubbles: true })),
  },
  {
    input: "after a scroll key with the focus in the list",
    act: (list: HTMLElement) =>
      list.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "PageDown" })
      ),
  },
  {
    input: "after a scroll key with nothing focused after a press in the list",
    act: (list: HTMLElement) => {
      list.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, clientX: 10 }));
      list.dispatchEvent(new MouseEvent("pointerup", { bubbles: true }));
      document.body.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "PageDown" })
      );
    },
  },
  {
    input: "after a press held on the list's scrollbar",
    act: (list: HTMLElement) =>
      list.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, clientX: 295 })),
  },
])(
  "a scroll that began where the page moved the reading column after its last sample, $input, names an ambiguous scroll and no reader's scroll",
  async ({ act }) => {
    await withNativeInboxOpen(async ({ timings, press, pane, content, screen, frame, to }) => {
      const thread = forcedThread(pane);
      const list = listBeside(pane);
      let top = 900;
      content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      moveTheBox(pane, 10);
      pane.dispatchEvent(new Event("scroll"));
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      await mutationsDelivered();
      to(202);
      moveTheBox(pane, 1_250);
      to(203);
      act(list);
      thread.grow(100);
      pane.scrollTop = 1_360;
      await mutationsDelivered();
      to(205);
      pane.dispatchEvent(new Event("scroll"));
      to(210);
      screen.emit([paintedOutOfView(content, 207)]);
      to(300);
      top = 0;
      frame(316);
      frame(332);
      to(1_332);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: {
          ambiguous_scroll: { at_ms: 105, limit: "first_scroll" },
          unpainted: ["root"],
        },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    });
  }
);

test("the browser's anchoring after the page moved the reading column ahead of the watch's frame names neither the reader's scroll nor an ambiguous one", async () => {
  await withNativeInboxOpen(async ({ timings, press, pane, content, screen, frame, to }) => {
    const thread = forcedThread(pane);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    moveTheBox(pane, 10);
    pane.dispatchEvent(new Event("scroll"));
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    await mutationsDelivered();
    to(216);
    moveTheBox(pane, 1_250);
    frame(216);
    to(220);
    thread.grow(100);
    pane.scrollTop = 1_360;
    await mutationsDelivered();
    to(222);
    pane.dispatchEvent(new Event("scroll"));
    to(230);
    screen.emit([paintedOutOfView(content, 225)]);
    to(300);
    top = 0;
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

test.each([
  {
    input: "the reader's wheel",
    act: (pane: HTMLElement) => pane.dispatchEvent(new Event("wheel", { bubbles: true })),
  },
  {
    input: "the reader's scroll key with the focus in the column",
    act: (pane: HTMLElement) =>
      pane.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "PageDown" })
      ),
  },
  {
    input: "the reader's scroll key with nothing focused after their press in the column",
    act: (pane: HTMLElement) => {
      const box = pane.firstElementChild;
      if (box === null) throw new Error("the column holds no box to press");
      box.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
      box.dispatchEvent(new MouseEvent("pointerup", { bubbles: true }));
      document.body.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "PageDown" })
      );
    },
  },
  {
    input: "the reader's press on the column's scrollbar",
    act: (pane: HTMLElement) => {
      Object.defineProperty(pane, "clientWidth", { configurable: true, value: 790 });
      pane.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, clientX: 795 }));
      pane.dispatchEvent(new MouseEvent("pointerup", { bubbles: true }));
    },
  },
])(
  "$input after the page moved the reading column with no sample since names the reader's scroll and no ambiguous one",
  async ({ act }) => {
    await withNativeInboxOpen(async ({ timings, press, pane, content, screen, frame, to }) => {
      forcedThread(pane);
      let top = 900;
      content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      moveTheBox(pane, 10);
      pane.dispatchEvent(new Event("scroll"));
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      await mutationsDelivered();
      to(202);
      moveTheBox(pane, 1_250);
      to(203);
      screen.emit([paintedOutOfView(content, 203)]);
      to(204);
      act(pane);
      pane.scrollTop = 1_340;
      top = 0;
      to(205);
      pane.dispatchEvent(new Event("scroll"));
      frame(216);
      frame(232);
      to(1_232);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { reader_scroll: { at_ms: 105 }, unpainted: ["root"] },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("missed_paint.reader_scroll.before_paint");
      expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
    });
  }
);

test("the browser's anchoring to the box after one it no longer anchors to names neither the reader's scroll nor an ambiguous one", async () => {
  await withNativeInboxOpen(async ({ timings, press, pane, content, screen, frame, to }) => {
    const thread = forcedThread(pane);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    moveTheBox(pane, 10);
    pane.dispatchEvent(new Event("scroll"));
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    moveTheBox(pane, 1_250);
    await mutationsDelivered();
    to(207);
    thread.attach(100);
    thread.root.style.overflowAnchor = "none";
    pane.scrollTop = 1_360;
    await mutationsDelivered();
    to(209);
    pane.dispatchEvent(new Event("scroll"));
    to(230);
    screen.emit([paintedOutOfView(content, 220)]);
    to(300);
    top = 0;
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

test.each([
  ["beside it", false],
  ["past an absolutely positioned box below the view", true],
] as const)(
  "the browser's anchoring to the box %s after the one the reading column showed first left the page names neither the reader's scroll nor an ambiguous one",
  (_, positioned) =>
    withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
      const layOut = laidOutColumn(pane);
      const first = document.createElement("div");
      const next = document.createElement("div");
      layOut(first, 400, 40);
      const nextAt = layOut(next, 460, 40);
      const boxes = [first];
      if (positioned) {
        const pinned = document.createElement("div");
        pinned.style.position = "absolute";
        layOut(pinned, 2_000, 40);
        boxes.push(pinned);
      }
      pane.prepend(...boxes, next);
      let top = 900;
      content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      to(210);
      screen.emit([paintedOutOfView(content, 205)]);
      to(250);
      moveTheBox(pane, 300);
      pane.dispatchEvent(new Event("scroll"));
      to(300);
      first.remove();
      nextAt.offset -= 60;
      pane.scrollTop -= 60;
      top = 0;
      pane.dispatchEvent(new Event("scroll"));
      frame(316);
      frame(332);
      to(1_332);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
      expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
    })
);

test("the browser's anchoring to an absolutely positioned box placed inside the reading column names no reader's scroll", async () => {
  await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
    const layOut = laidOutColumn(pane);
    const holder = document.createElement("div");
    const placed = document.createElement("div");
    const next = document.createElement("div");
    holder.style.position = "relative";
    placed.style.position = "absolute";
    Object.defineProperty(placed, "offsetParent", { configurable: true, value: holder });
    layOut(holder, 0, 2_000);
    const placedAt = layOut(placed, 400, 40);
    layOut(next, 500, 40);
    holder.append(placed, next);
    pane.prepend(holder);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(210);
    screen.emit([paintedOutOfView(content, 205)]);
    to(250);
    moveTheBox(pane, 300);
    pane.dispatchEvent(new Event("scroll"));
    to(300);
    placedAt.offset += 50;
    pane.scrollTop += 50;
    top = 0;
    pane.dispatchEvent(new Event("scroll"));
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

test("the browser's anchoring to a box spilling out of one above the view names no reader's scroll", async () => {
  await withNativeInboxOpen(({ timings, press, pane, content, screen, frame, to }) => {
    const layOut = laidOutColumn(pane);
    const short = document.createElement("div");
    const spill = document.createElement("div");
    const next = document.createElement("div");
    short.style.overflowX = "visible";
    short.style.overflowY = "visible";
    layOut(short, 0, 250);
    Object.defineProperty(short, "scrollHeight", { configurable: true, value: 500 });
    const spillAt = layOut(spill, 400, 40);
    layOut(next, 250, 400);
    short.append(spill);
    pane.prepend(short, next);
    let top = 900;
    content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    to(210);
    screen.emit([paintedOutOfView(content, 205)]);
    to(250);
    moveTheBox(pane, 300);
    pane.dispatchEvent(new Event("scroll"));
    to(300);
    spillAt.offset += 50;
    pane.scrollTop += 50;
    top = 0;
    pane.dispatchEvent(new Event("scroll"));
    frame(316);
    frame(332);
    to(1_332);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    const mark = screen.mark.mock.calls[0]?.[1];
    expect(mark).toMatchObject({
      missed_paint: { checks: { not_visible: 1 }, unpainted: ["root"] },
      render_source: "frame_bound",
    });
    expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
    expect(mark).not.toHaveProperty("missed_paint.ambiguous_scroll");
  });
});

test.each([
  { act: "the reader's resize of the window", resized: true },
  { act: "the page's layout", resized: false },
] as const)(
  "an entry painted out of view and brought into view by $act names the reader's resize only where they made one",
  async ({ resized }) => {
    await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
      let top = 900;
      content.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      to(210);
      screen.emit([paintedOutOfView(content, 205)]);
      to(300);
      top = 0;
      if (resized) window.dispatchEvent(new Event("resize"));
      frame(316);
      frame(332);
      to(1_332);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: {
          checks: { not_visible: 1 },
          incomplete: "target_unpainted",
          unpainted: ["root"],
        },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
      if (resized) expect(mark).toHaveProperty("missed_paint.reader_resize", { at_ms: 200 });
      else expect(mark).not.toHaveProperty("missed_paint.reader_resize");
    });
  }
);

function drivenIntersections() {
  const original = globalThis.IntersectionObserver;
  const observers = new Set<DrivenObserver>();
  class DrivenObserver {
    readonly targets = new Set<Element>();
    readonly callback: IntersectionObserverCallback;
    constructor(callback: IntersectionObserverCallback) {
      this.callback = callback;
      observers.add(this);
    }
    observe(target: Element): void {
      this.targets.add(target);
    }
    unobserve(target: Element): void {
      this.targets.delete(target);
    }
    disconnect(): void {
      this.targets.clear();
      observers.delete(this);
    }
    takeRecords(): IntersectionObserverEntry[] {
      return [];
    }
  }
  globalThis.IntersectionObserver = DrivenObserver as unknown as typeof IntersectionObserver;
  const crossing = (element: Element, shown: boolean, time: number) => {
    const record = {
      boundingClientRect: element.getBoundingClientRect(),
      intersectionRect: shown ? new DOMRect(0, 0, 200, 20) : new DOMRect(0, 0, 0, 0),
      isIntersecting: shown,
      target: element,
      time,
    } as unknown as IntersectionObserverEntry;
    return () => {
      for (const observer of [...observers]) {
        if (observer.targets.has(element)) {
          observer.callback([record], observer as unknown as IntersectionObserver);
        }
      }
    };
  };
  return {
    cross: (element: Element, shown: boolean, time: number) => crossing(element, shown, time)(),
    crossing,
    observed: () =>
      [...observers].flatMap((observer) =>
        [...observer.targets].map((target) => target.getAttribute("elementtiming"))
      ),
    restore: () => {
      globalThis.IntersectionObserver = original;
    },
  };
}

function replyUnderAFormattingOne(result: HTMLElement) {
  const long = pendingReply();
  const words = long.querySelector("p") as HTMLElement;
  let top = 900;
  const reply = document.createElement("p");
  reply.textContent = "The reply under the long one";
  reply.setAttribute("elementtiming", tag("reply"));
  reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
  reply.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
  result.append(long, reply);
  return {
    formatShorter: () => {
      long.removeAttribute("data-markdown-pending");
      words.setAttribute("elementtiming", tag("long"));
      top = 100;
    },
    place: (at: number) => {
      top = at;
    },
    reply,
    words,
  };
}

test("a reply painted below the fold and moved into view by the page's layout ends the open at the frame that moved it, which the mark names", async () => {
  const intersections = drivenIntersections();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { formatShorter, reply, words } = replyUnderAFormattingOne(result);
      await mutationsDelivered();
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      to(230);
      screen.emit([elementPaint(content, 220, 210), paintedOutOfView(reply, 220)]);
      expect(intersections.observed()).toEqual([tag("reply")]);
      intersections.cross(reply, false, 225);
      formatShorter();
      await mutationsDelivered();
      frame(316);
      to(322);
      intersections.cross(reply, true, 320);
      to(340);
      screen.emit([elementPaint(words, 330, 318)]);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 230,
            element_timing: "supported",
            moved_into_view: [{ entered_ms: 220, id: "reply", paint_id: "long", render_ms: 230 }],
            press_to_mark_ms: 240,
            render_source: "element",
          },
        ],
      ]);
      expect(intersections.observed()).toEqual([]);
    });
  } finally {
    intersections.restore();
  }
});

test("a reply whose box reaches into view while its words still lie below the view gets no credit", async () => {
  const intersections = drivenIntersections();
  let wordsTop = 770;
  const wordsLaidOut = spyOn(Range.prototype, "getClientRects").mockImplementation(function (
    this: Range
  ) {
    const inReply =
      this.startContainer.parentElement?.getAttribute("elementtiming") === tag("reply");
    return (inReply ? [new DOMRect(0, wordsTop, 180, 16)] : []) as unknown as DOMRectList;
  });
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { formatShorter, place, reply, words } = replyUnderAFormattingOne(result);
      await mutationsDelivered();
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      to(230);
      screen.emit([elementPaint(content, 220, 210), paintedOutOfView(reply, 220)]);
      intersections.cross(reply, false, 225);
      formatShorter();
      place(740);
      await mutationsDelivered();
      frame(316);
      to(322);
      intersections.cross(reply, true, 320);
      to(330);
      place(100);
      wordsTop = 102;
      to(340);
      screen.emit([elementPaint(words, 330, 318)]);
      frame(348);
      to(1_348);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { unpainted: ["reply"] },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("missed_paint.moved_unpainted");
      expect(mark).not.toHaveProperty("moved_into_view");
    });
  } finally {
    wordsLaidOut.mockRestore();
    intersections.restore();
  }
});

test.each([
  {
    change: "a mutation the watch notes",
    made: ({ result }: { result: HTMLElement }) => result.append(document.createElement("div")),
  },
  {
    change: "a scroll of the pane around the reply",
    made: ({ pane }: { pane: HTMLElement }) => pane.dispatchEvent(new Event("scroll")),
  },
  {
    change: "a resize of the window",
    made: () => window.dispatchEvent(new Event("resize")),
  },
  {
    change: "a move of the reply's box that no event has told of yet",
    made: ({ place }: { place: (at: number) => void }) => place(104),
  },
])(
  "a reply's entering-view record that arrives after $change gives no credit",
  async ({ made }) => {
    const intersections = drivenIntersections();
    try {
      await withNativeInboxOpen(
        async ({ timings, press, pane, result, content, screen, frame, to }) => {
          const { formatShorter, place, reply, words } = replyUnderAFormattingOne(result);
          await mutationsDelivered();
          timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
          frame(216);
          to(230);
          screen.emit([elementPaint(content, 220, 210), paintedOutOfView(reply, 220)]);
          intersections.cross(reply, false, 225);
          formatShorter();
          await mutationsDelivered();
          frame(316);
          const entering = intersections.crossing(reply, true, 320);
          to(321);
          made({ pane, place, result });
          await mutationsDelivered();
          to(322);
          entering();
          to(340);
          screen.emit([elementPaint(words, 330, 318)]);
          frame(348);
          to(1_348);
          expect(screen.mark).toHaveBeenCalledTimes(1);
          const mark = screen.mark.mock.calls[0]?.[1];
          expect(mark).toMatchObject({
            missed_paint: { unpainted: ["reply"] },
            render_source: "frame_bound",
          });
          expect(mark).not.toHaveProperty("moved_into_view");
        }
      );
    } finally {
      intersections.restore();
    }
  }
);

test("an element's first intersection record never counts as its move into view", async () => {
  const intersections = drivenIntersections();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { formatShorter, reply, words } = replyUnderAFormattingOne(result);
      await mutationsDelivered();
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      to(230);
      screen.emit([elementPaint(content, 220, 210), paintedOutOfView(reply, 220)]);
      formatShorter();
      await mutationsDelivered();
      frame(316);
      to(322);
      intersections.cross(reply, true, 320);
      to(340);
      screen.emit([elementPaint(words, 330, 318)]);
      frame(348);
      to(1_348);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { incomplete: "target_unpainted", unpainted: ["reply"] },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("missed_paint.moved_unpainted");
      expect(mark).not.toHaveProperty("moved_into_view");
    });
  } finally {
    intersections.restore();
  }
});

test("a reply moved into view in a frame that painted no entry of the open is a missing observation named moved unpainted, with its lower bound", async () => {
  const intersections = drivenIntersections();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { formatShorter, reply, words } = replyUnderAFormattingOne(result);
      await mutationsDelivered();
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      to(230);
      screen.emit([elementPaint(content, 220, 210), paintedOutOfView(reply, 220)]);
      intersections.cross(reply, false, 225);
      formatShorter();
      await mutationsDelivered();
      frame(316);
      to(322);
      intersections.cross(reply, true, 320);
      to(350);
      screen.emit([elementPaint(words, 346, 334)]);
      frame(364);
      to(1_364);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: {
          incomplete: "target_unpainted",
          lower_bound: { hold: "pending_markdown", kept_view: true, ms: 216 },
          moved_unpainted: ["reply"],
          unpainted: ["reply"],
        },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("moved_into_view");
    });
  } finally {
    intersections.restore();
  }
});

test("a reply moved into view in a frame no change queued is read against that frame's own sample", async () => {
  const intersections = drivenIntersections();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const later = document.createElement("div");
      later.setAttribute(INBOX_OPEN_LATER_ATTRIBUTE, "");
      later.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
      let top = 900;
      const reply = document.createElement("p");
      reply.textContent = "A reply laid out below the fold";
      reply.setAttribute("elementtiming", tag("reply"));
      reply.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      const footer = document.createElement("p");
      footer.textContent = "A footer that stays below the fold";
      footer.setAttribute("elementtiming", tag("footer"));
      footer.getBoundingClientRect = () => new DOMRect(0, 1_200, 200, 40);
      result.append(later, reply, footer);
      await mutationsDelivered();
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      to(240);
      screen.emit([elementPaint(content, 240, 230), paintedOutOfView(reply, 240)]);
      intersections.cross(reply, false, 245);
      frame(250);
      frame(266);
      top = 100;
      frame(282);
      to(288);
      intersections.cross(reply, true, 286);
      to(290);
      screen.emit([elementPaint(footer, 280, 268)]);
      later.remove();
      await mutationsDelivered();
      frame(316);
      frame(332);
      to(1_332);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { moved_unpainted: ["reply"], unpainted: ["reply"] },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("moved_into_view");
    });
  } finally {
    intersections.restore();
  }
});

test("a reader's scroll in the frame that moved a reply into view keeps the open missing, though the reader scrolled again after it", async () => {
  const intersections = drivenIntersections();
  try {
    await withNativeInboxOpen(
      async ({ timings, press, pane, result, content, screen, frame, to }) => {
        const { formatShorter, reply, words } = replyUnderAFormattingOne(result);
        await mutationsDelivered();
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
        frame(216);
        to(230);
        screen.emit([elementPaint(content, 220, 210), paintedOutOfView(reply, 220)]);
        intersections.cross(reply, false, 225);
        formatShorter();
        await mutationsDelivered();
        to(314);
        pane.dispatchEvent(new Event("wheel", { bubbles: true }));
        pane.dispatchEvent(new Event("scroll"));
        frame(316);
        to(322);
        intersections.cross(reply, true, 320);
        to(340);
        screen.emit([elementPaint(words, 330, 318)]);
        to(400);
        pane.dispatchEvent(new Event("wheel", { bubbles: true }));
        pane.dispatchEvent(new Event("scroll"));
        frame(416);
        to(1_416);
        expect(screen.mark).toHaveBeenCalledTimes(1);
        const mark = screen.mark.mock.calls[0]?.[1];
        expect(mark).toMatchObject({
          missed_paint: { reader_scroll: { at_ms: 300 }, unpainted: ["reply"] },
          render_source: "frame_bound",
        });
        expect(mark).not.toHaveProperty("moved_into_view");
      }
    );
  } finally {
    intersections.restore();
  }
});

test("a reader's scroll while an Inbox open's native wait runs past its bound is named the reader's, not a move no frame painted", async () => {
  const intersections = drivenIntersections();
  try {
    await withNativeInboxOpen(async ({ timings, press, pane, result, screen, frame, to }) => {
      let top = 900;
      const reply = document.createElement("p");
      reply.textContent = "A reply laid out below the fold";
      reply.setAttribute("elementtiming", tag("reply"));
      reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
      reply.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
      result.append(reply);
      await mutationsDelivered();
      to(14_900);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      to(14_910);
      screen.emit([paintedOutOfView(reply, 14_905)]);
      intersections.cross(reply, false, 14_912);
      frame(14_916);
      frame(14_932);
      to(15_500);
      pane.dispatchEvent(new Event("wheel", { bubbles: true }));
      pane.dispatchEvent(new Event("scroll"));
      top = 100;
      frame(15_516);
      to(15_522);
      intersections.cross(reply, true, 15_520);
      expect(screen.mark).not.toHaveBeenCalled();
      to(15_932);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { reader_scroll: { at_ms: 15_400 }, unpainted: ["root", "reply"] },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("missed_paint.moved_unpainted");
    });
  } finally {
    intersections.restore();
  }
});

test.each([
  {
    act: "reader's resize of the window",
    made: () => window.dispatchEvent(new Event("resize")),
    named: { reader_resize: { at_ms: 214 } },
  },
  {
    act: "scroll of the reading column the watch could not tell from the page's",
    made: (pane: HTMLElement) => {
      pane.scrollTop += 50;
      pane.dispatchEvent(new Event("scroll"));
    },
    named: { ambiguous_scroll: { at_ms: 214, limit: "first_scroll" } },
  },
])(
  "a $act in the frame that moved a reply into view keeps the open missing, and its missed paint names it",
  async ({ made, named }) => {
    const intersections = drivenIntersections();
    try {
      await withNativeInboxOpen(
        async ({ timings, press, pane, result, content, screen, frame, to }) => {
          readingColumn(pane);
          const { formatShorter, reply, words } = replyUnderAFormattingOne(result);
          await mutationsDelivered();
          timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
          frame(216);
          to(230);
          screen.emit([elementPaint(content, 220, 210), paintedOutOfView(reply, 220)]);
          intersections.cross(reply, false, 225);
          formatShorter();
          await mutationsDelivered();
          to(314);
          made(pane);
          frame(316);
          to(322);
          intersections.cross(reply, true, 320);
          to(340);
          screen.emit([elementPaint(words, 330, 318)]);
          frame(348);
          to(1_348);
          expect(screen.mark).toHaveBeenCalledTimes(1);
          const mark = screen.mark.mock.calls[0]?.[1];
          expect(mark).toMatchObject({
            missed_paint: { ...named, unpainted: ["reply"] },
            render_source: "frame_bound",
          });
          expect(mark).not.toHaveProperty("missed_paint.reader_scroll");
          expect(mark).not.toHaveProperty("moved_into_view");
        }
      );
    } finally {
      intersections.restore();
    }
  }
);

test("a reply's entering-view record from before its latest paint out of view gives no credit", async () => {
  const intersections = drivenIntersections();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { formatShorter, reply, words } = replyUnderAFormattingOne(result);
      await mutationsDelivered();
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      to(230);
      screen.emit([elementPaint(content, 220, 210), paintedOutOfView(reply, 220)]);
      intersections.cross(reply, false, 225);
      formatShorter();
      await mutationsDelivered();
      frame(316);
      to(322);
      intersections.cross(reply, true, 320);
      to(324);
      result.append(reply);
      await mutationsDelivered();
      to(340);
      screen.emit([elementPaint(words, 330, 318), paintedOutOfView(reply, 336)]);
      frame(348);
      to(1_348);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      const mark = screen.mark.mock.calls[0]?.[1];
      expect(mark).toMatchObject({
        missed_paint: { unpainted: ["reply"] },
        render_source: "frame_bound",
      });
      expect(mark).not.toHaveProperty("moved_into_view");
    });
  } finally {
    intersections.restore();
  }
});

function picture(result: HTMLElement, box: () => DOMRect, loaded: () => boolean): HTMLElement {
  const image = document.createElement("img");
  image.getBoundingClientRect = box;
  Object.defineProperty(image, "complete", { get: loaded });
  Object.defineProperty(image, "naturalWidth", { get: () => (loaded() ? 640 : 0) });
  image.setAttribute("elementtiming", tag("picture"));
  result.prepend(image);
  return image;
}

test("a picture still loading at no size where it lies in view holds the open until its own paint", async () => {
  await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
    let loaded = false;
    let box = new DOMRect(0, 50, 0, 0);
    const image = picture(
      result,
      () => box,
      () => loaded
    );
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(250);
    screen.emit([elementPaint(content, 240)]);
    expect(screen.mark).not.toHaveBeenCalled();
    loaded = true;
    box = new DOMRect(0, 50, 640, 480);
    image.dispatchEvent(new Event("load"));
    to(320);
    screen.emit([elementPaint(image, 310)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 210,
          element_timing: "supported",
          press_to_mark_ms: 220,
          render_source: "element",
        },
      ],
    ]);
  });
});

test.each([
  { state: "still loading at no size below the fold", top: 900, loaded: false },
  { state: "loaded at no size in view", top: 50, loaded: true },
] as const)("a picture $state holds nothing", async ({ top, loaded }) => {
  await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
    picture(
      result,
      () => new DOMRect(0, top, 0, 0),
      () => loaded
    );
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
    frame(216);
    frame(232);
    to(250);
    screen.emit([elementPaint(content, 240)]);
    expect(screen.mark.mock.calls).toEqual([
      [
        "dispatch.inbox.open",
        {
          duration_ms: 140,
          element_timing: "supported",
          estimate_ms: 132,
          press_to_mark_ms: 150,
          render_source: "element",
        },
      ],
    ]);
  });
});

function holding(
  hold: string,
  { content, pane, result }: { content: HTMLElement; pane: HTMLElement; result: HTMLElement }
): () => void {
  const inView = (element: HTMLElement) => {
    element.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
    return element;
  };
  if (hold === "pending_markdown") {
    const reply = pendingReply();
    result.append(reply);
    return () => {
      reply.removeAttribute("data-markdown-pending");
      reply.querySelector("p")?.setAttribute("elementtiming", tag("reply"));
    };
  }
  if (hold === "picture_loading") {
    let loaded = false;
    const picture = inView(document.createElement("img"));
    Object.defineProperty(picture, "complete", { get: () => loaded });
    Object.defineProperty(picture, "naturalWidth", { get: () => (loaded ? 640 : 0) });
    picture.setAttribute("elementtiming", tag("picture"));
    result.append(picture);
    return () => {
      loaded = true;
      picture.dispatchEvent(new Event("load"));
    };
  }
  if (hold === "later_shown") {
    const later = inView(document.createElement("div"));
    later.setAttribute(INBOX_OPEN_LATER_ATTRIBUTE, "");
    result.append(later);
    return () => later.remove();
  }
  if (hold === "names_pending") {
    const byline = inView(document.createElement("span"));
    byline.setAttribute(INBOX_OPEN_NAMING_ATTRIBUTE, "");
    byline.textContent = "session-1";
    result.append(byline);
    return () => byline.removeAttribute(INBOX_OPEN_NAMING_ATTRIBUTE);
  }
  if (hold === "body_without_target") {
    const reply = inView(document.createElement("div"));
    reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
    const text = inView(document.createElement("p"));
    text.textContent = "A reply whose words are not tagged yet";
    reply.append(text);
    result.append(reply);
    return () => text.setAttribute("elementtiming", tag("reply"));
  }
  pane.append(content);
  return () => result.append(content);
}

test.each([
  { hold: "pending_markdown", kept_view: true },
  { hold: "picture_loading", kept_view: true },
  { hold: "later_shown", kept_view: true },
  { hold: "names_pending", kept_view: false },
  { hold: "body_without_target", kept_view: false },
  { hold: "no_body", kept_view: false },
] as const)(
  "a missing observation released from $hold carries the press to that release as its lower bound",
  async ({ hold, kept_view }) => {
    await withNativeInboxOpen(
      async ({ timings, press, result, content, pane, screen, frame, to }) => {
        const release = holding(hold, { content, pane, result });
        await mutationsDelivered();
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
        frame(216);
        frame(232);
        to(700);
        release();
        await mutationsDelivered();
        frame(716);
        frame(732);
        to(2_000);
        expect(screen.mark).toHaveBeenCalledTimes(1);
        expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({
          missed_paint: {
            incomplete: "target_unpainted",
            lower_bound: { hold, kept_view, ms: 616 },
          },
          render_source: "frame_bound",
        });
      }
    );
  }
);

const WAITING_WORDS = "Words the engine draws.";

function holdTheEngine(): { readonly load: () => void; readonly restore: () => void } {
  const answer = markdownEngine.renderWithEngine;
  const waiting: (() => void)[] = [];
  let loaded = false;
  const held = spyOn(markdownEngine, "renderWithEngine").mockImplementation((...call) => {
    if (loaded || call[0] !== WAITING_WORDS) return answer(...call);
    let cancel: (() => void) | undefined;
    let cancelled = false;
    waiting.push(() => {
      if (!cancelled) cancel = answer(...call);
    });
    return () => {
      cancelled = true;
      cancel?.();
    };
  });
  return {
    load: () => {
      loaded = true;
      for (const run of waiting.splice(0)) run();
    },
    restore: () => held.mockRestore(),
  };
}

const RESOLVED_ASK: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "alice", kind: "user" },
  block_id: null,
  created_at: "2026-09-10T09:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Should we ship the release behind a flag?",
  resolution: {
    actor: { id: "alice", kind: "user" },
    at: "2026-09-10T11:00:00Z",
    kind: "resolved",
    reason: WAITING_WORDS,
  },
  state: "resolved",
  urgency: "low",
};

async function withWaitingBody(
  body: (page: {
    readonly load: () => Promise<void>;
    readonly leave: () => void;
    readonly result: HTMLElement;
    readonly screen: ReturnType<typeof mockFirstScreen>;
    readonly frame: (at: number) => void;
    readonly to: (at: number, reads?: number) => void;
  }) => Promise<void>,
  waiting: "block" | "inline" | "reason" = "block"
): Promise<void> {
  await markdownEngine.warmMarkdownRenderer();
  const engine = holdTheEngine();
  const layout = spyOn(Element.prototype, "getBoundingClientRect");
  try {
    await withNativeInboxOpen(async (page) => {
      const { timings, press, result, content, pane, screen, frame, to } = page;
      if (waiting !== "inline") pane.append(content);
      layout.mockImplementation(function (this: Element) {
        if (!result.contains(this)) return new DOMRect(0, 0, 0, 0);
        return this === result || this.textContent !== ""
          ? new DOMRect(0, 0, 200, 40)
          : new DOMRect(0, 0, 0, 0);
      });
      const holder = document.createElement("div");
      result.append(holder);
      const words = createElement(MarkdownBody, {
        markdown: WAITING_WORDS,
        taskComments: WHOLE_TEXT,
        tree: displayTree(WAITING_WORDS),
        variant: waiting === "block" ? "block" : "inline",
      });
      const drawn =
        waiting === "block"
          ? words
          : waiting === "inline"
            ? createElement(InboxOpenTextBox, {
                children: createElement(Fragment, null, "Resolved by planner - ", words),
                identifier: tag("reason"),
              })
            : createElement(
                MemoryRouter,
                null,
                createElement(AskCompletionCard, {
                  artifactSlug: undefined,
                  ask: RESOLVED_ASK,
                  edits: [],
                })
              );
      const view = renderWithQueries(
        createElement(
          InboxOpenGenerationContext,
          { value: "1" },
          createElement(InboxOpenPaintScope, {
            children: drawn,
            threadId: "row-1",
          })
        ),
        { container: holder }
      );
      try {
        await mutationsDelivered();
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
        await body({
          leave: () => {
            Object.defineProperty(document, "hidden", { configurable: true, value: true });
            document.dispatchEvent(new Event("visibilitychange"));
          },
          load: () =>
            act(async () => {
              engine.load();
              await mutationsDelivered();
            }),
          frame,
          result,
          screen,
          to,
        });
      } finally {
        view.unmount();
      }
    });
  } finally {
    layout.mockRestore();
    engine.restore();
  }
}

test.each([
  { waiting: "block", what: "body" },
  { waiting: "inline", what: "only waiting body, an inline one," },
] as const)(
  "an Inbox open whose $what waited for its engine, left before its native paint, is bounded below by that body's pending hold",
  async ({ waiting }) => {
    await withWaitingBody(async ({ load, leave, screen, frame, to }) => {
      frame(216);
      frame(232);
      to(500);
      await load();
      frame(516);
      frame(532);
      to(800);
      leave();
      to(1_532);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({
        missed_paint: {
          incomplete: "target_unpainted",
          lower_bound: { hold: "pending_markdown", kept_view: true, ms: 416 },
        },
        render_source: "frame_bound",
      });
    }, waiting);
  }
);

test("an Inbox open left while its body still waits for its engine takes no estimate and sends no mark", async () => {
  await withWaitingBody(async ({ leave, screen, frame, to }) => {
    frame(216);
    frame(232);
    to(800);
    leave();
    to(20_000);
    expect(screen.mark).not.toHaveBeenCalled();
  });
});

test("an Inbox open whose resolved ask's reason waited for its engine ends no earlier than the paint of the reason's box after its words are drawn", async () => {
  await withWaitingBody(async ({ load, result, screen, frame, to }) => {
    const painted = new Set<Element>();
    const paint = (at: number) => {
      const drawn = [...result.querySelectorAll(`[elementtiming^="${PREFIX}"]`)].filter(
        (element) => element.textContent !== "" && !painted.has(element)
      );
      for (const element of drawn) painted.add(element);
      screen.emit(drawn.map((element) => elementPaint(element, at)));
    };
    frame(216);
    frame(232);
    to(250);
    paint(240);
    to(500);
    expect(screen.mark, "the open ended while the reason was still empty").not.toHaveBeenCalled();
    await load();
    frame(516);
    frame(532);
    to(560);
    paint(550);
    to(600);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({
      duration_ms: 450,
      render_source: "element",
    });
  }, "reason");
});

test("an Inbox open whose decision's record in its block holds no question, option or reason ends at its state label's paint", async () => {
  const layout = spyOn(Element.prototype, "getBoundingClientRect");
  try {
    await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
      layout.mockImplementation(function (this: Element) {
        if (!result.contains(this)) return new DOMRect(0, 0, 0, 0);
        return this === result || this.textContent !== ""
          ? new DOMRect(0, 0, 200, 40)
          : new DOMRect(0, 0, 0, 0);
      });
      const holder = document.createElement("div");
      result.append(holder);
      const record: Ask = {
        ...RESOLVED_ASK,
        resolution: {
          actor: { id: "alice", kind: "user" },
          at: "2026-09-10T11:00:00Z",
          kind: "resolved",
          reason: "",
        },
      };
      const view = renderWithQueries(
        createElement(
          MemoryRouter,
          null,
          createElement(
            InboxOpenGenerationContext,
            { value: "1" },
            createElement(InboxOpenPaintScope, {
              children: createElement(AskCompletionCard, {
                artifactSlug: undefined,
                ask: record,
                edits: [],
                frame: "block",
              }),
              threadId: "row-1",
            })
          )
        ),
        { container: holder }
      );
      try {
        await mutationsDelivered();
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
        frame(216);
        frame(232);
        to(250);
        screen.emit(
          [...result.querySelectorAll(`[elementtiming^="${PREFIX}"]`)].map((element) =>
            elementPaint(element, 240)
          )
        );
        to(2_000);
        expect(screen.mark).toHaveBeenCalledTimes(1);
        expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({
          duration_ms: 140,
          render_source: "element",
        });
      } finally {
        view.unmount();
      }
    });
  } finally {
    layout.mockRestore();
  }
});

test.each([
  { part: "an empty part of a shown body", tagged: false },
  { part: "an empty tagged part outside any body", tagged: true },
] as const)(
  "an Inbox open with $part still formatting takes no frame bound until that part is drawn",
  async ({ tagged }) => {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      let width = 0;
      const label = document.createElement("span");
      label.setAttribute("data-markdown-pending", "true");
      label.getBoundingClientRect = () => new DOMRect(0, 10, width, 16);
      if (tagged) {
        label.setAttribute("elementtiming", tag("label"));
        result.append(label);
      } else {
        content.append(label);
      }
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, NO_READ, PREFIX);
      frame(216);
      frame(232);
      to(1_300);
      expect(screen.mark).not.toHaveBeenCalled();
      label.removeAttribute("data-markdown-pending");
      label.textContent = "Ship";
      width = 40;
      await mutationsDelivered();
      frame(1_316);
      to(1_340);
      screen.emit([elementPaint(content, 1_320), ...(tagged ? [elementPaint(label, 1_320)] : [])]);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 1_220,
            element_timing: "supported",
            press_to_mark_ms: 1_240,
            render_source: "element",
          },
        ],
      ]);
    });
  }
);
