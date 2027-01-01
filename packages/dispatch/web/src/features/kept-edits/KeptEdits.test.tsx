import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { showUnsavedInput } from "@legion/proof-editor/editing-session";
import { newFormKey, type PendingKey, type RowWriter } from "@legion/proof-editor/pending-rows";
import * as pendingStore from "@legion/proof-editor/pending-store";
import {
  discardPendingEdits,
  listKeptForInbox,
  openPendingEdits,
} from "@legion/proof-editor/pending-store";
import {
  Awareness,
  browserDoc,
  changeOf,
  failEveryTransaction,
  keepInMemory,
  paragraphText,
  savedChangesBy,
  savedOldFormChanges,
  serverWith,
  setAsideInMemory,
  typeInto,
  Y,
} from "@legion/proof-editor/testing";
import type {
  ConnectionCallbacks,
  PendingState,
  RefusalOutcome,
} from "@legion/proof-editor/transport";
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { stubFailedCopy } from "../../__tests__/clipboard";
import { tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, pressHeld } from "../../__tests__/held-press";
import { refusal } from "../../__tests__/kept-page";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { DispatchQueryClient } from "../../api/query-client";
import type { ArtifactText } from "../../api/types";
import { pressArmed } from "../../components/focus-place";
import { PageError } from "../../components/PageError";
import { ConnectionDot } from "../doc/ConnectionDot";
import { DISPATCH_BUSY } from "../doc/DispatchBusy";
import { createEditor } from "../doc/editor";
import { DocumentRuntime, type DocumentRuntimeValue } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { KeptEditsLine, KeptEditsNotFound, KeptEditsPanel, KeptEditsView } from "./KeptEdits";
import { type DocumentAnswer, keptGroups, recordShownDocument } from "./kept-rows";

let next = 0;
function documentId(): string {
  next += 1;
  return `kept-edits-test-${next}-${Math.random().toString(36).slice(2)}`;
}

const written: string[] = [];
afterEach(async () => {
  for (const login of ["alice", "bob"]) {
    const held = (await listKeptForInbox(login)).documents;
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

async function parkAll(artifactId: string, login: string): Promise<void> {
  const store = await openPendingEdits(artifactId, -1, 0, { document: undefined, login });
  if (store === undefined) throw new Error("fake-indexeddb refused to open");
  try {
    const held = (await listKeptForInbox(login)).documents;
    await store.park(
      held.find((document) => document.artifactId === artifactId)?.rows.map((row) => row.key) ?? []
    );
  } finally {
    store.close();
  }
}

interface ScriptedConnection {
  callbacks: ConnectionCallbacks;
  destroyed: boolean;
  doc: Y.Doc;
}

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
        reconnect() {},
        saved: async () => ({ unsaved: [] }),
        unsavedRows: () => [],
      };
    },
  };
  return { connections, runtime };
}

function admitWritable(connection: ScriptedConnection | undefined): void {
  if (connection === undefined) throw new Error("the panel opened no connection");
  act(() => {
    connection.callbacks.onAdmission(false);
    connection.callbacks.onSynced();
  });
}

function renderSignedIn(
  login: string,
  children: ReactNode,
  runtime: DocumentRuntimeValue = scriptedTransport().runtime,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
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
  await waitFor(() => {
    expect(queryClient.getQueryState(["kept-edits", "rows", artifactId, "alice"])?.status).toBe(
      "success"
    );
    expect(queryClient.getQueryState(["kept-edits", "documents", "alice"])?.status).toBe("success");
    expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
  });
  view.unmount();
});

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
    const { queryClient } = renderSignedIn(
      "alice",
      <KeptEditsPanel artifactId={artifactId} />,
      transport.runtime
    );
    const panel = await screen.findByTestId("kept-edits");
    expect(within(panel).queryByRole("button", { name: "Apply to this document" })).toBeNull();
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    expect(transport.connections[0]?.callbacks.deleteCount).toBe(1);
    expect(transport.connections[0]?.callbacks.writer).toEqual(alice);

    admitWritable(transport.connections[0]);
    await user.click(await within(panel).findByRole("button", { name: "Apply to this document" }));

    await waitFor(() => expect(transport.connections).toHaveLength(2));
    expect(transport.connections[0]?.destroyed).toBe(true);
    await waitFor(() => {
      expect(screen.queryByTestId("kept-edits")).toBeNull();
      expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
    });
    const held = (await listKeptForInbox("alice")).documents.find(
      (each) => each.artifactId === artifactId
    );
    expect(held?.rows.map((row) => [row.deletes, row.login, row.parked])).toEqual([
      [1, "alice", false],
    ]);
    expect(held?.rows[0]?.update).toEqual(source?.update);
    expect(held?.rows[0]?.key).not.toEqual(source?.key);

    const waiting: PendingState = { count: 1, kept: 0, readOnly: false, stored: true };
    expect(transport.connections[1]?.destroyed).toBe(false);
    act(() => transport.connections[1]?.callbacks.onPending(waiting));
    expect(transport.connections[1]?.destroyed).toBe(false);
    act(() => transport.connections[1]?.callbacks.onBusy(true));
    expect(screen.getByText(DISPATCH_BUSY)).toHaveAttribute("role", "status");
    const sent: PendingState = { count: 0, kept: 0, readOnly: false, stored: true };
    act(() => transport.connections[1]?.callbacks.onPending(sent));
    await waitFor(() => expect(transport.connections[1]?.destroyed).toBe(true));
    expect(screen.queryByText(DISPATCH_BUSY)).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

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

const APPLY = { name: "Apply to this document" };

test("Apply shows once the document is rebuilt and the window gets the focus while the read from before the rebuild is out", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " typed")], 0);
  const transport = scriptedTransport(server);
  const unloadable = new ApiError(409, {
    code: "DOCUMENT_UNLOADABLE",
    error: "the document's stored history cannot load",
  });
  const old = Promise.withResolvers<ArtifactText>();
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValueOnce(unloadable);
  const { queryClient, view } = renderSignedIn(
    "alice",
    <KeptEditsPanel artifactId={artifactId} />,
    transport.runtime
  );
  try {
    const panel = await screen.findByTestId("kept-edits");
    await within(panel).findByRole("heading", {
      name: "Saved edits of a document this page could not read",
    });
    getArtifactText.mockReturnValueOnce(old.promise);
    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: ["kept-edits", "answer", artifactId] });
    });
    expect(getArtifactText).toHaveBeenCalledTimes(2);
    getArtifactText.mockResolvedValue(live(1));

    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await act(async () => old.reject(unloadable));

    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);
    expect(await within(panel).findByRole("button", APPLY)).toBeVisible();
    expect(getArtifactText).toHaveBeenCalledTimes(3);
  } finally {
    view.unmount();
    getArtifactText.mockRestore();
  }
});

test("Apply comes back by itself after the server closes the panel's connection as rebuilt", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " typed")], 0);
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  const { view } = renderSignedIn(
    "alice",
    <KeptEditsPanel artifactId={artifactId} />,
    transport.runtime
  );
  try {
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);
    await within(panel).findByRole("button", APPLY);

    act(() => transport.connections[0]?.callbacks.onOutsideSchema());

    await waitFor(() => expect(within(panel).queryByRole("button", APPLY)).toBeNull());
    await waitFor(() => expect(transport.connections).toHaveLength(2));
    expect(transport.connections[0]?.destroyed).toBe(true);
    admitWritable(transport.connections[1]);
    expect(await within(panel).findByRole("button", APPLY)).toBeVisible();
  } finally {
    view.unmount();
    getArtifactText.mockRestore();
  }
});

test("a panel whose connection the server keeps refusing stops after a few tries and says so", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " typed")], 0);
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  const { view } = renderSignedIn(
    "alice",
    <KeptEditsPanel artifactId={artifactId} />,
    transport.runtime
  );
  try {
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    const waits: (number | undefined)[] = [];
    const setTimer = window.setTimeout.bind(window);
    const refuse = () => {
      const timer = spyOn(window, "setTimeout").mockImplementation(((
        run: () => void,
        delay?: number
      ) => {
        waits.push(delay);
        return setTimer(run, 0);
      }) as typeof window.setTimeout);
      try {
        act(() => transport.connections.at(-1)?.callbacks.onOutsideSchema());
      } finally {
        timer.mockRestore();
      }
    };
    for (const tries of [2, 3, 4, 5, 6]) {
      refuse();
      await waitFor(() => expect(transport.connections).toHaveLength(tries));
    }
    refuse();
    expect(waits.filter((wait) => wait !== undefined && wait >= 1_000)).toEqual([
      1_000, 2_000, 4_000, 8_000,
    ]);
    expect(await within(panel).findByText(/could not be opened/)).toBeVisible();
    await afterFrameAndTasks();
    expect(transport.connections).toHaveLength(6);
  } finally {
    view.unmount();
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

const MAY_HOLD_ALL =
  "This entry may hold the whole text of the document as it was. Copy only what is missing here.";
const NOT_SAVED =
  "This edit is not saved. Only this tab holds it, and closing or reloading the tab loses it.";
const STORAGE_FAILED =
  "This browser's storage cannot be read now, so edits stored there may be missing from this list.";

function wholeCopy(): Uint8Array {
  const recovered = browserDoc(8201, serverWith("shared", 100));
  typeInto(recovered, " recovered");
  return Y.encodeStateAsUpdate(recovered);
}

test.each(["that the browser stores", "that only this tab holds while the storage fails"] as const)(
  "a whole copy of another history %s shows its text, what it may hold and Discard, and never offers Apply",
  async (place) => {
    const artifactId = documentId();
    written.push(artifactId);
    const inTab = place === "that only this tab holds while the storage fails";
    let failing: { mockRestore(): void } | undefined;
    if (inTab) {
      quietConsoleError();
      setAsideInMemory(artifactId, wholeCopy(), 0, alice);
      failing = failEveryTransaction();
    } else {
      const store = await openPendingEdits(artifactId, 8201, 0, alice);
      if (store === undefined) throw new Error("fake-indexeddb refused to open");
      await store.replace({ add: [{ kind: "recovery", update: wholeCopy() }], park: [] });
      await store.park([newFormKey(artifactId, 8201, 1)]);
      store.close();
    }
    const transport = scriptedTransport(serverWith("shared", 200));
    const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(0));
    try {
      renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
      const panel = await screen.findByTestId("kept-edits");
      const shows = () => {
        const entry = within(panel).getByTestId("kept-edit");
        expect(entry).toHaveTextContent("Position unknown: “shared recovered”");
        expect(within(entry).getByTestId("kept-edit-changes").textContent).toBe(MAY_HOLD_ALL);
        expect(within(entry).queryAllByText(NOT_SAVED)).toHaveLength(inTab ? 1 : 0);
        expect(within(entry).queryAllByText(/^Edits saved /)).toHaveLength(inTab ? 0 : 1);
        expect(within(panel).queryAllByText(STORAGE_FAILED)).toHaveLength(inTab ? 1 : 0);
        expect(within(entry).getByRole("button", { name: "Discard" })).not.toBeNull();
        expect(within(entry).queryByRole("button", { name: "Apply to this document" })).toBeNull();
      };
      shows();
      await waitFor(() => expect(transport.connections).toHaveLength(1));
      admitWritable(transport.connections[0]);
      shows();
    } finally {
      getArtifactText.mockRestore();
      failing?.mockRestore();
    }
  }
);

test("a refused edit and a whole copy of one client, which only this tab holds, are two entries, and each goes at its own Discard while the storage still fails", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  written.push(artifactId);
  quietConsoleError();
  const refused = changeOf(browserDoc(8201, serverWith("shared", 100)), (doc) =>
    typeInto(doc, " refused")
  );
  await keepInMemory(
    artifactId,
    [
      { key: newFormKey(artifactId, 8201, 1), unwritten: true, update: refused },
      {
        key: newFormKey(artifactId, 8201, 2),
        kind: "recovery",
        unwritten: true,
        update: wholeCopy(),
      },
    ],
    0,
    alice
  );
  const failing = failEveryTransaction();
  try {
    const { queryClient } = renderSignedIn(
      "alice",
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    );
    const panel = await screen.findByTestId("kept-edits");
    const [first, second, ...others] = within(panel).getAllByTestId("kept-edit");
    if (first === undefined || second === undefined) throw new Error("two entries");
    expect(others).toHaveLength(0);
    expect(first).toHaveTextContent("Position unknown: “ refused”");
    expect(within(first).getByTestId("kept-edit-changes").textContent).toBe(hedged("inserts text"));
    expect(second).toHaveTextContent("Position unknown: “shared recovered”");
    expect(within(second).getByTestId("kept-edit-changes").textContent).toBe(MAY_HOLD_ALL);

    await user.click(within(first).getByRole("button", { name: "Discard" }));
    await waitFor(() => {
      expect(first).not.toBeInTheDocument();
      expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
    });
    expect(within(panel).getAllByTestId("kept-edit")).toEqual([second]);

    await user.click(within(second).getByRole("button", { name: "Discard" }));
    await waitFor(() => {
      expect(screen.queryByTestId("kept-edits")).toBeNull();
      expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
    });
  } finally {
    failing.mockRestore();
  }
  expect((await listKeptForInbox("alice")).documents.map((each) => each.artifactId)).not.toContain(
    artifactId
  );
});

test("a panel says both that Dispatch is busy and that stored edits may be missing", async () => {
  const artifactId = documentId();
  written.push(artifactId);
  quietConsoleError();
  const server = serverWith("shared", 100);
  const update = changeOf(browserDoc(8301, server), (doc) => typeInto(doc, " typed"));
  await keepInMemory(
    artifactId,
    [{ key: newFormKey(artifactId, 8301, 1), unwritten: true, update }],
    0,
    alice
  );
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  const failing = failEveryTransaction();
  try {
    renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />, transport.runtime);
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));

    act(() => transport.connections[0]?.callbacks.onBusy(true));

    expect(within(panel).getByText(DISPATCH_BUSY)).toBeVisible();
    expect(within(panel).getByText(STORAGE_FAILED)).toBeVisible();
  } finally {
    failing.mockRestore();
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
      await waitFor(() => expect(apply.getAttribute("aria-disabled")).toBeNull());
    } finally {
      random.mockRestore();
    }

    const held = (await listKeptForInbox("alice")).documents.find(
      (each) => each.artifactId === artifactId
    );
    expect(held?.rows.map((row) => row.key)).toContainEqual(source?.key);
    expect(transport.connections).toHaveLength(1);
  } finally {
    getArtifactText.mockRestore();
  }
});

test("Apply is held while its write is out, keeps the focus, and takes no second press", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " typed")], 0);
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  const writing = Promise.withResolvers<void>();
  let writes = 0;
  const applyKeptRows = spyOn(pendingStore, "applyKeptRows").mockImplementation(async () => {
    writes += 1;
    await writing.promise;
  });

  try {
    const { queryClient } = renderSignedIn(
      "alice",
      <KeptEditsPanel artifactId={artifactId} />,
      transport.runtime
    );
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);
    const apply = await within(panel).findByRole("button", { name: "Apply to this document" });

    await pressHeld(user, apply, { name: "Apply to this document", sent: () => writes });
    expect(apply).toHaveAttribute("aria-busy", "true");

    await act(async () => {
      writing.resolve();
      await writing.promise;
    });
    await waitFor(() => expect(transport.connections).toHaveLength(2));
    await waitFor(() => {
      expect(
        within(panel)
          .queryByRole("button", { name: "Apply to this document" })
          ?.getAttribute("aria-disabled") ?? null
      ).toBeNull();
      expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
    });
  } finally {
    writing.resolve();
    applyKeptRows.mockRestore();
    getArtifactText.mockRestore();
  }
});

test("Apply hands the focus to Discard, and on when the rows are read again more than a minute later", async () => {
  const artifactId = documentId();
  const server = serverWith("shared", 100);
  await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " typed")], 0);
  const transport = scriptedTransport(server);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  const applyKeptRows = spyOn(pendingStore, "applyKeptRows").mockImplementation((keys) =>
    discardPendingEdits(keys)
  );
  const getArtifact = spyOn(api, "getArtifact").mockRejectedValue(
    new ApiError(404, { error: "not found" })
  );
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, view } = renderSignedIn(
    "alice",
    <main>
      <KeptEditsPanel artifactId={artifactId} />
    </main>,
    transport.runtime,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  try {
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(transport.connections).toHaveLength(1));
    admitWritable(transport.connections[0]);
    const apply = await within(panel).findByRole("button", { name: "Apply to this document" });
    act(() => apply.focus());
    await pauseRead(queryClient, ["kept-edits", "rows", artifactId, "alice"]);
    jest.useFakeTimers();
    await userOnFakeClock().keyboard("{Enter}");
    await tick(90_000, 5_000);
    jest.useRealTimers();
    expect(applyKeptRows).toHaveBeenCalledTimes(1);
    expect(apply).not.toBeInTheDocument();
    const discard = within(panel).getByRole("button", { name: "Discard" });
    expect(discard).toHaveFocus();

    resumeReads();
    await waitFor(() => expect(discard).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(screen.getByRole("main")).toHaveFocus();
  } finally {
    jest.useRealTimers();
    resumeReads();
    view.unmount();
    queryClient.clear();
    stopFixup();
    applyKeptRows.mockRestore();
    getArtifactText.mockRestore();
    getArtifact.mockRestore();
  }
});

test.each([
  ["Discard", "Discarding…", "discardPendingEdits"],
  ["Apply to this document", "Applying…", "applyKeptRows"],
] as const)(
  "%s says %s, keeps the focus and takes no second press while the browser's database takes more than a minute, then hands the focus on",
  async (name, busy, change) => {
    const artifactId = documentId();
    const server = serverWith("shared", 100);
    await saveChanges(artifactId, alice, server, [(browser) => typeInto(browser, " typed")], 0);
    const transport = scriptedTransport(server);
    const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
    const getArtifact = spyOn(api, "getArtifact").mockRejectedValue(
      new ApiError(404, { error: "not found" })
    );
    const removeRows = discardPendingEdits;
    const slow = Promise.withResolvers<void>();
    const changeRows = spyOn(pendingStore, change).mockImplementation(
      async (keys: Parameters<typeof removeRows>[0]) => {
        await slow.promise;
        await removeRows(keys);
      }
    );
    const stopFixup = emulateChromiumFocusFixup();
    const { queryClient, view } = renderSignedIn(
      "alice",
      <main>
        <KeptEditsPanel artifactId={artifactId} />
      </main>,
      transport.runtime,
      new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
    );
    try {
      const panel = await screen.findByTestId("kept-edits");
      await waitFor(() => expect(transport.connections).toHaveLength(1));
      admitWritable(transport.connections[0]);
      const control = await within(panel).findByRole("button", { name });
      act(() => control.focus());
      jest.useFakeTimers();
      const user = userOnFakeClock();
      await user.keyboard("{Enter}");
      await tick(1_000);
      await user.keyboard("{Enter}");
      await tick(90_000, 5_000);
      jest.useRealTimers();
      expect(changeRows).toHaveBeenCalledTimes(1);
      expect(control).toHaveFocus();
      expect(control).toHaveAccessibleName(busy);

      slow.resolve();
      await waitFor(() => expect(screen.queryByTestId("kept-edits")).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expect(screen.getByRole("main")).toHaveFocus();
    } finally {
      jest.useRealTimers();
      slow.resolve();
      view.unmount();
      queryClient.clear();
      stopFixup();
      changeRows.mockRestore();
      getArtifactText.mockRestore();
      getArtifact.mockRestore();
    }
  }
);

test("Discard removes that entry's rows and no other row", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  await save(artifactId, alice, [" first"]);
  await save(artifactId, alice, [" second"]);

  const { queryClient } = renderSignedIn(
    "alice",
    <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
  );

  const panel = await screen.findByTestId("kept-edits");
  await waitFor(() => expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(2));
  const first = within(panel)
    .getAllByTestId("kept-edit")
    .find((entry) => entry.textContent?.includes("“ first”"));
  await user.click(within(first as HTMLElement).getByRole("button", { name: "Discard" }));

  await waitFor(() => {
    expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(1);
    expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
  });
  expect(within(panel).getByTestId("kept-edit").textContent).toContain("“ second”");
  const held = (await listKeptForInbox("alice")).documents.find(
    (each) => each.artifactId === artifactId
  );
  expect(held?.rows).toHaveLength(1);
});

test("where the storage fails after a Discard, the document's list says that stored edits may be missing", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  await save(artifactId, alice, [" first"]);
  await save(artifactId, alice, [" second"]);
  quietConsoleError();
  let failing: { mockRestore(): void } | undefined;
  const discardRows = pendingStore.discardPendingEdits;
  const discarding = spyOn(pendingStore, "discardPendingEdits").mockImplementation(async (keys) => {
    await discardRows(keys);
    failing = failEveryTransaction();
  });
  try {
    renderSignedIn(
      "alice",
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    );
    const panel = await screen.findByTestId("kept-edits");
    const [first] = await within(panel).findAllByRole("button", { name: "Discard" });
    await user.click(first as HTMLElement);

    expect(await screen.findByText(STORAGE_FAILED)).toBeVisible();
  } finally {
    discarding.mockRestore();
    failing?.mockRestore();
  }
  const held = (await listKeptForInbox("alice")).documents.find(
    (each) => each.artifactId === artifactId
  );
  expect(held?.rows).toHaveLength(1);
});

test("Discard takes its row away and hands the focus on while the network is away", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" stays"]);
  await save(artifactId, alice, [" goes"]);
  const getArtifact = spyOn(api, "getArtifact").mockRejectedValue(
    new ApiError(404, { error: "not found" })
  );
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, view } = renderSignedIn(
    "alice",
    <main>
      <KeptEditsPanel artifactId={artifactId} />
    </main>
  );
  try {
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(2));
    const [stays, discard] = within(panel).getAllByRole("button", { name: "Discard" });
    if (discard === undefined) throw new Error("no second entry offers Discard");
    act(() => discard.focus());
    act(() => onlineManager.setOnline(false));
    await userEvent.setup().keyboard("{Enter}");
    await waitFor(() => expect(discard).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(1);
    expect(stays).toHaveFocus();
  } finally {
    act(() => onlineManager.setOnline(true));
    view.unmount();
    queryClient.clear();
    stopFixup();
    getArtifactText.mockRestore();
    getArtifact.mockRestore();
  }
});

test("Discard is held while its write is out, keeps the focus, and takes no second press", async () => {
  const user = userEvent.setup();
  const artifactId = documentId();
  await save(artifactId, alice, [" typed"]);
  const writing = Promise.withResolvers<void>();
  const discardRows = pendingStore.discardPendingEdits;
  let writes = 0;
  const discardPending = spyOn(pendingStore, "discardPendingEdits").mockImplementation(
    async (keys) => {
      writes += 1;
      await writing.promise;
      await discardRows(keys);
    }
  );

  try {
    const { queryClient } = renderSignedIn(
      "alice",
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    );
    const panel = await screen.findByTestId("kept-edits");
    const discard = within(panel).getByRole("button", { name: "Discard" });

    await pressHeld(user, discard, { name: "Discard", sent: () => writes });
    expect(discard).toHaveAttribute("aria-busy", "true");
    expect(discard).toHaveAccessibleName("Discarding…");

    await act(async () => {
      writing.resolve();
      await writing.promise;
    });
    await waitFor(() => {
      expect(screen.queryByTestId("kept-edits")).toBeNull();
      expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
    });
    expect(writes).toBe(1);
  } finally {
    writing.resolve();
    discardPending.mockRestore();
  }
});

test("Discard takes its entry away and hands the focus on at once, while its rows are read again over a read paused for more than a minute", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" first"]);
  await save(artifactId, alice, [" second"]);
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, view } = renderSignedIn(
    "alice",
    <main>
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    </main>,
    undefined,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  try {
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(2));
    const [stays, discard] = within(panel).getAllByRole("button", { name: "Discard" });
    if (discard === undefined) throw new Error("no second entry offers Discard");
    act(() => discard.focus());
    await pauseRead(queryClient, ["kept-edits", "rows", artifactId, "alice"]);
    jest.useFakeTimers();
    await userOnFakeClock().keyboard("{Enter}");
    await tick(90_000, 5_000);
    jest.useRealTimers();
    expect(discard).not.toBeInTheDocument();
    expect(
      queryClient.getQueryState(["kept-edits", "rows", artifactId, "alice"])?.fetchStatus
    ).toBe("paused");
    await afterFrameAndTasks();
    expect(stays).toHaveFocus();

    resumeReads();
    await waitFor(() =>
      expect(
        queryClient.getQueryState(["kept-edits", "rows", artifactId, "alice"])?.fetchStatus
      ).toBe("idle")
    );
    await afterFrameAndTasks();
    expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(1);
    expect(stays).toHaveFocus();
  } finally {
    jest.useRealTimers();
    resumeReads();
    view.unmount();
    queryClient.clear();
    stopFixup();
  }
});

function PageWithKeptEdits({
  artifactId,
  read,
}: {
  readonly artifactId: string;
  readonly read: () => Promise<string>;
}): ReactNode {
  const page = usePageRead(["page"], useQuery({ queryFn: read, queryKey: ["page"] }));
  if (page.replaced) return <PageError message="Could not load this page." reads={[page]} />;
  return (
    <main>
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    </main>
  );
}

test("a page that Dispatch refuses once a Discard is over takes no focus, since a Discard sends Dispatch nothing", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" first"]);
  await save(artifactId, alice, [" second"]);
  const read = jest.fn(async () => "the page");
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, view } = renderSignedIn(
    "alice",
    <PageWithKeptEdits artifactId={artifactId} read={read} />,
    undefined,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  try {
    const panel = await screen.findByTestId("kept-edits");
    await waitFor(() => expect(within(panel).getAllByTestId("kept-edit")).toHaveLength(2));
    const [stays, discard] = within(panel).getAllByRole("button", { name: "Discard" });
    if (discard === undefined) throw new Error("no second entry offers Discard");
    act(() => discard.focus());
    await userEvent.setup().keyboard("{Enter}");
    await waitFor(() => expect(discard).not.toBeInTheDocument());
    await waitFor(() => expect(pressArmed()).toBe(false));
    expect(stays).toHaveFocus();

    read.mockRejectedValue(refusal());
    await act(() => queryClient.refetchQueries({ queryKey: ["page"] }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(focusedName(retry, "Retry")).toBe("BODY");
  } finally {
    view.unmount();
    queryClient.clear();
    stopFixup();
  }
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

    const said = within(within(panel).getByTestId("kept-edit")).getByRole("status");
    await waitFor(() => expect(said).toHaveTextContent("Copied"));
    await waitFor(() => expect(said.textContent).toBe(""), { timeout: 4_000 });
  } finally {
    writeText.mockRestore();
  }
});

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
  const aliceRows = (await listKeptForInbox("alice")).documents.find(
    (each) => each.artifactId === artifactId
  );
  expect(aliceRows?.rows.filter((row) => row.login === "alice")).toHaveLength(1);
});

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

test("while the storage fails, the list names each document this tab keeps an edit of and says that others may be missing", async () => {
  const artifactId = documentId();
  written.push(artifactId);
  quietConsoleError();
  setAsideInMemory(artifactId, wholeCopy(), 0, alice);
  const failing = failEveryTransaction();
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(0));
  try {
    renderSignedIn("alice", <KeptEditsView artifactId={undefined} waitingReadOnly={false} />);

    expect((await screen.findByRole("link", { name: "Notes" })).getAttribute("href")).toBe(
      `/unsent-edits/${artifactId}`
    );
    expect(screen.getByText(STORAGE_FAILED)).not.toBeNull();
  } finally {
    getArtifactText.mockRestore();
    failing.mockRestore();
  }
});

test.each([
  ["fails", failEveryTransaction],
  [
    "cannot be opened",
    () =>
      spyOn(indexedDB, "open").mockImplementation(() => {
        throw new DOMException("this test refuses it", "SecurityError");
      }),
  ],
])(
  "while the storage %s and this tab keeps no edit, the list says so and loads no more",
  async (_how, fail) => {
    await save(documentId(), alice, [" stored"], 0);
    quietConsoleError();
    const failing = fail();
    try {
      renderSignedIn("alice", <KeptEditsView artifactId={undefined} waitingReadOnly={false} />);

      await screen.findByText(STORAGE_FAILED);
      expect(screen.queryByText("Loading unsent edits…")).toBeNull();
      expect(screen.queryByText("No unsent edits are kept in this browser.")).toBeNull();
    } finally {
      failing.mockRestore();
    }
  }
);

test.each([
  ["the list of documents", "listKeptForInbox", () => screen.findByRole("link", { name: "Notes" })],
  ["a document's list", "listKeptRows", () => screen.findByTestId("kept-edit")],
] as const)(
  "%s that fails for another reason than the storage says so, and its Retry stays, held, until it is read",
  async (_which, read, loaded) => {
    const user = userEvent.setup();
    const artifactId = documentId();
    await save(artifactId, alice, [" gone"]);
    const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
      new ApiError(404, { code: "ARTIFACT_TEXT_NOT_FOUND", error: "removed" })
    );
    const again = Promise.withResolvers<never>();
    const listing = spyOn(pendingStore, read)
      .mockRejectedValueOnce(new Error("this test refuses the list"))
      .mockReturnValueOnce(again.promise);
    try {
      renderSignedIn(
        "alice",
        <KeptEditsView
          artifactId={read === "listKeptRows" ? artifactId : undefined}
          waitingReadOnly={false}
        />,
        undefined,
        new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
      );

      await screen.findByText("Could not load the unsent edits.");
      expect(screen.queryByText(STORAGE_FAILED)).toBeNull();
      expect(screen.queryByText("No unsent edits are kept in this browser.")).toBeNull();
      const retry = screen.getByRole("button", { name: "Retry" });
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry).toHaveTextContent("Retrying…"));
      expect(retry).toHaveAttribute("aria-disabled", "true");
      expect(retry).toHaveFocus();
      again.reject(new Error("this test refuses the list again"));
      await waitFor(() => expect(retry).toHaveTextContent(/^Retry$/u));
      expect(retry).toHaveFocus();
      await user.keyboard("{Enter}");
      expect(await loaded()).toBeVisible();
      expect(screen.queryByText("Could not load the unsent edits.")).toBeNull();
    } finally {
      listing.mockRestore();
      getArtifactText.mockRestore();
    }
  }
);

test("while the storage fails, a list with no document to name does not say that no edit is kept", async () => {
  const artifactId = documentId();
  written.push(artifactId);
  quietConsoleError();
  setAsideInMemory(artifactId, wholeCopy(), 0, { document: undefined, login: undefined });
  const failing = failEveryTransaction();
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "not read in this row" })
  );
  try {
    renderSignedIn("alice", <KeptEditsView artifactId={undefined} waitingReadOnly={false} />);

    expect(await screen.findByText(STORAGE_FAILED)).not.toBeNull();
    expect(screen.queryByText("No unsent edits are kept in this browser.")).toBeNull();
  } finally {
    getArtifactText.mockRestore();
    failing.mockRestore();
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
    kind: undefined,
    login: overrides.login,
    parked: overrides.parked ?? false,
    seq: overrides.seq ?? 1,
    tabOnly: false,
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

  const own = row({ login: "alice", seq: 2 });
  expect(
    keptGroups([...rows, own], { kind: "unknown" }, false).map((group) => [
      group.reason,
      group.rows.map((each) => each.seq),
    ])
  ).toEqual([["unread", [2]]]);
});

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
    const held = (await listKeptForInbox("alice")).documents.find(
      (each) => each.artifactId === artifactId
    );
    expect(held?.rows).toHaveLength(2);
  } finally {
    getArtifactText.mockRestore();
  }
});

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
    const held = (await listKeptForInbox("alice")).documents.find(
      (each) => each.artifactId === artifactId
    );
    expect(held?.rows).toHaveLength(1);
  } finally {
    refusing.mockRestore();
  }
});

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

    getArtifactText.mockImplementation(() => new Promise(() => {}));
    drawn("bob");
    await waitFor(() => expect(getArtifactText).toHaveBeenCalledTimes(2));
    expect(screen.queryByTestId("kept-edits")).toBeNull();
  } finally {
    getArtifactText.mockRestore();
    getArtifact.mockRestore();
  }
});
