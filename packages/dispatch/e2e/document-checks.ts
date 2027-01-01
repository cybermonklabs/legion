import {
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_TOO_LARGE_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
} from "@legion/contracts/dispatch-api-limits";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import type { Browser, BrowserContext, Page, TestInfo } from "@playwright/test";

import { logFields } from "../scripts/dispatch-log-line";
import { baseUrl, getArtifactText } from "./api";
import { type ClientClockRange, type DocumentFrame, documentFrame } from "./document-frames";
import {
  type DocumentTransport,
  documentEditor,
  documentTransport,
  installEditorHandles,
} from "./editor";
import { type DispatchProcess, processPinCookie } from "./harness-processes";
import { processLogLines } from "./process-control";
import { processRequest } from "./process-hooks";
import { expect } from "./test";
import { signIn } from "./users";

export const REFUSAL_MESSAGE =
  "dispatch: refuse a page's document update that inserts what the Proof schema never admits";

export const QUIET_MS = 30_000;

export async function contextOn(
  browser: Browser,
  target: DispatchProcess
): Promise<BrowserContext> {
  const context = await browser.newContext();
  await pinContext(context, target);
  await signIn(context, "alice");
  return context;
}

export async function pinContext(context: BrowserContext, target: DispatchProcess): Promise<void> {
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: target }]);
}

export async function routedPage(
  context: BrowserContext,
  { holding = false }: { holding?: boolean } = {}
): Promise<{ readonly page: Page; readonly transport: DocumentTransport }> {
  const page = await context.newPage();
  await installEditorHandles(page);
  const transport = await documentTransport(page, { holding });
  return { page, transport };
}

export function clientDoc(clientId: number, state: Uint8Array): Y.Doc {
  const doc = new Y.Doc();
  doc.clientID = clientId;
  Y.applyUpdate(doc, state);
  return doc;
}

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

export function paragraphText(doc: Y.Doc, text: string): Y.XmlText {
  for (const paragraph of elementsNamed(doc, "paragraph")) {
    const child = paragraph.get(0);
    if (child instanceof Y.XmlText && child.toString() === text) return child;
  }
  throw new Error(`no paragraph reads ${JSON.stringify(text)}`);
}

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

export function parksOn(state: Uint8Array, updates: readonly Uint8Array[]): boolean {
  const doc = new Y.Doc();
  Y.applyUpdate(doc, state);
  for (const update of updates) Y.applyUpdate(doc, update);
  return doc.store.pendingStructs !== null || doc.store.pendingDs !== null;
}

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

export function statelessOn(transport: DocumentTransport, socket: number): string[] {
  return transport
    .serverFrames()
    .filter((frame) => frame.socket === socket && frame.stateless !== undefined)
    .map((frame) => frame.stateless ?? "");
}

export function refusalCloses(transport: DocumentTransport) {
  return transport
    .closes()
    .filter(
      (close) =>
        close.by === "server" &&
        close.code === DOCUMENT_TOO_LARGE_CLOSE_CODE &&
        (close.reason === DOCUMENT_UPDATE_REFUSED_CLOSE_REASON ||
          close.reason === DOCUMENT_TOO_LARGE_CLOSE_REASON)
    );
}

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

export function lastSocket(transport: DocumentTransport): number {
  return Math.max(...transport.clientFrames().map((frame) => frame.socket));
}

export function lastFrameIndexThrough(transport: DocumentTransport, socket: number): number {
  return Math.max(
    ...[...transport.clientFrames(), ...transport.serverFrames()]
      .filter((frame) => frame.socket <= socket)
      .map((frame) => frame.index)
  );
}

export function refusalLogLines(target: DispatchProcess, room: string): string[] {
  return processLogLines(target).filter((line) => {
    const fields = logFields(line);
    return fields?.message === REFUSAL_MESSAGE && fields.room === room;
  });
}

export async function servingCommits(): Promise<Record<DispatchProcess, string>> {
  const required = process.env.DISPATCH_E2E_REQUIRE_COMMIT === "1";
  const commit = async (target: DispatchProcess) => {
    let body = "";
    await expect
      .poll(
        async () => {
          const answer = await processRequest(target, "GET", "/healthz");
          body = answer.body;
          return answer.status;
        },
        {
          intervals: [100],
          message: `GET /healthz on Dispatch ${target.toUpperCase()}`,
          timeout: 0,
        }
      )
      .toBe(200);
    const { commit } = JSON.parse(body) as { commit: unknown };
    if (commit === null && !required) return "unstamped";
    expect(commit, `Dispatch ${target.toUpperCase()} names the commit it was built from`).toMatch(
      /^[0-9a-f]{40}$/u
    );
    return String(commit);
  };
  const [a, b] = await Promise.all([commit("a"), commit("b")]);
  return { a, b };
}

export async function storedMarkdown(artifactId: string): Promise<string> {
  return (await getArtifactText(artifactId)).markdown;
}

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

export interface RoomAnswer {
  readonly state: Uint8Array | null;
  readonly close: { readonly code: number; readonly reason: string } | null;
}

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
          const [nameLength, nameEnd] = readUint(data, 0);
          const [type, typeEnd] = readUint(data, nameEnd + nameLength);
          if (type === 0 && readUint(data, typeEnd)[0] === 1) finish(null);
        };
        socket.onclose = (event) => finish({ code: event.code, reason: event.reason });
        setTimeout(() => finish(null), 10_000);
        return done.promise;
      },
      { artifactId, schemaVersion }
    );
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
