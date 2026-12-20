/**
 * The view of the edits this browser keeps and cannot send (`KeptEdits.tsx`): the panel of one
 * document's kept rows under the heading of the state they wait in, each client's run of rows one
 * entry with Copy text and Discard; the list of their documents; the Inbox's line, shown while any
 * document's kept rows wait; and the line and the fill of a document's connection dot. Rows are
 * real rows of the pending-edit store, written as a page writes them, over the web app's fake
 * IndexedDB.
 */

import { afterEach, expect, spyOn, test } from "bun:test";
import * as pendingStore from "@legion/proof-editor/pending-store";
import {
  discardPendingEdits,
  keepInMemory,
  listKeptDocuments,
  newFormKey,
  openPendingEdits,
  type RowWriter,
} from "@legion/proof-editor/pending-store";
import {
  savedChangesBy,
  savedOldFormChanges,
  serverWith,
  typeInto,
  Y,
} from "@legion/proof-editor/testing";
import * as transport from "@legion/proof-editor/transport";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { ApiError, api } from "../../api/client";
import type { ArtifactText } from "../../api/types";
import {
  connectionDotConnected,
  connectionDotConnecting,
  pageWaitingBg,
} from "../../theme/classes";
import { pageSegmentDoneBg } from "../../theme/shell-classes";
import { ConnectionDot } from "../doc/ConnectionDot";
import { NoTooltips } from "../issue-page/NoTooltips";
import { KeptEditsLine, KeptEditsPanel, KeptEditsView } from "./KeptEdits";
import { type DocumentAnswer, keptEditsPath, keptGroups } from "./kept-rows";

let next = 0;
/** A document id of this row's own: the process keeps one IndexedDB for every row. */
function documentId(): string {
  next += 1;
  return `kept-edits-test-${next}-${Math.random().toString(36).slice(2)}`;
}

const written: string[] = [];
afterEach(async () => {
  for (const login of ["alice", "bob"]) {
    const { documents } = await listKeptDocuments(login);
    await discardPendingEdits(
      documents
        .filter((document) => written.includes(document.artifactId))
        .flatMap((document) => document.rows.map((row) => row.key))
    );
  }
  written.splice(0);
});

const notes = { issue: "CORE-1", name: "Notes", slug: "notes-md" };
const alice: RowWriter = { document: notes, login: "alice" };
const bob: RowWriter = { document: notes, login: "bob" };

/** Saves, as one page load of `writer` at count `deletes`, one row typing each of `texts`. */
async function save(
  artifactId: string,
  writer: RowWriter,
  texts: readonly string[],
  deletes?: number
): Promise<void> {
  written.push(artifactId);
  await savedChangesBy(
    deletes,
    writer,
    artifactId,
    serverWith("shared", 100),
    ...texts.map((text) => (browser: Y.Doc) => typeInto(browser, text))
  );
}

/** Parks every row `artifactId` holds for `login`, as a writable restore marks rows that park. */
async function parkAll(artifactId: string, login: string): Promise<void> {
  const store = await openPendingEdits(artifactId, -1, 0, { document: undefined, login });
  if (store === undefined) throw new Error("fake-indexeddb refused to open");
  try {
    const { documents } = await listKeptDocuments(login);
    await store.park(
      documents
        .find((document) => document.artifactId === artifactId)
        ?.rows.map((row) => row.key) ?? []
    );
  } finally {
    store.close();
  }
}

/** `children` under a router and a query client whose sign-in read answers `login`. */
function renderSignedIn(login: string, children: ReactNode) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, view };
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
  const held = (await listKeptDocuments("alice")).documents.find(
    (each) => each.artifactId === artifactId
  );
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
  } finally {
    writeText.mockRestore();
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
  const aliceRows = (await listKeptDocuments("alice")).documents.find(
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

    const forBob = renderSignedIn("bob", <KeptEditsLine />);
    await waitFor(() =>
      expect(forBob.queryClient.getQueryState(["kept-edits", "documents", "bob"])?.status).toBe(
        "success"
      )
    );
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
    const { queryClient } = renderSignedIn("alice", <KeptEditsLine />);
    await waitFor(() =>
      expect(queryClient.getQueryState(["kept-edits", "documents", "alice"])?.status).toBe(
        "success"
      )
    );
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

test("a connected document's dot draws the healthy fill only while no notice or kept edits' line stands beside it", () => {
  const surfaces = [
    {
      healthy: connectionDotConnected,
      warning: connectionDotConnecting,
      wrap: (node: ReactNode) => node,
    },
    {
      healthy: pageSegmentDoneBg,
      warning: pageWaitingBg,
      wrap: (node: ReactNode) => <NoTooltips>{node}</NoTooltips>,
    },
  ];
  const cases: [string, transport.PendingState | undefined, "healthy" | "warning"][] = [
    ["nothing pending", undefined, "healthy"],
    ["the kept edits' line", { count: 0, kept: 2, readOnly: false, stored: true }, "warning"],
    ["a read-only notice", { count: 2, kept: 0, readOnly: true, stored: true }, "warning"],
    [
      "edits that will not survive a reload",
      { count: 0, kept: 0, readOnly: false, stored: false },
      "warning",
    ],
  ];
  for (const { healthy, warning, wrap } of surfaces) {
    for (const [what, pending, fill] of cases) {
      const { view } = renderSignedIn(
        "alice",
        wrap(<ConnectionDot artifactId="doc-1" connection="connected" pending={pending} />)
      );
      const classes = screen.getByRole("status").firstElementChild?.className.split(" ") ?? [];
      expect({
        healthy: classes.includes(healthy),
        warning: classes.includes(warning),
        what,
      }).toEqual({
        healthy: fill === "healthy",
        warning: fill === "warning",
        what,
      });
      view.unmount();
    }
  }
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
    const held = (await listKeptDocuments("alice")).documents.find(
      (each) => each.artifactId === artifactId
    );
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
    const { queryClient, view } = renderSignedIn(
      "alice",
      <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
    );
    await screen.findByTestId("kept-edits");
    const read = keptEntries.mock.calls.length;
    expect(read).toBeGreaterThan(0);
    for (let render = 0; render < 3; render += 1) {
      view.rerender(
        <MemoryRouter>
          <QueryClientProvider client={queryClient}>
            <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
          </QueryClientProvider>
        </MemoryRouter>
      );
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
    const held = (await listKeptDocuments("alice")).documents.find(
      (each) => each.artifactId === artifactId
    );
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

/** Keeps in this tab's memory, as a refusal keeps an edit whose write failed, one row of
 *  `writer`'s typing `text` in document `artifactId`. */
async function keepInTab(artifactId: string, writer: RowWriter, text: string): Promise<void> {
  written.push(artifactId);
  const doc = new Y.Doc();
  typeInto(doc, text);
  await keepInMemory(
    artifactId,
    [
      {
        key: newFormKey(artifactId, doc.clientID, 1),
        mayBeStored: false,
        update: Y.encodeStateAsUpdate(doc),
      },
    ],
    0,
    writer
  );
}

/** Makes IndexedDB refuse every read from here on, after it opens, as a backing store that fails
 *  does; answers the spy, whose `mockRestore` lets reads through again. */
function failingReads() {
  return spyOn(IDBObjectStore.prototype, "getAll").mockImplementation(() => {
    throw new DOMException("The backing store failed.", "UnknownError");
  });
}

/** `artifactId`'s panel, of a removed document, beside the list of documents, signed in as
 *  `login`. */
function renderPanelAndList(login: string, artifactId: string) {
  return renderSignedIn(
    login,
    <>
      <div data-testid="panel">
        <KeptEditsPanel answer={{ kind: "removed" }} artifactId={artifactId} />
      </div>
      <div data-testid="list">
        <KeptEditsView artifactId={undefined} waitingReadOnly={false} />
      </div>
    </>
  );
}

/** The link the list draws to `artifactId`'s panel, or null. */
function listedLink(artifactId: string): Element | null {
  return screen.getByTestId("list").querySelector(`a[href="${keptEditsPath(artifactId)}"]`);
}

const removed = new ApiError(404, { code: "ARTIFACT_TEXT_NOT_FOUND", error: "removed" });

// The panel and the list in each state of their read of the kept rows: still out, rows, no rows,
// and a read IndexedDB refused once it opened, with and without rows this tab keeps in memory.
test("while the read of the kept rows is out, the panel draws nothing and the list says it is loading", async () => {
  const artifactId = documentId();
  const reading = spyOn(pendingStore, "readKeptRows").mockImplementation(
    () => new Promise(() => {})
  );
  const listing = spyOn(pendingStore, "listKeptDocuments").mockImplementation(
    () => new Promise(() => {})
  );
  try {
    renderPanelAndList("alice", artifactId);
    await waitFor(() => {
      expect(reading).toHaveBeenCalled();
      expect(listing).toHaveBeenCalled();
    });

    expect(within(screen.getByTestId("list")).getByText("Loading unsent edits…")).not.toBeNull();
    expect(within(screen.getByTestId("panel")).queryByTestId("kept-edits")).toBeNull();
  } finally {
    reading.mockRestore();
    listing.mockRestore();
  }
});

test("a read of the kept rows draws them in the panel and their document in the list, with no alert", async () => {
  const artifactId = documentId();
  await save(artifactId, alice, [" stored"]);
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(removed);
  try {
    renderPanelAndList("alice", artifactId);

    const panel = await within(screen.getByTestId("panel")).findByTestId("kept-edits");
    await waitFor(() =>
      expect(within(panel).getByTestId("kept-edit").textContent).toContain("“ stored”")
    );
    await waitFor(() => expect(listedLink(artifactId)).not.toBeNull());
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

test("a read of no kept rows draws no panel and lists no document, with no alert", async () => {
  const artifactId = documentId();
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(0));
  try {
    const { queryClient } = renderPanelAndList("carol", artifactId);

    expect(
      await within(screen.getByTestId("list")).findByText(
        "No unsent edits are kept in this browser."
      )
    ).not.toBeNull();
    await waitFor(() =>
      expect(queryClient.getQueryState(["kept-edits", "rows", artifactId, "carol"])?.status).toBe(
        "success"
      )
    );
    expect(within(screen.getByTestId("panel")).queryByTestId("kept-edits")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});

test("a read IndexedDB refuses still draws this tab's kept rows in the panel and their document in the list, each with an alert", async () => {
  const artifactId = documentId();
  await keepInTab(artifactId, alice, " kept in this tab");
  const getArtifactText = spyOn(api, "getArtifactText").mockRejectedValue(removed);
  quietConsoleError();
  const reads = failingReads();
  try {
    renderPanelAndList("alice", artifactId);

    const panel = await within(screen.getByTestId("panel")).findByTestId("kept-edits");
    await waitFor(() =>
      expect(within(panel).getByTestId("kept-edit").textContent).toContain("kept in this tab")
    );
    expect(within(panel).getByRole("alert").textContent).toContain(
      "could not read the unsent edits it saved"
    );
    await waitFor(() => expect(listedLink(artifactId)).not.toBeNull());
    expect(within(screen.getByTestId("list")).getByRole("alert").textContent).toContain(
      "could not read the unsent edits it saved"
    );
  } finally {
    reads.mockRestore();
    getArtifactText.mockRestore();
  }
});

test("a read IndexedDB refuses with no rows kept in this tab draws the alert in the panel and in the list, not loading", async () => {
  const artifactId = documentId();
  quietConsoleError();
  const reads = failingReads();
  try {
    renderPanelAndList("carol", artifactId);

    expect((await within(screen.getByTestId("panel")).findByRole("alert")).textContent).toContain(
      "could not read the unsent edits it saved"
    );
    const list = screen.getByTestId("list");
    expect((await within(list).findByRole("alert")).textContent).toContain(
      "could not read the unsent edits it saved"
    );
    expect(within(list).queryByText("Loading unsent edits…")).toBeNull();
    expect(within(list).queryByText("No unsent edits are kept in this browser.")).toBeNull();
  } finally {
    reads.mockRestore();
  }
});
