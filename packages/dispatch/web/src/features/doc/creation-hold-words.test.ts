/**
 * The words of the creation hold (`creation-hold-words.ts`): the status corner's line, one cause
 * at a time and several together, and the words of an edit a hold refusal kept.
 */

import { expect, test } from "bun:test";
import {
  type CreationHoldDaemon,
  GATE_BLOCKS_FROM_DISPATCH_CONTRACT,
} from "@legion/contracts/dispatch-api-limits";

import {
  creationHoldWords,
  type HoldingShown,
  type HoldingState,
  heldEditWords,
} from "./creation-hold-words";

type Held = Extract<HoldingShown, { readonly state: "held" }>;

/** A held word naming `daemons` alone. */
function heldBy(...daemons: CreationHoldDaemon[]): Held {
  return { daemons, hidden: false, roll: false, state: "held" };
}

/** A held word naming the roll alone: a process of the previous release is live. */
const ROLL: Held = { daemons: [], hidden: false, roll: true, state: "held" };

// Dispatch names a daemon with no declaration on record and one whose latest request carried no
// contract header by one cause, `none`, with no number (creationhold's
// `TestADaemonWithNoRecordOrNoHeaderIsNamedWithOneWording`): the page says the same of both, and
// names no contract, since neither declared one.
test("one wording for no record and for no header", () => {
  const noRecord = creationHoldWords(heldBy({ cause: "none", project: "alpha" }));
  const noHeader = creationHoldWords(heldBy({ cause: "none", project: "beta" }));
  expect(noHeader).toBe(noRecord.replaceAll("alpha", "beta"));
  expect(noHeader).not.toMatch(/\d/);
  expect(noHeader).not.toBe(
    creationHoldWords(heldBy({ cause: "below", declared: 0, project: "beta" }))
  );
  const both = creationHoldWords(
    heldBy({ cause: "none", project: "alpha" }, { cause: "none", project: "beta" })
  );
  expect(both).not.toMatch(/\d/);
  expect(both).toContain("alpha's");
  expect(both).toContain("beta's");
});

// Each state that holds creation, and each cause of a held word, is told apart; a daemon below the
// contract is named with the number it declared and the one lists need; a held word that names
// several causes names each of them, once.
test("the line tells each cause apart and names every cause a held word holds by", () => {
  const each: HoldingState[] = [
    { state: "none" },
    { state: "unread" },
    ROLL,
    heldBy({ cause: "none", project: "legion" }),
    heldBy({ cause: "below", declared: 7, project: "legion" }),
    heldBy({ cause: "lapsed", project: "legion" }),
    { daemons: [], hidden: true, roll: false, state: "held" },
  ];
  const lines = each.map(creationHoldWords);
  expect(new Set(lines).size).toBe(each.length);
  const below = creationHoldWords(heldBy({ cause: "below", declared: 7, project: "legion" }));
  expect(below).toContain(" 7");
  expect(below).toContain(String(GATE_BLOCKS_FROM_DISPATCH_CONTRACT));
  const all = creationHoldWords({
    daemons: [
      { cause: "below", declared: 7, project: "D1" },
      { cause: "lapsed", project: "D2" },
    ],
    hidden: true,
    roll: true,
    state: "held",
  });
  for (const name of ["D1's", "D2's", String(GATE_BLOCKS_FROM_DISPATCH_CONTRACT)]) {
    expect(all).toContain(name);
  }
  expect(all).not.toBe(creationHoldWords(ROLL));
});

// A kept edit's words name what the hold refusal named: each cause gives words of its own, and a
// daemon's name the daemon's project.
test("a kept edit's words tell each cause that held creation apart", () => {
  const holds: HoldingShown[] = [
    ROLL,
    { state: "unread" },
    heldBy({ cause: "none", project: "legion" }),
    heldBy({ cause: "below", declared: 7, project: "legion" }),
    heldBy({ cause: "lapsed", project: "legion" }),
    { daemons: [], hidden: true, roll: false, state: "held" },
  ];
  const words = holds.map(heldEditWords);
  expect(new Set(words).size).toBe(holds.length);
  for (const said of words.slice(2, 5)) {
    expect(said).toContain("legion's");
  }
});
