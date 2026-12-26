import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";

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

test("the local recorder's responses cannot be cached", async () => {
  const recorder = await startRecordingServer();
  try {
    const response = await fetch(`${recorder.origin}/frame-ready?nonce=${randomUUID()}`);
    expect(response.status).toBe(204);
    expect(response.headers.get("cache-control")).toBe("no-store");
  } finally {
    await recorder.stop();
  }
});

test("the same version address serves identical bytes with only disposition changed", async () => {
  const recorder = await startRecordingServer();
  try {
    const path = "/api/v1/artifacts/synthetic/versions/1";
    const body = new TextEncoder().encode("<p>synthetic</p>");
    recorder.setVersion(path, body, { "content-type": "text/html", "cache-control": "no-store" });
    const attachment = await fetch(`${recorder.origin}${path}`);
    expect(attachment.status).toBe(200);
    expect(attachment.headers.get("content-disposition")).toBe("attachment");
    expect(new Uint8Array(await attachment.arrayBuffer())).toEqual(body);
    recorder.setVersionDisposition("inline");
    const inline = await fetch(`${recorder.origin}${path}`);
    expect(inline.status).toBe(200);
    expect(new Uint8Array(await inline.arrayBuffer())).toEqual(body);
    const firstHeaders = Object.fromEntries(attachment.headers);
    const secondHeaders = Object.fromEntries(inline.headers);
    expect(secondHeaders).toEqual({ ...firstHeaders, "content-disposition": "inline" });
    expect(recorder.requests().map((request) => request.path)).toEqual([path, path]);
  } finally {
    await recorder.stop();
  }
});
