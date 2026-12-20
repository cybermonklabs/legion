/**
 * A table whose shared cells store no alignment, open at once in this release's editor (Alice) and
 * in an editor of an earlier release (Bob, `readAsDeployed`), which fills a missing alignment with
 * "left". Alice reads such a cell as "none". Milkdown's `keepTableAlignPlugin` gives each body cell
 * its header cell's alignment in each editor, so where a body cell under a header cell that stores
 * no alignment comes to store one, each editor writes its own reading of that header into the body
 * cell. After a word typed into such a body cell, by either editor, the room must come to rest:
 * another round of relays brings no alignment write from either editor, and Alice writes no
 * alignment but "none".
 */

import { expect, test } from "bun:test";
import * as Y from "yjs";
import { createHeadlessProof } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { typeText } from "./marks-editor";
import { endOfText, placeCaret, storedCells } from "./paste";
import { expectNothingStored, ROOM, readAsDeployed, seedParsedTable } from "./table-alignment-room";
import { RELAY, type Room, withTwoEditors } from "./two-editors";

/** Relay passes after the word, and again to see that the room is at rest: each pass lets the
 *  other editor answer what it was sent. */
const ROUNDS = 6;

/** Each alignment `ydoc`'s own editor writes from now on (never one the relay applied), as the
 *  cell's row and column and the value it stores. */
function ownAlignmentWrites(ydoc: Y.Doc): string[] {
  const writes: string[] = [];
  ydoc.on("afterTransaction", (transaction: Y.Transaction) => {
    if (transaction.origin === RELAY) return;
    const rows = storedCells(ydoc)[0] ?? [];
    for (const [type, keys] of transaction.changed) {
      if (!(type instanceof Y.XmlElement) || !keys.has("alignment")) continue;
      let at = "outside the table";
      for (const [row, cells] of rows.entries()) {
        const column = cells.indexOf(type);
        if (column >= 0) at = `row ${row}, column ${column}`;
      }
      writes.push(`${at}: ${JSON.stringify(type.getAttribute("alignment"))}`);
    }
  });
  return writes;
}

/** Relays and drains the room `ROUNDS` times, so that each editor sees and answers the other's
 *  writes, the table repair's microtask included. */
async function settle(room: Room): Promise<void> {
  for (let round = 0; round < ROUNDS; round++) {
    room.sync();
    await Promise.resolve();
    await endOfTask();
  }
  room.sync();
}

for (const typist of ["alice", "bob"] as const) {
  test(`a word ${typist === "alice" ? "Alice" : "Bob, of an earlier release,"} types into a body cell under a header cell that stores no alignment starts no exchange of alignment writes`, async () => {
    const headless = await createHeadlessProof({ blockSchema: serverBlockSchema });
    await withTwoEditors(
      "",
      async (room) => {
        readAsDeployed(room.bob);
        seedParsedTable(room, headless);
        expectNothingStored(room);
        const alice = ownAlignmentWrites(room.aliceDoc);
        const bob = ownAlignmentWrites(room.bobDoc);
        const view = typist === "alice" ? room.alice : room.bob;
        // The body cell "d", under the header cell "b"; neither stores an alignment.
        placeCaret(view, endOfText(view.state.doc, "d"));
        typeText(view, "x");
        await settle(room);
        const settled = { alice: alice.length, bob: bob.length };
        await settle(room);
        expect(
          alice.slice(settled.alice),
          "Alice's writes once the room should be at rest"
        ).toEqual([]);
        expect(bob.slice(settled.bob), "Bob's writes once the room should be at rest").toEqual([]);
        for (const write of alice) expect(write, "an alignment Alice wrote").toEndWith(': "none"');
      },
      ROOM
    );
  });
}
