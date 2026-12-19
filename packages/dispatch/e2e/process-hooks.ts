/** The document test hooks of one Dispatch process of two-process mode, called at that process's
 *  own port rather than through the round-robin proxy, which sends every `/_test/` request to both
 *  processes and answers with A's (`e2e/round-robin-proxy.ts`): a row that reads one process's room
 *  or holds one process's appends reaches that process alone.
 *
 *  Under dev sign-in every request must name the dashboard origin as its `Host`
 *  (`routes/devsignin.go`, `requireHost`), and the proxy's origin is the dashboard's, so each
 *  request here carries the proxy's host. Node's `fetch` drops a `Host` header, so the requests go
 *  through `node:http`. */
import { request as httpRequest, type IncomingMessage } from "node:http";

import { Y } from "@legion/proof-editor/sync-wire";

import { baseUrl, userHeaders } from "./api";
import { harnessPorts } from "./harness-ports";
import type { DispatchProcess } from "./harness-processes";
import { rowSignal, untilRowStops } from "./row-signal";

/** One process's answer: its status and its body as text. */
export interface ProcessAnswer {
  readonly status: number;
  readonly body: string;
}

/** Sends one request as alice to Dispatch `target` at its own port, with the dashboard's host and
 *  origin, and answers what it said. Made by the work of a row that runs beside others in one hook,
 *  it ends when that row stops (e2e/row-signal.ts): the request and its answer are destroyed and
 *  the call rejects with the row's stop reason. */
export async function processRequest(
  target: DispatchProcess,
  method: "GET" | "POST",
  path: string,
  body?: unknown
): Promise<ProcessAnswer> {
  const ports = harnessPorts();
  const port = (target === "a" ? ports.dispatchA : ports.dispatchB).port;
  if (port === 0) {
    throw new Error(
      `Dispatch ${target.toUpperCase()} has no port in this run: ${path} is called at one ` +
        "process's own port, which only two-process mode (DISPATCH_E2E_PROCESSES=2) gives."
    );
  }
  const signal = rowSignal();
  signal?.throwIfAborted();
  const payload = body === undefined ? undefined : JSON.stringify(body);
  const headers: Record<string, string> = {
    ...(await untilRowStops(userHeaders("alice", target), signal)),
    Host: new URL(baseUrl).host,
    ...(payload === undefined
      ? {}
      : {
          "Content-Length": String(Buffer.byteLength(payload)),
          "Content-Type": "application/json",
        }),
  };
  signal?.throwIfAborted();
  const { promise, reject, resolve } = Promise.withResolvers<ProcessAnswer>();
  let answer: IncomingMessage | undefined;
  const sent = httpRequest({ headers, host: "127.0.0.1", method, path, port }, (response) => {
    answer = response;
    const chunks: Buffer[] = [];
    response.on("data", (chunk: Buffer) => chunks.push(chunk));
    response.on("end", () =>
      resolve({ body: Buffer.concat(chunks).toString("utf8"), status: response.statusCode ?? 0 })
    );
    response.on("error", reject);
  });
  const stop = () => {
    answer?.destroy(signal?.reason);
    sent.destroy(signal?.reason);
    reject(signal?.reason);
  };
  signal?.addEventListener("abort", stop, { once: true });
  sent.on("error", reject);
  sent.end(payload);
  try {
    return await promise;
  } finally {
    signal?.removeEventListener("abort", stop);
  }
}

/** What `GET /api/v1/artifacts/{id}/_test/yjs-state` answers of one process, decoded: its resident
 *  room's state, and the state a fresh load of the stored history decodes to through the real load
 *  path, each as a Yjs update, and each null where there is none. */
export interface ProcessYjsState {
  readonly live: Uint8Array | null;
  readonly stored: Uint8Array | null;
}

/** Throws, naming the call, the process and the answer, unless `answer` is `status`. */
function requireStatus(
  answer: ProcessAnswer,
  status: number,
  call: string,
  target: DispatchProcess
): void {
  if (answer.status !== status) {
    throw new Error(
      `${call} on Dispatch ${target.toUpperCase()} answered ${answer.status}: ${answer.body}`
    );
  }
}

/** The live and stored states of document `artifactId` on Dispatch `target`
 *  (`docs.Service.YjsState`). It fails on any answer but 200, naming it: a stored history the
 *  load path refuses is such an answer. */
export async function yjsStateOn(
  target: DispatchProcess,
  artifactId: string
): Promise<ProcessYjsState> {
  const answer = await processRequest(
    target,
    "GET",
    `/api/v1/artifacts/${artifactId}/_test/yjs-state`
  );
  requireStatus(answer, 200, "GET .../_test/yjs-state", target);
  const { live, stored } = JSON.parse(answer.body) as {
    live: string | null;
    stored: string | null;
  };
  const bytes = (state: string | null) =>
    state === null ? null : Uint8Array.from(Buffer.from(state, "base64"));
  return { live: bytes(live), stored: bytes(stored) };
}

/** Holds every browser append Dispatch `target`'s rooms of `artifactId` make, for `seconds` from
 *  now (`POST .../_test/hold-persistence`). The process still applies and relays what a page
 *  sends. Other writers can store it: settlement's `commitRepairs` (docs/settlement.go) stores the
 *  room's updates whatever the hold says, so a row that must keep them unstored also delays the
 *  settlement (`startProcess`'s `settleDelayMs`) and keeps a page connected to the room: when the
 *  room's last page leaves, the server runs its armed settlement at once (`settleLastPeer` in
 *  docs/websocket.go, ygo's `OnLastPeer` in docs/service.go), whatever the hold and delay say. */
export async function holdPersistenceOn(
  target: DispatchProcess,
  artifactId: string,
  seconds: number
): Promise<void> {
  const answer = await processRequest(
    target,
    "POST",
    `/api/v1/artifacts/${artifactId}/_test/hold-persistence`,
    { duration: `${seconds}s` }
  );
  requireStatus(answer, 204, "POST .../_test/hold-persistence", target);
}

/** Writes an empty `callout` at the start of `artifactId`'s document through Dispatch `target`'s
 *  room alone (`POST .../_test/outside-schema`, `docs.Service.InjectSchemaInvalidForTest`): a
 *  document already outside the schema, stored once. Through the proxy both processes would each
 *  write one. */
export async function injectOutsideSchemaOn(
  target: DispatchProcess,
  artifactId: string
): Promise<void> {
  const answer = await processRequest(
    target,
    "POST",
    `/api/v1/artifacts/${artifactId}/_test/outside-schema`
  );
  requireStatus(answer, 204, "POST .../_test/outside-schema", target);
}

/** What a reader of the editor's tree sees of one node: its name, its attributes in key order
 *  (`blockId` among them unless `readTree` is told to leave it out, since it differs between two
 *  documents built by the same steps), and its children, or for a text its delta. */
export type TreeNode =
  | { readonly text: readonly { insert: unknown; attributes?: Record<string, unknown> }[] }
  | {
      readonly name: string;
      readonly attrs: Record<string, unknown>;
      readonly children: TreeNode[];
    };

function treeNode(node: Y.XmlElement | Y.XmlText | Y.XmlHook, keepIds: boolean): TreeNode {
  if (node instanceof Y.XmlText) return { text: node.toDelta() };
  if (node instanceof Y.XmlElement) {
    const attrs = Object.fromEntries(
      Object.entries(node.getAttributes())
        .filter(([key]) => keepIds || key !== "blockId")
        .sort(([left], [right]) => left.localeCompare(right))
    );
    return {
      attrs,
      children: node.toArray().map((child) => treeNode(child, keepIds)),
      name: node.nodeName,
    };
  }
  return { attrs: node.toJSON(), children: [], name: node.hookName };
}

/** The editor's tree (`prosemirror`) of the Yjs update `state`, as a reader sees it, with block
 *  ids kept unless `keepIds` is false. */
export function readTree(
  state: Uint8Array,
  { keepIds = true }: { keepIds?: boolean } = {}
): { readonly tree: TreeNode[] } {
  const doc = new Y.Doc();
  Y.applyUpdate(doc, state);
  return {
    tree: doc
      .getXmlFragment("prosemirror")
      .toArray()
      .map((node) => treeNode(node, keepIds)),
  };
}

/** The text of every `XmlText` of the tree `state` holds, in document order, joined: what a quick
 *  look for one edit's words reads. */
export function treeText(state: Uint8Array): string {
  const doc = new Y.Doc();
  Y.applyUpdate(doc, state);
  const texts: string[] = [];
  const walk = (node: Y.XmlElement | Y.XmlText | Y.XmlHook | Y.XmlFragment) => {
    if (node instanceof Y.XmlText) {
      texts.push(node.toString().replace(/<[^>]*>/gu, ""));
      return;
    }
    if (node instanceof Y.XmlElement || node instanceof Y.XmlFragment) {
      for (const child of node.toArray()) walk(child);
    }
  };
  walk(doc.getXmlFragment("prosemirror"));
  return texts.join("\n");
}

/** The text of each paragraph of the tree `state` holds, in document order, with runs of
 *  whitespace joined, as `editorParagraphs` (`e2e/document-checks.ts`) reads a page's: what the
 *  server holds of the document, to compare with what a page shows. */
export function paragraphTexts(state: Uint8Array): string[] {
  const doc = new Y.Doc();
  Y.applyUpdate(doc, state);
  const texts: string[] = [];
  const textOf = (node: Y.XmlElement | Y.XmlText | Y.XmlHook): string => {
    if (node instanceof Y.XmlText) {
      return node
        .toDelta()
        .map(({ insert }: { insert: unknown }) => (typeof insert === "string" ? insert : ""))
        .join("");
    }
    return node instanceof Y.XmlElement ? node.toArray().map(textOf).join("") : "";
  };
  const walk = (node: Y.XmlFragment | Y.XmlElement) => {
    for (const child of node.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.nodeName === "paragraph") texts.push(textOf(child).replace(/\s+/gu, " ").trim());
      else walk(child);
    }
  };
  walk(doc.getXmlFragment("prosemirror"));
  return texts;
}
