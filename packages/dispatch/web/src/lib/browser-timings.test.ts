import { expect, spyOn, test } from "bun:test";
import type { RumEvent } from "@datadog/browser-rum-slim";
import { DISPATCH_TIMING_ID_HEADER } from "@legion/contracts/dispatch-api-limits";
import { holdPageModal } from "@legion/design/ui";

import { spyOnTimingMarks } from "../__tests__/first-screen-timing";
import { nextFrame } from "../__tests__/frames";
import { createApiClient } from "../api/client";
import { visible } from "./browser-timing-draws";
import {
  beginNamedPress,
  identifyBrowserUser,
  registerNamedWrite,
  startBrowserVisit,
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
  const phone = place !== "main" && place !== "desktop";
  margin.getBoundingClientRect = () => new DOMRect(0, phone ? 200 : 0, 100, 100);
  document.body.append(main, margin);
  const dialog = document.createElement("section");
  dialog.setAttribute("role", "dialog");
  dialog.style.position = "fixed";
  const scroller = document.createElement("div");
  scroller.style.overflowY = "auto";
  scroller.getBoundingClientRect = () => new DOMRect(0, 50, 100, 100);
  if (place === "thread") {
    dialog.dataset.phoneThread = "";
    dialog.append(scroller);
    document.body.append(dialog);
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
    dialog.remove();
    history.replaceState(null, "", originalURL);
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    startView.mockRestore();
    reset.mockRestore();
    mark.mockRestore();
    tracking.mockRestore();
  }
});

test("a row behind an open dialog is drawn, and a row that the page itself hides is not", () => {
  const draw = (around: string) => {
    const box = document.createElement("div");
    box.innerHTML = `${around}<p></p>`;
    const row = box.querySelector("p") as HTMLElement;
    row.getBoundingClientRect = () => new DOMRect(0, 10, 20, 20);
    document.body.append(box);
    return { box, row };
  };
  const page = draw("");
  const copy = draw("");
  copy.box.setAttribute("aria-hidden", "true");
  const dialog = document.createElement("div");
  document.body.append(dialog);
  const close = holdPageModal(dialog);
  try {
    expect(page.box.getAttribute("aria-hidden"), "the dialog hides nothing").toBe("true");
    expect(visible(page.row)).toBe(true);
    expect(visible(copy.row)).toBe(false);
  } finally {
    close();
    for (const part of [page.box, copy.box, dialog]) part.remove();
  }
});

const ANSWER_PANELS = ["conversation", "spec", "verification", "decisions", "plan"] as const;

test.each([...ANSWER_PANELS])(
  "a named answer in the %s panel is measured to its row in that panel",
  async (tab) => {
    const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
    const mark = spyOnTimingMarks();
    const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
    const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
    const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
    const originalURL = location.href;
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    const main = document.createElement("main");
    main.id = "main-content";
    const panels = new Map(
      ANSWER_PANELS.map((each) => {
        const panel = document.createElement("div");
        panel.id = `issue-${each}-panel`;
        main.append(panel);
        return [each, panel] as const;
      })
    );
    document.body.append(main);
    const own = panels.get(tab) as HTMLElement;
    const other = panels.get(tab === "conversation" ? "spec" : "conversation") as HTMLElement;
    const askId = "00000000-0000-4000-8000-000000000031";
    const at = "2026-12-31T12:00:00Z";
    const form = document.createElement("form");
    form.setAttribute("data-ask-answer-form", askId);
    const button = document.createElement("button");
    form.append(button);
    own.append(form);
    const draw = (panel: HTMLElement) => {
      const row = document.createElement("p");
      row.setAttribute("data-ask-answer-result", askId);
      row.setAttribute("data-ask-answer-at", at);
      row.getBoundingClientRect = () => new DOMRect(0, 75, 20, 20);
      panel.append(row);
    };
    const frames = async () => {
      for (let frame = 0; frame < 4; frame++) await nextFrame();
    };
    const issueKey = "EXAMPLE-1";
    const path = `/issues/${issueKey}/${tab}`;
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
      const response = Response.json(
        { answer: { at }, id: askId, state: "answered" },
        {
          headers: { [DISPATCH_TIMING_ID_HEADER]: "6b8adbc8-9422-4055-9250-4d858c646d18" },
          status: 200,
        }
      );
      await createApiClient(() => Promise.resolve(response)).answerAsk(
        askId,
        { expected_edited_at: null, selected: ["Ship"], text: null },
        { key: "answer" }
      );
      draw(other);
      await frames();
      expect(mark, "a row drawn in another panel").not.toHaveBeenCalled();
      draw(own);
      await frames();
      expect(mark).toHaveBeenCalledTimes(1);
      expect(mark).toHaveBeenCalledWith(
        "dispatch.issue.answer",
        expect.objectContaining({
          render_source: "frame_bound",
          request_route: "/api/v1/asks/{id}/answer",
        })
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
  }
);
