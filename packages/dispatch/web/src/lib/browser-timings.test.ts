import { expect, spyOn, test } from "bun:test";
import type { RumEvent } from "@datadog/browser-rum-slim";
import type { AgentStreamFrame } from "@legion/contracts";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";

import { spyOnTimingMarks } from "../__tests__/first-screen-timing";
import { nextFrame } from "../__tests__/frames";
import { createApiClient } from "../api/client";
import { buildIssuePath } from "../features/refs/page-routes";
import {
  beginNamedPress,
  identifyBrowserUser,
  recordSendPress,
  registerNamedWrite,
  startBrowserVisit,
  trackLiveDisplay,
} from "./browser-timings";
import * as rum from "./rum";
import { readRumConfig, scrubRumEvent } from "./rum";
import { displayTiming } from "./timing-contract";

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
