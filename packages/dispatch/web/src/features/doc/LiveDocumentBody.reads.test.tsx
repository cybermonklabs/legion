import { beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { Y } from "@legion/proof-editor/testing";
import { QueryClientProvider, QueryObserver, useQuery } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { documentVersion, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { answerRoute } from "../../__tests__/send-answers";
import { api, type WriteBounds } from "../../api/client";
import { BATCH_WINDOW_MS, LIVE_ROOM_VERSION_QUIET_MS, useEventFeed } from "../../api/event-feed";
import { eventRefreshTargets } from "../../api/event-refresh";
import { liveSocketFor } from "../../api/live-socket";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, DocumentRead, Version } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

// The live body's text and version reads (`LiveDocumentBody`, `holdVersionReadsWhileLive`): while
// the room draws the current text, no read of the text or of a version goes out at each edit.

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

answerTextReadsWithTheSeededText();

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

test("a settled character in 10,000 live blocks does not fetch text until a reader needs it", async () => {
  const markdown = Array.from({ length: 10_000 }, (_, i) => `Paragraph ${i}`).join("\n\n");
  const queryClient = createQueryClient();
  const text = { markdown, token: "sha256:initial", unsettled: false, version: 1 };
  const read = spyOn(api, "getArtifactText").mockResolvedValue(text);
  const fake = fakeDocumentRuntime({ text: markdown });
  const { editors, sync, toolbar, view } = renderProofDocument({ fake, queryClient });
  try {
    await sync();
    act(() => fake.status("connected"));
    await waitFor(() => expect(toolbar.current?.connection).toBe("connected"));
    expect(editors).toHaveLength(1);
    const firstReads = read.mock.calls.length;
    expect(firstReads).toBeGreaterThan(0);
    const edited = { ...text, markdown: `${markdown}x`, token: "sha256:edited", version: 2 };
    read.mockResolvedValue(edited);
    const event = {
      actor: { id: "alice", kind: "user" },
      artifact_id: null,
      created_at: "2026-11-16T00:00:00Z",
      id: 1,
      issue_key: "CORE-1",
      notify: false,
      payload: { artifact_id: artifact.id, name: "Spec", version: { number: 2 } },
      project: "CORE",
      seq: 1,
      type: "artifact.version",
    } as DispatchEvent;
    jest.useFakeTimers();
    try {
      act(() => refreshQueries(queryClient, eventRefreshTargets(event, "alice")));
      await jump(MIN_REFETCH_INTERVAL_MS);
      expect(read.mock.calls).toHaveLength(firstReads);
    } finally {
      realClock();
    }

    const preview = new QueryObserver(queryClient, {
      queryKey: ["artifact", artifact.id, "text"],
      queryFn: () => api.getArtifactText(artifact.id),
    });
    const unsubscribe = preview.subscribe(() => {});
    try {
      await waitFor(() =>
        expect(preview.getCurrentResult().data?.markdown.endsWith("x")).toBe(true)
      );
      expect(read.mock.calls).toHaveLength(firstReads + 1);
    } finally {
      unsubscribe();
    }
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// While a live room draws the document, a burst of its versions - a
// reader typing with pauses, a peer's edits - starts no read while it lasts, and each read once, when
// the document has had neither a version nor an edit in its room for `LIVE_ROOM_VERSION_QUIET_MS`,
// answered with the last version: the document and its version list, whose newest the read mark
// records, its blocks, the text an ask card reads, and the issue's detail, comments, coverage and
// decisions.
test("a burst of versions of a live document reads each of its reads once, a quiet time after the room's last change", async () => {
  const burst = 20;
  const sockets = installFakeLiveSockets();
  const queryClient = createQueryClient();
  let latest = 1;
  const versions = (count: number): Version[] =>
    Array.from({ length: count }, (_, index) => ({
      authors: [],
      created_at: "2026-11-16T00:00:00Z",
      named: false,
      number: index + 1,
      summary: null,
    }));
  const getArtifact = spyOn(api, "getArtifact").mockImplementation(async () => ({
    ...artifact,
    versions: versions(latest),
  }));
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const getIssueDecisions = spyOn(api, "getIssueDecisions").mockResolvedValue({
    decisions: [],
    document: null,
    entries: [],
    open_questions: [],
  });
  // The text read the file answers (`answerTextReadsWithTheSeededText`), counted.
  const getArtifactText = spyOn(api, "getArtifactText");
  const putRead = answerRoute<
    (id: string, body: { version: number }, bounds: WriteBounds) => Promise<DocumentRead>
  >("PUT", "/api/v1/me/documents/*/read");
  putRead.mockImplementation(async (id, { version }) => ({
    artifact_id: id,
    read_at: "2026-11-16T00:00:00Z",
    version,
  }));
  const issueReads = { comments: 0, coverage: 0, detail: 0 };
  // The issue page's reads beside the document, and an ask card's read of the served text, which
  // the room does not draw.
  function IssueReads(): null {
    useEventFeed();
    useQuery({ queryFn: async () => ++issueReads.detail, queryKey: ["issue", "CORE-1"] });
    useQuery({ queryFn: async () => ++issueReads.comments, queryKey: ["comments", "CORE-1"] });
    useQuery({
      queryFn: async () => ++issueReads.coverage,
      queryKey: ["issue", "CORE-1", "coverage"],
    });
    useQuery({
      queryFn: () => api.getArtifactText(artifact.id),
      queryKey: ["artifact", artifact.id, "text"],
    });
    return null;
  }
  const reads = (): Record<string, number> => ({
    artifact: getArtifact.mock.calls.length,
    blocks: getArtifactBlocks.mock.calls.length,
    decisions: getIssueDecisions.mock.calls.length,
    readMark: putRead.mock.calls.length,
    text: getArtifactText.mock.calls.length,
    ...issueReads,
  });
  const page = renderProofDocument({
    document: { ...artifact, versions: versions(1) },
    queryClient,
  });
  const issue = render(
    <QueryClientProvider client={queryClient}>
      <IssueReads />
    </QueryClientProvider>
  );
  try {
    await page.sync();
    act(() => page.status("connected"));
    await waitFor(() => expect(page.toolbar.current?.connection).toBe("connected"));
    const socket = sockets.latest();
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    act(() => socket.receive({ type: "events_start", sub, since: "0", replay_complete: true }));
    await waitFor(() => {
      expect(putRead.mock.calls.map(([, body]) => body.version)).toEqual([1]);
      expect(Object.values(reads()).every((count) => count > 0)).toBe(true);
    });
    const before = reads();
    jest.useFakeTimers();
    try {
      // A version a second, each under the quiet time after the one before.
      for (let number = 2; number <= burst + 1; number += 1) {
        latest = number;
        act(() =>
          socket.receive({
            event: documentVersion(number, artifact.id),
            id: String(number),
            sub,
            type: "event",
          })
        );
        await tick(1_000);
        expect(reads()).toEqual(before);
      }
      // An edit in the room 3 s after the last version: the reads wait for the quiet time after it.
      await tick(2_000);
      act(() => {
        const fragment = page.connections[0]?.doc.getXmlFragment("prosemirror");
        fragment?.insert(fragment.length, [new Y.XmlElement("paragraph")]);
      });
      await tick(LIVE_ROOM_VERSION_QUIET_MS - BATCH_WINDOW_MS);
      expect(reads()).toEqual(before);
      await tick(2 * BATCH_WINDOW_MS);
    } finally {
      realClock();
    }
    const once = Object.fromEntries(
      Object.entries(before).map(([read, count]) => [read, count + 1])
    );
    await waitFor(() => expect(reads()).toEqual(once));
    // The last version is the one read, and the one the read mark records.
    expect(putRead.mock.calls.at(-1)?.[1]).toEqual({ version: burst + 1 });
    expect(
      queryClient.getQueryData<{ versions: Version[] }>(["artifact", artifact.id])?.versions
    ).toHaveLength(burst + 1);
    // Nothing more is asked for once the burst's reads have landed.
    jest.useFakeTimers();
    try {
      await tick(2 * LIVE_ROOM_VERSION_QUIET_MS);
    } finally {
      realClock();
    }
    expect(reads()).toEqual(once);
  } finally {
    issue.unmount();
    page.view.unmount();
    liveSocketFor(queryClient).close();
    sockets.restore();
    getArtifact.mockRestore();
    getArtifactBlocks.mockRestore();
    getIssueDecisions.mockRestore();
  }
});
