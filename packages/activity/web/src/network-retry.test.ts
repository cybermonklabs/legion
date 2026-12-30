import { expect, spyOn, test } from "bun:test";
import { getEventListeners } from "node:events";
import { settled, until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { type Receipt, receiptSchema, type Selection } from "../../shared/contract";
import { apiRoutes, type ReadTag, revisionHeader, windowKey } from "../../shared/page-markers";
import { readActivity, untilWarmWithoutWindow, watchActivityRevision } from "./api";

const selection = {
  scope: { kind: "project", project: "TEST" },
  window: { from: "2025-01-01T00:00:00Z", to: "2025-01-02T00:00:00Z" },
} satisfies Selection;
const readFor = windowKey(selection.window);
const tag: ReadTag = { role: "first", attempt: 1, window: readFor };
const receipt: Receipt = {
  ...selection,
  label: "TEST",
  generation: "example-generation",
  publishedAt: "2025-01-02T00:00:00Z",
  coverage: [{ source: "example", host: null, through: null, state: "unknown", detail: null }],
  refreshError: null,
};
const schema = z.strictObject({ receipt: receiptSchema });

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

test("a read that got no answer is sent again, two times, before the page shows an error", async () => {
  const fetch = answers(new TypeError("Failed to fetch"), new TypeError("Failed to fetch"));
  try {
    const read = readActivity(
      "/api/example",
      schema,
      selection,
      new AbortController().signal,
      {},
      tag
    );
    expect(await read).toEqual({ receipt, readFor });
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
    const read = readActivity(
      "/api/example",
      schema,
      selection,
      new AbortController().signal,
      {},
      tag
    );
    await expect(read).rejects.toThrow("Failed to fetch");
    expect(fetch).toHaveBeenCalledTimes(3);
  } finally {
    fetch.mockRestore();
  }
});

test("an HTTP error is not sent again", async () => {
  const fetch = answers(new Response("broken", { status: 500 }));
  try {
    const read = readActivity(
      "/api/example",
      schema,
      selection,
      new AbortController().signal,
      {},
      tag
    );
    await expect(read).rejects.toThrow("The server returned HTTP 500.");
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    fetch.mockRestore();
  }
});

test.each([null, "1"])(
  "a store refusal retries only when it gives a delay (%s)",
  async (retry) => {
    const message = "The selected replica has a hold.";
    const outcome = Response.json(
      { error: { code: "unavailable", message } },
      {
        status: 503,
        headers: retry === null ? {} : { "Retry-After": retry },
      }
    );
    const fetch = answers(outcome);
    try {
      const read = readActivity(
        apiRoutes.timelineTranscript,
        schema,
        selection,
        new AbortController().signal,
        {},
        tag
      );
      if (retry === null) await expect(read).rejects.toThrow(message);
      else expect(await read).toEqual({ receipt, readFor });
      expect(fetch).toHaveBeenCalledTimes(retry === null ? 1 : 2);
    } finally {
      fetch.mockRestore();
    }
  },
  8_000
);

test("a request other than GET that got no answer is not sent again", async () => {
  const fetch = answers(new TypeError("Failed to fetch"));
  try {
    const sent = untilWarmWithoutWindow("/api/example", {
      method: "POST",
      signal: new AbortController().signal,
    });
    await expect(sent).rejects.toThrow("Failed to fetch");
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    fetch.mockRestore();
  }
});

test.each([
  { wait: "first", sends: 1 },
  { wait: "second", sends: 2 },
])(
  "a read cancelled during the $wait wait to send again ends with its reason",
  async ({ sends }) => {
    const fetch = answers(new TypeError("Failed to fetch"), new TypeError("Failed to fetch"));
    const controller = new AbortController();
    const reason = new Error("The page closed.");
    try {
      const read = readActivity("/api/example", schema, selection, controller.signal, {}, tag);
      await until(
        "the read to wait before it sends again",
        () =>
          fetch.mock.calls.length === sends &&
          getEventListeners(controller.signal, "abort").length > 0
      );
      controller.abort(reason);
      expect(await settled("the cancelled read to end", read).catch((error) => error)).toBe(reason);
      expect(fetch).toHaveBeenCalledTimes(sends);
      expect(getEventListeners(controller.signal, "abort")).toHaveLength(0);
    } finally {
      fetch.mockRestore();
    }
  }
);

test("the reload notice waits for the answer that a read sent again gets", async () => {
  let updates = 0;
  const stop = watchActivityRevision(() => updates++);
  const tagged = (revision: string) =>
    Response.json({ receipt }, { headers: { [revisionHeader]: revision } });
  const held = Promise.withResolvers<Response>();
  const results: (Response | Error | Promise<Response>)[] = [
    tagged("build-a"),
    new TypeError("Failed to fetch"),
    held.promise,
  ];
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async () => {
        const next = results.shift() ?? Response.json({ receipt });
        if (next instanceof Error) throw next;
        return next;
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  try {
    await readActivity("/api/example", schema, selection, new AbortController().signal, {}, tag);
    const read = readActivity(
      "/api/example",
      schema,
      selection,
      new AbortController().signal,
      {},
      tag
    );
    await until("the read to be sent again", () => fetch.mock.calls.length === 3);
    expect(updates).toBe(0);
    held.resolve(tagged("build-b"));
    expect(await read).toEqual({ receipt, readFor });
    expect(updates).toBe(1);
  } finally {
    stop();
    fetch.mockRestore();
  }
});

test("a read is not sent again after an answer, also when its revision check fails", async () => {
  const stop = watchActivityRevision(() => {
    throw new Error("The revision check failed.");
  });
  const tagged = (revision: string) =>
    Response.json({ receipt }, { headers: { [revisionHeader]: revision } });
  const fetch = answers(tagged("build-a"), tagged("build-b"));
  try {
    await readActivity("/api/example", schema, selection, new AbortController().signal, {}, tag);
    await expect(
      readActivity("/api/example", schema, selection, new AbortController().signal, {}, tag)
    ).rejects.toThrow("The revision check failed.");
    expect(fetch).toHaveBeenCalledTimes(2);
  } finally {
    stop();
    fetch.mockRestore();
  }
});
