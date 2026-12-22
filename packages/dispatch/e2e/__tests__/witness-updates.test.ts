import { expect, test } from "bun:test";
import { DOCUMENT_ANSWER_START_MESSAGE } from "@legion/contracts/dispatch-api-limits";
import { Y } from "@legion/proof-editor/sync-wire";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  answerTaking,
  decodeFrame,
  summariseUpdate,
  updateOf,
  type WireFrame,
} from "../witness/doc-wire";
import {
  containsUpdate,
  contentUpdates,
  docOf,
  exactStateOf,
  overlapOf,
  pendingIn,
  treeOf,
} from "../witness/shadow";

/** A held update frame, encoded as the browser's Hocuspocus provider sends it. */
function held(update: Uint8Array, at = 1): WireFrame {
  const encoder = createEncoder();
  writeVarString(encoder, "the-document");
  writeVarUint(encoder, 0);
  writeVarUint(encoder, 2);
  writeVarUint8Array(encoder, update);
  const bytes = Buffer.from(toUint8Array(encoder));
  return {
    at,
    bytes: bytes.toString("base64"),
    connection: "A#1",
    direction: "out",
    frame: decodeFrame(bytes),
    page: "A",
    phase: "held",
  };
}

/** A frame connection `connection` of page B was sent, held: message `type`, then what `fields`
 *  writes. */
function toB(connection: string, type: number, fields: (encoder: Encoder) => void): WireFrame {
  const encoder = createEncoder();
  writeVarString(encoder, "the-document");
  writeVarUint(encoder, type);
  fields(encoder);
  const bytes = Buffer.from(toUint8Array(encoder));
  return {
    at: 1,
    bytes: bytes.toString("base64"),
    connection,
    direction: "in",
    frame: decodeFrame(bytes),
    page: "B",
    phase: "held",
  };
}

/** A sync message of sub-type `subtype` (0 a state vector, 1 a SyncStep2, 2 an update) carrying
 *  `payload`, which connection `connection` of page B was sent. */
function syncToB(payload: Uint8Array, subtype: 0 | 1 | 2, connection = "B#2"): WireFrame {
  return toB(connection, 0, (encoder) => {
    writeVarUint(encoder, subtype);
    writeVarUint8Array(encoder, payload);
  });
}

/** The update one local transaction emits, including its authored-mark formatting. */
function changed(doc: Y.Doc, change: () => void): Uint8Array {
  const updates: Uint8Array[] = [];
  const remember = (update: Uint8Array) => updates.push(update);
  doc.on("update", remember);
  try {
    doc.transact(change);
    return Y.mergeUpdates(updates);
  } finally {
    doc.off("update", remember);
  }
}

function baseline(name: string): Uint8Array {
  return new Uint8Array(Buffer.from(fixture(name).yjs_update_v1_b64, "base64"));
}

/** Finds a fixture element without rebuilding its ids or its text. */
function element(doc: Y.Doc, name: string): Y.XmlElement {
  const visit = (children: readonly unknown[]): Y.XmlElement | undefined => {
    for (const child of children) {
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.nodeName === name) return child;
      const found = visit(child.toArray());
      if (found !== undefined) return found;
    }
    return undefined;
  };
  const found = visit(doc.getXmlFragment("prosemirror").toArray());
  if (found === undefined) throw new Error(`the fixture holds no ${name}`);
  return found;
}

/** Item `index` of witness-K-bullet's list: KFIRST, KTARGET, KLAST. */
function item(doc: Y.Doc, index: number): Y.XmlElement {
  const found = element(doc, "bullet_list").get(index);
  if (!(found instanceof Y.XmlElement)) throw new Error(`the list holds no item ${index}`);
  return found;
}

/** The text of item `index`'s paragraph. */
function itemText(doc: Y.Doc, index: number): Y.XmlText {
  const paragraph = item(doc, index).get(0);
  const text = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) throw new Error(`item ${index} holds no text`);
  return text;
}

/** A Tab of KTARGET as the editor writes it: a fresh copy of the item in a list nested in
 *  KFIRST's item, and the original item deleted with everything it holds. */
function tabTarget(doc: Y.Doc): void {
  copyTarget(doc);
  element(doc, "bullet_list").delete(1, 1);
}

/** The copy `tabTarget` writes, a fresh item KTARGET in a list nested in KFIRST's item. */
function copyTarget(doc: Y.Doc): void {
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("KTARGET")]);
  const copy = new Y.XmlElement("list_item");
  copy.insert(0, [paragraph]);
  const nested = new Y.XmlElement("bullet_list");
  nested.insert(0, [copy]);
  const first = item(doc, 0);
  first.insert(first.length, [nested]);
}

/** The state a room observer holds once `updates` reach its room: applied to a document that
 *  collects its garbage, and encoded, as `RoomProbe.state()` reads it. */
function roomOf(updates: readonly Uint8Array[]): Uint8Array {
  const doc = new Y.Doc();
  try {
    for (const update of updates) Y.applyUpdate(doc, update);
    return Y.encodeStateAsUpdate(doc);
  } finally {
    doc.destroy();
  }
}

/** What `exactStateOf` reads of a room that holds exactly the seed and its own writer's updates. */
const EXACT = { deleteSet: { equal: true }, stateVector: { equal: true } };

test("the content barrier keeps a formatted insert despite later empty Yjs cleanup transactions", () => {
  const seed = baseline("witness-L-checked-heading-only");
  const writer = docOf([seed]);
  const replay = docOf([seed]);
  try {
    const text = element(writer, "paragraph").get(0);
    if (!(text instanceof Y.XmlText)) throw new Error("the first paragraph has no text");
    const typed = changed(writer, () => {
      text.insert(text.length, "KEPT", {
        proofAuthored: JSON.stringify({ by: "human:alice", id: null }),
      });
    });
    const sizes: number[] = [];
    replay.on("afterTransaction", (transaction: Y.Transaction) =>
      sizes.push(transaction.changed.size)
    );
    Y.applyUpdate(replay, typed);
    expect(sizes.some((size) => size > 0)).toBe(true);
    expect(sizes.at(-1)).toBe(0);
    expect(contentUpdates(seed, [held(typed)])).toEqual([typed]);
    expect(contentUpdates(seed, [held(seed, 0), held(typed)])).toEqual([typed]);
    expect(treeOf(replay)).toEqual(treeOf(writer));
  } finally {
    writer.destroy();
    replay.destroy();
  }
});

test("empty sync replies, repeated state and derived attributes alone do not open the content barrier", () => {
  const seed = baseline("witness-L-checked-heading-only");
  const writer = docOf([seed]);
  const empty = new Y.Doc();
  try {
    const derived = changed(writer, () => element(writer, "heading").setAttribute("id", "derived"));
    expect(contentUpdates(seed, [])).toEqual([]);
    expect(contentUpdates(seed, [held(Y.encodeStateAsUpdate(empty))])).toEqual([]);
    expect(contentUpdates(seed, [held(seed)])).toEqual([]);
    expect(contentUpdates(seed, [held(derived)])).toEqual([]);
  } finally {
    writer.destroy();
    empty.destroy();
  }
});

test("a deletion-only table update opens the barrier and a repeated frame adds no second update", () => {
  const seed = baseline("witness-T-header-delete-type");
  const writer = docOf([seed]);
  try {
    const removed = changed(writer, () => element(writer, "table").delete(0, 1));
    const frame = held(removed);
    expect(frame.frame).toMatchObject({ kind: "sync", payload: { inserts: [] } });
    expect(contentUpdates(seed, [frame, held(removed, 2)])).toEqual([removed]);
  } finally {
    writer.destroy();
  }
});

test("content keeps the derived update whose client clocks it depends on", () => {
  const seed = baseline("witness-L-checked-heading-only");
  const writer = docOf([seed]);
  let merged: Y.Doc | undefined;
  try {
    const derived = changed(writer, () => element(writer, "heading").setAttribute("id", "derived"));
    const text = element(writer, "paragraph").get(0);
    if (!(text instanceof Y.XmlText)) throw new Error("the first paragraph has no text");
    const typed = changed(writer, () => text.insert(text.length, "KEPT"));
    const updates = contentUpdates(seed, [held(derived), held(typed, 2)]);
    expect(updates).toEqual([derived, typed]);
    merged = docOf([seed, ...updates]);
    expect(pendingIn(merged)).toBe(false);
    expect(treeOf(merged)).toEqual(treeOf(writer));
  } finally {
    merged?.destroy();
    writer.destroy();
  }
});

test("both-local lets a deletion-only overlap through: B's Redo inserts nothing and deletes only clocks A's Tab deletes, part of a text range among them", () => {
  const seed = baseline("witness-K-bullet");
  const a = docOf([seed]);
  const b = docOf([seed]);
  const seedAndTab = docOf([seed]);
  try {
    const tab = changed(a, () => {
      itemText(a, 2).delete(0, 4);
      tabTarget(a);
    });
    const redo = changed(b, () => {
      itemText(b, 2).delete(1, 2);
      element(b, "bullet_list").delete(1, 1);
    });
    Y.applyUpdate(seedAndTab, tab);
    // The cross-containment the order was refused by: the seed and A's Tab hold all of B's Redo.
    expect(containsUpdate(seedAndTab, redo)).toBe(true);
    expect(overlapOf(seed, [tab], [redo])).toBe("deletion-only");
    expect(overlapOf(seed, [redo], [tab])).toBe("distinguishable");
    expect(exactStateOf(roomOf([seed, tab]), [seed, tab])).toMatchObject(EXACT);
    expect(exactStateOf(roomOf([seed, tab, redo]), [seed, tab])).toMatchObject(EXACT);
    expect(exactStateOf(roomOf([seed, redo]), [seed, redo])).toMatchObject(EXACT);
    // A writer that held no update leaves nothing to prove absent: the order fails before the lock.
    expect(overlapOf(seed, [tab], [])).toBe("indistinguishable");
  } finally {
    a.destroy();
    b.destroy();
    seedAndTab.destroy();
  }
});

test("both-local fails the row when the other writer's structs reach a room: its state vector is not the seed's and its own writer's", () => {
  const seed = baseline("witness-K-bullet");
  const a = docOf([seed]);
  const b = docOf([seed]);
  try {
    const tab = changed(a, () => tabTarget(a));
    const redo = changed(b, () => element(b, "bullet_list").delete(1, 1));
    expect(overlapOf(seed, [redo], [tab])).toBe("distinguishable");
    expect(exactStateOf(roomOf([seed, redo]), [seed, redo])).toMatchObject(EXACT);
    const leaked = exactStateOf(roomOf([seed, redo, tab]), [seed, redo]);
    expect(leaked.stateVector.equal).toBe(false);
    expect(leaked.deleteSet.equal).toBe(true);
    const tabbed = { client: a.clientID, clock: Y.getState(a.store, a.clientID) };
    expect(leaked.stateVector.room).toContainEqual(tabbed);
    expect(leaked.stateVector.expected.map(({ client }) => client)).not.toContain(a.clientID);
  } finally {
    a.destroy();
    b.destroy();
  }
});

test("both-local fails the row when a deletion the room's own update does not make reaches it: its delete set is not the seed's and its own writer's", () => {
  const seed = baseline("witness-K-bullet");
  const a = docOf([seed]);
  const b = docOf([seed]);
  try {
    const start = itemText(a, 2)._start?.id;
    if (start === undefined) throw new Error("KLAST holds no text");
    const tab = changed(a, () => {
      itemText(a, 2).delete(0, 4);
      tabTarget(a);
    });
    const redo = changed(b, () => {
      itemText(b, 2).delete(2, 3);
      element(b, "bullet_list").delete(1, 1);
    });
    expect(overlapOf(seed, [tab], [redo])).toBe("distinguishable");
    expect(exactStateOf(roomOf([seed, tab]), [seed, tab])).toMatchObject(EXACT);
    const leaked = exactStateOf(roomOf([seed, tab, redo]), [seed, tab]);
    expect(leaked.stateVector.equal).toBe(true);
    expect(leaked.deleteSet.equal).toBe(false);
    // B deletes KLAST's last letter too, which A's Tab keeps: one clock past A's part of the text.
    const { client, clock } = start;
    expect(leaked.deleteSet.expected).toContainEqual({ client, clock, length: 4 });
    expect(leaked.deleteSet.room).toContainEqual({ client, clock, length: 5 });
  } finally {
    a.destroy();
    b.destroy();
  }
});

test("both-local reads two deletion-only updates by what each covers: one within the other's range changes nothing, a wider one shows in the delete set", () => {
  const seed = baseline("witness-K-bullet");
  const a = docOf([seed]);
  const b = docOf([seed]);
  const c = docOf([seed]);
  try {
    const wide = changed(a, () => itemText(a, 2).delete(0, 4));
    const narrow = changed(b, () => itemText(b, 2).delete(1, 2));
    const same = changed(c, () => itemText(c, 2).delete(1, 2));
    expect(overlapOf(seed, [wide], [narrow])).toBe("deletion-only");
    expect(overlapOf(seed, [narrow], [wide])).toBe("distinguishable");
    expect(overlapOf(seed, [narrow], [same])).toBe("deletion-only");
    expect(overlapOf(seed, [same], [narrow])).toBe("deletion-only");
    expect(exactStateOf(roomOf([seed, wide, narrow]), [seed, wide])).toMatchObject(EXACT);
    const leaked = exactStateOf(roomOf([seed, narrow, wide]), [seed, narrow]);
    expect(leaked.stateVector.equal).toBe(true);
    expect(leaked.deleteSet.equal).toBe(false);
  } finally {
    a.destroy();
    b.destroy();
    c.destroy();
  }
});

test("both-local's own-only state takes every update the writer's hold releases, a derived tail the content barrier drops included", () => {
  const seed = baseline("witness-L-checked-heading-only");
  const writer = docOf([seed]);
  try {
    const text = element(writer, "paragraph").get(0);
    if (!(text instanceof Y.XmlText)) throw new Error("the first paragraph has no text");
    const typed = changed(writer, () => text.insert(text.length, "KEPT"));
    const derived = changed(writer, () => element(writer, "heading").setAttribute("id", "derived"));
    const frames = [held(typed), held(derived, 2)];
    const content = contentUpdates(seed, frames);
    expect(content).toEqual([typed]);
    const room = roomOf([seed, typed, derived]);
    const released = frames.flatMap((entry) => updateOf(entry.frame) ?? []);
    expect(exactStateOf(room, [seed, ...released])).toMatchObject(EXACT);
    expect(exactStateOf(room, [seed, ...content]).stateVector.equal).toBe(false);
  } finally {
    writer.destroy();
  }
});

test("a reconnect's answer as ygo cuts it brings A's copy in an Update and the delete of the item it replaces in the SyncStep2, while a relay before the answer brings both in one message", () => {
  const seed = baseline("witness-K-bullet");
  const a = docOf([seed]);
  try {
    const copy = changed(a, () => copyTarget(a));
    const removal = changed(a, () => element(a, "bullet_list").delete(1, 1));
    const tab = Y.mergeUpdates([copy, removal]);
    const step = [summariseUpdate(tab)];
    const frames = [
      syncToB(copy, 2, "B#1"),
      syncToB(Y.encodeStateVector(a), 0),
      toB("B#2", 5, (encoder) => writeVarString(encoder, DOCUMENT_ANSWER_START_MESSAGE)),
      syncToB(copy, 2),
      syncToB(removal, 1),
      syncToB(removal, 2),
    ];
    const cut = answerTaking(frames, "B#2", step);
    expect({
      copyAt: cut.copyAt,
      deleteAt: cut.deleteAt,
      stateless: cut.stateless,
      steps: cut.messages.map((message) => message.step),
    }).toEqual({
      copyAt: 0,
      deleteAt: 1,
      stateless: [DOCUMENT_ANSWER_START_MESSAGE],
      steps: ["update", "step2"],
    });
    expect(cut.messages[0]?.deletes).toEqual([]);
    expect(cut.messages[1]?.inserts).toEqual([]);
    // `b-offline`: B's reconnect joined the room before A's Tab did, so the room relayed the Tab
    // to it, copy and delete in one message, before the answer.
    const relayed = answerTaking(
      [syncToB(tab, 2), syncToB(copy, 2), syncToB(removal, 1)],
      "B#2",
      step
    );
    expect({ copyAt: relayed.copyAt, deleteAt: relayed.deleteAt }).toEqual({
      copyAt: 0,
      deleteAt: 0,
    });
  } finally {
    a.destroy();
  }
});
