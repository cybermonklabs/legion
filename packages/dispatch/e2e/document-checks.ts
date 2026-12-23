/** What `e2e/update-refused.multiprocess.e2e.ts`, `e2e/ordinary-edits-checked.multiprocess.e2e.ts`
 *  and `e2e/offline-edits.e2e.ts` share: pages pinned to one Dispatch process with their document
 *  sockets routed (`documentTransport`) and their mounted editors exposed, Yjs edits built in Node
 *  the way a page makes them, the reading of the server's answers to a page's frames and of the
 *  stored text, and the record of a row: the serving commits, the frames and the log lines of the
 *  page-update check. */
import {
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
} from "@legion/contracts/dispatch-api-limits";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import type { Browser, BrowserContext, Page, TestInfo } from "@playwright/test";

import { baseUrl, getArtifactText } from "./api";
import { type ClientClockRange, type DocumentFrame, documentFrame } from "./document-frames";
import {
  type DocumentTransport,
  documentEditor,
  documentTransport,
  installEditorHandles,
} from "./editor";
import { type DispatchProcess, processPinCookie } from "./harness-processes";
import { processLogFields, processLogLines } from "./process-control";
import { processRequest } from "./process-hooks";
import { expect } from "./test";
import { signIn } from "./users";

/** The one Warn line Dispatch writes when it refuses a page's update for what it inserts
 *  (`docs/page_update_check.go`, `refusePageUpdate`), with `room`, `connection`, `actor`, `client`,
 *  `block`, `type`, `inserted` and `error`. */
export const REFUSAL_MESSAGE =
  "dispatch: refuse a page's document update that inserts what the Proof schema never admits";

/** How far a row runs a page's clock on (`page.clock.runFor`) before it reads that the page sent
 *  nothing of what it dropped: every page timer due by then fires, with no wait for it. */
export const QUIET_MS = 30_000;

/** A browser context signed in as alice whose every request, its document sockets included,
 *  reaches Dispatch `target`: the pin is set before the sign-in, so the sign-in is that process's
 *  too. */
export async function contextOn(
  browser: Browser,
  target: DispatchProcess
): Promise<BrowserContext> {
  const context = await browser.newContext();
  await pinContext(context, target);
  await signIn(context, "alice");
  return context;
}

/** Sends every later request of `context`, a reconnect's socket among them, to `target`. */
export async function pinContext(context: BrowserContext, target: DispatchProcess): Promise<void> {
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: target }]);
}

/** A page of `context` whose document sockets `documentTransport` routes (held unconnected with
 *  `holding`) and whose mounted editors this suite reads, both installed before its first
 *  navigation. */
export async function routedPage(
  context: BrowserContext,
  { holding = false }: { holding?: boolean } = {}
): Promise<{ readonly page: Page; readonly transport: DocumentTransport }> {
  const page = await context.newPage();
  await installEditorHandles(page);
  const transport = await documentTransport(page, { holding });
  return { page, transport };
}

/** A Yjs document of client `clientId` holding the state `state`: a page's document as it loaded
 *  that state. */
export function clientDoc(clientId: number, state: Uint8Array): Y.Doc {
  const doc = new Y.Doc();
  doc.clientID = clientId;
  Y.applyUpdate(doc, state);
  return doc;
}

/** The update `change` makes to `doc` as one local transaction, as the page's provider sends it,
 *  with the clocks of `doc`'s client it takes. */
export function changeOf(
  doc: Y.Doc,
  change: () => void
): { readonly update: Uint8Array; readonly range: ClientClockRange } {
  const from = Y.getState(doc.store, doc.clientID);
  let update: Uint8Array | undefined;
  const capture = (emitted: Uint8Array) => {
    update = emitted;
  };
  doc.on("update", capture);
  doc.transact(change);
  doc.off("update", capture);
  if (update === undefined) throw new Error("a local change emits an update");
  return { range: { client: doc.clientID, from, to: Y.getState(doc.store, doc.clientID) }, update };
}

/** Every element of the editor's tree of `doc` named `name`, in document order. */
export function elementsNamed(doc: Y.Doc, name: string): Y.XmlElement[] {
  const found: Y.XmlElement[] = [];
  const walk = (node: Y.XmlFragment | Y.XmlElement) => {
    for (const child of node.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.nodeName === name) found.push(child);
      walk(child);
    }
  };
  walk(doc.getXmlFragment("prosemirror"));
  return found;
}

/** The text of the paragraph of `doc` that reads `text`. */
export function paragraphText(doc: Y.Doc, text: string): Y.XmlText {
  for (const paragraph of elementsNamed(doc, "paragraph")) {
    const child = paragraph.get(0);
    if (child instanceof Y.XmlText && child.toString() === text) return child;
  }
  throw new Error(`no paragraph reads ${JSON.stringify(text)}`);
}

/** Whether a struct of `update`, or a deletion it makes, builds on an item of `range`: an origin,
 *  a right origin or a parent inside it, or a deleted clock inside it, as the page's refusal
 *  closure reads a dependency (`pending-sync.ts`, `planRefusal`). */
export function buildsOn(update: Uint8Array, range: ClientClockRange): boolean {
  const inside = (id: Y.ID | null) =>
    id !== null && id.client === range.client && range.from <= id.clock && id.clock < range.to;
  const { ds, structs } = Y.decodeUpdate(update);
  return (
    structs.some(
      (struct) =>
        struct instanceof Y.Item &&
        (inside(struct.origin) ||
          inside(struct.rightOrigin) ||
          (struct.parent instanceof Y.ID && inside(struct.parent)))
    ) ||
    (ds.clients.get(range.client) ?? []).some(
      ({ clock, len }) => clock < range.to && range.from < clock + len
    )
  );
}

/** Whether applying `updates` in order to a document of `state` leaves anything parked. */
export function parksOn(state: Uint8Array, updates: readonly Uint8Array[]): boolean {
  const doc = new Y.Doc();
  Y.applyUpdate(doc, state);
  for (const update of updates) Y.applyUpdate(doc, update);
  return doc.store.pendingStructs !== null || doc.store.pendingDs !== null;
}

/** Each SyncStep2 and Update the page forwarded on socket `socket`, in order, with the status the
 *  server answered it with, or undefined for one it never answered: the pairing the page's own
 *  pending sync makes (`frameReceived`). A frame `holdClientFrames` kept is no frame of the socket's
 *  until it is sent, so a row that holds frames on a socket reads the pairing once it released
 *  them. */
export function socketAnswers(
  transport: DocumentTransport,
  socket: number,
  held: readonly DocumentFrame[] = transport.heldClientFrames()
): { readonly frame: DocumentFrame; readonly status: number | undefined }[] {
  const heldIndexes = new Set(held.map((frame) => frame.index));
  const sent = transport
    .clientFrames()
    .filter(
      (frame) =>
        frame.socket === socket &&
        (frame.sync === "step2" || frame.sync === "update") &&
        !heldIndexes.has(frame.index)
    );
  const statuses = transport
    .serverFrames()
    .filter((frame) => frame.socket === socket && frame.type === MessageType.SyncStatus)
    .map((frame) => frame.status);
  return sent.map((frame, index) => ({ frame, status: statuses[index] }));
}

/** The status the server answered `frame` with on socket `socket` (`socketAnswers`), or undefined
 *  while it has not answered it, or with no frame. */
export function answerStatus(
  transport: DocumentTransport,
  socket: number,
  frame: DocumentFrame | undefined
): number | undefined {
  const answered = socketAnswers(transport, socket).find(
    (answer) => answer.frame.index === frame?.index
  );
  return answered?.status;
}

/** Every Stateless payload the server sent on `socket`. */
export function statelessOn(transport: DocumentTransport, socket: number): string[] {
  return transport
    .serverFrames()
    .filter((frame) => frame.socket === socket && frame.stateless !== undefined)
    .map((frame) => frame.stateless ?? "");
}

/** The server's closes of the page's sockets for a refused update (4413 `DOC_UPDATE_REFUSED`). */
export function refusalCloses(transport: DocumentTransport) {
  return transport
    .closes()
    .filter(
      (close) =>
        close.by === "server" &&
        close.code === DOCUMENT_TOO_LARGE_CLOSE_CODE &&
        close.reason === DOCUMENT_UPDATE_REFUSED_CLOSE_REASON
    );
}

/** The first socket after `after` (all of them, without it) that the server admitted and synced:
 *  it sent the page its Authenticated answer and its SyncStep2, which is what the page's
 *  admission waits for (`transport.ts`, `notifyAdmitted`). */
export async function admittedSocket(transport: DocumentTransport, after = -1): Promise<number> {
  let admitted: number | undefined;
  await expect
    .poll(
      () => {
        const servers = transport.serverFrames().filter((frame) => frame.socket > after);
        admitted = [...new Set(servers.map((frame) => frame.socket))].find(
          (socket) =>
            servers.some((frame) => frame.socket === socket && frame.auth?.kind === 2) &&
            servers.some((frame) => frame.socket === socket && frame.sync === "step2")
        );
        return admitted !== undefined;
      },
      { message: `a socket after ${after} was admitted and synced`, timeout: 30_000 }
    )
    .toBe(true);
  if (admitted === undefined) throw new Error("no socket was admitted");
  return admitted;
}

/** The newest socket the page wrote on: the greatest socket number of the frames it wrote. */
export function lastSocket(transport: DocumentTransport): number {
  return Math.max(...transport.clientFrames().map((frame) => frame.socket));
}

/** The greatest index of a frame either side sent on socket `socket` or an earlier one: a row
 *  reads what was sent after them. */
export function lastFrameIndexThrough(transport: DocumentTransport, socket: number): number {
  return Math.max(
    ...[...transport.clientFrames(), ...transport.serverFrames()]
      .filter((frame) => frame.socket <= socket)
      .map((frame) => frame.index)
  );
}

/** The lines of Dispatch `target`'s log that refuse a page's update in document `room`, each read
 *  by its fields (`processLogFields`). */
export function refusalLogLines(target: DispatchProcess, room: string): string[] {
  return processLogLines(target).filter((line) => {
    const fields = processLogFields(line);
    return fields?.message === REFUSAL_MESSAGE && fields.room === room;
  });
}

/** The commit each process serves, from its own `/healthz`, or `"unstamped"` on a build made
 *  without `-X main.buildCommit` (such as CI's `dispatch-e2e`). Set `DISPATCH_E2E_REQUIRE_COMMIT=1`
 *  to require a 40-character commit on both processes. */
export async function servingCommits(): Promise<Record<DispatchProcess, string>> {
  const required = process.env.DISPATCH_E2E_REQUIRE_COMMIT === "1";
  const commit = async (target: DispatchProcess) => {
    const answer = await processRequest(target, "GET", "/healthz");
    expect(answer.status, `GET /healthz on Dispatch ${target.toUpperCase()}`).toBe(200);
    const { commit } = JSON.parse(answer.body) as { commit: unknown };
    if (commit === null && !required) return "unstamped";
    expect(commit, `Dispatch ${target.toUpperCase()} names the commit it was built from`).toMatch(
      /^[0-9a-f]{40}$/u
    );
    return String(commit);
  };
  const [a, b] = await Promise.all([commit("a"), commit("b")]);
  return { a, b };
}

/** The markdown the server stores for the document `artifactId`, through either process. */
export async function storedMarkdown(artifactId: string): Promise<string> {
  return (await getArtifactText(artifactId)).markdown;
}

/** Attaches every frame `transport` saw, one JSON object a line, with its bytes in hex: the
 *  row's record of what the page sent and the server answered. */
export async function attachFrames(
  testInfo: TestInfo,
  name: string,
  transport: DocumentTransport
): Promise<void> {
  const frames = [...transport.clientFrames(), ...transport.serverFrames()]
    .sort((left, right) => left.index - right.index)
    .map((frame) =>
      JSON.stringify({
        auth: frame.auth,
        clocks: frame.clocks,
        deletes: frame.deletes,
        document: frame.document,
        from: frame.from,
        index: frame.index,
        message: typeof frame.message === "string" ? frame.message : frame.message.toString("hex"),
        socket: frame.socket,
        stateless: frame.stateless,
        status: frame.status,
        sync: frame.sync,
        type: frame.type,
      })
    );
  await testInfo.attach(`${name}.frames.jsonl`, {
    body: `${frames.join("\n")}\n`,
    contentType: "application/jsonl",
  });
  await testInfo.attach(`${name}.closes.json`, {
    body: JSON.stringify(transport.closes(), null, 2),
    contentType: "application/json",
  });
}

/** The text of each paragraph the page's mounted editor holds, in document order, with runs of
 *  whitespace joined: what the page shows of the document, to compare with a reading of the
 *  server's. */
export function editorParagraphs(page: Page): Promise<string[]> {
  return documentEditor(page).evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) return [];
    const texts: string[] = [];
    handle.view.state.doc.descendants((node) => {
      if (node.type.name === "paragraph") texts.push(node.textContent.replace(/\s+/gu, " ").trim());
    });
    return texts;
  });
}

/** What one Dispatch process's room of a document answers a socket that asks it for everything
 *  (`roomOverSocket`): the state its answer carries, or the close it answered with instead. */
export interface RoomAnswer {
  readonly state: Uint8Array | null;
  readonly close: { readonly code: number; readonly reason: string } | null;
}

/** Asks Dispatch `target`'s room of `artifactId` for its whole state over a document socket of
 *  its own, as any build's server answers one: a page of a context pinned to `target` opens
 *  `/ws/doc/{id}`, sends the token (`schemaVersion`) and a SyncStep1 with an empty state vector,
 *  and keeps the server's answer up to its SyncStep2, or the close it got instead. It writes
 *  nothing. A row that compares two builds reads each through it, since a build that predates
 *  the yjs-state test hook serves this all the same. */
export async function roomOverSocket(
  browser: Browser,
  target: DispatchProcess,
  artifactId: string,
  schemaVersion: number
): Promise<RoomAnswer> {
  const context = await contextOn(browser, target);
  try {
    const page = await context.newPage();
    await page.goto("/healthz");
    const answer = await page.evaluate(
      ({ artifactId, schemaVersion }) => {
        const varUint = (out: number[], value: number) => {
          let rest = value;
          while (rest > 127) {
            out.push((rest & 127) | 128);
            rest = Math.floor(rest / 128);
          }
          out.push(rest);
        };
        const bytes = (out: number[], value: Uint8Array) => {
          varUint(out, value.length);
          for (const byte of value) out.push(byte);
        };
        const frame = (build: (out: number[]) => void) => {
          const out: number[] = [];
          bytes(out, new TextEncoder().encode(artifactId));
          build(out);
          return Uint8Array.from(out);
        };
        // Hocuspocus: Auth (2), its Token (0) and the token; Sync (0), SyncStep1 (0) and an empty
        // state vector (one varuint, 0).
        const token = frame((out) => {
          varUint(out, 2);
          varUint(out, 0);
          bytes(out, new TextEncoder().encode(String(schemaVersion)));
        });
        const step1 = frame((out) => {
          varUint(out, 0);
          varUint(out, 0);
          bytes(out, Uint8Array.of(0));
        });
        const query = `schema_creatable=${schemaVersion}&schema_version=${schemaVersion}`;
        const socket = new WebSocket(
          `ws://${location.host}/ws/doc/${encodeURIComponent(artifactId)}?${query}`
        );
        socket.binaryType = "arraybuffer";
        const received: string[] = [];
        const done = Promise.withResolvers<{
          close: { code: number; reason: string } | null;
          received: string[];
        }>();
        socket.onopen = () => {
          socket.send(token);
          socket.send(step1);
        };
        /** Reads one varuint of `data` at `at`, and where the next field starts. */
        const readUint = (data: Uint8Array, at: number): [number, number] => {
          let value = 0;
          let scale = 1;
          let next = at;
          for (;;) {
            const byte = data[next++] ?? 0;
            value += (byte & 127) * scale;
            if (byte < 128) return [value, next];
            scale *= 128;
          }
        };
        const finish = (close: { code: number; reason: string } | null) => {
          socket.onclose = null;
          if (close === null) socket.close();
          done.resolve({ close, received });
        };
        socket.onmessage = (event) => {
          const data = new Uint8Array(event.data as ArrayBuffer);
          let binary = "";
          for (const byte of data) binary += String.fromCharCode(byte);
          received.push(btoa(binary));
          // The document name, then the message type and, for Sync (0), its kind: SyncStep2 (1)
          // carries the room's state.
          const [nameLength, nameEnd] = readUint(data, 0);
          const [type, typeEnd] = readUint(data, nameEnd + nameLength);
          if (type === 0 && readUint(data, typeEnd)[0] === 1) finish(null);
        };
        socket.onclose = (event) => finish({ code: event.code, reason: event.reason });
        // A room answers within a second; ten leave a loaded machine room to load one.
        setTimeout(() => finish(null), 10_000);
        return done.promise;
      },
      { artifactId, schemaVersion }
    );
    // ygo answers a SyncStep1 with the room's state cut into Update frames, each of which
    // integrates on its own, and one SyncStep2 last that carries only what none of them could
    // (sjawhar/ygo `sync.EncodeSyncStep2Split`, `crdt.SplitUpdateV1`), so the state is the whole
    // run merged: the SyncStep2 alone holds no struct of a document every Update delivered.
    const frames = answer.received.map((text, index) =>
      documentFrame(Buffer.from(text, "base64"), "server", index, 0)
    );
    const run = frames.flatMap((frame) =>
      (frame.sync === "update" || frame.sync === "step2") && frame.update !== undefined
        ? [frame.update]
        : []
    );
    const ended = frames.some((frame) => frame.sync === "step2");
    return { close: answer.close, state: ended ? Y.mergeUpdates(run) : null };
  } finally {
    await context.close();
  }
}
