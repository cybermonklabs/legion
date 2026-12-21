import { beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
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
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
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
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type { ArtifactText, Ask, AskRead } from "../../api/types";
import { DeletedDocument } from "../artifacts/DeletedDocument";
import { AskCard } from "../inbox/AskCard";
import { MarginProvider } from "../margin/margin-context";
import { anchoredAsk, comment } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { MarginReadTogether, PageReadTogether } from "../refs/reference-reads-together";
import { stoppedWriteNote } from "../writes/keyed-write";
import { pendingNotice } from "./connection";
import { type CreateEditor, createEditor, type EditorHandle } from "./editor";
import { type DocumentToolbar, ProofDocument } from "./ProofDocument";
import { DocumentRuntime } from "./runtime";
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

/** How many rows the browser holds of `artifactId`, in either form, whatever their state. */
async function storedRowCount(artifactId: string): Promise<number> {
  return (await readKeptRows(artifactId, "alice")).length;
}

/** Discards every row of `artifactId`: the process keeps one IndexedDB, where a rerun of this
 *  file would count a row again. */
async function discardAll(artifactId: string): Promise<void> {
  await discardPendingEdits((await readKeptRows(artifactId, "alice")).map((row) => row.key));
}

/** Saves, as client `client` of an earlier page load at count `deleteCount` of the document's
 *  deletes, the edit that types `text` at the end of the live document's paragraph. */
async function saveTyped(
  artifactId: string,
  client: number,
  deleteCount: number | undefined,
  text: string
): Promise<void> {
  const browser = new Y.Doc();
  browser.clientID = client;
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(serverWith("The live document", 100)));
  let update: Uint8Array | undefined;
  browser.on("update", (emitted: Uint8Array) => {
    update = emitted;
  });
  typeInto(browser, text);
  const stored = await openPendingEdits(artifactId, client, deleteCount);
  if (stored === undefined || update === undefined) {
    throw new Error("fake-indexeddb refused to open, or the edit emitted no update");
  }
  await stored.record(update).written;
  stored.close();
}

/** The notice the page's toolbar last reported beside its connection, if it reported one. */
function toolbarNotice(toolbar: { current: DocumentToolbar | undefined }): string | undefined {
  const shown = toolbar.current;
  return shown === undefined ? undefined : pendingNotice(shown.connection, shown.pending);
}

answerTextReadsWithTheSeededText();

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

/** The keys of the page's `localStorage` that hold input a going page kept. */
function keptUnloadKeys(): string[] {
  const keys: string[] = [];
  for (let index = 0; index < window.localStorage.length; index += 1) {
    const key = window.localStorage.key(index);
    if (key?.startsWith(UNLOAD_FALLBACK_PREFIX)) keys.push(key);
  }
  return keys;
}

/** The rows a page of Yjs client `clientId`, signed in as `login`, kept of `artifactId` as it went:
 *  the edit that typed `text` at the end of the live document's paragraph. Written to the page's
 *  `localStorage` as that page wrote them, and a fresh move of them is due, as at the next load. */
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

/** `document`'s deleted page, as a reload of its address draws it, signed in as alice. */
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

// A page that went kept its unsaved input in `localStorage`, where its own IndexedDB write may
// never have committed (`@legion/proof-editor/unload-fallback`). The next page moves that input
// into the store as saved rows before the document's connection opens, so the connection's first
// restore takes it.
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

// The document was deleted while its page went. The reload draws the deleted page, which opens
// no live document; the input the page kept is moved into the store all the same, and the page
// shows it as a kept edit.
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

// The store refuses the kept input at the next load too - the browser's quota, say. The input
// stays in `localStorage` for a later load, and the page shows it as not saved, with its text to
// copy, rather than nowhere.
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

// A browser two people sign in to keeps each one's input as their pages went. The store refuses
// both at the next load, and the page shows as not saved only the input of the login signed in:
// another login's typed text, and its Copy text, stay off this person's page, as that login's
// saved rows do (`readKeptRows`), and its key stays for that login's next load.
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

// The page's `pagehide` is all that keeps, for a browser reload, a navigation or a tab close, the
// input no store has confirmed: a document's page installs it.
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

// A by-id text read that says the document is gone - `404 ARTIFACT_TEXT_NOT_FOUND` from this
// build's server, `404 ARTIFACT_NOT_FOUND` from a server of legion-envoy-v36.7.0 - names a
// document whose rows the page cannot send. The page deletes none of them and shows them where
// the editor was, beside the server's sentence.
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

// A read the server answers `410 ARTIFACT_DELETED` names a document whose rows the page cannot
// send too: whatever count of deletes each row was written at, it is kept and shown. Another
// document's saved edits stay as they were.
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

// The page learns that a document was deleted by drawing its deleted page where its editor was,
// as the issue's and the project's document addresses do (`DeletedDocumentRoute`). The editor
// takes the input its page holds that it has not read yet, and its live document goes with it;
// every saved edit of the document stays, whatever count of deletes it was written at, and the
// page shows them and offers no restore. Input the store refused shows there as not saved.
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
  // The deleted page shows the saved edits to the signed-in login, which the shell reads.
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
    // The switch removes the editor's root in the commit that draws the deleted page, before the
    // editor's teardown, so the editor takes its unread input in that commit; the teardown after
    // it takes what is left, with the root gone.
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

interface HeldTimers {
  /** Each held timer's delay, in the order the page scheduled them. */
  delays: number[];
  /** Runs every held timer. */
  release(): void;
}

/** Holds each timer the page schedules from now until `stop`, rather than running it. */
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

/** The timers a refused socket schedules, held rather than run: `refuse` closes the socket the
 * server refused, and the page decides then, synchronously, when it reads the text again. */
function refuseHoldingTimers(refuse: () => void): HeldTimers {
  const timers = holdTimers();
  try {
    act(() => refuse());
  } finally {
    timers.stop();
  }
  return timers;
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
// connection sends. No saved edit is dropped: the new connection keeps the rows written at a lower
// count than that read answered and sends none of them (`restoreRows`).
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

// Nothing new is shown to the reader: the page reads again as it does after any other refusal,
// and a read that finds the document deleted draws where the editor was what a reload would draw.
// Every saved edit stays: Discard is the only removal.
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
    const { callbacks, connections, editors, sync, view } = renderProofDocument();
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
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

// Each row the page's connection writes records the signed-in login, whose rows alone, with the
// rows of no login, the connection restores and counts, and names the document, so its rows can
// be named once the document is gone.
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

// A socket the server closed - outside the Proof schema (4409), or opened before a delete (4410) -
// tears the editor down. First the editor takes the input its page holds that it has not read
// yet, and the page waits until that input is a saved row: the teardown would lose it.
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
      // The teardown has the editor take what was typed while the save waited, then closes it.
      expect(connections[0]?.savedAsked).toBe(2);
      expect(editors[0]?.saves).toEqual([true, true]);
      expect(editors[0]?.destroyed).toBe(true);
      await waitFor(() => expect(connections).toHaveLength(2));
    } finally {
      view.unmount();
    }
  }
);

// A save that fails still ends in the teardown and the next admission: the page says why, and
// does not stay on a closed socket.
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

// A store that refused the editor's last input - the browser's quota, say - holds none of it: the
// page shows that input as not saved, with its text and Copy text, and keeps showing it beside the
// fresh copy it opens after a 4410 close, which a later connection's answers do not take away.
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

// A clipboard the browser refuses - a page without the permission, a browser whose fallback the
// document blocks - leaves the person with nothing copied. This panel is the one that asks them to
// copy before they reload, so a press that copied nothing says so and prints the text to select by
// hand; the entry and its Copy text stay, and the next press can succeed.
test("Copy text that the browser refuses says so and prints the text, and the rows stay", async () => {
  const user = userEvent.setup();
  // Both routes refuse, as a browser that allows neither does: the clipboard rejects the write and
  // the legacy fallback copies nothing. A row that only rejects the clipboard leaves the fallback
  // free, and would read a copy that went through it as one that failed.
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

// The server refused an update the page sent and closed its socket. The editor takes no edit while
// the pending store parks the refused edits; then the page reads the document again into a new
// connection, at once, and says how many edits were not saved and that they are kept.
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

    // A refusal that dropped edits never backs off: each reads the document again at once.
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

    // The access effect runs for both the close and the reopen; neither can release the freeze,
    // and the reopen must not readmit this refused connection.
    rerender({ isClosed: true });
    rerender({ isClosed: false });
    expect(editable.editable).toBe(false);
    expect(old.readmitted).toBe(0);
    // A late admission of the refused socket cannot release it either.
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

/** An update refusal that settled with `outcome`, with the timers the page schedules as the drop
 *  settles held rather than run. */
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

// A refusal that only trimmed a recovery row changed what the browser will send, so the page reads
// the document again at once without backing off, and reports no dropped edit of the person's.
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
      // Every timer scheduled during the refusal is held; re-admission still opens immediately.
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

// A refusal close that changed nothing - its message named nothing, or the store failed - meets
// the same refusal at the next admission, so the page backs off as from a refused socket. A sync
// does not restart that schedule: each admission restores the same rows and is refused again.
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

// A refusal that changed nothing yet cost an edit: the page backs off, and the notice still names
// the edit, here one only this tab's memory keeps.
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

// A refusal that changed what the page sends and kept its edit only in this tab's memory: the host
// reads the document again at once and passes `keptInTab` into the notice.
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

/** `ask` as its single read answers it (`GET /api/v1/asks/{id}`), with a reply of each of
 *  `replies`' bodies. */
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
    // The map is known, but the option's ask is not: its title read can join the first wave
    // rather than wait for a later wave made by the map's answer.
    const map = {
      document: artifact.id,
      questions: [
        { ask: optionAsk.id, block_id: "q2", reference: `dispatch://CORE-1/ask/${optionAsk.id}` },
      ],
    };
    client.setQueryData(["references", "questions", "ask", card.id], map);
    client.setQueryData(["references", "questions", "artifact", artifact.id], map);
    client.setQueryData(["whoami"], { kind: "user", login: "alice" });
    const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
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
                  user={{ event_head: "0", kind: "user", login: "alice" }}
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
