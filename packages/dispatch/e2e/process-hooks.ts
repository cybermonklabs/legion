import { request as httpRequest } from "node:http";

import { Y } from "@legion/proof-editor/sync-wire";

import { baseUrl, userHeaders } from "./api";
import { harnessPorts } from "./harness-ports";
import type { DispatchProcess } from "./harness-processes";

export interface ProcessAnswer {
  readonly status: number;
  readonly body: string;
}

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
  const payload = body === undefined ? undefined : JSON.stringify(body);
  const headers: Record<string, string> = {
    ...(await userHeaders("alice", target)),
    Host: new URL(baseUrl).host,
    ...(payload === undefined
      ? {}
      : {
          "Content-Length": String(Buffer.byteLength(payload)),
          "Content-Type": "application/json",
        }),
  };
  const { promise, reject, resolve } = Promise.withResolvers<ProcessAnswer>();
  const sent = httpRequest({ headers, host: "127.0.0.1", method, path, port }, (response) => {
    const chunks: Buffer[] = [];
    response.on("data", (chunk: Buffer) => chunks.push(chunk));
    response.on("end", () =>
      resolve({ body: Buffer.concat(chunks).toString("utf8"), status: response.statusCode ?? 0 })
    );
    response.on("error", reject);
  });
  sent.on("error", reject);
  sent.end(payload);
  return promise;
}

export interface ProcessYjsState {
  readonly live: Uint8Array | null;
  readonly stored: Uint8Array | null;
}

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

/**
 *  now (`POST .../_test/hold-persistence`). The process still applies what a page sends, and
 *  relays it to no other socket until the store holds it (docs/send_hold.go). No request shortens
 *  a hold an append is already waiting out. Other writers can store it: settlement's
 *  `commitRepairs` (docs/settlement.go) stores the room's updates whatever the hold says, so a
 *  row that must keep them unstored also delays the settlement (`startProcess`'s `settleDelayMs`)
 *  and keeps a page connected to the room: when the room's last page leaves, the server runs its
 *  armed settlement at once (`settleLastPeer` in
 */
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
