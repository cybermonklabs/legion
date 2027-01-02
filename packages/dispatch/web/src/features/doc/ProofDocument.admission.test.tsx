import { beforeAll, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import type {
  ArtifactRebuildReport,
  ArtifactText,
  ArtifactUploadResponse,
  Ask,
  AskRead,
} from "@legion/contracts";
import type { RowWriter } from "@legion/proof-editor/pending-rows";
import {
  discardPendingEdits,
  openPendingEdits,
  readKeptRows,
} from "@legion/proof-editor/pending-store";
import { type EditorView, serverWith, typeInto, Y } from "@legion/proof-editor/testing";
import type { RefusalOutcome } from "@legion/proof-editor/transport";
import {
  forgetKeptInputMove,
  UNLOAD_FALLBACK_PREFIX,
  type UnloadRow,
  writeUnloadFallback,
} from "@legion/proof-editor/unload-fallback";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import manifest from "../../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import { quietConsoleError } from "../../__tests__/act-warnings";
import { stubFailedCopy } from "../../__tests__/clipboard";
import { holdNotifications } from "../../__tests__/commits";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { answerRequests } from "../../__tests__/network";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  flushLoadFailure,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { DeletedDocument } from "../artifacts/DeletedDocument";
import { AskCard } from "../inbox/AskCard";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NoTooltips } from "../issue-page/NoTooltips";
import { MarginProvider } from "../margin/margin-context";
import { anchoredAsk, comment } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { MarginReadTogether, PageReadTogether } from "../refs/reference-reads-together";
import { SEND_DEADLINE_MS, stoppedWriteNote } from "../writes/keyed-write";
import { pendingNotice } from "./connection";
import { DISPATCH_BUSY } from "./DispatchBusy";
import { type CreateEditor, createEditor, type EditorHandle } from "./editor";
import { type DocumentToolbar, ProofDocument } from "./ProofDocument";
import { DocumentRuntime } from "./runtime";
import { compiledSchemaCreatable } from "./schema";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const SCHEMA_REFUSAL =
  "document is outside the Proof schema. A replacement from markdown discards every part of the document's current content that the markdown leaves out. A person decides whether to replace the document";
const UNLOADABLE_REFUSAL =
  "the document's stored history cannot load. A rebuild with no new text keeps every edit that Dispatch could add to its text, if its stored updates still give a document that Dispatch can read and store. If not, it restores the latest saved version and discards every edit made after it. A person decides whether to rebuild the document";

const rebuiltReport: ArtifactRebuildReport = {
  head: 1,
  removed_checkpoints: 0,
  removed_snapshots: 0,
  removed_updates: 3,
  source: "stored_updates",
  source_version: 1,
  validation_error: "decode live document: unexpected end of input",
};

async function storedRowCount(artifactId: string): Promise<number> {
  return (await readKeptRows(artifactId, "alice")).length;
}

async function discardAll(artifactId: string): Promise<void> {
  await discardPendingEdits((await readKeptRows(artifactId, "alice")).map((row) => row.key));
}

async function saveTyped(
  artifactId: string,
  client: number,
  deleteCount: number | undefined,
  text: string,
  writer?: RowWriter
): Promise<void> {
  const browser = new Y.Doc();
  browser.clientID = client;
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(serverWith("The live document", 100)));
  let update: Uint8Array | undefined;
  browser.on("update", (emitted: Uint8Array) => {
    update = emitted;
  });
  typeInto(browser, text);
  const stored = await openPendingEdits(artifactId, client, deleteCount, writer);
  if (stored === undefined || update === undefined) {
    throw new Error("fake-indexeddb refused to open, or the edit emitted no update");
  }
  await stored.record(update).written;
  stored.close();
}

function toolbarNotice(toolbar: { current: DocumentToolbar | undefined }): string | undefined {
  const shown = toolbar.current;
  return shown === undefined ? undefined : pendingNotice(shown.connection, shown.pending);
}

answerTextReadsWithTheSeededText();

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

function keptUnloadKeys(): string[] {
  const keys: string[] = [];
  for (let index = 0; index < window.localStorage.length; index += 1) {
    const key = window.localStorage.key(index);
    if (key?.startsWith(UNLOAD_FALLBACK_PREFIX)) keys.push(key);
  }
  return keys;
}

function keptAsThePageWent(
  artifactId: string,
  text: string,
  { clientId = 41, login = "alice" }: { clientId?: number; login?: string } = {}
): UnloadRow[] {
  const browser = new Y.Doc();
  browser.clientID = clientId;
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(serverWith("The live document", 100)));
  const rows: UnloadRow[] = [];
  browser.on("update", (update: Uint8Array) =>
    rows.push({
      artifactId,
      at: 1_800_000_000_000,
      clientId,
      deletes: 0,
      document: undefined,
      login,
      update,
    })
  );
  typeInto(browser, text);
  writeUnloadFallback(rows, window.localStorage, "a-tab-that-went");
  forgetKeptInputMove();
  return rows;
}

function renderDeletedPage(document: typeof artifact) {
  const queryClient = createQueryClient();
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return render(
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
}

test("ProofDocument moves the input a going page kept into the store before the document's connection opens", async () => {
  const document = { ...artifact, id: "artifact-kept-as-the-page-went" };
  const kept = keptAsThePageWent(document.id, " typed as the page went");
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const connect = await fake.runtime.loadTransport();
  const keptAtOpen: string[][] = [];
  fake.runtime.loadTransport = async () => (artifactId, callbacks) => {
    keptAtOpen.push(keptUnloadKeys());
    return connect(artifactId, callbacks);
  };
  try {
    const { connections, view } = renderProofDocument({ document, fake });
    await waitFor(() => expect(connections).toHaveLength(1));

    expect(keptAtOpen).toEqual([[]]);
    expect((await readKeptRows(document.id, "alice")).map((row) => [...row.update])).toEqual(
      kept.map((row) => [...row.update])
    );
    view.unmount();
  } finally {
    for (const key of keptUnloadKeys()) window.localStorage.removeItem(key);
    await discardAll(document.id);
  }
});

test("a reload onto a deleted document's page shows the input the page kept as it went", async () => {
  const document = { ...artifact, id: "artifact-kept-then-deleted" };
  keptAsThePageWent(document.id, " typed as the page went");
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  try {
    const view = renderDeletedPage(document);
    const page = await screen.findByTestId("deleted-document");

    await waitFor(() =>
      expect(
        within(page).queryAllByTestId("kept-edit"),
        "the reloaded deleted page shows the input kept as the page went"
      ).toHaveLength(1)
    );
    expect(keptUnloadKeys()).toEqual([]);
    view.unmount();
  } finally {
    listAgents.mockRestore();
    for (const key of keptUnloadKeys()) window.localStorage.removeItem(key);
    await discardAll(document.id);
  }
});

test("input a going page kept that the store refuses at the next load shows as not saved, and stays kept", async () => {
  const document = { ...artifact, id: "artifact-kept-and-refused" };
  keptAsThePageWent(document.id, " typed as the page went");
  const quota = new DOMException("The quota has been exceeded.", "QuotaExceededError");
  const add = spyOn(IDBObjectStore.prototype, "add").mockImplementation(() => {
    throw quota;
  });
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  quietConsoleError();
  try {
    const view = renderDeletedPage(document);
    const page = await screen.findByTestId("deleted-document");

    const unsaved = await within(page).findByRole("region", { name: "Edits not saved" });
    expect(within(unsaved).getByText("typed as the page went")).not.toBeNull();
    expect(within(unsaved).getByRole("button", { name: "Copy text" })).not.toBeNull();
    expect(keptUnloadKeys(), "the input stays kept for a later load").toHaveLength(1);
    view.unmount();
  } finally {
    add.mockRestore();
    listAgents.mockRestore();
    for (const key of keptUnloadKeys()) window.localStorage.removeItem(key);
    await discardAll(document.id);
  }
});

test("input another login's page kept that the store refuses is not shown to the login signed in", async () => {
  const document = { ...artifact, id: "artifact-kept-by-two-logins" };
  keptAsThePageWent(document.id, " typed by alice");
  keptAsThePageWent(document.id, " typed by bob", { clientId: 42, login: "bob" });
  const quota = new DOMException("The quota has been exceeded.", "QuotaExceededError");
  const add = spyOn(IDBObjectStore.prototype, "add").mockImplementation(() => {
    throw quota;
  });
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  quietConsoleError();
  try {
    const view = renderDeletedPage(document);
    const page = await screen.findByTestId("deleted-document");

    const unsaved = await within(page).findByRole("region", { name: "Edits not saved" });
    expect(within(unsaved).getByText("typed by alice")).not.toBeNull();
    expect(within(page).queryByText("typed by bob"), "bob's input on alice's page").toBeNull();
    expect(keptUnloadKeys(), "both logins' input stays kept for a later load").toHaveLength(2);
    view.unmount();
  } finally {
    add.mockRestore();
    listAgents.mockRestore();
    for (const key of keptUnloadKeys()) window.localStorage.removeItem(key);
    await discardAll(document.id);
  }
});

test("a document's page keeps the input no store holds in localStorage as it goes", async () => {
  const document = { ...artifact, id: "artifact-kept-on-pagehide" };
  const { connections, editors, sync, view } = renderProofDocument({ document });
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const live = connections[0];
    if (live === undefined) throw new Error("the page opened a connection");
    live.unsavedRows = () => [
      {
        artifactId: document.id,
        at: 1_800_000_000_000,
        clientId: 61,
        deletes: 0,
        document: undefined,
        login: "alice",
        update: Uint8Array.of(1, 2, 3),
      },
    ];

    window.dispatchEvent(new Event("pagehide"));

    expect(
      keptUnloadKeys().filter((key) => key.includes(`:${document.id}:`)),
      "the page kept the input as it went"
    ).toHaveLength(1);
    view.unmount();
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    for (const key of keptUnloadKeys()) window.localStorage.removeItem(key);
  }
});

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

test("Upload hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const read = Promise.withResolvers<ArtifactText>();
  const writing = Promise.withResolvers<ArtifactUploadResponse>();
  const getText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOC_SCHEMA", error: SCHEMA_REFUSAL })
  );
  const upload = spyOn(api, "uploadArtifact").mockReturnValue(writing.promise);
  const stopFixup = emulateChromiumFocusFixup();
  const queryClient = createQueryClient();
  const { view } = renderProofDocument({
    queryClient,
    wrapPage: (page) => (
      <main>
        <button type="button">Version history</button>
        {page}
      </main>
    ),
  });
  try {
    await screen.findByText(SCHEMA_REFUSAL);
    await user.upload(
      screen.getByLabelText("Upload artifact"),
      new File(["Repaired text"], "repair.md", { type: "text/markdown" })
    );
    const pressed = await screen.findByRole("button", { name: "Upload" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
    getText.mockReturnValue(read.promise);
    await act(async () => {
      writing.resolve({
        artifact,
        version: {
          authors: [{ id: "alice", kind: "user" }],
          created_at: "2026-10-02T00:00:00Z",
          named: true,
          number: 2,
          summary: null,
        },
      });
    });
    await afterFrameAndTasks();
    await act(async () => {
      read.resolve({
        markdown: "Repaired text",
        token: "sha256:repair",
        version: 2,
        unsettled: false,
      });
    });
    await waitFor(() => expect(screen.queryByText(SCHEMA_REFUSAL)).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Version history" }));
  } finally {
    stopFixup();
    view.unmount();
    queryClient.clear();
    upload.mockRestore();
    getText.mockRestore();
  }
});

test.each([
  [
    "this build's server",
    "ARTIFACT_TEXT_NOT_FOUND",
    "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them.",
  ],
  ["a server of legion-envoy-v36.7.0", "ARTIFACT_NOT_FOUND", "artifact not found"],
] as const)(
  "ProofDocument keeps the saved edits of a removed document and shows them where the editor was, answered by %s",
  async (_server, code, sentence) => {
    const document = { ...artifact, id: `artifact-removed-keeps-edits-${code}` };
    await saveTyped(document.id, 1, undefined, " check the floor first");
    const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
      new ApiError(404, { code, error: sentence })
    );
    try {
      const { connections, view } = renderProofDocument({ document });
      const removed = await screen.findByTestId("removed-document");
      expect(within(removed).getByText(sentence)).not.toBeNull();
      expect(
        await within(removed).findByRole("heading", { name: "This document was removed" })
      ).not.toBeNull();
      expect(await within(removed).findByText(/check the floor first/)).not.toBeNull();
      expect(await storedRowCount(document.id)).toBe(1);
      expect(connections).toHaveLength(0);
      view.unmount();
    } finally {
      getArtifactText.mockRestore();
      await discardAll(document.id);
    }
  }
);

test("ProofDocument keeps every saved edit of a deleted document and shows them, and leaves another document's alone", async () => {
  const document = { ...artifact, id: "artifact-410-keeps-edits" };
  const elsewhere = "artifact-410-elsewhere-keeps-edits";
  for (const [id, client, count] of [
    [document.id, 1, 0],
    [document.id, 2, 1],
    [document.id, 3, undefined],
    [elsewhere, 1, undefined],
  ] as const) {
    await saveTyped(id, client, count, " typed");
  }
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(410, {
      code: "ARTIFACT_DELETED",
      error: "artifact spec.md was deleted, and this Dispatch does not restore documents yet",
    })
  );
  try {
    const { view } = renderProofDocument({ document });
    const removed = await screen.findByTestId("removed-document");
    expect(
      await within(removed).findByRole("heading", {
        name: "This document was deleted, and this Dispatch does not restore documents yet",
      })
    ).not.toBeNull();
    await waitFor(() => expect(within(removed).getAllByTestId("kept-edit")).toHaveLength(3));
    expect(await storedRowCount(document.id)).toBe(3);
    expect(await storedRowCount(elsewhere)).toBe(1);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    await discardAll(document.id);
    await discardAll(elsewhere);
  }
});

test("ProofDocument keeps locally saved edits when another 404 blocks admission", async () => {
  const document = { ...artifact, id: "artifact-404-keeps-edits" };
  await saveTyped(document.id, 1, undefined, " typed");
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(404, { code: "PROXY_NOT_FOUND", error: "proxy not found" })
  );
  try {
    const { view } = renderProofDocument({ document });
    await screen.findByText("This document could not load: proxy not found");
    expect(screen.queryByTestId("removed-document")).toBeNull();
    expect(await storedRowCount(document.id)).toBe(1);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    await discardAll(document.id);
  }
});

test("a document's deleted page saves the editor's unread input, drops its live state, keeps every saved edit of it, shows refused input as not saved, and offers no restore", async () => {
  const document = { ...artifact, id: "artifact-deleted-keeps-edits" };
  for (const [client, count] of [
    [1, 0],
    [2, 1],
    [3, 2],
    [4, undefined],
  ] as const) {
    await saveTyped(document.id, client, count, " typed");
  }
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(textAnswered(1));
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const queryClient = createQueryClient();
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  try {
    const { connections, editors, sync, view } = renderProofDocument({ document, queryClient });
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const live = connections[0];
    if (live === undefined) throw new Error("the page opened a connection");
    live.outcome = { unsaved: [{ from: 1, text: "typed as it was deleted", to: 1 }] };
    getArtifactText.mockRejectedValue(
      new ApiError(410, {
        code: "ARTIFACT_DELETED",
        error: "artifact spec.md was deleted, and this Dispatch does not restore documents yet",
      })
    );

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

    const page = await screen.findByTestId("deleted-document");
    expect(editors[0]?.saves).toEqual([true, false]);
    await waitFor(() => expect(live.savedAsked).toBe(2));
    expect(live.destroyed).toBe(true);
    const unsaved = await within(page).findByRole("region", { name: "Edits not saved" });
    expect(within(unsaved).getByText("typed as it was deleted")).not.toBeNull();
    expect(within(page).getByText("This Dispatch does not restore documents yet.")).not.toBeNull();
    expect(within(page).queryByRole("button", { name: "Restore" })).toBeNull();
    await waitFor(() => expect(within(page).getAllByTestId("kept-edit")).toHaveLength(4));
    expect(await storedRowCount(document.id)).toBe(4);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    listAgents.mockRestore();
    await discardAll(document.id);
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

interface HeldTimers {
  delays: number[];
  release(): void;
}

function holdTimers(): HeldTimers & { stop(): void } {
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
  return {
    delays,
    release() {
      for (const handler of held) {
        handler();
      }
    },
    stop() {
      setTimeoutSpy.mockRestore();
    },
  };
}

function refuseHoldingTimers(refuse: () => void): HeldTimers {
  const timers = holdTimers();
  try {
    act(() => refuse());
  } finally {
    timers.stop();
  }
  return timers;
}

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

function textAnswered(deleteCount: number | undefined): ArtifactText {
  return {
    delete_count: deleteCount,
    markdown: "The live document",
    token: "sha256:spec-text",
    unsettled: true,
    version: null,
  };
}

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

test("ProofDocument reads the document again when its socket is closed as opened before a delete, and keeps every saved edit", async () => {
  for (const [client, count] of [
    [1, 0],
    [2, 1],
  ] as const) {
    await saveTyped(artifact.id, client, count, " typed");
  }
  const getArtifactText = spyOn(api, "getArtifactText")
    .mockResolvedValueOnce(textAnswered(0))
    .mockResolvedValue(textAnswered(1));
  try {
    const { callbacks, connections, editors, sync, view } = renderProofDocument();
    await sync();
    await act(async () => {
      await frameAndTasks();
      await frameAndTasks();
    });
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(callbacks[0]?.deleteCount).toBe(0);
    expect(await storedRowCount(artifact.id)).toBe(2);

    act(() => callbacks[0]?.onDeletedSinceOpened());

    await waitFor(() => expect(connections).toHaveLength(2));
    expect(await storedRowCount(artifact.id)).toBe(2);
    expect(getArtifactText).toHaveBeenCalledTimes(2);
    expect(connections[0]?.destroyed).toBe(true);
    expect(editors[0]?.destroyed).toBe(true);
    expect(connections[1]?.destroyed).toBe(false);
    expect(callbacks[1]?.deleteCount).toBe(1);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    await discardAll(artifact.id);
  }
});

test("ProofDocument shows the deleted document's view and keeps every saved edit when the read after a delete close finds it deleted", async () => {
  for (const [client, count] of [
    [1, 0],
    [2, 1],
  ] as const) {
    await saveTyped(artifact.id, client, count, " typed");
  }
  const getArtifactText = spyOn(api, "getArtifactText")
    .mockResolvedValueOnce(textAnswered(0))
    .mockRejectedValue(
      new ApiError(410, {
        code: "ARTIFACT_DELETED",
        error: "artifact spec.md was deleted, and this Dispatch does not restore documents yet",
      })
    );
  try {
    const { callbacks, connections, editors, placed, sync, view } = renderProofDocument();
    await sync();
    await placed();
    expect(editors).toHaveLength(1);
    expect(await storedRowCount(artifact.id)).toBe(2);

    act(() => callbacks[0]?.onDeletedSinceOpened());

    const removed = await screen.findByTestId("removed-document");
    expect(
      await within(removed).findByRole("heading", {
        name: "This document was deleted, and this Dispatch does not restore documents yet",
      })
    ).not.toBeNull();
    expect(await storedRowCount(artifact.id)).toBe(2);
    expect(connections).toHaveLength(1);
    expect(connections[0]?.destroyed).toBe(true);
    view.unmount();
  } finally {
    getArtifactText.mockRestore();
    await discardAll(artifact.id);
  }
});

test("ProofDocument's connection writes the signed-in login and the document on each row", async () => {
  const { callbacks, connections, view } = renderProofDocument();
  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    expect(callbacks[0]?.writer).toEqual({
      document: { issue: "CORE-1", name: artifact.name, slug: artifact.slug },
      login: "alice",
    });
  } finally {
    view.unmount();
  }
});

// A rename keeps the artifact's id, so the page keeps its connection, and the store that
// connection opened writes each later row with the writer the page gave it at connect. A row saved
// after the rename names the document as it is named then.
test("ProofDocument's connection names the renamed document on a row it saves after a rename", async () => {
  const { callbacks, connections, rerender, view } = renderProofDocument();
  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    rerender({ document: { ...artifact, name: "renamed.md", slug: "renamed" } });

    await saveTyped(artifact.id, 3, undefined, " typed", callbacks[0]?.writer);

    expect(connections).toHaveLength(1);
    expect((await readKeptRows(artifact.id, "alice")).map((row) => row.document)).toEqual([
      { issue: "CORE-1", name: "renamed.md", slug: "renamed" },
    ]);
  } finally {
    view.unmount();
    await discardAll(artifact.id);
  }
});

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

test.each([
  ["outside the Proof schema", (fake: FakeDocumentRuntime) => fake.refuse()],
  [
    "as opened before a delete",
    (fake: FakeDocumentRuntime) => fake.callbacks.at(-1)?.onDeletedSinceOpened(),
  ],
] as const)(
  "ProofDocument saves the editor's unread input before it tears down a socket closed %s",
  async (_how, close) => {
    const rendered = renderProofDocument();
    const { connections, editors, holdSaves, sync, view } = rendered;
    try {
      await sync();
      await waitFor(() => expect(editors).toHaveLength(1));
      const release = holdSaves();

      act(() => close(rendered));
      await act(async () => {});

      expect(editors[0]?.saves).toEqual([true]);
      expect(connections[0]?.destroyed, "the connection waits for the save").toBe(false);
      expect(editors[0]?.destroyed, "the editor waits for the save").toBe(false);
      act(() => release());
      await waitFor(() => expect(connections[0]?.destroyed).toBe(true));
      expect(connections[0]?.savedAsked).toBe(2);
      expect(editors[0]?.saves).toEqual([true, true]);
      expect(editors[0]?.destroyed).toBe(true);
      await waitFor(() => expect(connections).toHaveLength(2));
    } finally {
      view.unmount();
    }
  }
);

test("ProofDocument tears down and reconnects after a refused socket whose save fails", async () => {
  const logged = quietConsoleError();
  const { connections, editors, refuse, sync, view } = renderProofDocument();
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const failure = new Error("the store refused the write");
    const first = connections[0];
    if (first === undefined) throw new Error("the page opened a connection");
    first.saved = () => Promise.reject(failure);

    act(() => refuse());

    await waitFor(() => expect(connections).toHaveLength(2));
    expect(first.destroyed).toBe(true);
    expect(editors[0]?.destroyed).toBe(true);
    expect(logged).toHaveBeenCalledWith(
      "Could not save the editor's unread input before its teardown",
      failure
    );
  } finally {
    view.unmount();
  }
});

test("ProofDocument shows input the store refused as not saved, with Copy text, beside the fresh copy it opens after a 4410", async () => {
  const user = userEvent.setup();
  const copied: string[] = [];
  const writeText = spyOn(navigator.clipboard, "writeText").mockImplementation(async (text) => {
    copied.push(text);
  });
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const { callbacks, connections, editors, sync, view } = renderProofDocument({
    document: { ...artifact, id: "artifact-refused-save" },
    fake,
  });
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const first = connections[0];
    if (first === undefined) throw new Error("the page opened a connection");
    first.outcome = { unsaved: [{ from: 1, text: "typed as it closed", to: 1 }] };
    expect(screen.queryByRole("region", { name: "Edits not saved" })).toBeNull();

    act(() => callbacks.at(-1)?.onDeletedSinceOpened());

    await waitFor(() => expect(connections).toHaveLength(2));
    await act(async () => fake.sync());
    await waitFor(() => expect(editors).toHaveLength(2));
    const notice = screen.getByRole("region", { name: "Edits not saved" });
    expect(within(notice).getByText("typed as it closed")).not.toBeNull();
    await user.click(within(notice).getByRole("button", { name: "Copy text" }));
    await waitFor(() => expect(copied).toEqual(["typed as it closed"]));
    await within(notice).findByText("Copied");
  } finally {
    view.unmount();
    writeText.mockRestore();
  }
});

test("Copy text that the browser refuses says so and prints the text, and the rows stay", async () => {
  const user = userEvent.setup();
  const restoreCopy = stubFailedCopy();
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const { callbacks, connections, editors, sync, view } = renderProofDocument({
    document: { ...artifact, id: "artifact-refused-copy" },
    fake,
  });
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const first = connections[0];
    if (first === undefined) throw new Error("the page opened a connection");
    first.outcome = { unsaved: [{ from: 1, text: "typed and never copied", to: 1 }] };
    act(() => callbacks.at(-1)?.onDeletedSinceOpened());
    await waitFor(() => expect(connections).toHaveLength(2));
    await act(async () => fake.sync());

    const notice = await screen.findByRole("region", { name: "Edits not saved" });
    await user.click(within(notice).getByRole("button", { name: "Copy text" }));

    await waitFor(() =>
      expect(within(notice).getByRole("status")).toHaveTextContent("could not be copied")
    );
    expect(
      within(notice).getAllByText("typed and never copied").length,
      "the text stays, to select by hand"
    ).toBeGreaterThan(0);
    expect(within(notice).getByRole("button", { name: "Copy text" })).not.toBeNull();
  } finally {
    view.unmount();
    restoreCopy();
  }
});

test("an update refusal reads the document again and says the edit was not saved and is kept", async () => {
  const { connections, editors, pending, refuseUpdate, status, sync, toolbar, view } =
    renderProofDocument();
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    act(() => pending({ count: 3, kept: 0, readOnly: false, stored: true }));
    const getArtifactText = spyOn(api, "getArtifactText");
    const readsBefore = getArtifactText.mock.calls.length;
    const dropped = Promise.withResolvers<RefusalOutcome>();

    act(() => refuseUpdate(dropped.promise));

    expect(editors[0]?.access).toBe("read");
    expect(connections[0]?.destroyed).toBe(false);
    await act(async () => {
      dropped.resolve({ changed: true, dropped: 3, kept: 3, keptInTab: 0 });
      await dropped.promise;
    });
    await waitFor(() => expect(connections).toHaveLength(2));
    act(() => status("connected"));
    expect(getArtifactText.mock.calls.length).toBeGreaterThan(readsBefore);
    expect(connections[0]?.destroyed).toBe(true);
    expect(editors[0]?.destroyed).toBe(true);
    expect(toolbarNotice(toolbar)).toBe(
      "Your last edit was not saved: it holds content this document does not take. 2 later edits that build on it were not saved either. All are kept in this browser."
    );

    for (const count of [2, 3, 4, 5, 6]) {
      const settled = Promise.resolve({ changed: true, dropped: 1, kept: 1, keptInTab: 0 });
      await act(async () => {
        refuseUpdate(settled);
        await settled;
      });
      await waitFor(() => expect(connections).toHaveLength(count + 1));
    }
    expect(within(view.container).queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a size refusal stays in the document's notification line through recovery and clears only after a later user edit saves", async () => {
  const { callbacks, connections, editors, refuseUpdate, sync, toolbar, view } =
    renderProofDocument();
  const words =
    "Your last edit was not saved: with it, this document would be over its limit of 1 MB. It is kept in this browser. To add more, shorten the text or split the document.";
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await act(async () => {
      refuseUpdate(
        Promise.resolve({
          changed: true,
          dropped: 1,
          kept: 1,
          keptInTab: 0,
          reason: "DOC_TOO_LARGE",
        })
      );
    });
    await waitFor(() => expect(connections).toHaveLength(2));
    const line = await within(view.container).findByRole("status", {
      name: (_, element) => element.textContent?.includes(words) ?? false,
    });
    expect(line).toHaveTextContent(words);
    expect(within(line).getByRole("link", { name: "Kept edits" })).toHaveAttribute(
      "href",
      `/unsent-edits/${artifact.id}`
    );
    act(() => {
      callbacks[1]?.onPending({ count: 1, kept: 1, readOnly: false, stored: true });
      callbacks[1]?.onPending({ count: 0, kept: 1, readOnly: false, stored: true });
      callbacks[1]?.onSynced();
    });
    await waitFor(() => expect(editors).toHaveLength(2));
    expect(line).toHaveTextContent(words);
    expect(toolbarNotice(toolbar)).toBeUndefined();
    act(() => callbacks[0]?.onUserEditSaved?.());
    expect(line).toHaveTextContent(words);
    act(() => callbacks[1]?.onBusy(true));
    expect(line).toHaveTextContent("Dispatch is busy right now.");
    expect(within(view.container).getAllByRole("status")).toHaveLength(1);
    act(() => callbacks[1]?.onBusy(false));
    expect(line).toHaveTextContent(words);
    act(() => callbacks[1]?.onUserEditSaved?.());
    await waitFor(() =>
      expect(within(view.container).queryByText(words, { exact: false })).toBeNull()
    );
  } finally {
    view.unmount();
  }
});

test("a page with no connection dot tells each refusal in the document's line: the words go with the next saved edit, and the link stays while the browser keeps the edit", async () => {
  const words =
    "Your last edit was not saved: it holds content this document does not take. It is kept in this browser.";
  const { callbacks, connections, refuseUpdate, sync, view } = renderProofDocument();
  const line = () => within(view.container).queryByRole("status");
  try {
    await sync();
    await act(async () => {
      refuseUpdate(
        Promise.resolve({
          changed: true,
          dropped: 1,
          kept: 1,
          keptInTab: 0,
          reason: "DOC_UPDATE_REFUSED",
        })
      );
    });
    await waitFor(() => expect(connections).toHaveLength(2));
    act(() => callbacks[1]?.onPending({ count: 0, kept: 1, readOnly: false, stored: true }));
    expect(line()).toHaveTextContent(`${words} Kept edits`);
    expect(within(view.container).getByRole("link", { name: "Kept edits" })).toHaveAttribute(
      "href",
      `/unsent-edits/${artifact.id}`
    );
    act(() => callbacks[1]?.onUserEditSaved?.());
    expect(line()).not.toHaveTextContent("was not saved");
    expect(within(view.container).getByTestId("kept-edits-link")).toHaveAttribute(
      "href",
      `/unsent-edits/${artifact.id}`
    );
    act(() => callbacks[1]?.onPending({ count: 0, kept: 0, readOnly: false, stored: true }));
    expect(line()).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the words of a refused edit stay while another tab applies it and is refused, and go once it is discarded", async () => {
  const { callbacks, connections, refuseUpdate, sync, view } = renderProofDocument();
  const line = () => within(view.container).queryByRole("status");
  try {
    await sync();
    for (const [index, { kept, keptInTab, words }] of [
      { kept: 1, keptInTab: 0, words: "It is kept in this browser." },
      { kept: 1, keptInTab: 1, words: "It is kept in this tab." },
      { kept: 0, keptInTab: 0, words: "It could not be kept in this browser" },
    ].entries()) {
      await act(async () => {
        refuseUpdate(
          Promise.resolve({
            changed: true,
            dropped: 1,
            kept,
            keptInTab,
            reason: "DOC_TOO_LARGE",
          })
        );
      });
      await waitFor(() => expect(connections).toHaveLength(index + 2));
      const pending = (count: number, stillKept: number) =>
        act(() =>
          callbacks[index + 1]?.onPending({
            count,
            kept: stillKept,
            readOnly: false,
            stored: true,
          })
        );
      pending(0, kept);
      expect(line()).toHaveTextContent(words);
      pending(1, 0);
      expect(line()).toHaveTextContent(words);
      pending(0, kept);
      expect(line()).toHaveTextContent(words);
      pending(0, 0);
      if (kept > 0) {
        expect(line()).toBeNull();
      } else {
        expect(line()).toHaveTextContent(words);
      }
    }
  } finally {
    view.unmount();
  }
});

test("a page with no connection dot says that unsent edits of a read-only document can't be sent, and links to them", async () => {
  const { pending, sync, view } = renderProofDocument();
  try {
    await sync();
    act(() => pending({ count: 2, kept: 0, readOnly: true, stored: true }));
    const words = "2 edits saved in this browser can't be sent: this document is read-only.";
    expect(within(view.container).getByRole("status")).toHaveTextContent(words);
    expect(within(view.container).getByRole("link", { name: words })).toHaveAttribute(
      "href",
      `/unsent-edits/${artifact.id}?waiting=read-only`
    );
  } finally {
    view.unmount();
  }
});

test("a page with no connection dot says that its browser cannot store edits", async () => {
  for (const hasConnectionDot of [false, true]) {
    const { pending, sync, view } = renderProofDocument({ hasConnectionDot });
    const line = () => within(view.container).queryByRole("status");
    try {
      await sync();
      act(() => pending({ count: 0, kept: 0, readOnly: false, stored: false }));
      if (hasConnectionDot) {
        expect(line()).toBeNull();
        continue;
      }
      expect(line()).toHaveTextContent("Edits typed now will not survive a reload.");
      act(() => pending({ count: 0, kept: 0, readOnly: true, stored: false }));
      expect(line()).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("a page with no connection dot says that a sent edit is late to be confirmed, until it is", async () => {
  const words = "1 edit saved in this browser, not confirmed by Dispatch yet.";
  for (const hasConnectionDot of [false, true]) {
    const { pending, status, sync, view } = renderProofDocument({ hasConnectionDot });
    const line = () => within(view.container).queryByRole("status");
    try {
      await sync();
      const sent = (at: number) =>
        act(() => {
          status("connected");
          pending({ count: 1, kept: 0, oldestAt: at, readOnly: false, stored: true });
        });
      sent(Date.now());
      expect(line()).toBeNull();
      sent(Date.now() - SEND_DEADLINE_MS);
      if (hasConnectionDot) {
        expect(line()).toBeNull();
        continue;
      }
      expect(line()).toHaveTextContent(words);
      act(() => pending({ count: 0, kept: 0, readOnly: false, stored: true }));
      expect(line()).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("a page with a connection dot leaves each refusal but a size refusal to the dot, through a later saved edit", async () => {
  const words =
    "Your last edit was not saved: it holds content this document does not take. It is kept in this browser.";
  const { callbacks, connections, refuseUpdate, sync, toolbar, view } = renderProofDocument({
    hasConnectionDot: true,
  });
  try {
    await sync();
    await act(async () => {
      refuseUpdate(Promise.resolve({ changed: true, dropped: 1, kept: 1, keptInTab: 0 }));
    });
    await waitFor(() => expect(connections).toHaveLength(2));
    act(() => {
      callbacks[1]?.onStatus("connected");
      callbacks[1]?.onPending({ count: 0, kept: 1, readOnly: false, stored: true });
      callbacks[1]?.onUserEditSaved?.();
    });
    expect(toolbarNotice(toolbar)).toBe(words);
    expect(within(view.container).queryByRole("status")).toBeNull();
    act(() => callbacks[1]?.onPending({ count: 2, kept: 1, readOnly: true, stored: true }));
    expect(within(view.container).queryByRole("status")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("an update refusal keeps the old editor frozen across an access refresh and reopen until the drop commits", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const views: EditorView[] = [];
  const builds: Promise<EditorHandle>[] = [];
  const realEditor: CreateEditor = (root, options) => {
    const built = createEditor(root, {
      ...options,
      onConstructed: (construction) => {
        views.push(construction.view);
        options.onConstructed?.(construction);
      },
    });
    builds.push(built);
    return built;
  };
  const dropped = Promise.withResolvers<RefusalOutcome>();
  const { callbacks, connections, rerender, sync, view } = renderProofDocument({
    fake: { ...fake, runtime: { ...fake.runtime, createEditor: realEditor } },
  });
  try {
    await sync();
    await act(async () => {
      await builds[0];
    });
    const old = connections[0];
    const editable = views[0];
    if (old === undefined || editable === undefined) {
      throw new Error("the document opened and built its editor");
    }
    const enter = () => {
      editable.dom.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, key: "Enter", code: "Enter", keyCode: 13 })
      );
    };
    expect(editable.editable).toBe(true);
    const beforeTyping = Y.encodeStateAsUpdate(old.doc);
    act(enter);
    expect(Y.encodeStateAsUpdate(old.doc)).not.toEqual(beforeTyping);

    act(() => callbacks[0]?.onUpdateRefused(dropped.promise));
    expect(editable.editable).toBe(false);
    expect(editable.dom.getAttribute("contenteditable")).toBe("false");

    rerender({ isClosed: true });
    rerender({ isClosed: false });
    expect(editable.editable).toBe(false);
    expect(old.readmitted).toBe(0);
    act(() => callbacks[0]?.onAdmission(false));
    expect(editable.editable).toBe(false);
    expect(editable.dom.getAttribute("contenteditable")).toBe("false");
    expect(old.readmitted).toBe(0);
    const frozen = Y.encodeStateAsUpdate(old.doc);
    act(enter);
    expect(Y.encodeStateAsUpdate(old.doc)).toEqual(frozen);
    expect(connections).toHaveLength(1);
    expect(old.destroyed).toBe(false);

    await act(async () => {
      dropped.resolve({ changed: true, dropped: 1, kept: 1, keptInTab: 0 });
      await dropped.promise;
    });
    await waitFor(() => expect(connections).toHaveLength(2));
    expect(old.destroyed).toBe(true);
    expect(editable.isDestroyed).toBe(true);
    await act(async () => {
      callbacks[1]?.onSynced();
      await builds[1];
    });
    expect(views[1]?.editable).toBe(true);
  } finally {
    dropped.resolve({ changed: true, dropped: 1, kept: 1, keptInTab: 0 });
    view.unmount();
  }
});

async function refuseUpdateHoldingTimers(
  refuseUpdate: (outcome: Promise<RefusalOutcome>) => void,
  outcome: RefusalOutcome
): Promise<HeldTimers> {
  const settled = Promise.resolve(outcome);
  const timers = holdTimers();
  try {
    await act(async () => {
      refuseUpdate(settled);
      await settled;
    });
  } finally {
    timers.stop();
  }
  return timers;
}

test("an update refusal that trimmed only a recovery row reads the document again at once without backing off", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const { connections, pending, refuseUpdate, status, sync, toolbar, view } = renderProofDocument({
    fake,
  });
  try {
    await sync();
    act(() => status("connected"));
    act(() => pending({ count: 0, kept: 0, readOnly: false, stored: true }));
    for (const count of [1, 2, 3, 4, 5, 6]) {
      const refusal = await refuseUpdateHoldingTimers(refuseUpdate, {
        changed: true,
        dropped: 0,
        kept: 0,
        keptInTab: 0,
      });
      await waitFor(() => expect(connections).toHaveLength(count + 1));
      expect(refusal.delays.some((delay) => delay <= 8_000)).toBe(false);
    }
    act(() => status("connected"));
    expect(toolbarNotice(toolbar)).toBe(undefined);
    expect(within(view.container).queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an update refusal that changed nothing reads the document again on the refusal schedule, which a sync does not restart, and stops at the sixth", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const { connections, refuseUpdate, sync, toolbar, view } = renderProofDocument({ fake });
  try {
    await sync();
    for (const [index, delay] of [0, 1_000, 2_000, 4_000, 8_000].entries()) {
      const refusal = await refuseUpdateHoldingTimers(refuseUpdate, {
        changed: false,
        dropped: 0,
        kept: 0,
        keptInTab: 0,
      });
      expect(refusal.delays).toEqual([delay]);
      expect(connections).toHaveLength(index + 1);
      act(() => refusal.release());
      await waitFor(() => expect(connections).toHaveLength(index + 2));
      act(() => fake.sync());
    }
    expect(
      (
        await refuseUpdateHoldingTimers(refuseUpdate, {
          changed: false,
          dropped: 0,
          kept: 0,
          keptInTab: 0,
        })
      ).delays
    ).toEqual([]);
    expect(
      await within(view.container).findByText(
        "This document could not load: the server keeps refusing this page's edits; reload the page to try again"
      )
    ).not.toBeNull();
    expect(connections).toHaveLength(6);
    expect(connections.every((connection) => connection.destroyed)).toBe(true);
    await waitFor(() => expect(toolbar.current?.connection).toBe("failed"));
  } finally {
    view.unmount();
  }
});

test("an update refusal that changed nothing but cost an edit says the edit was not saved and is kept in this tab, and backs off", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const { connections, pending, refuseUpdate, status, sync, toolbar, view } = renderProofDocument({
    fake,
  });
  try {
    await sync();
    act(() => status("connected"));
    act(() => pending({ count: 1, kept: 0, readOnly: false, stored: true }));
    const refusal = await refuseUpdateHoldingTimers(refuseUpdate, {
      changed: false,
      dropped: 1,
      kept: 1,
      keptInTab: 1,
    });
    expect(refusal.delays).toEqual([0]);
    expect(connections).toHaveLength(1);
    act(() => refusal.release());
    await waitFor(() => expect(connections).toHaveLength(2));
    act(() => status("connected"));
    expect(toolbarNotice(toolbar)).toBe(
      "Your last edit was not saved: it holds content this document does not take. It is kept in this tab."
    );
  } finally {
    view.unmount();
  }
});

test("an update refusal whose edit is kept in this tab reads the document again at once and passes keptInTab into the notice", async () => {
  const { connections, pending, refuseUpdate, status, sync, toolbar, view } = renderProofDocument();
  try {
    await sync();
    act(() => status("connected"));
    act(() => pending({ count: 1, kept: 0, readOnly: false, stored: true }));
    const settled = Promise.resolve({ changed: true, dropped: 1, kept: 1, keptInTab: 1 });
    await act(async () => {
      refuseUpdate(settled);
      await settled;
    });
    await waitFor(() => expect(connections).toHaveLength(2));
    act(() => status("connected"));
    expect(toolbarNotice(toolbar)).toBe(
      "Your last edit was not saved: it holds content this document does not take. It is kept in this tab."
    );
  } finally {
    view.unmount();
  }
});

test.each([
  { gone: false, source: "stored_updates" },
  { gone: true, source: "saved_version" },
] as const)(
  "ProofDocument offers a rebuild for a history that cannot load, reconnects after it and tells of later edits only after one from $source",
  async ({ gone, source }) => {
    const user = userEvent.setup();
    const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
      new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
    );
    const rebuildArtifact = spyOn(api, "rebuildArtifact").mockResolvedValue({
      ...rebuiltReport,
      source,
      source_version: 4,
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
      await user.click(screen.getByRole("button", { name: "Rebuild this document" }));
      await waitFor(() => expect(rebuildArtifact).toHaveBeenCalledTimes(1));
      expect(rebuildArtifact.mock.calls[0]).toEqual([artifact.id, undefined, keyedAttempt]);
      await waitFor(() => expect(connections).toHaveLength(1));
      expect(
        screen.queryByRole("button", { name: "Rebuild this document" })
      ).not.toBeInTheDocument();
      const told = screen.queryByText(
        "Dispatch rebuilt this document from version 4, its latest saved version. Any edits made after that version are gone."
      );
      if (gone) expect(told).toBeInTheDocument();
      else expect(told).not.toBeInTheDocument();
    } finally {
      view.unmount();
      confirm.mockRestore();
      rebuildArtifact.mockRestore();
      getArtifactText.mockRestore();
    }
  }
);

test("a page shows why the server refused its rebuild, and keeps the button", async () => {
  const user = userEvent.setup();
  const refusal =
    "document artifact-1 is open in another Dispatch process. Ask again after the deploy, in a few minutes.";
  const getText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
  );
  const rebuild = spyOn(api, "rebuildArtifact").mockRejectedValue(
    new ApiError(409, { code: "DOCUMENT_LIVE", error: refusal })
  );
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const { connections, view } = renderProofDocument();
  try {
    const pressed = await screen.findByRole("button", { name: "Rebuild this document" });
    const reads = getText.mock.calls.length;
    await user.click(pressed);
    expect(await screen.findByText(refusal, { exact: false })).toBeVisible();
    await waitFor(() => expect(getText.mock.calls.length).toBeGreaterThan(reads));
    await afterFrameAndTasks();
    expect(screen.getByText(refusal, { exact: false })).toBeVisible();
    expect(screen.getByRole("button", { name: "Rebuild this document" })).toBeEnabled();
    expect(connections).toHaveLength(0);
  } finally {
    view.unmount();
    confirm.mockRestore();
    rebuild.mockRestore();
    getText.mockRestore();
  }
});

test.each([
  ["made the document load", "DOCUMENT_LOADS"],
  ["is still being stored or has opened the document", "DOCUMENT_LIVE"],
])(
  "a rebuild refused because another person's rebuild %s opens the document",
  async (_why, code) => {
    const user = userEvent.setup();
    const getText = spyOn(api, "getArtifactText").mockRejectedValue(
      new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
    );
    const rebuild = spyOn(api, "rebuildArtifact").mockRejectedValue(
      new ApiError(409, { code, error: "another person rebuilt it" })
    );
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    const { connections, view } = renderProofDocument();
    try {
      const pressed = await screen.findByRole("button", { name: "Rebuild this document" });
      getText.mockResolvedValue({
        markdown: "Rebuilt text",
        token: "sha256:rebuilt",
        version: 1,
        unsettled: false,
      });
      await user.click(pressed);
      await waitFor(() => expect(connections).toHaveLength(1));
      expect(pressed).not.toBeInTheDocument();
      expect(rebuild).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      confirm.mockRestore();
      rebuild.mockRestore();
      getText.mockRestore();
    }
  }
);

test("a rebuild whose answer was lost opens the document and says that it was made", async () => {
  const user = userEvent.setup();
  const getText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
  );
  const rebuild = spyOn(api, "rebuildArtifact").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "made; the answer was lost" })
  );
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const { connections, view } = renderProofDocument();
  try {
    const pressed = await screen.findByRole("button", { name: "Rebuild this document" });
    getText.mockResolvedValue({
      markdown: "Rebuilt text",
      token: "sha256:rebuilt",
      version: 1,
      unsettled: false,
    });
    await user.click(pressed);
    expect((await screen.findByTestId("landed-without-answer")).textContent).toBe(
      "The rebuild of spec.md was made, but Dispatch lost its answer, so it may take a moment to appear."
    );
    await waitFor(() => expect(connections).toHaveLength(1));
    expect(pressed).not.toBeInTheDocument();
    expect(rebuild).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    confirm.mockRestore();
    rebuild.mockRestore();
    getText.mockRestore();
  }
});

test("a rebuild reports its saved-version result when window focus already admitted the page before its answer", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<ArtifactRebuildReport>();
  const getText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
  );
  const rebuild = spyOn(api, "rebuildArtifact").mockReturnValue(answer.promise);
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const queryClient = createQueryClient();
  const { connections, view } = renderProofDocument({ queryClient });
  try {
    const pressed = await screen.findByRole("button", { name: "Rebuild this document" });
    await user.click(pressed);
    await waitFor(() => expect(rebuild).toHaveBeenCalledTimes(1));
    getText.mockResolvedValue({
      markdown: "Rebuilt text",
      token: "sha256:rebuilt",
      version: 4,
      unsettled: false,
    });

    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(connections).toHaveLength(1));
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    const result =
      "Dispatch rebuilt this document from version 4, its latest saved version. Any edits made after that version are gone.";
    expect(screen.queryByText(result)).not.toBeInTheDocument();
    const readsBeforeAnswer = getText.mock.calls.length;

    jest.useFakeTimers();
    await act(async () => {
      answer.resolve({ ...rebuiltReport, source: "saved_version", source_version: 4 });
    });
    await onRealTurns(
      () =>
        getText.mock.calls.length > readsBeforeAnswer &&
        queryClient.isFetching({ queryKey: ["artifact", artifact.id] }) === 0,
      "the rebuild answer's document reads have settled"
    );
    await tick(0);
    expect(screen.getByText(result)).toBeInTheDocument();
    expect(connections).toHaveLength(1);
  } finally {
    view.unmount();
    await act(async () => {
      answer.resolve(rebuiltReport);
    });
    queryClient.clear();
    jest.useRealTimers();
    confirm.mockRestore();
    rebuild.mockRestore();
    getText.mockRestore();
  }
});

test("a repair-upload answer refreshes the document when window focus already admitted the page", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<ArtifactUploadResponse>();
  const repaired: ArtifactText = {
    markdown: "Repaired text",
    token: "sha256:repair",
    version: 2,
    unsettled: false,
  };
  const uploaded: ArtifactUploadResponse = {
    artifact,
    version: {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-10-02T00:00:00Z",
      named: true,
      number: 2,
      summary: null,
    },
  };
  const getText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOC_SCHEMA", error: SCHEMA_REFUSAL })
  );
  const upload = spyOn(api, "uploadArtifact").mockReturnValue(answer.promise);
  const queryClient = createQueryClient();
  const { connections, view } = renderProofDocument({ queryClient });
  try {
    await screen.findByText(SCHEMA_REFUSAL);
    await user.upload(
      screen.getByLabelText("Upload artifact"),
      new File(["Repaired text"], "repair.md", { type: "text/markdown" })
    );
    const pressed = await screen.findByRole("button", { name: "Upload" });
    await user.click(pressed);
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
    getText.mockResolvedValue(repaired);

    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(connections).toHaveLength(1));
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    const readsBeforeAnswer = getText.mock.calls.length;

    await act(async () => {
      answer.resolve(uploaded);
    });
    await waitFor(() => {
      expect(getText.mock.calls.length).toBeGreaterThan(readsBeforeAnswer);
      expect(queryClient.isFetching({ queryKey: ["artifact", artifact.id] })).toBe(0);
    });
    expect(connections).toHaveLength(1);
    expect(connections[0]?.destroyed).toBe(false);
    expect(screen.queryByText(SCHEMA_REFUSAL)).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Upload artifact")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    await act(async () => {
      answer.resolve(uploaded);
    });
    queryClient.clear();
    upload.mockRestore();
    getText.mockRestore();
  }
});

test.each([
  ["gains the focus", "focus"],
  ["is shown again", "visibilitychange"],
] as const)(
  "a page blocked on a rebuild whose window %s reads the text once, keeps the prompt while it is refused, and connects once it is not",
  async (_name, signal) => {
    const rebuilt: ArtifactText = {
      markdown: "Rebuilt text",
      token: "sha256:rebuilt",
      version: 1,
      unsettled: false,
    };
    const getText = spyOn(api, "getArtifactText").mockRejectedValue(
      new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
    );
    const { connections, view } = renderProofDocument();
    const signalWindow = () =>
      act(async () => {
        window.dispatchEvent(new Event(signal));
      });
    try {
      const prompt = await screen.findByRole("button", { name: "Rebuild this document" });
      expect(document.visibilityState).toBe("visible");
      const blocked = getText.mock.calls.length;

      await signalWindow();
      await afterFrameAndTasks();
      expect(getText, "the blocked page read the text again").toHaveBeenCalledTimes(blocked + 1);
      expect(prompt, "the same prompt through the refused read").toBeInTheDocument();
      expect(connections).toHaveLength(0);

      const read = Promise.withResolvers<ArtifactText>();
      getText.mockReturnValue(read.promise);
      await signalWindow();
      await signalWindow();
      expect(getText, "one read for two signals while it is out").toHaveBeenCalledTimes(
        blocked + 2
      );
      expect(prompt, "the same prompt while the read is out").toBeInTheDocument();

      getText.mockResolvedValue(rebuilt);
      await act(async () => {
        read.resolve(rebuilt);
      });
      await waitFor(() => expect(connections).toHaveLength(1));
      expect(prompt).not.toBeInTheDocument();

      const admitted = getText.mock.calls.length;
      await signalWindow();
      await afterFrameAndTasks();
      expect(getText, "no read once the page is admitted").toHaveBeenCalledTimes(admitted);
      expect(connections).toHaveLength(1);
      expect(connections[0]?.destroyed).toBe(false);
    } finally {
      view.unmount();
      getText.mockRestore();
    }
  }
);

test("window focus asks only the page's current connection to reconnect", async () => {
  const getText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "The live document",
    token: "sha256:live-document",
    version: 1,
    unsettled: false,
  });
  const { connections, refuseUpdate, sync, view } = renderProofDocument();
  try {
    await sync();
    const previous = connections[0];
    if (previous === undefined) throw new Error("the page opened a connection");
    await act(async () => {
      refuseUpdate(Promise.resolve({ changed: true, dropped: 0, kept: 0, keptInTab: 0 }));
    });
    await waitFor(() => expect(connections).toHaveLength(2));
    const current = connections[1];
    if (current === undefined) throw new Error("the page opened a replacement connection");
    expect(previous.destroyed).toBe(true);
    const readsBeforeFocus = getText.mock.calls.length;

    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    expect(current.reconnected).toBe(1);
    expect(previous.reconnected).toBe(0);
    expect(getText).toHaveBeenCalledTimes(readsBeforeFocus);
    expect(connections).toHaveLength(2);
    expect(current.destroyed).toBe(false);
  } finally {
    view.unmount();
    getText.mockRestore();
  }
});

for (const inside of [false, true]) {
  describe(inside ? "inside NoTooltips" : "outside NoTooltips", () => {
    test("Rebuild this document hands the focus on once its write lands", async () => {
      const user = userEvent.setup();
      const read = Promise.withResolvers<ArtifactText>();
      const writing = Promise.withResolvers<ArtifactRebuildReport>();
      const getText = spyOn(api, "getArtifactText").mockRejectedValue(
        new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
      );
      const rebuild = spyOn(api, "rebuildArtifact").mockReturnValue(writing.promise);
      const confirm = spyOn(window, "confirm").mockReturnValue(true);
      const stopFixup = emulateChromiumFocusFixup();
      const queryClient = createQueryClient();
      const { view } = renderProofDocument({
        queryClient,
        wrapPage: (page) => (
          <main>
            <button type="button">Version history</button>
            {inside ? <NoTooltips>{page}</NoTooltips> : page}
          </main>
        ),
      });
      try {
        const pressed = await screen.findByRole("button", {
          name: "Rebuild this document",
        });
        act(() => pressed.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(rebuild).toHaveBeenCalledTimes(1));
        getText.mockReturnValue(read.promise);
        await act(async () => {
          writing.resolve(rebuiltReport);
        });
        await afterFrameAndTasks();
        const readNotifications = holdNotifications();
        try {
          await act(async () => {
            read.resolve({
              markdown: "Rebuilt text",
              token: "sha256:rebuilt",
              version: 1,
              unsettled: false,
            });
          });
        } finally {
          readNotifications.tell();
        }
        await waitFor(() => expect(pressed).not.toBeInTheDocument());
        await afterFrameAndTasks();
        expect(document.activeElement).toBe(
          screen.getByRole("button", { name: "Version history" })
        );
      } finally {
        stopFixup();
        view.unmount();
        queryClient.clear();
        confirm.mockRestore();
        rebuild.mockRestore();
        getText.mockRestore();
      }
    });
  });
}

test("Rebuild on an issue page hands the focus on when an earlier read of the text was paused at its landing", async () => {
  const user = userEvent.setup();
  const getText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
  );
  const rebuild = spyOn(api, "rebuildArtifact").mockResolvedValue(rebuiltReport);
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const stopFixup = emulateChromiumFocusFixup();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { view } = renderProofDocument({
    queryClient,
    wrapPage: (page) => (
      <main>
        <button type="button">Version history</button>
        <NoTooltips>{page}</NoTooltips>
      </main>
    ),
  });
  try {
    const pressed = await screen.findByRole("button", {
      name: "Rebuild this document",
    });
    act(() => pressed.focus());
    await pauseRead(queryClient, ["artifact", artifact.id, "text"]);
    getText.mockResolvedValue({
      markdown: "Rebuilt text",
      token: "sha256:rebuilt",
      unsettled: false,
      version: 1,
    });
    await user.keyboard("{Enter}");
    await waitFor(() => expect(rebuild).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(pressed).toHaveFocus();

    resumeReads();
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Version history" }));
  } finally {
    resumeReads();
    stopFixup();
    view.unmount();
    queryClient.clear();
    confirm.mockRestore();
    rebuild.mockRestore();
    getText.mockRestore();
  }
});

test("Rebuild keeps the focus outside NoTooltips while the rebuild runs", async () => {
  const user = userEvent.setup();
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: UNLOADABLE_REFUSAL })
  );
  const answer = Promise.withResolvers<ArtifactRebuildReport>();
  const rebuildArtifact = spyOn(api, "rebuildArtifact").mockReturnValue(answer.promise);
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  const { view } = renderProofDocument();
  try {
    const name = "Rebuild this document";
    const button = await screen.findByRole("button", { name });
    await pressHeld(user, button, { name, sent: () => rebuildArtifact.mock.calls.length });
    expect(confirm).toHaveBeenCalledTimes(1);
  } finally {
    await act(async () => {
      answer.resolve(rebuiltReport);
    });
    view.unmount();
    confirm.mockRestore();
    rebuildArtifact.mockRestore();
    getArtifactText.mockRestore();
  }
});

test.each(lateEndings)(
  "a rebuild %s says it may have been made, not a message's words",
  async (_ending, { end, stopped }) => {
    const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
      new ApiError(409, {
        code: "DOCUMENT_UNLOADABLE",
        error:
          "the document's stored history cannot load; rebuild it from its latest saved version",
      })
    );
    const rebuildArtifact = spyOn(api, "rebuildArtifact").mockRejectedValue(
      new NetworkError("/api/v2/artifacts/artifact-1/rebuilds", new TypeError("Failed to fetch"))
    );
    const confirm = spyOn(window, "confirm").mockReturnValue(true);
    const queryClient = createQueryClient();
    const { view } = renderProofDocument({ queryClient });
    try {
      await screen.findByRole("button", { name: "Rebuild this document" });
      jest.useFakeTimers();
      await userOnFakeClock().click(screen.getByRole("button", { name: "Rebuild this document" }));
      await end(queryClient, rebuildArtifact);
      expect(
        screen.getByText(
          stoppedWriteNote(`the rebuild of ${artifact.name}`, "made", {
            anew: "Rebuilding again sends a new rebuild.",
            stopped,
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
  }
);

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
    expect(screen.queryByRole("button", { name: "Rebuild this document" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getArtifactText.mockRestore();
  }
});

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
    expect(screen.queryByRole("button", { name: "Rebuild this document" })).toBeNull();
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
    expect(screen.queryByRole("button", { name: "Rebuild this document" })).not.toBeInTheDocument();
    expect(history.connections).toHaveLength(0);
  } finally {
    history.view.unmount();
    getArtifactText.mockRestore();
  }
});

test("a pane tells its host of a busy answer until it draws the document, then says so itself", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const releaseBuild = fake.holdBuilds();
  let reports = 0;
  const { sync, view } = renderProofDocument({
    fake,
    onBusy: () => {
      reports += 1;
    },
    surface: "pane",
  });
  try {
    await sync();
    act(() => fake.callbacks[0]?.onBusy(true));
    expect(reports).toBe(1);
    expect(screen.queryByText(DISPATCH_BUSY)).not.toBeInTheDocument();

    releaseBuild();
    await waitFor(() => expect(fake.editors[0]?.revealed).toBe(true));
    act(() => fake.callbacks[0]?.onBusy(true));
    expect(screen.getByText(DISPATCH_BUSY)).toBeInTheDocument();
    expect(reports).toBe(1);
  } finally {
    view.unmount();
  }
});

test("a transport that fails to load is reported instead of connecting forever", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const rejection = Promise.reject(new TypeError("Failed to fetch"));
  rejection.catch(() => undefined);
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
  rejection.catch(() => undefined);
  fake.runtime.createEditor = () => rejection;
  const { status, sync, toolbar, view } = renderProofDocument({ fake });

  try {
    await sync();
    await flushLoadFailure(rejection);
    const alert = within(view.container).getByRole("alert");
    expect(alert.textContent).toBe("This document could not load: editor chunk missing");
    expect(toolbar.current?.connection).toBe("failed");
    act(() => status("connected"));
    expect(toolbar.current?.connection).toBe("failed");
    expect(within(view.container).getByRole("alert")).toHaveTextContent("editor chunk missing");
  } finally {
    view.unmount();
  }
});

function askRead(ask: Ask, replies: readonly string[]): AskRead {
  return {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: replies.map((body, index) => ({
      ...comment,
      anchor: null,
      ask_id: ask.id,
      body,
      id: `${ask.id}-reply-${index}`,
    })),
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

for (const opening of [
  "offline",
  "synced",
  "connected",
  "refused",
  "refused-after-bound",
] as const) {
  const name = {
    offline:
      "a connection that goes offline before its first sync lets the margin's reads and their refreshes go",
    synced:
      "a connection that syncs keeps the margin's reads together until the document's first wave mounts",
    connected:
      "a connected socket that never syncs releases the margin's reads within the first-sync bound including transport loading",
    refused:
      "a re-admitted connection that never syncs releases the margin's reads by the original load's bound",
    "refused-after-bound":
      "a refusal after the bound releases the margin's reads despite the earlier connection's sync",
  }[opening];
  test(name, async () => {
    jest.useFakeTimers();
    const fake = fakeDocumentRuntime({ text: "The live document" });
    const releaseBuild = fake.holdBuilds();
    const transportReady = Promise.withResolvers<void>();
    const loadTransport = fake.runtime.loadTransport;
    if (opening === "connected") {
      fake.runtime.loadTransport = async () => {
        await transportReady.promise;
        return loadTransport();
      };
    }
    const client = createQueryClient();
    const card: Ask = {
      ...anchoredAsk,
      author: { id: "alice", kind: "user" },
      id: "ask-card",
      options: [{ label: "#q2" }],
    };
    const otherCard: Ask = { ...card, id: "other-card", options: [] };
    const optionAsk: Ask = {
      ...card,
      id: "9a8b7c6d-0000-4000-8000-000000000002",
      options: [],
      question: "Take the blue road?",
    };
    const cardRead = "/api/v1/asks/ask-card";
    const otherRead = "/api/v1/asks/other-card";
    const optionRead = "/api/v1/asks/9a8b7c6d-0000-4000-8000-000000000002";
    const map = {
      document: artifact.id,
      questions: [
        { ask: optionAsk.id, block_id: "q2", reference: `dispatch://CORE-1/ask/${optionAsk.id}` },
      ],
    };
    client.setQueryData(["references", "questions", "ask", card.id], map);
    client.setQueryData(["references", "questions", "artifact", artifact.id], map);
    client.setQueryData(["whoami"], { kind: "user", login: "alice" });
    const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
    let replies = ["First reply on the card."];
    const reads = spyOn(api, "getReferenceReads").mockImplementation(
      async (paths) =>
        ({
          items: paths.map((read) => {
            let body: AskRead;
            if (read === cardRead) {
              body = askRead(card, replies);
            } else if (read === otherRead) {
              body = askRead(otherCard, ["Reply on the other card."]);
            } else if (read === optionRead) {
              body = askRead(optionAsk, []);
            } else {
              throw new Error(`the page read ${read}, which this row does not answer`);
            }
            return { body, read, status: 200 };
          }),
          limit: paths.length,
          offset: 0,
          total: paths.length,
        }) as never
    );
    const started = Date.now();
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <DocumentRuntime.Provider value={fake.runtime}>
            <PageReadTogether page="/issues/CORE-1/spec">
              <MarginProvider>
                <ProofDocument
                  artifact={artifact}
                  highlight={undefined}
                  isClosed={false}
                  onVersionChange={() => {}}
                  owner={{ key: "CORE-1", kind: "issue" }}
                  showDiff={false}
                  user={{ kind: "user", login: "alice" }}
                />
                <MarginReadTogether gathered>
                  <AskCard ask={card} documentLink={false} variant="compact" />
                  <AskCard ask={otherCard} documentLink={false} variant="compact" />
                </MarginReadTogether>
              </MarginProvider>
            </PageReadTogether>
          </DocumentRuntime.Provider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await act(async () =>
        onRealTurns(
          () =>
            client.getQueryState(["ask-thread", card.id])?.fetchStatus === "fetching" &&
            client.getQueryState(["ask-thread", otherCard.id])?.fetchStatus === "fetching" &&
            client.getQueryState(["ask", optionAsk.id])?.fetchStatus === "fetching",
          "the two margin threads and the option's title have subscribed"
        )
      );
      if (opening === "connected") {
        await tick(999);
        expect(Date.now() - started).toBe(1_000);
        expect(fake.connections).toHaveLength(0);
        expect(reads).not.toHaveBeenCalled();
        await act(async () => transportReady.resolve());
      }
      await onRealTurns(
        () => fake.connections.length === 1,
        "the document's transport has connected"
      );
      act(() => fake.status("connecting"));
      await tick(0);
      expect(reads).not.toHaveBeenCalled();

      if (opening === "offline") {
        act(() => fake.status("offline"));
        await tick(0);
      } else if (opening === "connected") {
        act(() => fake.status("connected"));
        await tick(2_498 - (Date.now() - started));
        expect(Date.now() - started).toBe(2_499);
        expect(reads).not.toHaveBeenCalled();
        await tick(1);
      } else {
        await act(async () => {
          fake.status("connected");
          fake.sync();
        });
        await onRealTurns(() => fake.editors.length === 1, "the synced editor is building");
        if (opening !== "refused") {
          await tick(3_000);
          expect(reads).not.toHaveBeenCalled();
        }
        if (opening === "synced") {
          await act(async () => releaseBuild());
          await onRealTurns(
            () => fake.editors[0]?.references !== undefined,
            "the document's first wave has mounted"
          );
          await tick(0);
        } else {
          act(() => fake.refuse());
          await tick(0);
          await onRealTurns(
            () => fake.connections.length === 2,
            "the refused document has been re-admitted"
          );
          act(() => fake.callbacks[1]?.onStatus("connected"));
          if (opening === "refused") {
            await tick(2_498 - (Date.now() - started));
            expect(Date.now() - started).toBe(2_499);
            expect(reads).not.toHaveBeenCalled();
            await tick(1);
          } else {
            await tick(0);
          }
        }
      }
      expect(reads.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
        [cardRead, otherRead, optionRead].sort(),
      ]);
      const firstCard = within(view.getByTestId(`ask-${card.id}`));
      const secondCard = within(view.getByTestId(`ask-${otherCard.id}`));
      await tick(0);
      await onRealTurns(
        () =>
          firstCard.queryByText("First reply on the card.") !== null &&
          secondCard.queryByText("Reply on the other card.") !== null &&
          firstCard.queryByRole("radio", { name: "Take the blue road?" }) !== null,
        "the replies and the option's title are drawn"
      );
      expect(firstCard.getByText("First reply on the card.")).toBeInTheDocument();
      expect(secondCard.getByText("Reply on the other card.")).toBeInTheDocument();
      expect(firstCard.getByRole("radio", { name: "Take the blue road?" })).toBeInTheDocument();

      act(() => fake.status("connecting"));
      replies = [...replies, "Second reply on the card."];
      act(() => {
        void client.invalidateQueries({ exact: true, queryKey: ["ask-thread", card.id] });
      });
      await tick(0);
      await onRealTurns(
        () => firstCard.queryByText("Second reply on the card.") !== null,
        "the margin draws the refresh after reconnect"
      );
      expect(firstCard.getByText("Second reply on the card.")).toBeInTheDocument();
      expect(reads.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
        [cardRead, otherRead, optionRead].sort(),
        [cardRead],
      ]);
    } finally {
      releaseBuild();
      transportReady.resolve();
      view.unmount();
      client.clear();
      await tick(0);
      realClock();
      reads.mockRestore();
      subscribers.mockRestore();
    }
  });
}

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
    act(() => status("offline"));
    expect(within(view.container).queryByText("Reload to edit.")).not.toBeInTheDocument();
    act(() => status("connected"));
    expect(within(view.container).getByText("Reload to edit.")).toBeDefined();
  } finally {
    view.unmount();
  }
});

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

    act(() => rerender({ isClosed: false }));
    expect(editors[0]?.access).toBe("read");
    expect(within(view.container).getByRole("article")).toHaveAttribute("data-read-only", "true");
    expect(closedLine()).not.toBeInTheDocument();
    expect(reloadLine()).toBeInTheDocument();

    for (const step of ["offline", "connecting"] as const) {
      act(() => status(step));
      expect(reloadLine()).not.toBeInTheDocument();
    }
    act(() => status("connected"));
    expect(reloadLine()).not.toBeNull();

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

test("ProofDocument connects with the schema it was built with and reads none from the server", async () => {
  const realFetch = globalThis.fetch;
  const schemaReads: string[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = input.toString();
    if (path.startsWith("/api/v2/schema")) {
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
