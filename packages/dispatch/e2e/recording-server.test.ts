import { expect, test } from "bun:test";

import { startRecordingServer } from "./recording-server";

test("only a synthetic form POST records the marker", async () => {
  const recorder = await startRecordingServer();
  try {
    expect(recorder.markerWasWritten()).toBe(false);
    const read = await fetch(`${recorder.origin}/form`);
    expect(read.status).toBe(204);
    expect(recorder.markerWasWritten()).toBe(false);

    const write = await fetch(`${recorder.origin}/form`, { method: "POST" });
    expect(write.status).toBe(204);
    expect(recorder.markerWasWritten()).toBe(true);
    expect(recorder.requests()).toEqual([
      { method: "GET", path: "/form", time: expect.any(Number) },
      { method: "POST", path: "/form", time: expect.any(Number) },
    ]);
  } finally {
    await recorder.stop();
  }
});
