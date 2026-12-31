import { expect, test } from "bun:test";
import { PARTS, played, type Setup } from "../../test/native/session-steady/play";
import { KNOWN_ROUNDS, tooOften, unknownRound } from "../../test/native/session-steady/rounds";
import { alone, LIST_STARTS, textOf } from "../../test/native/session-steady/setups";

const PLAYS_MS = 60_000;

const roundsOf = (setups: readonly Setup[]): readonly string[] =>
  setups.flatMap((setup) => {
    const kinds = unknownRound(setup, played(setup));
    return kinds.length === 0 ? [] : [`${kinds.join(", ")} | ${textOf(setup)}`];
  });

for (const part of Object.keys(PARTS)) {
  test(
    `no call goes on without its pause while the ${part} goes wrong in one way`,
    () => {
      const setups = alone().filter((setup) => Object.keys(setup)[0] === part);
      expect(setups.length).toBeGreaterThan(3);
      expect(roundsOf(setups)).toEqual([]);
    },
    PLAYS_MS
  );
}

const TWO_STORES = "refused, the other one of two mailboxes";

const PAIRS: readonly Setup[] = [
  ...LIST_STARTS.flatMap((start) => [
    { list: ["no_list to all but a sign-in, which hears changed"], start: [start] },
    { list: ["no_list", "changed"], start: [start] },
    { list: ["no_list", "refused, unavailable for a second"], start: [start] },
    {
      list: ["no_list to all but a sign-in, which is stored", "refused, unavailable for a second"],
      start: [start],
    },
  ]),
  { mail: [TWO_STORES], receipt: [TWO_STORES] },
  { mail: ["a page of two mailboxes in turn"], receipt: [TWO_STORES] },
  { mail: ["a page of two mailboxes in turn"], heartbeat: ["two mailboxes in turn"] },
  {
    mail: ["a page of another mailbox"],
    receipt: ["the places of the other one of two mailboxes"],
  },
];

test(
  "no call goes on without its pause where two answers once led to each other",
  () => {
    expect(roundsOf(PAIRS)).toEqual([]);
  },
  PLAYS_MS
);

const BY_HEARTBEAT = "a removal by heartbeat";
const IN_TURN = ["T and U in turn", "U and T in turn", "a new topic each time"];

/** The first topic that is taken off has to be one that the first call has not confirmed: else that answer ends the row. */
const REMOVALS: readonly Setup[] = [
  ...["right", "a follow", BY_HEARTBEAT].flatMap((start) => [
    {
      list: [`stored, taken off ${start === BY_HEARTBEAT ? "U and T" : "T and U"} in turn`],
      start: [start],
    },
    { list: ["stored, taken off a new topic each time"], start: [start] },
  ]),
  ...IN_TURN.slice(1).map((what) => ({
    list: [`changed, taken off ${what}`],
    start: [BY_HEARTBEAT],
  })),
  ...IN_TURN.map((what) => ({
    list: [`changed, taken off ${what}`, "no_list to all but a sign-in, which is stored"],
    start: ["right"],
  })),
];

test(
  "a list that only calls removals saved waits longer each time that its answer names another one",
  () => {
    expect(roundsOf(REMOVALS)).toEqual([]);
  },
  PLAYS_MS
);

for (const { name, setups, kinds, most } of KNOWN_ROUNDS) {
  test(
    `still a round, and no faster than it says: ${name}`,
    () => {
      const plays = setups.map((setup) => ({ setup, paces: played(setup) }));
      const others = plays.filter(({ setup, paces }) => {
        const found = tooOften(setup, paces);
        return found.length === 0 || unknownRound(setup, paces).length > 0;
      });
      expect(others.map(({ setup }) => textOf(setup))).toEqual([]);
      expect(Math.max(...plays.flatMap(({ paces }) => kinds.map((kind) => paces[kind])))).toBe(
        most
      );
    },
    PLAYS_MS
  );
}

test("a play that is faster than its known round says is a find", () => {
  for (const { setups, kinds, most } of KNOWN_ROUNDS) {
    const [setup = {}] = setups;
    const [kind = "list"] = kinds;
    const paces = { list: 0, mail: 0, receipt: 0, refuse: 0, heartbeat: 0, [kind]: most };
    expect(unknownRound(setup, paces)).toEqual([]);
    expect(unknownRound(setup, { ...paces, [kind]: most + 1 })).toEqual([kind]);
  }
});
