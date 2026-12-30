import { expect, spyOn, test } from "bun:test";
import type { AskTranscript } from "../../../../shared/ask";
import type { Selection } from "../../../../shared/contract";
import { apiRoutes } from "../../../../shared/page-markers";
import { AskNoResponseError, cancelAsk, readAsk, readTranscript, startAsk } from "./api";

const window = { from: "2025-01-01T00:00:00Z", to: "2025-01-02T00:00:00Z" };
const selection: Selection = { scope: { kind: "roots", roots: ["DEMO-3", "DEMO-11"] }, window };
const jobId = "0194224e-0000-7000-8000-000000000001";
const previous = "0194224e-0000-7000-8000-000000000002";

function replaceFetch(read: (...args: Parameters<typeof fetch>) => Promise<Response>) {
  return spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(read, { preconnect: globalThis.fetch.preconnect })
  );
}

// Fails if a POST loses its JSON content type, which the server requires on start and cancel.
test("a follow-up submits both roots and the fixed window, then cancels only its own job", async () => {
  const requests: {
    path: string;
    method: string;
    contentType: string | null;
    params: Record<string, string>;
    body: unknown;
  }[] = [];
  const fetch = replaceFetch(async (input, options) => {
    const url = new URL(String(input), "https://activity.example");
    requests.push({
      path: url.pathname,
      method: options?.method ?? "GET",
      contentType: new Headers(options?.headers).get("Content-Type"),
      params: Object.fromEntries(url.searchParams),
      body: typeof options?.body === "string" ? JSON.parse(options.body) : null,
    });
    const status =
      url.pathname === apiRoutes.askCancel
        ? "cancelled"
        : url.pathname === apiRoutes.askStatus
          ? "reading"
          : "planning";
    return Response.json({ id: jobId, status, elapsedMs: 60 });
  });
  try {
    const first = await startAsk(selection, {
      question: "How many issues are in scope, not across all projects?",
      previous,
      mode: "scoped",
    });
    expect(first.status).toBe("planning");
    expect((await readAsk(first.id, new AbortController().signal)).status).toBe("reading");
    expect((await cancelAsk(first.id)).status).toBe("cancelled");
    expect(requests).toEqual([
      {
        path: apiRoutes.ask,
        method: "POST",
        contentType: "application/json",
        params: {
          root: "DEMO-3",
          related: "DEMO-11",
          from: "2025-01-01T00:00:00Z",
          to: "2025-01-02T00:00:00Z",
        },
        body: {
          question: "How many issues are in scope, not across all projects?",
          previous,
          mode: "scoped",
        },
      },
      {
        path: apiRoutes.askStatus,
        method: "GET",
        contentType: null,
        params: { id: jobId },
        body: null,
      },
      {
        path: apiRoutes.askCancel,
        method: "POST",
        contentType: "application/json",
        params: { id: jobId },
        body: null,
      },
    ]);
  } finally {
    fetch.mockRestore();
  }
});

test("Ask preserves the server's scope conflict instead of returning an answer", async () => {
  const fetch = replaceFetch(async () =>
    Response.json(
      { error: { code: "scope_conflict", message: "Keep the selected issue scope." } },
      { status: 409 }
    )
  );
  try {
    await expect(startAsk(selection, { question: "Search all projects." })).rejects.toMatchObject({
      code: "scope_conflict",
      message: "Keep the selected issue scope.",
    });
  } finally {
    fetch.mockRestore();
  }
});

test("Ask rejects a malformed progress response", async () => {
  const fetch = replaceFetch(async () => Response.json({ id: jobId, status: "done" }));
  try {
    await expect(readAsk(jobId, new AbortController().signal)).rejects.toThrow(
      "The server returned an invalid Ask response."
    );
  } finally {
    fetch.mockRestore();
  }
});

// Fails if a failed connection is reported like a server refusal, or if an abort is reported as one.
test("Ask tells a request with no response apart from a cancelled one", async () => {
  const fetch = replaceFetch(async (_, options) => {
    if (options?.signal?.aborted) throw options.signal.reason;
    throw new TypeError("Failed to fetch");
  });
  try {
    await expect(startAsk(selection, { question: "How many issues?" })).rejects.toBeInstanceOf(
      AskNoResponseError
    );
    const controller = new AbortController();
    controller.abort(new DOMException("The view closed.", "AbortError"));
    await expect(readAsk(jobId, controller.signal)).rejects.toMatchObject({ name: "AbortError" });
  } finally {
    fetch.mockRestore();
  }
});

const transcriptHref = `${apiRoutes.askTranscript}?root=DEMO-3&host=host-a&session=session-1`;
const transcript: AskTranscript = {
  receipt: {
    ...selection,
    window,
    label: "DEMO-3",
    generation: "generation-1",
    publishedAt: "2025-01-02T00:00:00Z",
    coverage: [
      { source: "transcripts", host: "host-a", through: null, state: "unknown", detail: null },
    ],
    refreshError: null,
  },
  issue: "DEMO-3",
  host: "host-a",
  session: "session-1",
  entries: [{ id: "e1", at: "2025-01-01T03:00:00Z", kind: "user", text: "Fix the parser." }],
  truncated: false,
};

// Fails if the transcript reader requests another URL or skips the contract check.
test("a transcript link reads its own URL and checks the response", async () => {
  const requests: string[] = [];
  const fetch = replaceFetch(async (input) => {
    requests.push(String(input));
    return Response.json(requests.length === 1 ? transcript : { entries: [] });
  });
  try {
    expect(await readTranscript(transcriptHref, new AbortController().signal)).toEqual(transcript);
    await expect(readTranscript(transcriptHref, new AbortController().signal)).rejects.toThrow(
      "The server returned an invalid transcript response."
    );
    expect(requests).toEqual([transcriptHref, transcriptHref]);
  } finally {
    fetch.mockRestore();
  }
});

// Fails if a transcript error hides the server's code and message.
test("a refused transcript read keeps the server's message", async () => {
  const fetch = replaceFetch(async () =>
    Response.json(
      { error: { code: "not_found", message: "The session is not linked to DEMO-3." } },
      { status: 404 }
    )
  );
  try {
    await expect(
      readTranscript(transcriptHref, new AbortController().signal)
    ).rejects.toMatchObject({
      code: "not_found",
      message: "The session is not linked to DEMO-3.",
    });
  } finally {
    fetch.mockRestore();
  }
});
