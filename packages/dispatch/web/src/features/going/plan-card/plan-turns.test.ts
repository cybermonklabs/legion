import { expect, test } from "bun:test";

import { type Asked, heardOf, NO_FACTS, type TurnFacts } from "./plan-turns";

function asked(at: number, said: string | readonly string[], continues?: string): Asked {
  return { at, continues, said: typeof said === "string" ? [said] : said };
}

function facts(
  runs: Readonly<Record<string, Asked>>,
  lost: readonly Asked[] = [],
  since = 1
): TurnFacts {
  return { lost, runs: new Map(Object.entries(runs)), since };
}

interface Row {
  readonly above?: readonly string[];
  readonly facts: TurnFacts;
  readonly lostAbove?: number;
  readonly name: string;
  readonly notCarried: readonly string[];
  readonly said: readonly string[];
  readonly shown: { readonly asked: Asked; readonly id?: string; readonly waits?: Asked };
}

const r1A = asked(1, "A");

const ROWS: readonly Row[] = [
  {
    facts: facts({ r2: asked(2, "B") }, [asked(1, "A")]),
    name: "a first request lost, then other words alone: the line names it",
    notCarried: ["A"],
    said: ["B"],
    shown: { asked: asked(2, "B"), id: "r2" },
  },
  {
    facts: facts({ r1: r1A, r3: asked(3, "C", "r1") }, [asked(2, "B", "r1")]),
    name: "a follow-up lost between two carried ones: the line names it",
    notCarried: ["B"],
    said: ["A", "C"],
    shown: { asked: asked(3, "C", "r1"), id: "r3" },
  },
  {
    facts: facts({ r3: asked(3, "C"), r4: asked(4, "A", "r3") }, [asked(1, "A"), asked(2, "B")]),
    name: "a lost request typed again behind two stops: the heading keeps it, the line names the other",
    notCarried: ["B"],
    said: ["C", "A"],
    shown: { asked: asked(4, "A", "r3"), id: "r4" },
  },
  {
    facts: facts({ r4: asked(4, "A") }, [asked(1, "A"), asked(2, "B"), asked(3, "C")]),
    name: "three stops lost, then the first words again: the heading is those words alone",
    notCarried: ["B", "C"],
    said: ["A"],
    shown: { asked: asked(4, "A"), id: "r4" },
  },
  {
    facts: facts({ r1: r1A, r4: asked(4, "A") }, [asked(2, "B", "r1"), asked(3, "A", "r1")]),
    name: "words typed again after a lost answer, refused, then sent alone: only the lost answer is named",
    notCarried: ["B"],
    said: ["A"],
    shown: { asked: asked(4, "A"), id: "r4" },
  },
  {
    facts: facts({ r1: r1A, r2: asked(2, "B", "r1"), r4: asked(4, "C", "r2") }, [
      asked(3, "A", "r2"),
    ]),
    name: "words lost at a stop stay named when only an earlier turn has them",
    notCarried: ["A"],
    said: ["A", "B", "C"],
    shown: { asked: asked(4, "C", "r2"), id: "r4" },
  },
  {
    facts: facts({ r1: r1A, r2: asked(2, "A") }),
    name: "Dispatch deleted the run, then the same words alone: no line",
    notCarried: [],
    said: ["A"],
    shown: { asked: asked(2, "A"), id: "r2" },
  },
  {
    facts: facts({ r1: r1A }, [asked(2, "B", "r1"), asked(3, "A", "r1")]),
    name: "words typed again and refused: the heading says them once, the line names the lost answer",
    notCarried: ["B"],
    said: ["A"],
    shown: { asked: asked(3, "A", "r1") },
  },
  {
    facts: NO_FACTS,
    name: "a reopened run the page has no facts for shows its own words alone",
    notCarried: [],
    said: ["X"],
    shown: { asked: asked(Number.POSITIVE_INFINITY, "X", "r9"), id: "r10" },
  },
  {
    facts: facts({ r1: r1A, r3: asked(3, "C", "r1") }, [asked(2, "B", "r1")]),
    name: "close and open: the kept facts give the same heading and line",
    notCarried: ["B"],
    said: ["A", "C"],
    shown: { asked: asked(3, "C", "r1"), id: "r3" },
  },
  {
    above: ["r1"],
    facts: facts({ r1: r1A, r2: asked(2, "B", "r1") }),
    lostAbove: 0,
    name: "Undo, then new words: the undone turn stays above and the heading is the new words",
    notCarried: [],
    said: ["B"],
    shown: { asked: asked(2, "B", "r1"), id: "r2" },
  },
  {
    facts: facts({ r2: asked(2, "A") }, [asked(1, "A")]),
    name: "Try again after a failure: the heading is the words once, no line",
    notCarried: [],
    said: ["A"],
    shown: { asked: asked(2, "A"), id: "r2" },
  },
  {
    facts: facts({ r1: r1A, r2: asked(2, "A", "r1"), r3: asked(3, "A", "r2") }),
    name: "Continue twice: the heading is the words once",
    notCarried: [],
    said: ["A"],
    shown: { asked: asked(3, "A", "r2"), id: "r3" },
  },
  {
    above: ["r1"],
    facts: facts({ r1: r1A, r2: asked(2, "B", "r1") }),
    lostAbove: 0,
    name: "an approved result, then new words: the heading is the new words",
    notCarried: [],
    said: ["B"],
    shown: { asked: asked(2, "B", "r1"), id: "r2" },
  },
  {
    above: ["r1"],
    facts: facts({ r1: r1A, r2: asked(2, "B") }),
    lostAbove: 1,
    name: "an approved result, then new words sent alone: the turn above is not carried",
    notCarried: [],
    said: ["B"],
    shown: { asked: asked(2, "B"), id: "r2" },
  },
  {
    above: ["r1", "r2"],
    facts: facts({ r1: r1A, r2: asked(2, "B"), r3: asked(3, "C", "r2") }),
    lostAbove: 1,
    name: "two results above, the second sent alone: the first turn above is not carried",
    notCarried: [],
    said: ["C"],
    shown: { asked: asked(3, "C", "r2"), id: "r3" },
  },
  {
    above: ["r1"],
    facts: facts({ r2: asked(2, "B", "r1") }),
    lostAbove: 0,
    name: "new words that continue a run this card did not send, such as the bar's question in the panel, carry it",
    notCarried: [],
    said: ["B"],
    shown: { asked: asked(2, "B", "r1"), id: "r2" },
  },
  {
    above: ["r1", "r2"],
    facts: facts({ r3: asked(3, "C", "r2") }),
    lostAbove: 0,
    name: "new words that continue the newest turn of a conversation opened from History carry every turn above it",
    notCarried: [],
    said: ["C"],
    shown: { asked: asked(3, "C", "r2"), id: "r3" },
  },
  {
    facts: facts({ r1: r1A }),
    name: "a follow-up waiting for a stopped request shows both while the stop settles",
    notCarried: [],
    said: ["A", "B", "C"],
    shown: { asked: asked(3, "C"), waits: asked(2, "B", "r1") },
  },
  {
    facts: facts({ r1: r1A }, [asked(2, "B", "r1")]),
    name: "a follow-up waiting for a stopped request that gave no run: the line names it",
    notCarried: ["B"],
    said: ["A", "C"],
    shown: { asked: asked(3, "C"), waits: asked(2, "B", "r1") },
  },
  {
    facts: facts({ r1: r1A, r2: asked(2, "B", "r1") }),
    name: "a follow-up waiting for a stopped request that has a run carries it",
    notCarried: [],
    said: ["A", "B", "C"],
    shown: { asked: asked(3, "C"), waits: asked(2, "B", "r1") },
  },
  {
    facts: facts({ r1: r1A, r3: asked(3, "B", "r1"), r4: asked(4, ["A", "B"]) }, [
      asked(2, "X", "r1"),
    ]),
    name: "Start over sends the heading as one request: the heading keeps its turns and the line its lost words",
    notCarried: ["X"],
    said: ["A", "B"],
    shown: { asked: asked(4, ["A", "B"]), id: "r4" },
  },
  {
    facts: facts({ r6: asked(6, "A") }, [asked(2, "Z")], 5),
    name: "a request of an earlier card is not named",
    notCarried: [],
    said: ["A"],
    shown: { asked: asked(6, "A"), id: "r6" },
  },
  {
    facts: facts({ r1: r1A, r3: asked(3, "B", "r1") }, [asked(2, "A", "r1")]),
    name: "a lost Try again of a run in the chain is not named",
    notCarried: [],
    said: ["A", "B"],
    shown: { asked: asked(3, "B", "r1"), id: "r3" },
  },
  {
    facts: facts({ r1: r1A, r2: asked(2, "B", "r1"), r4: asked(4, "C", "r2") }, [
      asked(3, "B", "r2"),
    ]),
    name: "a lost Continue onto a run in the chain is not named",
    notCarried: [],
    said: ["A", "B", "C"],
    shown: { asked: asked(4, "C", "r2"), id: "r4" },
  },
  {
    facts: facts({}, [asked(1, "A")]),
    name: "the request the card shows is not named when it fails",
    notCarried: [],
    said: ["A"],
    shown: { asked: asked(1, "A") },
  },
];

for (const row of ROWS) {
  test(row.name, () => {
    const heard = heardOf(row.facts, row.shown, row.above);
    expect({ notCarried: heard.notCarried, said: heard.said }).toEqual({
      notCarried: row.notCarried,
      said: row.said,
    });
    if (row.lostAbove !== undefined) expect(heard.lostAbove).toBe(row.lostAbove);
  });
}
