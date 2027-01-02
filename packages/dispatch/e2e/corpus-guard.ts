import { changesOnlyDerived, Y } from "@legion/proof-editor/sync-wire";
import type { Page } from "@playwright/test";
import { createDecoder, readVarUint } from "lib0/decoding";

import { SYNC_STEP_2, SYNC_UPDATE, syncMessage } from "./document-frames";
import { MARKS } from "./mark-requests";
import type { SeededReadMarks } from "./review-kit";

const WRITE_METHODS: Record<string, true> = { DELETE: true, PATCH: true, POST: true, PUT: true };

export interface CorpusWrites {
  readonly stopped: string[];
  derived: number;
  readonly reads: Set<string>;
  readonly views: Set<string>;
}

export function plainObject(value: unknown): Readonly<Record<string, unknown>> | undefined {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return undefined;
  return Object.fromEntries(Object.entries(value));
}

export function stringList(value: unknown): readonly string[] | undefined {
  return Array.isArray(value) && value.every((item) => typeof item === "string")
    ? value
    : undefined;
}

function isSeededReadMark(
  method: string,
  path: string,
  body: unknown,
  seeded: SeededReadMarks
): boolean {
  const written = plainObject(body);
  if (method !== "PATCH" || path !== MARKS || written === undefined) return false;
  const { items, ...others } = written;
  return (
    Object.keys(others).length === 0 &&
    Array.isArray(items) &&
    items.length > 0 &&
    items.every((item) => isSeededItem(item, seeded))
  );
}

function isSeededItem(item: unknown, seeded: SeededReadMarks): boolean {
  const { id, kind, ...fields } = plainObject(item) ?? {};
  if (typeof id !== "string" || Object.keys(fields).length !== 1) return false;
  if (kind === "agent") {
    const marked = Object.hasOwn(seeded.agents, id) ? seeded.agents[id] : undefined;
    const replies = stringList(fields.read_replies);
    return (
      marked !== undefined &&
      replies !== undefined &&
      replies.length > 0 &&
      replies.every((reply) => marked.includes(reply))
    );
  }
  if (kind === "artifact") {
    const version = Object.hasOwn(seeded.documents, id) ? seeded.documents[id] : undefined;
    return version !== undefined && fields.read_version === version;
  }
  return false;
}

export function followServer(frame: Uint8Array, shadow: Y.Doc): void {
  try {
    const message = syncMessage(frame);
    if (message?.subtype === SYNC_STEP_2 || message?.subtype === SYNC_UPDATE) {
      Y.applyUpdate(shadow, message.payload);
    }
  } catch {}
}

export function documentWrite(
  frame: Uint8Array,
  shadow: Y.Doc
): { write: string } | "derived" | undefined {
  try {
    const message = syncMessage(frame);
    if (message === undefined) return undefined;
    const { document, payload, subtype } = message;
    if (subtype !== SYNC_UPDATE && subtype !== SYNC_STEP_2) return undefined;
    const clients = readVarUint(createDecoder(payload));
    const scratch = new Y.Doc();
    Y.applyUpdate(scratch, Y.encodeStateAsUpdate(shadow));
    let changed = false;
    let derived = true;
    scratch.on("afterTransaction", (transaction: Y.Transaction) => {
      if (transaction.changed.size === 0) return;
      changed = true;
      derived &&= changesOnlyDerived(transaction);
    });
    Y.applyUpdate(scratch, payload);
    const judged = scratch.store.pendingStructs === null && scratch.store.pendingDs === null;
    if (judged && !changed) {
      return subtype === SYNC_STEP_2 && clients === 0 ? undefined : "derived";
    }
    if (judged && derived) {
      Y.applyUpdate(shadow, payload);
      return "derived";
    }
    return {
      write:
        subtype === SYNC_UPDATE
          ? `a Yjs update to document ${document} (${payload.length} bytes)`
          : `a sync reply to document ${document} that changes it (${payload.length} bytes, structs of ${clients} client(s))`,
    };
  } catch (error) {
    return {
      write: `a document frame the guard could not read (${frame.length} bytes): ${String(error)}`,
    };
  }
}

function liveFrame(
  frame: string | Buffer,
  listed: (kind: string) => boolean
):
  | { readonly pass: true; readonly view?: string }
  | { readonly unlisted: string }
  | { readonly write: string } {
  if (typeof frame !== "string") {
    return { write: `a binary live socket frame (${frame.length} bytes)` };
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(frame);
  } catch {
    parsed = undefined;
  }
  const head = plainObject(parsed);
  const kind = plainObject(head?.view)?.kind;
  if (head?.type === "unsubscribe") return { pass: true };
  if (head?.type === "subscribe" && typeof kind === "string") {
    return listed(kind) ? { pass: true, view: kind } : { unlisted: kind };
  }
  return {
    write: `a live socket frame that is no subscribe or unsubscribe: ${frame.slice(0, 200)}`,
  };
}

export async function guardCorpus(
  page: Page,
  seeded: SeededReadMarks,
  listed: (kind: string) => boolean
): Promise<CorpusWrites> {
  const writes: CorpusWrites = { derived: 0, reads: new Set(), stopped: [], views: new Set() };
  await page.route(/^[a-z]+:\/\/[^/]+\/(api|auth)\//u, async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (WRITE_METHODS[request.method()] !== true) {
      writes.reads.add(path);
      return route.fallback();
    }
    let body: unknown;
    try {
      body = request.postDataJSON();
    } catch {
      body = undefined;
    }
    if (isSeededReadMark(request.method(), path, body, seeded)) return route.fallback();
    const sent = request.postData();
    writes.stopped.push(`${request.method()} ${path}${sent ? ` ${sent.slice(0, 200)}` : ""}`);
    await route.abort("blockedbyclient");
  });
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const server = route.connectToServer();
    const shadow = new Y.Doc();
    const bytes = (message: string | Buffer) =>
      new Uint8Array(typeof message === "string" ? new TextEncoder().encode(message) : message);
    route.onMessage((message) => {
      const judged = documentWrite(bytes(message), shadow);
      if (judged === "derived") {
        writes.derived += 1;
        return;
      }
      if (judged !== undefined) {
        writes.stopped.push(judged.write);
        return;
      }
      server.send(message);
    });
    server.onMessage((message) => {
      followServer(bytes(message), shadow);
      route.send(message);
    });
  });
  await page.routeWebSocket(/\/ws\/live(\?|$)/u, (route) => {
    const server = route.connectToServer();
    route.onMessage((message) => {
      const judged = liveFrame(message, listed);
      if ("write" in judged) {
        writes.stopped.push(judged.write);
        return;
      }
      if ("unlisted" in judged) {
        writes.views.add(judged.unlisted);
        return;
      }
      if (judged.view !== undefined) writes.views.add(judged.view);
      server.send(message);
    });
    server.onMessage((message) => route.send(message));
  });
  return writes;
}
