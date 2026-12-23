import { expect, test } from "bun:test";
import type { RumEvent } from "@datadog/browser-rum-slim";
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
