import { expect, test } from "bun:test";
import * as Y from "yjs";
import { createHeadlessProof } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { typeText } from "./marks-editor";
import { endOfText, placeCaret, storedCells } from "./paste";
import { expectNothingStored, ROOM, readAsDeployed, seedParsedTable } from "./table-alignment-room";
import { RELAY, type Room, withTwoEditors } from "./two-editors";

const ROUNDS = 6;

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
