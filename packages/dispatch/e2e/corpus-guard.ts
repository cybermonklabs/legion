/** The guard on a corpus that rows share. Where several rows draw pages of one seed, a row whose
 *  page writes to it changes what every later row reads. The guard makes that a failure of the row
 *  that wrote, by name, and keeps the write from reaching the corpus at all. Two kinds of row use
 *  it: the visual rows (`e2e/visual-guard.ts`, over the corpus the host seeded once), and the rows
 *  of a block seeded once (`e2e/block-seed.ts`, over the block's seed).
 *
 *  - The guard aborts and records `DELETE`, `PATCH`, `POST` and `PUT` requests to `/api/` and
 *    `/auth/` (`WRITE_METHODS` in `web/src/api/client.ts`). It lets a page repeat a read mark
 *    the seed already wrote (`isSeededReadMark`), because repeating it moves nothing.
 *  - On a document socket (`/ws/doc/`), the guard checks Yjs updates and sync replies against
 *    its copy of the server's document and the derived changes it already dropped. It drops
 *    and counts repeated updates and updates that only change attributes the editor derives
 *    on load. No rendering carries those attributes, and the next load derives them again.
 *    It drops and records frames that make other changes or that it cannot read. The page's
 *    reads, awareness and authentication still pass.
 *  - On the live socket (`/ws/live`), the guard passes unsubscribes and subscribes of the view
 *    kinds its caller lists. It drops subscribes of other view kinds. It records the kind of
 *    each subscribe, passed or dropped. It drops other frames and records them as stopped writes.
 *
 *  The caller fails the row on a stopped write. Reporting a write after forwarding it would leave
 *  the corpus changed for later rows, so the guard reports writes without forwarding them. A
 *  write the server makes while it answers a read is beyond what a page can stop.
 *
 *  It reads no file when it is imported, and imports nothing that reaches `./psql`, as
 *  `e2e/visual.e2e.ts` requires of what it imports. */

import { changesOnlyDerived, Y } from "@legion/proof-editor/sync-wire";
import type { Page } from "@playwright/test";
import { createDecoder, readVarUint } from "lib0/decoding";

import { SYNC_STEP_2, SYNC_UPDATE, syncMessage } from "./document-frames";
import type { SeededReadMarks } from "./review-routes";

/** The methods that write (`WRITE_METHODS` in `web/src/api/client.ts`). */
const WRITE_METHODS: Record<string, true> = { DELETE: true, PATCH: true, POST: true, PUT: true };

/** The two read marks a page of the shot set writes as it draws: the broadcast page's read of its
 *  replies (`useMarkShownRepliesRead`), by session, and the Spec tab's read of the spec
 *  (`useSpecMarks`), by document. */
const AGENT_READ_MARK = /^\/api\/v1\/me\/agents\/([^/]+)\/state$/u;
const DOCUMENT_READ_MARK = /^\/api\/v1\/me\/documents\/([^/]+)\/read$/u;

/** The guard records the writes it stopped on one row's page. Its derived count includes dropped
 *  repeats and changes to attributes the editor derives on load. It records each distinct API or
 *  sign-in read path, and each distinct live view kind the page tried to subscribe to, whether
 *  passed or dropped. */
export interface CorpusWrites {
  readonly stopped: string[];
  derived: number;
  readonly reads: Set<string>;
  readonly views: Set<string>;
}

/** `value`'s fields when it is a plain JSON object, else undefined. */
export function plainObject(value: unknown): Readonly<Record<string, unknown>> | undefined {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return undefined;
  return Object.fromEntries(Object.entries(value));
}

/** `value` when it is an array of strings, else undefined. */
export function stringList(value: unknown): readonly string[] | undefined {
  return Array.isArray(value) && value.every((item) => typeof item === "string")
    ? value
    : undefined;
}

/** Whether a request is a read mark exactly as `seeded` holds it, and so a repeat that moves
 *  nothing: a `PUT` of one session's state whose body is `read_replies` alone, every id of it one
 *  the seed marked read for that session; or a `PUT` of one document's read whose body is
 *  `version` alone, the version the seed wrote. Any other field, reply or version is a write the
 *  seed never made: a lower version moves the read back (`putDocumentRead`), and an id the seed
 *  did not mark marks one more reply read. */
export function isSeededReadMark(
  method: string,
  path: string,
  body: unknown,
  seeded: SeededReadMarks
): boolean {
  const fields = plainObject(body);
  if (method !== "PUT" || fields === undefined) return false;
  const keys = Object.keys(fields);
  const agent = AGENT_READ_MARK.exec(path);
  if (agent !== null) {
    const session = decodeURIComponent(agent[1] ?? "");
    // `Object.hasOwn`, not indexing alone: the seed's maps inherit `Object.prototype`, so a path
    // naming `constructor` would read a function.
    const marked = Object.hasOwn(seeded.agents, session) ? seeded.agents[session] : undefined;
    const replies = stringList(fields.read_replies);
    return (
      marked !== undefined &&
      keys.length === 1 &&
      replies !== undefined &&
      replies.length > 0 &&
      replies.every((id) => marked.includes(id))
    );
  }
  const document = DOCUMENT_READ_MARK.exec(path);
  if (document !== null) {
    const id = decodeURIComponent(document[1] ?? "");
    const version = Object.hasOwn(seeded.documents, id) ? seeded.documents[id] : undefined;
    return version !== undefined && keys.length === 1 && fields.version === version;
  }
  return false;
}

/** Applies to `shadow` the document state a frame the server sent carries: its sync reply and
 *  each update after it. The guard reads a page's frame against this copy, which holds what the
 *  server holds as far as the page has been told. */
export function followServer(frame: Uint8Array, shadow: Y.Doc): void {
  try {
    const message = syncMessage(frame);
    if (message?.subtype === SYNC_STEP_2 || message?.subtype === SYNC_UPDATE) {
      Y.applyUpdate(shadow, message.payload);
    }
  } catch {
    // A frame the guard cannot read leaves the copy as it was; a page frame read against it is
    // then judged without that state, which can only make the guard stop more.
  }
}

/** What a frame a page sent on a document socket would change, or `undefined` for one that
 *  changes nothing, read against `shadow`: the server's document as `followServer` keeps it, and
 *  the stamps this guard dropped as derived. Each Yjs update (sync subtype 2) and sync reply
 *  (subtype 1) is applied to a copy of the shadow and judged by what all the transactions of that
 *  apply changed: after a remote change to text that holds a mark, Yjs runs a formatting cleanup
 *  in a transaction of its own, whose change set is empty when it cleans nothing. A transaction
 *  that changed nothing counts toward none of the cases below:
 *
 *  - nothing, a reply with no struct: the reply a page with no change of its own sends, whose
 *    delete set (every Yjs v1 update carries its document's whole one) deletes nothing the server
 *    has not. It passes.
 *  - nothing else: a repeat, of what the server sent or of a stamp the guard dropped. It is dropped
 *    as `"derived"`, since forwarding a dropped stamp's repeat would write that stamp.
 *  - only attributes the editor derives on every load (a heading's id, an ordered list item's
 *    label; `changesOnlyDerived`, `@legion/proof-editor/sync-wire`): the server settles
 *    those without a version, no rendering carries them, and the next load derives them again. It
 *    is dropped as `"derived"`, not named.
 *  - anything else, a deletion included, or a change the shadow cannot place: a write.
 *
 *  A frame that does not parse is a write too, since the guard cannot say it changes nothing. */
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
      // The page holds the stamp though the server never will, and the page's next update
      // follows it; the shadow takes it too, so that update reads against what the page has.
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

/** What a frame a page sent on the live socket does: `pass`es for an unsubscribe and for a
 *  subscribe of a view kind `listed` holds, whose kind it names; a subscribe of a kind `listed`
 *  refuses is `unlisted`, and anything else - another type, a frame that is no JSON object, a
 *  binary one - is a `write` the guard cannot place. The socket takes nothing but subscribe and
 *  unsubscribe (`liveSocketFrame`, packages/envoy/internal/dispatch/api/live_socket.go). */
export function liveFrame(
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
    // The caller's list of view kinds is fixed data for the row, never a page state.
    return listed(kind) ? { pass: true, view: kind } : { unlisted: kind };
  }
  return {
    write: `a live socket frame that is no subscribe or unsubscribe: ${frame.slice(0, 200)}`,
  };
}

/** Installs the guard on `page`, before its first navigation: Playwright routes only what a page
 *  sends after the route is in place. `seeded` is the read marks the seed wrote, which a page may
 *  write again exactly as they stand; `listed` says which live view kinds the page may subscribe. */
export async function guardCorpus(
  page: Page,
  seeded: SeededReadMarks,
  listed: (kind: string) => boolean
): Promise<CorpusWrites> {
  const writes: CorpusWrites = { derived: 0, reads: new Set(), stopped: [], views: new Set() };
  // The API and the sign-in routes beside it (`/auth/whoami`, `/auth/logout`): a read of either is
  // recorded, and a write to either is stopped, a sign-in route having no read mark the seed wrote.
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
