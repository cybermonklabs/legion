import { describe, expect, test } from "bun:test";
import {
  type Beginning,
  densest,
  type Line,
  listRuns,
  randomService,
  type Service,
  type Timing,
} from "../../test/native/list-services";
import { beat, idle, known, list, STORED, saveAll } from "../../test/native/session-bench";

const AT_ONCE: Timing = { answerMs: 0, saveMs: 0 };
const T_AND_U = { beats: [{ log: "l1", seq: 2, off: ["T", "U"] }] };
const T_OF_L2 = { beats: [{ log: "l2", seq: 3, off: ["T"] }] };

const clean: Line = { kind: "stored", seq: 3, topics: ["X"] };
const lower: Line = { kind: "changed", seq: 2, off: "all but the named", topics: ["A"] };

describe("rule 11: a clean stored and a changed with the removals that saved left out, in turn", () => {
  const LOGS = [
    { logs: "one log", beginning: T_AND_U, stored: clean, changed: lower },
    { logs: "rising numbers", beginning: T_AND_U, stored: { ...clean, step: 1 }, changed: lower },
    {
      logs: "two logs",
      beginning: T_OF_L2,
      stored: { ...clean, log: "l2" },
      changed: { ...lower, seq: 9 },
    },
  ] as const;
  const TIMINGS = [
    { what: "saves at once", timing: AT_ONCE },
    { what: "saves of 3 s", timing: { answerMs: 0, saveMs: 3_000 } },
    { what: "answers after 1 s", timing: { answerMs: 1_000, saveMs: 0 } },
    { what: "a second connection", timing: { ...AT_ONCE, breaksAfter: 5 } },
  ] as const;
  const FORMS = LOGS.flatMap(({ logs, beginning, stored, changed }) =>
    [
      { first: "stored", inTurn: [stored, changed] },
      { first: "changed", inTurn: [changed, stored] },
    ].flatMap(({ first, inTurn }) =>
      TIMINGS.map(({ what, timing }) => {
        const isEnding = logs === "two logs" && first === "stored";
        return { logs, first, what, beginning, inTurn, timing, isEnding };
      })
    )
  );
  test.each(FORMS)(
    "FO36: at most six lists go at once, and two after each pause: $logs, $first first, $what",
    ({ beginning, inTurn, timing, isEnding }) => {
      const { atOnce, each } = listRuns(beginning, { inTurn }, timing);
      expect(atOnce).toBeLessThanOrEqual(6);
      if (isEnding) expect(each).toEqual(timing.saveMs === 0 ? [1] : [2, 1]);
      else expect(each.length).toBeGreaterThan(3);
      expect(Math.max(...each)).toBeLessThanOrEqual(2);
    }
  );
});

describe("rule 11: live copies of two logs in turn, and a changed to each sign-in that they begin", () => {
  const TIMINGS = [
    { what: "answers and saves at once", timing: AT_ONCE },
    { what: "answers after 1 s", timing: { answerMs: 1_000, saveMs: 0 } },
    { what: "a second connection", timing: { ...AT_ONCE, breaksAfter: 5 } },
  ] as const;
  const FORMS = [
    { named: "the log of the copy", copiesOf: ["l2", "l3"] },
    { named: "the other log", copiesOf: ["l3", "l2"] },
  ].flatMap((form) => TIMINGS.map((timing) => ({ ...form, ...timing })));
  const inTurn: readonly Line[] = ["l2", "l3"].map((log) => ({ kind: "changed", log, step: 1 }));
  test.each(FORMS)(
    "FO36: at most six lists go at once, and two after each pause: $named, $what",
    ({ copiesOf, timing }) => {
      const { atOnce, each } = listRuns(T_AND_U, { inTurn }, { ...timing, copiesOf });
      expect(atOnce).toBeLessThanOrEqual(6);
      expect(each.length).toBeGreaterThan(3);
      expect(Math.max(...each)).toBeLessThanOrEqual(2);
    }
  );
});

describe("rule 11: services that once got one list after the other", () => {
  const steady = [0, 0, 0, 5, 5, 15, 15, 35, 35, 65, 65, 95, 95];
  const ROUNDS: readonly (Service & {
    readonly name: string;
    readonly beginning: Beginning;
    readonly times: readonly number[];
  })[] = [
    {
      name: "two logs, and a stored that names the removals in saved again",
      beginning: T_OF_L2,
      inTurn: [
        { ...clean, log: "l2", off: "the named" },
        { ...lower, seq: 9, topics: ["X"] },
      ],
      times: [0, 0, 0, 0, 5],
    },
    {
      name: "one log with rising numbers, and one removal that is always confirmed",
      beginning: T_AND_U,
      inTurn: [
        { ...clean, step: 1 },
        { ...lower, off: "all but the first named" },
      ],
      times: steady,
    },
    {
      name: "a changed and an ended before the round",
      beginning: {
        beats: [
          { log: "l1", seq: 1, off: ["T", "U", "V"] },
          { log: "l2", seq: 1, off: ["T"] },
        ],
      },
      first: [{ ...lower, log: "l2", seq: 9, off: "the named", topics: ["X"] }, { kind: "ended" }],
      inTurn: [
        { ...lower, log: "l2", seq: 3, step: 1 },
        { ...clean, off: "the named", topics: [] },
      ],
      times: [0, 0, 5, 5, 5, 5, 10, 10, 20, 20, 40, 40, 70, 70, 100, 100],
    },
  ];
  test.each([...ROUNDS])("$name", ({ beginning, times, first = [], inTurn }) => {
    expect(listRuns(beginning, { first, inTurn }, AT_ONCE).times).toEqual([...times]);
  });
});

const offOf = (list_seq: bigint, topic: string, log_id = list.log_id) => ({
  ...list,
  log_id,
  list_seq,
  taken_off: new Map([["no_right", [topic]]]),
});

test("rule 7: a list that only a slow save has held counts as none that waited, and the next one for removals waits its pause", () => {
  const rig = idle();
  beat(rig, { ...known(), list_seq: 2n });
  rig.answer("list", { status: "changed", context_id: "c", list: offOf(2n, "T") });
  saveAll(rig.advance(5_000));
  expect(rig.last("list").request).toMatchObject({ request: { saved: ["T"] } });
  const sent = rig.calls("list").length;
  saveAll(rig.answer("list", { ...STORED, list: offOf(3n, "U") }));
  rig.advance(9_999);
  expect(rig.calls("list")).toHaveLength(sent);
  rig.advance(10_000);
  expect(rig.calls("list").slice(sent)).toMatchObject([{ request: { request: { saved: ["U"] } } }]);
});

test("rule 7: a changed to a question leaves nothing to repeat, and a later list for removals waits its pause", () => {
  const rig = idle();
  const { taken_off } = offOf(2n, "T");
  saveAll(beat(rig, { ...known(), list_seq: 2n, taken_off }));
  saveAll(rig.answer("list", { status: "changed", context_id: "c", list: offOf(2n, "T", "l2") }));
  expect(rig.last("list").request).toMatchObject({ request: { start: true, saved: ["T"] } });
  const sent = rig.calls("list").length;
  saveAll(rig.answer("list", { ...STORED, list: offOf(3n, "U", "l2") }));
  rig.advance(4_999);
  expect(rig.calls("list")).toHaveLength(sent);
  rig.advance(5_000);
  expect(rig.calls("list").slice(sent)).toMatchObject([{ request: { request: { saved: ["U"] } } }]);
});

describe("rule 11: random services that give one to three answers in turn", () => {
  const PLAYS = [
    { what: "that answer at once", timing: AT_ONCE },
    { what: "to a host that saves after 3 s", timing: { answerMs: 0, saveMs: 3_000 } },
    { what: "that answer after 7 s", timing: { answerMs: 7_000, saveMs: 0 } },
    { what: "with a second connection", timing: { ...AT_ONCE, breaksAfter: 4 } },
  ] as const;
  test.each([...PLAYS])("no burst of lists goes to those $what", ({ timing }) => {
    const bursts = Array.from({ length: 300 }, (_, seed) => {
      const { beginning, service } = randomService(seed);
      return { seed, most: densest(listRuns(beginning, service, timing).times) };
    });
    expect(bursts.filter(({ most }) => most > 10)).toEqual([]);
  });
});
