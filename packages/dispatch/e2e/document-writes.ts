/** What counts as a write a page makes, for the guards that hold a page to none: the visual
 *  review's guard on its shared corpus (`e2e/visual-guard.ts`) and the layout rows' hold while a
 *  route opens a document (`e2e/layout-sockets.ts`). It reads no file, so a layout row that
 *  imports it reads nothing the stubbed layer does not ship. */
import { changesOnlyDerived, Y } from "@legion/proof-editor/sync-wire";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";

/** The methods that write (`WRITE_METHODS` in `web/src/api/client.ts`). */
export const WRITE_METHODS: Record<string, true> = {
  DELETE: true,
  PATCH: true,
  POST: true,
  PUT: true,
};

const textEncoder = new TextEncoder();

/** The bytes of a frame a document socket carried: a text frame's UTF-8, a binary frame's copied. */
export function bytesOf(message: string | Buffer): Uint8Array {
  return new Uint8Array(typeof message === "string" ? textEncoder.encode(message) : message);
}

/** Hocuspocus's message type for a Yjs sync message, and y-protocols' sync subtypes. */
const SYNC_MESSAGE = 0;
const SYNC_STEP_2 = 1;
const SYNC_UPDATE = 2;

/** The sync message a document frame carries - its document, its y-protocols subtype and its
 *  update or state vector - or `undefined` for a frame of another message type (awareness,
 *  authentication). A frame is `<document name><message type><payload>` (Hocuspocus's framing, as
 *  `e2e/acceptance/socket-scope.ts` writes it). */
function syncMessage(
  frame: Uint8Array
): { document: string; subtype: number; payload: Uint8Array } | undefined {
  const decoder = createDecoder(frame);
  const document = readVarString(decoder);
  if (readVarUint(decoder) !== SYNC_MESSAGE) return undefined;
  const subtype = readVarUint(decoder);
  return { document, payload: readVarUint8Array(decoder), subtype };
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
