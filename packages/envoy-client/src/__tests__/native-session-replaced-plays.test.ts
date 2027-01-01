import { describe, expect, test } from "bun:test";
import { nameOf, type Play, play } from "../../test/native/replaced-play";

const LIES = ["AB", "AC", "ABC", "BC"] as const;
const MOVES = ["none", "A", "A, gone", "B", "A and B", "A, then B"] as const;
const CUTS: readonly Play["cuts"][] = [
  [],
  ["before the word"],
  ["after the word"],
  ["after the moves"],
  ["before the word", "after the moves"],
];
const LATE = ["4 s late", "20 s late", "answer lost", "request lost"] as const;
const CALLS = ["in time", ...LATE] as const;

/** Every play that goes wrong, under its name. */
async function faultsOf(plays: readonly Play[]): Promise<readonly string[]> {
  const faults: string[] = [];
  for (const one of plays) {
    const found = await play(one);
    if (found.length > 0) faults.push(`${nameOf(one)}: ${found.join("; ")}`);
  }
  return faults;
}

describe("a message of a replaced session is refused around the time that its session runs again", () => {
  test.each(["AB", "B", "AC", "ABC", "C"] as const)(
    "while the connection breaks and its project goes, and it lies in %s",
    async (lies) => {
      const plays = (["before", "at once"] as const).flatMap((says) =>
        CUTS.flatMap((cuts) =>
          (["stays", "goes"] as const).map((project): Play => {
            return { lies, word: "never", moves: "A", says, cuts, calls: "unavailable", project };
          })
        )
      );
      expect(await faultsOf(plays)).toEqual([]);
    }
  );

  const each = LIES.flatMap((lies) => MOVES.map((moves) => ({ lies, moves })));
  test.each(each)(
    "while its refusals are lost or answered late, it lies in $lies, and these sessions run again: $moves",
    async ({ lies, moves }) => {
      const plays = LATE.flatMap((calls) =>
        (["before", "after"] as const).flatMap((says) =>
          ([[], ["last"]] as const).map((cuts): Play => {
            return { lies, word: "never", moves, says, cuts, calls, project: "stays" };
          })
        )
      );
      expect(await faultsOf(plays)).toEqual([]);
    }
  );
});

describe("the host says something else of it", () => {
  const cases = LIES.flatMap((lies) =>
    (["before", "at once", "after"] as const).flatMap((says) =>
      (["stays", "goes", "comes back"] as const).map((project) => ({ lies, says, project }))
    )
  );
  const each = (["handled", "not-now", "unreadable"] as const).flatMap((word) =>
    MOVES.map((moves) => ({ word, moves }))
  );
  test.each(each.map((row, at) => ({ ...row, from: at * cases.length })))(
    "$word, and these sessions run again: $moves",
    async ({ word, moves, from }) => {
      const plays = cases.map((one, at): Play => {
        const calls = CALLS[(from + at) % CALLS.length] ?? "in time";
        const cuts = CUTS[Math.floor((from + at) / CALLS.length) % CUTS.length] ?? [];
        return { ...one, word, moves, cuts, calls };
      });
      expect(await faultsOf(plays)).toEqual([]);
    }
  );
});

describe("it is open because an operator gave it again", () => {
  test.each(MOVES)("and these sessions run again: %s", async (moves) => {
    const plays = LIES.flatMap((lies) =>
      (["handled", "not-now", "never"] as const).flatMap((word) =>
        (["before", "after"] as const).map((says): Play => {
          const base = { lies, word, moves, says, cuts: [], project: "stays" } as const;
          return { ...base, calls: "answer lost", isGivenAgain: true };
        })
      )
    );
    expect(await faultsOf(plays)).toEqual([]);
  });
});
