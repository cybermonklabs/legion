import { beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { deletePendingEdits, openPendingEdits } from "@legion/proof-editor/transport";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import manifest from "../../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onFakeClock, onRealTurns, realClock, settle, tick } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  flushLoadFailure,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { api } from "../../__tests__/shared-api";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, createApiClient, NetworkError, type ReadAdmission } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { ArtifactText } from "../../api/types";
import { DeletedDocument } from "../artifacts/DeletedDocument";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { compiledSchemaCreatable } from "./schema";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// Whether the live editor may connect, and what the page shows when it may not or cannot: the
// admission's own `/text` read, a socket the server refuses as outside the Proof schema, the repair
// and rebuild it offers, and a transport or editor that fails to load.

// The messages the server answers `409 DOC_SCHEMA` and `409 DOCUMENT_UNLOADABLE` with
// (`docs.ErrDocOutsideSchema`, `docs.ErrDocumentUnloadable`).
const SCHEMA_REFUSAL =
  "document is outside the Proof schema. A replacement from markdown discards every part of the document's current content that the markdown leaves out. A person decides whether to replace the document";
const UNLOADABLE_REFUSAL =
  "the document's stored history cannot load. A rebuild from the latest saved version discards every edit made after that version. A person decides whether to rebuild the document";

async function pendingEditCount(artifactId: string): Promise<number> {
  const store = await openPendingEdits(artifactId, -1);
  if (store === undefined) {
    throw new Error("fake-indexeddb refused to open");
  }
  try {
    return await store.count();
  } finally {
    store.close();
  }
}

answerTextReadsWithTheSeededText();

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

// The repair replaces this document, so it uploads under the document's own name whatever the
// picked file is called (a second `spec (1).md` would leave `spec.md` unreadable), and the read
// that follows the upload admits the editor again.
test("ProofDocument repairs a document outside the schema by an upload under its own name", async () => {
  const user = userEvent.setup();
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOC_SCHEMA", error: SCHEMA_REFUSAL })
  );
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue({
    artifact,
    version: {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-10-02T00:00:00Z",
      named: true,
      number: 2,
      summary: null,
    },
  });
  try {
    const { connections, view } = renderProofDocument();

    expect(await screen.findByText(SCHEMA_REFUSAL)).not.toBeNull();
    expect(connections).toHaveLength(0);
    const picked = new File(["repaired\n"], "spec (1).md", { type: "text/markdown" });
    await user.upload(screen.getByLabelText("Upload artifact"), picked);
    getArtifactText.mockResolvedValue({
      markdown: "repaired\n",
      token: "sha256:repaired",
      version: 2,
      unsettled: false,
    });
    await user.click(await screen.findByRole("button", { name: "Upload" }));
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(uploadArtifact.mock.calls[0]).toEqual([
      { issue: "CORE-1" },
      { file: picked, name: "spec.md", summary: undefined },
      keyedAttempt,
    ]);
    await waitFor(() => expect(connections).toHaveLength(1));
    expect(
      screen.queryByText("Upload markdown to replace and repair this document.")
    ).not.toBeInTheDocument();
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("ProofDocument removes locally saved edits when its artifact is gone", async () => {
  const stored = await openPendingEdits(artifact.id, 1);
  if (stored === undefined) {
    throw new Error("fake-indexeddb refused to open");
  }
  await stored.record(Uint8Array.of(0)).written;
  stored.close();
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  try {
    const { view } = renderProofDocument();
    await screen.findByText("This document could not load: artifact not found");
    await waitFor(async () => expect(await pendingEditCount(artifact.id)).toBe(0));
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
  }
});

// A read the server answers `410 ARTIFACT_DELETED` is the page learning of a delete too: the
// restore brings the document back as it stood at the delete, and the first editor after it would
// send every saved row to its room. Another document's saved edits stay.
test("ProofDocument removes locally saved edits when its artifact is deleted, and no other document's", async () => {
  const document = { ...artifact, id: "artifact-410-drops-edits" };
  const elsewhere = "artifact-410-keeps-edits";
  for (const id of [document.id, elsewhere]) {
    const stored = await openPendingEdits(id, 1);
    if (stored === undefined) {
      throw new Error("fake-indexeddb refused to open");
    }
    await stored.record(Uint8Array.of(0)).written;
    stored.close();
  }
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(410, {
      code: "ARTIFACT_DELETED",
      error: "artifact spec.md was deleted by user bob",
    })
  );
  try {
    const { view } = renderProofDocument({ document });
    await screen.findByText(
      "This document could not load: artifact spec.md was deleted by user bob"
    );
    await waitFor(async () => expect(await pendingEditCount(document.id)).toBe(0));
    expect(await pendingEditCount(elsewhere)).toBe(1);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    // The process keeps one IndexedDB, where a rerun of this file would count these rows again.
    await deletePendingEdits(document.id);
    await deletePendingEdits(elsewhere);
  }
});

test("ProofDocument keeps locally saved edits when another 404 blocks admission", async () => {
  const document = { ...artifact, id: "artifact-404-keeps-edits" };
  const stored = await openPendingEdits(document.id, 1);
  if (stored === undefined) {
    throw new Error("fake-indexeddb refused to open");
  }
  await stored.record(Uint8Array.of(0)).written;
  stored.close();
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(404, { code: "PROXY_NOT_FOUND", error: "proxy not found" })
  );
  try {
    const { view } = renderProofDocument({ document });
    await screen.findByText("This document could not load: proxy not found");
    expect(await pendingEditCount(document.id)).toBe(1);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    // The edit this row kept stays in the process's one IndexedDB, where a rerun of this file
    // would count it beside its own.
    await deletePendingEdits(document.id);
  }
});

// The page learns that a document was deleted by drawing its deleted page where its editor was,
// as the issue's and the project's document addresses do (`DeletedDocumentRoute`). The editor's
// live document goes with the editor, and the saved edits of the document written at the count of
// its deletes that the editor read, or lower, go too: the restore brings it back as it stood at
// the delete, and the first editor after it would send them to its room. A row written at a higher
// count is a tab's that read the document after a restore this tab has not heard of, and stays
// with that tab. Another document's saved edits stay.
test("a document's deleted page drops its live state and the saved edits of it through the count its editor read, and no other document's", async () => {
  const document = { ...artifact, id: "artifact-deleted-drops-edits" };
  const elsewhere = "artifact-deleted-keeps-edits";
  for (const [id, client, count] of [
    [document.id, 1, 0],
    [document.id, 2, 1],
    [document.id, 3, 2],
    [elsewhere, 1, undefined],
  ] as const) {
    const stored = await openPendingEdits(id, client, count);
    if (stored === undefined) {
      throw new Error("fake-indexeddb refused to open");
    }
    await stored.record(Uint8Array.of(0)).written;
    stored.close();
  }
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(textAnswered(1));
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const queryClient = createQueryClient();
  try {
    const { connections, view } = renderProofDocument({ document, queryClient });
    await waitFor(() => expect(connections).toHaveLength(1));

    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <DeletedDocument
            artifact={{
              ...document,
              deleted_at: "2026-11-30T10:00:00Z",
              deleted_by: { id: "bob", kind: "user" },
            }}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );

    expect(await screen.findByTestId("deleted-document")).not.toBeNull();
    expect(connections[0]?.destroyed).toBe(true);
    await waitFor(async () => expect(await pendingEditCount(document.id)).toBe(1));
    const higher = await openPendingEdits(document.id, 9, 2);
    if (higher === undefined) {
      throw new Error("fake-indexeddb refused to open");
    }
    try {
      expect((await higher.restoreRows()).map((row) => row.key[1])).toEqual([3]);
    } finally {
      higher.close();
    }
    expect(await pendingEditCount(elsewhere)).toBe(1);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    listAgents.mockRestore();
    // The process keeps one IndexedDB, where a rerun of this file would count these rows again.
    await deletePendingEdits(document.id);
    await deletePendingEdits(elsewhere);
  }
});

// A tab that has read no count of the document's deletes, here one whose editor never read the
// document, cannot tell a row written before the delete from one a tab wrote after a restore, and
// its deleted page drops every saved edit of the document.
test("a document's deleted page in a tab that has read no count of its deletes drops every saved edit of it", async () => {
  const document = { ...artifact, id: "artifact-deleted-unread-drops-edits" };
  for (const [client, count] of [
    [1, undefined],
    [2, 1],
    [3, 4],
  ] as const) {
    const stored = await openPendingEdits(document.id, client, count);
    if (stored === undefined) {
      throw new Error("fake-indexeddb refused to open");
    }
    await stored.record(Uint8Array.of(0)).written;
    stored.close();
  }
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const queryClient = createQueryClient();
  try {
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <DeletedDocument
            artifact={{
              ...document,
              deleted_at: "2026-11-30T10:00:00Z",
              deleted_by: { id: "bob", kind: "user" },
            }}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );

    expect(await screen.findByTestId("deleted-document")).not.toBeNull();
    await waitFor(async () => expect(await pendingEditCount(document.id)).toBe(0));
    view.unmount();
  } finally {
    listAgents.mockRestore();
    // The process keeps one IndexedDB, where a rerun of this file would count these rows again.
    await deletePendingEdits(document.id);
  }
});

test("ProofDocument waits for a fresh text read before reconnecting from cached text", async () => {
  const queryClient = createQueryClient();
  queryClient.setQueryData(["artifact", artifact.id, "text"], {
    markdown: "cached document",
    version: null,
    unsettled: true,
  });
  let resolveText: (value: ArtifactText) => void;
  const textRead = new Promise<ArtifactText>((resolve) => {
    resolveText = resolve;
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockImplementation(() => textRead);
  try {
    const { connections, view } = renderProofDocument({ queryClient });

    await waitFor(() => expect(getArtifactText).toHaveBeenCalledTimes(1));
    expect(connections).toHaveLength(0);

    await act(async () => {
      resolveText({
        markdown: "fresh document",
        token: "sha256:fresh-document",
        version: null,
        unsettled: true,
      });
      await textRead;
    });
    await waitFor(() => expect(connections).toHaveLength(1));
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
  }
});

// An artifact event invalidates the document's queries, its text read among them, every few
// seconds while anyone edits. The fresh read gates admission only: a refetch after the editor
// connects leaves that editor and its socket alone.
test("ProofDocument keeps its connected editor through a later text refetch", async () => {
  const queryClient = createQueryClient();
  const { connections, editors, sync, view } = renderProofDocument({ queryClient });
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const getArtifactText = spyOn(api, "getArtifactText");
    const readsBefore = getArtifactText.mock.calls.length;
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id, "text"] });
    });
    expect(getArtifactText.mock.calls.length).toBeGreaterThan(readsBefore);
    expect(connections).toHaveLength(1);
    expect(connections[0]?.destroyed).toBe(false);
    expect(editors[0]?.destroyed).toBe(false);
  } finally {
    view.unmount();
  }
});

// A refetch of the text that fails - a server error, a store outage the server answers 503, or a
// network that drops - says nothing about the connection the editor already holds, which may be
// carrying edits made while its socket was down. The editor and its socket stay; only an
// admission's own read decides whether to connect.
test.each([
  ["a server error", new ApiError(500, { code: "INTERNAL", error: "internal server error" })],
  [
    "a store outage",
    new ApiError(503, {
      code: "DOC_SERVICE_UNAVAILABLE",
      error: "document service is unavailable",
    }),
  ],
  ["a network that drops", new TypeError("Failed to fetch")],
])(
  "ProofDocument keeps its connected editor when a later text refetch meets %s",
  async (_name, failure) => {
    const queryClient = createQueryClient();
    const { connections, editors, sync, toolbar, view } = renderProofDocument({ queryClient });
    try {
      await sync();
      await waitFor(() => expect(editors).toHaveLength(1));
      const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(failure);
      const readsBefore = getArtifactText.mock.calls.length;
      await act(async () => {
        await queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id, "text"] });
      });
      expect(getArtifactText.mock.calls.length).toBeGreaterThan(readsBefore);
      expect(queryClient.getQueryState(["artifact", artifact.id, "text"])?.status).toBe("error");
      expect(connections).toHaveLength(1);
      expect(connections[0]?.destroyed).toBe(false);
      expect(editors[0]?.destroyed).toBe(false);
      expect(within(view.container).queryByRole("alert")).not.toBeInTheDocument();
      expect(within(view.container).getByRole("article").hidden).toBe(false);
      expect(toolbar.current?.connection).not.toBe("failed");
    } finally {
      view.unmount();
    }
  }
);

// The server refuses a socket into a room outside the Proof schema. The mounted editor closes, and
// a fresh read decides what follows: the repair it names, or a new connection once it reads.
test("ProofDocument closes a refused socket and shows the repair a fresh read names", async () => {
  const { connections, editors, refuse, sync, view } = renderProofDocument();
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    spyOn(api, "getArtifactText").mockRejectedValue(
      new ApiError(409, { code: "DOC_SCHEMA", error: SCHEMA_REFUSAL })
    );
    act(() => refuse());

    expect(await screen.findByText(SCHEMA_REFUSAL)).not.toBeNull();
    expect(connections).toHaveLength(1);
    expect(connections[0]?.destroyed).toBe(true);
    expect(editors[0]?.destroyed).toBe(true);
  } finally {
    view.unmount();
  }
});

test("ProofDocument reconnects after a refused socket when the fresh read succeeds", async () => {
  const { connections, editors, refuse, sync, view } = renderProofDocument();
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    act(() => refuse());

    await waitFor(() => expect(connections).toHaveLength(2));
    expect(connections[0]?.destroyed).toBe(true);
    expect(editors[0]?.destroyed).toBe(true);
    expect(connections[1]?.destroyed).toBe(false);
  } finally {
    view.unmount();
  }
});

/** The timers a refused socket schedules, held rather than run: `refuse` closes the socket the
 * server refused, and the page decides then, synchronously, when it reads the text again. */
function refuseHoldingTimers(refuse: () => void): { delays: number[]; release(): void } {
  const held: Array<() => void> = [];
  const delays: number[] = [];
  const setTimeoutSpy = spyOn(window, "setTimeout").mockImplementation(((
    handler: TimerHandler,
    delay?: number
  ) => {
    if (typeof handler === "function") {
      held.push(handler as () => void);
    }
    delays.push(delay ?? 0);
    return 0;
  }) as typeof window.setTimeout);
  try {
    act(() => refuse());
  } finally {
    setTimeoutSpy.mockRestore();
  }
  return {
    delays,
    release() {
      for (const handler of held) {
        handler();
      }
    },
  };
}

// A socket the server keeps refusing while the text reads is retried after 0, 1, 2, 4 and 8
// seconds, and the sixth refusal in a row stops reconnecting and says so.
test("ProofDocument backs off from a socket the server keeps refusing and stops at the sixth", async () => {
  const { connections, refuse, sync, toolbar, view } = renderProofDocument();
  try {
    await sync();
    for (const [index, delay] of [0, 1_000, 2_000, 4_000, 8_000].entries()) {
      const refusal = refuseHoldingTimers(refuse);
      expect(refusal.delays).toEqual([delay]);
      expect(connections).toHaveLength(index + 1);
      act(() => refusal.release());
      await waitFor(() => expect(connections).toHaveLength(index + 2));
    }
    expect(refuseHoldingTimers(refuse).delays).toEqual([]);
    expect(
      await within(view.container).findByText(
        "This document could not load: the server keeps refusing its connection; reload the page to try again"
      )
    ).not.toBeNull();
    expect(connections).toHaveLength(6);
    expect(connections.every((connection) => connection.destroyed)).toBe(true);
    await waitFor(() => expect(toolbar.current?.connection).toBe("failed"));
  } finally {
    view.unmount();
  }
});

// A socket that syncs ends the run of refusals, so a later refusal starts the backoff again rather
// than counting toward the stop.
test("ProofDocument starts the refusal backoff again once a socket syncs", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const { connections, refuse, sync, view } = renderProofDocument({ fake });
  try {
    await sync();
    for (const [index, delay] of [0, 1_000].entries()) {
      const refusal = refuseHoldingTimers(refuse);
      expect(refusal.delays).toEqual([delay]);
      act(() => refusal.release());
      await waitFor(() => expect(connections).toHaveLength(index + 2));
    }
    act(() => fake.sync());
    expect(refuseHoldingTimers(refuse).delays).toEqual([0]);
  } finally {
    view.unmount();
  }
});

/** The answer of the text read, whose `delete_count` the connection it admits sends. */
function textAnswered(deleteCount: number | undefined): ArtifactText {
  return {
    delete_count: deleteCount,
    markdown: "The live document",
    token: "sha256:spec-text",
    unsettled: true,
    version: null,
  };
}

// The text read that admits a document answers the document's count of deletes, and the
// connection it opens sends that count with every socket, so the server closes a socket whose page
// read the document before a delete. A read that answers none, as a server of the build before
// does, leaves the connection sending none.
test.each([
  ["the count the read answered", 3, 3],
  ["a count of 0, which is a count", 0, 0],
  ["no count, as a server of the build before answers", undefined, undefined],
] as const)("ProofDocument connects with %s", async (_name, answered, carried) => {
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(textAnswered(answered));
  try {
    const { callbacks, connections, view } = renderProofDocument();
    await waitFor(() => expect(connections).toHaveLength(1));
    expect(callbacks[0]?.deleteCount).toBe(carried);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
  }
});

// The server closed the socket because the document was deleted after this page read it, or
// because the room it joined did not hold the document that read answered. The editor and its
// connection go, and the admission reads the text again, whose answer carries the count the new
// connection sends. The page drops no saved edit itself, the rows of a tab opened after the
// restore, written at the count the next read answers, among them: the new connection's sweep
// drops the rows written at a lower count than that read answered, and no other
// (`deleteStalePendingEdits`).
test("ProofDocument reads the document again when its socket is closed as opened before a delete, and leaves the saved edits to the next connection's sweep", async () => {
  for (const [client, count] of [
    [1, 0],
    [2, 1],
  ] as const) {
    const stored = await openPendingEdits(artifact.id, client, count);
    if (stored === undefined) {
      throw new Error("fake-indexeddb refused to open");
    }
    await stored.record(Uint8Array.of(0)).written;
    stored.close();
  }
  const getArtifactText = spyOn(api, "getArtifactText")
    .mockResolvedValueOnce(textAnswered(0))
    .mockResolvedValue(textAnswered(1));
  try {
    const { callbacks, connections, editors, sync, view } = renderProofDocument();
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(callbacks[0]?.deleteCount).toBe(0);
    expect(await pendingEditCount(artifact.id)).toBe(2);

    act(() => callbacks[0]?.onDeletedSinceOpened());

    await waitFor(() => expect(connections).toHaveLength(2));
    expect(await pendingEditCount(artifact.id)).toBe(2);
    expect(getArtifactText).toHaveBeenCalledTimes(2);
    expect(connections[0]?.destroyed).toBe(true);
    expect(editors[0]?.destroyed).toBe(true);
    expect(connections[1]?.destroyed).toBe(false);
    expect(callbacks[1]?.deleteCount).toBe(1);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    await deletePendingEdits(artifact.id);
  }
});

// Nothing new is shown to the reader: the page reads again as it does after any other refusal,
// and a read that finds the document still deleted draws what a reload would draw. It drops the
// edits the browser kept at the count this page last read or lower, a row of a tab that read the
// document at a higher count, after a restore this page has not heard of, staying with that tab.
test("ProofDocument shows the deleted document's page and drops the saved edits through the count it last read when the read after a delete close finds it still deleted", async () => {
  for (const [client, count] of [
    [1, 0],
    [2, 1],
  ] as const) {
    const stored = await openPendingEdits(artifact.id, client, count);
    if (stored === undefined) {
      throw new Error("fake-indexeddb refused to open");
    }
    await stored.record(Uint8Array.of(0)).written;
    stored.close();
  }
  const getArtifactText = spyOn(api, "getArtifactText")
    .mockResolvedValueOnce(textAnswered(0))
    .mockRejectedValue(
      new ApiError(410, {
        code: "ARTIFACT_DELETED",
        error: "artifact spec.md was deleted by user bob",
      })
    );
  try {
    const { callbacks, connections, editors, sync, view } = renderProofDocument();
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(await pendingEditCount(artifact.id)).toBe(2);

    act(() => callbacks[0]?.onDeletedSinceOpened());

    await screen.findByText(
      "This document could not load: artifact spec.md was deleted by user bob"
    );
    await waitFor(async () => expect(await pendingEditCount(artifact.id)).toBe(1));
    expect(connections).toHaveLength(1);
    expect(connections[0]?.destroyed).toBe(true);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    await deletePendingEdits(artifact.id);
  }
});

// The count a read that finds the document deleted drops the saved edits through is the one this
// tab last read, not one its editor read in this mount: a page that read the document at a count,
// left the editor and opens it again, its admission read answered `410`, drops the rows written at
// that count or lower. A row at a higher count is a tab's that read the document after a restore
// this tab has not heard of, and stays with that tab, which may not have sent it yet.
test("ProofDocument drops the saved edits through the count this tab read in an earlier mount when its admission read finds the document deleted", async () => {
  // A document of this row alone: the tab's record of the counts it read outlives each row.
  const document = { ...artifact, id: "artifact-410-drops-through-tab-count" };
  for (const [client, count] of [
    [1, 0],
    [2, 1],
    [3, 2],
  ] as const) {
    const stored = await openPendingEdits(document.id, client, count);
    if (stored === undefined) {
      throw new Error("fake-indexeddb refused to open");
    }
    await stored.record(Uint8Array.of(0)).written;
    stored.close();
  }
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(textAnswered(1));
  try {
    const read = renderProofDocument({ document });
    await waitFor(() => expect(read.connections).toHaveLength(1));
    expect(read.callbacks[0]?.deleteCount).toBe(1);
    read.view.unmount();
    expect(await pendingEditCount(document.id)).toBe(3);

    getArtifactText.mockRejectedValue(
      new ApiError(410, {
        code: "ARTIFACT_DELETED",
        error: "artifact spec.md was deleted by user bob",
      })
    );
    const { connections, view } = renderProofDocument({ document });
    await screen.findByText(
      "This document could not load: artifact spec.md was deleted by user bob"
    );
    await waitFor(async () => expect(await pendingEditCount(document.id)).toBe(1));
    const higher = await openPendingEdits(document.id, 9, 2);
    if (higher === undefined) {
      throw new Error("fake-indexeddb refused to open");
    }
    try {
      expect((await higher.restoreRows()).map((row) => row.key[1])).toEqual([3]);
    } finally {
      higher.close();
    }
    expect(connections).toHaveLength(0);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    // The process keeps one IndexedDB, where a rerun of this file would count these rows again.
    await deletePendingEdits(document.id);
  }
});

// A close of this kind and a socket the server refuses as outside the schema end in one read of
// the text, so one run of refusals counts both, and a server that keeps closing the sockets is
// given up on after the same five tries.
test("ProofDocument counts a delete close in the run of refusals it backs off by", async () => {
  const { callbacks, connections, refuse, sync, view } = renderProofDocument();
  try {
    await sync();
    const deleted = refuseHoldingTimers(() => callbacks.at(-1)?.onDeletedSinceOpened());
    expect(deleted.delays).toEqual([0]);
    act(() => deleted.release());
    await waitFor(() => expect(connections).toHaveLength(2));
    expect(refuseHoldingTimers(refuse).delays).toEqual([1_000]);
  } finally {
    view.unmount();
  }
});

// Only a stored history that cannot load is rebuilt: the page offers the rebuild for the code the
// server answers that state with, and the read after the rebuild admits the editor again.
test("ProofDocument offers a rebuild for a history that cannot load and reconnects after it", async () => {
  const user = userEvent.setup();
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
  );
  const rebuildArtifact = spyOn(api, "rebuildArtifact").mockResolvedValue({
    head: 1,
    removed_checkpoints: 0,
    removed_snapshots: 0,
    removed_updates: 3,
    source_version: 1,
    validation_error: "decode live document: unexpected end of input",
  });
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const { connections, view } = renderProofDocument();
  try {
    expect(await screen.findByText(UNLOADABLE_REFUSAL)).not.toBeNull();
    expect(connections).toHaveLength(0);
    getArtifactText.mockResolvedValue({
      markdown: "The live document",
      token: "sha256:live-document",
      version: 1,
      unsettled: false,
    });
    await user.click(screen.getByRole("button", { name: "Rebuild from the latest version" }));
    await waitFor(() => expect(rebuildArtifact).toHaveBeenCalledTimes(1));
    expect(rebuildArtifact.mock.calls[0]).toEqual([artifact.id, undefined, keyedAttempt]);
    await waitFor(() => expect(connections).toHaveLength(1));
    expect(
      screen.queryByRole("button", { name: "Rebuild from the latest version" })
    ).not.toBeInTheDocument();
  } finally {
    view.unmount();
    confirm.mockRestore();
    rebuildArtifact.mockRestore();
    getArtifactText.mockRestore();
  }
});

// A rebuild the reader stopped may have been made: the page says so, and that its button is a
// press of its own, rather than the stopped write's own words, which are a composer's.
test("a rebuild the reader stopped says it may have been made, not a message's words", async () => {
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, {
      code: "DOCUMENT_UNLOADABLE",
      error: "the document's stored history cannot load; rebuild it from its latest saved version",
    })
  );
  const rebuildArtifact = spyOn(api, "rebuildArtifact").mockRejectedValue(
    new NetworkError("/api/v1/artifacts/rebuild", new TypeError("Failed to fetch"))
  );
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const queryClient = createQueryClient();
  const { view } = renderProofDocument({ queryClient });
  try {
    await screen.findByRole("button", { name: "Rebuild from the latest version" });
    jest.useFakeTimers();
    await userOnFakeClock().click(
      screen.getByRole("button", { name: "Rebuild from the latest version" })
    );
    await stopTheLateWrite(queryClient);
    expect(
      screen.getByText(
        stoppedWriteNote(`the rebuild of ${artifact.name}`, "made", {
          anew: "Rebuilding again sends a new rebuild.",
        })
      )
    ).not.toBeNull();
  } finally {
    realClock();
    view.unmount();
    queryClient.clear();
    confirm.mockRestore();
    rebuildArtifact.mockRestore();
    getArtifactText.mockRestore();
  }
});

// A room or store that could not serve the document is not a history to discard: the page says
// the document could not load, and offers no rebuild.
test("ProofDocument offers no rebuild for a document service that is unavailable", async () => {
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(503, {
      code: "DOC_SERVICE_UNAVAILABLE",
      error: "document service is unavailable",
    })
  );
  const { connections, view } = renderProofDocument();
  try {
    expect(
      await within(view.container).findByText(
        "This document could not load: document service is unavailable"
      )
    ).not.toBeNull();
    expect(connections).toHaveLength(0);
    expect(
      screen.queryByRole("button", { name: "Rebuild from the latest version" })
    ).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getArtifactText.mockRestore();
  }
});

// A document holding content this build of Dispatch cannot read was written by a newer build
// during a release. Nothing on this page repairs it, and a replacement would delete that content,
// so the page offers no upload or rebuild: it says the document reloads, reads the text again on
// the refusal schedule, and connects once a read succeeds.
test("ProofDocument shows content this build cannot show yet without a replace drop zone, and reloads", async () => {
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, {
      code: "DOC_NEWER_CONTENT",
      error:
        "this Dispatch process's build cannot read an element of this document. Try again in one minute.",
    })
  );
  const { connections, view } = renderProofDocument();
  try {
    expect(
      await within(view.container).findByText(
        "This document holds content this version of Dispatch cannot show yet. It reloads in a minute."
      )
    ).not.toBeNull();
    expect(connections).toHaveLength(0);
    expect(screen.queryByLabelText("Upload artifact")).toBeNull();
    expect(screen.queryByText("Upload markdown to replace and repair this document.")).toBeNull();
    expect(screen.queryByRole("button", { name: "Rebuild from the latest version" })).toBeNull();
    expect(within(view.container).queryByText(/This document could not load/)).toBeNull();
    await waitFor(() => expect(getArtifactText.mock.calls.length).toBeGreaterThan(1));

    getArtifactText.mockResolvedValue({
      markdown: "The live document",
      token: "sha256:live-document",
      version: 1,
      unsettled: false,
    });
    await waitFor(() => expect(connections).toHaveLength(1));
    expect(
      within(view.container).queryByText(
        "This document holds content this version of Dispatch cannot show yet. It reloads in a minute."
      )
    ).toBeNull();
  } finally {
    view.unmount();
    getArtifactText.mockRestore();
  }
});

/** A page whose budget of background starts hands out none, as where the browser's storage
 *  refused it: each background attempt waits until its read lets it go. Its query client answers
 *  each read of the document's text with `text`, and keeps what each named itself for
 *  (`Dispatch-Web-Read`) in `named`. Every other read goes to the network this file answers. */
function budgetlessTextReads(text: () => Response) {
  const named: (string | null)[] = [];
  const admitsNothing: ReadAdmission = {
    admit: ({ signal }) => {
      const { promise, reject } = Promise.withResolvers<never>();
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
  };
  const queryClient = new DispatchQueryClient({
    api: createApiClient(
      (input, init) => {
        const path = new URL(String(input), location.href).pathname;
        if (path !== `/api/v1/artifacts/${artifact.id}/text`) return fetch(input, init);
        named.push(new Headers(init?.headers).get("Dispatch-Web-Read"));
        return Promise.resolve(text());
      },
      undefined,
      undefined,
      "initial",
      admitsNothing
    ),
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  return { named, queryClient };
}

// A re-admission the page's own timer starts - after a socket the server refused as outside the
// Proof schema, or after a read that found content this build cannot read yet - reads the text
// again, and the editor opens only once that read succeeds. The person who has the document open
// waits on it, so it is their read, which waits for no budget of background starts. Here that
// budget hands out none, as where the browser's storage refused it: the read goes at once as the
// person's, and the editor opens.
test.each([
  "a socket the server refused",
  "a read that found content this build cannot read yet",
] as const)(
  "a re-admission after %s reads the text as the person's past a budget that hands out none, and the editor opens",
  async (cause) => {
    let newer = cause === "a read that found content this build cannot read yet";
    const reads = budgetlessTextReads(() => {
      if (newer) {
        newer = false;
        return Response.json(
          {
            code: "DOC_NEWER_CONTENT",
            error:
              "this Dispatch process's build cannot read an element of this document. Try again in one minute.",
          },
          { status: 409 }
        );
      }
      return Response.json({
        markdown: "The live document",
        token: "sha256:live-document",
        unsettled: false,
        version: 1,
      } satisfies ArtifactText);
    });
    const { callbacks, connections, editors, refuse, sync, view } = renderProofDocument({
      queryClient: reads.queryClient,
    });
    const admissions = cause === "a socket the server refused" ? 2 : 1;
    try {
      if (cause === "a socket the server refused") {
        await sync();
        await waitFor(() => expect(editors).toHaveLength(1));
        act(() => refuse());
      }
      await waitFor(() => expect(connections).toHaveLength(admissions));
      act(() => callbacks.at(-1)?.onSynced());
      await waitFor(() => expect(editors).toHaveLength(admissions));
      expect(editors.at(-1)?.destroyed).toBe(false);
      expect(reads.named).toEqual(["interactive", "interactive"]);
    } finally {
      view.unmount();
      reads.queryClient.clear();
    }
  }
);

// A reading column (the Inbox's) is not the document's page: it offers no repair and no rebuild,
// because a reader beside a list of questions has not come to mend a document. Each blocked
// admission is reported to the host instead, which shows the question's own card in its place.
test("a pane draws neither prompt for a blocked admission and reports it to its host", async () => {
  const repair = new ApiError(409, { code: "DOC_SCHEMA", error: SCHEMA_REFUSAL });
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(repair);
  const reported: string[] = [];
  const schema = renderProofDocument({
    onUnavailable: (reason) => reported.push(reason),
    surface: "pane",
  });
  try {
    await waitFor(() => expect(reported).toEqual([SCHEMA_REFUSAL]));
    expect(
      screen.queryByText("Upload markdown to replace and repair this document.")
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Upload artifact")).not.toBeInTheDocument();
    expect(schema.connections).toHaveLength(0);
  } finally {
    schema.view.unmount();
  }

  getArtifactText.mockRejectedValue(
    new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
  );
  const history = renderProofDocument({
    onUnavailable: (reason) => reported.push(reason),
    surface: "pane",
  });
  try {
    await waitFor(() => expect(reported).toHaveLength(2));
    expect(reported[1]).toBe(UNLOADABLE_REFUSAL);
    expect(
      screen.queryByRole("button", { name: "Rebuild from the latest version" })
    ).not.toBeInTheDocument();
    expect(history.connections).toHaveLength(0);
  } finally {
    history.view.unmount();
    getArtifactText.mockRestore();
  }
});

test("a transport that fails to load is reported instead of connecting forever", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const rejection = Promise.reject(new TypeError("Failed to fetch"));
  rejection.catch(() => undefined); // avoid an unhandled-rejection warning before the fake below is read
  fake.runtime.loadTransport = () => rejection;
  const { toolbar, view } = renderProofDocument({ fake });

  try {
    await flushLoadFailure(rejection);
    const alert = within(view.container).getByRole("alert");
    expect(alert.textContent).toBe("This document could not load: Failed to fetch");
    expect(toolbar.current?.connection).toBe("failed");
  } finally {
    view.unmount();
  }
});

test("an editor that fails to load after sync is reported the same way, and later provider status stays out of the way", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const rejection = Promise.reject(new Error("editor chunk missing"));
  rejection.catch(() => undefined); // avoid an unhandled-rejection warning before the fake below is read
  fake.runtime.createEditor = () => rejection;
  const { status, sync, toolbar, view } = renderProofDocument({ fake });

  try {
    await sync();
    await flushLoadFailure(rejection);
    const alert = within(view.container).getByRole("alert");
    expect(alert.textContent).toBe("This document could not load: editor chunk missing");
    expect(toolbar.current?.connection).toBe("failed");
    // The live connection is still up and may reconnect; its dot must not contradict the alert.
    act(() => status("connected"));
    expect(toolbar.current?.connection).toBe("failed");
    expect(within(view.container).getByRole("alert")).toHaveTextContent("editor chunk missing");
  } finally {
    view.unmount();
  }
});

test("ProofDocument makes a schema-read-only admission non-editable and reloadable", async () => {
  const { admit, connections, editors, status, sync, view } = renderProofDocument();

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    act(() => status("connected"));
    act(() => admit(true));
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.access).toBe("read");
    expect(within(view.container).getByRole("article")).toHaveAttribute("data-read-only", "true");
    expect(within(view.container).getByText("Reload to edit.")).toBeDefined();
    // A socket that is not connected names no reload: its reconnect's admission decides.
    act(() => status("offline"));
    expect(within(view.container).queryByText("Reload to edit.")).not.toBeInTheDocument();
    act(() => status("connected"));
    expect(within(view.container).getByText("Reload to edit.")).toBeDefined();
  } finally {
    view.unmount();
  }
});

// The server admits a closed issue's socket read-only as it admits a schema version it does not
// serve, and the page cannot tell those apart. While the issue is closed the page shows the
// closed line and no reload, which could not make that document editable. Once the issue is open
// again, a reload does make it editable, because the reload's new socket is admitted on the issue
// as it stands. The older rule - that a socket admitted while the issue was closed names no
// reload, not even after the reopen - was wrong for exactly that case: it left a reader of a
// reopened issue in front of a read-only editor with no line telling them what to do.
test("ProofDocument names a reload once a read-only admission's issue is open again", async () => {
  const { admit, connections, editors, rerender, status, sync, view } = renderProofDocument({
    isClosed: true,
  });
  const reloadLine = () => within(view.container).queryByText("Reload to edit.");
  const closedLine = () =>
    within(view.container).queryByText("This issue is closed. Its document is read-only.");

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    act(() => status("connected"));
    act(() => admit(true));
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.access).toBe("comment");
    expect(within(view.container).getByRole("article")).toHaveAttribute("data-read-only", "true");
    expect(closedLine()).toBeInTheDocument();
    expect(reloadLine()).not.toBeInTheDocument();

    // Reopened while that socket still holds the document: the editor stays read-only, and the
    // page shows the reload that makes it editable again.
    act(() => rerender({ isClosed: false }));
    expect(editors[0]?.access).toBe("read");
    expect(within(view.container).getByRole("article")).toHaveAttribute("data-read-only", "true");
    expect(closedLine()).not.toBeInTheDocument();
    expect(reloadLine()).toBeInTheDocument();

    // The drop the reopen may make, and the reconnect's draw: a socket that is not connected names
    // no reload, and the reconnect names it again until its own admission says otherwise.
    for (const step of ["offline", "connecting"] as const) {
      act(() => status(step));
      expect(reloadLine()).not.toBeInTheDocument();
    }
    act(() => status("connected"));
    expect(reloadLine()).not.toBeNull();

    // A writable admission names neither line.
    act(() => admit(false));
    expect(editors[0]?.access).toBe("edit");
    expect(within(view.container).getByRole("article")).toHaveAttribute("data-read-only", "false");
    expect(closedLine()).not.toBeInTheDocument();
    expect(reloadLine()).not.toBeInTheDocument();

    act(() => rerender({ isClosed: true }));
    expect(closedLine()).toBeInTheDocument();
    expect(reloadLine()).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

// The page cannot tell a close that dropped its socket from one that did not - a close served by
// another server process, or a room read that failed - so a close and a reopen on one socket leave
// its admission as it was: a schema's read-only admission still names the reload that fixes it.
test("ProofDocument names a reload again for a schema's admission when a close and a reopen leave its socket", async () => {
  const { admit, connections, editors, rerender, status, sync, view } = renderProofDocument();
  const reloadLine = () => within(view.container).queryByText("Reload to edit.");

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    act(() => status("connected"));
    act(() => admit(true));
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(reloadLine()).not.toBeNull();

    act(() => rerender({ isClosed: true }));
    expect(reloadLine()).not.toBeInTheDocument();
    act(() => rerender({ isClosed: false }));
    expect(editors[0]?.access).toBe("read");
    expect(reloadLine()).not.toBeNull();
  } finally {
    view.unmount();
  }
});

// During a release the process that answers the page can be of the other build, and its schema
// route names that build's manifest, not the one this page's editor builds. So the page presents
// the manifest it was built with: its version, and the highest version that reads every element
// it creates (`compiledSchemaCreatable`), and it asks no server for a schema.
test("ProofDocument connects with the schema it was built with and reads none from the server", async () => {
  const realFetch = globalThis.fetch;
  const schemaReads: string[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = input.toString();
    if (path.startsWith("/api/v1/schema/blocks")) {
      schemaReads.push(path);
      return Response.json({ ...manifest, version: manifest.version + 1 });
    }
    return realFetch(input, init);
  }) as unknown as typeof fetch;
  const { callbacks, connections, view } = renderProofDocument();

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    expect(callbacks[0]?.schemaVersion).toBe(manifest.version);
    expect(callbacks[0]?.schemaCreatable).toBe(compiledSchemaCreatable);
    expect(schemaReads).toEqual([]);
  } finally {
    view.unmount();
    globalThis.fetch = realFetch;
  }
});

// The server admits every socket on a closed issue's document read-only, so that admission says
// nothing about this editor's schema, and the document takes comments by quote through it. On an
// open issue a read-only admission means an outdated schema, and the document takes nothing.
test("a closed issue's document takes comments by quote through its read-only admission; an open one's does not", async () => {
  const { admit, connections, editors, rerender, sync, view } = renderProofDocument({
    isClosed: true,
  });

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    act(() => admit(true));
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.options).toMatchObject({ access: "comment" });
    act(() => admit(true));
    expect(editors[0]?.access).toBe("comment");

    rerender({ isClosed: false });
    expect(editors[0]?.access).toBe("read");
  } finally {
    view.unmount();
  }
});

// The server decides a socket's admission once, as it connects, and admits every socket on a
// closed issue read-only. Reopened from the page, the issue's document is admitted again: it stays
// read-only until that admission arrives, and takes edits once it is read-write. A close asks
// nothing of the page, since the server closes the issue's rooms itself.
test("a reopened issue's document is admitted again and takes edits once that admission is read-write", async () => {
  const { admit, connections, editors, rerender, sync, view } = renderProofDocument({
    isClosed: true,
  });

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    act(() => admit(true));
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(connections[0]?.readmitted).toBe(0);

    rerender({ isClosed: false });
    expect(connections[0]?.readmitted).toBe(1);
    expect(editors[0]?.access).toBe("read");

    act(() => admit(false));
    expect(editors[0]?.access).toBe("edit");
    expect(within(view.container).getByRole("article").getAttribute("data-read-only")).toBe(
      "false"
    );
    expect(within(view.container).queryByText("Reload to edit.")).toBeNull();

    rerender({ isClosed: false });
    rerender({ isClosed: true });
    expect(connections[0]?.readmitted).toBe(1);
    expect(connections).toHaveLength(1);
    expect(editors[0]?.destroyed).toBe(false);
  } finally {
    view.unmount();
  }
});

// An admission that arrives while `createEditor` is still building has no handle yet; once the
// build resolves, the handle takes the access that admission decided.
test("ProofDocument applies a read-only admission that arrives while the editor is building", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const buildStarted = Promise.withResolvers<void>();
  const buildDone = Promise.withResolvers<void>();
  let editorCreated: Promise<unknown> | undefined;
  const innerCreateEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = (root, options) => {
    const created = (async () => {
      buildStarted.resolve();
      await buildDone.promise;
      return innerCreateEditor(root, options);
    })();
    editorCreated = created;
    return created;
  };
  const { admit, connections, editors, status, sync, view } = renderProofDocument({ fake });

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    act(() => status("connected"));
    act(() => admit(false));
    await sync();
    await buildStarted.promise;
    act(() => admit(true));

    await act(async () => {
      buildDone.resolve();
      await editorCreated;
    });
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.access).toBe("read");
  } finally {
    buildDone.resolve();
    view.unmount();
  }
});

/** What the page says while a read found content this build cannot read yet. */
const NEWER_CONTENT_LINE =
  "This document holds content this version of Dispatch cannot show yet. It reloads in a minute.";

// The page's own timer reads the text again after content this build cannot read yet, on the
// refusal schedule and then once a minute, and after a socket the server refused as outside the
// Proof schema. A browser document that is hidden starts no automatic read: that read waits for
// the document to be shown, is then one pending read, and goes with the document if it is
// disposed first. The effect's own `document` is the connection, so the browser's is read as the
// global one.
for (const cause of [
  "newer-content retry on the short schedule",
  "newer-content retry after a minute",
  "retry after a socket refused as outside the schema",
] as const) {
  for (const ending of [
    "resumes once when the document is shown",
    "ends with the document disposed",
  ] as const) {
    test(`read ownership: a ${cause} sends no text request while the browser document is hidden and ${ending}`, async () => {
      await onFakeClock(async () => {
        const refusedSocket = cause.startsWith("retry after a socket");
        const browser = globalThis.document;
        const visibilityState = Object.getOwnPropertyDescriptor(browser, "visibilityState");
        const hiddenFlag = Object.getOwnPropertyDescriptor(browser, "hidden");
        let shown = true;
        Object.defineProperty(browser, "visibilityState", {
          configurable: true,
          get: () => (shown ? "visible" : "hidden"),
        });
        Object.defineProperty(browser, "hidden", { configurable: true, get: () => !shown });
        const show = (next: boolean) => {
          shown = next;
          act(() => {
            browser.dispatchEvent(new Event("visibilitychange"));
            window.dispatchEvent(new Event("visibilitychange"));
          });
        };
        const held = Promise.withResolvers<Response>();
        const named: (string | null)[] = [];
        let newer = !refusedSocket;
        let holding = false;
        let inFlight = 0;
        let mostInFlight = 0;
        const text = {
          markdown: "The live document",
          token: "sha256:live-document",
          unsettled: false,
          version: 1,
        } satisfies ArtifactText;
        const admitsNothing: ReadAdmission = {
          admit: ({ signal }) => {
            const { promise, reject } = Promise.withResolvers<never>();
            signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
            return promise;
          },
        };
        const client = new DispatchQueryClient({
          api: createApiClient(
            async (input, init) => {
              const path = new URL(String(input), location.href).pathname;
              if (path !== `/api/v1/artifacts/${artifact.id}/text`) return fetch(input, init);
              named.push(new Headers(init?.headers).get("Dispatch-Web-Read"));
              inFlight += 1;
              mostInFlight = Math.max(mostInFlight, inFlight);
              try {
                if (holding) return await held.promise;
                if (newer) {
                  return Response.json(
                    { code: "DOC_NEWER_CONTENT", error: "this build cannot read this document" },
                    { status: 409 }
                  );
                }
                return Response.json(text);
              } finally {
                inFlight -= 1;
              }
            },
            undefined,
            undefined,
            "initial",
            admitsNothing
          ),
          defaultOptions: {
            queries: {
              refetchOnWindowFocus: false,
              retry: false,
              staleTime: Number.POSITIVE_INFINITY,
            },
          },
        });
        const fake = fakeDocumentRuntime({ text: "The live document" });
        let view: RenderResult | undefined;
        try {
          view = renderProofDocument({ fake, queryClient: client }).view;
          if (refusedSocket) {
            await onRealTurns(() => fake.connections.length === 1, "the first socket opened");
            // The fake records construction before its promise hands over the handle.
            await act(async () => {
              fake.callbacks.at(-1)?.onSynced();
              await settle();
            });
            await onRealTurns(() => fake.editors.length === 1, "the first editor opened");
            act(() => fake.refuse());
          } else {
            await onRealTurns(
              () => screen.queryAllByText(NEWER_CONTENT_LINE).length > 0,
              "the refusal of content this build cannot read drawn"
            );
            if (cause === "newer-content retry after a minute") {
              for (const delay of [0, 1_000, 2_000, 4_000, 8_000]) {
                const asked = named.length;
                await tick(delay);
                await onRealTurns(
                  () => named.length === asked + 1 && inFlight === 0,
                  "the short retry answered"
                );
                await tick(0);
              }
            }
          }

          const reads = named.length;
          show(false);
          await tick(61_000, 1_000);
          expect(
            named,
            "an automatic re-admission sent a text read while the browser document was hidden"
          ).toHaveLength(reads);
          expect(fake.connections).toHaveLength(refusedSocket ? 1 : 0);

          if (ending === "ends with the document disposed") {
            view.unmount();
            show(true);
            show(false);
            show(true);
            await tick(61_000, 1_000);
            expect(
              named,
              "a disposed document left a retry or a visibility listener that read"
            ).toHaveLength(reads);
            expect(fake.connections.every((connection) => connection.destroyed)).toBe(true);
            return;
          }

          newer = false;
          holding = true;
          mostInFlight = 0;
          await act(async () => {
            show(true);
            await settle();
          });
          // Run queued zero-delay work, not another retry interval.
          await tick(0);
          await onRealTurns(
            () => named.length > reads,
            "the pending read started when the document was shown"
          );
          expect(
            named,
            "showing the document did not resume exactly one pending read"
          ).toHaveLength(reads + 1);
          expect(named.at(-1), "the resumed read is the person's, as a visible one is").toBe(
            "interactive"
          );
          expect(inFlight).toBe(1);

          // Hiding and showing again while that read is out starts no second admission.
          show(false);
          show(true);
          await tick(61_000, 1_000);
          expect(named).toHaveLength(reads + 1);
          expect(mostInFlight).toBe(1);

          await act(async () => {
            held.resolve(Response.json(text));
          });
          const sockets = refusedSocket ? 2 : 1;
          await onRealTurns(
            () => fake.connections.length === sockets,
            "the resumed admission opened its socket"
          );
          // A destroyed provider cannot sync again; only the current socket reports its sync.
          await act(async () => {
            fake.callbacks.at(-1)?.onSynced();
            await settle();
          });
          await onRealTurns(() => fake.editors.length === sockets, "the resumed editor opened");
          await tick(61_000, 1_000);
          expect(named).toHaveLength(reads + 1);
          expect(fake.connections.filter((connection) => !connection.destroyed)).toHaveLength(1);
        } finally {
          try {
            await act(async () => {
              view?.unmount();
              held.resolve(Response.json(text));
              client.clear();
              await settle();
            });
          } finally {
            if (visibilityState === undefined) Reflect.deleteProperty(browser, "visibilityState");
            else Object.defineProperty(browser, "visibilityState", visibilityState);
            if (hiddenFlag === undefined) Reflect.deleteProperty(browser, "hidden");
            else Object.defineProperty(browser, "hidden", hiddenFlag);
          }
        }
      });
    });
  }
}
