import { expect, spyOn, test } from "bun:test";
import { InfiniteQueryObserver, QueryClient } from "@tanstack/react-query";
import type { Receipt, Selection } from "../../../../shared/contract";
import { apiRoutes } from "../../../../shared/page-markers";
import { registerDom } from "../../../test/dom";
import type { Target } from "./inspector";

await registerDom("http://activity.test/timeline");
const { transcriptPages } = await import("./inspector");

const window = { from: "2026-01-01T00:00:00.000Z", to: "2026-01-01T03:00:00.000Z" };
const selection: Selection = { scope: { kind: "roots", roots: ["TEST-1"] }, window };
const receipt: Receipt = {
  scope: selection.scope,
  window,
  label: "TEST-1",
  generation: "generation-1",
  publishedAt: window.to,
  coverage: [
    { source: "read model", host: null, through: window.to, state: "complete", detail: null },
  ],
  refreshError: null,
};
const measures = {
  buckets: [1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 1,
  activityThrough: null,
};
const group: Target["group"] = {
  kind: "issue",
  key: "TEST-1",
  row: { key: "TEST-1", title: null, status: null, sessions: 1, marks: [], ...measures },
};
const role = { role: "worker", sessions: 1, ...measures };
const session: Target = {
  kind: "session",
  group,
  role,
  session: {
    host: "host-a",
    sessionId: "session-1",
    title: null,
    startedAt: window.from,
    endedAt: window.to,
    evidence: ["title"],
    ...measures,
  },
};
const page = {
  receipt,
  entries: { rows: [{ id: "e1", at: window.from, kind: "text", text: "Recorded" }], next: null },
};

// Fails if opening a session's panel does not start the first transcript read, or if the
// Transcript tab reads under another key and so waits for a second read.
test("an open session panel reads the first transcript page once, and the tab reuses it", async () => {
  const requests: string[] = [];
  const stub = Object.assign(
    async (input: Parameters<typeof fetch>[0]) => {
      requests.push(String(input));
      return Response.json(page);
    },
    { preconnect: globalThis.fetch.preconnect }
  );
  const fetch = spyOn(globalThis, "fetch").mockImplementation(stub);
  // The page's client keeps a result for 30 s.
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const stops: (() => void)[] = [];
  try {
    const panel = new InfiniteQueryObserver(client, transcriptPages(session, selection, receipt));
    const loaded = Promise.withResolvers<void>();
    stops.push(panel.subscribe((result) => result.isSuccess && loaded.resolve()));
    await loaded.promise;
    expect(requests).toEqual([
      `${apiRoutes.timelineTranscript}?from=2026-01-01T00%3A00%3A00.000Z&to=2026-01-01T03%3A00%3A00.000Z&root=TEST-1&issue=TEST-1&host=host-a&session=session-1&generation=generation-1`,
    ]);
    const tab = new InfiniteQueryObserver(client, transcriptPages(session, selection, receipt));
    expect(tab.getCurrentResult().data?.pages[0]?.entries.rows.map(({ text }) => text)).toEqual([
      "Recorded",
    ]);
    stops.push(tab.subscribe(() => {}));
    for (const target of [
      { kind: "group", group } as const,
      { kind: "role", group, role } as const,
    ])
      stops.push(
        new InfiniteQueryObserver(client, transcriptPages(target, selection, receipt)).subscribe(
          () => {}
        )
      );
    // A read that a subscription starts begins at once, so none is in flight here.
    expect(client.isFetching()).toBe(0);
    expect(requests).toHaveLength(1);
  } finally {
    for (const stop of stops) stop();
    client.clear();
    fetch.mockRestore();
  }
});
