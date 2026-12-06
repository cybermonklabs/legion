/** Typed `/ws/doc/{artifact}` builder and Hocuspocus / Yjs document synthesis (plan D10).
 *
 *  Takes a document's markdown and the ordered block ids of its `GET /api/v1/artifacts/{id}/blocks`
 *  entry, parses the markdown with `@legion/proof-editor/headless` using the shipped `blocks.json`,
 *  stamps each listed block node's `blockId` in pre-order (matching Go's `RenderWithBlockOffsets`),
 *  encodes the Yjs document update, and answers the page's Hocuspocus frames in the order the
 *  base recordings show (`Auth -> SyncStep1 + Authenticated`, `SyncStep1 -> SyncStep2`,
 *  `Awareness -> Awareness`, `SyncStep2 / Update -> SyncStatus`). */
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import type * as ProofHeadless from "@legion/proof-editor/headless";
import { Y } from "@legion/proof-editor/sync-wire";
import * as decoding from "lib0/decoding";
import * as encoding from "lib0/encoding";
import type { Node as ProseMirrorNode } from "prosemirror-model";
import { prosemirrorToYXmlFragment, yXmlFragmentToProsemirrorJSON } from "y-prosemirror";
import * as syncProtocol from "y-protocols/sync";

import shippedBlockSchemaJson from "../../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json" with {
  type: "json",
};
import { defineDocBuilder, type StubDocAnswer } from "../answer";

const BLOCK_ID_ATTR = "blockId";
const DOC_STATE_BUN_SCRIPT = fileURLToPath(new URL("./doc-state-bun.ts", import.meta.url));

/** Structural sub-block node types that Proof's editor stamps with `blockId` (`block-ids.ts`) but
 *  Go's `RenderWithBlockOffsets` (`GET /api/v1/artifacts/{id}/blocks`) never lists
 *  (`packages/envoy/internal/dispatch/pmdoc/pointers_test.go:196-198,235`). */
export const UNLISTED_BLOCK_NODE_TYPES: Readonly<Record<string, true>> = {
  list_item: true,
  table_header_row: true,
  table_row: true,
  table_cell: true,
  table_header: true,
};

const shippedBlockSchema = shippedBlockSchemaJson as unknown as ProofHeadless.BlockSchema;

const HOCUSPOCUS_MESSAGE_SYNC = 0;
const HOCUSPOCUS_MESSAGE_AWARENESS = 1;
const HOCUSPOCUS_MESSAGE_AUTH = 2;
const HOCUSPOCUS_MESSAGE_QUERY_AWARENESS = 3;
const HOCUSPOCUS_MESSAGE_SYNC_STATUS = 8;

const AUTH_TOKEN = 0;
const AUTH_AUTHENTICATED = 2;

const SYNC_STEP_1 = 0;
const SYNC_STEP_2 = 1;
const SYNC_UPDATE = 2;

type ProofHeadlessModule = typeof ProofHeadless;

let headlessModulePromise: Promise<ProofHeadlessModule> | undefined;
let headlessEnginePromise: Promise<ProofHeadless.HeadlessProofEditor> | undefined;
function loadProofHeadless(): Promise<ProofHeadlessModule> {
  // Node (Playwright) cannot statically load `@legion/proof-editor/headless` because its
  // `proof-sdk` dependency ships raw `.ts` files under `node_modules` (`e2e/engine-reading.ts`).
  headlessModulePromise ??= import("@legion/proof-editor/headless");
  return headlessModulePromise;
}

/** Returns the process-wide headless Proof editor engine loaded with the shipped `blocks.json`. */
export function getDocEngine(): Promise<ProofHeadless.HeadlessProofEditor> {
  headlessEnginePromise ??= loadProofHeadless().then(({ createHeadlessProof }) =>
    createHeadlessProof({
      blockSchema: shippedBlockSchema,
      readOnly: false,
    })
  );
  return headlessEnginePromise;
}

/** Replaces every identified block's `blockId` in pre-order: listed blocks take the ordered ids
 *  from `GET /api/v1/artifacts/{id}/blocks`, and structural sub-blocks (`list_item`, table rows
 *  and cells) take deterministic ids. Throws if `blockIds` has too few or too many entries. */
function applyOrderedBlockIds(
  doc: ProseMirrorNode,
  blockIds: readonly string[],
  isIdentifiedBlock: ProofHeadlessModule["isIdentifiedBlock"]
): ProseMirrorNode {
  let listedIndex = 0;
  let subIndex = 0;

  const visit = (node: ProseMirrorNode): ProseMirrorNode => {
    if (node.isText) return node;
    let attrs = node.attrs;
    if (isIdentifiedBlock(node)) {
      if (UNLISTED_BLOCK_NODE_TYPES[node.type.name] === true) {
        subIndex += 1;
        attrs = { ...attrs, [BLOCK_ID_ATTR]: `b-sub-${String(subIndex).padStart(6, "0")}` };
      } else {
        const id = blockIds[listedIndex];
        if (id === undefined) {
          throw new Error(
            `doc builder ran out of blockIds at listed block #${listedIndex + 1} (${node.type.name}): got ${blockIds.length}`
          );
        }
        listedIndex += 1;
        attrs = { ...attrs, [BLOCK_ID_ATTR]: id };
      }
    }
    const children: ProseMirrorNode[] = [];
    for (let i = 0; i < node.childCount; i += 1) {
      children.push(visit(node.child(i)));
    }
    return node.type.create(attrs, children, node.marks);
  };

  const stamped = visit(doc);
  if (listedIndex !== blockIds.length) {
    throw new Error(
      `doc builder received ${blockIds.length} blockIds but the parsed document has ${listedIndex} listed blocks`
    );
  }
  return stamped;
}

export interface BuiltDocState {
  readonly artifactId: string;
  readonly scope: "read-write" | "readonly";
  readonly ydoc: Y.Doc;
  readonly stateVector: Uint8Array;
  readonly update: Uint8Array;
  readonly pmJson: Record<string, unknown>;
}

const builtDocCache = new Map<string, Promise<BuiltDocState>>();

/** Parses `answer.markdown` with the headless Proof engine, stamps every listed block's `blockId`
 *  from `answer.blockIds` in order, and encodes the Yjs document state. Results are cached by
 *  `(artifactId, scope, markdown, blockIds)`. */
export function buildDocState(answer: StubDocAnswer): Promise<BuiltDocState> {
  const key = `${answer.artifactId}\0${answer.scope}\0${answer.markdown}\0${answer.blockIds.join("\x1f")}`;
  let pending = builtDocCache.get(key);
  if (pending === undefined) {
    pending = (async () => {
      if (!("Bun" in globalThis)) {
        const raw = execFileSync("bun", [DOC_STATE_BUN_SCRIPT], {
          encoding: "utf8",
          input: JSON.stringify({
            artifactId: answer.artifactId,
            markdown: answer.markdown,
            blockIds: answer.blockIds,
            scope: answer.scope,
          }),
        });
        const { updateBase64, pmJson } = JSON.parse(raw) as {
          readonly updateBase64: string;
          readonly pmJson: Record<string, unknown>;
        };
        const update = new Uint8Array(Buffer.from(updateBase64, "base64"));
        const ydoc = new Y.Doc();
        ydoc.clientID = 1;
        Y.applyUpdate(ydoc, update);
        return {
          artifactId: answer.artifactId,
          scope: answer.scope,
          ydoc,
          stateVector: Y.encodeStateVector(ydoc),
          update: Y.encodeStateAsUpdate(ydoc),
          pmJson,
        };
      }
      const [{ isIdentifiedBlock }, engine] = await Promise.all([
        loadProofHeadless(),
        getDocEngine(),
      ]);
      const parsed = engine.parseMarkdown(answer.markdown);
      const stamped = applyOrderedBlockIds(parsed, answer.blockIds, isIdentifiedBlock);
      const ydoc = new Y.Doc();
      // Fixed clientID so generated updates and state vectors are deterministic across runs.
      ydoc.clientID = 1;
      prosemirrorToYXmlFragment(stamped, ydoc.getXmlFragment("prosemirror"));
      return {
        artifactId: answer.artifactId,
        scope: answer.scope,
        ydoc,
        stateVector: Y.encodeStateVector(ydoc),
        update: Y.encodeStateAsUpdate(ydoc),
        pmJson: stamped.toJSON() as Record<string, unknown>,
      };
    })();
    builtDocCache.set(key, pending);
  }
  return pending;
}

/** Extracts the ordered `blockId` attributes from a ProseMirror JSON tree. When
 *  `listedOnly` is true (default), excludes `UNLISTED_BLOCK_NODE_TYPES` so the result matches
 *  `GET /api/v1/artifacts/{id}/blocks`. */
export function extractBlockIds(pmJson: unknown, listedOnly = true): string[] {
  const ids: string[] = [];
  const walk = (node: unknown): void => {
    if (node === null || typeof node !== "object") return;
    const record = node as {
      type?: string;
      attrs?: Record<string, unknown>;
      content?: readonly unknown[];
    };
    const id = record.attrs?.[BLOCK_ID_ATTR];
    if (
      typeof id === "string" &&
      id !== "" &&
      (!listedOnly ||
        (typeof record.type === "string" && UNLISTED_BLOCK_NODE_TYPES[record.type] !== true))
    ) {
      ids.push(id);
    }
    if (Array.isArray(record.content)) {
      for (const child of record.content) walk(child);
    }
  };
  walk(pmJson);
  return ids;
}

/** Decodes a Yjs update into a normalized ProseMirror JSON document via the headless schema. */
export async function decodeYjsUpdateToProseMirrorJson(
  update: Uint8Array
): Promise<Record<string, unknown>> {
  const engine = await getDocEngine();
  const ydoc = new Y.Doc();
  Y.applyUpdate(ydoc, update);
  const raw = yXmlFragmentToProsemirrorJSON(ydoc.getXmlFragment("prosemirror"));
  return engine.schema.nodeFromJSON(raw).toJSON() as Record<string, unknown>;
}

/** Encodes a Hocuspocus `SyncStep1` frame (`[0, 0, varBytes(stateVector)]`). */
export function encodeSyncStep1Frame(docName: string, ydoc: Y.Doc): Uint8Array {
  const enc = encoding.createEncoder();
  encoding.writeVarString(enc, docName);
  encoding.writeVarUint(enc, HOCUSPOCUS_MESSAGE_SYNC);
  syncProtocol.writeSyncStep1(enc, ydoc);
  return encoding.toUint8Array(enc);
}

/** Encodes a Hocuspocus `SyncStep2` frame (`[0, 1, varBytes(update)]`) for `clientStateVector`. */
export function encodeSyncStep2Frame(
  docName: string,
  ydoc: Y.Doc,
  clientStateVector?: Uint8Array
): Uint8Array {
  const enc = encoding.createEncoder();
  encoding.writeVarString(enc, docName);
  encoding.writeVarUint(enc, HOCUSPOCUS_MESSAGE_SYNC);
  syncProtocol.writeSyncStep2(enc, ydoc, clientStateVector);
  return encoding.toUint8Array(enc);
}

/** Encodes a Hocuspocus `Authenticated` frame (`[2, 2, varString(scope)]`). */
export function encodeAuthenticatedFrame(docName: string, scope: string): Uint8Array {
  const enc = encoding.createEncoder();
  encoding.writeVarString(enc, docName);
  encoding.writeVarUint(enc, HOCUSPOCUS_MESSAGE_AUTH);
  encoding.writeVarUint(enc, AUTH_AUTHENTICATED);
  encoding.writeVarString(enc, scope);
  return encoding.toUint8Array(enc);
}

/** Encodes a Hocuspocus `Awareness` frame (`[1, varBytes(payload)]`). */
export function encodeAwarenessFrame(
  docName: string,
  payload: Uint8Array = Uint8Array.of(0)
): Uint8Array {
  const enc = encoding.createEncoder();
  encoding.writeVarString(enc, docName);
  encoding.writeVarUint(enc, HOCUSPOCUS_MESSAGE_AWARENESS);
  encoding.writeVarUint8Array(enc, payload);
  return encoding.toUint8Array(enc);
}

/** Encodes a Hocuspocus `SyncStatus` frame (`[8, applied ? 1 : 0]`). */
export function encodeSyncStatusFrame(docName: string, applied: boolean): Uint8Array {
  const enc = encoding.createEncoder();
  encoding.writeVarString(enc, docName);
  encoding.writeVarUint(enc, HOCUSPOCUS_MESSAGE_SYNC_STATUS);
  encoding.writeVarUint(enc, applied ? 1 : 0);
  return encoding.toUint8Array(enc);
}

export type DecodedHocuspocusFrame =
  | { readonly docName: string; readonly kind: "auth-token"; readonly token: string }
  | { readonly docName: string; readonly kind: "authenticated"; readonly scope: string }
  | { readonly docName: string; readonly kind: "sync-step-1"; readonly stateVector: Uint8Array }
  | { readonly docName: string; readonly kind: "sync-step-2"; readonly update: Uint8Array }
  | { readonly docName: string; readonly kind: "sync-update"; readonly update: Uint8Array }
  | { readonly docName: string; readonly kind: "awareness"; readonly payload: Uint8Array }
  | { readonly docName: string; readonly kind: "query-awareness" }
  | { readonly docName: string; readonly kind: "sync-status"; readonly applied: boolean }
  | { readonly docName: string; readonly kind: "unknown"; readonly messageType: number };

/** Decodes one binary Hocuspocus wire frame. */
export function decodeHocuspocusFrame(frame: Uint8Array): DecodedHocuspocusFrame {
  const dec = decoding.createDecoder(frame);
  const docName = decoding.readVarString(dec);
  const messageType = decoding.readVarUint(dec);
  if (messageType === HOCUSPOCUS_MESSAGE_SYNC) {
    const subType = decoding.readVarUint(dec);
    const payload = decoding.readVarUint8Array(dec);
    if (subType === SYNC_STEP_1) {
      return { docName, kind: "sync-step-1", stateVector: payload };
    }
    if (subType === SYNC_STEP_2) {
      return { docName, kind: "sync-step-2", update: payload };
    }
    if (subType === SYNC_UPDATE) {
      return { docName, kind: "sync-update", update: payload };
    }
    return { docName, kind: "unknown", messageType };
  }
  if (messageType === HOCUSPOCUS_MESSAGE_AWARENESS) {
    return { docName, kind: "awareness", payload: decoding.readVarUint8Array(dec) };
  }
  if (messageType === HOCUSPOCUS_MESSAGE_AUTH) {
    const subType = decoding.readVarUint(dec);
    if (subType === AUTH_TOKEN) {
      return { docName, kind: "auth-token", token: decoding.readVarString(dec) };
    }
    if (subType === AUTH_AUTHENTICATED) {
      return { docName, kind: "authenticated", scope: decoding.readVarString(dec) };
    }
    return { docName, kind: "unknown", messageType };
  }
  if (messageType === HOCUSPOCUS_MESSAGE_QUERY_AWARENESS) {
    return { docName, kind: "query-awareness" };
  }
  if (messageType === HOCUSPOCUS_MESSAGE_SYNC_STATUS) {
    return { docName, kind: "sync-status", applied: decoding.readVarUint(dec) === 1 };
  }
  return { docName, kind: "unknown", messageType };
}

/** Applies a server's document update to the client's accumulated state. A SyncStep2 can be
 *  empty when an earlier Update already supplied the document, so neither replaces the other. */
export function applyDocSyncFrame(ydoc: Y.Doc, frame: DecodedHocuspocusFrame): void {
  if (frame.kind === "sync-step-2" || frame.kind === "sync-update") {
    Y.applyUpdate(ydoc, frame.update);
  }
}

/** Answers one Hocuspocus frame sent by the page against `docState`, matching the server's frame
 *  order in the base recordings (`Auth -> SyncStep1 + Authenticated`, `SyncStep1 -> SyncStep2`,
 *  `Awareness -> Awareness`, `SyncStep2 / Update -> SyncStatus(applied=true)`). */
export function answerHocuspocusFrame(
  docState: BuiltDocState,
  pageFrame: Uint8Array
): readonly Uint8Array[] {
  const decoded = decodeHocuspocusFrame(pageFrame);
  const docName = decoded.docName || docState.artifactId;
  switch (decoded.kind) {
    case "auth-token":
      return [
        encodeSyncStep1Frame(docName, docState.ydoc),
        encodeAuthenticatedFrame(docName, docState.scope),
      ];
    case "sync-step-1":
      return [encodeSyncStep2Frame(docName, docState.ydoc, decoded.stateVector)];
    case "awareness":
      return [encodeAwarenessFrame(docName, decoded.payload)];
    case "query-awareness":
      return [encodeAwarenessFrame(docName)];
    case "sync-step-2":
    case "sync-update":
      return [encodeSyncStatusFrame(docName, true)];
    default:
      return [];
  }
}

/** Typed `/ws/doc/{artifact}` builder (plan D4, D10). */
export const docFrames = defineDocBuilder(
  { name: "docFrames" },
  {
    artifactId: "00000000-0000-4000-8000-000000000001",
    markdown: "",
    blockIds: [],
    scope: "read-write",
  }
);
