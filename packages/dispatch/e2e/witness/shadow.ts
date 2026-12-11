/** The witness's shadow of the document: the stored state Dispatch would load, read as it reads it,
 *  and the trees Yjs updates make, read with no schema.
 *
 *  `readStored` reads what `PgVersioned.loadStored` reads (`docs/persistence.go`), the canonical
 *  selection of the room's stored history: in one repeatable-read, read-only transaction, the head
 *  (the prune checkpoint's ceiling while one stands, otherwise the greatest stored version,
 *  otherwise 0, as `headVersion` spells it) and the `doc_updates` rows at or below it in version
 *  order, as `eachUpdateThrough` (`docs/fold.go`) replays them. A named snapshot, the checkpoint's
 *  own state and a row above the ceiling are counted for the record and never applied: none of
 *  them is content a load reads. The first row kept can be a compacted state with a version above
 *  one, and is applied as any other.
 *
 *  A tree is read as `yDocToProsemirrorJSON` of y-prosemirror reads it: each element of the
 *  `prosemirror` fragment as a node with its attributes, each text as its runs with their marks,
 *  and no schema check, so a tree outside the schema is read as it stands. y-prosemirror is not
 *  a dependency of this package, and its entries reach the browser suite's Node process only
 *  through `@legion/proof-editor`'s TypeScript, which Node does not load, so `treeOf` is that
 *  function written over the `Y` `@legion/proof-editor/sync-wire` hands Node.
 *
 *  A room's state is compared with the state it must hold exactly by its state vector and by its
 *  delete set, each apart (`exactStateOf`), and another writer's updates by whether that
 *  comparison can show them (`overlapOf`): the `both-local` order's proof in `run.ts`. */

import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/document-json";
import { changesOnlyDerived, Y } from "@legion/proof-editor/sync-wire";

import { sql } from "../psql";
import { type DeletedRange, updateOf, type WireFrame } from "./doc-wire";

/** The fragment Dispatch's editor binds (`packages/proof-editor/src/lib.ts`). */
export const FRAGMENT = "prosemirror";

/** y-prosemirror's suffix on a mark it stores under a hashed name, so two marks of one type can
 *  overlap (`hashedMarkNameRegex`, `yattr2markname`). */
const hashedMarkName = /(.*)(--[a-zA-Z0-9+/=]{8})$/u;

/** The ProseMirror JSON of one child of the fragment: a text's runs, each with its marks, or an
 *  element with its attributes and its children's JSON. */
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

/** The tree of `doc`'s `prosemirror` fragment, read with no schema check. */
export function treeOf(doc: Y.Doc): DocumentJSON {
  return { content: doc.getXmlFragment(FRAGMENT).toArray().flatMap(nodesOf), type: "doc" };
}

/** Whether `doc` holds structs or deletions it could not place yet, which an update applied
 *  without the one it builds on leaves. */
export function pendingIn(doc: Y.Doc): boolean {
  return doc.store.pendingStructs !== null || doc.store.pendingDs !== null;
}

/** A document of `updates` applied in order, kept whole (`gc: false`) so a later read of what an
 *  update deleted finds the deleted content. */
export function docOf(updates: readonly Uint8Array[]): Y.Doc {
  const doc = new Y.Doc({ gc: false });
  for (const update of updates) Y.applyUpdate(doc, update);
  return doc;
}

/** The frames needed to apply content over `baseline`, in wire order. A derived-only prefix
 *  cannot open the barrier, but is kept when later content depends on its client clocks.
 *  Formatting cleanup transactions cannot erase the update's own content classification. */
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

/** Whether `doc` holds every struct `update` inserts and every deletion it names: an update's
 *  own effect, a deletion-only one's included, which a state vector alone cannot show. */
export function containsUpdate(doc: Y.Doc, update: Uint8Array): boolean {
  return Y.snapshotContainsUpdate(Y.snapshot(doc), update);
}

/** One client's entry in a state vector: the clock below which the document holds all its
 *  structs. */
export interface ClientClock {
  readonly client: number;
  readonly clock: number;
}

/** One comparison of a room's state with the state it must hold: whether they are equal, and both
 *  values, so a record shows what differs. */
export interface Compared<T> {
  readonly equal: boolean;
  readonly room: readonly T[];
  readonly expected: readonly T[];
}

/** A room's state beside the state it must hold exactly, compared twice: the state vector, which
 *  shows every struct the room holds, and the delete set, which shows every deletion, one that
 *  inserts no struct included. Both are read from each document's own structs, as `Y.snapshot`
 *  reads them, so a range deleted in parts, or collected as garbage in the room, reads as the one
 *  merged range of every deleted clock. */
export interface ExactState {
  readonly stateVector: Compared<ClientClock>;
  readonly deleteSet: Compared<DeletedRange>;
}

function clocksOf(snapshot: Y.Snapshot): ClientClock[] {
  const clocks = [...snapshot.sv].map(([client, clock]) => ({ client, clock }));
  return clocks.sort((a, b) => a.client - b.client);
}

function deletionsOf(snapshot: Y.Snapshot): DeletedRange[] {
  const ranges: DeletedRange[] = [];
  for (const [client, items] of snapshot.ds.clients) {
    for (const item of items) ranges.push({ client, clock: item.clock, length: item.len });
  }
  return ranges.sort((a, b) => a.client - b.client || a.clock - b.clock);
}

/** `room`, a room's state as one update, beside the document `expected` makes in order. */
export function exactStateOf(room: Uint8Array, expected: readonly Uint8Array[]): ExactState {
  const held = docOf([room]);
  const made = docOf(expected);
  try {
    const roomSnapshot = Y.snapshot(held);
    const madeSnapshot = Y.snapshot(made);
    const clocks = { expected: clocksOf(madeSnapshot), room: clocksOf(roomSnapshot) };
    const sameClocks = JSON.stringify(clocks.room) === JSON.stringify(clocks.expected);
    return {
      deleteSet: {
        equal: Y.equalDeleteSets(roomSnapshot.ds, madeSnapshot.ds),
        expected: deletionsOf(madeSnapshot),
        room: deletionsOf(roomSnapshot),
      },
      stateVector: { equal: sameClocks, ...clocks },
    };
  } finally {
    held.destroy();
    made.destroy();
  }
}

/** How another writer's updates would show in a room that holds exactly `baseline` and its own
 *  writer's updates, `own`:
 *
 *  - `distinguishable`: applying them too changes the room's state vector or delete set, so a room
 *    whose state is exactly `baseline` and `own` shows that they never reached it;
 *  - `deletion-only`: they insert no struct, and every clock they delete that `baseline` has not
 *    deleted, `own` deletes. Yjs merges delete sets by union, so they change nothing there: the
 *    room holds what its own writer made and nothing else whether they reached it or not;
 *  - `indistinguishable`: there are none, or they would leave the room's state as it is without
 *    being a deletion-only overlap, so the room's state cannot show them. */
export type Overlap = "distinguishable" | "deletion-only" | "indistinguishable";

/** How `other` would show in a room that holds exactly `baseline` and `own` (`Overlap`). */
export function overlapOf(
  baseline: Uint8Array,
  own: readonly Uint8Array[],
  other: readonly Uint8Array[]
): Overlap {
  const alone = docOf([baseline, ...own]);
  const reached = docOf([baseline, ...own, ...other]);
  try {
    if (!Y.equalSnapshots(Y.snapshot(alone), Y.snapshot(reached))) return "distinguishable";
    const deletionOnly = other.every(
      (update) => Y.decodeUpdate(update).structs.length === 0 && containsUpdate(alone, update)
    );
    return other.length > 0 && deletionOnly ? "deletion-only" : "indistinguishable";
  } finally {
    alone.destroy();
    reached.destroy();
  }
}

/** One element, text or other content an update inserted or deleted. */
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
      // A Yjs element held in this process's memory, not a page, is read here:
      // its attribute cannot change between this read and the branch that uses it.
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

/** What `update` inserts and deletes when it is applied to `doc`, which it then holds: each
 *  element by its node name and block id, each run of text, and each other content by its kind. */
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

/** One stored row a load reads. */
export interface StoredRow {
  readonly version: number;
  readonly bytes: number;
  readonly contentChanged: boolean;
}

/** The stored history the canonical selection reads, and the document it makes. */
export interface StoredState {
  /** The head a load folds to: the checkpoint's ceiling, else the greatest version, else 0. */
  readonly head: number;
  /** The prune checkpoint's ceiling, where one stands. */
  readonly checkpoint: number | null;
  /** The rows at or below the head, in version order, which the state is made of. */
  readonly rows: readonly StoredRow[];
  /** Rows above the ceiling, which a load does not read. */
  readonly above: number;
  /** Named snapshots of the document, which a load does not read. */
  readonly snapshots: number;
  /** The selected rows applied in order, as one Yjs update. */
  readonly state: string;
  /** Whether applying them left anything pending. */
  readonly pending: boolean;
  readonly tree: DocumentJSON;
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;

/** `id` as an SQL literal, refused unless it is an artifact's UUID. */
export function artifactLiteral(id: string): string {
  if (!UUID.test(id)) throw new Error(`${JSON.stringify(id)} is no artifact id`);
  return `'${id}'`;
}

/** What a stored read answers, before its rows are decoded: each row's update in hex. */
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

/** The document `artifactId`'s stored state, selected as every load selects it. */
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

/** `state` without its document, as a record carries it. */
export function storedForRecord(state: StoredState & { doc?: Y.Doc }): StoredState {
  const { doc: _doc, ...stored } = state;
  return stored;
}

/** Whether two stored reads selected the same history: one head, the same rows, one state. */
export function sameStored(a: StoredState, b: StoredState): boolean {
  const versions = (state: StoredState) => state.rows.map((row) => row.version).join(",");
  return a.head === b.head && versions(a) === versions(b) && a.state === b.state;
}

/** The merged tree before any cleanup: `baseline`, the stored state at the seed, with each
 *  writer's intended held content update applied to a copy of it, and nothing any page sent after
 *  the release. */
export function mergedOf(baseline: Uint8Array, intended: readonly Uint8Array[]): Y.Doc {
  return docOf([baseline, ...intended]);
}
