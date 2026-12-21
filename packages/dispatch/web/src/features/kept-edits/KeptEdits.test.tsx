/**
 * The view of the edits this browser keeps and cannot send (`KeptEdits.tsx`): the panel of one
 * document's kept rows under the heading of the state they wait in, each client's run of rows one
 * entry that says what it changes, with Copy text, Apply to this document and Discard; the Inbox's
 * line, shown while any document's kept rows wait; the line a document's connection dot shows; and
 * a document address's not-found branch, with the input no store holds of the document it showed.
 * Rows are real rows of the pending-edit store, written as a page writes them, over the web app's
 * fake IndexedDB; a document's connection is one a row admits and syncs itself.
 */

import { afterEach, expect, spyOn, test } from "bun:test";
import { showUnsavedInput } from "@legion/proof-editor/editing-session";
import type { PendingKey, RowWriter } from "@legion/proof-editor/pending-rows";
import * as pendingStore from "@legion/proof-editor/pending-store";
import {
  discardPendingEdits,
  listKeptDocuments,
  openPendingEdits,
} from "@legion/proof-editor/pending-store";
import {
  Awareness,
  paragraphText,
  savedChangesBy,
  savedOldFormChanges,
  serverWith,
  typeInto,
  Y,
} from "@legion/proof-editor/testing";
import type {
  ConnectionCallbacks,
  PendingState,
  RefusalOutcome,
} from "@legion/proof-editor/transport";
import * as transport from "@legion/proof-editor/transport";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { stubFailedCopy } from "../../__tests__/clipboard";
import { pressHeld } from "../../__tests__/held-press";
import { ApiError, api } from "../../api/client";
import type { ArtifactText } from "../../api/types";
import { ConnectionDot } from "../doc/ConnectionDot";
import { createEditor } from "../doc/editor";
import { DocumentRuntime, type DocumentRuntimeValue } from "../doc/runtime";
import { KeptEditsLine, KeptEditsNotFound, KeptEditsPanel, KeptEditsView } from "./KeptEdits";
import { type DocumentAnswer, keptGroups, recordShownDocument } from "./kept-rows";

let next = 0;
/** A document id of this row's own: the process keeps one IndexedDB for every row. */
function documentId(): string {
  next += 1;
  return `kept-edits-test-${next}-${Math.random().toString(36).slice(2)}`;
}

const written: string[] = [];
afterEach(async () => {
  for (const login of ["alice", "bob"]) {
    const held = await listKeptDocuments(login);
    await discardPendingEdits(
      held
        .filter((document) => written.includes(document.artifactId))
        .flatMap((document) => document.rows.map((row) => row.key))
    );
  }
  written.splice(0);
});

const notes = { issue: "CORE-1", name: "Notes", slug: "notes-md" };
const alice: RowWriter = { document: notes, login: "alice" };
const bob: RowWriter = { document: notes, login: "bob" };

/** Saves, as one page load of `writer` at count `deletes` that applied `server`, one row for each
 *  of `changes`. */
async function saveChanges(
  artifactId: string,
  writer: RowWriter,
  server: Y.Doc,
  changes: readonly ((browser: Y.Doc) => void)[],
  deletes?: number
): Promise<{ key: PendingKey; update: Uint8Array }[]> {
  written.push(artifactId);
  return savedChangesBy(deletes, writer, artifactId, server, ...changes);
}

/** Saves, as one page load of `writer` at count `deletes`, one row typing each of `texts`. */
async function save(
  artifactId: string,
  writer: RowWriter,
  texts: readonly string[],
  deletes?: number
): Promise<void> {
  await saveChanges(
    artifactId,
    writer,
    serverWith("shared", 100),
    texts.map((text) => (browser: Y.Doc) => typeInto(browser, text)),
    deletes
  );
}

/** Parks every row `artifactId` holds for `login`, as a writable restore marks rows that park. */
async function parkAll(artifactId: string, login: string): Promise<void> {
  const store = await openPendingEdits(artifactId, -1, 0, { document: undefined, login });
  if (store === undefined) throw new Error("fake-indexeddb refused to open");
  try {
    const held = await listKeptDocuments(login);
    await store.park(
      held.find((document) => document.artifactId === artifactId)?.rows.map((row) => row.key) ?? []
    );
  } finally {
    store.close();
  }
}

/** A connection of the document runtime below, as the row that drives it sees it. */
interface ScriptedConnection {
  callbacks: ConnectionCallbacks;
  destroyed: boolean;
  doc: Y.Doc;
}

/** A document runtime whose connections the row drives: each connect is recorded with its
 *  callbacks and a document holding what `seed` holds, and none admits or syncs by itself. */
function scriptedTransport(seed?: Y.Doc): {
  connections: ScriptedConnection[];
  runtime: DocumentRuntimeValue;
} {
  const connections: ScriptedConnection[] = [];
  const runtime: DocumentRuntimeValue = {
    createEditor,
    loadTransport: async () => (_artifactId, callbacks) => {
      const doc = new Y.Doc();
      if (seed !== undefined) {
        Y.applyUpdate(doc, Y.encodeStateAsUpdate(seed));
      }
      const connection: ScriptedConnection = { callbacks, destroyed: false, doc };
      connections.push(connection);
      return {
        awareness: new Awareness(doc),
        destroy() {
          connection.destroyed = true;
        },
        doc,
        onUnsavedChanged: () => () => {},
        readmit() {},
        saved: async () => ({ unsaved: [] }),
        unsavedRows: () => [],
      };
    },
  };
  return { connections, runtime };
}

/** Admits `connection` writable and has its first sync complete, as the server answers a page. */
function admitWritable(connection: ScriptedConnection | undefined): void {
  if (connection === undefined) throw new Error("the panel opened no connection");
  act(() => {
    connection.callbacks.onAdmission(false);
    connection.callbacks.onSynced();
  });
}

/** `children` under a router, a document runtime and a query client whose sign-in read answers
 *  `login`. The runtime's connections connect nowhere unless a row drives them. `redraw` draws
 *  other children in the same tree. */
function renderSignedIn(
  login: string,
  children: ReactNode,
  runtime: DocumentRuntimeValue = scriptedTransport().runtime
) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  const tree = (drawn: ReactNode) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={runtime}>{drawn}</DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(children));
  return { queryClient, redraw: (drawn: ReactNode) => view.rerender(tree(drawn)), view };
}

const live = (deleteCount: number): ArtifactText => ({
  delete_count: deleteCount,
  markdown: "shared",
  token: "sha256:shared",
  unsettled: false,
  version: 1,
});

// Rows of v36.7.0's form name no document, so the panel asks Dispatch for a live document's name.
// A document Dispatch will not name, here because the read fails, settles that query with no
// name: TanStack Query 5 counts a query function that answers undefined as a failure, so the
// query answers null.
test("the name query of a live document Dispatch will not name settles with no name rather than failing", async () => {
  const artifactId = documentId();
  written.push(artifactId);
  await savedOldFormChanges(artifactId, serverWith("shared", 100), (browser) =>
    typeInto(browser, " an old tab typed")
  );
  const getArtifact = spyOn(api, "getArtifact").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "the read failed" })
  );
  try {
    const { queryClient, view } = renderSignedIn(
      "alice",
      <KeptEditsPanel answer={{ deleteCount: 0, kind: "live" }} artifactId={artifactId} />
    );
    const key = ["kept-edits", "name", artifactId];
    // The panel draws nothing for this document, so the row waits on the queries themselves: every
    // query of the panel has settled once none fetches and the name query has been asked.
    await waitFor(() => {
      expect(getArtifact).toHaveBeenCalled();
      expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
    });
    // TanStack tells the panel of a settled query on a later task, after the wait above has
    // returned, and that would reach the panel outside act. Unmounted before the next await, the
    // panel hears nothing more; the cache keeps the answers read below.
    view.unmount();
    expect(queryClient.getQueryState(key)?.status).toBe("success");
    expect(queryClient.getQueryData(key)).toBeNull();
  } finally {
    getArtifact.mockRestore();
  }
});

test("a removed document's panel shows each client's run of rows as one entry of text whose place is unknown", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" check the", " floor first"]);

  renderSignedIn("alice", <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />);

  const panel = await screen.findByTestId("kept-edits");
  expect(within(panel).getByRole("heading", { name: "This document was removed" })).not.toBeNull();
  expect(within(panel).getByText("Notes")).not.toBeNull();
  const [entry, ...others] = within(panel).getAllByTestId("kept-edit");
  expect(others).toHaveLength(0);
  expect(entry?.textContent).toContain("Position unknown: “ check the floor first”");
  expect(within(entry as HTMLElement).getByRole("button", { name: "Copy text" })).not.toBeNull();
  expect(within(entry as HTMLElement).getByRole("button", { name: "Discard" })).not.toBeNull();
  expect(
    within(entry as HTMLElement).queryByRole("button", { name: "Apply to this document" })
  ).toBeNull();
});

// A document address whose document is gone draws, for the document this tab had open there, the
// input no store holds, as the document's page and the deleted-document page do: input the store
// refused is held only by the page, so the address must not hide it.
test("a document address's not-found branch shows the input of the document this tab had open there as not saved", async () => {
  const artifactId = documentId();
  const owner = { issue: "CORE-1" };
  const slug = `${artifactId}-md`;
  recordShownDocument(owner, slug, artifactId);
  showUnsavedInput(artifactId, [{ from: 1, text: "typed as the document went", to: 1 }]);

  const { queryClient, view } = renderSignedIn(
    "alice",
    <KeptEditsNotFound owner={owner} slug={slug} />
  );

  const unsaved = await screen.findByRole("region", { name: "Edits not saved" });
  expect(within(unsaved).getByText("typed as the document went")).not.toBeNull();
  expect(within(unsaved).getByRole("button", { name: "Copy text" })).not.toBeNull();
  // The panel and the Inbox's line read the store, which holds no row of this document: the row
  // ends once their reads have settled, and unmounts before TanStack tells them so on a later task.
  await waitFor(() => {
    expect(queryClient.getQueryState(["kept-edits", "rows", artifactId, "alice"])?.status).toBe(
      "success"
    );
    expect(queryClient.getQueryState(["kept-edits", "documents", "alice"])?.status).toBe("success");
    expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
  });
  view.unmount();
});

// One entry typed text, one only deleted text and one only changed formatting: each says what
// it changes, and only the one that typed text has text to copy. With no document to read them
// in, each entry says it reads its saved edits alone; this Dispatch restores no document, so it
// promises no restore.
const hedged = (what: string) =>
  `As far as its saved edits show, this entry ${what}. The exact effect shows only against the live document.`;

test.each(["deleted", "removed"] as const)(
  "each entry of a %s document says what it changes, hedged, and only an entry that inserted text offers Copy text",
  async (kind) => {
    const artifactId = documentId();
    const server = serverWith("shared text", 100);
    await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " inserted")]);
    await saveChanges(artifactId, alice, server, [
      (browser) => paragraphText(browser).delete("shared".length, " text".length),
    ]);
    await saveChanges(artifactId, alice, server, [
      (browser) => paragraphText(browser).format(0, "shared".length, { bold: true }),
    ]);

    renderSignedIn("alice", <KeptEditsPanel answer={{ kind }} artifactId={artifactId} />);

    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(3));
    const entries = within(panel)
      .getAllByTestId("kept-edit")
      .map((entry) => ({
        changes: within(entry).getByTestId("kept-edit-changes").textContent,
        copies: within(entry).queryByRole("button", { name: "Copy text" }) !== null,
        text: entry.textContent?.includes("Position unknown: “ inserted”"),
      }));
    expect(
      entries.sort((left, right) => (left.changes ?? "").localeCompare(right.changes ?? ""))
    ).toEqual([
      { changes: hedged("changes formatting"), copies: false, text: false },
      { changes: hedged("deletes text"), copies: false, text: false },
      { changes: hedged("inserts text"), copies: true, text: true },
    ]);
  }
);

// Rows typed before the document's delete apply to the live document after a restore: the panel
// reads the entry from the document itself, so it says what it changes without the hedge.
test("an entry that applies to the live document says what it changes without the hedge", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " typed")], 0);
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));

  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    expect(within(panel).getByTestId("kept-edit-changes").textContent).toBe(hedged("inserts text"));
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);

    await waitFor(() =>
      expect(within(panel).getByTestId("kept-edit-changes").textContent).toBe(
        "This entry inserts text."
      )
    );
    expect(within(panel).getByTestId("kept-edit").textContent).toContain(
      "Position unknown: “ typed”"
    );
  } finally {
    getArtifactText.mockRestore();
  }
});

// After a restore the document holds again what rows typed before its delete were typed against:
// they apply to it without parking, and Apply saves them again as rows at the current count, which
// the panel's connection, opened again, restores and sends. The source rows go in the transaction
// that stores the new ones, and the connection stays open until no row waits to be sent.
test("an entry that applies to the current document offers Apply, which saves its rows again at the current count and sends them", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  const [source] = await saveChanges(
    artifactId,
    alice,
    server,
    [(browser) => typeInto(browser, " before the delete")],
    0
  );
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));

  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    expect(within(panel).queryByRole("button", { name: "Apply to this document" })).toBeNull();
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    expect(transport.connections[0]?.callbacks.deleteCount).toBe(1);
    expect(transport.connections[0]?.callbacks.writer).toEqual(alice);

    admitWritable(transport.connections[0]);
    await user.click(await within(panel).findByRole("button", { name: "Apply to this document" }));

    await waitFor(() => expect(transport.connections).toHaveLength(2));
    expect(transport.connections[0]?.destroyed).toBe(true);
    const held = (await listKeptDocuments("alice")).find((each) => each.artifactId === artifactId);
    expect(held?.rows.map((row) => [row.deletes, row.login, row.parked])).toEqual([
      [1, "alice", false],
    ]);
    expect(held?.rows[0]?.update).toEqual(source?.update);
    expect(held?.rows[0]?.key).not.toEqual(source?.key);
    await waitFor(() => expect(screen.queryByTestId("kept-edits")).toBeNull());

    // The applied rows wait to be sent: the connection stays open while any does, and closes once
    // none waits.
    const waiting: PendingState = { count: 1, kept: 0, readOnly: false, stored: true };
    expect(transport.connections[1]?.destroyed).toBe(false);
    act(() => transport.connections[1]?.callbacks.onPending(waiting));
    expect(transport.connections[1]?.destroyed).toBe(false);
    const sent: PendingState = { count: 0, kept: 0, readOnly: false, stored: true };
    act(() => transport.connections[1]?.callbacks.onPending(sent));
    await waitFor(() => expect(transport.connections[1]?.destroyed).toBe(true));
  } finally {
    getArtifactText.mockRestore();
  }
});

// The document the panel opens to apply rows to is loaded lazily, and a browser that is offline,
// or a deployment that replaced the chunk, fails that load. The rows are the person's either way:
// the panel keeps them, with their text to copy and Discard, says the document could not be
// opened, and offers Apply once it can.
test("a document the panel cannot open leaves the rows, their text and Discard, and says so", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(
    artifactId,
    alice,
    server,
    [(browser) => typeInto(browser, " before the delete")],
    0
  );
  const refusing: DocumentRuntimeValue = {
    createEditor,
    loadTransport: () => Promise.reject(new Error("the chunk could not be downloaded")),
  };
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  const logged = quietConsoleError();

  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, refusing);

    const panel = await screen.findByTestId("kept-edits");
    // Each entry has a copy status of its own, so the panel's own notice is named by its words.
    await waitFor(() =>
      expect(within(panel).getByText(/could not be opened/)).toHaveAttribute("role", "status")
    );
    expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(1);
    expect(within(panel).getByRole("button", { name: "Copy text" })).not.toBeNull();
    expect(within(panel).getByRole("button", { name: "Discard" })).not.toBeNull();
    expect(
      within(panel).queryByRole("button", { name: "Apply to this document" }),
      "no Apply while the document cannot be opened"
    ).toBeNull();
    expect(
      logged.mock.calls.map(([said]) => said),
      "the load failure is logged"
    ).toContain("Could not open the document to apply kept edits to it");
  } finally {
    getArtifactText.mockRestore();
    logged.mockRestore();
  }
});

// The server stored the row's edit and its receipt never reached the page; a restore brings it
// back. The entry says so, and offers neither Copy text, which would paste the text twice, nor
// Apply, which would add nothing.
test("an entry whose edits the live document already holds says so, with no Copy text and no Apply", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  const [stored] = await saveChanges(
    artifactId,
    alice,
    server,
    [(browser) => typeInto(browser, " stored before the delete")],
    0
  );
  if (stored === undefined) throw new Error("one row");
  const restored = new Y.Doc();
  Y.applyUpdate(restored, Y.encodeStateAsUpdate(server));
  Y.applyUpdate(restored, stored.update);
  const transport = scriptedTransport(restored);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));

  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);

    await waitFor(() =>
      expect(within(panel).getByTestId("kept-edit-changes").textContent).toBe(
        "The document already holds every edit of this entry."
      )
    );
    expect(within(panel).queryByRole("button", { name: "Copy text" })).toBeNull();
    expect(within(panel).queryByRole("button", { name: "Apply to this document" })).toBeNull();
    expect(within(panel).getByRole("button", { name: "Discard" })).not.toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

// Other people's edits reach the live document while the panel shows it: here one brings the very
// text the entry typed, as another tab that stored it would. The panel reads its entries again, so
// the entry says the document holds it, and Apply goes.
test("when a remote edit makes the live document hold an entry's edits, the entry says so and offers no Apply", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  const [typed] = await saveChanges(
    artifactId,
    alice,
    server,
    [(browser) => typeInto(browser, " typed before the delete")],
    0
  );
  if (typed === undefined) throw new Error("one row");
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));

  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);
    await within(panel).findByRole("button", { name: "Apply to this document" });
    expect(within(panel).getByTestId("kept-edit-changes").textContent).toBe(
      "This entry inserts text."
    );

    const doc = transport.connections[0]?.doc;
    if (doc === undefined) throw new Error("no connection");
    act(() => Y.applyUpdate(doc, typed.update, "remote"));

    await waitFor(() =>
      expect(within(panel).getByTestId("kept-edit-changes").textContent).toBe(
        "The document already holds every edit of this entry."
      )
    );
    expect(within(panel).queryByRole("button", { name: "Apply to this document" })).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

// The server refused an update the panel's connection sent - a row Apply saved again can carry
// one - and closed its socket: the panel offers no Apply on that connection from then on, and once
// the store has parked the refused rows (the outcome `onUpdateRefused` hands it) it reads the rows
// again.
test("a panel whose connection the server closes for a refused update offers no Apply and reads the rows again once the drop commits", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(
    artifactId,
    alice,
    server,
    [(browser) => typeInto(browser, " typed before the delete")],
    0
  );
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);
    await within(panel).findByRole("button", { name: "Apply to this document" });
    const dropped = Promise.withResolvers<RefusalOutcome>();

    act(() => transport.connections[0]?.callbacks.onUpdateRefused(dropped.promise));

    await waitFor(() =>
      expect(within(panel).queryByRole("button", { name: "Apply to this document" })).toBeNull()
    );
    // Model the store's drop before reporting its completion to the panel. The parked heading
    // can only render after the panel's refetch has finished, not merely when its read starts.
    await parkAll(artifactId, "alice");
    const parkedHeading = { name: "Saved edits that no longer fit this document" };
    expect(within(panel).queryByRole("heading", parkedHeading)).toBeNull();
    await act(async () => {
      dropped.resolve({ changed: true, dropped: 1, kept: 1, keptInTab: 0 });
      await dropped.promise;
    });
    await within(panel).findByRole("heading", parkedHeading);
    expect(within(panel).queryByRole("button", { name: "Apply to this document" })).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

test("an entry typed against a history the current document lacks offers no Apply", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" typed elsewhere"], 0);
  const transport = scriptedTransport(serverWith("shared", 200));
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));

  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);

    expect(within(panel).getByTestId("kept-edit").textContent).toContain("“ typed elsewhere”");
    expect(within(panel).queryByRole("button", { name: "Apply to this document" })).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

test("a read-only admission of the current document offers no Apply", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " typed")], 0);
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));

  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    act(() => {
      transport.connections[0]?.callbacks.onAdmission(true);
      transport.connections[0]?.callbacks.onSynced();
    });

    expect(within(panel).queryByRole("button", { name: "Apply to this document" })).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

// The store refuses a new row here because a row already holds the key the new client draws: the
// transaction aborts, the source row stays, and the entry says that it was not applied.
test("an Apply the store refuses keeps the entry's rows and says so", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  const [source] = await saveChanges(
    artifactId,
    alice,
    server,
    [(browser) => typeInto(browser, " typed")],
    0
  );
  const taken = await openPendingEdits(artifactId, 4242, 1, alice);
  if (taken === undefined) throw new Error("fake-indexeddb refused to open");
  await taken.record(new Uint8Array([0, 0])).written;
  taken.close();
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);
    const apply = await within(panel).findByRole("button", { name: "Apply to this document" });
    const random = spyOn(crypto, "getRandomValues").mockImplementation(<T,>(array: T): T => {
      (array as unknown as Uint32Array).fill(4242);
      return array;
    });
    try {
      await user.click(apply);
      expect((await within(panel).findByRole("alert")).textContent).toBe(
        "These edits could not be applied."
      );
      // The refusal ends Apply's hold, and Apply takes a press again: the hold's last render
      // (`useHeldThroughAnswer`) can come a task after the alert's, so the row waits for it
      // rather than let it land outside `act`.
      await waitFor(() => expect(apply.getAttribute("aria-disabled")).toBeNull());
    } finally {
      random.mockRestore();
    }

    const held = (await listKeptDocuments("alice")).find((each) => each.artifactId === artifactId);
    expect(held?.rows.map((row) => row.key)).toContainEqual(source?.key);
    expect(transport.connections).toHaveLength(1);
  } finally {
    getArtifactText.mockRestore();
  }
});

// Apply starts a write, and a control whose write is out is held, never disabled: a disabled
// control drops the reader's focus to the page's body (`packages/dispatch/ARCHITECTURE.md:44`).
test("Apply is held while its write is out, keeps the focus, and takes no second press", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " typed")], 0);
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  // The write is held out, so the row can read the control while it is still out.
  const writing = Promise.withResolvers<void>();
  let writes = 0;
  const applyKeptRows = spyOn(pendingStore, "applyKeptRows").mockImplementation(async () => {
    writes += 1;
    await writing.promise;
  });

  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);
    const apply = await within(panel).findByRole("button", { name: "Apply to this document" });

    await pressHeld(user, apply, { name: "Apply to this document", sent: () => writes });

    // The write answers: the panel opens the document afresh for the rows it now holds.
    await act(async () => {
      writing.resolve();
      await writing.promise;
    });
    await waitFor(() => expect(transport.connections).toHaveLength(2));
    // The hold releases a commit after the write answers: useHeldThroughAnswer's effect cleanup
    // sets `answering` false once `pending` turns false. Wait for it so that update lands inside
    // act and not as this row ends. Apply may be gone by then (its rows now hold the document), so
    // a fresh query that finds it re-enabled or finds it gone both pass; the held element's own
    // aria-disabled would stay "true" on a detached node and never settle.
    await waitFor(() =>
      expect(
        within(panel)
          .queryByRole("button", { name: "Apply to this document" })
          ?.getAttribute("aria-disabled") ?? null
      ).toBeNull()
    );
  } finally {
    writing.resolve();
    applyKeptRows.mockRestore();
    getArtifactText.mockRestore();
  }
});

test("Discard removes that entry's rows and no other row", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  await save(artifactId, alice, [" first"]);
  await save(artifactId, alice, [" second"]);

  renderSignedIn("alice", <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />);

  const panel = await screen.findByTestId("kept-edits");
  await waitFor(() => expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(2));
  const first = within(panel)
    .getAllByTestId("kept-edit")
    .find((entry) => entry.textContent?.includes("“ first”"));
  await user.click(within(first as HTMLElement).getByRole("button", { name: "Discard" }));

  await waitFor(() => expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(1));
  expect(within(panel).getByTestId("kept-edit").textContent).toContain("“ second”");
  const held = (await listKeptDocuments("alice")).find((each) => each.artifactId === artifactId);
  expect(held?.rows).toHaveLength(1);
});

test("Copy text puts the entry's text on the clipboard", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  await save(artifactId, alice, [" copy me"]);
  const copied: string[] = [];
  const writeText = spyOn(navigator.clipboard, "writeText").mockImplementation(async (text) => {
    copied.push(text);
  });

  try {
    renderSignedIn(
      "alice",
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    );
    const panel = await screen.findByTestId("kept-edits");
    await user.click(within(panel).getByRole("button", { name: "Copy text" }));
    await waitFor(() => expect(copied).toEqual([" copy me"]));

    // The entry says it copied, and says it for 1.5 s: the row waits that out, so the clearing
    // lands here and not in a row after this one.
    const said = within(within(panel).getByTestId("kept-edit")).getByRole("status");
    await waitFor(() => expect(said).toHaveTextContent("Copied"));
    await waitFor(() => expect(said.textContent).toBe(""), { timeout: 4_000 });
  } finally {
    writeText.mockRestore();
  }
});

// This panel asks a person to copy text no store holds before they discard it, so a press that
// copied nothing must not read as one that did.
test("Copy text says so when the browser copied nothing, and leaves the text on the page", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  await save(artifactId, alice, [" copy me"]);
  const restoreCopy = stubFailedCopy();

  try {
    renderSignedIn(
      "alice",
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    );
    const panel = await screen.findByTestId("kept-edits");
    await user.click(within(panel).getByRole("button", { name: "Copy text" }));

    const entry = within(panel).getByTestId("kept-edit");
    await waitFor(() =>
      expect(within(entry).getByRole("status")).toHaveTextContent("could not be copied")
    );
    expect(entry.textContent, "the text to copy by hand stays").toContain("“ copy me”");
    expect(
      within(entry).getByRole("button", { name: "Copy text" }),
      "a second press can still succeed"
    ).not.toBeNull();
  } finally {
    restoreCopy();
  }
});

// A kept row is the typing of the login that made it: another login is shown none of it, and the
// row stays stored. A row with no login, which a tab of legion-envoy-v36.7.0 writes, shows to
// whoever is signed in.
test("the panel shows a login's own rows and rows with no login, and none of another login's, which stay", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" alice typed"]);
  written.push(artifactId);
  await savedOldFormChanges(artifactId, serverWith("shared", 100), (browser) =>
    typeInto(browser, " an old tab typed")
  );
  await save(artifactId, bob, [" bob typed"]);

  renderSignedIn("bob", <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />);

  const panel = await screen.findByTestId("kept-edits");
  await waitFor(() => expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(2));
  expect(panel.textContent).toContain("“ an old tab typed”");
  expect(panel.textContent).toContain("“ bob typed”");
  expect(panel.textContent).not.toContain("alice typed");
  const aliceRows = (await listKeptDocuments("alice")).find(
    (each) => each.artifactId === artifactId
  );
  expect(aliceRows?.rows.filter((row) => row.login === "alice")).toHaveLength(1);
});

// A live document shows the rows that wait for a reason of their own under that reason's
// heading: rows stamped below its count of deletes and rows that park. A row that waits only
// because the document is read-only shows only where the read-only notice asks for them.
test("a live document's panel shows rows saved before its last delete and rows that park, under their headings", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" before the delete"], 0);
  const parked = documentId();
  await save(parked, alice, [" no longer fits"], 1);
  await parkAll(parked, "alice");
  const waiting = documentId();
  await save(waiting, alice, [" waits"], 1);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));

  try {
    renderSignedIn(
      "alice",
      <>
        <div data-testid="below">
          <KeptEditsPanel artifactId={artifactId} />
        </div>
        <div data-testid="parked">
          <KeptEditsPanel artifactId={parked} />
        </div>
        <div data-testid="waiting">
          <KeptEditsPanel artifactId={waiting} />
        </div>
        <div data-testid="read-only">
          <KeptEditsPanel artifactId={waiting} waitingReadOnly />
        </div>
      </>
    );
    expect(
      await within(screen.getByTestId("below")).findByRole("heading", {
        name: "Saved before this document's last delete",
      })
    ).not.toBeNull();
    expect(
      await within(screen.getByTestId("parked")).findByRole("heading", {
        name: "Saved edits that no longer fit this document",
      })
    ).not.toBeNull();
    expect(
      await within(screen.getByTestId("read-only")).findByRole("heading", {
        name: "Saved edits waiting while this document is read-only. Some may already be stored in Dispatch.",
      })
    ).not.toBeNull();
    expect(within(screen.getByTestId("waiting")).queryByTestId("kept-edits")).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

// The Inbox's line is shown while any document holds rows the page cannot send, for the signed-in
// login, and not for rows that wait only on a read-only document or for another login's rows.
test("the Inbox line shows while a document's kept rows wait, and not for another login's rows", async () => {
  const removed = documentId();
  await save(removed, alice, [" gone"]);
  const getArtifactText = spyOn(api, "getArtifactText").mockImplementation(async (id: string) => {
    if (id === removed) {
      throw new ApiError(404, { code: "ARTIFACT_TEXT_NOT_FOUND", error: "removed" });
    }
    return live(0);
  });

  try {
    const forAlice = renderSignedIn("alice", <KeptEditsLine />);
    const line = await screen.findByTestId("kept-edits-line");
    expect(line.textContent).toBe("Unsent edits that could not be sent");
    expect(line.getAttribute("href")).toBe("/unsent-edits");
    forAlice.view.unmount();

    const forBob = renderSignedIn(
      "bob",
      <>
        <KeptEditsLine />
        <KeptEditsView artifactId={undefined} waitingReadOnly={false} />
      </>
    );
    await screen.findByText("No unsent edits are kept in this browser.");
    expect(screen.queryByTestId("kept-edits-line")).toBeNull();
    forBob.view.unmount();
  } finally {
    getArtifactText.mockRestore();
  }
});

test("the Inbox line is not shown for rows that wait only on a document that is still there", async () => {
  const waiting = documentId();
  await save(waiting, alice, [" waits"], 0);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(0));

  try {
    renderSignedIn(
      "alice",
      <>
        <KeptEditsLine />
        <KeptEditsView artifactId={undefined} waitingReadOnly={false} />
      </>
    );
    await screen.findByText("No unsent edits are kept in this browser.");
    expect(screen.queryByTestId("kept-edits-line")).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

test("a document's connection dot links to its kept rows, and its read-only notice opens the rows that wait, each beside its status region", () => {
  const kept = renderSignedIn(
    "alice",
    <ConnectionDot
      artifactId="doc-1"
      connection="connected"
      pending={{ count: 0, kept: 2, readOnly: false, stored: true }}
    />
  );
  expect(screen.getByTestId("kept-edits-link").getAttribute("href")).toBe("/unsent-edits/doc-1");
  // The status region announces the reading alone; the link a reader follows sits beside it.
  expect(screen.getByRole("status").textContent).toBe("connected");
  kept.view.unmount();

  const readOnly = renderSignedIn(
    "alice",
    <ConnectionDot
      artifactId="doc-1"
      connection="connected"
      pending={{ count: 2, kept: 0, readOnly: true, stored: true }}
    />
  );
  const notice = screen.getByRole("link", {
    name: "2 edits saved in this browser can't be sent: this document is read-only.",
  });
  expect(notice.getAttribute("href")).toBe("/unsent-edits/doc-1?waiting=read-only");
  expect(screen.getByRole("status").contains(notice)).toBe(false);
  expect(screen.queryByTestId("kept-edits-link")).toBeNull();
  readOnly.view.unmount();
});

test("keptGroups keeps every row of a removed or deleted document, and of a read that said nothing only the signed-in login's own", () => {
  const row = (
    overrides: Partial<{ deletes: number; parked: boolean; login: string; seq: number }>
  ) => ({
    at: 1,
    clientId: 1,
    deletes: overrides.deletes,
    document: undefined,
    key: ["\u0001doc", 1, overrides.seq ?? 1] as [string, number, number],
    login: overrides.login,
    parked: overrides.parked ?? false,
    seq: overrides.seq ?? 1,
    update: new Uint8Array(),
  });
  const rows = [row({ deletes: 0 }), row({ parked: true }), row({ deletes: 2 })];
  const reasons = (answer: DocumentAnswer, readOnly = false) =>
    keptGroups(rows, answer, readOnly).map((group) => [group.reason, group.rows.length]);

  expect(reasons({ kind: "removed" })).toEqual([["removed", 3]]);
  expect(reasons({ kind: "deleted" })).toEqual([["deleted", 3]]);
  expect(reasons({ kind: "unknown" })).toEqual([]);
  expect(reasons({ deleteCount: 2, kind: "live" })).toEqual([
    ["before-delete", 1],
    ["parked", 1],
  ]);
  expect(reasons({ deleteCount: 2, kind: "live" }, true)).toEqual([
    ["before-delete", 1],
    ["parked", 1],
    ["read-only", 1],
  ]);

  // A row that names a login is the signed-in person's own typing (the store shows no other
  // login's): it shows whatever the read answered. A row that names none waits for a read that
  // succeeds or answers 410.
  const own = row({ login: "alice", seq: 2 });
  expect(
    keptGroups([...rows, own], { kind: "unknown" }, false).map((group) => [
      group.reason,
      group.rows.map((each) => each.seq),
    ])
  ).toEqual([["unread", [2]]]);
});

// The signed-in person's own typing shows to them whatever the read of its document answers: a
// refused read, here a token that no longer covers the document's project, still shows alice's
// row. A row that names no login, which a tab of v36.7.0 wrote, waits for a read that succeeds or
// answers 410, and stays hidden, and stored.
test("a refused read of the document still shows the signed-in person's own rows, and hides a row that names no login", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" alice typed"]);
  await savedOldFormChanges(artifactId, serverWith("shared", 100), (browser) =>
    typeInto(browser, " an old tab typed")
  );
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(403, { code: "PROJECT_SCOPE", error: "this token does not cover project CORE" })
  );

  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />);

    const panel = await screen.findByTestId("kept-edits");
    expect(
      within(panel).getByRole("heading", {
        name: "Saved edits of a document this page could not read",
      })
    ).not.toBeNull();
    await waitFor(() => expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(1));
    expect(panel.textContent).toContain("“ alice typed”");
    expect(panel.textContent).not.toContain("an old tab typed");
    const held = (await listKeptDocuments("alice")).find((each) => each.artifactId === artifactId);
    expect(held?.rows).toHaveLength(2);
  } finally {
    getArtifactText.mockRestore();
  }
});

// The panel reads its entries' text from their rows' Yjs updates, once for a set of rows and an
// answer. A host draws it with a new answer object on each render of its own (the document's page
// writes `{ kind: "removed" }` inline), which says the same: the text is not read again for it.
test("a new answer object that says the same reads no entry's text again", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" typed once"]);
  const keptEntries = spyOn(transport, "keptEntries");
  try {
    const { redraw } = renderSignedIn(
      "alice",
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    );
    await screen.findByTestId("kept-edits");
    const read = keptEntries.mock.calls.length;
    expect(read).toBeGreaterThan(0);
    for (let render = 0; render < 3; render += 1) {
      redraw(<KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />);
    }
    await screen.findByTestId("kept-edits");
    expect(keptEntries.mock.calls.length).toBe(read);
  } finally {
    keptEntries.mockRestore();
  }
});

// A Discard the browser's store refuses - its quota, a private window closing - removes nothing:
// the entry says so and stays, so the person can copy the text or try again.
test("a Discard the browser refuses says so, and the entry stays", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  await save(artifactId, alice, [" still here"]);
  const refusing = spyOn(pendingStore, "discardPendingEdits").mockRejectedValue(
    new DOMException("The quota has been exceeded.", "QuotaExceededError")
  );
  try {
    renderSignedIn(
      "alice",
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    );
    const panel = await screen.findByTestId("kept-edits");
    await user.click(within(panel).getByRole("button", { name: "Discard" }));

    expect((await within(panel).findByRole("alert")).textContent).toContain(
      "These edits are still here: the browser refused to discard them."
    );
    expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(1);
    const held = (await listKeptDocuments("alice")).find((each) => each.artifactId === artifactId);
    expect(held?.rows).toHaveLength(1);
  } finally {
    refusing.mockRestore();
  }
});

// What a read of a document answered is that reader's: another login's read of the same document
// can answer otherwise (a project they may not read). So a panel of bob's, with his read still
// out, draws nothing from the answer alice's read left in the same page's cache.
test("a panel of another login draws nothing from the first login's answer while its own read is out", async () => {
  const artifactId = documentId();
  written.push(artifactId);
  await savedOldFormChanges(artifactId, serverWith("shared", 100), (browser) =>
    typeInto(browser, " typed before the delete")
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  const getArtifact = spyOn(api, "getArtifact").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "not named in this row" })
  );
  const drawn = (login: string) =>
    render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <KeptEditsPanel artifactId={artifactId} login={login} />
        </QueryClientProvider>
      </MemoryRouter>
    );
  try {
    const forAlice = drawn("alice");
    expect(
      await screen.findByRole("heading", { name: "Saved before this document's last delete" })
    ).not.toBeNull();
    forAlice.unmount();

    // Bob's read never answers in this row.
    getArtifactText.mockImplementation(() => new Promise(() => {}));
    drawn("bob");
    await waitFor(() => expect(getArtifactText).toHaveBeenCalledTimes(2));
    expect(screen.queryByTestId("kept-edits")).toBeNull();
  } finally {
    getArtifactText.mockRestore();
    getArtifact.mockRestore();
  }
});
