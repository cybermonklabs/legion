import { describe, expect, test } from "bun:test";
import type { RoleMailCopy } from "@legion/contracts/envoy-native";
import { KNOWN } from "../../test/native/envelope-text";
import {
  type CopyReading,
  cut,
  drop,
  ended,
  giveNext,
  type HandOver,
  hold,
  lose,
  newHandOver,
  pushed,
  readWanted,
  startRead,
  takeAnswer,
  takePage,
} from "../native/hand-over";
import type { HostWord } from "../native/host";
import { hostSince } from "../native/row";

const PAGE = 100;
const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const NEVER = "never" as const;

interface Stored {
  readonly mail: RoleMailCopy;
  ended: boolean;
  hidden: boolean;
}

class Row {
  state: HandOver = hold(newHandOver());
  now = 0;
  gapAt: number | null = null;
  readonly given: string[] = [];
  readonly reads: bigint[] = [];
  readonly newer: string[] = [];
  readonly sent: string[] = [];
  readonly #mailbox: Stored[] = [];
  readonly #calls = new Map<string, number>();
  readonly #reading = new Map<string, CopyReading>();

  store(...names: readonly string[]): this {
    for (const name of names) {
      this.#mailbox.push({
        mail: copyOf(name, this.#mailbox.length + 1),
        ended: false,
        hidden: false,
      });
    }
    return this;
  }

  readsAs(name: string, reading: CopyReading): this {
    this.#reading.set(name, reading);
    return this;
  }

  hide(name: string, hidden = true): this {
    this.#stored(name).hidden = hidden;
    return this;
  }

  goes(name: string): this {
    this.#stored(name).ended = true;
    return this;
  }

  run(): this {
    for (let steps = 0; ; steps += 1) {
      if (steps > 1_000) throw new Error("the row goes round without a pause");
      if (readWanted(this.state) !== undefined) {
        this.page(this.read());
        continue;
      }
      const next = giveNext(this.state, this.now);
      this.state = next.state;
      if (next.give === undefined) return this;
      const { call, item } = next.give;
      const name = item.kind === "gap" ? `gap ${item.at}` : item.mail.copy;
      this.#calls.set(name, call);
      this.given.push(name);
    }
  }

  read(): {
    readonly after: bigint;
    readonly copies: readonly RoleMailCopy[];
    readonly more: boolean;
  } {
    const read = startRead(this.state);
    this.state = read.state;
    this.reads.push(read.after);
    const left = this.#mailbox.filter((s) => !s.ended && !s.hidden && s.mail.seq > read.after);
    return {
      after: read.after,
      copies: left.slice(0, PAGE).map((s) => s.mail),
      more: left.length > PAGE,
    };
  }

  page(read: ReturnType<Row["read"]>): this {
    const taken = takePage(
      this.state,
      read.after,
      {
        result: "page",
        next: read.copies.at(-1)?.seq ?? read.after,
        more: read.more,
        gap_at: this.gapAt,
        copies: read.copies,
      },
      (mail) => this.#reading.get(mail.copy) ?? KNOWN
    );
    this.state = taken.state;
    this.newer.push(...taken.newer.map(({ mail }) => mail.copy));
    this.sent.push(...taken.refusals.map((end) => `refuse ${end.copy} ${end.reason.kind}`));
    return this;
  }

  push(): this {
    this.state = pushed(this.state);
    return this.run();
  }

  answer(name: string, word: HostWord): this {
    const call = this.#calls.get(name);
    if (call === undefined) throw new Error(`the host has no call for ${name}`);
    const taken = takeAnswer(this.state, call, word, this.now);
    this.state = taken.state;
    if (taken.end !== undefined) this.sent.push(`${taken.end.kind} ${taken.end.copy}`);
    return this;
  }

  settle(...names: readonly string[]): this {
    for (const name of names) {
      this.#stored(name).ended = true;
      this.state = ended(this.state, name);
    }
    return this;
  }

  wait(ms: number): this {
    const until = this.now + ms;
    for (;;) {
      this.run();
      const { at } = giveNext(this.state, this.now);
      if (at === undefined || at > until) break;
      this.now = at;
    }
    this.now = until;
    return this.run();
  }

  since(): string[] {
    return this.given.splice(0);
  }

  #stored(name: string): Stored {
    const found = this.#mailbox.find((s) => s.mail.copy === name);
    if (found === undefined) throw new Error(`no copy ${name}`);
    return found;
  }
}

function copyOf(name: string, seq: number): RoleMailCopy {
  return {
    copy: name,
    seq: BigInt(seq),
    first_at: seq,
    repeat: false,
    publication_digest: name,
    origin_subject: "envoy.roles.v1.send.session.a.b",
    origin_project: "ACME",
    body: name,
  };
}

const names = (count: number, from = 1): string[] =>
  Array.from({ length: count }, (_, i) => `m${i + from}`);

describe("what the host gets", () => {
  test("R1: 250 waiting messages come in stored order, each once", () => {
    const row = new Row().store(...names(250)).run();
    for (let i = 1; i <= 250; i += 1) row.answer(`m${i}`, "handled").settle(`m${i}`).run();
    expect(row.given).toEqual(names(250));
    expect(row.reads).toEqual([0n, 100n, 200n]);
  });

  test("R5: a read from the start brings back neither what the host has nor what has no answer yet", () => {
    const row = new Row().store("m1", "m2", "m3").run();
    row.answer("m1", "handled").answer("m3", NEVER);
    row.store("m4").push();
    expect(row.since()).toEqual(["m1", "m2", "m3", "m4"]);
    expect(row.reads).toEqual([0n, 0n]);
  });

  test("a read that was open when the receipt was answered does not bring the message back", () => {
    const row = new Row().store("m1").run();
    row.answer("m1", "handled").store("m2");
    row.state = pushed(row.state);
    const read = row.read();
    row.settle("m1").page(read).run();
    expect(row.given).toEqual(["m1", "m2"]);
    row.settle().push();
    expect(row.state.endings).toEqual([]);
  });

  test("R6: handled before is confirmed like handled", () => {
    const row = new Row().store("m1", "m2").run().answer("m1", "handled-before");
    expect(row.sent).toEqual(["receipt m1"]);
  });

  test("R9: a message in a newer format is told once and holds up nothing", () => {
    const row = new Row().store("m1", "m2", "m3").readsAs("m2", { newer: 2 }).run();
    expect(row.since()).toEqual(["m1", "m3"]);
    row.push();
    expect(row.newer).toEqual(["m2"]);
    expect(row.sent).toEqual([]);
    row.state = hold(lose(row.state));
    row.run();
    expect(row.newer).toEqual(["m2", "m2"]);
  });

  test("R10: a message that does not parse is refused once, and the next one comes", () => {
    const row = new Row()
      .store("m1", "m2")
      .readsAs("m1", { never: { kind: "malformed" } })
      .run();
    expect(row.given).toEqual(["m2"]);
    row.push();
    expect(row.sent).toEqual(["refuse m1 malformed"]);
  });

  test("R14: a push during a read leads to one read more, and three pushes to no more than that", () => {
    const row = new Row().store("m1");
    const read = row.read();
    row.state = pushed(pushed(pushed(row.state)));
    row.page(read).run();
    expect(row.reads).toEqual([0n, 0n]);
  });
});

describe("a not now", () => {
  test("R12: the fourth waits, and after 5 seconds the second and the third come again before it", () => {
    const row = new Row().store("m1", "m2", "m3").run();
    row.answer("m1", "handled").answer("m2", "not-now").answer("m3", "not-now");
    expect(row.since()).toEqual(["m1", "m2", "m3"]);
    row
      .store("m4")
      .push()
      .wait(5 * SECOND - 1);
    expect(row.since()).toEqual([]);
    row.wait(1);
    expect(row.since()).toEqual(["m2", "m3", "m4"]);
  });

  test("R13: during an hour of it one page is held, and then all 1,000 come in order", () => {
    const row = new Row().store(...names(1_000)).run();
    for (let round = 0; round < 720; round += 1) {
      for (const name of row.since()) row.answer(name, "not-now");
      row.wait(5 * SECOND);
    }
    expect(row.reads).toEqual([0n]);
    const all: string[] = [];
    for (let batch = row.since(); batch.length > 0; batch = row.run().since()) {
      for (const name of batch) row.answer(name, "handled").settle(name);
      all.push(...batch);
    }
    expect(all).toEqual(names(1_000));
  });

  test("R15: a refusal by the host goes out with its reason and stops no other message", () => {
    const row = new Row().store("m1", "m2", "m3").run();
    row.answer("m2", NEVER).answer("m1", "handled").answer("m3", "handled");
    expect(row.sent).toEqual(["refuse m2", "receipt m1", "receipt m3"]);
    expect(row.state.endings).toContainEqual({
      kind: "refuse",
      copy: "m2",
      seq: 2n,
      reason: { kind: "host_refused" },
    });
    expect(row.wait(10 * SECOND).given).toEqual(["m1", "m2", "m3"]);
  });

  test("R15: the case of a refusal goes out with it, also from a word that can be called", () => {
    const never = "other_session" as const;
    const words: readonly HostWord[] = [{ never }, Object.assign(() => {}, { never })];
    for (const word of words) {
      const row = new Row().store("m1").run();
      row.answer("m1", word);
      expect(row.state.endings).toMatchObject([
        { kind: "refuse", reason: { kind: "agent_input_refused", case: "other_session" } },
      ]);
    }
  });

  test("R16: 16 are given before the first answer, and the next one starts with each answer", () => {
    const row = new Row().store(...names(20)).run();
    expect(row.since()).toEqual(names(16));
    row.answer("m1", "handled").run();
    expect(row.since()).toEqual(["m17"]);
    row.answer("m3", "handled").run();
    expect(row.since()).toEqual(["m18"]);
  });

  test("R16: a not now for all three brings all three back in order", () => {
    const row = new Row().store("m1", "m2", "m3").run();
    row.answer("m3", "not-now").answer("m2", "not-now").answer("m1", "not-now").since();
    expect(row.wait(5 * SECOND).since()).toEqual(["m1", "m2", "m3"]);
  });

  test("R17: the third comes again beside a first call that never ends", () => {
    const row = new Row().store("m1", "m2", "m3").run();
    row.answer("m2", "handled").answer("m3", "not-now").since();
    expect(row.wait(5 * SECOND).since()).toEqual(["m3"]);
    row.answer("m3", "not-now").answer("m1", "not-now");
    expect(row.wait(5 * SECOND).since()).toEqual(["m1", "m3"]);
  });

  test("a later call that is still open holds the row back until it has ended", () => {
    const row = new Row().store("m1", "m2", "m3").run().answer("m1", "not-now");
    row.since();
    expect(row.wait(60 * SECOND).since()).toEqual([]);
    row.answer("m2", "not-now").answer("m3", "handled-before");
    expect(row.wait(5 * SECOND).since()).toEqual(["m1", "m2"]);
  });

  test("the 5 seconds run from the last answer", () => {
    const row = new Row().store("m1", "m2").run().answer("m2", "not-now");
    row
      .wait(3 * SECOND)
      .answer("m1", "not-now")
      .since();
    expect(row.wait(5 * SECOND - 1).since()).toEqual([]);
    expect(row.wait(1).since()).toEqual(["m1", "m2"]);
  });

  test("the pause lasts until something is given, so an answer that comes before that starts it anew", () => {
    const row = new Row().store("m1", "m2").run().answer("m2", "not-now");
    row.state = cut(row.state);
    row
      .hide("m2")
      .wait(6 * SECOND)
      .answer("m1", "handled")
      .since();
    row.hide("m2", false).push();
    expect(row.wait(5 * SECOND - 1).since()).toEqual([]);
    expect(row.wait(1).since()).toEqual(["m2"]);
  });

  test("a message that was put off comes again also where the new read brings it at a later place", () => {
    const row = new Row().store("m1", "m2").run();
    row.answer("m1", "not-now").answer("m2", "handled").settle("m2").goes("m1").since();
    row.store("m1", "m3");
    row.state = cut(row.state);
    expect(row.wait(5 * SECOND).since()).toEqual(["m1", "m3"]);
  });

  test("the time of a host starts anew with a message that it puts off after a loss", () => {
    const row = new Row().store("m1").run();
    row.state = lose(row.state);
    expect(hostSince(row.state)).toBe(0);
    row.now = MINUTE;
    row.answer("m1", "not-now");
    row.state = hold(row.state);
    expect(row.wait(5 * SECOND).since()).toEqual(["m1", "m1"]);
    expect(hostSince(row.state)).toBe(MINUTE + 5 * SECOND);
  });

  test("a message that was put off before a cut comes again from a later page too", () => {
    const row = new Row().store(...names(101)).run();
    for (const name of names(100)) row.answer(name, "handled").run();
    row.answer("m101", "not-now").since();
    row.state = cut(row.state);
    expect(row.wait(5 * SECOND).since()).toEqual(["m101"]);
  });

  test("R19: in one moment the first is handled and the others are put off, and the 17th does not start", () => {
    const row = new Row().store(...names(17)).run();
    row.since();
    row.answer("m1", "handled");
    for (const name of names(15, 2)) row.answer(name, "not-now");
    expect(row.run().since()).toEqual([]);
    expect(row.wait(5 * SECOND).since()).toEqual(names(16, 2));
  });

  test("a second answer to one call changes nothing", () => {
    const row = new Row().store("m1").run().answer("m1", "handled").answer("m1", "not-now");
    expect(row.sent).toEqual(["receipt m1"]);
    expect(row.wait(10 * SECOND).given).toEqual(["m1"]);
  });
});

describe("a gap", () => {
  test("R8: one gap_at is given once, whichever page shows it again, and a newer or an older one is another", () => {
    const row = new Row().store("m1");
    for (const at of [7, 7, 9, 7, 5, 9]) {
      row.gapAt = at;
      row.push().answer(`gap ${at}`, "handled");
    }
    const gaps = row.given.filter((name) => name.startsWith("gap"));
    expect(gaps).toEqual(["gap 7", "gap 9", "gap 5"]);
  });

  test("G1: it starts at the next free place, and comes again after a lost connection until it is saved", () => {
    const row = new Row().store(...names(18)).run();
    row.since();
    row.gapAt = 7;
    row.answer("m1", "handled").settle("m1");
    row.state = cut(row.state);
    row.run();
    expect(row.since()).toEqual(["gap 7"]);
    row.answer("gap 7", "not-now");
    for (const name of names(15, 2)) row.answer(name, "handled").settle(name);
    row.state = cut(row.state);
    expect(row.wait(5 * SECOND).since()).toEqual(["gap 7", "m17", "m18"]);
    row.answer("gap 7", "handled");
    row.state = cut(row.state);
    expect(row.wait(10 * SECOND).since()).toEqual([]);
  });

  for (const [name, between] of [
    ["a break", cut],
    ["a lost hold", (state: HandOver) => hold(lose(state))],
    ["another holder", (state: HandOver) => hold(drop(state))],
  ] as const) {
    test(`G2: an older gap that waits goes before a newer one, with ${name} between them`, () => {
      const row = new Row().store(...names(16)).run();
      row.gapAt = 7;
      row.push().since();
      row.state = between(row.state);
      row.gapAt = 9;
      row.push();
      for (const open of names(16)) row.answer(open, "handled").settle(open);
      const gaps = row
        .run()
        .since()
        .filter((given) => given.startsWith("gap"));
      expect(gaps).toEqual(["gap 7", "gap 9"]);
    });
  }

  test("G2: a message that waits again before an older gap lets no newer gap overtake it", () => {
    const row = new Row().store("m1").run().answer("m1", "not-now");
    row.gapAt = 7;
    row.push().since();
    row.gapAt = 9;
    row.push();
    expect(row.wait(5 * SECOND).since()).toEqual(["m1", "gap 7", "gap 9"]);
  });

  test("G2: a newer gap comes too while the older one is put off", () => {
    const row = new Row();
    row.gapAt = 7;
    row.run().answer("gap 7", "not-now").since();
    row.gapAt = 9;
    row.push();
    expect(row.wait(5 * SECOND).since()).toEqual(["gap 7", "gap 9"]);
  });

  test("two that are put off both outlive a lost connection, though a page names the newer one alone", () => {
    const row = new Row();
    for (const at of [7, 9]) {
      row.gapAt = at;
      row.push();
    }
    row.answer("gap 9", "not-now").answer("gap 7", "not-now").since();
    row.state = cut(row.state);
    expect(row.wait(5 * SECOND).since()).toEqual(["gap 7", "gap 9"]);
  });

  test("one that is put off waits for the read that brings an earlier message again", () => {
    const row = new Row().store("m1").run();
    row.gapAt = 7;
    row.push().answer("m1", "not-now").answer("gap 7", "not-now");
    row.state = cut(row.state);
    row.now += 5 * SECOND;
    const read = row.read();
    expect(giveNext(row.state, row.now).give).toBeUndefined();
    row.since();
    expect(row.page(read).run().since()).toEqual(["m1", "gap 7"]);
  });

  test("one that is put off comes again only while the role is held", () => {
    const row = new Row();
    row.gapAt = 7;
    row.run().answer("gap 7", "not-now").since();
    row.state = lose(row.state);
    expect(row.wait(60 * SECOND).since()).toEqual([]);
    row.state = hold(row.state);
    expect(row.run().since()).toEqual(["gap 7"]);
  });

  test("a message that was held when it was shown comes again in the place of its number once another session had the role", () => {
    const row = new Row().store("m1").run();
    row.gapAt = 7;
    row.store("m2", "m3").push().run().answer("m1", "handled").answer("gap 7", "handled");
    row.answer("m3", "not-now").answer("m2", "not-now").since();
    row.state = hold(drop(row.state));
    expect(row.wait(5 * SECOND).since()).toEqual(["m1", "m2", "m3"]);
  });

  test("G3: an empty page brings it", () => {
    const row = new Row();
    row.gapAt = 7;
    expect(row.run().given).toEqual(["gap 7"]);
  });

  test("one that is put off holds back the messages behind it", () => {
    const row = new Row();
    row.gapAt = 7;
    row.run().answer("gap 7", "not-now").since();
    row.store("m1").push();
    expect(row.since()).toEqual([]);
    expect(row.wait(5 * SECOND).since()).toEqual(["gap 7", "m1"]);
  });
});

describe("a loss, a new claim, new rights and a new connection", () => {
  test("P6: the rest of a page goes nowhere once the connection is lost, whoever has it then", () => {
    const row = new Row().store(...names(18)).run();
    row.state = cut(row.state);
    for (const name of row.since()) row.answer(name, "handled").settle(name);
    expect(row.goes("m17").run().since()).toEqual(["m18"]);
  });

  test("P12: one that only a later page brings back still comes before a newer one that was put off", () => {
    for (const answers of [
      ["m117", "m116"],
      ["m116", "m117"],
    ]) {
      const row = new Row().store(...names(117)).run();
      for (const name of names(100)) row.answer(name, "handled").run();
      row.state = cut(row.state);
      row.run().answer("m101", "handled").run().since();
      for (const name of answers) row.answer(name, "not-now");
      expect(row.wait(5 * SECOND).since()).toEqual(["m116", "m117"]);
    }
  });

  test("one that a later page brings back after others were given is given at once", () => {
    const row = new Row()
      .store(...names(118))
      .hide("m1")
      .run();
    for (const name of names(100, 2)) row.answer(name, "handled").run();
    row.state = cut(row.state);
    row.answer("m117", "not-now").answer("m102", "handled").answer("m103", "handled");
    row.hide("m1", false).since();
    expect(row.wait(5 * SECOND).since()).toEqual(["m1", "m117", "m118"]);
  });

  test("nothing is given between a put-off of an older call and the read that it needs", () => {
    const row = new Row().store(...names(18)).run();
    row.state = hold(lose(row.state));
    row.run().answer("m16", "not-now").since();
    expect(giveNext(row.state, row.now + 5 * SECOND).give).toBeUndefined();
    expect(row.wait(5 * SECOND).since()).toEqual(["m16"]);
  });

  test("C7: what the host has is not given beside its open call, and counts among the 16", () => {
    const row = new Row().store(...names(18)).run();
    row.since();
    row.state = hold(lose(row.state));
    expect(row.run().since()).toEqual([]);
    row.answer("m1", "handled").run();
    expect(row.sent).toEqual(["receipt m1"]);
    expect(row.since()).toEqual(["m17"]);
  });

  test("C7: one that is put off after a new claim comes again only if a new read brings it", () => {
    for (const handledElsewhere of [false, true]) {
      const row = new Row().store("m1", "m2").run();
      row.state = lose(row.state);
      if (handledElsewhere) row.goes("m1");
      row.state = hold(row.state);
      row.store("m3").run();
      expect(row.since()).toEqual(["m1", "m2", "m3"]);
      row.answer("m3", "not-now").answer("m2", "not-now").answer("m1", "not-now");
      expect(row.wait(5 * SECOND).since()).toEqual(
        handledElsewhere ? ["m2", "m3"] : ["m1", "m2", "m3"]
      );
    }
  });

  test("one that the new read passes over holds up nothing afterwards, also beside a call that never ends", () => {
    const row = new Row().store("m1", "m2").run();
    row.state = hold(lose(row.state));
    row.goes("m1").run().answer("m1", "not-now").store("m3").push();
    expect(row.wait(5 * SECOND).since()).toEqual(["m1", "m2", "m3"]);
    row.answer("m3", "not-now");
    expect(row.wait(5 * SECOND).since()).toEqual(["m3"]);
  });

  test("one that a new read brings back still waits for a later call that is open", () => {
    const row = new Row().store("m1", "m2").run().answer("m1", "not-now");
    row.state = cut(row.state);
    row.since();
    expect(row.wait(60 * SECOND).since()).toEqual([]);
    row.answer("m2", "handled");
    expect(row.wait(5 * SECOND).since()).toEqual(["m1"]);
  });

  test("A3: what was put off before new rights comes only as the new read brings it", () => {
    const row = new Row().store("m1", "m2", "m3").run();
    row.answer("m3", "not-now").answer("m2", "not-now").since();
    row.state = cut(row.state);
    row.hide("m2");
    expect(row.wait(5 * SECOND).since()).toEqual(["m3"]);
  });

  test("C9 and C10: after a loss the host puts off both, and the next hold gives them and a new one", () => {
    const row = new Row().store("m1", "m2").run();
    row.state = lose(row.state);
    row.answer("m2", "not-now").answer("m1", "not-now").since();
    expect(row.wait(60 * SECOND).since()).toEqual([]);
    row.state = hold(row.state);
    row.store("m3");
    expect(row.run().since()).toEqual(["m1", "m2", "m3"]);
  });

  test("rule 8: what the host has handled stays owed after a loss, until another one has the role", () => {
    const row = new Row().store("m1", "m2", "m3").run().answer("m1", "handled");
    row.state = lose(row.state);
    row.answer("m2", "handled");
    expect(row.state.endings.map(({ copy }) => copy)).toEqual(["m1", "m2"]);
    row.state = drop(row.state);
    row.answer("m3", "handled");
    expect(row.sent).toEqual(["receipt m1", "receipt m2"]);
    expect(row.state.endings).toEqual([]);
  });

  test("C8: a refusal without an answer stays through a lost connection and a loss, and once another one had the role it is made anew", () => {
    const row = new Row()
      .store("m1")
      .readsAs("m1", { never: { kind: "malformed" } })
      .run();
    row.state = cut(row.state);
    row.run();
    expect(row.state.endings).toHaveLength(1);
    expect(row.sent).toEqual(["refuse m1 malformed"]);
    row.state = hold(lose(row.state));
    row.run();
    expect(row.state.endings).toHaveLength(1);
    expect(row.sent).toEqual(["refuse m1 malformed"]);
    row.state = hold(drop(row.state));
    row.run();
    expect(row.sent).toEqual(["refuse m1 malformed", "refuse m1 malformed"]);
    expect(row.given).toEqual([]);
  });

  test("a message that wider rights show stands before the later ones that are open", () => {
    const row = new Row().store("m1", "m2", "m3").hide("m2").run();
    row.state = cut(row.state);
    row.hide("m2", false).run().answer("m2", "not-now").since();
    expect(row.wait(60 * SECOND).since()).toEqual([]);
    row.answer("m3", "handled");
    expect(row.wait(5 * SECOND).since()).toEqual(["m2"]);
  });
});
