import { expect, test } from "bun:test";
import type { SessionMailPage } from "@legion/contracts/envoy-native";
import {
  ack,
  answerTo,
  beat,
  copy,
  idle,
  known,
  page,
  type Rig,
  reconnect,
  STORED,
} from "../../test/native/session-bench";

type Kind = "mail" | "receipt" | "refuse";
const KINDS = ["mail", "receipt", "refuse"] as const;
const WORDS = { mail: undefined, receipt: "handled", refuse: "never" } as const;
const REPEATS = [0, 5_000, 15_000, 35_000, 65_000, 95_000];

const pageOf = (kind: Kind, change: Partial<SessionMailPage> = {}): SessionMailPage =>
  page(kind === "mail" ? [] : [copy(1), copy(2)], 2n, {
    mailbox_id: "m2",
    more: kind === "mail",
    ...change,
  });

function nameIn(rig: Rig, call: number): string | undefined {
  const act = rig.acts.find((one) => one.kind === "call" && one.call === call);
  if (act?.kind !== "call") throw new Error(`no call ${call}`);
  const { request } = act.request;
  return "mailbox_id" in request ? request.mailbox_id : undefined;
}

/** Two copies of the service differ: each call of one kind that names a mailbox of `others` hears of the other one, and the reads without a name bring the pages of `shown` in turn. */
class Split {
  readonly #sent = new Map<string, number[]>();
  unnamed = 0;
  agrees = false;
  isPlaces = false;
  readonly begun: number;
  readonly #answered = new Set<number>();

  constructor(
    readonly rig: Rig,
    readonly kind: Kind,
    readonly others: Readonly<Record<string, string>>,
    readonly shown: readonly string[] = ["m2"]
  ) {
    this.begun = rig.now;
  }

  get sent(): readonly number[] {
    return this.sentTo("m2");
  }

  sentTo(name: string): readonly number[] {
    return this.#sent.get(name) ?? [];
  }

  /** Answers what is out, and stops where the calls go round without a pause. */
  settles(): this {
    for (let n = 0; n < 50; n++) {
      const open = this.rig.state.attempts.find(({ call }) => !this.#answered.has(call));
      if (open === undefined) return this;
      this.#answered.add(open.call);
      this.#answers(open.kind, open.call);
    }
    return this;
  }

  runs(ms: number): this {
    this.settles();
    for (let { at } = this.rig; at !== undefined && at <= this.begun + ms; { at } = this.rig) {
      this.rig.advance(at);
      this.settles();
    }
    this.rig.advance(this.begun + ms);
    return this;
  }

  #answers(kind: string, call: number): void {
    const { rig } = this;
    const name = nameIn(rig, call);
    const mailbox_id = this.others[name ?? ""];
    if (kind === this.kind && name !== undefined)
      this.#sent.set(name, [...this.sentTo(name), rig.now - this.begun]);
    if (kind === this.kind && mailbox_id !== undefined && !this.agrees) {
      answerTo(
        rig,
        { call },
        this.isPlaces
          ? { result: { mailbox_id, log_id: "l1", places: new Map() } }
          : { refusal: { code: "other_mailbox", mailbox_id } }
      );
    } else if (kind === "mail" && name !== undefined) {
      answerTo(rig, { call }, { result: page([copy(3)], 3n, { mailbox_id: name }) });
    } else if (kind === "mail") {
      const shown = this.shown[this.unnamed % this.shown.length];
      this.unnamed += 1;
      answerTo(rig, { call }, { result: pageOf(this.kind, { mailbox_id: shown }) });
    } else if (kind === "list") rig.answer("list", STORED);
    else if (kind === "refuse") answerTo(rig, { call }, { result: { status: "refused" } });
    else ack(rig);
  }
}

/** The library went from m1 to m2, and the host has messages 1 and 2 of m2, unless a read is what goes round. */
function onSecond(kind: Kind): Rig {
  const rig = beat(idle(), { ...known(1n), mailbox_id: "m2" });
  return ack(rig.answer("mail", pageOf(kind, { more: false })));
}

/** The call that hears of the other mailbox is owed, and goes out. */
function split(kind: Kind, other: string): Split {
  const rig = onSecond(kind);
  const word = WORDS[kind];
  if (word === undefined) beat(rig, { ...known(3n), mailbox_id: "m2" });
  else rig.word("m1", word);
  return new Split(rig, kind, { m2: other });
}

const CASES = KINDS.flatMap((kind) => [
  { kind, other: "m1", which: "one that was left" },
  { kind, other: "m3", which: "one that was never seen" },
]);

test.each(CASES)(
  "rule 2, LV12: while two copies of the service differ, a call of $kind that hears of $which goes again with growing pauses",
  ({ kind, other }) => {
    const both = split(kind, other).runs(95_000);
    expect(both.sent).toEqual(REPEATS);
    expect(both.unnamed).toBe(REPEATS.length);
  }
);

test.each(["m1", "m3"])(
  "rule 2, LV12: so does a receipt that is answered with places of %s",
  (other) => {
    const both = split("receipt", other);
    both.isPlaces = true;
    expect(both.runs(95_000).sent).toEqual(REPEATS);
  }
);

test.each(CASES)(
  "rule 12: while $kind hears of $which, the host is told of a standstill of the reads alone",
  ({ kind, other }) => {
    const both = split(kind, other).settles();
    const { rig } = both;
    if (kind !== "mail") rig.word("m2", "handled");
    both.runs(130_000);
    const told = rig.acts.flatMap((act) =>
      act.kind === "tell" && act.notice.kind !== "last-handled" ? [act.notice.kind] : []
    );
    expect(told).toEqual(kind === "mail" ? ["mail-silent"] : []);
  }
);

test("rule 2: the pause of a receipt holds no refusal of the same mailbox", () => {
  const { rig } = split("receipt", "m1").settles();
  rig.word("m2", "never");
  expect(rig.calls("refuse")).toHaveLength(1);
});

test("rule 2: the pause of a receipt holds none that names a third mailbox", () => {
  const { rig } = split("receipt", "m3").settles();
  const sent = rig.calls("receipt").length;
  beat(rig, { ...known(1n), mailbox_id: "m1" });
  rig.answer("mail", page([copy(1)], 1n));
  expect(rig.calls("receipt")).toHaveLength(sent + 1);
});

test.each(CASES)(
  "rule 2: the pause of $kind that hears of $which goes on while that mailbox is the present one",
  ({ kind, other }) => {
    const both = split(kind, other).runs(20_000);
    const { rig } = both;
    beat(rig, { ...known(1n), mailbox_id: other });
    rig.answer("mail", page([], 1n, { mailbox_id: other }));
    ack(rig);
    beat(rig, { ...known(9n), mailbox_id: "m2" });
    expect(both.runs(34_999).sent).toEqual([0, 5_000, 15_000]);
    expect(both.runs(35_000).sent).toEqual([0, 5_000, 15_000, 35_000]);
  }
);

test.each(KINDS)(
  "rule 2: where one copy of the service has m1 and the other m2, the calls of %s for each of them have pauses of their own",
  (kind) => {
    const { rig } = split(kind, "m1");
    const both = new Split(rig, kind, { m1: "m2", m2: "m1" }, ["m1", "m2"]).runs(95_000);
    for (const name of ["m1", "m2"]) expect(both.sentTo(name)).toEqual(REPEATS);
  }
);

test.each(CASES)(
  "rule 2: an answer that says how a call of $kind went sets the pauses back, also after $which",
  ({ kind, other }) => {
    const both = split(kind, other).runs(14_999);
    both.agrees = true;
    both.runs(15_000);
    expect(both.sent).toEqual([0, 5_000, 15_000]);
    both.agrees = false;
    const { rig } = both;
    if (kind === "mail") beat(rig, { ...known(9n), mailbox_id: "m2" });
    else rig.word("m2", WORDS[kind]);
    expect(both.runs(30_000).sent).toEqual([0, 5_000, 15_000, 15_000, 20_000, 30_000]);
  }
);

test.each(CASES.filter(({ kind }) => kind !== "mail"))(
  "rule 11: after a new connection a call of $kind that heard of $which goes at once, one time",
  ({ kind, other }) => {
    const both = split(kind, other).runs(7_000);
    reconnect(both.rig);
    expect(both.runs(26_999).sent).toEqual([0, 5_000, 7_000]);
    expect(both.runs(27_000).sent).toEqual([0, 5_000, 7_000, 27_000]);
  }
);

test.each([
  ["m1", 3n],
  ["m3", undefined],
] as const)(
  "rules 2 and 11: the first read of a new connection waits for no pause and names no mailbox, and the next one names it and waits, after %s",
  (other, reach) => {
    const both = split("mail", other).runs(20_000);
    const { rig } = both;
    const reads = rig.calls("mail").length;
    reconnect(rig);
    const named = (at: number) => {
      const request: Record<string, unknown> = {
        ...rig.calls("mail")[reads + at]?.request.request,
      };
      return { mailbox_id: request.mailbox_id, reach: request.reach };
    };
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect(named(0)).toEqual({ mailbox_id: undefined, reach: undefined });
    expect(both.runs(34_999).sent).toEqual([0, 5_000, 15_000]);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect(both.runs(35_000).sent).toEqual([0, 5_000, 15_000, 35_000]);
    expect(named(1)).toEqual({ mailbox_id: "m2", reach });
  }
);

test("rule 2: refusals that were out together make their pause grow once", () => {
  const rig = onSecond("refuse");
  for (const id of ["m1", "m2"]) rig.word(id, "never");
  const both = new Split(rig, "refuse", { m2: "m1" }).runs(15_000);
  expect(both.sent).toEqual([0, 0, 5_000, 5_000, 15_000, 15_000]);
});

test("rule 2: an older receipt that hears of the other mailbox holds the next one back, also when a newer one is answered", () => {
  const rig = onSecond("receipt");
  rig.word("m1", "handled");
  const older = rig.last("receipt");
  ack(rig.advance(rig.now + 5_000));
  answerTo(rig, older, { refusal: { code: "other_mailbox", mailbox_id: "m1" } });
  const both = new Split(rig, "receipt", { m2: "m1" }).settles();
  rig.word("m2", "handled");
  expect(both.runs(10_000).sent).toEqual([5_000]);
});

test.each(["receipt", "refuse"] as const)(
  "rule 14: an end waits for no %s whose pause ends after its bound",
  (kind) => {
    const both = split(kind, "m1").runs(1_000);
    const { rig } = both;
    rig.word("m2", "handled");
    if (kind === "receipt") ack(rig);
    both.settles();
    rig.event({ kind: "end", withinMs: 4_000 }).run();
    expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
  }
);
