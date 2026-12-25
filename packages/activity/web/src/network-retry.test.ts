import { expect, spyOn, test } from "bun:test";
import { z } from "zod";
import { type Receipt, receiptSchema, type Selection } from "../../shared/contract";
import { readActivity, untilWarm } from "./api";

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

/** Replaces `fetch` with one that takes its answers in turn; an Error is a request with no answer. */
function answers(...results: (Response | Error)[]) {
  return spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async () => {
        const next = results.shift() ?? Response.json({ receipt });
        if (next instanceof Error) throw next;
        return next;
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
}

// Fails if a read that got no answer at all goes straight to the page's error: a connection that
// a network change dropped then leaves the page on "Failed to fetch" and its Retry button.
test("a read that got no answer is sent again, two times, before the page shows an error", async () => {
  const fetch = answers(new TypeError("Failed to fetch"), new TypeError("Failed to fetch"));
  try {
    const read = readActivity("/api/example", schema, selection, new AbortController().signal);
    expect(await read).toEqual({ receipt });
    expect(fetch).toHaveBeenCalledTimes(3);
  } finally {
    fetch.mockRestore();
  }
});

test("a read that gets no answer three times shows the error", async () => {
  const fetch = answers(
    new TypeError("Failed to fetch"),
    new TypeError("Failed to fetch"),
    new TypeError("Failed to fetch")
  );
  try {
    const read = readActivity("/api/example", schema, selection, new AbortController().signal);
    await expect(read).rejects.toThrow("Failed to fetch");
    expect(fetch).toHaveBeenCalledTimes(3);
  } finally {
    fetch.mockRestore();
  }
});

// Fails if the retry covers more than a missing answer: an HTTP error is the server's answer.
test("an HTTP error is not sent again", async () => {
  const fetch = answers(new Response("broken", { status: 500 }));
  try {
    const read = readActivity("/api/example", schema, selection, new AbortController().signal);
    await expect(read).rejects.toThrow("The server returned HTTP 500.");
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    fetch.mockRestore();
  }
});

// Fails if a request that may have changed something is sent twice.
test("a request other than GET that got no answer is not sent again", async () => {
  const fetch = answers(new TypeError("Failed to fetch"));
  try {
    const sent = untilWarm("/api/example", {
      method: "POST",
      signal: new AbortController().signal,
    });
    await expect(sent).rejects.toThrow("Failed to fetch");
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    fetch.mockRestore();
  }
});

test("a read cancelled while it waits to try again is not sent again", async () => {
  const fetch = answers(new TypeError("Failed to fetch"));
  const controller = new AbortController();
  try {
    const read = readActivity("/api/example", schema, selection, controller.signal);
    controller.abort(new Error("The page closed."));
    await expect(read).rejects.toThrow("The page closed.");
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    fetch.mockRestore();
  }
});
