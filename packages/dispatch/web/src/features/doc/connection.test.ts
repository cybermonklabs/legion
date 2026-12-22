import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import {
  DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE,
  DOCUMENT_SCHEMA_CLOSE_CODE,
} from "@legion/contracts/dispatch-api-constants";
import {
  type CreationHoldShown,
  DOCUMENT_CREATION_MESSAGE_PREFIX,
  DOCUMENT_DELETED_CLOSE_CODE,
  DOCUMENT_REBUILT_CLOSE_REASON,
  DOCUMENT_SCHEMA_CLOSE_REASON,
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_TOO_LARGE_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
} from "@legion/contracts/dispatch-api-limits";
import {
  discardPendingEdits,
  listKeptDocuments,
  newFormKey,
  readKeptRows,
} from "@legion/proof-editor/pending-store";
import {
  appendParagraph,
  artifactId,
  authenticatedFrame,
  awarenessFrame,
  browserDoc,
  carries,
  changeOf,
  closeStores,
  frame,
  paragraphText,
  rowsOf,
  savedChanges,
  savedEdit,
  serverWith,
  serverWithHeading,
  sortedKeys,
  stampHeadingId,
  statelessFrame,
  storedRow,
  storeFor,
  syncStatusFrame,
  syncStep1Frame,
  syncStep2Frame,
  typeInto,
  typeParagraph,
  Y,
} from "@legion/proof-editor/testing";
import * as transport from "@legion/proof-editor/transport";
import {
  type DocumentConnection,
  HELD_BY_THE_ROLL,
  type PendingKey,
  type PendingState,
  type RefusalOutcome,
} from "@legion/proof-editor/transport";
import { settled } from "@legion/test-fixtures/wait";
import { act, render, screen, waitFor } from "@testing-library/react";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";
import { createElement } from "react";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { readerManifest } from "../../__tests__/content-shapes";
import {
  requirementChildren,
  serverWithRequirement,
  typeInRequirement,
} from "../../__tests__/creation-hold";
import { jump, onFakeClock, onRealTurns } from "../../__tests__/fake-clock";
import { reconnectDelayMs } from "../../api/live-socket";
import type { BlockSchema } from "../../api/types";
import { KEPT_HEADINGS, keptGroups } from "../kept-edits/kept-rows";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { ConnectionDot } from "./ConnectionDot";
import { CreationHoldLine } from "./CreationHoldLine";
import {
  type ConnectionState,
  colorForLogin,
  connectionLabel,
  loadDocumentTransport,
  pendingNotice,
  type ShownPending,
  wsUrl,
} from "./connection";
import { creationHoldLine } from "./creation-hold-line";
import { creationHoldWords, heldEditWords } from "./creation-hold-words";
import { createEditor, type EditorHandle } from "./editor";
import { compiledBlockSchema } from "./schema";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// The browser's store is one for the test process, and another file's rows list every document
// that holds rows: each row here discards the rows it leaves, of the login it writes as or none.
afterEach(async () => {
  await closeStores();
  const { documents } = await listKeptDocuments("alice");
  await discardPendingEdits(documents.flatMap((document) => document.rows.map((row) => row.key)));
});

test("wsUrl builds an encoded same-origin document websocket URL", () => {
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  expect(wsUrl("artifact / one")).toBe(
    `${protocol}//${window.location.host}/ws/doc/artifact%20%2F%20one`
  );
});

test("colorForLogin assigns each login a stable, valid CSS presence color", () => {
  for (const login of ["alice", "bob"]) {
    const color = colorForLogin(login);
    expect(color).toBe(colorForLogin(login));
    expect(CSS.supports("color", color)).toBe(true);
  }
});

// A peer accepts only a 6-digit hex (`collab-cursors.ts`'s `normalizeColor`), so each of the six
// presence slots reads its `--color-presence-*` token as exactly its `#rrggbb` value.
// One login per slot, in slot order, by `colorForLogin`'s hash: `(hash * 31 + code) | 0` over
// the login's characters, slot `Math.abs(hash) % 6`.
test("colorForLogin maps each of the six slots to its exact base #rrggbb hex from --color-presence-* tokens", () => {
  const slots: [login: string, hex: string][] = [
    ["alice", "#0284c7"],
    ["bob", "#7c3aed"],
    ["dave", "#c2410c"],
    ["walter", "#047857"],
    ["erin", "#be123c"],
    ["heidi", "#4338ca"],
  ];
  const drawn = slots.map(([login]) => [login, colorForLogin(login)]);
  expect(drawn).toEqual(slots);
  for (const [, color] of drawn) expect(color).toMatch(/^#[0-9a-fA-F]{6}$/);
});

// The notice speaks of the edits the page can send. Rows it keeps and cannot send - ones that
// park, ones stamped below the document's count of deletes - have a link of their own
// (`KeptEditsLink`), so `kept` changes no notice and no rebuilt line is shown for them.
test("pending document labels describe retained, read-only and unretained edits, and leave kept rows to their own link", () => {
  const retained = {
    count: 2,
    kept: 0,
    readOnly: false,
    stored: true,
  };
  expect(connectionLabel("offline", pendingNotice("offline", retained))).toBe(
    "offline · 2 edits saved in this browser, not confirmed by Dispatch yet."
  );
  expect(pendingNotice("connected", { ...retained, readOnly: true })).toBe(
    "2 edits saved in this browser can't be sent: this document is read-only."
  );
  expect(pendingNotice("connecting", { ...retained, stored: false })).toBe(
    "Edits typed now will not survive a reload."
  );
  expect(pendingNotice("connected", { ...retained, count: 0, kept: 3 })).toBeUndefined();
  expect(pendingNotice("connected", retained)).toBeUndefined();
  expect(connectionLabel("connected", pendingNotice("connected", retained))).toBe("connected");
  expect(pendingNotice("offline", { ...retained, count: 1 })).toBe(
    "1 edit saved in this browser, not confirmed by Dispatch yet."
  );
});

/** A socket already open, as the browser's is once it connects; the test plays the server. */
class OpenSocket extends EventTarget {
  static opened: OpenSocket[] = [];
  binaryType = "blob";
  readonly readyState: number = 1;
  readonly sent: Uint8Array[] = [];

  constructor(readonly url: string) {
    super();
    OpenSocket.opened.push(this);
    queueMicrotask(() => this.dispatchEvent(new Event("open")));
  }

  close(): void {}

  send(data: Uint8Array): void {
    this.sent.push(new Uint8Array(data));
  }

  receive(data: Uint8Array): void {
    this.dispatchEvent(new MessageEvent("message", { data: data.slice().buffer }));
  }

  /** The server closes the socket, as a dropped connection does; the provider reconnects. */
  drop(): void {
    this.closeWith(1006);
  }

  /** The server closes the socket with `code` and `reason`, as the document socket does with its
   *  own. */
  closeWith(code: number, reason = ""): void {
    this.dispatchEvent(new CloseEvent("close", { code, reason }));
  }
}

/**
 * A socket whose own `close()` reaches the provider, as a browser's does once it has closed the
 * connection: what `DocumentConnection.readmit` relies on to be admitted again.
 */
class ClosingSocket extends OpenSocket {
  /** How many times the page closed this socket: the provider closes one again as it tidies it. */
  closes = 0;

  override close(): void {
    this.closes += 1;
    queueMicrotask(() => this.dispatchEvent(new CloseEvent("close", { code: 1000 })));
  }
}

interface ProviderHarness {
  connection: DocumentConnection;
  /** Each admission the host was told of, read-only or not, in order. */
  admissions: boolean[];
  /** Each pending state the host was told of, in order. */
  pending: PendingState[];
  /** What the host was handed each time the server refused an update, in order. */
  refused: Promise<RefusalOutcome>[];
  /** How many times the host was told the server refused the document's socket. */
  outsideSchema(): number;
  /** Runs `action` inside the host's `onOutsideSchema`, as a page that tears down there does. */
  whenOutsideSchema(action: () => void): void;
  /** How many times the host was told of an outside-schema close other than the rebuild
   *  (`onOutsideSchemaClose`). */
  outsideSchemaClosed(): number;
  /** Each connection status the host was told of, in order. */
  statuses: ConnectionState[];
  /** Whether the host was told that the first admission's restore finished. */
  synced(): boolean;
  /** How many times the host was told that the document was deleted after this connection's read. */
  deletedSinceOpened(): number;
  /** The `index`th socket the provider opened, once the provider has written to it. */
  socket(index: number): Promise<OpenSocket>;
  /** Sets the share of the reconnect spread (`Math.random()`) each socket draws when it opens. */
  draw(share: number): void;
}

/**
 * Connects `artifact` through the real transport and Hocuspocus provider, over `socketClass`
 * sockets the test answers as the server, runs `body` with what the host is told, and then
 * destroys the connection and puts the browser's WebSocket and `Math.random` back. Each socket
 * draws `share` of the reconnect spread when it opens, 0 unless the test says otherwise, so the
 * reconnect after a dropped socket opens at once. `deleteCount` is the count of deletes the read
 * that opened the connection answered, and `blockSchema` the manifest of the editor the
 * connection serves.
 */
async function withProvider(
  artifact: string,
  body: (harness: ProviderHarness) => Promise<void>,
  share = 0,
  socketClass: typeof OpenSocket = OpenSocket,
  deleteCount: number | undefined = undefined,
  blockSchema: BlockSchema = { types: [], version: 1 }
): Promise<void> {
  const realSocket = globalThis.WebSocket;
  globalThis.WebSocket = socketClass as unknown as typeof WebSocket;
  OpenSocket.opened = [];
  const random = spyOn(Math, "random").mockReturnValue(share);
  let connection: DocumentConnection | undefined;
  try {
    const connect = await loadDocumentTransport();
    let synced = false;
    let outsideSchema = 0;
    let outsideSchemaAction: (() => void) | undefined;
    let outsideSchemaClosed = 0;
    let deleted = 0;
    const admissions: boolean[] = [];
    const pending: PendingState[] = [];
    const refused: Promise<RefusalOutcome>[] = [];
    const statuses: ConnectionState[] = [];
    connection = connect(artifact, {
      deleteCount,
      onAdmission: (readOnly) => admissions.push(readOnly),
      onDeletedSinceOpened() {
        deleted += 1;
      },
      onOutsideSchema: () => {
        outsideSchema += 1;
        outsideSchemaAction?.();
      },
      onOutsideSchemaClose: () => {
        outsideSchemaClosed += 1;
      },
      onPending: (state) => pending.push(state),
      onStatus: (status) => statuses.push(status),
      onSynced: () => {
        synced = true;
      },
      onUpdateRefused: (dropped) => refused.push(dropped),
      schemaCreatable: 1,
      blockSchema,
      writer: { document: undefined, login: "alice" },
    });
    await body({
      admissions,
      connection,
      deletedSinceOpened: () => deleted,
      draw: (next) => random.mockReturnValue(next),
      outsideSchema: () => outsideSchema,
      outsideSchemaClosed: () => outsideSchemaClosed,
      pending,
      refused,
      async socket(index) {
        await waitFor(() => expect(OpenSocket.opened[index]?.sent.length).toBeGreaterThan(0));
        return OpenSocket.opened[index] as OpenSocket;
      },
      synced: () => synced,
      statuses,
      whenOutsideSchema: (action) => {
        outsideSchemaAction = action;
      },
    });
  } finally {
    connection?.destroy();
    random.mockRestore();
    globalThis.WebSocket = realSocket;
  }
}

/** The payloads of the Sync frames of `step` (0 SyncStep1, 1 SyncStep2, 2 Update) a socket wrote. */
function syncPayloads(socket: OpenSocket, name: string, step: number): Uint8Array[] {
  const prefix = frame(name, [0, step]);
  return socket.sent
    .filter((written) => prefix.every((byte, index) => written[index] === byte))
    .map((written) => {
      const decoder = createDecoder(written);
      readVarString(decoder); // the document name
      readVarUint(decoder); // Sync
      readVarUint(decoder); // the step
      return readVarUint8Array(decoder);
    });
}

/**
 * Answers a socket that just opened in the order Dispatch's server (ygo) does. ygo queues its
 * SyncStep1, its SyncStep2 and the room's awareness before its read loop starts, and only that
 * loop reads the socket's token, so the socket is synced before it is authenticated. The loop then
 * answers the socket's own SyncStep1 with a SyncStep2, and the SyncStep2 the provider wrote in
 * answer to the server's SyncStep1 with a SyncStatus: a writable admission applies it to `server`
 * and answers 1; a read-only one applies nothing and answers 1 only when `server` already holds
 * every struct in it. `beforeAuthentication` runs once the awareness has arrived, before the
 * socket is authenticated: the span in which the admission is not known yet. A process of this
 * release sends `word`, its creation word, right after Authenticated; one of the previous release,
 * as where `word` is absent, sends none.
 */
function serveInYgoOrder(
  socket: OpenSocket,
  server: Y.Doc,
  scope: "readonly" | "read-write",
  name: string,
  beforeAuthentication: () => void = () => {},
  word?: CreationHoldShown
): void {
  socket.receive(syncStep1Frame(Y.encodeStateVector(server), name));
  socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), name));
  socket.receive(awarenessFrame(name));
  beforeAuthentication();
  socket.receive(authenticatedFrame(scope, name));
  if (word !== undefined) {
    socket.receive(
      statelessFrame(`${DOCUMENT_CREATION_MESSAGE_PREFIX}${JSON.stringify(word)}`, name)
    );
  }
  socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), name));
  const answer = syncPayloads(socket, name, 1).at(-1);
  if (answer === undefined) {
    throw new Error("the provider answers the server's SyncStep1 with a SyncStep2");
  }
  if (scope === "readonly") {
    const missing = Y.diffUpdate(answer, Y.encodeStateVector(server));
    socket.receive(syncStatusFrame(Y.decodeUpdate(missing).structs.length === 0, name));
    return;
  }
  Y.applyUpdate(server, answer);
  socket.receive(syncStatusFrame(true, name));
}

/** Applies every Update frame a socket wrote to `server`, and acknowledges each, as a writable ygo room does. */
function answerUpdates(socket: OpenSocket, server: Y.Doc, name: string): void {
  for (const update of syncPayloads(socket, name, 2)) {
    Y.applyUpdate(server, update);
    socket.receive(syncStatusFrame(true, name));
  }
}

/** Types `text` at the end of the paragraph after the heading. */
function typeAfterHeading(doc: Y.Doc, text: string): void {
  const paragraph = doc.getXmlFragment("prosemirror").get(1);
  const typed = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
  if (!(typed instanceof Y.XmlText)) {
    throw new Error("the block after the heading is a paragraph of text");
  }
  typed.insert(typed.length, text);
}

test("a real provider's edit typed on an open socket is cleared by its own acknowledgement", async () => {
  const artifact = artifactId();
  await withProvider(artifact, async ({ connection, socket: opened, synced }) => {
    const socket = await opened(0);
    socket.receive(authenticatedFrame("read-write", artifact));
    // The provider answers the server's SyncStep1 with a SyncStep2 of its own: the first frame on
    // this socket the server acknowledges.
    socket.receive(syncStep1Frame(Uint8Array.of(0), artifact));
    socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(new Y.Doc()), artifact));
    await waitFor(() => expect(synced()).toBe(true));
    socket.receive(syncStatusFrame(true, artifact));

    // On an open socket the provider writes each edit's frame inside the document's own update
    // event, before any later listener has stored the edit.
    typeInto(connection.doc, "first");
    typeInto(connection.doc, " second");
    socket.receive(syncStatusFrame(true, artifact));

    const clientId = connection.doc.clientID;
    await waitFor(async () =>
      expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, clientId, 2)])
    );
  });
});

const ONE_EDIT_NOT_CONFIRMED = "1 edit saved in this browser, not confirmed by Dispatch yet.";

test("unknown outcome: an edit typed while the socket is down is named at once", async () => {
  const artifact = artifactId();
  const server = new Y.Doc();
  try {
    await withProvider(
      artifact,
      async ({ connection, pending, socket: opened, statuses, synced }) => {
        const socket = await opened(0);
        serveInYgoOrder(socket, server, "read-write", artifact);
        await waitFor(() => expect(synced()).toBe(true));

        await onFakeClock(async () => {
          socket.drop();
          expect(statuses).toContain("offline");
          typeInto(connection.doc, "typed while offline");
          await onRealTurns(() => pending.at(-1)?.count === 1, "the offline edit is kept");
          expect(OpenSocket.opened).toHaveLength(1);

          const dot = render(
            createElement(ConnectionDot, {
              artifactId: artifact,
              connection: "offline",
              pending: pending.at(-1),
            })
          );
          try {
            expect(dot.getByText(ONE_EDIT_NOT_CONFIRMED)).toBeVisible();
            dot.rerender(
              createElement(ConnectionDot, {
                artifactId: artifact,
                connection: "connecting",
                pending: pending.at(-1),
              })
            );
            expect(dot.getByText(ONE_EDIT_NOT_CONFIRMED)).toBeVisible();
          } finally {
            dot.unmount();
          }
        });
      },
      0.999
    );
  } finally {
    server.destroy();
  }
});

test("unknown outcome: a connected edit is named at the deadline and cleared by its acknowledgement", async () => {
  const artifact = artifactId();
  const server = new Y.Doc();
  try {
    await withProvider(artifact, async (harness) => {
      const { connection, pending, statuses, synced } = harness;
      const socket = await harness.socket(0);
      serveInYgoOrder(socket, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      expect(statuses.at(-1)).toBe("connected");

      await onFakeClock(async () => {
        const indicator = () =>
          createElement(ConnectionDot, {
            artifactId: artifact,
            connection: "connected",
            pending: pending.at(-1),
          });
        const dot = render(indicator());
        try {
          typeInto(connection.doc, "sent without acknowledgement");
          expect(syncPayloads(socket, artifact, 2)).toHaveLength(1);
          await onRealTurns(() => pending.at(-1)?.count === 1, "the sent edit is kept");
          dot.rerender(indicator());
          expect(dot.getByRole("status")).toHaveTextContent(/^connected$/u);

          // Each jump includes a final 1 ms turn, so these stop just before and then at the deadline.
          await jump(SEND_DEADLINE_MS - 2);
          expect(dot.getByRole("status")).toHaveTextContent(/^connected$/u);
          await jump(0);
          expect(dot.getByText(ONE_EDIT_NOT_CONFIRMED)).toBeVisible();

          answerUpdates(socket, server, artifact);
          await onRealTurns(() => pending.at(-1)?.count === 0, "the acknowledged edit clears");
          dot.rerender(indicator());
          expect(dot.getByRole("status")).toHaveTextContent(/^connected$/u);
        } finally {
          dot.unmount();
        }
      });
    });
  } finally {
    server.destroy();
  }
});

test("a reconnect's writable admission restores another tab's row only once that reconnect's sync has applied", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const firstState = Y.encodeStateAsUpdate(server);
  // While this tab is admitted read-only, the issue reopens and a person types into the paragraph.
  // Another tab types after that text and closes before its socket sends the edit, so its row is
  // the edit's only copy, and it builds on an update this tab has not received yet.
  const person = new Y.Doc();
  person.clientID = 200;
  Y.applyUpdate(person, firstState);
  typeInto(person, " added");
  Y.applyUpdate(server, Y.encodeStateAsUpdate(person));
  const [typed] = await savedChanges(artifact, server, (browser) => typeInto(browser, " typed"));

  // Each restore the transport starts for the reconnect, with whether the reconnect's SyncStep2
  // had reached the socket by then.
  const reconnectRestores: boolean[] = [];
  const running: Promise<void>[] = [];
  let syncDelivered = false;
  // The transport starts the pending sync itself, so its sync is wrapped where it is started: a
  // spy on the transport entry's binding, which is the pending-sync module's own.
  const realStart = transport.startPendingSync;
  const started = spyOn(transport, "startPendingSync").mockImplementation((options) => {
    const sync = realStart(options);
    return {
      ...sync,
      synced() {
        if (OpenSocket.opened.length > 1) {
          reconnectRestores.push(syncDelivered);
        }
        const restoring = sync.synced();
        running.push(restoring);
        return restoring;
      },
    };
  });
  try {
    await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
      const first = await socket(0);
      first.receive(authenticatedFrame("readonly", artifact));
      first.receive(syncStep2Frame(firstState, artifact));
      await waitFor(() => expect(synced()).toBe(true));
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 1, readOnly: true }));

      first.drop();
      const second = await socket(1);
      // A server that authenticates the reconnect before its SyncStep2 arrives: whatever the
      // authentication starts runs to its end before the sync is delivered.
      second.receive(authenticatedFrame("read-write", artifact));
      await Promise.all(running);
      syncDelivered = true;
      second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));

      const doc = connection.doc;
      await waitFor(() => expect(paragraphText(doc).toString()).toBe("shared added typed"));
      await Promise.all(running);
      // The row stays under its own key until the server answers the bytes it was stored as.
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([typed?.key]));
      expect(pending.every((state) => state.kept === 0)).toBe(true);
      expect(reconnectRestores).toEqual([true]);
    });
  } finally {
    started.mockRestore();
  }
});

test("a reopened issue's read-only load stores nothing, and its writable reconnect restores another tab's row and stores what is typed after", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "readonly", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    const doc = connection.doc;

    // The closed issue's editor stamps the heading's id as it loads, and the read-only room
    // refuses the provider's Update: a page that only loads names no edit.
    stampHeadingId(doc);
    first.receive(syncStatusFrame(false, artifact));
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, readOnly: true }));
    expect(await rowsOf(artifact)).toEqual([]);

    // While the page is open, the issue reopens and a person types a paragraph. Another tab adds
    // to it and closes before its socket sends the edit, so its row is the edit's only copy, and
    // it builds on an update this tab has not received yet.
    const person = new Y.Doc();
    person.clientID = 200;
    Y.applyUpdate(person, Y.encodeStateAsUpdate(server));
    typeParagraph(person);
    Y.applyUpdate(server, Y.encodeStateAsUpdate(person));
    const [more] = await savedChanges(artifact, server, (browser) =>
      typeAfterHeading(browser, " More.")
    );

    first.drop();
    const second = await socket(1);
    serveInYgoOrder(second, server, "read-write", artifact);
    // The reconnect's SyncStep2 carried the stamp the read-only room refused.
    expect(server.getXmlFragment("prosemirror").toString()).toContain('id="plan"');

    // The other tab's row is restored against the synced document and kept under its own key
    // until the server answers its bytes: none is dropped as built on a rebuilt history.
    await waitFor(() =>
      expect(doc.getXmlFragment("prosemirror").toString()).toContain("Typed. More.")
    );
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([more?.key]));

    typeAfterHeading(doc, " Mine.");
    await waitFor(async () =>
      expect(sortedKeys(await rowsOf(artifact))).toEqual(
        sortedKeys([more?.key, newFormKey(artifact, doc.clientID, 1)])
      )
    );
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 2, readOnly: false }));

    // The room applies and acknowledges the restored row's Update and the typing's: both clear.
    answerUpdates(second, server, artifact);
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, readOnly: false }));
    expect(server.getXmlFragment("prosemirror").toString()).toContain("Typed. More. Mine.");
    expect(pending.every((state) => state.kept === 0)).toBe(true);
  });
});

// The server decides a socket's admission once, as it connects. A connection the host readmits
// closes its socket, the provider reconnects as it does after any close, and the new socket's
// admission is the one the host is told of.
test("a readmitted connection reports the admission of the socket it reconnects", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async ({ admissions, connection, socket, synced }) => {
      serveInYgoOrder(await socket(0), server, "readonly", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      expect(admissions).toEqual([true]);

      connection.readmit();

      serveInYgoOrder(await socket(1), server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, false]));
      expect(OpenSocket.opened).toHaveLength(2);
    },
    0,
    ClosingSocket
  );
});

// The reopen's commit closes the room's sockets as the reopen answers the page, and the two race.
// A page that hears the answer last may have reconnected already, and the server admits that
// socket as the issue now is: the readmit leaves it to its own answer, so the reopen costs the
// page one reconnect and one draw, not two.
test("a readmit leaves the socket the server's close made the provider open while it waits for its answer", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async (harness) => {
      const { admissions, connection } = harness;
      const second = await loadReadOnlyThenDrop(harness, server, artifact);
      connection.readmit();
      expect(second.closes).toBe(0);

      serveInYgoOrder(second, server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, false]));
      expect(second.closes).toBe(0);
      expect(OpenSocket.opened).toHaveLength(2);
    },
    0,
    ClosingSocket
  );
});

test("a readmit leaves a socket the server has admitted writable", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async (harness) => {
      const { admissions, connection } = harness;
      const second = await loadReadOnlyThenDrop(harness, server, artifact);
      serveInYgoOrder(second, server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, false]));

      connection.readmit();

      expect(second.closes).toBe(0);
      expect(OpenSocket.opened).toHaveLength(2);
    },
    0,
    ClosingSocket
  );
});

// A socket the page opened before the reopen committed - after a blip, say - may be answered
// read-only after the page heard of the reopen: that answer is the closed issue's, so the readmit
// closes the socket as the answer arrives, and the host is told the admission of the next one.
test("a readmit closes the socket it found unanswered once that socket's answer is read-only", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async (harness) => {
      const { admissions, connection, socket } = harness;
      const second = await loadReadOnlyThenDrop(harness, server, artifact);
      connection.readmit();

      serveInYgoOrder(second, server, "readonly", artifact);
      expect(second.closes).toBe(1);

      serveInYgoOrder(await socket(2), server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, false]));
      expect(OpenSocket.opened).toHaveLength(3);
    },
    0,
    ClosingSocket
  );
});

// The socket a readmit found unanswered may drop before its answer: a blip, or the server's own
// room close after the socket's sync. The provider's next socket is judged by its own admission:
// a read-only one is reported and kept, as any socket's is, and the next readmit closes it.
test("a readmit judges the socket after one it found unanswered dropped by that socket's own admission", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async (harness) => {
      const { admissions, connection, socket } = harness;
      const second = await loadReadOnlyThenDrop(harness, server, artifact);
      connection.readmit();
      // ygo's frames ahead of the token's answer reach the socket, and it drops before that answer.
      second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
      second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      second.receive(awarenessFrame(artifact));
      second.drop();

      const third = await closingSocket(harness, 2);
      serveInYgoOrder(third, server, "readonly", artifact);
      await waitFor(() => expect(admissions).toEqual([true, true]));
      expect(third.closes).toBe(0);

      connection.readmit();
      expect(third.closes).toBe(1);
      serveInYgoOrder(await socket(3), server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, true, false]));
      expect(OpenSocket.opened).toHaveLength(4);
    },
    0,
    ClosingSocket
  );
});

// The reopened issue's document: the reader's page was admitted read-only, so the rows it and
// other tabs saved were never sent. The readmission is writable, and its restore sends them.
test("a readmission that turns writable restores the rows the read-only admission kept", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [saved] = await savedChanges(artifact, server, (browser) => typeInto(browser, " saved"));
  await withProvider(
    artifact,
    async ({ connection, pending, socket, synced }) => {
      serveInYgoOrder(await socket(0), server, "readonly", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 1, readOnly: true }));
      expect(paragraphText(connection.doc).toString()).toBe("shared");

      connection.readmit();

      const second = await socket(1);
      serveInYgoOrder(second, server, "read-write", artifact);
      await waitFor(() => expect(paragraphText(connection.doc).toString()).toBe("shared saved"));
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 1, readOnly: false }));
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([saved?.key]));

      // The room applies and acknowledges the restored row: the browser keeps nothing unsent.
      answerUpdates(second, server, artifact);
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
      // The host hears of the first admission's restore alone: no reload, no second mount.
      expect(synced()).toBe(true);
    },
    0,
    ClosingSocket
  );
});

// The browser kept a row of this document at one count of the document's deletes, and this load's
// read answered another. A row written at a lower count was typed before the document's last
// delete: the connection neither restores nor sends it, and keeps it, for the person to copy or
// discard (`KeptEditsPanel`), counted as kept. A row written at the count the read answered is
// restored and sent as ever, and so is one an earlier build wrote, which names no count, where
// the document was never deleted (count 0).
test.each([
  ["a row written at the count the read answered is restored and sent", 3, 3, true],
  ["a row written at a lower count than the read answered is not sent, and is kept", 3, 4, false],
  ["a row an earlier build wrote is restored where the read answered 0", undefined, 0, true],
  [
    "a row an earlier build wrote is not sent, and is kept, where the read answered 1",
    undefined,
    1,
    false,
  ],
  ["a row is restored when the read answered no count", 3, undefined, true],
] as const)("%s", async (_name, written, answered, restored) => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await savedEdit(artifact, server, " saved", written);
  await withProvider(
    artifact,
    async ({ connection, pending, socket, synced }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      if (restored) {
        await waitFor(() => expect(paragraphText(connection.doc).toString()).toBe("shared saved"));
        answerUpdates(first, server, artifact);
        await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
      } else {
        expect(paragraphText(connection.doc).toString()).toBe("shared");
        expect(syncPayloads(first, artifact, 2)).toEqual([]);
        expect(await rowsOf(artifact)).toHaveLength(1);
        await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, kept: 1 }));
      }
    },
    0,
    OpenSocket,
    answered
  );
});

// The rows a writable admission replays are read when it syncs, and are every other tab's. A tab
// that is still open at a lower count, offline, records a row after the connection opened; the
// restore leaves that row out and keeps it, rather than replaying it on a socket that carries the
// row's count. A row another tab records at the connection's own count is replayed. A row a tab
// records at a higher count, having read the document after a restore this page has not heard of,
// is that tab's to send: it is neither replayed nor deleted.
test.each([
  [
    "a row another tab records at a lower count after the connection opened is not replayed, and is kept",
    2,
    false,
    1,
  ],
  [
    "a row another tab records at the connection's own count after the connection opened is replayed",
    3,
    true,
    0,
  ],
  [
    "a row another tab records at a higher count after the connection opened is neither replayed nor deleted",
    4,
    false,
    1,
  ],
] as const)("%s", async (_name, recordedAt, restored, remaining) => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await withProvider(
    artifact,
    async ({ connection, pending, socket, synced }) => {
      const first = await socket(0);
      // The store has opened once the host has been told of the browser's edits for the first
      // time.
      await waitFor(() => expect(pending.length).toBeGreaterThan(0));
      await savedEdit(artifact, server, " late", recordedAt);
      serveInYgoOrder(first, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      if (restored) {
        await waitFor(() => expect(paragraphText(connection.doc).toString()).toBe("shared late"));
        answerUpdates(first, server, artifact);
      } else {
        expect(paragraphText(connection.doc).toString()).toBe("shared");
        expect(syncPayloads(first, artifact, 2)).toEqual([]);
      }
      await waitFor(async () => expect(await rowsOf(artifact)).toHaveLength(remaining));
    },
    0,
    OpenSocket,
    3
  );
});

test("a reopen and a second close name no unsent edit to a person who typed nothing", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
    // No state the host was told of counts an edit or names one, whatever the connection shows.
    const expectNoNotice = async (readOnly: boolean) => {
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ readOnly }));
      expect(await rowsOf(artifact)).toEqual([]);
      for (const state of pending) {
        expect(state.count).toBe(0);
        for (const shown of ["connecting", "connected", "offline"] satisfies ConnectionState[]) {
          expect(pendingNotice(shown, state)).toBeUndefined();
        }
      }
    };

    const first = await socket(0);
    serveInYgoOrder(first, server, "readonly", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    // The closed issue's editor stamps the heading's id as it loads; the room refuses it.
    stampHeadingId(connection.doc);
    first.receive(syncStatusFrame(false, artifact));
    await expectNoNotice(true);

    // The issue reopens, and the socket reconnects writable.
    first.drop();
    const second = await socket(1);
    serveInYgoOrder(second, server, "read-write", artifact);
    expect(server.getXmlFragment("prosemirror").toString()).toContain('id="plan"');
    await expectNoNotice(false);

    // The issue closes again, and the socket reconnects read-only.
    second.drop();
    const third = await socket(2);
    serveInYgoOrder(third, server, "readonly", artifact);
    await expectNoNotice(true);
  });
});

/** The `index`th socket of a harness whose `withProvider` was handed `ClosingSocket`. */
async function closingSocket({ socket }: ProviderHarness, index: number): Promise<ClosingSocket> {
  const opened = await socket(index);
  if (!(opened instanceof ClosingSocket)) {
    throw new Error("the harness's sockets are ClosingSockets: withProvider was handed that class");
  }
  return opened;
}

/**
 * Loads `server` through a read-only admission, as a closed issue's page does, and drops the
 * socket, as the server's room close does. Returns the socket the provider reconnects with, once
 * it has written to it and before the server has answered it.
 */
async function loadReadOnlyThenDrop(
  harness: ProviderHarness,
  server: Y.Doc,
  artifact: string
): Promise<ClosingSocket> {
  const first = await harness.socket(0);
  serveInYgoOrder(first, server, "readonly", artifact);
  await waitFor(() => expect(harness.synced()).toBe(true));
  first.drop();
  return closingSocket(harness, 1);
}

/**
 * Loads `server`'s heading through a writable admission: the editor stamps the heading's id, and
 * the room takes the stamp and acknowledges it. The socket then drops, and while it is down an
 * agent's write leaves the heading's id empty again, as the server writes a heading, so the
 * reconnect's SyncStep2 brings an id for the editor to stamp anew.
 */
async function loadWritableThenDrop(
  { connection, pending, socket, synced }: ProviderHarness,
  server: Y.Doc,
  artifact: string
): Promise<void> {
  const first = await socket(0);
  serveInYgoOrder(first, server, "read-write", artifact);
  await waitFor(() => expect(synced()).toBe(true));
  stampHeadingId(connection.doc);
  answerUpdates(first, server, artifact);
  await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, readOnly: false }));
  expect(await rowsOf(artifact)).toEqual([]);

  first.drop();
  const heading = server.getXmlFragment("prosemirror").get(0);
  if (!(heading instanceof Y.XmlElement)) {
    throw new Error("the server's first block is a heading");
  }
  heading.setAttribute("id", "");
}

test("a writable page's reconnect to an issue closed meanwhile names no edit for a stamp its editor made before the admission", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async (harness) => {
    const { connection, pending, socket } = harness;
    await loadWritableThenDrop(harness, server, artifact);
    const reconnecting = pending.length;

    // The issue closed while the socket was down. The editor stamps the id the reconnect's
    // SyncStep2 brought before the read-only admission arrives, and the room refuses the stamp.
    const second = await socket(1);
    serveInYgoOrder(second, server, "readonly", artifact, () => stampHeadingId(connection.doc));
    second.receive(syncStatusFrame(false, artifact));

    await waitFor(() => expect(pending.at(-1)).toMatchObject({ readOnly: true }));
    expect(await rowsOf(artifact)).toEqual([]);
    for (const state of pending.slice(reconnecting)) {
      expect(state.count).toBe(0);
      for (const shown of ["connecting", "connected", "offline"] satisfies ConnectionState[]) {
        expect(pendingNotice(shown, state)).toBeUndefined();
      }
    }
  });
});

test("a writable reconnect never stores a stamp made before its admission, and the stamp's acknowledgement drops it", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async (harness) => {
    const { connection, pending, socket } = harness;
    await loadWritableThenDrop(harness, server, artifact);
    const doc = connection.doc;

    // The issue stays open: the stamp made before the admission is held, not stored.
    const second = await socket(1);
    serveInYgoOrder(second, server, "read-write", artifact, () => stampHeadingId(doc));
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ readOnly: false }));
    expect(await rowsOf(artifact)).toEqual([]);

    // The room applies the stamp's own Update frame and acknowledges it, and nothing was counted.
    answerUpdates(second, server, artifact);
    expect(server.getXmlFragment("prosemirror").toString()).toContain('id="plan"');
    expect(await rowsOf(artifact)).toEqual([]);
    expect(pending.every((state) => state.count === 0)).toBe(true);
  });
});

test("a writable page stores the stamp it made offline ahead of what its person types, so a reload restores the typing", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async ({ connection, socket, synced }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    // The socket drops and nothing answers the reconnect. The editor stamps the heading's id, then
    // the person types: the typing continues the clock of the stamp, which the server never took.
    first.drop();
    const doc = connection.doc;
    stampHeadingId(doc);
    typeParagraph(doc);
    await waitFor(async () =>
      expect(await rowsOf(artifact)).toEqual(
        [1, 2].map((seq) => newFormKey(artifact, doc.clientID, seq))
      )
    );
  });

  // The reload: a new page, whose pending sync restores the rows of the same store.
  await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
    serveInYgoOrder(await socket(0), server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    expect(connection.doc.getXmlFragment("prosemirror").toString()).toContain("Typed.");
    expect(pending.every((state) => state.kept === 0)).toBe(true);
  });
});

test("a writable page's stamp the server acknowledges is never counted or stored, and logs no error", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  const logged = spyOn(console, "error");
  try {
    await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      const doc = connection.doc;
      stampHeadingId(doc);
      answerUpdates(first, server, artifact);
      expect(server.getXmlFragment("prosemirror").toString()).toContain('id="plan"');
      expect(await rowsOf(artifact)).toEqual([]);

      // What the person types next is stored alone: the acknowledged stamp left memory, so once
      // the room acknowledges the typing too, no row is left.
      typeParagraph(doc);
      await waitFor(async () =>
        expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)])
      );
      const typing = syncPayloads(first, artifact, 2).at(-1);
      if (typing === undefined) {
        throw new Error("the provider sends the typing in an Update frame");
      }
      Y.applyUpdate(server, typing);
      first.receive(syncStatusFrame(true, artifact));
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, readOnly: false }));
      expect(pending.every((state) => state.count <= 1)).toBe(true);
    });
    expect(logged).not.toHaveBeenCalled();
  } finally {
    logged.mockRestore();
  }
});

test("unknown outcome: a connected document says when IndexedDB refuses to keep edits", async () => {
  const realStorage = globalThis.indexedDB;
  const artifact = artifactId();
  const server = new Y.Doc();
  const logged = quietConsoleError();
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
  try {
    await withProvider(artifact, async ({ pending, socket: opened, statuses, synced }) => {
      const socket = await opened(0);
      serveInYgoOrder(socket, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      expect(statuses.at(-1)).toBe("connected");
      await waitFor(() =>
        expect(pending).toEqual([{ count: 0, kept: 0, readOnly: false, stored: false }])
      );
      const dot = render(
        createElement(ConnectionDot, {
          artifactId: artifact,
          connection: "connected",
          pending: pending.at(-1),
        })
      );
      try {
        expect(dot.getByText("Edits typed now will not survive a reload.")).toBeVisible();
      } finally {
        dot.unmount();
      }
    });
  } finally {
    server.destroy();
    Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: realStorage });
    logged.mockRestore();
  }
});

/** Lets the provider's promise chain (a socket's open, its retry's wait, then its attempt) run. */
async function settle(): Promise<void> {
  for (let i = 0; i < 10; i += 1) await Promise.resolve();
}

test("a document's first connect opens at once, and each reconnect after a server close waits a fresh draw of the 2 s spread", async () => {
  const artifact = artifactId();
  try {
    await withProvider(
      artifact,
      async ({ draw }) => {
        // The page's first connect waits nothing, whatever the draw would be.
        expect(OpenSocket.opened).toHaveLength(1);

        // The socket opens with the draw at 0.5: the reconnect after it waits 0.5 of 2 s.
        jest.useFakeTimers();
        draw(0.5);
        await settle();
        const first = OpenSocket.opened[0] as OpenSocket;
        first.receive(authenticatedFrame("read-write", artifact));
        // Dispatch restarts: the server closes the socket.
        first.drop();
        await settle();
        expect(OpenSocket.opened).toHaveLength(1);
        jest.advanceTimersByTime(999);
        await settle();
        expect(OpenSocket.opened).toHaveLength(1);
        // The next socket opens with a fresh draw: 0.25 of 2 s.
        draw(0.25);
        jest.advanceTimersByTime(1);
        await settle();
        expect(OpenSocket.opened).toHaveLength(2);

        const second = OpenSocket.opened[1] as OpenSocket;
        second.receive(authenticatedFrame("read-write", artifact));
        second.drop();
        await settle();
        jest.advanceTimersByTime(499);
        await settle();
        expect(OpenSocket.opened).toHaveLength(2);
        jest.advanceTimersByTime(1);
        await settle();
        expect(OpenSocket.opened).toHaveLength(3);
      },
      0.999
    );
  } finally {
    jest.useRealTimers();
  }
});

// The server holds a page's socket to the document's count of deletes (`delete_count`), so the
// page sends the count its admission's read answered, with every socket it opens; a read that
// answered none sends none, rather than the word "undefined", which the server would refuse.
test.each([
  [0, "0"],
  [3, "3"],
  [undefined, null],
] as const)(
  "the socket's URL carries the count of deletes %p as delete_count %p",
  async (count, sent) => {
    await withProvider(
      artifactId(),
      async () => {
        await waitFor(() => expect(OpenSocket.opened).toHaveLength(1));
        const query = new URL((OpenSocket.opened[0] as OpenSocket).url).searchParams;
        expect(query.get("delete_count")).toBe(sent);
        expect(query.get("schema_version")).toBe("1");
      },
      0,
      OpenSocket,
      count
    );
  }
);

// The close the server sends a page whose count is below the document's is the server's decision,
// not a dropped connection: the provider would reconnect with the same count, and be refused
// again, so it stops, and the host, told once, reads the document again.
test("a close with the deleted code stops the provider's reconnect and tells the host once", async () => {
  const artifact = artifactId();
  try {
    await withProvider(
      artifact,
      async ({ deletedSinceOpened }) => {
        jest.useFakeTimers();
        await settle();
        const first = OpenSocket.opened[0] as OpenSocket;
        first.receive(authenticatedFrame("read-write", artifact));
        first.closeWith(DOCUMENT_DELETED_CLOSE_CODE);
        await settle();
        expect(deletedSinceOpened()).toBe(1);
        jest.advanceTimersByTime(60_000);
        await settle();
        expect(OpenSocket.opened).toHaveLength(1);
        expect(deletedSinceOpened()).toBe(1);
      },
      0.999
    );
  } finally {
    jest.useRealTimers();
  }
});

// The control of the row above: any other close is a dropped connection, which the provider
// answers by reconnecting and which the host is not told of.
test("a close with another code reconnects and tells the host nothing", async () => {
  const artifact = artifactId();
  try {
    await withProvider(
      artifact,
      async ({ deletedSinceOpened }) => {
        jest.useFakeTimers();
        await settle();
        const first = OpenSocket.opened[0] as OpenSocket;
        first.receive(authenticatedFrame("read-write", artifact));
        first.closeWith(DOCUMENT_DELETED_CLOSE_CODE + 1);
        await settle();
        jest.advanceTimersByTime(60_000);
        await settle();
        expect(OpenSocket.opened).toHaveLength(2);
        expect(deletedSinceOpened()).toBe(0);
      },
      0.999
    );
  } finally {
    jest.useRealTimers();
  }
});

test("the notice of an update refusal says the last edit was not saved and is kept in this browser, and how many later edits built on it", () => {
  const state = { count: 0, kept: 0, readOnly: false, stored: true };
  const first = "Your last edit was not saved: it holds content this document does not take.";
  expect(pendingNotice("connected", { ...state, refused: 1 })).toBe(
    `${first} It is kept in this browser.`
  );
  expect(pendingNotice("offline", { ...state, refused: 1 })).toBe(
    `${first} It is kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 2 })).toBe(
    `${first} 1 later edit that builds on it was not saved either. Both are kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 3 })).toBe(
    `${first} 2 later edits that build on it were not saved either. All are kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 0 })).toBeUndefined();
});

// An edit whose own write the store had refused is in no row, and a store that cannot be read
// keeps nothing, so the refusal cannot keep such an edit.
test("the notice of an update refusal says how many of its edits are kept where the store keeps only some or none", () => {
  const state = { count: 0, kept: 0, readOnly: false, stored: true };
  const first = "Your last edit was not saved: it holds content this document does not take.";
  expect(pendingNotice("connected", { ...state, refused: 3, refusedKept: 2 })).toBe(
    `${first} 2 later edits that build on it were not saved either. 2 of them are kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 2, refusedKept: 1 })).toBe(
    `${first} 1 later edit that builds on it was not saved either. 1 of them is kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 1, refusedKept: 0 })).toBe(
    `${first} It could not be kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 2, refusedKept: 0 })).toBe(
    `${first} 1 later edit that builds on it was not saved either. Neither could be kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 3, refusedKept: 0 })).toBe(
    `${first} 2 later edits that build on it were not saved either. None could be kept in this browser.`
  );
});

// An edit only this tab's memory keeps is lost at a reload, so the notice says it is kept in this
// tab, and an edit the store keeps that it is kept in this browser.
test("the notice of an update refusal says which of its edits are kept in this tab and which in this browser", () => {
  const state = { count: 0, kept: 0, readOnly: false, stored: true };
  const first = "Your last edit was not saved: it holds content this document does not take.";
  expect(
    pendingNotice("connected", { ...state, refused: 1, refusedKept: 1, refusedKeptInTab: 1 })
  ).toBe(`${first} It is kept in this tab.`);
  expect(
    pendingNotice("connected", { ...state, refused: 2, refusedKept: 2, refusedKeptInTab: 2 })
  ).toBe(
    `${first} 1 later edit that builds on it was not saved either. Both are kept in this tab.`
  );
  expect(
    pendingNotice("connected", { ...state, refused: 3, refusedKept: 2, refusedKeptInTab: 2 })
  ).toBe(
    `${first} 2 later edits that build on it were not saved either. 2 of them are kept in this tab.`
  );
  expect(
    pendingNotice("connected", { ...state, refused: 3, refusedKept: 3, refusedKeptInTab: 1 })
  ).toBe(
    `${first} 2 later edits that build on it were not saved either. 2 of them are kept in this browser and 1 in this tab.`
  );
  expect(
    pendingNotice("connected", { ...state, refused: 2, refusedKept: 2, refusedKeptInTab: 0 })
  ).toBe(
    `${first} 1 later edit that builds on it was not saved either. Both are kept in this browser.`
  );
});

// The notices of edits still at risk come before the refusal's, which reports edits already lost.
test("the notice of edits still at risk comes before the notice of an update refusal", () => {
  const state = { count: 2, kept: 1, readOnly: false, stored: true, refused: 1 };
  const refusal =
    "Your last edit was not saved: it holds content this document does not take. It is kept in this browser.";
  expect(pendingNotice("offline", state)).toBe(
    "2 edits saved in this browser, not confirmed by Dispatch yet."
  );
  expect(pendingNotice("connecting", state)).toBe(
    "2 edits saved in this browser, not confirmed by Dispatch yet."
  );
  expect(pendingNotice("connected", state)).toBe(refusal);
  // A read-only document with no unsent edit still says what the refusal cost.
  expect(pendingNotice("connected", { ...state, count: 0, readOnly: true })).toBe(refusal);
});

test("each notice that can outlast an update refusal is followed by the refusal's notice, and how many later edits built on it", () => {
  const base = { count: 0, kept: 0, readOnly: false, stored: true };
  const readOnly = "2 edits saved in this browser can't be sent: this document is read-only.";
  const unkept = "Edits typed now will not survive a reload.";
  const standing: [ShownPending, string][] = [
    [{ ...base, count: 2, readOnly: true }, readOnly],
    [{ ...base, count: 2, readOnly: true, stored: false }, readOnly],
    [{ ...base, stored: false }, unkept],
    [{ ...base, count: 2, stored: false }, unkept],
  ];
  const first = "Your last edit was not saved: it holds content this document does not take.";
  for (const [state, notice] of standing) {
    for (const shown of ["connecting", "connected", "offline"] satisfies ConnectionState[]) {
      expect(pendingNotice(shown, state)).toBe(notice);
      expect(pendingNotice(shown, { ...state, refused: 0 })).toBe(notice);
      expect(pendingNotice(shown, { ...state, refused: 1 })).toBe(
        `${notice} ${first} It is kept in this browser.`
      );
      expect(pendingNotice(shown, { ...state, refused: 2 })).toBe(
        `${notice} ${first} 1 later edit that builds on it was not saved either. Both are kept in this browser.`
      );
      expect(pendingNotice(shown, { ...state, refused: 4 })).toBe(
        `${notice} ${first} 3 later edits that build on it were not saved either. All are kept in this browser.`
      );
    }
  }
});

/** The server's refusal of an update: its message naming `seed`, SyncStatus(0) for the frame, and
 *  the close. */
function refuseUpdate(socket: OpenSocket, name: string, seed: [client: number, clock: number][]) {
  socket.receive(
    statelessFrame(`${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}${JSON.stringify(seed)}`, name)
  );
  socket.receive(syncStatusFrame(false, name));
  socket.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);
}

/** Every SyncStep2 and Update payload a socket wrote. */
function payloadsOf(socket: OpenSocket, name: string): Uint8Array[] {
  return [...syncPayloads(socket, name, 1), ...syncPayloads(socket, name, 2)];
}

/** The keys of the rows a document's store would restore: every row but those that park. */
async function sendableKeys(artifact: string): Promise<PendingKey[]> {
  return (await (await storeFor(artifact, -1)).restoreRows()).map((row) => row.key);
}

/**
 * Stores the rows earlier pages left: A, which builds on nothing new; R, a block of its own the
 * server refuses; C, which R's page typed after R into another block; B, a second page's row typed
 * into R's block; and D, a third page's row on the block that stood before R. The client ids put
 * each row after what it builds on in the restore's key order.
 */
async function storeRefusalRows(artifact: string, server: Y.Doc) {
  const first = browserDoc(1001, server);
  const a = changeOf(first, (doc) => typeInto(doc, " a"));
  const refusedAt = Y.getState(first.store, 1001);
  const r = changeOf(first, (doc) => appendParagraph(doc, "refused"));
  const c = changeOf(first, (doc) => typeInto(doc, " c"));
  const b = changeOf(browserDoc(1002, first), (doc) => {
    const block = doc.getXmlFragment("prosemirror").get(1);
    const text = block instanceof Y.XmlElement ? block.get(0) : undefined;
    if (!(text instanceof Y.XmlText)) {
      throw new Error("the refused block is a paragraph of text");
    }
    text.insert(text.length, " b");
  });
  const d = changeOf(browserDoc(1003, server), (doc) => typeInto(doc, " d"));
  const keys = {
    a: await storedRow(artifact, 1001, a),
    r: await storedRow(artifact, 1001, r),
    c: await storedRow(artifact, 1001, c),
    b: await storedRow(artifact, 1002, b),
    d: await storedRow(artifact, 1003, d),
  };
  return { keys, refusedAt, updates: { a, b, c, d, r } };
}

test("a refused update stops the connection, which parks the refused row, its page's later rows and the rows built on it, keeps every other row, and the next connection sends none of them", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { keys, refusedAt, updates } = await storeRefusalRows(artifact, server);
  let notice: string | undefined;
  await withProvider(artifact, async ({ pending, refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    // The restore sends each row in an Update frame of its own, as the bytes it was stored as.
    await waitFor(() =>
      expect(syncPayloads(first, artifact, 2)).toEqual([
        updates.a,
        updates.r,
        updates.c,
        updates.b,
        updates.d,
      ])
    );
    // The room takes A, and refuses R.
    Y.applyUpdate(server, updates.a);
    first.receive(syncStatusFrame(true, artifact));
    refuseUpdate(first, artifact, [[1001, refusedAt]]);

    expect(refused).toHaveLength(1);
    const answered = await refused[0];
    expect(answered).toEqual({ changed: true, dropped: 3, kept: 3, keptInTab: 0 });
    const dropped = answered?.dropped;
    const rows = await rowsOf(artifact);
    const sendable = await sendableKeys(artifact);
    // The room took A, so its answer cleared A's row; D is still to send.
    expect(rows).not.toContainEqual(keys.a);
    expect(sendable).toContainEqual(keys.d);
    for (const key of [keys.r, keys.c, keys.b]) {
      expect(rows).toContainEqual(key);
      expect(sendable).not.toContainEqual(key);
    }
    await settle();
    expect(OpenSocket.opened).toHaveLength(1);
    const state = pending.at(-1);
    notice =
      state === undefined ? undefined : pendingNotice("connected", { ...state, refused: dropped });
  });
  expect(notice).toBe(
    "Your last edit was not saved: it holds content this document does not take. 2 later edits that build on it were not saved either. All are kept in this browser."
  );

  // The host reads the document again: a new document over a new connection.
  await withProvider(artifact, async ({ refused, socket, synced }) => {
    const next = await socket(0);
    serveInYgoOrder(next, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    await waitFor(() => expect(syncPayloads(next, artifact, 2)).toContainEqual(updates.d));
    expect(
      payloadsOf(next, artifact).some(
        (update) => carries(update, 1001, refusedAt) || carries(update, 1002)
      )
    ).toBe(false);
    expect(refused).toEqual([]);
  });
});

test("a refused reconnect SyncStep2 that holds every row parks what the refusal message names, as a refused Update does", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { keys, refusedAt } = await storeRefusalRows(artifact, server);
  await withProvider(artifact, async ({ refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(5));
    // The socket drops before the room answers a row; the reconnect's SyncStep2 carries them all.
    first.drop();
    const second = await socket(1);
    second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
    second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
    second.receive(awarenessFrame(artifact));
    second.receive(authenticatedFrame("read-write", artifact));
    const step2 = syncPayloads(second, artifact, 1).at(-1);
    expect(step2 !== undefined && carries(step2, 1001, refusedAt)).toBe(true);

    refuseUpdate(second, artifact, [[1001, refusedAt]]);

    expect(await refused[0]).toEqual({ changed: true, dropped: 3, kept: 3, keptInTab: 0 });
    const rows = await rowsOf(artifact);
    const sendable = await sendableKeys(artifact);
    expect(sendable).toContainEqual(keys.a);
    expect(sendable).toContainEqual(keys.d);
    for (const key of [keys.r, keys.c, keys.b]) {
      expect(rows).toContainEqual(key);
      expect(sendable).not.toContainEqual(key);
    }
  });
});

test("a close with another code, a 4413 with another reason and a refusal close whose message names nothing park no row", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const logged = quietConsoleError();
  try {
    await withProvider(artifact, async ({ connection, refused, socket }) => {
      serveInYgoOrder(await socket(0), server, "read-write", artifact);
      const doc = connection.doc;
      typeInto(doc, " kept");
      const kept: PendingKey[] = [newFormKey(artifact, doc.clientID, 1)];
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual(kept));

      (await socket(0)).closeWith(4400, "another code");
      (await socket(1)).closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_TOO_LARGE_CLOSE_REASON);
      const third = await socket(2);
      expect(refused).toEqual([]);
      third.receive(
        statelessFrame(`${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}[[${doc.clientID},0]]`, artifact)
      );
      third.receive(statelessFrame(`${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}[[1,"x"]]`, artifact));
      third.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);

      expect(refused).toHaveLength(1);
      expect(await refused[0]).toEqual({ changed: false, dropped: 0, kept: 0, keptInTab: 0 });
      expect(await rowsOf(artifact)).toEqual(kept);
      await settle();
      expect(OpenSocket.opened).toHaveLength(3);
    });
    expect(logged).toHaveBeenCalledWith(
      "The document server's refusal message names no update",
      `${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}[[1,"x"]]`
    );
  } finally {
    logged.mockRestore();
  }
});

test("a page that restores another tab's refused row sends it once, parks it at the refusal, and its next connection sends nothing of it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const refusedRow = changeOf(browserDoc(9001, server), (doc) => appendParagraph(doc, "refused"));
  const refusedKey = await storedRow(artifact, 9001, refusedRow);
  await withProvider(artifact, async ({ refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(syncPayloads(first, artifact, 2)).toEqual([refusedRow]));
    refuseUpdate(first, artifact, [[9001, 0]]);
    expect(await refused[0]).toEqual({ changed: true, dropped: 1, kept: 1, keptInTab: 0 });
  });
  await withProvider(artifact, async ({ outsideSchema, refused, socket, synced }) => {
    const next = await socket(0);
    serveInYgoOrder(next, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    answerUpdates(next, server, artifact);
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([refusedKey]));
    expect(await sendableKeys(artifact)).toEqual([]);
    expect(payloadsOf(next, artifact).some((update) => carries(update, 9001))).toBe(false);
    expect(refused).toEqual([]);
    expect(outsideSchema()).toBe(0);
  });
});

// The editor's repair: y-prosemirror deletes an element the editor's schema cannot build
// (`createNodeFromYElement`), in a transaction of its own. A pending row that puts a bullet list
// inside a requirement makes the requirement such an element, so the editor deletes the whole
// requirement, the person's text among it.

/** The requirement of a `serverWithRequirement` document. */
function requirementIn(doc: Y.Doc): Y.XmlElement {
  const requirement = doc
    .getXmlFragment("prosemirror")
    .toArray()
    .find(
      (node): node is Y.XmlElement =>
        node instanceof Y.XmlElement && node.nodeName === "requirement"
    );
  if (requirement === undefined) {
    throw new Error("the document holds a requirement");
  }
  return requirement;
}

/** The ID of the requirement's own item. */
function requirementId(doc: Y.Doc): Y.ID {
  const id = requirementIn(doc)._item?.id;
  if (id === undefined) {
    throw new Error("the requirement is an item of the document");
  }
  return id;
}

/** An update by client `clientId` over `base` that puts a bullet list in the requirement: content
 *  a manifest that reads the requirement's list-bearing shape admits, and the page's of a build
 *  that does not, never. */
function listInRequirement(clientId: number, base: Y.Doc): Uint8Array {
  return changeOf(browserDoc(clientId, base), (doc) => {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("A listed line.")]);
    const item = new Y.XmlElement("list_item");
    item.insert(0, [paragraph]);
    const list = new Y.XmlElement("bullet_list");
    list.insert(0, [item]);
    const requirement = requirementIn(doc);
    requirement.insert(requirement.length, [list]);
  });
}

/** An update by client `clientId` over `base` that puts a bare list item in the requirement:
 *  content no rule of the Proof schema admits, a content shape's wider one among them. */
function bareItemInRequirement(clientId: number, base: Y.Doc): Uint8Array {
  return changeOf(browserDoc(clientId, base), (doc) => {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("A listed line.")]);
    const item = new Y.XmlElement("list_item");
    item.insert(0, [paragraph]);
    const requirement = requirementIn(doc);
    requirement.insert(requirement.length, [item]);
  });
}

/** Whether `update` deletes the item `id`. */
function deletesItem(update: Uint8Array, id: Y.ID): boolean {
  return (
    Y.decodeUpdate(update)
      .ds.clients.get(id.client)
      ?.some((range) => range.clock <= id.clock && id.clock < range.clock + range.len) ?? false
  );
}

/** Mounts the page's editor over `doc`, of the page's manifest or `blockSchema`, as ProofDocument
 *  does once the first sync's restore has run, and answers what takes it down again. */
async function mountEditor(
  doc: Y.Doc,
  blockSchema: BlockSchema = compiledBlockSchema
): Promise<() => Promise<void>> {
  const root = document.body.appendChild(document.createElement("div"));
  const editor = await createEditor(root, {
    awareness: null,
    blockSchema,
    // This row reads the document the editor keeps, never its decision blocks.
    onAskBlockHosts: () => {},
    // No picture in this row's document, so nothing ever asks for a latest version.
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: doc,
  });
  return async () => {
    await editor.destroy();
    root.remove();
  };
}

test("the editor's repair of a requirement a restored row broke is never written, a reconnect's SyncStep2 carries the row without it, and the refusal's recovery row keeps the requirement", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement();
  const requirement = requirementId(server);
  const invalid = bareItemInRequirement(9101, server);
  await storedRow(artifact, 9101, invalid);
  await withProvider(artifact, async ({ connection, refused, socket, synced }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    expect(syncPayloads(first, artifact, 2)).toEqual([invalid]);
    const unmount = await mountEditor(connection.doc);
    try {
      // The editor cannot build a requirement holding a bare list item, which no rule of it
      // admits, so it deletes the requirement.
      expect(connection.doc.getXmlFragment("prosemirror").toString()).not.toContain("<requirement");
      expect(deletesItem(Y.encodeStateAsUpdate(connection.doc), requirement)).toBe(true);
      await settle();
      // No frame the page wrote deletes it.
      expect(payloadsOf(first, artifact).some((update) => deletesItem(update, requirement))).toBe(
        false
      );

      // The socket drops before the room answers the row; the reconnect's SyncStep2 carries it.
      first.drop();
      const second = await socket(1);
      second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
      const step2 = syncPayloads(second, artifact, 1).at(-1);
      if (step2 === undefined) {
        throw new Error("the provider answers the server's SyncStep1 with a SyncStep2");
      }
      expect(carries(step2, 9101)).toBe(true);
      expect(deletesItem(step2, requirement)).toBe(false);
      const taken = browserDoc(9102, server);
      Y.applyUpdate(taken, step2);
      expect(requirementIn(taken).toString()).toContain("A listed line.");
      second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      second.receive(awarenessFrame(artifact));
      second.receive(authenticatedFrame("read-write", artifact));

      refuseUpdate(second, artifact, [[9101, 0]]);

      expect(await refused[0]).toEqual({ changed: true, dropped: 1, kept: 1, keptInTab: 0 });
      const rows = await (await storeFor(artifact, -1)).restoreRows();
      const recovery = rows.find((row) => row.kind === "recovery");
      const recovered = browserDoc(9103, server);
      Y.applyUpdate(recovered, recovery?.update ?? Uint8Array.of(0, 0));
      expect(recovered.getXmlFragment("prosemirror").toString()).toBe(
        server.getXmlFragment("prosemirror").toString()
      );
    } finally {
      await unmount();
    }
  });
});

test("the editor's repair of a requirement the server sent broken, with no edit unanswered, is written and deletes it", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement();
  const requirement = requirementId(server);
  Y.applyUpdate(server, bareItemInRequirement(9201, server));
  await withProvider(artifact, async ({ connection, socket, synced }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    const unmount = await mountEditor(connection.doc);
    // The pending sync stores no repair, so it logs the server's answer to one as an answer to
    // an update it did not store; the preload's `afterEach` puts `console.error` back.
    quietConsoleError();
    try {
      await waitFor(() =>
        expect(
          syncPayloads(first, artifact, 2).some((update) => deletesItem(update, requirement))
        ).toBe(true)
      );
      answerUpdates(first, server, artifact);
      expect(server.getXmlFragment("prosemirror").toString()).not.toContain("<requirement");
    } finally {
      await unmount();
    }
  });
});

test("the editor keeps a list-bearing requirement the server sent and writes no repair", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement();
  const requirement = requirementId(server);
  Y.applyUpdate(server, listInRequirement(9301, server));
  await withProvider(artifact, async ({ connection, socket, synced }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    const unmount = await mountEditor(connection.doc, readerManifest);
    try {
      await settle();
      expect(requirementIn(connection.doc).toString()).toContain("A listed line.");
      expect(deletesItem(Y.encodeStateAsUpdate(connection.doc), requirement)).toBe(false);
      expect(payloadsOf(first, artifact).some((update) => deletesItem(update, requirement))).toBe(
        false
      );
    } finally {
      await unmount();
    }
  });
});

// A transport that called `provider.connect()` would broadcast the edit to the second tab.
test("a second tab on the document receives nothing of an update the server refuses from the first, since the provider's broadcast channel stays inert", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await withProvider(artifact, async ({ connection, refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    const connect = await loadDocumentTransport();
    const other = connect(artifact, {
      deleteCount: undefined,
      onAdmission() {},
      onDeletedSinceOpened() {},
      onOutsideSchema() {},
      onPending() {},
      onStatus() {},
      onSynced() {},
      onUpdateRefused() {},
      writer: { document: undefined, login: undefined },
      schemaCreatable: 1,
      blockSchema: { types: [], version: 1 },
    });
    try {
      const second = await socket(1);
      serveInYgoOrder(second, server, "read-write", artifact);
      const doc = connection.doc;
      const refusedAt = Y.getState(doc.store, doc.clientID);
      appendParagraph(doc, "refused");
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
      expect(other.doc.getXmlFragment("prosemirror").toString()).not.toContain("refused");

      refuseUpdate(first, artifact, [[doc.clientID, refusedAt]]);

      expect(await refused[0]).toEqual({ changed: true, dropped: 1, kept: 1, keptInTab: 0 });
      await settle();
      expect(other.doc.getXmlFragment("prosemirror").toString()).not.toContain("refused");
      expect(syncPayloads(second, artifact, 2)).toEqual([]);
    } finally {
      other.destroy();
    }
  });
});

test("a reconnect's early Update that parks on the room is cleared by its answer 1, and nothing is refused or dropped", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await withProvider(
    artifact,
    async ({ connection, outsideSchema, refused, socket }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      const doc = connection.doc;
      // P reaches the first socket, which drops before the room takes it.
      typeInto(doc, " p");
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
      first.drop();
      // U, typed while the socket is down, builds on P and waits in the provider's queue.
      typeInto(doc, " u");
      await waitFor(async () => expect(await rowsOf(artifact)).toHaveLength(2));
      const second = await socket(1);
      second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
      expect(syncPayloads(second, artifact, 2)).toHaveLength(1);

      // The room lacks P, so U parks, and the room answers a parked update 1.
      second.receive(syncStatusFrame(true, artifact));
      await waitFor(async () =>
        expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)])
      );
      second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      second.receive(awarenessFrame(artifact));
      second.receive(authenticatedFrame("read-write", artifact));
      // The SyncStep2 the provider answered the room's SyncStep1 with carries P.
      second.receive(syncStatusFrame(true, artifact));
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
      expect(refused).toEqual([]);
      expect(outsideSchema()).toBe(0);
    },
    0.05
  );
});

test("a page with no IndexedDB keeps its rows in memory through a refusal, says what the refusal cost, and its next connection sends the independent edit and nothing of the refused one or the one after it", async () => {
  const realStorage = globalThis.indexedDB;
  const logged = quietConsoleError();
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    let independent: Uint8Array | undefined;
    let client = 0;
    let refusedAt = 0;
    let cost: Pick<ShownPending, "refused" | "refusedKept" | "refusedKeptInTab"> = {};
    // The notices the page shows from the refusal on, as the host computes them: the last pending
    // state the provider reported, with what the refusal cost.
    const notices: (string | undefined)[] = [];
    await withProvider(artifact, async ({ connection, pending, refused, socket }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      const doc = connection.doc;
      client = doc.clientID;
      typeInto(doc, " a");
      refusedAt = Y.getState(doc.store, client);
      appendParagraph(doc, "refused");
      typeInto(doc, " b");
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(3));
      independent = syncPayloads(first, artifact, 2)[0];
      // The room fails to store A, and refuses R.
      first.receive(syncStatusFrame(false, artifact));
      refuseUpdate(first, artifact, [[client, refusedAt]]);
      const answered = await refused[0];
      // A store in memory keeps both kept edits in this tab alone, which a reload loses.
      expect(answered).toEqual({ changed: true, dropped: 2, kept: 2, keptInTab: 2 });
      cost = {
        refused: answered?.dropped,
        refusedKept: answered?.kept,
        refusedKeptInTab: answered?.keptInTab,
      };
      // The page reads the document again, still showing this connection's last state.
      const state = pending.at(-1);
      notices.push(
        state === undefined ? undefined : pendingNotice("connecting", { ...state, ...cost })
      );
    });
    if (independent === undefined) {
      throw new Error("the first connection sent the independent edit");
    }
    const savedIndependent = independent;
    await withProvider(artifact, async ({ pending, socket, synced }) => {
      const next = await socket(0);
      serveInYgoOrder(next, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      await waitFor(() => expect(syncPayloads(next, artifact, 2)).toContainEqual(savedIndependent));
      expect(payloadsOf(next, artifact).some((update) => carries(update, client, refusedAt))).toBe(
        false
      );
      expect(pending.at(-1)).toMatchObject({ stored: false });
      // The page keeps the refusal's count through the states the next connection reports.
      const state = pending.at(-1);
      notices.push(
        state === undefined ? undefined : pendingNotice("connected", { ...state, ...cost })
      );
    });
    const told =
      "Edits typed now will not survive a reload. Your last edit was not saved: it holds content this document does not take. 1 later edit that builds on it was not saved either. Both are kept in this tab.";
    expect(notices).toEqual([told, told]);
  } finally {
    Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: realStorage });
    logged.mockRestore();
  }
});

test("a recovery row built on a history a rebuild replaced parks when the server closes the socket as rebuilt, and the next connection sends nothing of it", async () => {
  const artifact = artifactId();
  const recovered = browserDoc(8201, serverWith("shared", 100));
  typeInto(recovered, " recovered");
  await (await storeFor(artifact, 8201)).replace({
    add: [{ kind: "recovery", update: Y.encodeStateAsUpdate(recovered) }],
    park: [],
  });
  const recoveryKey = newFormKey(artifact, 8201, 1);
  const rebuilt = serverWith("shared", 200);
  await withProvider(
    artifact,
    async ({ connection, outsideSchema, pending, socket, whenOutsideSchema }) => {
      // The page tears the connection down as the server's refusal reaches it.
      whenOutsideSchema(() => connection.destroy());
      const first = await socket(0);
      serveInYgoOrder(first, rebuilt, "read-write", artifact);
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
      // The room refuses the history its rebuild replaced.
      first.receive(syncStatusFrame(false, artifact));
      first.closeWith(DOCUMENT_SCHEMA_CLOSE_CODE, DOCUMENT_REBUILT_CLOSE_REASON);

      await waitFor(() => expect(outsideSchema()).toBe(1));
      // The park committed and was reported before the host was told to read the document again.
      expect(await rowsOf(artifact)).toEqual([recoveryKey]);
      expect(pending.at(-1)?.kept).toBe(1);
    }
  );
  await withProvider(artifact, async ({ outsideSchema, socket, synced }) => {
    const next = await socket(0);
    serveInYgoOrder(next, rebuilt, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    expect(syncPayloads(next, artifact, 2)).toEqual([]);
    expect(outsideSchema()).toBe(0);
  });
});

test("an update the room parks and answers 1 is cleared, and the page hears nothing more of it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await withProvider(artifact, async ({ connection, outsideSchema, refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    typeInto(connection.doc, " parked");
    await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
    // The room parks the update and answers 1; a later landing refuses it on the server alone.
    first.receive(syncStatusFrame(true, artifact));
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
    await settle();
    expect(refused).toEqual([]);
    expect(outsideSchema()).toBe(0);
    expect(OpenSocket.opened).toHaveLength(1);
    expect(paragraphText(connection.doc).toString()).toBe("shared parked");
  });
});

/**
 * Holds a readwrite transaction on the store of this release's pending rows open
 * (`dispatch-pending-rows`), where the refusal's transaction writes, so each later write of the
 * store waits behind it, until the answer lets it end.
 */
async function holdTheStore(): Promise<() => Promise<void>> {
  const opened = Promise.withResolvers<IDBDatabase>();
  const request = indexedDB.open("dispatch-pending-rows", 1);
  request.onsuccess = () => opened.resolve(request.result);
  request.onerror = () => opened.reject(request.error);
  const database = await opened.promise;
  const transaction = database.transaction("edits", "readwrite");
  const store = transaction.objectStore("edits");
  let holding = true;
  const keepOpen = () => {
    if (holding) {
      store.count().onsuccess = keepOpen;
    }
  };
  keepOpen();
  const ended = Promise.withResolvers<void>();
  transaction.oncomplete = () => ended.resolve();
  return async () => {
    holding = false;
    await ended.promise;
    database.close();
  };
}

test("an edit typed while the refusal's IndexedDB transaction is held open is in no row and never sent, and the page says what was not saved and is kept", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  let holdNextRead = false;
  let release: (() => Promise<void>) | undefined;
  const held = Promise.withResolvers<void>();
  // The refusal reads the rows, then creates its one transaction at once: the store is held from
  // that read on, so the transaction is created and waits behind the hold.
  const realStart = transport.startPendingSync;
  const started = spyOn(transport, "startPendingSync").mockImplementation((options) =>
    realStart({
      ...options,
      store: options.store.then(
        (edits) =>
          edits && {
            ...edits,
            async restoreRows() {
              const rows = await edits.restoreRows();
              if (holdNextRead) {
                holdNextRead = false;
                release = await holdTheStore();
              }
              return rows;
            },
            replace(...args: Parameters<transport.PendingEdits["replace"]>) {
              const committed = edits.replace(...args);
              held.resolve();
              return committed;
            },
          }
      ),
    })
  );
  let client = 0;
  let refusedAt = 0;
  let typedAt = 0;
  let notice: string | undefined;
  try {
    await withProvider(artifact, async ({ connection, pending, refused, socket }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      const doc = connection.doc;
      client = doc.clientID;
      refusedAt = Y.getState(doc.store, client);
      appendParagraph(doc, "refused");
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
      await waitFor(async () => expect(await rowsOf(artifact)).toHaveLength(1));

      holdNextRead = true;
      refuseUpdate(first, artifact, [[client, refusedAt]]);
      await settled("the refusal's drop to reach the held store", held.promise);
      typedAt = Y.getState(doc.store, client);
      typeInto(doc, " typed while held");
      await release?.();

      const answered = await refused[0];
      expect(answered).toEqual({ changed: true, dropped: 1, kept: 1, keptInTab: 0 });
      const dropped = answered?.dropped;
      const rows = await (await storeFor(artifact, -1)).restoreRows();
      expect(rows.some((row) => carries(row.update, client, typedAt))).toBe(false);
      const state = pending.at(-1);
      notice =
        state === undefined
          ? undefined
          : pendingNotice("connected", { ...state, refused: dropped });
    });
    expect(notice).toBe(
      "Your last edit was not saved: it holds content this document does not take. It is kept in this browser."
    );

    // The reload sends neither the refused update nor what was typed while the store was held.
    await withProvider(artifact, async ({ socket, synced }) => {
      const next = await socket(0);
      serveInYgoOrder(next, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      answerUpdates(next, server, artifact);
      await waitFor(async () =>
        expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)])
      );
      expect(payloadsOf(next, artifact).some((update) => carries(update, client, refusedAt))).toBe(
        false
      );
    });
  } finally {
    started.mockRestore();
    await release?.();
  }
});

test("an update the room answers 0 with no close keeps its row, and a reconnect and a reload send the same update again", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  let typed: Uint8Array | undefined;
  let client = 0;
  await withProvider(artifact, async ({ connection, refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    client = connection.doc.clientID;
    typeInto(connection.doc, " kept");
    await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
    typed = syncPayloads(first, artifact, 2)[0];
    first.receive(syncStatusFrame(false, artifact));
    await waitFor(async () =>
      expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)])
    );
    await settle();
    expect(OpenSocket.opened).toHaveLength(1);

    // The reconnect answers the room's SyncStep1 with the same update, which the room answers 0.
    first.drop();
    const second = await socket(1);
    second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
    expect(syncPayloads(second, artifact, 1).at(-1)).toEqual(typed);
    second.receive(syncStatusFrame(false, artifact));
    await settle();
    expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)]);
    expect(refused).toEqual([]);
  });

  if (typed === undefined) {
    throw new Error("the first connection sent the pending edit");
  }
  const savedTyping = typed;
  await withProvider(artifact, async ({ socket }) => {
    const next = await socket(0);
    serveInYgoOrder(next, server, "read-write", artifact);
    await waitFor(() => expect(syncPayloads(next, artifact, 2)).toEqual([savedTyping]));
    next.receive(syncStatusFrame(false, artifact));
    await settle();
    expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)]);
  });
});

test("unknown outcome: a connected document whose every edit is acknowledged within half a second names no unconfirmed edit through 35 s of typing", async () => {
  const artifact = artifactId();
  const server = new Y.Doc();
  try {
    await withProvider(artifact, async (harness) => {
      const { connection, pending, statuses, synced } = harness;
      const socket = await harness.socket(0);
      serveInYgoOrder(socket, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      expect(statuses.at(-1)).toBe("connected");

      await onFakeClock(async () => {
        // The host draws the indicator again at each pending state it is told of, as the
        // document page does.
        const seen: string[] = [];
        const indicator = () =>
          createElement(ConnectionDot, {
            artifactId: artifact,
            connection: "connected",
            pending: pending.at(-1),
          });
        const dot = render(indicator());
        const drawn = (at: number) => {
          dot.rerender(indicator());
          const text = dot.getByRole("status").textContent ?? "";
          if (text !== "connected") seen.push(`${at} ms: ${text}`);
        };
        try {
          // A keystroke every 200 ms, each acknowledged by the room 400 ms after it was typed:
          // no edit goes unacknowledged for more than half a second, though one always is.
          let answered = 0;
          for (let step = 0; step < 175; step += 1) {
            const at = step * 201;
            typeInto(connection.doc, "x");
            const updates = syncPayloads(socket, artifact, 2);
            expect(updates).toHaveLength(step + 1);
            await onRealTurns(
              () => pending.at(-1)?.count === updates.length - answered,
              "the keystroke is kept"
            );
            drawn(at);
            if (answered < updates.length - 2) {
              Y.applyUpdate(server, updates[answered] as Uint8Array);
              socket.receive(syncStatusFrame(true, artifact));
              answered += 1;
              await onRealTurns(
                () => pending.at(-1)?.count === updates.length - answered,
                "the acknowledged keystroke clears"
              );
              drawn(at);
            }
            await jump(200);
          }
          answerUpdates(socket, server, artifact);
          await onRealTurns(() => pending.at(-1)?.count === 0, "every edit is acknowledged");
          expect(seen).toEqual([]);
        } finally {
          dot.unmount();
        }
      });
    });
  } finally {
    server.destroy();
  }
});

// The creation hold over the real transport: the frame right after Authenticated says whether
// the page may give a document its first list, a hold refusal names what holds it, and the
// editor drawn over the connection declines a first list while it is not allowed, with the
// status corner's line (`creation-hold-line.ts`).

type Held = Extract<CreationHoldShown, { readonly state: "held" }>;

const HELD_BY_A_DAEMON: Held = {
  daemons: [{ cause: "none", project: "legion" }],
  hidden: false,
  roll: false,
  state: "held",
};

/** Puts a bullet list in the requirement of `doc` as the page's own edit, and answers the clock
 *  of the page's client it starts at. */
function typeAList(doc: Y.Doc): number {
  const clock = Y.getState(doc.store, doc.clientID);
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("A listed line.")]);
  const item = new Y.XmlElement("list_item");
  item.insert(0, [paragraph]);
  const list = new Y.XmlElement("bullet_list");
  list.insert(0, [item]);
  const requirement = requirementIn(doc);
  requirement.insert(requirement.length, [list]);
  return clock;
}

/** The server's refusal of an update, with `payload` as its message, as `refuseUpdate` sends one. */
function refuseWith(socket: OpenSocket, name: string, payload: unknown): void {
  socket.receive(
    statelessFrame(`${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}${JSON.stringify(payload)}`, name)
  );
  socket.receive(syncStatusFrame(false, name));
  socket.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);
}

/** What the page shows of the edits a refusal cost: the last pending state and `answered`. */
function shownAfter(pending: PendingState[], answered: RefusalOutcome | undefined): ShownPending {
  return {
    ...(pending.at(-1) ?? { count: 0, kept: 0, readOnly: false, stored: true }),
    refused: answered?.dropped,
    refusedHeld: answered?.held,
    refusedKept: answered?.kept,
    refusedKeptInTab: answered?.keptInTab,
  };
}

/** The headings the panel draws over the rows of `artifact` that park. */
async function keptHeadings(artifact: string): Promise<string[]> {
  const rows = (await readKeptRows(artifact, "alice")).rows.filter((row) => row.parked);
  return keptGroups(rows, { deleteCount: undefined, kind: "live" }, false).map(
    (group) => group.heading
  );
}

/** A page's list in a requirement, sent on a socket admitted with `word` (none where absent) and
 *  refused with `payload`, made of the page's client and the list's clock: what the host was
 *  handed of it and what the page shows of it. */
async function refusedList(
  word: CreationHoldShown | undefined,
  payload: (client: number, clock: number) => unknown
): Promise<{ answered: RefusalOutcome | undefined; headings: string[]; shown: ShownPending }> {
  const artifact = artifactId();
  const server = serverWithRequirement();
  let answered: RefusalOutcome | undefined;
  let shown: ShownPending | undefined;
  await withProvider(
    artifact,
    async ({ connection, pending, refused, socket }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact, undefined, word);
      const clock = typeAList(connection.doc);
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
      refuseWith(first, artifact, payload(connection.doc.clientID, clock));
      answered = await refused[0];
      shown = shownAfter(pending, answered);
    },
    0,
    OpenSocket,
    undefined,
    compiledBlockSchema
  );
  if (shown === undefined) throw new Error("the host was told of the refusal");
  return { answered, headings: await keptHeadings(artifact), shown };
}

test("the notice for a hold refusal names what holds creation and says the person makes the list again", async () => {
  const { answered, headings, shown } = await refusedList(
    { state: "allowed" },
    (client, clock) => ({
      held: HELD_BY_A_DAEMON,
      items: [[client, clock]],
    })
  );
  expect(answered?.held).toEqual(HELD_BY_A_DAEMON);
  const notice = pendingNotice("connected", shown);
  expect(notice?.startsWith(heldEditWords(HELD_BY_A_DAEMON))).toBe(true);
  expect(notice).not.toBe(pendingNotice("connected", { ...shown, refusedHeld: undefined }));
  // The row keeps the hold, so a reload draws it under the same words.
  expect(headings).toEqual([heldEditWords(HELD_BY_A_DAEMON)]);
});

// The previous release's room admits with no creation word and refuses a first list with its own
// payload, which names no hold: the page keeps the row with the roll's words.
test("a refusal on a socket admitted with no word keeps the row with the roll's words", async () => {
  const { answered, headings, shown } = await refusedList(undefined, (client, clock) => [
    [client, clock],
  ]);
  expect(answered?.held).toEqual(HELD_BY_THE_ROLL);
  const roll = HELD_BY_THE_ROLL as Held;
  expect(pendingNotice("connected", shown)?.startsWith(heldEditWords(roll))).toBe(true);
  expect(headings).toEqual([heldEditWords(roll)]);
});

// Under this release's word a refusal that names no hold is another refusal: the list's row keeps
// that refusal's words, among the rows that no longer fit the document.
test("a refusal with no hold under this release's word keeps its own words", async () => {
  const { answered, headings, shown } = await refusedList(HELD_BY_A_DAEMON, (client, clock) => [
    [client, clock],
  ]);
  expect(answered?.held).toBeUndefined();
  expect(shown.refusedHeld).toBeUndefined();
  expect(headings).toEqual([KEPT_HEADINGS.parked]);
});

/**
 * Mounts the page's editor over `connection` as ProofDocument does once the first sync's restore
 * has run, with the connection's creation hold and the status corner's line, and answers its view
 * and what closes it as the page's teardown does.
 */
async function mountHeldEditor(connection: DocumentConnection) {
  const root = document.body.appendChild(document.createElement("div"));
  const line = creationHoldLine(connection.creation);
  const editor: EditorHandle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    creationHold: line.editor,
    onAskBlockHosts: () => {},
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: connection.doc,
  });
  return {
    async close() {
      act(() => line.close());
      await editor.destroy();
      root.remove();
    },
    view: editor.view,
  };
}

/** The status corner's line. */
function holdLine(): string | null {
  return screen.getByTestId("creation-hold-line").textContent;
}

/**
 * Admits the page with `before` and draws its editor, runs `held` on it, has the periodic re-check
 * close the socket, as it closes one admitted under a creation state that no longer holds, and
 * admits the reconnect with `after`; then runs `then`. No row reloads: one connection, one editor.
 */
async function recheck(
  before: CreationHoldShown,
  after: CreationHoldShown,
  held: (view: EditorHandle["view"]) => void,
  then: (view: EditorHandle["view"]) => void
): Promise<void> {
  const artifact = artifactId();
  const server = serverWithRequirement();
  const shown = render(createElement(CreationHoldLine));
  try {
    await withProvider(
      artifact,
      async ({ connection, socket, synced }) => {
        const first = await socket(0);
        serveInYgoOrder(first, server, "read-write", artifact, undefined, before);
        await waitFor(() => expect(synced()).toBe(true));
        const editor = await mountHeldEditor(connection);
        try {
          held(editor.view);
          first.closeWith(DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE);
          const second = await socket(1);
          act(() => serveInYgoOrder(second, server, "read-write", artifact, undefined, after));
          then(editor.view);
          expect(OpenSocket.opened).toHaveLength(2);
        } finally {
          await editor.close();
        }
      },
      0,
      OpenSocket,
      undefined,
      compiledBlockSchema
    );
  } finally {
    shown.unmount();
  }
}

test("a re-check that holds creation declines the next list with no reload", async () => {
  await recheck(
    { state: "allowed" },
    HELD_BY_A_DAEMON,
    () => expect(holdLine()).toBe(""),
    (view) => {
      act(() => typeInRequirement(view, "- "));
      expect(requirementChildren(view)).toEqual(["paragraph"]);
      expect(holdLine()).toBe(creationHoldWords(HELD_BY_A_DAEMON));
    }
  );
});

test("a re-check that allows creation removes the line", async () => {
  await recheck(
    HELD_BY_A_DAEMON,
    { state: "allowed" },
    (view) => {
      act(() => typeInRequirement(view, "- "));
      expect(requirementChildren(view)).toEqual(["paragraph"]);
      expect(holdLine()).toBe(creationHoldWords(HELD_BY_A_DAEMON));
    },
    (view) => {
      expect(holdLine()).toBe("");
      act(() => typeInRequirement(view, "- "));
      expect(requirementChildren(view)).toContain("bullet_list");
    }
  );
});

test("a changed cause changes the line", async () => {
  const both: Held = {
    daemons: [
      { cause: "none", project: "alpha" },
      { cause: "below", declared: 7, project: "beta" },
    ],
    hidden: false,
    roll: false,
    state: "held",
  };
  const alpha: Held = { ...both, daemons: both.daemons.slice(0, 1) };
  await recheck(
    both,
    alpha,
    (view) => {
      act(() => typeInRequirement(view, "- "));
      expect(holdLine()).toBe(creationHoldWords(both));
    },
    () => expect(holdLine()).toBe(creationHoldWords(alpha))
  );
});

test("the line goes when the editor closes", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement();
  const shown = render(createElement(CreationHoldLine));
  try {
    await withProvider(
      artifact,
      async ({ connection, socket, synced }) => {
        serveInYgoOrder(
          await socket(0),
          server,
          "read-write",
          artifact,
          undefined,
          HELD_BY_A_DAEMON
        );
        await waitFor(() => expect(synced()).toBe(true));
        const editor = await mountHeldEditor(connection);
        act(() => typeInRequirement(editor.view, "- "));
        expect(holdLine()).toBe(creationHoldWords(HELD_BY_A_DAEMON));
        await editor.close();
        expect(holdLine()).toBe("");
      },
      0,
      OpenSocket,
      undefined,
      compiledBlockSchema
    );
  } finally {
    shown.unmount();
  }
});

// Another build's outside-schema close, or a schema switch's, stops the connection and keeps its
// document and pending sync: what the person types is kept as rows, as offline, and `reconnect`
// opens one socket, whose admission sends them. Each socket draws half the reconnect spread, so a
// provider that kept reconnecting after the close would open its socket within that wait, which
// the fake clock runs out.
test("after an outside-schema close typing is kept as pending rows, and reconnect opens one socket that sends them", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const share = 0.5;
  const wait = reconnectDelayMs(0, () => share);
  try {
    await withProvider(
      artifact,
      async ({ connection, outsideSchema, outsideSchemaClosed, socket }) => {
        const first = await socket(0);
        serveInYgoOrder(first, server, "read-write", artifact, undefined, { state: "allowed" });
        first.closeWith(DOCUMENT_SCHEMA_CLOSE_CODE, DOCUMENT_SCHEMA_CLOSE_REASON);
        expect(outsideSchemaClosed()).toBe(1);
        expect(outsideSchema()).toBe(0);
        const client = connection.doc.clientID;
        typeInto(connection.doc, " typed while closed");
        await waitFor(async () => expect(await rowsOf(artifact)).toHaveLength(1));
        jest.useFakeTimers();
        jest.advanceTimersByTime(60_000);
        await settle();
        expect(OpenSocket.opened).toHaveLength(1);

        connection.reconnect();
        jest.advanceTimersByTime(wait + 1);
        await settle();
        jest.useRealTimers();
        const next = await socket(1);
        serveInYgoOrder(next, server, "read-write", artifact, undefined, { state: "allowed" });
        await waitFor(() =>
          expect(payloadsOf(next, artifact).some((update) => carries(update, client))).toBe(true)
        );
        await settle();
        expect(OpenSocket.opened).toHaveLength(2);
      },
      share
    );
  } finally {
    jest.useRealTimers();
  }
});
