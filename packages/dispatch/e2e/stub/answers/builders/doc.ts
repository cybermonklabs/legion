/** Typed `/ws/doc/{artifact}` builder and Hocuspocus / Yjs document synthesis.
 *
 *  Takes a document's markdown and the ordered block ids of its `GET /api/v1/artifacts/{id}/blocks`
 *  entry, parses the markdown with `@legion/proof-editor/headless` using the shipped `blocks.json`,
 *  stamps each listed block node's `blockId` in pre-order (matching Go's `RenderWithBlockOffsets`),
 *  encodes the Yjs document update, and answers the page's Hocuspocus frames as Dispatch's
 *  document server answers a read-write page's. That server is ygo's `provider/websocket`
 *  (`peer.go#handleMessage` in the fork `packages/envoy/go.mod` pins), which
 *  `packages/envoy/internal/dispatch/docs/service.go` runs with Hocuspocus framing:
 *  `Auth -> SyncStep1 + Authenticated`, `SyncStep1 -> SyncStep2` (the server sends a state past
 *  64 KiB as Update frames before it), `Awareness -> Awareness` and
 *  `SyncStep2 / Update -> SyncStatus`. The server sends its own SyncStep1 as the socket opens;
 *  the fixture sends a frame only in answer to one the page sends, so it sends that SyncStep1
 *  with Authenticated. */
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import type * as ProofHeadless from "@legion/proof-editor/headless";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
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

/** Go renders cell paragraphs inline and omits schema-filled opening paragraphs
 *  (`render_table.go:60-65`, `render.go:177-182,477-479,605-615`). */
function unlistedBlock(
  type: string,
  parentType: string | undefined,
  index: number,
  siblings: number,
  children: number
): boolean {
  if (UNLISTED_BLOCK_NODE_TYPES[type] === true) return true;
  if (type !== "paragraph") return false;
  if (parentType === "table_cell" || parentType === "table_header") return true;
  if (index !== 0 || children !== 0) return false;
  if (parentType === "doc") return siblings === 1;
  if (siblings < 2) return false;
  return (
    parentType === "list_item" ||
    shippedBlockSchemaJson.types.some(
      (block) =>
        block.name === parentType &&
        (block.content === "paragraph+" || block.content === "paragraph+ bullet_list?")
    )
  );
}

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

/** Prepares Go's live attributes and replaces every identified block's `blockId` in pre-order.
 *  Listed blocks take the ordered ids from `GET /api/v1/artifacts/{id}/blocks`. Structural nodes
 *  and paragraphs Go does not render as blocks take deterministic ids.
 *  Throws for too few or too many listed ids. */
function applyOrderedBlockIds(
  doc: ProseMirrorNode,
  blockIds: readonly string[],
  isIdentifiedBlock: ProofHeadlessModule["isIdentifiedBlock"]
): ProseMirrorNode {
  let listedIndex = 0;
  let subIndex = 0;

  const visit = (node: ProseMirrorNode, parent?: ProseMirrorNode, index = 0): ProseMirrorNode => {
    if (node.isText) return node;
    let attrs = node.attrs;
    // Match Go's liveAttrs (`pmdoc/update.go:243-280`). Yjs omits null attributes,
    // so an unaligned table must carry "none" instead of taking Proof's "left" default.
    switch (node.type.name) {
      case "table_cell":
      case "table_header":
        if (attrs.alignment === null) attrs = { ...attrs, alignment: "none" };
        break;
      case "code_block":
        if (attrs.language === null) attrs = { ...attrs, language: "" };
        break;
      case "image":
        if (attrs.title === null) attrs = { ...attrs, title: "" };
        break;
    }
    if (isIdentifiedBlock(node)) {
      if (
        unlistedBlock(
          node.type.name,
          parent?.type.name,
          index,
          parent?.childCount ?? 0,
          node.childCount
        )
      ) {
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
      children.push(visit(node.child(i), node, i));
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
  /** The live document's ProseMirror JSON, with Go's liveNulls values rather than parser nulls. */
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
 *  `listedOnly` is true (default), excludes structural nodes and unwritten paragraphs
 *  so the result matches `GET /api/v1/artifacts/{id}/blocks`. */
export function extractBlockIds(pmJson: unknown, listedOnly = true): string[] {
  const ids: string[] = [];
  const walk = (node: unknown, parentType?: string, index = 0, siblings = 0): void => {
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
        (typeof record.type === "string" &&
          !unlistedBlock(record.type, parentType, index, siblings, record.content?.length ?? 0)))
    ) {
      ids.push(id);
    }
    if (Array.isArray(record.content)) {
      for (const [i, child] of record.content.entries()) {
        walk(child, record.type, i, record.content.length);
      }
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
  return documentFromJSON(engine.schema, raw as DocumentJSON).toJSON() as Record<string, unknown>;
}

/** Encodes a Hocuspocus `SyncStep1` frame (`[0, 0, varBytes(stateVector)]`). */
export function encodeSyncStep1Frame(docName: string, ydoc: Y.Doc): Uint8Array {
  const enc = encoding.createEncoder();
  encoding.writeVarString(enc, docName);
  encoding.writeVarUint(enc, MessageType.Sync);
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
  encoding.writeVarUint(enc, MessageType.Sync);
  syncProtocol.writeSyncStep2(enc, ydoc, clientStateVector);
  return encoding.toUint8Array(enc);
}

/** Encodes a Hocuspocus `Authenticated` frame (`[2, 2, varString(scope)]`). */
export function encodeAuthenticatedFrame(docName: string, scope: string): Uint8Array {
  const enc = encoding.createEncoder();
  encoding.writeVarString(enc, docName);
  encoding.writeVarUint(enc, MessageType.Auth);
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
  encoding.writeVarUint(enc, MessageType.Awareness);
  encoding.writeVarUint8Array(enc, payload);
  return encoding.toUint8Array(enc);
}

/** Encodes a Hocuspocus `SyncStatus` frame (`[8, applied ? 1 : 0]`). */
export function encodeSyncStatusFrame(docName: string, applied: boolean): Uint8Array {
  const enc = encoding.createEncoder();
  encoding.writeVarString(enc, docName);
  encoding.writeVarUint(enc, MessageType.SyncStatus);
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
  if (messageType === MessageType.Sync) {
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
  if (messageType === MessageType.Awareness) {
    return { docName, kind: "awareness", payload: decoding.readVarUint8Array(dec) };
  }
  if (messageType === MessageType.Auth) {
    const subType = decoding.readVarUint(dec);
    if (subType === AUTH_TOKEN) {
      return { docName, kind: "auth-token", token: decoding.readVarString(dec) };
    }
    if (subType === AUTH_AUTHENTICATED) {
      return { docName, kind: "authenticated", scope: decoding.readVarString(dec) };
    }
    return { docName, kind: "unknown", messageType };
  }
  if (messageType === MessageType.QueryAwareness) {
    return { docName, kind: "query-awareness" };
  }
  if (messageType === MessageType.SyncStatus) {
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

/** Answers one Hocuspocus frame sent by the page against `docState`, as the module header says
 *  the document server answers a read-write page's frame (`Auth -> SyncStep1 + Authenticated`,
 *  `SyncStep1 -> SyncStep2`, `Awareness -> Awareness`,
 *  `SyncStep2 / Update -> SyncStatus(applied=true)`). */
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

/** Typed `/ws/doc/{artifact}` builder.
 *  The empty default retains Proof's identified paragraph, which Go renders with no listed blocks
 *  (`pmdoc/render.go:177-182`). */
export const docFrames = defineDocBuilder(
  { name: "docFrames" },
  {
    artifactId: "00000000-0000-4000-8000-000000000001",
    markdown: "",
    blockIds: [],
    scope: "read-write",
  }
);
