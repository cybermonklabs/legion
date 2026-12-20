/** The framing of a document socket (`/ws/doc/`): what a frame a page or the server sends there
 *  carries, for a row or helper that reads those frames. It holds no policy on what a frame may
 *  change, and imports nothing that reaches `./psql`, since `e2e/corpus-guard.ts` imports it,
 *  `e2e/visual.e2e.ts` reaches that through `e2e/visual-guard.ts`, and requires that of what it
 *  imports.
 *
 *  `documentFrame` is what `documentTransport` (`e2e/editor.ts`) reads of each frame: its
 *  Hocuspocus document and message type, for a Yjs sync message its kind, its update and the
 *  clocks of the structs and deletions that update holds, and for a stateless message and an
 *  authentication message what they say. It reads with the decoders the editor's pending sync
 *  reads with (`@legion/proof-editor/sync-wire`), so a frame is read as the page that sent it
 *  reads it. */
import { DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX } from "@legion/contracts/dispatch-api-limits";
import { MessageType, readField, Y } from "@legion/proof-editor/sync-wire";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";

/** Hocuspocus's message type for a Yjs sync message, and y-protocols' sync subtypes. */
const SYNC_MESSAGE = 0;
export const SYNC_STEP_2 = 1;
export const SYNC_UPDATE = 2;

/** The sync message a document frame carries - its document, its y-protocols subtype and its
 *  update or state vector - or `undefined` for a frame of another message type (awareness,
 *  authentication). A frame is `<document name><message type><payload>` (Hocuspocus's framing, as
 *  `e2e/acceptance/socket-scope.ts` writes it). */
export function syncMessage(
  frame: Uint8Array
): { document: string; subtype: number; payload: Uint8Array } | undefined {
  const decoder = createDecoder(frame);
  const document = readVarString(decoder);
  if (readVarUint(decoder) !== SYNC_MESSAGE) return undefined;
  const subtype = readVarUint(decoder);
  return { document, payload: readVarUint8Array(decoder), subtype };
}

/** The clocks `from` up to, not including, `to` of one Yjs client. */
export interface ClientClockRange {
  readonly client: number;
  readonly from: number;
  readonly to: number;
}

/** One whole frame of a routed document socket, as the page wrote it or the server sent it. */
export interface DocumentFrame {
  /** Its place among every frame the transport saw, in both directions, from 0. */
  readonly index: number;
  /** Its socket: 0 for the first the transport routed, counting reconnects and reloads. */
  readonly socket: number;
  readonly from: "page" | "server";
  /** The frame as it crossed. */
  readonly message: string | Buffer;
  readonly document?: string;
  /** Its Hocuspocus message type (`MessageType`). */
  readonly type?: number;
  /** For a sync message, its y-protocols kind. */
  readonly sync?: "step1" | "step2" | "update";
  /** For a SyncStep2 or an Update, the Yjs update it carries, as the bytes the frame holds. */
  readonly update?: Uint8Array;
  /** The structs of `update`, as one run of clocks per client and stretch. */
  readonly clocks: readonly ClientClockRange[];
  /** The deletions of `update`. Every update a page writes repeats the deletions it holds, so
   *  these say nothing of which edit a frame sends. */
  readonly deletes: readonly ClientClockRange[];
  /** For a SyncStatus, its flag: 1 for a frame the server applied, 0 for one it did not. */
  readonly status?: number;
  /** For a Stateless message, its payload: the server's refusal message among them
   *  (`DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX`, read with `refusalMessages`). */
  readonly stateless?: string;
  /** For an authentication message, its Hocuspocus kind (0 a token, 1 a refusal, 2 the
   *  server's admission) and, for an admission, the scope it names (`read-write`, `readonly`). */
  readonly auth?: { readonly kind: number; readonly scope?: string };
  /** Why the frame could not be read, for a binary frame no reader above takes. */
  readonly unreadable?: string;
}

/** The structs of the Yjs update `update`, as one run of clocks per client and stretch, and its
 *  deletions, as `DocumentFrame` reads a frame's. */
export function updateClocks(update: Uint8Array): {
  readonly clocks: readonly ClientClockRange[];
  readonly deletes: readonly ClientClockRange[];
} {
  const { ds, structs } = Y.decodeUpdate(update);
  const clocks: ClientClockRange[] = [];
  for (const struct of structs) {
    if (struct instanceof Y.Skip) continue;
    const { client, clock } = struct.id;
    const last = clocks.at(-1);
    if (last?.client === client && last.to === clock) {
      clocks[clocks.length - 1] = { ...last, to: clock + struct.length };
    } else {
      clocks.push({ client, from: clock, to: clock + struct.length });
    }
  }
  const deletes = [...ds.clients].flatMap(([client, items]) =>
    items.map(({ clock, len }) => ({ client, from: clock, to: clock + len }))
  );
  return { clocks, deletes };
}

/** The frame `message`, read. A frame that does not read is kept with the reason, so the
 *  transport still forwards it and a count that needs its clocks can refuse it. */
export function documentFrame(
  message: string | Buffer,
  from: DocumentFrame["from"],
  index: number,
  socket: number
): DocumentFrame {
  const frame = { clocks: [], deletes: [], from, index, message, socket };
  if (typeof message === "string") return frame;
  try {
    const decoder = createDecoder(message);
    const document = new TextDecoder().decode(readField(decoder));
    const type = readVarUint(decoder);
    if (type === MessageType.SyncStatus) {
      return { ...frame, document, status: readVarUint(decoder), type };
    }
    if (type === MessageType.Stateless) {
      return { ...frame, document, stateless: new TextDecoder().decode(readField(decoder)), type };
    }
    if (type === MessageType.Auth) {
      const kind = readVarUint(decoder);
      // @hocuspocus/common's AuthMessageType: Token 0, PermissionDenied 1, Authenticated 2; an
      // admission carries its scope.
      const scope = kind === 2 ? new TextDecoder().decode(readField(decoder)) : undefined;
      return { ...frame, auth: scope === undefined ? { kind } : { kind, scope }, document, type };
    }
    if (type !== MessageType.Sync) return { ...frame, document, type };
    // y-protocols' sync kinds: messageYjsSyncStep1, messageYjsSyncStep2 and messageYjsUpdate.
    const kind = (["step1", "step2", "update"] as const)[readVarUint(decoder)];
    if (kind === undefined) return { ...frame, document, type };
    const payload = readField(decoder);
    if (kind === "step1") return { ...frame, document, sync: kind, type };
    const { clocks, deletes } = updateClocks(payload);
    return { ...frame, clocks, deletes, document, sync: kind, type, update: payload };
  } catch (error) {
    return { ...frame, unreadable: String(error) };
  }
}

/** Whether `frame`, or the clocks of an update (`updateClocks`), carry a struct of `range`. */
export function carriesClocks(
  frame: Pick<DocumentFrame, "clocks">,
  range: ClientClockRange
): boolean {
  return frame.clocks.some(
    (clocks) => clocks.client === range.client && clocks.from < range.to && range.from < clocks.to
  );
}

/** The refusal messages among `frames`, in order: each Stateless payload that starts with
 *  `DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX`. The server sends a page other Stateless messages too,
 *  and a page ignores a payload it does not know, so this passes over each of them. */
export function refusalMessages(frames: readonly Pick<DocumentFrame, "stateless">[]): string[] {
  return frames.flatMap(({ stateless }) =>
    stateless?.startsWith(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX) ? [stateless] : []
  );
}
