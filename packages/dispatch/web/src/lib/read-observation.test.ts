import { expect, spyOn, test } from "bun:test";

import type * as ReadObservation from "./read-observation";
import { utf8Length } from "./read-observation";

test("in-flight reads and bytes are counted per answer", async () => {
  // A module of its own: the observation's state lives as long as the page's module does.
  const fresh = "per-answer";
  const observation: typeof ReadObservation = await import(`./read-observation.ts?${fresh}`);
  const now = spyOn(performance, "now").mockReturnValue(1_000);
  try {
    const first = observation.beginRead("/api/v1/issues/CORE-1");
    const second = observation.beginRead("/api/v1/issues/CORE-1");
    expect(observation.readsInFlight()).toBe(2);
    now.mockReturnValue(1_200);
    observation.endRead(first, 700);
    observation.noteLiveFrame(40);
    expect(observation.readsInFlight()).toBe(1);
    now.mockReturnValue(1_500);
    observation.endRead(second, 900);
    observation.noteLiveFrame(60);
    expect(observation.readsInFlight()).toBe(0);

    expect(observation.observedSince(0)).toEqual({
      liveBytes: 100,
      reads: [
        { at: 1_200, bytes: 700, path: "/api/v1/issues/CORE-1" },
        { at: 1_500, bytes: 900, path: "/api/v1/issues/CORE-1" },
      ],
    });
    expect(observation.observedSince(1_300)).toEqual({
      liveBytes: 60,
      reads: [{ at: 1_500, bytes: 900, path: "/api/v1/issues/CORE-1" }],
    });

    // A read ended twice, as a transport that reports a failure after a partial body might, is
    // counted once.
    observation.endRead(second, 900);
    expect(observation.readsInFlight()).toBe(0);
    expect(observation.observedSince(1_300).reads).toHaveLength(1);
  } finally {
    now.mockRestore();
  }
});

test("a text frame's length is its UTF-8 bytes, as the browser received them", () => {
  for (const text of ["", "plain", "café", "€ 5", "😀 and 𝄞", "\ud800 lone"]) {
    expect(utf8Length(text)).toBe(new TextEncoder().encode(text).byteLength);
  }
});
