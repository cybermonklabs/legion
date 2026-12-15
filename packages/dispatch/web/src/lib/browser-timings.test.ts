import { expect, jest, spyOn, test } from "bun:test";
import type { RumEvent } from "@datadog/browser-rum-slim";
import type { AgentStreamFrame } from "@legion/contracts";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";

import { elementPaint, mockFirstScreen } from "../__tests__/first-screen-timing";
import { nextFrame } from "../__tests__/frames";
import { installIntersectionObserver } from "../__tests__/intersection-observer";
import { createApiClient } from "../api/client";
import { buildIssuePath } from "../features/refs/page-routes";
import {
  BrowserDraws,
  type Draw,
  type InboxOpenRenewalEvent,
  latestInboxPaint,
} from "./browser-timing-draws";
import type * as BrowserTimings from "./browser-timings";
import {
  beginNamedPress,
  identifyBrowserUser,
  recordSendPress,
  registerNamedWrite,
  startBrowserVisit,
  timeNamedWrite,
  trackLiveDisplay,
} from "./browser-timings";
import { renewInboxOpenBodies, renewInboxOpenContent } from "./inbox-open-paint";
import * as rum from "./rum";
import { readRumConfig, scrubRumEvent } from "./rum";
import {
  displayTiming,
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_OPEN_LATER_ATTRIBUTE,
  INBOX_OPEN_NAMING_ATTRIBUTE,
  INBOX_RENEWAL_OUTCOME,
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

test("buffered resources use the SDK's navigation-relative start, not the event date", () => {
  const event = {
    date: 1_800_000_000_000,
    resource: { url: "https://example.test/asset" },
    type: "resource",
  } as unknown as RumEvent;
  expect(scrubRumEvent(event, undefined, resourceContext(41))).toBeFalse();
  expect(scrubRumEvent(event, 0, resourceContext(0))).toBeTrue();
  expect(scrubRumEvent(event, 42, resourceContext(41))).toBeFalse();
  expect(scrubRumEvent(event, 42, resourceContext(42))).toBeFalse();
  expect(scrubRumEvent(event, 42, resourceContext(43))).toBeTrue();
});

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

test("an off-page answer keeps the Send press route, but retries and docked Sends give no time", async () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const url = location.href;
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const session = "live-session";
  const main = document.createElement("main");
  main.id = "main-content";
  const front = document.createElement("div");
  front.dataset.sessionId = session;
  main.append(front);
  document.body.append(main);
  const live = "/agents/:sessionId/live";
  const open = (path: string, pattern: string, liveSession: string | null) => {
    front.dataset.front = String(liveSession !== null);
    history.replaceState(null, "", path);
    startBrowserVisit(path, pattern, liveSession === null ? undefined : "live", undefined);
  };
  const id = "00000000-0000-4000-8000-000000000001";
  const body = { body: "Fixture", delivery: "steer" } as const;
  const answer = Promise.withResolvers<Response>();
  const client = createApiClient(() => answer.promise);
  try {
    open(`/agents/${session}/live`, live, session);
    recordSendPress(session, "delayed", performance.now() - 1);
    const pending = client.createAgentMessage(session, body, { key: "delayed" });
    open("/", "/", null);
    answer.resolve(Response.json({ id }, { status: 201 }));
    await pending;
    expect(mark).toHaveBeenCalledTimes(1);
    expect(mark).toHaveBeenLastCalledWith("dispatch.send", {
      duration_ms: expect.any(Number),
      message_id: id,
      request_attempts: 1,
      send_view: live,
    });

    recordSendPress(session, "docked", performance.now() - 1);
    const answered = createApiClient(async () => Response.json({ id }, { status: 201 }));
    await answered.createAgentMessage(session, body, { key: "docked" });
    expect(mark).toHaveBeenCalledTimes(1);

    open(`/agents/${session}/live`, live, session);
    recordSendPress(session, "retried", performance.now() - 1);
    let requests = 0;
    const retrying = createApiClient(
      async (input) =>
        ++requests === 1
          ? Response.json(
              { code: "NOT_FOUND", error: `no route for POST ${input}` },
              { status: 404 }
            )
          : Response.json({ id }, { status: 201 }),
      undefined,
      async () => {}
    );
    await retrying.createAgentMessage(session, body, { key: "retried" });
    expect(requests).toBe(2);
    expect(mark).toHaveBeenLastCalledWith("dispatch.send", {
      message_id: id,
      request_attempts: 2,
      send_view: live,
    });

    recordSendPress(session, "replayed", performance.now() - 1);
    const replaying = createApiClient(async () =>
      Response.json({ id }, { headers: { "Idempotency-Replayed": "?1" }, status: 201 })
    );
    await replaying.createAgentMessage(session, body, { key: "replayed" });
    expect(mark).toHaveBeenCalledTimes(3);
    expect(mark).toHaveBeenLastCalledWith("dispatch.send", {
      message_id: id,
      request_attempts: 2,
      send_view: live,
    });
  } finally {
    identifyBrowserUser(undefined);
    main.remove();
    history.replaceState(null, "", url);
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    startView.mockRestore();
    reset.mockRestore();
    mark.mockRestore();
    tracking.mockRestore();
  }
});

test("named Send keeps a visible saved turn across navigation and needs a fresh server timing ID or a replay that says so", async () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const originalURL = location.href;
  const main = document.createElement("main");
  main.id = "main-content";
  const front = document.createElement("div");
  front.dataset.front = "true";
  main.append(front);
  document.body.append(main);
  const session = "timing-fixture";
  front.dataset.sessionId = session;
  const path = `/agents/${session}/live`;
  const body = { body: "Not telemetry", delivery: "steer" } as const;
  const id = "00000000-0000-4000-8000-000000000001";
  const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
  const timingHeaders = { [DISPATCH_TIMING_ID_HEADER]: timingId };
  const send = (key: string, response: Promise<Response>) => {
    registerNamedWrite(
      key,
      beginNamedPress("dispatch.agent-live.send", {
        isTrusted: true,
        target: front,
        timeStamp: performance.now() - 1,
        type: "click",
      })
    );
    return createApiClient((_input, init) => {
      const headers = new Headers(init?.headers);
      expect(headers.get(DISPATCH_TIMING_HEADER)).toBe("1");
      expect(headers.has(DISPATCH_TIMING_ID_HEADER)).toBe(false);
      return response;
    }).createAgentMessage(session, body, { key });
  };
  const saved = (id: string, headers: HeadersInit = timingHeaders) =>
    Response.json({ id }, { headers, status: 201 });
  const draw = (turn: string, role = "user", host = front) => {
    const row = document.createElement("div");
    row.dataset.messageId = turn;
    if (role !== "held") row.dataset.agentTurn = role;
    const text = document.createElement("p");
    text.setAttribute("elementtiming", "agent-live-content");
    text.textContent = "Result";
    text.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
    row.append(text);
    host.append(row);
  };
  try {
    history.replaceState(null, "", path);
    startBrowserVisit(path, "/agents/:sessionId/live", "live", undefined);
    const answer = Promise.withResolvers<Response>();
    const pending = send("fresh", answer.promise);
    draw("pending:fresh", "held");
    await nextFrame();
    expect(mark).not.toHaveBeenCalled();
    answer.resolve(saved(id));
    await pending;
    draw(`dispatch:${id}`, "assistant");
    await nextFrame();
    await nextFrame();
    expect(mark).not.toHaveBeenCalled();
    draw(`dispatch:${id}`);
    await nextFrame();
    await nextFrame();
    await nextFrame();
    expect(mark).toHaveBeenCalledTimes(1);
    expect(mark).toHaveBeenCalledWith("dispatch.agent-live.send", {
      duration_ms: expect.any(Number),
      press_to_mark_ms: expect.any(Number),
      render_bound_ms: expect.any(Number),
      render_source: "frame_bound",
      request_id: timingId,
      request_ms: expect.any(Number),
      request_route: "/api/v1/agents/{session_id}/messages",
    });

    // Dispatch's replay of the answer it kept for the key answers the run: its mark says so and
    // counts the attempts, and names the replay's own timing ID.
    const replayed = "00000000-0000-4000-8000-000000000015";
    await send(
      "replay",
      Promise.resolve(saved(replayed, { ...timingHeaders, "Idempotency-Replayed": "?1" }))
    );
    draw(`dispatch:${replayed}`);
    for (let frame = 0; frame < 4; frame++) await nextFrame();
    expect(mark).toHaveBeenCalledTimes(2);
    expect(mark).toHaveBeenLastCalledWith(
      "dispatch.agent-live.send",
      expect.objectContaining({
        request_attempts: 1,
        request_id: timingId,
        request_replayed: true,
        request_route: "/api/v1/agents/{session_id}/messages",
      })
    );

    const notFresh: [key: string, headers: HeadersInit][] = [
      ["old-server", {}],
      ["invalid-id", { [DISPATCH_TIMING_ID_HEADER]: "not a UUID" }],
      ["upper-case-id", { [DISPATCH_TIMING_ID_HEADER]: timingId.toUpperCase() }],
      ["multiple-ids", { [DISPATCH_TIMING_ID_HEADER]: `${timingId}, ${timingId}` }],
      ["redirect", timingHeaders],
    ];
    for (const [index, [key, headers]] of notFresh.entries()) {
      const turn = `00000000-0000-4000-8000-${String(index + 2).padStart(12, "0")}`;
      const response = saved(turn, headers);
      if (key === "redirect") Object.defineProperty(response, "redirected", { value: true });
      await send(key, Promise.resolve(response));
      draw(`dispatch:${turn}`);
    }
    const failed = "00000000-0000-4000-8000-000000000010";
    await expect(
      send(
        "failed",
        Promise.resolve(
          Response.json(
            { code: "UNAVAILABLE", error: "down", id: failed },
            { headers: timingHeaders, status: 503 }
          )
        )
      )
    ).rejects.toThrow();
    draw(`dispatch:${failed}`);

    const drawn = Promise.withResolvers<Response>();
    const confirming = send("drawn-before-leaving", drawn.promise);
    const beforeLeaving = "00000000-0000-4000-8000-000000000012";
    const confirmedTimingId = "cd548a3f-ddda-4abb-91ef-3f0e43764e5a";
    await nextFrame();
    draw(`dispatch:${beforeLeaving}`);
    for (let frame = 0; frame < 4; frame++) await nextFrame();
    expect(mark).toHaveBeenCalledTimes(2);
    history.replaceState(null, "", "/");
    startBrowserVisit("/", "/", undefined, undefined);
    front.replaceChildren();
    drawn.resolve(saved(beforeLeaving, { [DISPATCH_TIMING_ID_HEADER]: confirmedTimingId }));
    await confirming;
    expect(mark).toHaveBeenCalledTimes(3);
    expect(mark).toHaveBeenLastCalledWith(
      "dispatch.agent-live.send",
      expect.objectContaining({
        press_view: "/agents/:sessionId/live",
        request_id: confirmedTimingId,
      })
    );
    const measured = mark.mock.calls.at(-1)?.[1];
    if (measured === undefined || !("press_to_mark_ms" in measured)) {
      throw new Error("Expected the saved Send's named-press timing");
    }
    expect(measured.duration_ms).toBeLessThan(measured.press_to_mark_ms);

    history.replaceState(null, "", path);
    startBrowserVisit(path, "/agents/:sessionId/live", "live", undefined);
    const left = Promise.withResolvers<Response>();
    const sending = send("left", left.promise);
    history.replaceState(null, "", "/");
    startBrowserVisit("/", "/", undefined, undefined);
    const afterLeaving = "00000000-0000-4000-8000-000000000011";
    left.resolve(saved(afterLeaving));
    await sending;
    draw(`dispatch:${afterLeaving}`);
    await nextFrame();
    await nextFrame();
    expect(mark).toHaveBeenCalledTimes(3);

    history.replaceState(null, "", path);
    startBrowserVisit(path, "/agents/:sessionId/live", "live", undefined);
    front.dataset.front = "false";
    const otherFront = document.createElement("div");
    otherFront.dataset.front = "true";
    otherFront.dataset.sessionId = "another-session";
    main.append(otherFront);
    const wrongSession = "00000000-0000-4000-8000-000000000013";
    await send("wrong-front-session", Promise.resolve(saved(wrongSession)));
    draw(`dispatch:${wrongSession}`);
    for (let frame = 0; frame < 4; frame++) await nextFrame();
    expect(mark).toHaveBeenCalledTimes(3);

    otherFront.remove();
    front.dataset.front = "true";
    const otherView = document.createElement("div");
    otherView.dataset.front = "false";
    otherView.dataset.sessionId = "background-session";
    main.append(otherView);
    const old = "00000000-0000-4000-8000-000000000014";
    draw(`dispatch:${old}`, "assistant", otherView);
    const remount = Promise.withResolvers<Response>();
    const pendingRemount = send("prior-draw-in-another-view", remount.promise);
    otherView.remove();
    draw(`dispatch:${old}`);
    for (let frame = 0; frame < 4; frame++) await nextFrame();
    remount.resolve(saved(old));
    await pendingRemount;
    expect(mark).toHaveBeenCalledTimes(3);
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

test("a live Send's own row, which keeps its id after storage, is saved once it names its stored message and is not held", async () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const originalURL = location.href;
  const main = document.createElement("main");
  main.id = "main-content";
  const front = document.createElement("div");
  front.dataset.front = "true";
  const session = "kept-send-fixture";
  front.dataset.sessionId = session;
  main.append(front);
  document.body.append(main);
  const path = `/agents/${session}/live`;
  const id = "00000000-0000-4000-8000-000000000021";
  const earlier = "00000000-0000-4000-8000-000000000022";
  const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
  // `UserMessage` draws the person's Send under its `send:` id from the press on.
  const sendRow = (rowKey: string) => {
    const row = document.createElement("div");
    row.dataset.agentTurn = "user";
    row.dataset.messageId = `send:${rowKey}`;
    row.dataset.sendHeld = "";
    const text = document.createElement("p");
    text.setAttribute("elementtiming", "agent-live-content");
    text.textContent = "Kept";
    text.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
    row.append(text);
    front.append(row);
    return row;
  };
  const frames = async (count: number) => {
    for (let frame = 0; frame < count; frame++) await nextFrame();
  };
  try {
    history.replaceState(null, "", path);
    startBrowserVisit(path, "/agents/:sessionId/live", "live", undefined);
    // A Send saved before this press names its message too, and is no candidate.
    const before = sendRow("earlier");
    before.dataset.dispatchTurn = `dispatch:${earlier}`;
    delete before.dataset.sendHeld;
    const answer = Promise.withResolvers<Response>();
    registerNamedWrite(
      "kept",
      beginNamedPress("dispatch.agent-live.send", {
        isTrusted: true,
        target: front,
        timeStamp: performance.now() - 1,
        type: "click",
      })
    );
    const sending = createApiClient(() => answer.promise).createAgentMessage(
      session,
      { body: "Not telemetry", delivery: "steer" },
      { key: "kept" }
    );
    const row = sendRow("kept");
    await frames(2);
    // The read can name the stored message while the write is still out: still held.
    row.dataset.dispatchTurn = `dispatch:${id}`;
    answer.resolve(
      Response.json({ id }, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId }, status: 201 })
    );
    await sending;
    await frames(3);
    expect(mark).not.toHaveBeenCalled();
    delete row.dataset.sendHeld;
    await frames(3);
    expect(mark).toHaveBeenCalledTimes(1);
    expect(mark).toHaveBeenCalledWith(
      "dispatch.agent-live.send",
      expect.objectContaining({ render_source: "frame_bound", request_id: timingId })
    );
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

test("an Inbox read opts in on every attempt for its press and joins the answering attempt's timing ID", async () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const originalURL = location.href;
  const press = () =>
    beginNamedPress("dispatch.inbox.open", {
      isTrusted: true,
      target: null,
      timeStamp: performance.now() - 1,
      type: "click",
    });
  const path = "/api/v1/asks/fixture";
  const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
  const requests: Headers[] = [];
  const answer = { ask: { id: "fixture" } };
  const client = createApiClient(
    async (input, init) => {
      expect(input).toBe(path);
      requests.push(new Headers(init?.headers));
      await nextFrame();
      if (requests.length === 3) {
        return Response.json(
          { code: "NOT_FOUND", error: `${NO_ROUTE_MESSAGE_PREFIX} ${path}` },
          { status: 404 }
        );
      }
      return Response.json(answer, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId } });
    },
    undefined,
    async () => {}
  );
  try {
    history.replaceState(null, "", "/");
    startBrowserVisit("/", "/", "inbox", undefined);
    expect((await client.getAsk("fixture")).ask.id).toBe(answer.ask.id);
    const fresh = press();
    expect((await client.getAsk("fixture", fresh)).ask.id).toBe(answer.ask.id);
    expect(fresh?.request).toEqual({
      attempts: 1,
      fields: {
        request_id: timingId,
        request_ms: expect.any(Number),
        request_route: "/api/v1/asks/{id}",
      },
    });
    // The transport asks again after a no-route answer, and that attempt is timed too.
    const retried = press();
    expect((await client.getAsk("fixture", retried)).ask.id).toBe(answer.ask.id);
    expect(retried?.request).toEqual({
      attempts: 2,
      fields: {
        request_id: timingId,
        request_ms: expect.any(Number),
        request_route: "/api/v1/asks/{id}",
      },
    });
    expect(requests.map((headers) => headers.get(DISPATCH_TIMING_HEADER))).toEqual([
      null,
      "1",
      "1",
      "1",
    ]);
    expect(requests.some((headers) => headers.has(DISPATCH_TIMING_ID_HEADER))).toBe(false);
  } finally {
    identifyBrowserUser(undefined);
    history.replaceState(null, "", originalURL);
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    startView.mockRestore();
    reset.mockRestore();
    tracking.mockRestore();
  }
});

test.each(["unique", "ambiguous", "identity change"] as const)(
  "a measured draw across navigation keeps only a unique Event Timing match (%s)",
  async (outcome) => {
    // Each case needs its own page-lifetime observer and pending press state.
    const timings: typeof BrowserTimings = await import(`./browser-timings.ts?event-${outcome}`);
    const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
    const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
    const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
    const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
    const observer = Object.getOwnPropertyDescriptor(globalThis, "PerformanceObserver");
    const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
    const originalURL = location.href;
    const main = document.createElement("main");
    main.id = "main-content";
    document.body.append(main);
    const issueKey = "EXAMPLE-1";
    const path = `/issues/${issueKey}`;
    const route = "/api/v1/issues/{key}/comments";
    const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
    const id = "00000000-0000-4000-8000-000000000021";
    const records: object[] = [];
    class EventObserver {
      static readonly supportedEntryTypes = ["event"];
      observe() {}
      takeRecords() {
        return records.splice(0);
      }
    }

    try {
      Object.defineProperty(globalThis, "PerformanceObserver", {
        configurable: true,
        value: EventObserver,
      });
      Object.defineProperty(document, "hidden", { configurable: true, value: false });
      history.replaceState(null, "", path);
      timings.observeBrowserTimings();
      timings.startBrowserVisit(path, "/issues/:key/*", undefined, issueKey);
      const started = Math.floor(performance.now()) - 20;
      const press = timings.beginNamedPress(
        "dispatch.issue.comment",
        { isTrusted: true, target: main, timeStamp: started, type: "click" },
        issueKey
      );
      expect(press).toBeDefined();
      timings.registerNamedWrite("comment", press);
      const timing = timings.timeNamedWrite("comment", route);
      if (timing === undefined) throw new Error("Comment request was not tracked");
      expect(timing.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);
      const row = document.createElement("div");
      row.dataset.issueCommentResult = id;
      row.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
      main.append(row);
      for (const _ of [0, 1, 2, 3]) await nextFrame();
      expect(mark).not.toHaveBeenCalled();
      const entry = {
        duration: 16,
        name: "click",
        processingEnd: started + 6,
        processingStart: started + 2,
        startTime: started,
        target: main,
      };
      records.push(entry);
      if (outcome === "ambiguous") records.push({ ...entry });
      for (const nextPath of ["/", "/projects"]) {
        history.replaceState(null, "", nextPath);
        timings.startBrowserVisit(nextPath, nextPath, undefined, undefined);
      }
      if (outcome === "identity change") timings.identifyBrowserUser(undefined);
      const response = new Response(null, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId } });
      timing.received(response);
      timing.answered(response, { id });
      if (outcome === "identity change") {
        expect(mark).not.toHaveBeenCalled();
        return;
      }
      expect(mark).toHaveBeenCalledTimes(1);
      expect(mark).toHaveBeenCalledWith(
        "dispatch.issue.comment",
        expect.objectContaining({ press_view: "/issues/:key/*", request_id: timingId })
      );
      if (outcome === "unique") {
        expect(mark.mock.calls[0]?.[1]).toMatchObject({
          event_duration_ms: 16,
          input_delay_ms: 2,
          presentation_ms: 10,
          processing_ms: 4,
        });
      } else {
        expect(mark.mock.calls[0]?.[1]).not.toHaveProperty("event_duration_ms");
      }
    } finally {
      timings.identifyBrowserUser(undefined);
      main.remove();
      history.replaceState(null, "", originalURL);
      if (observer === undefined) Reflect.deleteProperty(globalThis, "PerformanceObserver");
      else Object.defineProperty(globalThis, "PerformanceObserver", observer);
      if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
      else Object.defineProperty(document, "hidden", hidden);
      startView.mockRestore();
      reset.mockRestore();
      mark.mockRestore();
      tracking.mockRestore();
    }
  }
);

test("only an issue Conversation answer marks its own visible completion", async () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const originalURL = location.href;
  const main = document.createElement("main");
  main.id = "main-content";
  const spec = document.createElement("section");
  spec.id = "issue-spec-panel";
  const conversation = document.createElement("section");
  conversation.id = "issue-conversation-panel";
  main.append(spec, conversation);
  const margin = document.createElement("aside");
  margin.dataset.testid = "desktop-margin-shell";
  document.body.append(main, margin);
  const issueKey = "EXAMPLE-1";
  const path = buildIssuePath({ key: issueKey, kind: "conversation" });
  const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
  const id = "00000000-0000-4000-8000-000000000021";
  const pressIn = (host: HTMLElement) => {
    const form = document.createElement("form");
    form.dataset.askAnswerForm = id;
    host.append(form);
    const button = document.createElement("button");
    form.append(button);
    return beginNamedPress(
      "dispatch.issue.answer",
      { isTrusted: true, target: button, timeStamp: performance.now() - 1, type: "click" },
      issueKey
    );
  };
  try {
    history.replaceState(null, "", path);
    startBrowserVisit(path, "/issues/:key/*", "issue", issueKey);
    expect(pressIn(margin)).toBeUndefined();
    expect(pressIn(spec)).toBeUndefined();
    const press = pressIn(conversation);
    if (press === undefined) throw new Error("Conversation answer was not tracked");
    const at = "2026-09-10T00:01:00Z";
    registerNamedWrite("answer", press);
    const timing = timeNamedWrite("answer", "/api/v1/asks/{id}/answer");
    if (timing === undefined) throw new Error("Answer request was not tracked");
    expect(timing.attempt()).toEqual([DISPATCH_TIMING_HEADER, "1"]);

    // A live update draws the completion before the POST can confirm it.
    const result = document.createElement("p");
    result.dataset.askAnswerAt = at;
    result.dataset.askAnswerResult = id;
    result.textContent = "Answered";
    result.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
    conversation.append(result);
    for (const _ of [0, 1, 2, 3]) await nextFrame();
    expect(mark).not.toHaveBeenCalled();

    const response = new Response(null, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId } });
    timing.received(response);
    timing.answered(response, { answer: { at }, id, state: "answered" });
    expect(mark).toHaveBeenCalledTimes(1);
    expect(mark).toHaveBeenCalledWith(
      "dispatch.issue.answer",
      expect.objectContaining({
        issue_key: issueKey,
        request_id: timingId,
        request_route: "/api/v1/asks/{id}/answer",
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
  "previous answer in the form",
  "completion present before the request",
  "wrong ask in the response",
  "wrong ask in the DOM",
  "different timestamp for the same ask",
  "matching completion outside Conversation",
  "new completion after editing an answer",
])("a named answer joins only the fresh completion (%s)", async (other) => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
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

test.each(["element", "timeout", "hidden", "hidden early", "navigation", "sign-out"] as const)(
  "first-screen mark on %s uses only an observed paint or a saved frame bound",
  async (outcome) => {
    // A static import would share the page-lifetime observer across cases.
    const timings: typeof BrowserTimings = await import(`./browser-timings.ts?${outcome}`);
    const main = document.createElement("main");
    main.id = "main-content";
    const content = document.createElement("p");
    content.setAttribute("elementtiming", "inbox-content");
    content.getBoundingClientRect = () => new DOMRect(0, 0, 20, 20);
    main.append(content);

    const screen = mockFirstScreen(main, content, 20, (callback) => {
      expect(callback).toBeDefined();
    });
    const { mark, now } = screen;
    try {
      screen.observe("/", timings.observeBrowserTimings);
      timings.startBrowserVisit("/", "/", "inbox", undefined);
      screen.runFrame(16);
      if (outcome !== "hidden early") screen.runFrame(32);
      expect(mark).not.toHaveBeenCalled();

      if (outcome === "element") {
        jest.advanceTimersByTime(65);
        now.mockReturnValue(97);
        screen.emitPaint();
        expect(mark).toHaveBeenCalledWith("dispatch.first-screen", {
          duration_ms: 20,
          render_source: "element",
        });
      } else if (outcome === "timeout") {
        jest.advanceTimersByTime(999);
        expect(mark).not.toHaveBeenCalled();
        jest.advanceTimersByTime(1);
      } else if (outcome === "hidden" || outcome === "hidden early") {
        Object.defineProperty(document, "hidden", { configurable: true, value: true });
        document.dispatchEvent(new Event("visibilitychange"));
        expect(screen.pendingFrame).toBeUndefined();
      } else if (outcome === "navigation") {
        history.replaceState(null, "", "/settings");
        timings.startBrowserVisit("/settings", "/settings", undefined, undefined);
      } else {
        timings.identifyBrowserUser(undefined);
      }
      if (outcome === "hidden" || outcome === "timeout") {
        expect(mark).toHaveBeenCalledWith("dispatch.first-screen", {
          duration_ms: 32,
          render_bound_ms: 16,
          render_source: "frame_bound",
        });
      }

      now.mockReturnValue(2_000);
      jest.advanceTimersByTime(2_000);
      screen.emitPaint();
      expect(mark).toHaveBeenCalledTimes(
        outcome === "element" || outcome === "hidden" || outcome === "timeout" ? 1 : 0
      );
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

test.each(["before the visit starts", "while the watch is running"] as const)(
  "an Inbox settled without content %s ends only its current watch, with no bound or late paint",
  async (settled) => {
    // Each case needs its own visit and observer, independent of the process's other timing rows.
    const timings: typeof BrowserTimings = await import(
      `./browser-timings.ts?without-content-${settled}`
    );
    const main = document.createElement("main");
    main.id = "main-content";
    const content = document.createElement("p");
    content.setAttribute("elementtiming", "inbox-content");
    const screen = mockFirstScreen(main, content, 20);
    const releaseOtherScreen = timings.holdFirstScreenWithoutContent("issue");
    let release: (() => void) | undefined;
    try {
      screen.observe("/", timings.observeBrowserTimings);
      if (settled === "before the visit starts") {
        release = timings.holdFirstScreenWithoutContent("inbox");
      }
      timings.startBrowserVisit("/", "/", "inbox", undefined);
      if (settled === "while the watch is running") {
        // A hold of another screen cannot end this watch.
        expect(screen.pendingFrame).toBeDefined();
        release = timings.holdFirstScreenWithoutContent("inbox");
      }
      expect(screen.pendingFrame).toBeUndefined();
      main.append(content);
      screen.now.mockReturnValue(30);
      screen.emitPaint();
      expect(screen.mark).not.toHaveBeenCalled();
      jest.advanceTimersByTime(16_000);
      screen.now.mockReturnValue(16_030);
      screen.emitPaint();
      expect(screen.mark).not.toHaveBeenCalled();

      release?.();
      release = undefined;
      // The released state must not suppress a later visit in the same main.
      screen.now.mockReturnValue(0);
      screen.observe("/credentials/next", timings.observeBrowserTimings);
      timings.startBrowserVisit("/credentials/next", "/credentials/*", "inbox", undefined);
      expect(screen.pendingFrame).toBeDefined();
      screen.now.mockReturnValue(30);
      screen.emitPaint();
      expect(screen.mark.mock.calls).toEqual([
        ["dispatch.first-screen", { duration_ms: 20, render_source: "element" }],
      ]);
    } finally {
      release?.();
      releaseOtherScreen();
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

// The Inbox's Comment and Message rows (`/?type=comment,message`, also reached from `/replies`)
// can draw their first row twice, and Chromium can deliver the first paint's Element Timing entry
// after the row is drawn again, with `element` null, because its element is no longer connected.
// A mark of the redraw overstates the first screen, so the mark keeps the paint of the first
// eligible row, whether a frame of the watcher found the first row or the row was added after the
// watcher's frame callback and painted before its next one.
test.each(["on the page when the visit starts", "added after a frame callback"] as const)(
  "an Inbox first screen whose first row, %s, is drawn again before Chromium reports it keeps the first paint",
  async (first) => {
    // A static import would share the page-lifetime observer across cases.
    const timings: typeof BrowserTimings = await import(`./browser-timings.ts?redrawn-${first}`);
    const main = document.createElement("main");
    main.id = "main-content";
    const list = document.createElement("ul");
    main.append(list);
    // A row's age carries the Inbox's Element Timing name, as `Inbox.tsx` draws it.
    const row = () => {
      const item = document.createElement("li");
      const age = document.createElement("time");
      age.setAttribute("elementtiming", "inbox-content");
      age.getBoundingClientRect = () => new DOMRect(0, 40, 400, 30);
      item.append(age);
      list.append(item);
      return age;
    };

    const screen = mockFirstScreen(main);
    const { mark, now } = screen;
    try {
      screen.observe("/?type=reply", timings.observeBrowserTimings);
      const onPage = first === "on the page when the visit starts" ? row() : undefined;
      timings.startBrowserVisit("/", "/", "inbox", undefined);
      screen.runFrame(16);
      // Otherwise the row comes in after the watcher's frame callback, which found no row.
      const firstRow = onPage ?? row();
      await Promise.resolve();
      // The list is drawn again: its first row leaves the page before Chromium reports it.
      list.replaceChildren();
      const redrawn = row();
      await Promise.resolve();
      screen.runFrame(32);
      screen.runFrame(48);
      jest.advanceTimersByTime(20);
      now.mockReturnValue(70);
      screen.emit([elementPaint(firstRow, 20), elementPaint(redrawn, 40)]);
      now.mockReturnValue(2_000);
      jest.advanceTimersByTime(2_000);

      expect(mark).toHaveBeenCalledTimes(1);
      expect(mark).toHaveBeenCalledWith("dispatch.first-screen", {
        duration_ms: 20,
        render_source: "element",
      });
    } finally {
      timings.identifyBrowserUser(undefined);
      screen.restore();
    }
  }
);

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
    const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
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
      // Native message IDs are local to a session. The other visible pane already shows this ID.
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

async function withNativeInboxOpen(
  body: (page: {
    timings: typeof BrowserTimings;
    screen: ReturnType<typeof mockFirstScreen>;
    press: BrowserTimings.NamedInboxPress;
    result: HTMLElement;
    content: HTMLElement;
    pane: HTMLElement;
    to: (at: number) => void;
    frame: (at: number) => void;
  }) => void | Promise<void>,
  support: { readonly entries: unknown } = { entries: ["element"] }
) {
  // Each case needs its own page-lifetime observer and visit.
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
  content.setAttribute("elementtiming", "inbox-open:row-1:root");
  content.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
  result.append(content);
  pane.append(result);
  main.append(pane);
  for (const element of [result, content]) {
    element.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
  }
  const screen = mockFirstScreen(main);
  let clock = 0;
  const to = (at: number) => {
    screen.now.mockReturnValue(at);
    jest.advanceTimersByTime(at - clock);
    clock = at;
  };
  const release = timings.holdFirstScreenWithoutContent("inbox");
  try {
    screen.observe("/", timings.observeBrowserTimings);
    Object.defineProperty(PerformanceObserver, "supportedEntryTypes", {
      configurable: true,
      value: support.entries,
    });
    timings.startBrowserVisit("/", "/", "inbox", undefined);
    to(100);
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
      timings.drawInboxOpenResult(press, `#inbox-pane ${target}`, () => true, false, "row-1");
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
    timings.drawInboxOpenResult(
      press,
      '#inbox-pane [data-inbox-thread="row-1"]',
      () => true,
      false,
      "row-1"
    );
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
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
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

// The estimate's record names the entry, the check that turned it away, and the completion check
// its last pass stopped at.
test.each([
  {
    wrong: "outside the result",
    entry: { check: "outside_result", id: "root", render_ms: 140 },
    incomplete: "no_body",
    unpainted: [],
    unwitnessed: 0,
  },
  {
    wrong: "previous selection",
    entry: { check: "before_commit", id: "root", render_ms: 80 },
    incomplete: "target_unpainted",
    unpainted: ["root"],
    unwitnessed: 0,
  },
  {
    wrong: "no elementtiming",
    entry: { check: "other_identifier", id: "", render_ms: 140 },
    incomplete: "body_without_target",
    unpainted: [],
    unwitnessed: 2,
  },
  {
    wrong: "previous identifier",
    entry: { check: "identifier_changed", id: "root", render_ms: 140 },
    incomplete: "body_without_target",
    unpainted: [],
    unwitnessed: 2,
  },
  {
    wrong: "future paint",
    entry: { check: "after_now", id: "root", render_ms: 400 },
    incomplete: "target_unpainted",
    unpainted: ["root"],
    unwitnessed: 0,
  },
  {
    wrong: "detached content",
    entry: { check: "no_element", id: "root", render_ms: 140 },
    incomplete: "no_body",
    unpainted: [],
    unwitnessed: 0,
  },
  {
    wrong: "no render time",
    entry: { check: "no_render_time", id: "root" },
    incomplete: "target_unpainted",
    unpainted: ["root"],
    unwitnessed: 0,
  },
] as const)(
  "an Inbox open rejects $wrong as native content, bounds its missing-entry wait and names the entry's check",
  async ({ wrong, entry: rejected, incomplete, unpainted, unwitnessed }) => {
    await withNativeInboxOpen(({ timings, press, content, result, pane, screen, frame, to }) => {
      timings.drawInboxOpenResult(
        press,
        '#inbox-pane [data-inbox-thread="row-1"]',
        () => true,
        false,
        "row-1"
      );
      const oldPaint = elementPaint(content, 180);
      if (wrong === "outside the result") pane.append(content);
      if (wrong === "no elementtiming") content.removeAttribute("elementtiming");
      const entry = elementPaint(
        content,
        wrong === "future paint" ? 500 : wrong === "no render time" ? Number.NaN : 240
      );
      if (wrong === "previous identifier") content.setAttribute("elementtiming", "next-selection");
      if (wrong === "detached content") content.remove();
      to(250);
      screen.emit([wrong === "previous selection" ? oldPaint : entry]);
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
              recover: { bodies: unwitnessed, clipped: 0, unreported: 0 },
              renewals: [],
              targets: unpainted.length,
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
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
    frame(216);
    frame(232);
    to(250);
    screen.emit([elementPaint(content, 180)]);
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

// Only the open's own rejected entries fit: the record keeps the first ten and the latest ten of
// them, and counts the five later page entries with the rest.
test("an Inbox open's missed-paint record keeps at most twenty entries and counts every entry by its check", async () => {
  await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
    const list = document.createElement("span");
    list.setAttribute("elementtiming", "inbox-content");
    list.getBoundingClientRect = () => new DOMRect(0, 50, 200, 20);
    result.append(list);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
    to(250);
    screen.emit([
      ...Array.from({ length: 25 }, (_, index) => elementPaint(content, 101 + index)),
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
      new Set(["root before_commit"])
    );
    expect(context.missed_paint).toMatchObject({
      checks: { before_commit: 25, other_identifier: 5 },
      entries_more: 10,
    });
  });
});

test.each([
  { label: "empty array", platform: [], want: "unsupported" },
  { label: "resource-only array", platform: ["resource"], want: "unsupported" },
  { label: "undefined", platform: undefined, want: "unknown" },
  { label: "string", platform: "element", want: "unknown" },
  { label: "non-string array", platform: [false], want: "unknown" },
])(
  "an Inbox open records platform support $want from $label without waiting for an entry",
  async ({ platform, want }) => {
    await withNativeInboxOpen(
      ({ timings, press, screen, frame }) => {
        timings.drawInboxOpenResult(
          press,
          '#inbox-pane [data-inbox-thread="row-1"]',
          () => true,
          false,
          "row-1"
        );
        frame(216);
        frame(232);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 132,
              element_timing: want,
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

test.each(["selection", "hidden", "navigation"] as const)(
  "an Inbox open abandoned by %s while awaiting paint sends no late mark",
  async (abandoned) => {
    await withNativeInboxOpen(({ timings, press, screen, content, frame, to }) => {
      let current = true;
      timings.drawInboxOpenResult(
        press,
        '#inbox-pane [data-inbox-thread="row-1"]',
        () => current,
        false,
        "row-1"
      );
      frame(216);
      frame(232);
      expect(screen.mark).not.toHaveBeenCalled();
      if (abandoned === "selection") current = false;
      if (abandoned === "hidden") {
        Object.defineProperty(document, "hidden", { configurable: true, value: true });
        document.dispatchEvent(new Event("visibilitychange"));
      }
      if (abandoned === "navigation") {
        history.replaceState(null, "", "/settings");
        timings.startBrowserVisit("/settings", "/settings", undefined, undefined);
      }
      to(400);
      screen.emit([elementPaint(content, 300)]);
      to(20_000);
      expect(screen.mark).not.toHaveBeenCalled();
    });
  }
);

test("an Inbox result estimated just before the press bound remains a missing observation, not a late-content bound", async () => {
  await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
    to(14_900);
    timings.drawInboxOpenResult(
      press,
      '#inbox-pane [data-inbox-thread="row-1"]',
      () => true,
      false,
      "row-1"
    );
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
            recover: { bodies: 0, clipped: 0, unreported: 0 },
            renewals: [],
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
      reply.setAttribute("elementtiming", "inbox-open:row-1:reply");
      reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
      reply.textContent = "The reply's body";
      reply.getBoundingClientRect = () =>
        new DOMRect(0, replyVisibility === "offscreen" ? window.innerHeight + 100 : 50, 200, 40);
      if (replyVisibility === "folded") reply.hidden = true;
      const control = document.createElement("button");
      control.setAttribute("elementtiming", "inbox-open:row-1:reply-control");
      control.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
      control.textContent = "Reply";
      control.getBoundingClientRect = () => new DOMRect(0, 100, 200, 40);
      result.append(reply, control);
      timings.drawInboxOpenResult(
        press,
        '#inbox-pane [data-inbox-thread="row-1"]',
        () => true,
        false,
        "row-1"
      );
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

test("the visible tagged set completes only when every current identifier has a paint, at the latest paint", () => {
  const root = document.createElement("p");
  const reply = document.createElement("p");
  const offscreen = document.createElement("p");
  const visible = new Map([
    [root, "inbox-open:row-1:root"],
    [reply, "inbox-open:row-1:reply"],
  ]);
  const paints = new Map([
    [root, { at: 240, identifier: "inbox-open:row-1:root" }],
    [reply, { at: 300, identifier: "inbox-open:row-1:reply" }],
    [offscreen, { at: 500, identifier: "inbox-open:row-1:offscreen" }],
  ]);
  expect(latestInboxPaint(visible, paints)).toBe(300);
  paints.delete(reply);
  expect(latestInboxPaint(visible, paints)).toBeUndefined();
  paints.set(reply, { at: 200, identifier: "inbox-open:row-0:reply" });
  expect(latestInboxPaint(visible, paints)).toBeUndefined();
  visible.delete(reply);
  expect(latestInboxPaint(visible, paints)).toBe(240);
  visible.clear();
  expect(latestInboxPaint(visible, paints)).toBeUndefined();
});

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
      timings.drawInboxOpenResult(
        press,
        '#inbox-pane [data-inbox-thread="row-1"]',
        () => true,
        false,
        "row-1"
      );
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
                recover: { bodies: 3, clipped: 0, unreported: 0 },
                renewals: [],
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
        text.setAttribute("elementtiming", "inbox-open:row-1:reply");
        to(310);
        screen.emit([elementPaint(text, 300)]);
        // A body still pending holds the frame bound back, so the open has no estimate yet.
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

// The one-second wait for a native paint starts once the result is drawn: a body whose Markdown
// formats a second after the press still ends the open at its own paint.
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
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
    frame(216);
    frame(232);
    to(250);
    screen.emit([elementPaint(content, 240)]);
    to(1_300);
    expect(screen.mark).not.toHaveBeenCalled();
    reply.removeAttribute("data-markdown-pending");
    text.setAttribute("elementtiming", "inbox-open:row-1:reply");
    await batchesRun();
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

// A result that draws again after its frame bound (a body pending once more) gets the whole wait
// for a native paint again once it is drawn, rather than its estimate a second after the bound.
test("an Inbox open whose result draws again after its frame bound waits for the redrawn body's paint", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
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
    await batchesRun();
    frame(250);
    to(1_300);
    expect(screen.mark).not.toHaveBeenCalled();
    reply.removeAttribute("data-markdown-pending");
    text.setAttribute("elementtiming", "inbox-open:row-1:reply");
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

// A change no watch counts (here a reply laid out of view with no mutation or scroll) can complete
// the result after the last pass; the estimate timer's own pass then takes the native paint.
test("an Inbox open completed by a change no watch counted ends at its native paint when the estimate timer checks", async () => {
  await withNativeInboxOpen(({ timings, press, result, content, screen, frame, to }) => {
    let replyTop = 50;
    const reply = document.createElement("div");
    reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
    reply.getBoundingClientRect = () => new DOMRect(0, replyTop, 200, 40);
    const text = document.createElement("p");
    text.textContent = "A reply the pane then lays out of view";
    text.setAttribute("elementtiming", "inbox-open:row-1:reply");
    text.getBoundingClientRect = () => new DOMRect(0, replyTop, 200, 40);
    reply.append(text);
    result.append(reply);
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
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

// The wait for a native paint counts from when the result was last drawn: a body that formats again
// and is drawn just before the estimate timer still gets a whole wait for its paint.
test("an Inbox open whose result is drawn again just before its estimate timer waits a whole wait from that draw", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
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
    await batchesRun();
    frame(716);
    to(1_200);
    reply.removeAttribute("data-markdown-pending");
    text.setAttribute("elementtiming", "inbox-open:row-1:reply");
    await batchesRun();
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

// An estimate stands for a completed result whose native paint went unobserved, so a result still
// incomplete at the open's bound (here a body pending again after the frame bound) ends over its
// bound, never at an estimate.
test("an Inbox open whose result is still incomplete at its bound ends over its bound, not at an estimate", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
    frame(216);
    frame(232);
    result.append(pendingReply());
    await batchesRun();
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

// The press's own bound is cancelled once a watch takes its frame bound, so a watch armed again
// after that ends a result still incomplete at the bound itself.
test("an Inbox open armed again after a frame bound ends over its bound when its result is still incomplete there", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    const first = timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
    frame(216);
    frame(232);
    first?.();
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
    result.append(pendingReply());
    await batchesRun();
    frame(250);
    to(15_099);
    expect(screen.mark).not.toHaveBeenCalled();
    to(15_232);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({ over_bound_ms: 15_000 });
  });
});

test("an Inbox open armed again after a frame bound ends over its bound when a frame passes the bound before its timer", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    const first = timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
    frame(216);
    frame(232);
    first?.();
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
    const reply = pendingReply();
    result.append(reply);
    await batchesRun();
    frame(250);
    to(14_800);
    reply.append(document.createTextNode(" still formatting"));
    await batchesRun();
    // The frame runs before the bound's timer has fired.
    screen.runFrame(15_150);
    expect(screen.mark).toHaveBeenCalledTimes(1);
    expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({ over_bound_ms: 15_000 });
  });
});

test("an Inbox open whose native-wait decision throws while its result draws waits on, and ends over its bound", async () => {
  await withNativeInboxOpen(async ({ timings, press, result, screen, frame, to }) => {
    timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
    frame(216);
    frame(232);
    const reply = pendingReply();
    result.append(reply);
    await batchesRun();
    frame(250);
    const read = reply.getBoundingClientRect;
    reply.getBoundingClientRect = () => {
      throw new Error("layout read failed");
    };
    // The page reports the wait's failure as an uncaught error of its timer.
    const failures: string[] = [];
    const failed = (event: ErrorEvent) => failures.push(event.message);
    window.addEventListener("error", failed);
    const logged = spyOn(console, "error").mockImplementation(() => {});
    try {
      to(1_300);
    } finally {
      logged.mockRestore();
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

/** A reply in view whose Markdown never finishes formatting. */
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

const OPEN_RESULT = '#inbox-pane [data-inbox-thread="row-1"]';

// A readiness commit can leave the same element connected with the same identifier. Its earlier
// paint is not the completed result's paint, even when it was after the press and delivered while
// no result watcher was registered.
test.each([
  { paint: "previous readiness stage", check: "before_commit", render_ms: 50, clipped: 0 },
  { paint: "before the press", check: "before_commit", render_ms: -10, clipped: 0 },
  { paint: "clipped when it arrived", check: "clipped_earlier", render_ms: 50, clipped: 2 },
] as const)(
  "an Inbox open armed after an earlier paint rejects it, painted $paint, and names it as held",
  async ({ paint, check, render_ms, clipped }) => {
    await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
      if (paint === "clipped when it arrived") {
        content.getBoundingClientRect = () => new DOMRect(0, -500, 200, 40);
      }
      screen.emit([elementPaint(content, paint === "before the press" ? 90 : 150)]);
      content.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
      to(250);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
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
              recover: { bodies: 0, clipped, unreported: 0 },
              renewals: [],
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
    const held = draws.holdInboxPaints();
    const completed: Draw[] = [];
    to(250);
    screen.emit([elementPaint(content, 240)]);
    to(300);
    const stop = draws.waitForDraw(
      () => true,
      220,
      result.parentNode as HTMLElement,
      OPEN_RESULT,
      (draw) => completed.push(draw),
      {
        inboxOpen: {
          candidates: "p",
          estimated: () => {},
          overBound: () => {},
          held,
          identifierPrefix: "inbox-open:row-1:",
          recover: () => {},
          renewals: [],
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

// A block holding the selection or the focus is renewed in place: the browser paints that same
// element again, and the result as renewed is that later paint.
test("an Inbox open whose body is renewed in place ends at the paint after that renewal", async () => {
  await withNativeInboxOpen(({ result, content, screen, frame, to }) => {
    const draws = new BrowserDraws();
    screen.observe("/", () => draws.observe());
    const byline = document.createElement("span");
    byline.setAttribute(INBOX_OPEN_NAMING_ATTRIBUTE, "");
    byline.textContent = "planner";
    byline.getBoundingClientRect = () => new DOMRect(0, 0, 80, 20);
    result.append(byline);
    const renewals: InboxOpenRenewalEvent[] = [];
    const completed: Draw[] = [];
    to(220);
    const stop = draws.waitForDraw(
      () => true,
      220,
      result.parentNode as HTMLElement,
      OPEN_RESULT,
      (draw) => completed.push(draw),
      {
        inboxOpen: {
          candidates: "p",
          estimated: () => {},
          overBound: () => {},
          identifierPrefix: "inbox-open:row-1:",
          recover: () => {},
          renewals,
          support: "supported",
        },
        started: 100,
        stopped: () => {},
      }
    );
    try {
      to(250);
      screen.emit([elementPaint(content, 240)]);
      frame(256);
      expect(completed).toEqual([]);
      to(260);
      byline.removeAttribute(INBOX_OPEN_NAMING_ATTRIBUTE);
      renewals.push({
        at: 260,
        identifier: "inbox-open:row-1:root",
        outcome: INBOX_RENEWAL_OUTCOME.retained,
        reason: "rescan",
      });
      frame(272);
      expect(completed).toEqual([]);
      // A frame whose paint phase began before the renewal, presented after it.
      to(290);
      screen.emit([elementPaint(content, 280, 258)]);
      frame(296);
      expect(completed).toEqual([]);
      to(310);
      screen.emit([elementPaint(content, 300, 262)]);
      frame(316);
      expect(completed).toEqual([{ at: 300, context: { render_source: "element" } }]);
    } finally {
      stop();
    }
  });
});

test("an Inbox open's watch armed after a renewal in place refuses that body's paint from before it", async () => {
  await withNativeInboxOpen(({ result, content, screen, frame, to }) => {
    const draws = new BrowserDraws();
    screen.observe("/", () => draws.observe());
    const held = draws.holdInboxPaints();
    held.renewals.push({
      at: 260,
      identifier: "inbox-open:row-1:root",
      outcome: INBOX_RENEWAL_OUTCOME.retained,
      reason: "rescan",
    });
    const completed: Draw[] = [];
    to(270);
    const stop = draws.waitForDraw(
      () => true,
      270,
      result.parentNode as HTMLElement,
      OPEN_RESULT,
      (draw) => completed.push(draw),
      {
        inboxOpen: {
          candidates: "p",
          estimated: () => {},
          overBound: () => {},
          held,
          identifierPrefix: "inbox-open:row-1:",
          recover: () => {},
          renewals: [],
          support: "supported",
        },
        started: 100,
        stopped: () => {},
      }
    );
    try {
      // A frame whose paint phase began before the renewal, presented after the watch armed.
      to(290);
      screen.emit([elementPaint(content, 280, 258)]);
      frame(296);
      expect(completed).toEqual([]);
      to(310);
      screen.emit([elementPaint(content, 300, 262)]);
      frame(316);
      expect(completed).toEqual([{ at: 300, context: { render_source: "element" } }]);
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
      draws.waitForDraw(() => true, 220, result.parentNode as HTMLElement, OPEN_RESULT, done, {
        inboxOpen: {
          candidates: "p",
          estimated: () => {},
          overBound: () => {},
          identifierPrefix: "inbox-open:row-1:",
          recover: () => {},
          renewals: [],
          support: "supported",
        },
        started: 100,
        stopped: () => {},
      });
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

// A pass that stops at a missing body still finds the result drawing while a stand-in for replies
// still to draw is in view, so no frame bound is taken until those replies are drawn.
test("an Inbox open with a stand-in in view and no body shown yet takes no frame bound", async () => {
  await withNativeInboxOpen(
    async ({ timings, press, result, content, pane, screen, frame, to }) => {
      pane.append(content);
      const later = document.createElement("div");
      later.setAttribute(INBOX_OPEN_LATER_ATTRIBUTE, "");
      later.getBoundingClientRect = () => new DOMRect(0, 50, 200, 40);
      result.append(later);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      frame(216);
      frame(232);
      to(1_300);
      expect(screen.mark).not.toHaveBeenCalled();
      later.remove();
      result.append(content);
      await batchesRun();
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

/** A page laid out by each element's `data-top`, 40 px tall there; an element with none keeps its
 *  own layout. A renewal's fresh element copies its target's attributes, so it keeps its place. */
function layOutByTop(): () => void {
  const own = Element.prototype.getBoundingClientRect;
  const reads = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const top = this.getAttribute("data-top");
    return top === null ? own.call(this) : new DOMRect(0, Number(top), 200, 40);
  });
  return () => reads.mockRestore();
}

/** The result's one Markdown body of `blocks`, each a text and its top, in place of the page's
 *  content, its completed text renewed as the body renews it (`useRenderedMarkdown`): the element
 *  the renewal hands it last carries its identifier, and the one before loses it. */
function markdownBody(
  result: HTMLElement,
  content: HTMLElement,
  blocks: readonly (readonly [string, number])[],
  attached = true,
  portalHosts: readonly HTMLElement[] = []
) {
  content.remove();
  const body = document.createElement("div");
  body.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
  body.setAttribute("data-top", "0");
  for (const [text, top] of blocks) {
    const block = document.createElement("p");
    block.textContent = text;
    block.setAttribute("data-top", String(top));
    body.append(block);
  }
  if (attached) result.append(body);
  let target: HTMLElement | undefined;
  let eligibilityChecks = 0;
  let renewals = 0;
  renewInboxOpenContent({
    current: () => {
      eligibilityChecks++;
      return true;
    },
    done: (fresh) => {
      if (target !== fresh) target?.removeAttribute("elementtiming");
      target = fresh;
    },
    identifier: "inbox-open:row-1:body:paint:1:text:0",
    portalHosts,
    renewed: () => {
      renewals++;
    },
    root: body,
  });
  return {
    body,
    checks: () => eligibilityChecks,
    renewals: () => renewals,
    target: () => target,
  };
}

/** Whether `layOutByTop` puts `element` on the screen: the observer stub's first report of it. */
function onScreen(element: Element): boolean {
  const top = Number(element.getAttribute("data-top") ?? Number.NaN);
  return top > -40 && top < window.innerHeight;
}

/** The end of the task: the renewal batch queued in it has run. */
async function batchesRun(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  queueMicrotask(resolve);
  await promise;
  await Promise.resolve();
}

// Chromium times an element only when it paints carrying its identifier, so a target that lost its
// identifier and took it back gets no entry. The record says so by the target's history and by
// naming no entry at all, not by a rejected one.
test("an Inbox open whose renewed target never paints names its renewal and its tag's history, and no entry", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { target } = markdownBody(result, content, [["Opening line", 0]]);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      const fresh = target();
      expect(fresh?.textContent).toBe("Opening line");
      to(210);
      fresh?.removeAttribute("elementtiming");
      fresh?.setAttribute("elementtiming", "inbox-open:row-1:body:paint:1:text:0");
      await batchesRun();
      frame(216);
      frame(232);
      to(1_232);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 132,
            element_timing: "supported",
            missed_paint: {
              changes: [
                { at_ms: 100, change: "added", id: "body:paint:1:text:0" },
                { at_ms: 110, change: "untagged", id: "body:paint:1:text:0" },
                { at_ms: 110, change: "tagged", id: "body:paint:1:text:0" },
              ],
              checked_ms: 1_132,
              checks: {},
              commit_ms: 100,
              entries: [],
              incomplete: "target_unpainted",
              layout_changes: 2,
              recover: { bodies: 0, clipped: 0, unreported: 0 },
              renewals: [
                { at_ms: 100, id: "body:paint:1:text:0", outcome: "moved", reason: "complete" },
              ],
              targets: 1,
              unpainted: ["body:paint:1:text:0"],
            },
            press_to_mark_ms: 1_132,
            render_bound_ms: 16,
            render_source: "frame_bound",
          },
        ],
      ]);
    });
  } finally {
    restore();
  }
});

// A frame reports every element it first painted together. A visible target renewed before the
// paint phase of a reported frame, with no entry of its own, was painted there without one: it is
// renewed once, and the fresh element's paint is the open's. A frame painted before the renewal and
// presented after it, or an entry with no paint time, says nothing of the target, whose own paint
// then ends the open.
test.each([
  { frame: "painted after the renewal", paintTime: 236 },
  { frame: "painted before the renewal and presented after it", paintTime: 90 },
  { frame: "with no paint time", paintTime: undefined },
] as const)(
  "an Inbox open judges a target left out of a reported paint by that paint's frame: $frame",
  async ({ paintTime }) => {
    const restore = layOutByTop();
    try {
      await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
        const { renewals, target } = markdownBody(result, content, [["Opening line", 0]]);
        const reply = document.createElement("div");
        reply.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
        reply.setAttribute("data-top", "40");
        const words = document.createElement("p");
        words.textContent = "Reply line";
        words.setAttribute("data-top", "40");
        reply.append(words);
        result.append(reply);
        let replyTarget: HTMLElement | undefined;
        renewInboxOpenContent({
          current: () => true,
          done: (fresh) => {
            replyTarget = fresh;
          },
          identifier: "inbox-open:row-1:reply:paint:1:text:0",
          portalHosts: [],
          renewed: () => {},
          root: reply,
        });
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
        await batchesRun();
        const first = target();
        expect(first?.textContent).toBe("Opening line");
        expect(replyTarget?.textContent).toBe("Reply line");
        frame(216);
        frame(232);
        to(250);
        screen.emit([elementPaint(replyTarget as HTMLElement, 240, paintTime)]);
        await batchesRun();
        const fresh = target();
        expect(screen.mark).not.toHaveBeenCalled();
        if (paintTime !== 236) {
          expect([renewals(), fresh === first]).toEqual([1, true]);
          to(270);
          screen.emit([elementPaint(first as HTMLElement, 260)]);
          expect(screen.mark.mock.calls).toEqual([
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
          ]);
          return;
        }
        expect(renewals()).toBe(2);
        expect(fresh).not.toBe(first);
        expect(fresh?.textContent).toBe("Opening line");
        to(310);
        screen.emit([elementPaint(replyTarget as HTMLElement, 305, 296)]);
        await batchesRun();
        expect(renewals()).toBe(2);
        screen.emit([elementPaint(fresh as HTMLElement, 300)]);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 200,
              element_timing: "supported",
              estimate_ms: 132,
              press_to_mark_ms: 210,
              render_source: "element",
            },
          ],
        ]);
      });
    } finally {
      restore();
    }
  }
);

// A paint of the target while the pane clipped it is never taken: the target is renewed once the
// body is shown with no visible target, or with a visible one whose paint came while it was
// clipped, and the fresh element's paint is the open's.
test.each(["at its paint", "when its paint arrived"] as const)(
  "an Inbox open whose target the pane clipped %s renews it while visible and takes that paint",
  async (clipped) => {
    const restore = layOutByTop();
    try {
      await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
        const { target } = markdownBody(result, content, [
          ["Opening line", 0],
          ["Long paragraph", 60],
        ]);
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
        await batchesRun();
        const first = target();
        expect(first?.textContent).toBe("Opening line");
        frame(216);
        frame(232);
        first?.setAttribute("data-top", "-100");
        if (clipped === "when its paint arrived") {
          to(250);
          screen.emit([elementPaint(first as HTMLElement, 240)]);
          first?.setAttribute("data-top", "0");
        }
        window.dispatchEvent(new Event("scroll"));
        frame(266);
        await batchesRun();
        const fresh = target();
        expect(fresh).toBeDefined();
        expect(fresh).not.toBe(first);
        expect(fresh?.textContent).toBe(
          clipped === "at its paint" ? "Long paragraph" : "Opening line"
        );
        expect(screen.mark).not.toHaveBeenCalled();
        to(310);
        screen.emit([elementPaint(fresh as HTMLElement, 300)]);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 200,
              element_timing: "supported",
              estimate_ms: 132,
              press_to_mark_ms: 210,
              render_source: "element",
            },
          ],
        ]);
      });
    } finally {
      restore();
    }
  }
);

test("an Inbox open whose body was detached when its renewal ran renews the body once it is back", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { body, target } = markdownBody(result, content, [["Words of a moved body", 0]], false);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      expect(target()).toBeUndefined();
      result.append(body);
      frame(216);
      await batchesRun();
      const fresh = target();
      expect(fresh?.isConnected).toBe(true);
      to(250);
      screen.emit([elementPaint(fresh as HTMLElement, 240)]);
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
  } finally {
    restore();
  }
});

test("a visible Inbox image ahead of offscreen text gets one target and a fresh paint after scroll-back", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { body, target } = markdownBody(result, content, [["Offscreen paragraph", -100]]);
      const image = document.createElement("img");
      image.setAttribute("data-top", "0");
      image.src = "https://example.test/image.png";
      body.prepend(image);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      const first = target();
      expect(first?.tagName).toBe("IMG");
      for (const at of [216, 232, 248, 264, 280]) {
        frame(at);
        await batchesRun();
        expect(target()).toBe(first);
      }
      first?.setAttribute("data-top", "-100");
      to(290);
      screen.emit([elementPaint(first as HTMLElement, 285)]);
      first?.setAttribute("data-top", "0");
      window.dispatchEvent(new Event("scroll"));
      frame(306);
      await batchesRun();
      const fresh = target();
      expect(fresh?.tagName).toBe("IMG");
      expect(fresh).not.toBe(first);
      expect(screen.mark).not.toHaveBeenCalled();
      to(340);
      screen.emit([elementPaint(fresh as HTMLElement, 330)]);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 230,
            element_timing: "supported",
            estimate_ms: 132,
            press_to_mark_ms: 240,
            render_source: "element",
          },
        ],
      ]);
    });
  } finally {
    restore();
  }
});

test("an unchanged shown Inbox body with only clipped text does not renew forever and retries when shown", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { target } = markdownBody(result, content, [["Clipped paragraph", -100]]);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      const first = target();
      expect(first?.textContent).toBe("Clipped paragraph");
      to(210);
      screen.emit([elementPaint(first as HTMLElement, 205)]);
      for (const at of [216, 232, 248, 264, 280]) {
        frame(at);
        await batchesRun();
        expect(target()).toBe(first);
      }
      first?.setAttribute("data-top", "0");
      window.dispatchEvent(new Event("scroll"));
      frame(306);
      await batchesRun();
      const fresh = target();
      expect(fresh).toBeDefined();
      expect(fresh).not.toBe(first);
      expect(screen.mark).not.toHaveBeenCalled();
      to(340);
      screen.emit([elementPaint(fresh as HTMLElement, 330)]);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 230,
            element_timing: "supported",
            estimate_ms: 132,
            press_to_mark_ms: 240,
            render_source: "element",
          },
        ],
      ]);
    });
  } finally {
    restore();
  }
});

test.each(["selection", "focus"] as const)(
  "a continuously shown protected Inbox block of an excluded layout renews when its %s is released",
  async (protection) => {
    const restore = layOutByTop();
    try {
      await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
        const { body, checks, target } = markdownBody(result, content, []);
        body.className = "dispatch-markdown";
        body.innerHTML =
          '<p data-top="0" tabindex="-1" style="display:inline-block">Selected block words</p>';
        const item = body.querySelector("p") as HTMLParagraphElement;
        const text = item.firstChild as Text;
        const selection = document.getSelection();
        if (protection === "focus") item.focus({ preventScroll: true });
        else selection?.setBaseAndExtent(text, 2, text, 10);
        try {
          timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
          await batchesRun();
          for (const at of [216, 232, 248]) {
            frame(at);
            await batchesRun();
            expect(target()).toBeUndefined();
            expect(body.querySelector("p")).toBe(item);
          }
          const unchanged = checks();
          document.dispatchEvent(new Event("selectionchange"));
          document.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
          frame(266);
          await batchesRun();
          expect(checks()).toBe(unchanged);
          expect(target()).toBeUndefined();
          expect(screen.pendingFrame).toBeUndefined();
          to(270);
          if (protection === "focus") item.blur();
          else selection?.removeAllRanges();
          expect(screen.pendingFrame).toBeDefined();
          frame(286);
          await batchesRun();
          const fresh = target();
          expect(fresh?.tagName).toBe("P");
          expect(fresh).not.toBe(item);
          expect(screen.mark).not.toHaveBeenCalled();
          to(310);
          screen.emit([elementPaint(fresh as HTMLElement, 300)]);
          expect(screen.mark.mock.calls).toEqual([
            [
              "dispatch.inbox.open",
              {
                duration_ms: 200,
                element_timing: "supported",
                estimate_ms: 132,
                press_to_mark_ms: 210,
                render_source: "element",
              },
            ],
          ]);
          selection?.setBaseAndExtent(fresh?.firstChild as Text, 1, fresh?.firstChild as Text, 2);
          expect(screen.pendingFrame).toBeUndefined();
        } finally {
          selection?.removeAllRanges();
        }
      });
    } finally {
      restore();
    }
  }
);

test("a focused selected Inbox paragraph keeps its target and reader state through clipped-entry recovery", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { body, checks, renewals, target } = markdownBody(result, content, [
        ["Selected paragraph words", 0],
      ]);
      body.className = "dispatch-markdown";
      const paragraph = body.firstElementChild as HTMLElement;
      paragraph.style.cssText = "display:block;float:none;position:static";
      paragraph.tabIndex = -1;
      paragraph.focus({ preventScroll: true });
      const text = paragraph.firstChild as Text;
      const selection = document.getSelection();
      selection?.setBaseAndExtent(text, 2, text, 2);
      try {
        timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
        await batchesRun();
        expect(target()).toBe(paragraph);
        expect(renewals()).toBe(1);
        frame(216);
        frame(232);
        paragraph.setAttribute("data-top", "-100");
        to(250);
        screen.emit([elementPaint(paragraph, 240)]);
        paragraph.setAttribute("data-top", "0");
        window.dispatchEvent(new Event("scroll"));
        frame(266);
        await batchesRun();
        // The recovery itself renews the paragraph in place, before Chromium reports any new paint.
        expect(renewals()).toBe(2);
        const unchanged = checks();
        document.dispatchEvent(new Event("selectionchange"));
        document.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
        frame(282);
        await batchesRun();
        expect(checks()).toBe(unchanged);
        expect(renewals()).toBe(2);
        expect(target()).toBe(paragraph);
        expect(paragraph).toHaveAttribute("elementtiming");
        expect(document.activeElement).toBe(paragraph);
        expect(selection?.anchorNode).toBe(text);
        expect(selection?.anchorOffset).toBe(2);
        expect(selection?.focusNode).toBe(text);
        expect(selection?.focusOffset).toBe(2);
        expect(screen.mark).not.toHaveBeenCalled();
        to(310);
        screen.emit([elementPaint(paragraph, 300)]);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 200,
              element_timing: "supported",
              estimate_ms: 132,
              press_to_mark_ms: 210,
              render_source: "element",
            },
          ],
        ]);
      } finally {
        selection?.removeAllRanges();
      }
    });
  } finally {
    restore();
  }
});

test("a different untagged holder can enter view while its Inbox body stays continuously shown", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, pane, screen, frame }) => {
      pane.setAttribute("data-inbox-pane-scroller", "");
      pane.setAttribute("data-top", "0");
      const { body, target } = markdownBody(result, content, [
        ["Opening paragraph", -100],
        ["Later paragraph", 1_000],
      ]);
      const later = body.lastElementChild as HTMLElement;
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      const first = target();
      expect(first?.textContent).toBe("Opening paragraph");
      for (const at of [216, 232, 248]) {
        frame(at);
        await batchesRun();
        expect(target()).toBe(first);
      }
      pane.scrollTop = 1_000;
      later.setAttribute("data-top", "0");
      pane.dispatchEvent(new Event("scroll"));
      intersection.show(later);
      frame(266);
      await batchesRun();
      expect(body.getBoundingClientRect().height).toBeGreaterThan(0);
      expect(first?.getBoundingClientRect().bottom).toBeLessThanOrEqual(0);
      expect(target()?.textContent).toBe("Later paragraph");
      expect(target()).not.toBe(first);
      expect(screen.mark).not.toHaveBeenCalled();
    });
  } finally {
    intersection.restore();
    restore();
  }
});

test("focus outside a still-protected Inbox body does not create a new renewal attempt", async () => {
  const restore = layOutByTop();
  const outside = document.createElement("div");
  outside.innerHTML = "<button>First outside</button><button>Second outside</button>";
  document.body.append(outside);
  const selection = document.getSelection();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, frame }) => {
      const portalHosts: HTMLElement[] = [];
      const { body, checks, target } = markdownBody(result, content, [], true, portalHosts);
      body.className = "dispatch-markdown";
      body.innerHTML = '<ul><li data-top="0">Selected portal words</li></ul>';
      const item = body.querySelector("li") as HTMLElement;
      portalHosts.push(item);
      const text = item.firstChild as Text;
      const buttons = outside.querySelectorAll("button");
      buttons[0].focus();
      selection?.setBaseAndExtent(text, 2, text, 10);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      for (const at of [216, 232, 248]) {
        frame(at);
        await batchesRun();
      }
      const before = checks();
      buttons[1].focus();
      frame(266);
      await batchesRun();
      expect(target()).toBeUndefined();
      expect(selection?.anchorNode).toBe(text);
      expect(selection?.anchorOffset).toBe(2);
      expect(selection?.focusNode).toBe(text);
      expect(selection?.focusOffset).toBe(10);
      expect(checks()).toBe(before);
    });
  } finally {
    selection?.removeAllRanges();
    outside.remove();
    restore();
  }
});

test("an Inbox body with no tagged target renews a holder that later enters view", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, pane, screen, frame }) => {
      pane.setAttribute("data-inbox-pane-scroller", "");
      pane.setAttribute("data-top", "0");
      const { body, target } = markdownBody(result, content, [
        ["Removed paragraph", -100],
        ["Later paragraph", 1_000],
      ]);
      const later = body.lastElementChild as HTMLElement;
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      target()?.remove();
      for (const at of [216, 232, 248]) {
        frame(at);
        await batchesRun();
        expect(body.querySelector("[elementtiming]")).toBeNull();
      }
      later.setAttribute("data-top", "0");
      pane.dispatchEvent(new Event("scroll"));
      intersection.show(later);
      frame(266);
      await batchesRun();
      expect(target()?.textContent).toBe("Later paragraph");
      expect(target()?.isConnected).toBe(true);
      expect(screen.mark).not.toHaveBeenCalled();
    });
  } finally {
    intersection.restore();
    restore();
  }
});

test("an untagged holder that enters view with no scroll and no counted change permits a rescan", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame }) => {
      const { body, target } = markdownBody(result, content, [
        ["Opening paragraph", -100],
        ["Later paragraph", 1_000],
      ]);
      const later = body.lastElementChild as HTMLElement;
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      const first = target();
      for (const at of [216, 232, 248]) {
        frame(at);
        await batchesRun();
        expect(target()).toBe(first);
      }
      expect(intersection.observed().includes(later)).toBe(true);
      // The observer's first report found the holder where the decision did, and took no sample.
      expect(screen.pendingFrame).toBeUndefined();
      // A layout change above it, such as a font loading, moves it: no scroll, nothing counted.
      later.setAttribute("data-top", "0");
      expect(screen.pendingFrame).toBeUndefined();
      intersection.show(later);
      expect(screen.pendingFrame).toBeDefined();
      frame(266);
      await batchesRun();
      expect(target()?.textContent).toBe("Later paragraph");
      expect(target()).not.toBe(first);
      expect(screen.mark).not.toHaveBeenCalled();
    });
  } finally {
    intersection.restore();
    restore();
  }
});

/** The body's only paragraph, renewed at completion, takes its paint while the pane clips it; the
 *  reader then selects in it, in a layout the in-place renewal does not cover, and it comes back
 *  into view: the clipped paint's answer finds nothing usable. */
async function clippedWithoutTarget({
  timings,
  press,
  result,
  content,
  screen,
  frame,
  to,
}: Parameters<Parameters<typeof withNativeInboxOpen>[0]>[0]) {
  const { body, checks, renewals, target } = markdownBody(result, content, [
    ["Only paragraph words", 0],
  ]);
  body.className = "dispatch-markdown";
  timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
  await batchesRun();
  const first = target() as HTMLElement;
  expect(renewals()).toBe(1);
  frame(216);
  frame(232);
  first.setAttribute("data-top", "-100");
  to(250);
  screen.emit([elementPaint(first, 240)]);
  await batchesRun();
  first.style.display = "inline-block";
  const text = first.firstChild as Text;
  const selection = document.getSelection();
  selection?.setBaseAndExtent(text, 2, text, 10);
  first.setAttribute("data-top", "0");
  // The watch counts the inline style write before the clipped paint is answered.
  await batchesRun();
  window.dispatchEvent(new Event("scroll"));
  frame(266);
  await batchesRun();
  expect(target()).toBe(first);
  expect(renewals()).toBe(1);
  return { checks, first, renewals, selection, target };
}

test("a clipped paint answered with nothing usable takes no new decision on an unchanged page", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async (page) => {
      const { checks, first, renewals, selection, target } = await clippedWithoutTarget(page);
      try {
        const unchanged = checks();
        for (const at of [282, 298, 314]) {
          document.dispatchEvent(new Event("selectionchange"));
          document.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
          page.frame(at);
          await batchesRun();
        }
        expect(checks()).toBe(unchanged);
        expect(target()).toBe(first);
        expect(renewals()).toBe(1);
      } finally {
        selection?.removeAllRanges();
      }
    });
  } finally {
    restore();
  }
});

test("a clipped paint answered with nothing usable is answered again once the reader releases the holder", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async (page) => {
      const { first, renewals, selection, target } = await clippedWithoutTarget(page);
      const { frame, screen, to } = page;
      try {
        to(290);
        selection?.removeAllRanges();
        expect(screen.pendingFrame).toBeDefined();
        frame(298);
        await batchesRun();
        const fresh = target();
        expect(fresh?.textContent).toBe("Only paragraph words");
        expect(fresh).not.toBe(first);
        expect(renewals()).toBe(2);
        expect(screen.mark).not.toHaveBeenCalled();
        to(340);
        screen.emit([elementPaint(fresh as HTMLElement, 330)]);
        expect(screen.mark.mock.calls).toEqual([
          [
            "dispatch.inbox.open",
            {
              duration_ms: 230,
              element_timing: "supported",
              estimate_ms: 132,
              press_to_mark_ms: 240,
              render_source: "element",
            },
          ],
        ]);
      } finally {
        selection?.removeAllRanges();
      }
    });
  } finally {
    restore();
  }
});

test("a paint whose entry has an empty intersection is clipped though its target is in view at delivery, and the target is renewed", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { renewals, target } = markdownBody(result, content, [["Opening paragraph", 0]]);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      const painted = target() as HTMLElement;
      expect(renewals()).toBe(1);
      frame(216);
      frame(232);
      to(250);
      // Painted while scrolled out of view; scrolled back into view before Chromium delivered it.
      screen.emit([
        Object.assign(elementPaint(painted, 240), { intersectionRect: new DOMRect(0, 0, 0, 0) }),
      ]);
      await batchesRun();
      expect(screen.mark).not.toHaveBeenCalled();
      expect(renewals()).toBe(2);
      const fresh = target() as HTMLElement;
      expect(fresh === painted).toBe(false);
      to(270);
      screen.emit([elementPaint(fresh, 260)]);
      expect(screen.mark.mock.calls).toEqual([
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
      ]);
    });
  } finally {
    restore();
  }
});

test("a target renewed after its clipped paint waits for that renewal's own paint", async () => {
  const restore = layOutByTop();
  const selection = document.getSelection();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { body, renewals, target } = markdownBody(result, content, [
        ["Selected paragraph words", 0],
      ]);
      body.className = "dispatch-markdown";
      const paragraph = body.firstElementChild as HTMLElement;
      paragraph.style.cssText = "display:block;float:none;position:static";
      const text = paragraph.firstChild as Text;
      selection?.setBaseAndExtent(text, 2, text, 10);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      expect(target()).toBe(paragraph);
      expect(renewals()).toBe(1);
      frame(216);
      frame(232);
      paragraph.setAttribute("data-top", "-100");
      to(250);
      screen.emit([elementPaint(paragraph, 240)]);
      await batchesRun();
      paragraph.setAttribute("data-top", "0");
      to(260);
      // A readiness change renews the shown paragraph before any sample answers the clipped paint.
      renewInboxOpenBodies([body]);
      await batchesRun();
      expect(renewals()).toBe(2);
      for (const at of [266, 282, 298]) {
        window.dispatchEvent(new Event("scroll"));
        frame(at);
        await batchesRun();
      }
      expect(renewals()).toBe(2);
      expect(target()).toBe(paragraph);
      expect(screen.mark).not.toHaveBeenCalled();
      to(320);
      screen.emit([elementPaint(paragraph, 310)]);
      expect(screen.mark.mock.calls).toEqual([
        [
          "dispatch.inbox.open",
          {
            duration_ms: 210,
            element_timing: "supported",
            estimate_ms: 132,
            press_to_mark_ms: 220,
            render_source: "element",
          },
        ],
      ]);
    });
  } finally {
    selection?.removeAllRanges();
    restore();
  }
});

/** An outer body whose only visible block the reader protects, in a layout the in-place renewal
 *  does not cover, around a nested body below the screen behind one of the outer body's portal
 *  hosts: the outer body stays without a visible target, so each page change rescans both. */
function nestedBelowScreen(result: HTMLElement, content: HTMLElement) {
  content.remove();
  const outer = document.createElement("div");
  outer.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
  outer.setAttribute("data-top", "0");
  outer.innerHTML = '<p data-top="0" style="display:inline-block">Selected outer words</p>';
  const nested = document.createElement("div");
  nested.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
  nested.setAttribute("data-top", "1000");
  nested.innerHTML = '<p data-top="1000">Nested paragraph words</p>';
  outer.append(nested);
  result.append(outer);
  const text = outer.querySelector("p")?.firstChild as Text;
  document.getSelection()?.setBaseAndExtent(text, 2, text, 10);
  const renewed: HTMLElement[] = [];
  renewInboxOpenContent({
    current: () => true,
    done: () => {},
    identifier: "inbox-open:row-1:outer:paint:1:text:0",
    portalHosts: [nested],
    renewed: () => {},
    root: outer,
  });
  renewInboxOpenContent({
    current: () => true,
    done: () => {},
    identifier: "inbox-open:row-1:nested:paint:1:text:0",
    portalHosts: [],
    renewed: (_previous, current) => renewed.push(current),
    root: nested,
  });
  return { nested, renewed };
}

test("a rescan never renews the fresh element of a nested body's own last renewal", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, frame }) => {
      const { renewed } = nestedBelowScreen(result, content);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      expect(renewed.map((element) => element.textContent)).toEqual(["Nested paragraph words"]);
      for (const at of [216, 232, 248, 264, 280]) {
        frame(at);
        await batchesRun();
      }
      expect(renewed).toHaveLength(1);
      expect(renewed[0].isConnected).toBe(true);
    });
  } finally {
    document.getSelection()?.removeAllRanges();
    restore();
  }
});

test("a rescan renews a nested body's holder whose words changed since its last decision", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, frame }) => {
      const { renewed } = nestedBelowScreen(result, content);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      for (const at of [216, 232, 248]) {
        frame(at);
        await batchesRun();
      }
      expect(renewed).toHaveLength(1);
      renewed[0].append(" and more");
      await batchesRun();
      for (const at of [264, 280, 296]) {
        frame(at);
        await batchesRun();
      }
      expect(renewed).toHaveLength(2);
      expect(renewed[0].isConnected).toBe(false);
      expect(renewed[1].textContent).toBe("Nested paragraph words and more");
      expect(renewed[1].isConnected).toBe(true);
    });
  } finally {
    document.getSelection()?.removeAllRanges();
    restore();
  }
});

/** An open whose body is shown with its tagged opening above the screen and a later paragraph
 *  below it, watched until the first decision found nothing usable in view. */
async function laterBelowScreen({
  timings,
  press,
  result,
  content,
  frame,
}: Parameters<Parameters<typeof withNativeInboxOpen>[0]>[0]) {
  const { body, target } = markdownBody(result, content, [
    ["Opening paragraph", -100],
    ["Later paragraph", 1_000],
  ]);
  const later = body.lastElementChild as HTMLElement;
  const cancel = timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
  await batchesRun();
  const first = target();
  frame(216);
  await batchesRun();
  expect(target() === first).toBe(true);
  return { body, cancel, first, later, target };
}

test("a holder that enters view before the observer's first report of it permits a rescan", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async (page) => {
      const { first, later, target } = await laterBelowScreen(page);
      // The column scrolls after the decision and before the observer's first report.
      later.setAttribute("data-top", "0");
      for (const at of [232, 248]) {
        page.frame(at);
        await batchesRun();
      }
      expect(target()?.textContent).toBe("Later paragraph");
      expect(target() === first).toBe(false);
    });
  } finally {
    intersection.restore();
    restore();
  }
});

test("a removed holder's report stops its observation without counting a change", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async (page) => {
      const { later } = await laterBelowScreen(page);
      page.frame(232);
      await batchesRun();
      expect(intersection.observed().includes(later)).toBe(true);
      later.remove();
      await batchesRun();
      // The removal is a mutation the watch counts; its sample runs before the report arrives.
      page.frame(248);
      await batchesRun();
      expect(page.screen.pendingFrame).toBeUndefined();
      // A report that still finds the removed holder in view counts nothing.
      intersection.show(later);
      expect(intersection.observed().includes(later)).toBe(false);
      expect(page.screen.pendingFrame).toBeUndefined();
    });
  } finally {
    intersection.restore();
    restore();
  }
});

test("a holder that only touches the view's edge counts no change, and its first overlap does", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async (page) => {
      const { later, target } = await laterBelowScreen(page);
      page.frame(232);
      await batchesRun();
      expect(page.screen.pendingFrame).toBeUndefined();
      intersection.cross(later, { touching: true });
      expect(page.screen.pendingFrame).toBeUndefined();
      later.setAttribute("data-top", "0");
      intersection.cross(later, { visible: 20 });
      expect(page.screen.pendingFrame).toBeDefined();
      page.frame(248);
      await batchesRun();
      expect(target()?.textContent).toBe("Later paragraph");
    });
  } finally {
    intersection.restore();
    restore();
  }
});

test.each(["completes", "is cancelled"] as const)(
  "an Inbox open removes its load, transition and animation listeners when it %s",
  async (end) => {
    const restore = layOutByTop();
    const intersection = installIntersectionObserver(onScreen);
    try {
      await withNativeInboxOpen(async (page) => {
        const root = document.getElementById("main-content") as HTMLElement;
        const added = spyOn(root, "addEventListener");
        const removed = spyOn(root, "removeEventListener");
        try {
          const { cancel, later, target } = await laterBelowScreen(page);
          const types = ["load", "transitionend", "animationend"];
          const listeners = types.map(
            (type) =>
              added.mock.calls.find(([name, , capture]) => name === type && capture === true)?.[1]
          );
          expect(listeners.every((listener) => listener !== undefined)).toBe(true);
          if (end === "is cancelled") {
            cancel?.();
          } else {
            later.setAttribute("data-top", "0");
            intersection.show(later);
            page.frame(232);
            await batchesRun();
            const fresh = target() as HTMLElement;
            page.to(250);
            page.screen.emit([elementPaint(fresh, 240)]);
            expect(page.screen.mark).toHaveBeenCalledTimes(1);
          }
          const removedEach = types.map((type, index) =>
            removed.mock.calls.some(
              ([name, listener, capture]) =>
                name === type && listener === listeners[index] && capture === true
            )
          );
          expect(removedEach).toEqual([true, true, true]);
        } finally {
          added.mockRestore();
          removed.mockRestore();
        }
      });
    } finally {
      intersection.restore();
      restore();
    }
  }
);

test.each(["completes", "is cancelled"] as const)(
  "an Inbox open stops observing its holders when it %s",
  async (end) => {
    const restore = layOutByTop();
    const intersection = installIntersectionObserver(onScreen);
    try {
      await withNativeInboxOpen(async (page) => {
        const { cancel, later, target } = await laterBelowScreen(page);
        expect(intersection.observed().includes(later)).toBe(true);
        if (end === "is cancelled") {
          cancel?.();
        } else {
          later.setAttribute("data-top", "0");
          intersection.show(later);
          page.frame(232);
          await batchesRun();
          const fresh = target() as HTMLElement;
          expect(fresh.textContent).toBe("Later paragraph");
          page.to(250);
          page.screen.emit([elementPaint(fresh, 240)]);
          expect(page.screen.mark).toHaveBeenCalledTimes(1);
        }
        expect(intersection.observed().length).toBe(0);
      });
    } finally {
      intersection.restore();
      restore();
    }
  }
);

test("a holder added after observation began is observed and its entry into view counts", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async (page) => {
      const { body, target } = await laterBelowScreen(page);
      const added = document.createElement("p");
      added.textContent = "Added paragraph";
      added.setAttribute("data-top", "1000");
      body.append(added);
      await batchesRun();
      page.frame(232);
      await batchesRun();
      expect(intersection.observed().includes(added)).toBe(true);
      page.frame(248);
      await batchesRun();
      added.setAttribute("data-top", "0");
      intersection.show(added);
      page.frame(264);
      await batchesRun();
      expect(target()?.textContent).toBe("Added paragraph");
    });
  } finally {
    intersection.restore();
    restore();
  }
});

test("the watch observes the holders of a nested body and a body's images", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async (page) => {
      const { body } = markdownBody(page.result, page.content, [["Opening paragraph", 1_000]]);
      const nested = document.createElement("div");
      nested.setAttribute(INBOX_OPEN_BODY_ATTRIBUTE, "");
      nested.innerHTML = '<p data-top="1000">Nested paragraph</p>';
      const image = document.createElement("img");
      image.setAttribute("data-top", "1000");
      body.append(nested, image);
      page.timings.drawInboxOpenResult(page.press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      page.frame(216);
      await batchesRun();
      const observed = intersection.observed();
      expect(observed.includes(nested.firstElementChild as Element)).toBe(true);
      expect(observed.includes(image)).toBe(true);
    });
  } finally {
    intersection.restore();
    restore();
  }
});

test("a clipped paint answered with nothing usable is answered again after a page change", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async (page) => {
      const { first, renewals, selection, target } = await clippedWithoutTarget(page);
      try {
        const added = document.createElement("p");
        added.textContent = "Added paragraph words";
        added.setAttribute("data-top", "0");
        first.after(added);
        await batchesRun();
        page.frame(282);
        await batchesRun();
        expect(renewals()).toBe(2);
        expect(target()?.textContent).toBe("Added paragraph words");
        expect(selection?.anchorNode === first.firstChild).toBe(true);
      } finally {
        selection?.removeAllRanges();
      }
    });
  } finally {
    restore();
  }
});

test("an inline style change that moves a holder into view permits a rescan", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async (page) => {
      const { later, target } = await laterBelowScreen(page);
      page.frame(232);
      await batchesRun();
      expect(page.screen.pendingFrame).toBeUndefined();
      later.setAttribute("data-top", "0");
      later.setAttribute("style", "margin-top: 0");
      await batchesRun();
      expect(page.screen.pendingFrame).toBeDefined();
      page.frame(248);
      await batchesRun();
      expect(target()?.textContent).toBe("Later paragraph");
    });
  } finally {
    intersection.restore();
    restore();
  }
});

test.each(["transitionend", "animationend"] as const)(
  "an opacity a %s finishes in a body permits a rescan, and a color transition does not",
  async (type) => {
    const restore = layOutByTop();
    const intersection = installIntersectionObserver(onScreen);
    try {
      await withNativeInboxOpen(async (page) => {
        const { later, target } = await laterBelowScreen(page);
        page.frame(232);
        await batchesRun();
        later.setAttribute("data-top", "0");
        later.dispatchEvent(
          Object.assign(new Event("transitionend", { bubbles: true }), { propertyName: "color" })
        );
        expect(page.screen.pendingFrame).toBeUndefined();
        later.dispatchEvent(
          Object.assign(
            new Event(type, { bubbles: true }),
            type === "transitionend" ? { propertyName: "opacity" } : {}
          )
        );
        expect(page.screen.pendingFrame).toBeDefined();
        page.frame(248);
        await batchesRun();
        expect(target()?.textContent).toBe("Later paragraph");
      });
    } finally {
      intersection.restore();
      restore();
    }
  }
);

test("an image that loads where it lies in a body permits a rescan", async () => {
  const restore = layOutByTop();
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(async (page) => {
      const { body, target } = markdownBody(page.result, page.content, [
        ["Opening paragraph", -100],
      ]);
      const image = document.createElement("img");
      image.setAttribute("data-top", "1000");
      body.append(image);
      page.timings.drawInboxOpenResult(page.press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      for (const at of [216, 232]) {
        page.frame(at);
        await batchesRun();
      }
      expect(target()?.textContent).toBe("Opening paragraph");
      expect(page.screen.pendingFrame).toBeUndefined();
      // Chromium counts a 0 x 0 image as in view, so the observer reports nothing when it loads
      // and grows where it lies: only its load event tells.
      image.setAttribute("data-top", "0");
      image.dispatchEvent(new Event("load"));
      expect(page.screen.pendingFrame).toBeDefined();
      page.frame(248);
      await batchesRun();
      expect(target()?.tagName).toBe("IMG");
    });
  } finally {
    intersection.restore();
    restore();
  }
});

test("an Inbox open whose picture is still loading takes no frame bound, and completes on the loaded picture's paint", async () => {
  const intersection = installIntersectionObserver(onScreen);
  try {
    await withNativeInboxOpen(({ timings, press, content, screen, frame, to }) => {
      // Chromium makes no entry for an image until it has fully loaded, however long its box
      // has been on the page.
      let loaded = false;
      const picture = document.createElement("img");
      Object.defineProperty(picture, "complete", { get: () => loaded });
      picture.setAttribute("elementtiming", "inbox-open:row-1:picture");
      picture.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
      content.removeAttribute("elementtiming");
      content.replaceChildren(picture);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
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
  } finally {
    intersection.restore();
  }
});

test("a body that completes after its press and before its watch arms takes its completion renewal", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { renewals, target } = markdownBody(result, content, [["Opening paragraph", 0]]);
      await batchesRun();
      const first = target() as HTMLElement;
      expect(first.textContent).toBe("Opening paragraph");
      expect(renewals()).toBe(1);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      for (const at of [216, 232]) {
        frame(at);
        await batchesRun();
      }
      expect(renewals()).toBe(1);
      to(250);
      screen.emit([elementPaint(first, 240)]);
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
  } finally {
    restore();
  }
});

/** The open of a one-paragraph body, completed at its renewed paragraph's paint; then a live
 *  refresh draws the body again as its next completed paint generation, with no open waiting. */
async function refreshedAfterMark({
  timings,
  press,
  result,
  content,
  screen,
  to,
}: Parameters<Parameters<typeof withNativeInboxOpen>[0]>[0]) {
  const { body, target } = markdownBody(result, content, [["Opening paragraph", 0]]);
  timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
  await batchesRun();
  const first = target() as HTMLElement;
  to(250);
  screen.emit([elementPaint(first, 240)]);
  expect(screen.mark).toHaveBeenCalledTimes(1);
  let refreshed = 0;
  const finished: (HTMLElement | undefined)[] = [];
  renewInboxOpenContent({
    current: () => true,
    done: (fresh) => {
      if (fresh !== first) first.removeAttribute("elementtiming");
      finished.push(fresh);
    },
    identifier: "inbox-open:row-1:body:paint:2:text:0",
    portalHosts: [],
    renewed: () => {
      refreshed++;
    },
    root: body,
  });
  await batchesRun();
  return { body, finished, refreshed: () => refreshed };
}

test("a body drawn again after its open's mark is not renewed and still ends its deferred drawing", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async (page) => {
      const { body, finished, refreshed } = await refreshedAfterMark(page);
      expect(refreshed()).toBe(0);
      expect(finished).toEqual([undefined]);
      expect(body.querySelector("[elementtiming]")).toBeNull();
    });
  } finally {
    restore();
  }
});

test("the next press completes natively on a body drawn while no open waited", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async (page) => {
      const { body, refreshed } = await refreshedAfterMark(page);
      const { timings, result, screen, frame, to } = page;
      to(400);
      const next = timings.beginNamedPress("dispatch.inbox.open", {
        isTrusted: true,
        target: result,
        timeStamp: 400,
        type: "click",
      });
      if (next?.name !== "dispatch.inbox.open") throw new Error("The next open was not timed");
      timings.armInboxOpenBound(
        next,
        () => true,
        () => undefined
      );
      to(500);
      timings.drawInboxOpenResult(next, OPEN_RESULT, () => true, false, "row-1");
      frame(516);
      await batchesRun();
      expect(refreshed()).toBe(1);
      const fresh = body.querySelector<HTMLElement>('[elementtiming$=":paint:2:text:0"]');
      expect(fresh?.textContent).toBe("Opening paragraph");
      to(540);
      screen.emit([elementPaint(fresh as HTMLElement, 530)]);
      expect(screen.mark).toHaveBeenCalledTimes(2);
      expect(screen.mark.mock.calls[1]?.[1]).toMatchObject({ render_source: "element" });
    });
  } finally {
    restore();
  }
});

test("the next press completes natively on a completed body its earlier open untagged", async () => {
  const restore = layOutByTop();
  try {
    await withNativeInboxOpen(async ({ timings, press, result, content, screen, frame, to }) => {
      const { body, renewals, target } = markdownBody(result, content, [["Opening paragraph", 0]]);
      timings.drawInboxOpenResult(press, OPEN_RESULT, () => true, false, "row-1");
      await batchesRun();
      const first = target() as HTMLElement;
      to(250);
      screen.emit([elementPaint(first, 240)]);
      expect(screen.mark).toHaveBeenCalledTimes(1);
      expect(first.isConnected).toBe(true);
      expect(body.querySelector("[elementtiming]")).toBeNull();
      to(400);
      const next = timings.beginNamedPress("dispatch.inbox.open", {
        isTrusted: true,
        target: result,
        timeStamp: 400,
        type: "click",
      });
      if (next?.name !== "dispatch.inbox.open") throw new Error("The next open was not timed");
      timings.armInboxOpenBound(
        next,
        () => true,
        () => undefined
      );
      to(500);
      timings.drawInboxOpenResult(next, OPEN_RESULT, () => true, false, "row-1");
      frame(516);
      await batchesRun();
      expect(renewals()).toBe(2);
      const fresh = body.querySelector<HTMLElement>("[elementtiming]");
      expect(fresh?.getAttribute("elementtiming")).toBe("inbox-open:row-1:body:paint:1:text:0");
      expect(fresh?.textContent).toBe("Opening paragraph");
      expect(fresh === first).toBe(false);
      to(540);
      screen.emit([elementPaint(fresh as HTMLElement, 530)]);
      expect(screen.mark).toHaveBeenCalledTimes(2);
      expect(screen.mark.mock.calls[1]?.[1]).toMatchObject({
        duration_ms: 130,
        render_source: "element",
      });
    });
  } finally {
    restore();
  }
});
