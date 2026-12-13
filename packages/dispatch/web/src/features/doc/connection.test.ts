import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { DOCUMENT_DELETED_CLOSE_CODE } from "@legion/contracts/dispatch-api-limits";
import {
  artifactId,
  authenticatedFrame,
  awarenessFrame,
  closeStores,
  frame,
  paragraphText,
  rowsOf,
  savedChanges,
  savedEdit,
  serverWith,
  serverWithHeading,
  stampHeadingId,
  syncStatusFrame,
  syncStep1Frame,
  syncStep2Frame,
  typeInto,
  typeParagraph,
  Y,
} from "@legion/proof-editor/testing";
import type { DocumentConnection, PendingState } from "@legion/proof-editor/transport";
import * as transport from "@legion/proof-editor/transport";
import { render, waitFor } from "@testing-library/react";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";
import { createElement } from "react";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { jump, onFakeClock, onRealTurns } from "../../__tests__/fake-clock";
import { runningPage } from "../../__tests__/running-page";
import { webBrowserIdentifier, webTabIdentifier } from "../../api/request-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { ConnectionDot } from "./ConnectionDot";
import {
  type ConnectionState,
  colorForLogin,
  connectionLabel,
  loadDocumentTransport,
  pendingNotice,
  wsUrl,
} from "./connection";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeStores);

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

test("pending document labels describe retained, read-only, rebuilt, and unretained edits", () => {
  const retained = {
    count: 2,
    readOnly: false,
    rebuiltAt: undefined,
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
  expect(pendingNotice("connected", { ...retained, rebuiltAt: 0 })).toBe(
    `Edits saved in this browser at ${new Date(0).toLocaleString()} could not be applied: the document was rebuilt since.`
  );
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

  /** The server closes the socket with `code`, as the document socket does with its own. */
  closeWith(code: number): void {
    this.dispatchEvent(new CloseEvent("close", { code }));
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
 * that opened the connection answered.
 */
async function withProvider(
  artifact: string,
  body: (harness: ProviderHarness) => Promise<void>,
  share = 0,
  socketClass: typeof OpenSocket = OpenSocket,
  deleteCount: number | undefined = undefined
): Promise<void> {
  const realSocket = globalThis.WebSocket;
  globalThis.WebSocket = socketClass as unknown as typeof WebSocket;
  OpenSocket.opened = [];
  const random = spyOn(Math, "random").mockReturnValue(share);
  let connection: DocumentConnection | undefined;
  try {
    const connect = await loadDocumentTransport();
    let synced = false;
    let deleted = 0;
    const admissions: boolean[] = [];
    const pending: PendingState[] = [];
    const statuses: ConnectionState[] = [];
    connection = connect(artifact, {
      deleteCount,
      onAdmission: (readOnly) => admissions.push(readOnly),
      onDeletedSinceOpened() {
        deleted += 1;
      },
      onOutsideSchema() {},
      onPending: (state) => pending.push(state),
      onStatus: (status) => statuses.push(status),
      onSynced: () => {
        synced = true;
      },
      schemaCreatable: 1,
      schemaVersion: 1,
    });
    await body({
      admissions,
      connection,
      deletedSinceOpened: () => deleted,
      draw: (next) => random.mockReturnValue(next),
      pending,
      async socket(index) {
        await waitFor(() => expect(OpenSocket.opened[index]?.sent.length).toBeGreaterThan(0));
        return OpenSocket.opened[index] as OpenSocket;
      },
      synced: () => synced,
      statuses,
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
 * socket is authenticated: the span in which the admission is not known yet.
 */
function serveInYgoOrder(
  socket: OpenSocket,
  server: Y.Doc,
  scope: "readonly" | "read-write",
  name: string,
  beforeAuthentication: () => void = () => {}
): void {
  socket.receive(syncStep1Frame(Y.encodeStateVector(server), name));
  socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), name));
  socket.receive(awarenessFrame(name));
  beforeAuthentication();
  socket.receive(authenticatedFrame(scope, name));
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
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([[artifact, clientId, 2]]));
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
            createElement(ConnectionDot, { connection: "offline", pending: pending.at(-1) })
          );
          try {
            expect(dot.getByText(ONE_EDIT_NOT_CONFIRMED)).toBeVisible();
            dot.rerender(
              createElement(ConnectionDot, { connection: "connecting", pending: pending.at(-1) })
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
          createElement(ConnectionDot, { connection: "connected", pending: pending.at(-1) });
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
  await savedEdit(artifact, server, " typed");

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
      await waitFor(async () =>
        expect(await rowsOf(artifact)).toEqual([[artifact, doc.clientID, 1]])
      );
      expect(pending.every((state) => state.rebuiltAt === undefined)).toBe(true);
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
    await savedChanges(artifact, server, (browser) => typeAfterHeading(browser, " More."));

    first.drop();
    const second = await socket(1);
    serveInYgoOrder(second, server, "read-write", artifact);
    // The reconnect's SyncStep2 carried the stamp the read-only room refused.
    expect(server.getXmlFragment("prosemirror").toString()).toContain('id="plan"');

    // The other tab's row is restored against the synced document, and re-recorded under this
    // tab's client: none is dropped as built on a rebuilt history.
    await waitFor(() =>
      expect(doc.getXmlFragment("prosemirror").toString()).toContain("Typed. More.")
    );
    await waitFor(async () =>
      expect(await rowsOf(artifact)).toEqual([[artifact, doc.clientID, 1]])
    );

    typeAfterHeading(doc, " Mine.");
    await waitFor(async () =>
      expect(await rowsOf(artifact)).toEqual([1, 2].map((seq) => [artifact, doc.clientID, seq]))
    );
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 2, readOnly: false }));

    // The room applies and acknowledges the restored row's Update and the typing's: both clear.
    answerUpdates(second, server, artifact);
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, readOnly: false }));
    expect(server.getXmlFragment("prosemirror").toString()).toContain("Typed. More. Mine.");
    expect(pending.every((state) => state.rebuiltAt === undefined)).toBe(true);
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
  await savedEdit(artifact, server, " saved");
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
      await waitFor(async () =>
        expect(await rowsOf(artifact)).toEqual([[artifact, connection.doc.clientID, 1]])
      );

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
// read answered another. A tab that closed before the server's delete close reached it left what
// its person typed while the document was deleted, and the document's restore would let the next
// load restore and send it; the connection drops every row written at a lower count before its
// store opens, so none is restored. A row written at the count the read answered is restored and
// sent as ever, and so is one an earlier build wrote, which names no count, where the document
// was never deleted (count 0).
test.each([
  ["a row written at the count the read answered is restored and sent", 3, 3, true],
  [
    "a row written at a lower count than the read answered is not sent, and is deleted",
    3,
    4,
    false,
  ],
  ["a row an earlier build wrote is restored where the read answered 0", undefined, 0, true],
  [
    "a row an earlier build wrote is not sent, and is deleted, where the read answered 1",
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
    async ({ connection, socket, synced }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      if (restored) {
        await waitFor(() => expect(paragraphText(connection.doc).toString()).toBe("shared saved"));
        answerUpdates(first, server, artifact);
      } else {
        expect(paragraphText(connection.doc).toString()).toBe("shared");
        expect(syncPayloads(first, artifact, 2)).toEqual([]);
      }
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
    },
    0,
    OpenSocket,
    answered
  );
});

// The sweep runs once, as the connection opens, and the rows a writable admission replays are read
// later, and are every other tab's. A tab that is still open at a lower count, offline, records a
// row after the sweep; the restore leaves that row out, and deletes it, rather than replaying it
// on a socket that carries the row's count. A row another tab records at the connection's own
// count is replayed. A row a tab records at a higher count, having read the document after a
// restore this page has not heard of, is that tab's to send: it is neither replayed nor deleted.
test.each([
  [
    "a row another tab records at a lower count after the sweep is not replayed, and is deleted",
    2,
    false,
    0,
  ],
  [
    "a row another tab records at the connection's own count after the sweep is replayed",
    3,
    true,
    0,
  ],
  [
    "a row another tab records at a higher count after the sweep is neither replayed nor deleted",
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
      // The store has opened, and the sweep before it has run, once the host has been told of the
      // browser's edits for the first time.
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
      expect(await rowsOf(artifact)).toEqual([1, 2].map((seq) => [artifact, doc.clientID, seq]))
    );
  });

  // The reload: a new page, whose pending sync restores the rows of the same store.
  await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
    serveInYgoOrder(await socket(0), server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    expect(connection.doc.getXmlFragment("prosemirror").toString()).toContain("Typed.");
    expect(pending.every((state) => state.rebuiltAt === undefined)).toBe(true);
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
        expect(await rowsOf(artifact)).toEqual([[artifact, doc.clientID, 1]])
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
        expect(pending).toEqual([
          { count: 0, readOnly: false, rebuiltAt: undefined, stored: false },
        ])
      );
      const dot = render(
        createElement(ConnectionDot, { connection: "connected", pending: pending.at(-1) })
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

// A browser sets no header on a websocket, so the document socket names the page's build, its
// browser and its tab in its address, as the live socket does, beside the schema versions the
// server decides the socket's admission from; the provider sends the same parameters on each
// socket it opens, a reconnect's included.
test("the document socket names the build, the browser and the tab beside its Hocuspocus parameters", async () => {
  const artifact = artifactId();
  const script = runningPage("/assets/index-current.js");
  try {
    await withProvider(artifact, async ({ socket, synced }) => {
      const first = await socket(0);
      serveInYgoOrder(first, serverWithHeading(100), "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      // The server drops the socket; the provider opens the next at once (a draw of 0).
      first.drop();
      const second = await socket(1);
      expect(
        [first, second].map((opened) => {
          const address = new URL(opened.url);
          return [address.pathname, Object.fromEntries(address.searchParams)];
        })
      ).toEqual(
        Array.from({ length: 2 }, () => [
          `/ws/doc/${encodeURIComponent(artifact)}`,
          {
            schema_creatable: "1",
            schema_version: "1",
            web_browser: webBrowserIdentifier(),
            web_build: "/assets/index-current.js",
            web_tab: webTabIdentifier(),
          },
        ])
      );
    });
  } finally {
    script.remove();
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
          createElement(ConnectionDot, { connection: "connected", pending: pending.at(-1) });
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
