import { MessageType, readField, Y } from "@legion/proof-editor/sync-wire";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";

const statelessDecoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
const SYNC_MESSAGE = 0;
export const SYNC_STEP_2 = 1;
export const SYNC_UPDATE = 2;

export function syncMessage(
  frame: Uint8Array
): { document: string; subtype: number; payload: Uint8Array } | undefined {
  const decoder = createDecoder(frame);
  const document = readVarString(decoder);
  if (readVarUint(decoder) !== SYNC_MESSAGE) return undefined;
  const subtype = readVarUint(decoder);
  return { document, payload: readVarUint8Array(decoder), subtype };
}

export interface ClientClockRange {
  readonly client: number;
  readonly from: number;
  readonly to: number;
}

export interface DocumentFrame {
  readonly index: number;
  readonly socket: number;
  readonly from: "page" | "server";
  readonly message: string | Buffer;
  readonly document?: string;
  readonly type?: number;
  readonly sync?: "step1" | "step2" | "update";
  readonly update?: Uint8Array;
  readonly clocks: readonly ClientClockRange[];
  readonly deletes: readonly ClientClockRange[];
  readonly status?: number;
  readonly stateless?: string;
  readonly auth?: { readonly kind: number; readonly scope?: string };
  readonly unreadable?: string;
}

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
      // Preserve the same leading bytes as the server's reserved-prefix check.
      return { ...frame, document, stateless: statelessDecoder.decode(readField(decoder)), type };
    }
    if (type === MessageType.Auth) {
      const kind = readVarUint(decoder);
      const scope = kind === 2 ? new TextDecoder().decode(readField(decoder)) : undefined;
      return { ...frame, auth: scope === undefined ? { kind } : { kind, scope }, document, type };
    }
    if (type !== MessageType.Sync) return { ...frame, document, type };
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

export function carriesClocks(
  frame: Pick<DocumentFrame, "clocks">,
  range: ClientClockRange
): boolean {
  return frame.clocks.some(
    (clocks) => clocks.client === range.client && clocks.from < range.to && range.from < clocks.to
  );
}
