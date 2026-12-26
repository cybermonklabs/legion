import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/document-json";
import { changesOnlyDerived, Y } from "@legion/proof-editor/sync-wire";

import { type ClientClockRange, carriesClocks, updateClocks } from "../document-frames";
import { sql } from "../psql";
import { updateOf, type WireFrame } from "./doc-wire";

export const FRAGMENT = "prosemirror";

const hashedMarkName = /(.*)(--[a-zA-Z0-9+/=]{8})$/u;

function nodesOf(child: unknown): DocumentJSON[] {
  if (child instanceof Y.XmlText) {
    const runs: { insert: unknown; attributes?: Record<string, unknown> }[] = child.toDelta();
    return runs.map((run) => {
      const marks: DocumentMarkJSON[] = Object.entries(run.attributes ?? {}).map(
        ([name, attrs]) => ({
          attrs: (attrs ?? {}) as Record<string, unknown>,
          type: hashedMarkName.exec(name)?.[1] ?? name,
        })
      );
      return { text: String(run.insert), type: "text", ...(marks.length === 0 ? {} : { marks }) };
    });
  }
  if (!(child instanceof Y.XmlElement)) {
    throw new TypeError(`the ${FRAGMENT} fragment holds a ${String(child)}, no element or text`);
  }
  const attrs = child.getAttributes();
  const children = child.toArray().flatMap(nodesOf);
  return [
    {
      type: child.nodeName,
      ...(Object.keys(attrs).length === 0 ? {} : { attrs }),
      ...(children.length === 0 ? {} : { content: children }),
    },
  ];
}

export function treeOf(doc: Y.Doc): DocumentJSON {
  return { content: doc.getXmlFragment(FRAGMENT).toArray().flatMap(nodesOf), type: "doc" };
}

export function documentText(doc: Y.Doc): string {
  const textOf = (node: unknown): string => {
    if (node instanceof Y.XmlText) {
      const runs: { readonly insert: unknown }[] = node.toDelta();
      return runs.map(({ insert }) => (typeof insert === "string" ? insert : "")).join("");
    }
    if (node instanceof Y.XmlElement) return node.toArray().map(textOf).join("");
    return "";
  };
  return doc.getXmlFragment(FRAGMENT).toArray().map(textOf).join("\n");
}

export function documentTextWithUpdates(doc: Y.Doc, updates: readonly Uint8Array[]): string {
  const merged = new Y.Doc();
  try {
    Y.applyUpdate(merged, Y.encodeStateAsUpdate(doc));
    for (const update of updates) Y.applyUpdate(merged, update);
    return documentText(merged);
  } finally {
    merged.destroy();
  }
}

export function clocksIn(doc: Y.Doc, wanted: readonly ClientClockRange[]): ClientClockRange[] {
  // Encoding the full state includes pending updates that contribute no rendered text.
  const stored = updateClocks(Y.encodeStateAsUpdate(doc));
  return wanted.filter((clock) => carriesClocks(stored, clock));
}

export function pendingIn(doc: Y.Doc): boolean {
  return doc.store.pendingStructs !== null || doc.store.pendingDs !== null;
}

export function docOf(updates: readonly Uint8Array[]): Y.Doc {
  const doc = new Y.Doc({ gc: false });
  for (const update of updates) Y.applyUpdate(doc, update);
  return doc;
}

export function contentUpdates(baseline: Uint8Array, frames: readonly WireFrame[]): Uint8Array[] {
  const doc = docOf([baseline]);
  const content: Uint8Array[] = [];
  const prerequisites: Uint8Array[] = [];
  const origin = Symbol("witness-content-update");
  try {
    for (const entry of [...frames].sort((a, b) => a.at - b.at)) {
      const update = updateOf(entry.frame);
      if (update === undefined) continue;
      let changed = false;
      let applied = false;
      const read = (transaction: Y.Transaction) => {
        if (transaction.origin === origin) {
          applied ||= transaction.changed.size > 0;
          changed ||= transaction.changed.size > 0 && !changesOnlyDerived(transaction);
        }
      };
      doc.on("afterTransaction", read);
      try {
        Y.applyUpdate(doc, update, origin);
      } finally {
        doc.off("afterTransaction", read);
      }
      if (changed) {
        content.push(...prerequisites, update);
        prerequisites.length = 0;
      } else if (applied || pendingIn(doc)) {
        prerequisites.push(update);
      }
    }
    return content;
  } finally {
    doc.destroy();
  }
}

export function updateMembership(doc: Y.Doc): (update: Uint8Array) => boolean {
  const snapshot = Y.snapshot(doc);
  return (update) => Y.snapshotContainsUpdate(snapshot, update);
}

export function containsUpdate(doc: Y.Doc, update: Uint8Array): boolean {
  return updateMembership(doc)(update);
}

export interface ElementChange {
  readonly element?: string;
  readonly blockId?: string;
  readonly text?: string;
  readonly content?: string;
}

function changeOf(item: Y.Item): ElementChange {
  const { content } = item;
  if (content instanceof Y.ContentString) return { text: content.str };
  if (content instanceof Y.ContentType) {
    const { type } = content;
    if (type instanceof Y.XmlElement) {
      const blockId = type.getAttribute("blockId");
      return {
        element: type.nodeName,
        ...(typeof blockId === "string" ? { blockId } : {}),
        text: type.toString(),
      };
    }
    return { element: type instanceof Y.XmlText ? "text" : type.constructor.name };
  }
  if (content instanceof Y.ContentFormat) return { content: `format ${content.key}` };
  return { content: content.constructor.name };
}

export function applyAndRead(
  doc: Y.Doc,
  update: Uint8Array
): { readonly inserted: ElementChange[]; readonly deleted: ElementChange[] } {
  const inserted: ElementChange[] = [];
  const deleted: ElementChange[] = [];
  const read = (transaction: Y.Transaction) => {
    Y.iterateDeletedStructs(transaction, transaction.deleteSet, (struct) => {
      if (struct instanceof Y.Item) deleted.push(changeOf(struct));
    });
    for (const [client, after] of transaction.afterState) {
      const before = transaction.beforeState.get(client) ?? 0;
      for (const struct of doc.store.clients.get(client) ?? []) {
        if (struct instanceof Y.Item && struct.id.clock >= before && struct.id.clock < after) {
          inserted.push(changeOf(struct));
        }
      }
    }
  };
  doc.on("afterTransaction", read);
  try {
    Y.applyUpdate(doc, update);
  } finally {
    doc.off("afterTransaction", read);
  }
  return { deleted, inserted };
}

interface StoredRow {
  readonly version: number;
  readonly bytes: number;
  readonly contentChanged: boolean;
}

export interface StoredState {
  readonly head: number;
  readonly checkpoint: number | null;
  readonly rows: readonly StoredRow[];
  readonly above: number;
  readonly snapshots: number;
  readonly state: string;
  readonly pending: boolean;
  readonly tree: DocumentJSON;
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;

export function artifactLiteral(id: string): string {
  if (!UUID.test(id)) throw new Error(`${JSON.stringify(id)} is no artifact id`);
  return `'${id}'`;
}

interface StoredRows {
  readonly head: number;
  readonly checkpoint: number | null;
  readonly above: number;
  readonly snapshots: number;
  readonly rows: readonly {
    readonly version: number;
    readonly update: string;
    readonly content_changed: boolean;
  }[];
}

const STORED_MARK = "witness-stored:";

export async function readStored(artifactId: string): Promise<StoredState & { doc: Y.Doc }> {
  const id = artifactLiteral(artifactId);
  const output = await sql(
    "begin transaction isolation level repeatable read read only",
    `with head as (
       select coalesce(
         (select ceiling from doc_checkpoints where artifact_id = ${id}),
         (select max(version) from doc_updates where artifact_id = ${id}),
         0
       ) as version,
       (select ceiling from doc_checkpoints where artifact_id = ${id}) as checkpoint
     )
     select '${STORED_MARK}' || json_build_object(
       'head', head.version,
       'checkpoint', head.checkpoint,
       'above', (select count(*) from doc_updates d
                  where d.artifact_id = ${id} and d.version > head.version),
       'snapshots', (select count(*) from doc_snapshots s where s.artifact_id = ${id}),
       'rows', coalesce(
         (select json_agg(json_build_object(
                   'version', d.version,
                   'update', encode(d.update, 'hex'),
                   'content_changed', d.content_changed
                 ) order by d.version)
            from doc_updates d where d.artifact_id = ${id} and d.version <= head.version),
         '[]'::json)
     )::text
     from head`,
    "commit"
  );
  const line = output.split("\n").find((candidate) => candidate.startsWith(STORED_MARK));
  if (line === undefined) {
    throw new Error(`the stored read of ${artifactId} answered no row: ${output}`);
  }
  const read = JSON.parse(line.slice(STORED_MARK.length)) as StoredRows;
  const updates = read.rows.map((row) => new Uint8Array(Buffer.from(row.update, "hex")));
  const doc = docOf(updates);
  return {
    above: Number(read.above),
    checkpoint: read.checkpoint === null ? null : Number(read.checkpoint),
    doc,
    head: Number(read.head),
    pending: pendingIn(doc),
    rows: read.rows.map((row, index) => ({
      bytes: updates[index]?.length ?? 0,
      contentChanged: row.content_changed,
      version: Number(row.version),
    })),
    snapshots: Number(read.snapshots),
    state: Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64"),
    tree: treeOf(doc),
  };
}

export function storedForRecord(state: StoredState & { doc?: Y.Doc }): StoredState {
  const { doc: _doc, ...stored } = state;
  return stored;
}

export function sameStored(a: StoredState, b: StoredState): boolean {
  const versions = (state: StoredState) => state.rows.map((row) => row.version).join(",");
  return a.head === b.head && versions(a) === versions(b) && a.state === b.state;
}

export function mergedOf(baseline: Uint8Array, intended: readonly Uint8Array[]): Y.Doc {
  return docOf([baseline, ...intended]);
}
