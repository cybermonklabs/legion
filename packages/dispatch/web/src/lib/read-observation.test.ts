import { expect, spyOn, test } from "bun:test";

import {
  beginRead,
  endRead,
  lastReadEnd,
  noteLiveFrame,
  observedBetween,
  readsInFlight,
} from "./read-observation";

test("in-flight reads and bytes are counted per answer, in the window asked for", () => {
  const now = spyOn(performance, "now").mockReturnValue(1_000);
  try {
    const first = beginRead("/api/v1/issues/CORE-1");
    const second = beginRead("/api/v1/issues/CORE-1");
    expect(readsInFlight()).toBe(2);
    now.mockReturnValue(1_200);
    endRead(first, 700);
    noteLiveFrame(40);
    expect(readsInFlight()).toBe(1);
    now.mockReturnValue(1_500);
    endRead(second, 900);
    noteLiveFrame(60);
    expect(readsInFlight()).toBe(0);
    expect(lastReadEnd()).toBe(1_500);

    expect(observedBetween(0, Number.POSITIVE_INFINITY)).toEqual({
      liveBytes: 100,
      reads: [
        { at: 1_200, bytes: 700, path: "/api/v1/issues/CORE-1" },
        { at: 1_500, bytes: 900, path: "/api/v1/issues/CORE-1" },
      ],
    });
    expect(observedBetween(1_300, Number.POSITIVE_INFINITY)).toEqual({
      liveBytes: 60,
      reads: [{ at: 1_500, bytes: 900, path: "/api/v1/issues/CORE-1" }],
    });
    expect(observedBetween(0, 1_300)).toEqual({
      liveBytes: 40,
      reads: [{ at: 1_200, bytes: 700, path: "/api/v1/issues/CORE-1" }],
    });

    // A read ended twice, as a transport that reports a failure after a partial body might, is
    // counted once.
    endRead(second, 900);
    expect(observedBetween(1_300, Number.POSITIVE_INFINITY).reads).toHaveLength(1);
  } finally {
    now.mockRestore();
  }
});
