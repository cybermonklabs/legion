import { expect, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { type Receipt, receiptSchema, type Selection } from "../../shared/contract";
import { readActivity, subscribeWarming, warmingNotice } from "./api";

const selection = {
  scope: { kind: "project", project: "TEST" },
  window: { from: "2025-01-01T00:00:00Z", to: "2025-01-02T00:00:00Z" },
} satisfies Selection;
const receipt: Receipt = {
  ...selection,
  label: "TEST",
  generation: "example-generation",
  publishedAt: "2025-01-02T00:00:00Z",
  coverage: [{ source: "example", host: null, through: null, state: "unknown", detail: null }],
  refreshError: null,
};
const schema = z.strictObject({ receipt: receiptSchema });
const words =
  "Activity is building its first data set after a restart. Step 9 of 15: reading coverage. It started 6 minutes ago. This page loads when the data set is ready.";

test("while the service builds its first data set, the page shows the server's words", async () => {
  const responses = [
    Response.json(
      { error: { code: "warming", message: words } },
      { status: 503, headers: { "Retry-After": "1" } }
    ),
    Response.json({ receipt }),
  ];
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => responses.shift() ?? Response.json({ receipt }), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  const seen: (string | null)[] = [];
  const stop = subscribeWarming(() => seen.push(warmingNotice()));
  try {
    expect(warmingNotice()).toBeNull();
    const read = readActivity("/api/example", schema, selection, new AbortController().signal);
    await until("the notice to show", () => warmingNotice() === words);
    expect(await read).toEqual({ receipt });
    expect(warmingNotice()).toBeNull();
    expect(seen).toEqual([words, null]);
  } finally {
    stop();
    fetch.mockRestore();
  }
});

test("a read that the service answered just before its first data set was published tries again", async () => {
  const building =
    "Activity is preparing its first data set. This page loads when the data set is ready.";
  const responses = [
    Response.json(
      { error: { code: "model_building", message: building } },
      { status: 503, headers: { "Retry-After": "1" } }
    ),
    Response.json({ receipt }),
  ];
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => responses.shift() ?? Response.json({ receipt }), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  const seen: (string | null)[] = [];
  const stop = subscribeWarming(() => seen.push(warmingNotice()));
  try {
    const read = readActivity("/api/example", schema, selection, new AbortController().signal);
    expect(await read).toEqual({ receipt });
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(seen).toEqual([building, null]);
  } finally {
    stop();
    fetch.mockRestore();
  }
});

test("a cancelled wait clears the notice", async () => {
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async () =>
        Response.json(
          { error: { code: "warming", message: words } },
          { status: 503, headers: { "Retry-After": "30" } }
        ),
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  const controller = new AbortController();
  try {
    const read = readActivity("/api/example", schema, selection, controller.signal);
    await until("the notice to show", () => warmingNotice() === words);
    controller.abort();
    await read.catch(() => undefined);
    expect(warmingNotice()).toBeNull();
  } finally {
    fetch.mockRestore();
  }
});
