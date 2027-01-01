import { describe, expect, test } from "bun:test";
import type { RoleMailCopy } from "@legion/contracts/envoy-native";
import { KNOWN } from "../../test/native/envelope-text";
import type { CopyReading } from "../native/hand-over";
import type { HostWord } from "../native/host";
import { epochInUse, epochOf } from "../native/lease";
import {
  type EndTimes,
  endTimes,
  isMailClear,
  newRole,
  type RoleEvent,
  type RoleRequest,
  step,
} from "../native/role";

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const HOLDER = {
  session: "s1",
  client_instance_id: "p1",
  holder_state: "live",
  last_seen: null,
  handed_back: false,
} as const;
const HELD = { result: "held", holder_epoch: 7n } as const;
const DONE = { result: "done" } as const;
const NO_ANSWER = { result: "unavailable", retry_after_ms: 60 * SECOND } as const;

const WORDS: readonly [string, "receipt" | "refuse", HostWord][] = [
  ["handled", "receipt", "handled"],
  ["refused", "refuse", "never"],
];

type Verb = RoleRequest["verb"];
type Answer = Extract<RoleEvent, { kind: "answer" }>["answer"];

interface Sent {
  readonly call: number;
  readonly at: number;
  readonly text: string;
}

class Rig {
  now = 0;
  role;
  readonly #sent = new Map<Verb, Sent[]>();
  readonly #given = new Map<string, number>();
  #at: number | undefined;
  #seen: string[] = [];
  #end: EndTimes | undefined;

  constructor(read: (mail: RoleMailCopy) => CopyReading = () => KNOWN) {
    this.role = newRole({
      name: { project: "ACME", role: "reviewer" },
      me: { session: "s1", process: "p1" },
      read,
      shows: () => true,
      random: () => 0,
      end: () => this.#end,
    });
  }

  on(event: RoleEvent): this {
    if (event.kind === "end") this.#end ??= endTimes(this.now, MINUTE);
    let next: RoleEvent = event;
    for (let i = 0; ; i += 1) {
      if (i > 60) throw new Error("the role goes round without a pause");
      const { role, acts, at } = step(this.role, next, this.now);
      this.role = role;
      this.#at = at;
      for (const act of acts) {
        if (act.kind === "call") {
          const { verb, request } = act.request;
          const text = textOf(act.request);
          const row = this.#sent.get(verb) ?? [];
          row.push({ call: act.call, at: this.now, text });
          this.#sent.set(verb, row);
          expect([request.role, request.project]).toEqual(["reviewer", "ACME"]);
          this.#seen.push(text);
        } else if (act.kind === "give") {
          const name = act.item.kind === "gap" ? `gap ${act.item.at}` : act.item.mail.copy;
          this.#given.set(name, act.call);
          this.#seen.push(`give ${name}`);
        } else if (act.kind === "tell") {
          this.#seen.push(`told ${act.notice.kind}`);
        } else if (act.kind === "failed") {
          this.#seen.push(`failed ${String(act.error)}`);
        } else if (act.kind === "line") {
          this.#seen.push(`line ${act.what}${act.moves ? " moves" : ""}`);
        } else {
          const { answer } = act;
          this.#seen.push(`holder ${answer === "not-known" ? answer : answer.result}`);
        }
      }
      if (at === undefined || at > this.now) return this;
      next = { kind: "time" };
    }
  }

  wait(ms: number): this {
    const until = this.now + ms;
    while (this.#at !== undefined && this.#at <= until) {
      this.now = this.#at;
      this.on({ kind: "time" });
    }
    this.now = until;
    return this;
  }

  answer<V extends Verb>(verb: V, answer: Answer, back = 0): this {
    const sent = this.#sent.get(verb)?.at(-1 - back);
    if (sent === undefined) throw new Error(`no ${verb} went out`);
    return this.on({ kind: "answer", call: sent.call, answer });
  }

  word(name: string, word: HostWord): this {
    return this.on({ kind: "word", call: this.callOf(name), word });
  }

  callOf(name: string): number {
    const call = this.#given.get(name);
    if (call === undefined) throw new Error(`the host was never given ${name}`);
    return call;
  }

  start(): this {
    return this.on({ kind: "up" }).on({ kind: "want" });
  }

  holds(...seqs: readonly number[]): this {
    this.start().answer("claim", HELD).answer("catchup", page(seqs));
    this.since();
    return this;
  }

  since(): string[] {
    return this.#seen.splice(0);
  }

  timesOf(verb: Verb): number[] {
    return (this.#sent.get(verb) ?? []).map(({ at }) => at);
  }
}

function textOf(sent: RoleRequest): string {
  switch (sent.verb) {
    case "claim":
      return `claim ${sent.request.mode}`;
    case "read":
      return "read";
    case "catchup":
      return `catchup ${sent.request.holder_epoch} after ${sent.request.after}`;
    case "receipt":
    case "refuse":
      return `${sent.verb} ${sent.request.holder_epoch} ${sent.request.copy}`;
    case "release":
      return `${sent.request.mode} ${sent.request.holder_epoch}`;
  }
}

function copy(seq: number): RoleMailCopy {
  return {
    copy: `m${seq}`,
    seq: BigInt(seq),
    first_at: 1,
    repeat: false,
    publication_digest: "d",
    origin_subject: "o",
    origin_project: "ACME",
    body: "{}",
  };
}

function page(seqs: readonly number[], more = false, next?: number, gapAt: number | null = null) {
  return {
    result: "page" as const,
    next: BigInt(next ?? seqs.at(-1) ?? 0),
    more,
    gap_at: gapAt,
    copies: seqs.map(copy),
  };
}

describe("a role from its claim to a receipt", () => {
  test("is claimed, read from the start, given, confirmed", () => {
    const rig = new Rig()
      .start()
      .answer("claim", HELD)
      .answer("catchup", page([1, 2]));
    expect(rig.since()).toEqual([
      "claim soft",
      "told held",
      "catchup 7 after 0",
      "give m1",
      "give m2",
    ]);
    rig.word("m2", "handled").answer("receipt", DONE).word("m1", "handled-before");
    expect(
      rig
        .answer("receipt", DONE)
        .wait(5 * MINUTE)
        .since()
    ).toEqual(["receipt 7 m2", "receipt 7 m1"]);
  });

  test("nothing goes out before a connection stands", () => {
    const rig = new Rig().on({ kind: "want" }).wait(MINUTE);
    expect(rig.since()).toEqual([]);
    expect(rig.on({ kind: "up" }).since()).toEqual(["claim soft"]);
  });

  test("P2: pushes during a read lead to one read more, and an unknown epoch's to none", () => {
    const rig = new Rig().start().answer("claim", HELD);
    for (let i = 0; i < 10; i += 1) rig.on({ kind: "push", epoch: 7n });
    rig.answer("catchup", page([])).answer("catchup", page([]));
    rig.on({ kind: "push", epoch: 6n });
    expect(rig.since()).toEqual([
      "claim soft",
      "told held",
      "catchup 7 after 0",
      "catchup 7 after 0",
    ]);
  });

  test("a read that goes again covers a push that came before it", () => {
    const rig = new Rig().start().answer("claim", HELD).on({ kind: "push", epoch: 7n });
    rig.wait(5 * SECOND).since();
    expect(rig.answer("catchup", page([])).since()).toEqual([]);
  });

  test("R4: a page that goes no further is no answer", () => {
    const rig = new Rig()
      .start()
      .answer("claim", HELD)
      .answer("catchup", page([], true, 5));
    rig.since();
    rig.answer("catchup", page([], true, 5));
    expect(rig.since()).toEqual([]);
    expect(rig.wait(5 * SECOND).since()).toEqual(["catchup 7 after 5"]);
    expect(rig.answer("catchup", page([6], false)).since()).toEqual(["give m6"]);
  });

  test("R9 and R10: a newer message is told once, and a broken one is refused with its reason", () => {
    const reason = { kind: "malformed" };
    const rig = new Rig(({ seq }) =>
      seq === 1n ? { newer: 2 } : seq === 2n ? { never: reason } : KNOWN
    );
    rig.start().answer("claim", HELD);
    rig.since();
    expect(rig.answer("catchup", page([1, 2, 3])).since()).toEqual([
      "told newer",
      "refuse 7 m2",
      "give m3",
    ]);
  });
});

test("an answer gives nothing in its own step, so that the answers that came with it are taken in first", () => {
  const rig = new Rig().start().answer("claim", HELD);
  const { call } = rig.role.readWait ?? {};
  if (call === undefined) throw new Error("no read is open");
  const page12 = step(rig.role, { kind: "answer", call, answer: page([1, 2]) }, 0);
  expect([page12.acts, page12.at]).toEqual([[], 0]);
  const first = step(page12.role, { kind: "time" }, 0);
  expect(first.acts.map(({ kind }) => kind)).toEqual(["give"]);
  expect(first.at).toBe(0);
  const word = step(first.role, { kind: "word", call: 1, word: "not-now" }, 0);
  expect(word.acts).toEqual([]);
});

describe("what the host has put off", () => {
  test("R19: the 17th starts at the first answer, and all that is put off comes again in order", () => {
    const seqs = Array.from({ length: 17 }, (_, i) => i + 1);
    const rig = new Rig().holds(...seqs);
    expect(rig.word("m1", "handled").since()).toEqual(["receipt 7 m1", "give m17"]);
    for (const seq of seqs.slice(1)) rig.word(`m${seq}`, "not-now");
    rig.since();
    rig.answer("receipt", DONE).wait(5 * SECOND);
    expect(rig.since()).toEqual(seqs.slice(1).map((seq) => `give m${seq}`));
  });
});

describe("a call without an answer", () => {
  test("P5: it goes again after 5, 10, 20 seconds and so on, and after two minutes the host hears it once", () => {
    const rig = new Rig().start().wait(30 * MINUTE);
    const times = rig.timesOf("claim");
    const waits = times.slice(1).map((at, i) => (at - (times[i] ?? 0)) / SECOND);
    expect(waits.slice(0, 4)).toEqual([5, 10, 20, 24]);
    expect(new Set(waits.slice(3))).toEqual(new Set([24]));
    expect(rig.since().filter((what) => !what.startsWith("claim"))).toEqual([
      "told silent",
      "line answer",
    ]);
    expect(rig.answer("claim", HELD).since()).toEqual([
      "told held",
      "catchup 7 after 0",
      "told answers",
      "line answer moves",
    ]);
    const from = rig.now;
    expect(rig.wait(5 * SECOND).timesOf("catchup")).toEqual([from, from + 5 * SECOND]);
  });

  test("P5: an answer that comes before the repeat counts, and one to an earlier request does not", () => {
    const rig = new Rig()
      .start()
      .wait(3 * SECOND)
      .answer("claim", HELD);
    expect(rig.since()).toEqual(["claim soft", "told held", "catchup 7 after 0"]);
    rig.wait(5 * SECOND).answer("catchup", page([1]), 1);
    expect(rig.since()).toEqual(["catchup 7 after 0"]);
    expect(rig.answer("catchup", page([1])).since()).toEqual(["give m1"]);
  });

  test("P11: one lost request is no error, and the host hears nothing", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .wait(5 * SECOND);
    rig.answer("receipt", DONE).wait(10 * MINUTE);
    expect(rig.since()).toEqual(["receipt 7 m1", "receipt 7 m1"]);
  });

  test("C2 and C3: a receipt goes until done, and holds up nothing", () => {
    const rig = new Rig().holds(1, 2, 3, 4, 5);
    for (const name of ["m1", "m2", "m3"]) rig.word(name, "handled");
    rig.answer("receipt", DONE).answer("receipt", DONE, 1);
    expect(rig.since()).toEqual(["receipt 7 m1", "receipt 7 m2", "receipt 7 m3"]);
    rig.wait(SECOND).word("m4", "handled").answer("receipt", DONE);
    expect(rig.wait(14 * SECOND).since()).toEqual(["receipt 7 m4", "receipt 7 m1", "receipt 7 m1"]);
    expect(rig.answer("receipt", DONE).wait(MINUTE).since()).toEqual([]);
  });

  test("P5: a receipt alone without an answer is told, though the role has other answers", () => {
    const rig = new Rig().holds(1).word("m1", "handled");
    for (let i = 0; i < 8; i += 1) {
      rig.wait(MINUTE).on({ kind: "beat" });
      rig.answer("claim", HELD, 0);
      if (rig.timesOf("read").at(-1) === rig.now) rig.answer("read", mine(7n));
    }
    const words = () =>
      rig.since().filter((what) => what.startsWith("told") || what.startsWith("line"));
    expect(words()).toEqual(["told silent", "line answer"]);
    rig.answer("receipt", DONE);
    expect(words()).toEqual(["told answers", "line answer moves"]);
  });

  test("a role that comes back after a loss is not silent for a pause from before it", () => {
    const rig = new Rig().holds(1).word("m1", "handled");
    rig.on({ kind: "push", epoch: 7n });
    for (const verb of ["receipt", "catchup"] as const) {
      rig.answer(verb, { result: "unavailable", retry_after_ms: 20 * MINUTE });
    }
    rig.wait(SECOND).on({ kind: "up" }).answer("claim", refused("s2"));
    expect(rig.since()).toContain("told lost");
    rig
      .wait(10 * MINUTE)
      .on({ kind: "want" })
      .answer("claim", { ...HELD, holder_epoch: 9n });
    expect(rig.since().filter((what) => what.startsWith("told"))).toEqual(["told held"]);
    expect(rig.wait(2 * MINUTE).since()).toEqual(["told silent", "line pause"]);
  });

  test("A2: hours of unavailable cost no role, and the host hears it once", () => {
    const rig = new Rig().holds(1).word("m1", "handled");
    for (let i = 0; i < 180; i += 1) rig.answer("receipt", NO_ANSWER).wait(MINUTE);
    const seen = rig.since();
    expect(seen.filter((what) => !what.startsWith("receipt"))).toEqual([
      "told silent",
      "line pause",
    ]);
    expect(rig.answer("receipt", DONE).since()).toEqual(["told answers", "line pause moves"]);
    expect(epochOf(rig.role.lease)).toBe(7n);
  });
});

describe("a wait that the service named", () => {
  test("P4: a lost connection does not shorten it", () => {
    const rig = new Rig().start().answer("claim", NO_ANSWER);
    rig
      .wait(10 * SECOND)
      .on({ kind: "down" })
      .wait(2 * SECOND)
      .on({ kind: "up" });
    expect(rig.since()).toContain("read");
    rig.answer("read", { result: "no_lease" });
    expect(rig.wait(47 * SECOND).since()).toEqual([]);
    expect(rig.wait(SECOND).since()).toEqual(["claim soft"]);
  });

  test("P10: new rights do not shorten it, and the claim beside it goes", () => {
    const rig = new Rig().start().answer("claim", HELD).answer("catchup", NO_ANSWER);
    rig.wait(10 * SECOND);
    rig.since();
    expect(rig.on({ kind: "rights" }).answer("claim", HELD).since()).toEqual(["claim soft"]);
    expect(rig.wait(49 * SECOND).since()).toEqual([]);
    expect(rig.wait(SECOND).since()).toEqual(["catchup 7 after 0"]);
  });

  test("nor does a loss of the role and a new claim, nor a push", () => {
    const rig = new Rig().holds(1).word("m1", "handled");
    rig.on({ kind: "push", epoch: 7n }).answer("catchup", NO_ANSWER);
    rig.answer("receipt", { result: "claim_again" }).answer("claim", { ...HELD, holder_epoch: 8n });
    rig.on({ kind: "push", epoch: 8n });
    expect(rig.since()).toEqual([
      "receipt 7 m1",
      "catchup 7 after 0",
      "claim soft",
      "receipt 8 m1",
    ]);
    rig.answer("receipt", DONE);
    expect(rig.wait(MINUTE).since()).toEqual(["catchup 8 after 0"]);
  });

  test("one under a second counts as one second", () => {
    const rig = new Rig().start().answer("claim", { result: "unavailable", retry_after_ms: 1 });
    rig.wait(999);
    expect(rig.timesOf("claim")).toEqual([0]);
    expect(rig.wait(1).timesOf("claim")).toEqual([0, SECOND]);
  });
});

describe("a lost connection", () => {
  test("P3: each open call goes again at once, one time, and the read from the start", () => {
    const rig = new Rig().holds(1, 2);
    rig.word("m1", "handled").word("m2", "handled").on({ kind: "push", epoch: 7n });
    rig.on({ kind: "beat" }).since();
    rig.wait(16 * SECOND).since();
    rig.on({ kind: "down" }).wait(2 * SECOND);
    expect(rig.since()).toEqual([]);
    expect(rig.on({ kind: "up" }).since().sort()).toEqual([
      "catchup 7 after 0",
      "read",
      "receipt 7 m1",
      "receipt 7 m2",
    ]);
    rig.answer("read", mine(7n));
    expect(rig.since()).toEqual(["claim soft"]);
    expect(rig.wait(4 * SECOND).since()).toEqual([]);
  });

  test("P6: the rest of a page is dropped, and a refused claim says who has the role", () => {
    const seqs = Array.from({ length: 20 }, (_, i) => i + 1);
    const rig = new Rig().holds(...seqs).on({ kind: "down" });
    rig.word("m1", "handled").word("m2", "handled").on({ kind: "up" });
    rig.answer("claim", refused("s2"));
    expect(rig.since()).toEqual([
      "claim soft",
      "catchup 7 after 0",
      "receipt 7 m1",
      "receipt 7 m2",
      "told lost",
    ]);
    expect(rig.word("m3", "handled").wait(MINUTE).since()).toEqual([]);
  });

  test("P5: the two minutes without one begin anew once the host lets the role go and wants it again", () => {
    const rig = new Rig()
      .holds()
      .on({ kind: "down" })
      .wait(65 * SECOND);
    rig.on({ kind: "let-go", mode: "release" }).on({ kind: "want" });
    expect(rig.wait(2 * MINUTE - 1).since()).toEqual(["told held"]);
    expect(rig.wait(1).since()).toEqual(["told silent", "line answer"]);
  });

  test("P5: the end of the rights is no answer, and the time without them is no silence", () => {
    const told = new Rig()
      .holds()
      .on({ kind: "who", ask: 1 })
      .wait(3 * MINUTE);
    expect(told.since()).toContain("told silent");
    expect(told.on({ kind: "no-rights" }).wait(MINUTE).since()).toEqual([]);
    const lease = { result: "lease", holder: HOLDER, holder_epoch: 7n } as const;
    expect(told.on({ kind: "rights" }).since()).not.toContain("told answers");
    told.answer("read", lease).answer("catchup", page([]));
    expect(told.since()).toContain("told answers");
    const quiet = new Rig().holds().on({ kind: "who", ask: 1 }).wait(MINUTE);
    quiet
      .on({ kind: "no-rights" })
      .wait(5 * MINUTE)
      .on({ kind: "rights" })
      .wait(SECOND);
    expect(quiet.since()).not.toContain("told silent");
  });

  test("rule 8: the host hears of the loss after 5 seconds, also without a connection", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    expect(rig.on({ kind: "down" }).since()).toEqual(["receipt 7 m1", "read"]);
    expect(rig.wait(4_999).since()).toEqual([]);
    expect(rig.wait(1).since()).toEqual(["told lost"]);
  });
});

describe("a new hold", () => {
  test("a receipt that is open under the old epoch goes again at once, and its old answer ends nothing", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .wait(16 * SECOND)
      .on({ kind: "beat" });
    rig.answer("read", { result: "no_lease" });
    rig.since();
    rig.answer("claim", { ...HELD, holder_epoch: 8n });
    expect(rig.since()).toEqual(["catchup 8 after 0", "receipt 8 m1"]);
    rig.answer("receipt", { result: "superseded" }, 1);
    expect([rig.since(), epochOf(rig.role.lease)]).toEqual([[], 8n]);
  });

  test("after a loss neither the read nor a receipt goes before the pause that was named for it", () => {
    const rig = new Rig().holds(1, 2).word("m1", "handled").word("m2", "handled");
    rig.answer("receipt", NO_ANSWER, 1).on({ kind: "push", epoch: 7n });
    rig.answer("catchup", { ...NO_ANSWER, retry_after_ms: 20 * SECOND });
    rig.answer("receipt", { result: "superseded" }).answer("read", { result: "no_lease" });
    rig
      .wait(10 * SECOND)
      .on({ kind: "want" })
      .answer("claim", { ...HELD, holder_epoch: 8n });
    expect(rig.since().slice(-2)).toEqual(["told held", "receipt 8 m2"]);
    rig.answer("receipt", DONE);
    expect(rig.wait(9 * SECOND).since()).toEqual([]);
    expect(rig.wait(SECOND).since()).toEqual(["catchup 8 after 0"]);
    expect(rig.answer("catchup", page([1])).since()).toEqual([]);
    expect(rig.wait(39 * SECOND).since()).toEqual([]);
    expect(rig.wait(SECOND).since()).toEqual(["receipt 8 m1"]);
  });

  test("a lost role is not silent for the calls that it had open", () => {
    const rig = new Rig().holds(1, 2).word("m1", "handled").word("m2", "handled");
    rig.answer("receipt", NO_ANSWER, 1);
    rig.on({ kind: "push", epoch: 7n }).answer("catchup", NO_ANSWER);
    rig.answer("receipt", { result: "superseded" }).answer("read", { result: "no_lease" });
    rig.since();
    expect(rig.wait(10 * MINUTE).since()).toEqual([]);
  });
});

describe("answers that end a hold", () => {
  test("C4: three claim_again lead to one claim, then to the receipts under the new epoch", () => {
    const rig = new Rig().holds(1, 2, 3);
    for (const name of ["m1", "m2", "m3"]) rig.word(name, "handled");
    rig.since();
    for (const back of [2, 1, 0]) rig.answer("receipt", { result: "claim_again" }, back);
    expect(rig.since()).toEqual(["claim soft"]);
    expect(rig.answer("claim", { ...HELD, holder_epoch: 8n }).since()).toEqual([
      "catchup 8 after 0",
      "receipt 8 m1",
      "receipt 8 m2",
      "receipt 8 m3",
    ]);
  });

  test("C4: refused, the three are dropped", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "claim_again" });
    rig.since();
    rig.answer("claim", refused("s2")).wait(MINUTE);
    expect(rig.since()).toEqual(["told lost"]);
  });

  test("while the lease is gone nothing is given or read, and the open read counts no more", () => {
    const rig = new Rig().holds(...Array.from({ length: 17 }, (_, i) => i + 1));
    rig.word("m1", "handled").word("m2", "handled").on({ kind: "push", epoch: 7n });
    rig.since();
    rig.answer("receipt", { result: "claim_again" }).word("m3", "handled");
    rig.answer("catchup", page([30]));
    expect(rig.since()).toEqual(["claim soft"]);
  });

  test("C5: superseded ends all, also a receipt for what the host then finishes", () => {
    const rig = new Rig()
      .holds(1, 2)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig
      .answer("read", { result: "lease", holder: holder("s2"), holder_epoch: 9n })
      .word("m2", "handled");
    expect(rig.wait(MINUTE).since()).toEqual(["receipt 7 m1", "read", "told lost"]);
  });

  test("superseded for a read of the epoch before the present one ends nothing", () => {
    const rig = new Rig().holds().on({ kind: "down" }).on({ kind: "up" });
    expect(rig.since()).toEqual(["claim soft", "catchup 7 after 0"]);
    rig.on({ kind: "let-go", mode: "release" }).answer("claim", { ...HELD, holder_epoch: 8n });
    rig.answer("catchup", { result: "superseded" });
    expect(rig.wait(SECOND).since()).toEqual(["release 8"]);
    rig.on({ kind: "want" }).answer("release", DONE);
    expect(rig.wait(SECOND).since()).toEqual(["claim soft"]);
  });

  test("C6: another process of the session makes the role pending", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig.answer("read", { result: "lease", holder: holder("s1", "p2"), holder_epoch: 9n });
    expect(rig.since()).toEqual(["receipt 7 m1", "read", "told pending"]);
  });

  test("A1: not_allowed releases the role, without a receipt first", () => {
    const rig = new Rig().holds(1).on({ kind: "push", epoch: 7n }).word("m1", "handled");
    rig.since();
    rig.answer("catchup", { result: "not_allowed" });
    expect(rig.since()).toEqual(["told not-allowed", "release 7"]);
    expect(rig.answer("release", DONE).since()).toEqual(["read"]);
  });

  test("A1: a refused role that a read names goes at once, though the host has a call open", () => {
    const rig = new Rig()
      .holds(1)
      .on({ kind: "who", ask: 1 })
      .answer("read", { result: "no_lease" });
    rig.answer("claim", { result: "refused", reason: "not_allowed" });
    rig.on({ kind: "let-go", mode: "release" }).since();
    expect(rig.answer("read", mine(8n)).since()).toEqual(["release 8"]);
  });

  test("A1: so does one that the host hands back after the refusal, with a receipt still owed", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "claim_again" });
    rig.answer("claim", { result: "refused", reason: "not_allowed" });
    rig.on({ kind: "let-go", mode: "hand_back" }).since();
    expect(rig.answer("read", mine(8n)).since()).toEqual(["hand_back 8"]);
  });

  test("A1: a look that is not allowed keeps the hand-back, also for the release that goes again", () => {
    const rig = new Rig().holds().on({ kind: "who", ask: 1 });
    rig.on({ kind: "let-go", mode: "hand_back" }).since();
    rig.answer("read", { result: "not_allowed" }).on({ kind: "want" });
    expect(
      rig
        .wait(6 * SECOND)
        .since()
        .filter((text) => /^(release|hand_back)/.test(text))
    ).toEqual(["hand_back 7", "hand_back 7"]);
  });

  for (const kind of ["rights", "take"] as const) {
    test(`rule 12: a read that is told to wait does not hold back the claim after ${kind}`, () => {
      const rig = new Rig().holds().on({ kind: "who", ask: 1 }).answer("read", NO_ANSWER);
      rig.since();
      rig.on(kind === "take" ? { kind, seen: 9n } : { kind });
      expect(rig.since()).toContain(`claim ${kind === "take" ? "hard" : "soft"}`);
      rig.answer("claim", HELD).since();
      expect(
        rig
          .on({ kind: "who", ask: 2 })
          .wait(MINUTE - 1)
          .since()
      ).not.toContain("read");
    });
  }

  test("a role is let go at once, though an ordinary look for a late claim is open", () => {
    const rig = new Rig().start().answer("claim", refused("s2")).on({ kind: "beat" });
    expect(rig.since()).toContain("read");
    rig.on({ kind: "let-go", mode: "release" });
    expect(rig.role.hasLetGo).toBe(rig.role.letsGo);
  });

  test("A1: a refused role is let go only once the read that follows has named no epoch of it", () => {
    const rig = new Rig().start().on({ kind: "rights" }).on({ kind: "let-go", mode: "release" });
    rig.since();
    rig.answer("claim", { result: "refused", reason: "not_allowed" });
    expect(rig.since()).toEqual(["read"]);
    expect(rig.role.hasLetGo).toBeLessThan(rig.role.letsGo);
    expect(rig.answer("read", mine(8n)).since()).toEqual(["release 8"]);
    expect(rig.role.hasLetGo).toBeLessThan(rig.role.letsGo);
    rig.answer("release", DONE);
    expect(rig.role.hasLetGo).toBe(rig.role.letsGo);
  });

  test("a question of the host is asked again once a claim has passed its read", () => {
    const rig = new Rig().holds().on({ kind: "who", ask: 1 });
    rig.answer("read", { ...NO_ANSWER, retry_after_ms: SECOND }).on({ kind: "take", seen: 9n });
    expect(rig.since()).toEqual(["read", "claim hard"]);
    rig.answer("claim", HELD).since();
    expect(rig.wait(SECOND).since()).toEqual(["read"]);
    expect(rig.answer("read", mine(7n)).since()).toEqual(["holder lease"]);
  });

  test("rule 8: new rights claim no role that is lost, while its read is told to wait", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig.answer("read", NO_ANSWER).since();
    expect(rig.on({ kind: "rights" }).since()).toEqual([]);
    expect(rig.wait(5 * SECOND).since()).toEqual(["told lost"]);
    expect(rig.on({ kind: "want" }).since()).toEqual(["claim soft"]);
  });

  test("rule 8: the read after a superseded does not wait out a pause of the claim by force", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "take", seen: 7n });
    rig.answer("claim", NO_ANSWER).since();
    expect(rig.answer("receipt", { result: "superseded" }).since()).toEqual(["read"]);
  });

  test("a claim that comes due while a read is told to wait goes in its time", () => {
    const rig = new Rig().start();
    rig.answer("claim", { ...refused("s1"), holder: holder("s1", "p0") }).wait(SECOND);
    rig.on({ kind: "who", ask: 1 }).answer("read", NO_ANSWER).since();
    expect(rig.wait(4 * SECOND).since()).toEqual(["claim soft"]);
  });

  test("rule 15: a claim that was told to wait can still have won, so the end asks until it is settled", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig.answer("read", { result: "no_lease" }).on({ kind: "want" }).answer("claim", NO_ANSWER);
    rig
      .on({ kind: "let-go", mode: "release" })
      .on({ kind: "end" })
      .wait(9 * SECOND);
    expect(isMailClear(rig.role)).toBe(false);
    rig.answer("read", { result: "no_lease" }).wait(SECOND).answer("read", { result: "no_lease" });
    expect(isMailClear(rig.role)).toBe(true);
  });

  test("a claim that waits for a named pause does not go once a page said not_allowed", () => {
    const rig = new Rig().holds().on({ kind: "rights" }).answer("claim", NO_ANSWER);
    rig.since();
    rig.answer("catchup", { result: "not_allowed" });
    expect(rig.since()).toEqual(["told not-allowed", "release 7"]);
    expect(rig.answer("release", DONE).since()).toEqual(["read"]);
    expect(rig.answer("read", { result: "not_allowed" }).wait(MINUTE).since()).toEqual([]);
  });

  test("A9: while the rights deny the role, a crashed process that holds it leads to reads alone", () => {
    const crashed = { result: "lease", holder: holder("s1", "p0"), holder_epoch: 3n } as const;
    const rig = new Rig().start().answer("claim", { result: "refused", reason: "not_allowed" });
    rig.answer("read", crashed).wait(MINUTE).on({ kind: "beat" }).answer("read", crashed);
    expect(rig.wait(MINUTE).since()).toEqual(["claim soft", "told not-allowed", "read", "read"]);
  });

  test("A6: an answer for older rights changes nothing", () => {
    const rig = new Rig().holds().on({ kind: "rights" }).on({ kind: "rights" });
    rig.answer("claim", { result: "refused", reason: "not_allowed" }, 1);
    expect(epochOf(rig.role.lease)).toBe(7n);
    expect(rig.since().filter((what) => what.startsWith("told"))).toEqual([]);
  });
});

describe("a gap that the host puts off", () => {
  for (const [what, kind] of [
    ["the connection is lost", "down"],
    ["the rights end", "no-rights"],
  ] as const) {
    test(`rule 9: comes again only by the read after ${what}`, () => {
      const rig = new Rig()
        .start()
        .answer("claim", HELD)
        .answer("catchup", page([], false, 0, 5));
      rig.word("gap 5", "not-now").on({ kind }).since();
      expect(rig.wait(MINUTE).since()).toEqual([]);
      rig.on({ kind: "up" }).answer("claim", HELD);
      expect(rig.wait(SECOND).since()).toEqual(["claim soft", "catchup 7 after 0"]);
      expect(rig.answer("catchup", page([1])).since()).toEqual(["give gap 5", "give m1"]);
    });
  }
});

test("K15: after the word lost no message comes again before held, though a claim by force is out", () => {
  const rig = new Rig().holds(1).on({ kind: "take", seen: 9n }).word("m1", "not-now");
  rig.on({ kind: "push", epoch: 7n }).answer("catchup", { result: "superseded" }).since();
  expect(rig.wait(5 * SECOND).since()).toContain("told lost");
  expect(
    rig
      .wait(MINUTE)
      .since()
      .filter((what) => what.startsWith("give"))
  ).toEqual([]);
});

test("E3: a receipt that goes again in the moment of the release goes before it", () => {
  const rig = new Rig().holds(1).on({ kind: "let-go", mode: "release" }).on({ kind: "down" });
  rig
    .word("m1", "handled")
    .wait(MINUTE / 2)
    .on({ kind: "up" })
    .since();
  expect(
    rig
      .wait(5 * SECOND)
      .since()
      .slice(0, 2)
  ).toEqual(["receipt 7 m1", "release 7"]);
});

test("E3: on a new connection the release waits for the receipts, though its 10 seconds are over", () => {
  const rig = new Rig().holds(1).on({ kind: "let-go", mode: "release" }).on({ kind: "down" });
  rig
    .word("m1", "handled")
    .wait(MINUTE / 2)
    .since();
  expect(rig.on({ kind: "up" }).since()).toContain("receipt 7 m1");
  expect(rig.wait(5 * SECOND - 1).timesOf("release")).toEqual([]);
  expect(rig.answer("receipt", DONE).since()).toContain("release 7");
});

describe("the lease, one rule at a time", () => {
  const MINE = (epoch: bigint, isHandedBack = false) =>
    ({
      result: "lease",
      holder: { ...holder("s1", "p1"), handed_back: isHandedBack },
      holder_epoch: epoch,
    }) as const;
  const twoClaims = () => new Rig().start().wait(5 * SECOND);

  test("K5: a late answer for the same epoch sends no second release", () => {
    const rig = twoClaims().answer("claim", HELD, 1).answer("catchup", page([]));
    rig.on({ kind: "let-go", mode: "release" }).wait(5 * SECOND);
    expect(rig.since()).toContain("release 7");
    expect(rig.answer("claim", HELD).since()).toEqual([]);
  });

  test("K5: the answer to a claim from before the release does not say that the role is held", () => {
    const rig = twoClaims().answer("claim", HELD).answer("catchup", page([]));
    rig.on({ kind: "let-go", mode: "release" }).answer("release", NO_ANSWER).on({ kind: "want" });
    expect(rig.since()).toContain("claim soft");
    expect(rig.answer("claim", HELD, 2).since()).not.toContain("told held");
    expect(rig.answer("claim", HELD).since()).toContain("told held");
  });

  test("rule 8: a superseded after the host let the role go starts no word for the next wish", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "let-go", mode: "release" });
    rig.answer("receipt", { result: "superseded" }).on({ kind: "want" });
    expect(rig.wait(5 * SECOND).since()).not.toContain("told lost");
    expect(rig.answer("claim", refused("s2")).since()).toContain("told lost");
  });

  test("rule 8: nor does one in a time without rights, once they are back", () => {
    const rig = new Rig().holds(1).word("m1", "handled");
    rig.on({ kind: "rights" }).answer("claim", { result: "refused", reason: "not_allowed" });
    rig.answer("catchup", { result: "superseded" }).on({ kind: "rights" }).since();
    expect(rig.wait(5 * SECOND).since()).not.toContain("told lost");
  });

  test("rule 8: an epoch that ended by a refusal does not hold again by a late answer", () => {
    const rig = new Rig()
      .holds()
      .on({ kind: "up" })
      .wait(5 * SECOND);
    expect(rig.answer("claim", refused("s2")).since()).toContain("told lost");
    expect(rig.answer("claim", HELD, 1).since()).toEqual([]);
  });

  test("C4: an old refusal says nothing after a newer read that found nobody", () => {
    const rig = twoClaims().answer("claim", refused("s2")).on({ kind: "want" });
    rig
      .on({ kind: "who", ask: 1 })
      .wait(5 * SECOND)
      .answer("read", { result: "no_lease" })
      .since();
    expect(rig.answer("claim", refused("s5"), 3).since()).toEqual([]);
  });

  test("rule 8: 5 seconds after a superseded a read waits for the open claim again", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig
      .answer("read", { ...NO_ANSWER, retry_after_ms: 20 * SECOND })
      .wait(5 * SECOND)
      .since();
    rig.wait(14 * SECOND).on({ kind: "want" });
    expect(rig.since()).toContain("claim soft");
    expect(rig.wait(SECOND).since()).toEqual([]);
    expect(rig.wait(4 * SECOND).since()).toContain("read");
  });

  test("rule 11: a held role is looked at with every heartbeat, also after the 12 minutes", () => {
    const rig = new Rig().holds();
    for (let beat = 0; beat < 12; beat += 1) {
      rig.wait(90 * SECOND).on({ kind: "beat" });
      expect(rig.since()).toContain("read");
      rig.answer("read", MINE(7n));
    }
  });

  test("K18: a hand-back that a read shows as done does not go again", () => {
    const rig = new Rig().holds().on({ kind: "let-go", mode: "hand_back" });
    rig
      .on({ kind: "who", ask: 1 })
      .wait(5 * SECOND)
      .wait(5 * SECOND);
    rig.answer("read", MINE(7n, true)).since();
    expect(rig.wait(MINUTE).since()).toEqual([]);
  });

  test("section 2: a role that another session has handed back is lost to that session", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig.answer("read", { ...MINE(8n), holder: { ...holder("s2"), handed_back: true } });
    expect(rig.since()).toContain("told lost");
  });

  test("section 2: a host that asks again for a role that another session has handed back hears again that it is pending", () => {
    const holdsStill = { ...refused("s2"), holder: { ...holder("s2"), handed_back: true } };
    const rig = new Rig().start().answer("claim", holdsStill);
    expect(rig.since()).toContain("told pending");
    rig.on({ kind: "want" }).wait(5 * SECOND);
    expect(rig.answer("claim", holdsStill).since()).toContain("told pending");
  });

  test("K4: a read from before a claim by force does not end that wish", () => {
    const rig = new Rig().holds().on({ kind: "beat" }).on({ kind: "take" });
    expect(rig.since()).toEqual(["read"]);
    expect(rig.answer("read", MINE(7n)).since()).toEqual(["read"]);
    expect(rig.answer("read", MINE(7n)).since()).toEqual(["told held", "claim soft"]);
  });

  test("A3: a claim by force that won unheard is followed by a soft one on the new connection", () => {
    const rig = new Rig().holds().on({ kind: "take" }).on({ kind: "down" }).on({ kind: "up" });
    expect(rig.since()).toContain("read");
    expect(rig.answer("read", MINE(8n)).since()).toContain("claim soft");
  });

  test("A3: a pending role is claimed at once under new rights", () => {
    const rig = new Rig().start().answer("claim", refused("s1", "p0")).wait(SECOND);
    rig.since();
    expect(rig.on({ kind: "rights" }).since()).toEqual(["claim soft"]);
  });

  test("K2: a pending role is claimed again after 5 seconds, also where the host has named it twice", () => {
    const pending = refused("s1", "p0");
    const rig = new Rig().start().on({ kind: "want", previous: "s0" }).answer("claim", pending);
    expect(rig.answer("claim", pending).since()).toContain("told pending");
    expect(rig.wait(5 * SECOND - 1).since()).toEqual([]);
    expect(rig.wait(1).since()).toEqual(["claim soft"]);
  });

  test("K10: the first loss after a start is claimed at once", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "claim_again" });
    expect(rig.since()).toContain("claim soft");
  });

  test("A1: rights that come back while the release is out bring no held before a claim's answer", () => {
    const rig = new Rig().holds().on({ kind: "rights" });
    rig.answer("claim", { result: "refused", reason: "not_allowed" });
    expect(rig.since()).toContain("release 7");
    rig.on({ kind: "rights" });
    expect(rig.since()).not.toContain("told held");
    expect(rig.answer("release", DONE).since()).toEqual(["claim soft"]);
    expect(rig.answer("claim", { ...HELD, holder_epoch: 8n }).since()).toContain("told held");
  });

  test("A1: a refused role whose receipt has no answer is not silent", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "rights" });
    rig.answer("catchup", { result: "not_allowed" });
    rig.answer("claim", { result: "refused", reason: "not_allowed" });
    for (const verb of ["receipt", "release"] as const) rig.answer(verb, { result: "claim_again" });
    rig.answer("read", { result: "not_allowed" });
    expect(rig.since()).toContain("told not-allowed");
    for (let beat = 0; beat < 3; beat += 1) {
      rig
        .wait(90 * SECOND)
        .on({ kind: "beat" })
        .answer("read", { result: "not_allowed" });
    }
    expect(rig.since()).not.toContain("told silent");
  });

  test("rule 2: the answer to an older claim leaves the wait of the newer one", () => {
    const rig = new Rig()
      .start()
      .wait(SECOND)
      .on({ kind: "want" })
      .wait(20 * SECOND);
    const count = rig.timesOf("claim").length;
    rig.answer("claim", refused("s2"), count - 1);
    const next = rig.wait(MINUTE).timesOf("claim")[count] ?? 0;
    expect(next).toBeGreaterThanOrEqual(35 * SECOND);
  });
});

describe("G4: a gap that the host answers with never", () => {
  const NEVER = "never" as const;
  const withGap = () =>
    new Rig()
      .start()
      .answer("claim", HELD)
      .answer("catchup", page([], false, 0, 5));

  test("is an error at once, until the host has saved it", () => {
    const rig = withGap();
    rig.since();
    expect(rig.word("gap 5", NEVER).since()).toEqual(["line refused-gap"]);
    expect(
      rig
        .wait(5 * SECOND)
        .word("gap 5", "handled")
        .since()
    ).toEqual(["give gap 5", "line refused-gap moves"]);
  });

  test("is an error of its own, also where the host was waited for before", () => {
    const rig = withGap();
    expect(rig.wait(3 * MINUTE).since()).toContain("line host");
    expect(rig.word("gap 5", NEVER).since()).toContain("line refused-gap");
  });
});

test("P14: a role that was let go and is not held is not silent while no connection stands", () => {
  const rig = new Rig().holds().on({ kind: "let-go", mode: "release" }).answer("release", DONE);
  expect(
    rig
      .on({ kind: "down" })
      .wait(10 * MINUTE)
      .since()
  ).not.toContain("told silent");
});

test("rule 11: a heartbeat comes right after a slow look, the connection breaks, and the role is not silent", () => {
  const rig = new Rig().holds().on({ kind: "let-go", mode: "release" }).answer("release", DONE);
  const beat = () => rig.on({ kind: "beat" });
  rig.wait(13 * MINUTE);
  beat().answer("read", { result: "lease", holder: null, holder_epoch: 7n });
  rig.wait(5 * MINUTE).since();
  expect(beat().since()).toEqual(["read"]);
  beat().on({ kind: "down" });
  expect(rig.wait(10 * MINUTE).since()).toEqual([]);
  expect(rig.on({ kind: "up" }).since()).toEqual(["read"]);
});

test("K9: a look goes with the heartbeat of each new connection, but where a claim goes", () => {
  const rig = new Rig().holds().on({ kind: "let-go", mode: "release" }).answer("release", DONE);
  for (let i = 0; i < 9; i += 1) {
    rig.wait(80 * SECOND).since();
    expect(rig.on({ kind: "down" }).on({ kind: "up" }).since()).toEqual(["read"]);
    rig.answer("read", { result: "no_lease" });
  }
  expect(new Rig().holds().on({ kind: "down" }).on({ kind: "up" }).since()).toEqual([
    "claim soft",
    "catchup 7 after 0",
  ]);
});

test("rule 9: a message from before one that is put off after a cut comes before the read has its answer", () => {
  const later = Array.from({ length: 16 }, (_, i) => i + 2);
  const rig = new Rig().holds(...later).on({ kind: "rights" });
  rig.answer("claim", HELD).answer("catchup", page([1, ...later]));
  rig.word("m17", "not-now").answer("catchup", NO_ANSWER).since();
  expect(rig.wait(5 * SECOND).since()).toEqual(["give m1"]);
});

describe("a host that stands still", () => {
  test("H1: one line after two minutes, and the messages behind it go on", () => {
    const rig = new Rig().holds(1, 2).wait(SECOND).word("m2", "handled").answer("receipt", DONE);
    expect(rig.wait(10 * MINUTE).since()).toEqual(["receipt 7 m2", "line host"]);
    expect(rig.word("m1", "handled").since()).toEqual(["receipt 7 m1", "line host moves"]);
  });

  test("H1: so does a call that is still open once the role is gone", () => {
    for (const isLate of [false, true]) {
      const rig = new Rig().holds(1).wait(isLate ? 3 * MINUTE : 0);
      rig.on({ kind: "let-go", mode: "release" }).wait(10 * SECOND);
      rig.answer("release", DONE).wait(10 * MINUTE);
      expect(rig.since().filter((what) => what.startsWith("line"))).toEqual(["line host"]);
      expect(rig.word("m1", "handled").since()).toEqual(["line host moves"]);
    }
  });

  test("H2: an hour of not now is one line, and one when it moves", () => {
    const rig = new Rig().holds(1);
    const putsOff = (times: number) => {
      for (let i = 0; i < times; i += 1) rig.word("m1", "not-now").wait(5 * SECOND);
      return rig.since();
    };
    const seen = putsOff(24);
    expect(seen).toContain("line host");
    seen.push(...putsOff(676));
    expect(seen.filter((what) => what.startsWith("line"))).toEqual(["line host"]);
    expect(seen.filter((what) => what.startsWith("give"))).toHaveLength(700);
    expect(rig.word("m1", "handled").since()).toEqual(["receipt 7 m1", "line host moves"]);
  });

  test("H2: a new connection each 50 seconds does not hide it", () => {
    const rig = new Rig().holds(1);
    let turn = 0;
    const linesBy = (until: number) => {
      while (rig.now < until) {
        turn += 1;
        rig.word("m1", "not-now").wait(5 * SECOND);
        if (turn % 10 !== 0) continue;
        rig.on({ kind: "down" }).on({ kind: "up" });
        rig.answer("claim", HELD).answer("catchup", page([1]));
        rig.wait(5 * SECOND);
      }
      return rig.since().filter((what) => what.startsWith("line"));
    };
    expect(linesBy(2 * MINUTE)).toEqual(["line host"]);
    expect(linesBy(3 * MINUTE)).toEqual([]);
  });

  test("H2: a call that throws is told once, until the message is through", () => {
    const fails = (rig: Rig, name: string) =>
      rig.on({ kind: "failure", call: rig.callOf(name), error: name }).wait(5 * SECOND);
    const rig = new Rig().holds(1);
    for (let i = 0; i < 20; i += 1) fails(rig, "m1");
    const seen = rig.since();
    expect(seen.filter((what) => what.startsWith("failed"))).toEqual(["failed m1"]);
    expect(seen.filter((what) => what.startsWith("give"))).toHaveLength(20);
    rig.word("m1", "handled").answer("receipt", DONE).on({ kind: "push", epoch: 7n });
    rig.answer("catchup", page([2])).since();
    expect(fails(rig, "m2").since()).toEqual(["failed m2", "give m2"]);
    const both = new Rig().holds(1, 2).on({ kind: "down" });
    for (const name of ["m1", "m2"]) {
      both.on({ kind: "failure", call: both.callOf(name), error: name });
    }
    expect(both.since()).toEqual(["failed m1", "failed m2"]);
  });
});

describe("a role that the host lets go", () => {
  const letGo = (rig: Rig) => rig.on({ kind: "let-go", mode: "release" });

  test("E3: it waits for the open calls and their receipts, and starts nothing", () => {
    const rig = new Rig().holds(1, 2, 3).word("m1", "handled").on({ kind: "push", epoch: 7n });
    rig.since();
    letGo(rig)
      .answer("catchup", page([4]))
      .word("m2", "handled")
      .word("m3", "not-now");
    expect(rig.since()).toEqual(["receipt 7 m2"]);
    rig.answer("receipt", DONE, 1);
    expect(rig.since()).toEqual([]);
    rig.answer("receipt", DONE);
    expect(rig.since()).toEqual(["release 7"]);
    expect(rig.answer("release", DONE).wait(MINUTE).since()).toEqual([]);
  });

  test("E3: nothing is given again while the release has no answer, and an open read counts no more", () => {
    const rig = new Rig(({ seq }) => (seq === 4n ? { never: { kind: "malformed" } } : KNOWN));
    rig.holds(1, 2).on({ kind: "push", epoch: 7n }).word("m1", "handled").since();
    letGo(rig)
      .word("m2", "not-now")
      .answer("catchup", page([4]));
    expect(rig.wait(12 * SECOND).since()).toEqual(["receipt 7 m1", "release 7"]);
  });

  test("E3: after 10 seconds it is released all the same", () => {
    const rig = letGo(new Rig().holds(1));
    expect(rig.wait(9_999).since()).toEqual([]);
    expect(rig.wait(1).since()).toEqual(["release 7"]);
    expect(rig.answer("release", DONE).word("m1", "handled").wait(MINUTE).since()).toEqual([]);
  });

  test("E3: the receipts go first also after a release, a wish and a release without a connection", () => {
    const rig = new Rig().holds(1, 2).on({ kind: "down" });
    rig.word("m1", "handled").word("m2", "handled");
    letGo(rig).on({ kind: "want" });
    letGo(rig).since();
    rig.on({ kind: "up" });
    expect(rig.since()).toEqual(["receipt 7 m1", "receipt 7 m2"]);
    rig.answer("receipt", DONE, 1).answer("receipt", DONE);
    expect(rig.since()).toEqual(["release 7"]);
  });

  test("E3: a receipt waits for the claim that follows a lost lease, and goes under its epoch", () => {
    const rig = new Rig()
      .holds(1)
      .on({ kind: "who", ask: 1 })
      .answer("read", { result: "no_lease" });
    rig.word("m1", "handled").since();
    expect(letGo(rig).since()).toEqual([]);
    expect(rig.answer("claim", { ...HELD, holder_epoch: 8n }).since()).toEqual(["receipt 8 m1"]);
    expect(rig.answer("receipt", DONE).since()).toEqual(["release 8"]);
  });

  test("E3: past a lost lease it looks for what an unanswered claim has won, and waits for the host", () => {
    const won = { result: "lease", holder: HOLDER, holder_epoch: 8n } as const;
    for (const isAskedAgain of [true, false]) {
      const rig = new Rig()
        .holds(1)
        .on({ kind: "who", ask: 1 })
        .answer("read", { result: "no_lease" });
      if (isAskedAgain) rig.on({ kind: "who", ask: 2 });
      rig.since();
      letGo(rig);
      expect(rig.wait(5 * SECOND).since()).toContain("read");
      expect(rig.answer("read", won).wait(SECOND).since()).not.toContain("release 8");
      expect(rig.word("m1", "handled").since()).toEqual(["receipt 8 m1"]);
      expect(rig.answer("receipt", DONE).since()).toEqual(["release 8"]);
    }
  });

  test("E3: it releases the epoch that a read has named, though the claim for it is told to wait", () => {
    const rig = new Rig().holds(1).on({ kind: "who", ask: 1 });
    rig.on({ kind: "who", ask: 2 }).answer("read", { result: "no_lease" });
    rig.answer("read", { result: "lease", holder: HOLDER, holder_epoch: 8n });
    rig.answer("claim", { result: "unavailable", retry_after_ms: MINUTE }).since();
    expect(letGo(rig).since()).toEqual([]);
    expect(rig.word("m1", "handled").since()).toEqual(["receipt 8 m1"]);
    expect(rig.answer("receipt", DONE).since()).toEqual(["release 8"]);
  });

  test("E3: once a lease is lost, another answer that says so takes no receipt from the release", () => {
    for (const result of ["claim_again", "superseded"] as const) {
      const rig = new Rig().holds(1, 2).word("m1", "handled").word("m2", "handled");
      rig.answer("receipt", { result: "claim_again" }, 1);
      letGo(rig).answer("receipt", { result }).since();
      rig.answer("claim", { ...HELD, holder_epoch: 8n });
      expect(rig.since()).toEqual(["receipt 8 m1", "receipt 8 m2"]);
      rig.answer("receipt", DONE, 1).answer("receipt", DONE);
      expect(rig.since()).toEqual(["release 8"]);
    }
  });

  test("E3: the read that a release needs does not wait out a pause that was named for the claim", () => {
    const rig = new Rig()
      .holds(1)
      .on({ kind: "who", ask: 1 })
      .answer("read", { result: "no_lease" });
    rig.wait(5 * SECOND).answer("claim", { result: "unavailable", retry_after_ms: MINUTE });
    rig.since();
    expect(letGo(rig).since()).toEqual(["read"]);
    rig.answer("read", { result: "lease", holder: HOLDER, holder_epoch: 8n });
    expect(rig.wait(SECOND).since()).toEqual([]);
    expect(rig.word("m1", "handled").since()).toEqual(["receipt 8 m1"]);
    expect(rig.answer("receipt", DONE).since()).toEqual(["release 8"]);
  });

  for (const over of ["superseded", "claim_again"] as const) {
    for (const isWantedAnew of [true, false]) {
      const words = isWantedAnew ? ", a release and a new claim of the host" : "";
      test(`K21: a slow held for the epoch before names nothing after ${over}${words}`, () => {
        for (const by of ["receipt", "catchup"] as const) {
          const rig = new Rig().holds(1).on({ kind: "down" }).on({ kind: "up" });
          if (by === "receipt") rig.word("m1", "handled");
          if (isWantedAnew) rig.on({ kind: "let-go", mode: "release" });
          rig.answer(by, { result: over });
          if (isWantedAnew) rig.on({ kind: "want" });
          rig.since();
          rig.answer("claim", HELD);
          if (isWantedAnew && over === "superseded") rig.answer("read", { result: "no_lease" });
          const mayClaim = isWantedAnew || over === "claim_again";
          expect(rig.since()).toEqual(mayClaim ? ["claim soft"] : []);
          if (!mayClaim) continue;
          rig.answer("claim", { ...HELD, holder_epoch: 8n });
          expect(rig.since()).toContain("catchup 8 after 0");
        }
      });
    }
  }

  test("K21: a service that goes on naming an epoch that is over is asked at growing distances", () => {
    const rig = new Rig().holds(1).word("m1", "handled");
    rig.answer("receipt", { result: "claim_again" }).since();
    for (const pause of [5, 10, 20]) {
      expect(rig.answer("claim", HELD).since()).toEqual(["release 7"]);
      rig.answer("release", DONE).wait(pause * SECOND - 1);
      expect(rig.since()).toEqual([]);
      expect(rig.wait(1).since()).toEqual(["claim soft"]);
    }
  });

  test("rule 8: a handled message is confirmed under the new epoch, also after a superseded", () => {
    for (const isLetGo of [true, false]) {
      const rig = new Rig().holds(1, 2).word("m1", "handled").on({ kind: "who", ask: 1 });
      rig.answer("read", { result: "no_lease" }).answer("receipt", { result: "superseded" });
      rig.word("m2", "handled").since();
      if (isLetGo) letGo(rig);
      rig.answer("read", { result: "lease", holder: HOLDER, holder_epoch: 8n });
      if (!isLetGo) rig.answer("claim", { ...HELD, holder_epoch: 8n });
      const receipts = rig.since().filter((what) => what.startsWith("receipt"));
      expect(receipts).toEqual(["receipt 8 m1", "receipt 8 m2"]);
      rig.answer("receipt", DONE, 1).answer("receipt", DONE);
      if (isLetGo) rig.wait(5 * SECOND);
      expect(rig.since()).toEqual(isLetGo ? ["release 8"] : []);
    }
  });

  test("an answer for the epoch before does not end the one that a read has named", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "who", ask: 1 });
    rig.on({ kind: "who", ask: 2 }).answer("read", { result: "no_lease" });
    rig.answer("read", { result: "lease", holder: HOLDER, holder_epoch: 8n });
    expect(rig.since()).toContain("receipt 8 m1");
    expect(rig.answer("receipt", { result: "superseded" }, 1).wait(SECOND).since()).toEqual([]);
    expect(epochOf(rig.role.lease)).toBe(8n);
  });

  test("E3: it does not wait behind a read without an answer, and has repeats of its own", () => {
    const rig = new Rig()
      .holds()
      .on({ kind: "who", ask: 1 })
      .wait(80 * SECOND);
    rig.since();
    expect(letGo(rig).since()).toEqual(["release 7"]);
    expect(rig.wait(5 * SECOND).since()).toEqual(["release 7"]);
    const late = new Rig().holds().on({ kind: "who", ask: 1 }).wait(SECOND);
    late.since();
    expect(letGo(late).since()).toEqual([]);
    expect(late.wait(4 * SECOND).since()).toEqual(["holder not-known", "release 7"]);
  });

  test("a role that is taken before its release went out is looked for before its claim", () => {
    const rig = new Rig().holds(1).on({ kind: "let-go", mode: "hand_back" });
    expect(rig.on({ kind: "take" }).since()).toEqual(["told held", "read", "catchup 7 after 0"]);
    rig.answer("catchup", page([])).answer("read", { result: "no_lease" });
    expect(rig.since()).toContain("claim soft");
  });

  test("E3: a lease that is gone needs no release, also while a call is open", () => {
    const rig = letGo(new Rig().holds(1).on({ kind: "beat" }));
    expect(rig.answer("read", { result: "no_lease" }).since()).toEqual(["read"]);
    expect(rig.wait(MINUTE).word("m1", "handled").since()).toEqual([]);
  });

  test("E3: superseded ends a release that has no answer yet", () => {
    const rig = letGo(new Rig().holds(1).word("m1", "handled")).wait(10 * SECOND);
    expect(rig.since().at(-1)).toBe("release 7");
    expect(rig.answer("receipt", { result: "superseded" }).since()).toEqual(["read"]);
    expect(rig.answer("read", { result: "no_lease" }).wait(MINUTE).since()).toEqual([]);
  });
});

describe("the host's word while a call is open", () => {
  test("a claim that the host asked for stays due when an older read says that nobody has the role", () => {
    const rig = new Rig().holds().on({ kind: "beat" }).on({ kind: "want" });
    rig.answer("read", { result: "lease", holder: null, holder_epoch: 9n });
    expect(rig.since()).toEqual(["read", "claim soft"]);
    expect(rig.answer("claim", { ...HELD, holder_epoch: 10n }).since()).toEqual([
      "catchup 10 after 0",
    ]);
  });

  test("after a break a claim by force goes before the read for a question of the host", () => {
    const rig = new Rig().start().answer("claim", refused("s2")).on({ kind: "take", seen: 8n });
    rig.on({ kind: "who", ask: 1 }).on({ kind: "down" }).since();
    expect(rig.on({ kind: "up" }).since()).toEqual(["claim hard"]);
    rig.answer("claim", { ...HELD, holder_epoch: 9n });
    expect(rig.since()).toEqual(["told held", "read", "catchup 9 after 0"]);
  });

  test("a claim that the host asked for outlasts a loss and an older refusal", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig.on({ kind: "want" }).since();
    rig.answer("read", { result: "no_lease" });
    expect(rig.since()).toEqual(["claim soft"]);
    rig.on({ kind: "want" }).answer("claim", refused("s2"));
    expect(rig.since()).toEqual(["told lost", "claim soft"]);
    expect(rig.answer("claim", refused("s2")).wait(MINUTE).since()).toEqual([]);
  });

  test("a claim that the host asked for just before the loss goes too", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "beat" }).on({ kind: "want" });
    expect(rig.answer("receipt", { result: "superseded" }).since().at(-1)).toBe("read");
    expect(rig.answer("read", { result: "no_lease" }).since()).toEqual(["claim soft"]);
  });

  test("a page that is given up says superseded, and the epoch is neither confirmed nor released", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "not-now")
      .wait(5 * SECOND);
    rig.on({ kind: "push", epoch: 7n }).on({ kind: "let-go", mode: "release" }).since();
    rig.answer("catchup", { result: "superseded" }).word("m1", "handled");
    expect(rig.since()).toEqual(["read"]);
    expect(rig.answer("read", { result: "no_lease" }).wait(MINUTE).since()).toEqual([]);
  });

  test("A1: a refused page that comes after the host's hand-back still makes it a release", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "not-now")
      .wait(5 * SECOND);
    rig.on({ kind: "push", epoch: 7n }).on({ kind: "let-go", mode: "hand_back" }).since();
    expect(rig.answer("catchup", { result: "not_allowed" }).since()).toEqual(["release 7"]);
  });

  test("A1: so does one that comes after a further wish and a second hand-back", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "not-now")
      .wait(5 * SECOND);
    rig.on({ kind: "push", epoch: 7n }).on({ kind: "let-go", mode: "release" });
    rig.on({ kind: "want" }).on({ kind: "let-go", mode: "hand_back" }).since();
    rig.answer("catchup", { result: "not_allowed" }).wait(5 * SECOND);
    expect(rig.since().at(-1)).toBe("release 7");
  });

  test("rule 8: the read goes at once beside a claim that has no answer, and the claim after it", () => {
    const rig = new Rig().holds(1).word("m1", "handled");
    expect(rig.on({ kind: "want" }).since()).toContain("claim soft");
    expect(rig.answer("receipt", { result: "superseded" }).since()).toEqual(["read"]);
    expect(rig.answer("read", { result: "no_lease" }).since()).toEqual([]);
    expect(rig.wait(5 * SECOND).since()).toEqual(["told lost", "claim soft"]);
  });

  test("rule 8: the 5 seconds end though the host has asked for the role meanwhile", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig.on({ kind: "want" }).since();
    expect(rig.wait(5 * SECOND).since()).toEqual(["told lost", "claim soft"]);
  });

  const HOLDER = { client_instance_id: "p1", holder_state: "live", last_seen: null } as const;
  for (const [what, read, told] of [
    ["the loss is told once within them where the read names nobody", { result: "no_lease" }, 1],
    [
      "the loss is told once within them where the read names another session",
      {
        result: "lease",
        holder: { ...HOLDER, session: "s2", handed_back: false },
        holder_epoch: 8n,
      },
      1,
    ],
    [
      "no loss is told where the read names this process",
      {
        result: "lease",
        holder: { ...HOLDER, session: "s1", handed_back: false },
        holder_epoch: 8n,
      },
      0,
    ],
  ] as const) {
    test(`rule 8: ${what}, and the new claim has no answer`, () => {
      const rig = new Rig()
        .holds(1)
        .word("m1", "handled")
        .answer("receipt", { result: "superseded" });
      rig.on({ kind: "want" }).wait(4 * SECOND);
      const answered = rig.answer("read", read).since();
      const words = [...answered, ...rig.wait(SECOND).since()];
      expect(words.filter((word) => word.startsWith("told"))).toEqual(told ? ["told lost"] : []);
      expect(rig.answer("claim", { ...HELD, holder_epoch: 9n }).since()[0]).toBe("told held");
    });
  }

  test("E3: a role that is let go while its claim is open still waits for the host's open calls", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "not-now")
      .wait(5 * SECOND);
    rig.on({ kind: "push", epoch: 7n }).answer("catchup", { result: "claim_again" });
    rig.on({ kind: "let-go", mode: "hand_back" }).since();
    rig
      .answer("claim", { ...HELD, holder_epoch: 8n })
      .wait(SECOND)
      .word("m1", "handled");
    expect(rig.since()).toEqual(["receipt 8 m1"]);
    expect(rig.answer("receipt", DONE).since()).toEqual(["hand_back 8"]);
  });

  test("a role that is wanted again before the open claim has its answer is not released", () => {
    const rig = new Rig().start().on({ kind: "let-go", mode: "release" }).on({ kind: "want" });
    rig.answer("claim", HELD);
    expect(rig.since().sort()).toEqual([
      "catchup 7 after 0",
      "claim soft",
      "claim soft",
      "told held",
    ]);
  });
});

describe("E3's seventh run: a release while the session holds an epoch that it does not know yet", () => {
  const RELEASE = { kind: "let-go", mode: "release" } as const;
  const claimOut = (rig: Rig) =>
    rig.on({ kind: "who", ask: 1 }).answer("read", { result: "no_lease" });
  const sideBySide = (rig: Rig) =>
    rig.on({ kind: "down" }).on({ kind: "up" }).answer("catchup", { result: "superseded" });

  const plays: Record<string, { readonly before: (rig: Rig) => unknown; readonly wait: number }> = {
    "the soft claim after lost leases has won, and its answer is lost": {
      before: claimOut,
      wait: 5 * SECOND,
    },
    "so too, and the host claims by force just before": {
      before: (rig) => claimOut(rig).on({ kind: "take" }),
      wait: 5 * SECOND,
    },
    "so too, and a read is on its way when the claim is told to wait": {
      before: (rig) => claimOut(rig).answer("claim", NO_ANSWER).on({ kind: "who", ask: 2 }),
      wait: 0,
    },
    "so too, and the receipt of an earlier message is answered superseded": {
      before: (rig) =>
        claimOut(rig.word("m2", "handled"))
          .wait(1.5 * SECOND)
          .answer("receipt", { result: "superseded" }),
      wait: 5 * SECOND,
    },
    "a read is open, and the claim is told to wait meanwhile": {
      before: (rig) =>
        claimOut(rig)
          .wait(4 * SECOND)
          .on({ kind: "who", ask: 2 })
          .wait(SECOND)
          .answer("claim", NO_ANSWER),
      wait: 0,
    },
    "a read of the mail beside the claim on a new connection is answered superseded": {
      before: sideBySide,
      wait: 0,
    },
    "so too, no read is answered in time, and the look of the next heartbeat finds the hold": {
      before: (rig) => sideBySide(rig).wait(5 * SECOND),
      wait: 90 * SECOND,
    },
  };

  for (const [play, { before, wait }] of Object.entries(plays)) {
    for (const when of ["before the release", "after it", "after the read"]) {
      for (const [ended, call, word] of WORDS) {
        test(`${play}; m1 is ${ended} ${when}`, () => {
          const rig = new Rig().holds(1, 2);
          before(rig);
          if (when === "before the release") rig.word("m1", word);
          rig.on(RELEASE);
          if (when === "after it") rig.word("m1", word);
          rig.wait(wait);
          if (wait === 90 * SECOND) rig.on({ kind: "beat" });
          rig.since();
          rig.answer("read", mine(8n));
          if (when === "after the read") rig.word("m1", word);
          rig.word("m2", "handled");
          const out = rig.since().filter((what) => what !== "holder lease");
          expect(out.sort()).toEqual([`${call} 8 m1`, "receipt 8 m2"].sort());
          rig.answer("receipt", DONE).answer(call, DONE, call === "receipt" ? 1 : 0);
          expect(new Set(rig.wait(5 * SECOND).since())).toEqual(new Set(["release 8"]));
          expect(rig.answer("release", DONE).wait(MINUTE).since()).not.toContain("release 8");
        });
      }
    }
  }
});

describe("the end of the program", () => {
  test("E1: nothing new starts, the receipts go, and the role is not released", () => {
    const rig = new Rig().holds(...Array.from({ length: 17 }, (_, i) => i + 1));
    rig.on({ kind: "push", epoch: 7n }).on({ kind: "end" }).word("m1", "handled");
    expect(rig.role.mail.entries.length).toBe(15);
    rig.answer("receipt", DONE).on({ kind: "beat" }).wait(MINUTE);
    expect(rig.since()).toEqual(["receipt 7 m1"]);
  });

  for (const isLetGo of [false, true]) {
    for (const answer of ["late", "lost"] as const) {
      const after = isLetGo ? "a release and the end" : "the end";
      test(`E1: a soft claim that has won with its answer ${answer}, then ${after}`, () => {
        const rig = new Rig().holds(1, 2).word("m1", "handled").on({ kind: "who", ask: 1 });
        rig.answer("read", { result: "no_lease" }).word("m2", "handled").since();
        if (isLetGo) rig.on({ kind: "let-go", mode: "release" });
        rig.on({ kind: "end" });
        expect(isMailClear(rig.role)).toBe(false);
        expect(rig.since()).toEqual(["read"]);
        rig.answer("read", mine(8n));
        expect(rig.since()).toEqual(["receipt 8 m1", "receipt 8 m2"]);
        if (answer === "late") rig.answer("claim", { ...HELD, holder_epoch: 8n });
        rig.answer("receipt", DONE, 1).answer("receipt", DONE);
        expect(rig.since()).toEqual(isLetGo ? ["release 8"] : []);
        expect(isMailClear(rig.role)).toBe(true);
      });
    }
  }

  test("E1: a role that the host was still to take is not taken by force after it", () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig.answer("read", { result: "no_lease" }).on({ kind: "down" }).on({ kind: "take" }).since();
    rig.on({ kind: "end" }).on({ kind: "up" }).wait(MINUTE);
    expect(rig.since().filter((what) => what.startsWith("claim"))).toEqual([]);
  });

  test("E1: a claim by force that has won, its answer lost, a superseded, then the end", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "take", seen: 7n });
    rig.answer("receipt", { result: "superseded" }).since();
    rig.on({ kind: "end" });
    expect(rig.since()).toEqual(["read"]);
    rig.answer("read", mine(8n));
    expect(rig.since()).toEqual(["told held", "receipt 8 m1"]);
    expect(rig.answer("receipt", DONE).wait(MINUTE).since()).toEqual([]);
  });

  const owingALostRole = () => {
    const rig = new Rig()
      .holds(1)
      .word("m1", "handled")
      .answer("receipt", { result: "superseded" });
    rig.answer("read", { result: "no_lease" }).since();
    return rig;
  };

  for (const kind of ["want", "take"] as const) {
    test(`E1: a ${kind} after it claims nothing, also where a receipt is owed`, () => {
      const rig = owingALostRole().on({ kind: "end" }).on({ kind }).wait(MINUTE);
      expect(rig.since()).toEqual([]);
    });
  }

  for (const isLetGo of [false, true]) {
    test(`E1: a claim that is slower than the read of the end still counts, ${isLetGo ? "after a release" : "with the end alone"}`, () => {
      const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "who", ask: 1 });
      rig.answer("read", { result: "no_lease" });
      if (isLetGo) rig.on({ kind: "let-go", mode: "release" });
      rig.on({ kind: "end" }).answer("read", { result: "no_lease" }).since();
      expect(isMailClear(rig.role)).toBe(false);
      rig.answer("claim", { ...HELD, holder_epoch: 8n });
      expect(rig.since()).toContain("receipt 8 m1");
      expect(rig.answer("receipt", DONE).since()).toEqual(isLetGo ? ["release 8"] : []);
    });
  }

  test("E1: the read of the end is asked again until the claim is 10 seconds old, and then decides", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "who", ask: 1 });
    rig.answer("read", { result: "no_lease" }).on({ kind: "end" }).since();
    for (let i = 0; i < 10; i += 1) {
      expect(isMailClear(rig.role)).toBe(false);
      rig.answer("read", { result: "no_lease" }).wait(SECOND);
    }
    expect(rig.since()).toEqual(Array.from({ length: 10 }, () => "read"));
    rig.answer("read", { result: "no_lease" });
    expect(isMailClear(rig.role)).toBe(true);
    expect(rig.wait(MINUTE).since()).toEqual([]);
  });

  test("E1: a read, a receipt and a release that had no answer for long go again at once", () => {
    const asking = new Rig().holds(1).word("m1", "handled");
    asking
      .answer("receipt", { result: "superseded" })
      .wait(20 * SECOND)
      .since();
    expect(asking.on({ kind: "end" }).since()).toEqual(["read"]);
    const owing = new Rig()
      .holds(1)
      .word("m1", "handled")
      .wait(20 * SECOND);
    owing.since();
    expect(owing.on({ kind: "end" }).since()).toEqual(["receipt 7 m1"]);
    const leaving = new Rig()
      .holds()
      .on({ kind: "let-go", mode: "release" })
      .wait(20 * SECOND);
    leaving.since();
    expect(leaving.on({ kind: "end" }).since()).toEqual(["release 7"]);
    const young = new Rig().holds(1).word("m1", "handled");
    young.since();
    expect(young.on({ kind: "end" }).since()).toEqual([]);
  });

  for (const kind of ["end", "let-go"] as const) {
    test(`a receipt goes under an epoch that is kept after a refusal, also when a ${kind} comes`, () => {
      const rig = new Rig().holds(1).on({ kind: "push", epoch: 7n }).word("m1", "handled");
      rig.answer("catchup", { result: "not_allowed" });
      rig.answer("release", { result: "unavailable", retry_after_ms: 30 * SECOND });
      rig.on({ kind: "rights" });
      expect(epochInUse(rig.role.lease)).toBe(7n);
      rig.since();
      rig.on(kind === "end" ? { kind } : { kind, mode: "release" });
      expect(rig.wait(5 * SECOND).since()).toContain("receipt 7 m1");
    });
  }

  test("E1: a claim that has not gone out goes out no more", () => {
    const rig = owingALostRole().on({ kind: "down" }).on({ kind: "take" }).on({ kind: "end" });
    expect(rig.on({ kind: "up" }).wait(MINUTE).since()).toEqual([]);
  });

  for (const over of ["superseded", "claim_again"] as const) {
    for (const [, call, word] of WORDS) {
      test(`E1: a ${call} that is answered ${over} during the end asks who has the role, and goes again`, () => {
        const rig = new Rig().holds(1).on({ kind: "end" }).word("m1", word);
        expect(rig.since()).toEqual([`${call} 7 m1`]);
        expect(rig.answer(call, { result: over }).since()).toEqual(["read"]);
        expect(isMailClear(rig.role)).toBe(false);
        expect(rig.answer("read", mine(8n)).since()).toEqual([`${call} 8 m1`]);
        rig.answer(call, DONE);
        expect(isMailClear(rig.role)).toBe(true);
        const none = new Rig().holds(1).on({ kind: "end" }).word("m1", word);
        none.answer(call, { result: over }).answer("read", { result: "no_lease" }).since();
        expect(isMailClear(none.role)).toBe(true);
        expect(none.wait(MINUTE).since()).not.toContain("read");
      });
    }
  }

  test("E1: nor does one under new rights, and the read goes where the last one can have won", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "who", ask: 1 });
    rig.answer("read", { result: "no_lease" }).on({ kind: "end" }).since();
    expect(rig.on({ kind: "rights" }).since()).toEqual(["read"]);
    rig
      .wait(10 * SECOND)
      .answer("read", { result: "no_lease" })
      .since();
    expect(rig.wait(MINUTE).since()).toEqual([]);
    expect(isMailClear(rig.role)).toBe(true);
  });
});

describe("the host asks who has a role", () => {
  test("the read that starts after its question answers it", () => {
    const rig = new Rig().start().answer("claim", refused("s2")).on({ kind: "beat" });
    rig.since();
    rig.on({ kind: "who", ask: 1 });
    const other = { result: "lease", holder: holder("s2"), holder_epoch: 9n } as const;
    rig.answer("read", other);
    expect(rig.since()).toEqual(["read"]);
    expect(rig.answer("read", other).since()).toEqual(["holder lease"]);
    expect(rig.wait(MINUTE).since()).toEqual([]);
  });

  test("a read under older rights does not answer it", () => {
    const rig = new Rig().start().answer("claim", refused("s2")).on({ kind: "who", ask: 1 });
    rig.on({ kind: "rights" }).answer("read", { result: "not_allowed" }, 1);
    expect(rig.since()).toEqual(["claim soft", "told lost", "read", "read"]);
    expect(rig.answer("read", { result: "no_lease" }).since()).toEqual(["holder no_lease"]);
  });

  for (const [name, answer, told] of [
    ["held", HELD, "told held"],
    ["refused", refused("s2"), "told lost"],
  ] as const) {
    test(`a question during a claim goes out once the claim is ${name}`, () => {
      const rig = new Rig().start().on({ kind: "who", ask: 1 });
      expect(rig.since()).toEqual(["claim soft"]);
      expect(rig.answer("claim", answer).since()).toEqual(expect.arrayContaining([told, "read"]));
      expect(rig.answer("read", { result: "no_lease" }).since()).toContain("holder no_lease");
    });
  }

  test("after 5 seconds it is not known, also without a connection", () => {
    const rig = new Rig().on({ kind: "who", ask: 1 });
    expect(rig.wait(5 * SECOND).since()).toEqual(["holder not-known"]);
  });
});

function holder(session: string, process = "x") {
  return {
    session,
    client_instance_id: process,
    holder_state: "live" as const,
    last_seen: null,
    handed_back: false,
  };
}

function mine(epoch: bigint) {
  return { result: "lease", holder: holder("s1", "p1"), holder_epoch: epoch } as const;
}

function refused(session: string, process?: string) {
  return { result: "refused", reason: "held_by_other", holder: holder(session, process) } as const;
}

describe("K5: a claim after a release that has no answer", () => {
  const WAITS = { result: "unavailable", retry_after_ms: MINUTE } as const;
  const claims = (rig: Rig) => rig.since().filter((what) => what.startsWith("claim"));
  const released = (...copies: readonly number[]) =>
    new Rig().holds(...copies).on({ kind: "let-go", mode: "release" });

  for (const isBroken of [false, true]) {
    test(`waits until a release is answered${isBroken ? ", also over a new connection" : ""}`, () => {
      const rig = released().on({ kind: "want" });
      if (isBroken) rig.on({ kind: "down" }).on({ kind: "up" });
      else rig.wait(5 * SECOND);
      expect(claims(rig)).toEqual([]);
      expect(rig.answer("release", DONE).since()).toEqual(["claim soft"]);
      rig.answer("claim", { ...HELD, holder_epoch: 8n }).answer("release", DONE, 1);
      expect(epochOf(rig.role.lease)).toBe(8n);
    });
  }

  test("goes at once where every try was told to wait, and what is owed goes on", () => {
    const rig = released(1)
      .wait(10 * SECOND)
      .word("m1", "handled")
      .answer("release", WAITS);
    rig.wait(MINUTE).answer("release", WAITS).since();
    expect(rig.on({ kind: "want" }).since()).toEqual(["claim soft"]);
    expect(rig.answer("claim", HELD).since()).toEqual(["told held", "catchup 7 after 0"]);
    rig.answer("receipt", DONE).answer("catchup", page([])).since();
    expect(rig.wait(10 * MINUTE).since()).toEqual([]);
    expect(epochOf(rig.role.lease)).toBe(7n);
  });

  test("waits where one try had no answer, though a later one was told to wait", () => {
    const late = released()
      .wait(5 * SECOND)
      .answer("release", WAITS)
      .on({ kind: "want" });
    late.since();
    expect(late.wait(20 * SECOND).since()).toEqual([]);
    expect(late.answer("release", DONE, 1).since()).toEqual(["claim soft"]);
  });
});

describe("K22: a claim that is told to wait 30 minutes, and has won all the same", () => {
  const waiting = () => {
    const rig = new Rig().start().answer("claim", { ...NO_ANSWER, retry_after_ms: 30 * MINUTE });
    rig.since();
    return rig;
  };

  test("the look at a heartbeat finds the hold, and its mail comes", () => {
    const rig = waiting()
      .wait(90 * SECOND)
      .on({ kind: "beat" });
    expect(rig.since()).toEqual(["read"]);
    expect(rig.answer("read", mine(8n)).since()).toEqual(["told held", "catchup 8 after 0"]);
  });

  test("the host's question is asked beside it", () => {
    const rig = waiting().on({ kind: "who", ask: 1 });
    expect(rig.since()).toEqual(["read"]);
    expect(rig.answer("read", mine(8n)).since()).toContain("holder lease");
  });

  const lookedFor = (ms: number) => {
    const rig = new Rig().holds().on({ kind: "let-go", mode: "release" }).answer("release", DONE);
    rig.on({ kind: "beat" }).wait(ms).since();
    return rig.on({ kind: "want" });
  };

  test("a new claim goes once an open look is answered, and after 5 seconds at the latest", () => {
    const answered = lookedFor(SECOND);
    expect(answered.since()).toEqual([]);
    expect(answered.answer("read", { result: "no_lease" }).since()).toEqual(["claim soft"]);
    const open = lookedFor(SECOND);
    expect(open.wait(3_999).since()).toEqual([]);
    expect(open.wait(1).since()).toContain("claim soft");
  });

  test("a new claim goes at once while the look waits for its next try", () => {
    const rig = lookedFor(11 * SECOND);
    expect(rig.timesOf("read")).toEqual([0, 5 * SECOND]);
    expect(rig.since()).toEqual(["claim soft"]);
  });
});

describe("a role with something to do that stands still", () => {
  const lines = (rig: Rig) => rig.since().filter((what) => /^(line|told)/.test(what));

  test("rule 13: calls without an answer after a named pause are an error of their own", () => {
    const rig = new Rig().holds(1).word("m1", "handled").answer("receipt", NO_ANSWER);
    expect(lines(rig.wait(MINUTE + 1))).toEqual([]);
    expect(lines(rig.wait(MINUTE))).toEqual(["told silent", "line pause"]);
    expect(lines(rig.wait(MINUTE))).toEqual(["line answer"]);
    expect(lines(rig.wait(10 * MINUTE))).toEqual([]);
    expect(lines(rig.answer("receipt", DONE))).toEqual(["told answers", "line answer moves"]);
  });

  test("rule 13: a hold is no step of the mail, where each page says claim_again", () => {
    const rig = new Rig().start();
    let epoch = 7n;
    const linesBy = (until: number) => {
      for (; rig.now < until; epoch += 1n) {
        rig
          .answer("claim", { ...HELD, holder_epoch: epoch })
          .answer("catchup", { result: "claim_again" });
        rig.wait(5 * SECOND);
      }
      return lines(rig);
    };
    expect(linesBy(2 * MINUTE)).toEqual(["told held", "told silent", "line no-page"]);
    expect(linesBy(4 * MINUTE)).toEqual([]);
  });

  test("A7: a question that has no answer does not hold back the claims after new rights", () => {
    const rig = new Rig().holds().on({ kind: "rights" }).answer("claim", HELD);
    rig
      .on({ kind: "who", ask: 1 })
      .wait(90 * SECOND)
      .since();
    expect(rig.on({ kind: "beat" }).since()).toContain("claim soft");
  });

  test("rule 11: a release that has no answer does not hold back the read after a refusal", () => {
    for (const isNamed of [true, false]) {
      const rig = new Rig().holds().on({ kind: "push", epoch: 7n });
      rig.answer("catchup", { result: "not_allowed" });
      expect(rig.since()).toContain("release 7");
      if (isNamed) rig.answer("release", { ...NO_ANSWER, retry_after_ms: 10 * MINUTE });
      expect(rig.wait(isNamed ? 0 : 15 * SECOND).since()).toContain("read");
    }
  });
});

describe("an answer that comes late or out of order", () => {
  const byOther = (session: string, epoch: bigint) =>
    ({ result: "lease", holder: holder(session), holder_epoch: epoch }) as const;
  const lostTo = (session: string) =>
    ({ result: "refused", reason: "held_by_other", holder: holder(session) }) as const;
  const REFUSED = { result: "refused", reason: "not_allowed" } as const;
  const NOBODY = { result: "no_lease" } as const;

  test("A1: a page that says superseded after the refusal leaves the library at rest", () => {
    const rig = new Rig().holds().on({ kind: "rights" });
    rig.answer("claim", REFUSED).answer("catchup", { result: "superseded" });
    rig.answer("read", byOther("s2", 8n));
    expect(rig.wait(10 * SECOND).since()).toContain("told not-allowed");
  });

  test("A1: a late grant after a refusal is given back, and the host hears no held", () => {
    const rig = new Rig().start().wait(5 * SECOND);
    rig.answer("claim", REFUSED).answer("claim", HELD, 1).answer("read", mine(7n));
    const seen = rig.since();
    expect(seen).toContain("release 7");
    expect(seen).not.toContain("told held");
    expect(seen.filter((what) => what.startsWith("catchup"))).toEqual([]);
  });

  test("K5: a hand-back from before the present claim says nothing of its release", () => {
    const rig = new Rig().on({ kind: "up" }).on({ kind: "let-go", mode: "hand_back" });
    rig.on({ kind: "want" }).answer("claim", HELD).answer("catchup", page([]));
    rig.on({ kind: "rights" }).answer("claim", REFUSED);
    expect(rig.since()).toContain("release 7");
    rig.on({ kind: "rights" });
    const goes = rig.since().filter((what) => /^(release|hand_back)/.test(what));
    expect(goes).toEqual(["release 7"]);
  });

  test("A1: under rights that are back the host hears held before the next message", () => {
    const rig = new Rig().holds(1).word("m1", "handled").answer("receipt", DONE);
    rig.on({ kind: "rights" }).answer("catchup", { result: "not_allowed" });
    expect(rig.since()).toContain("told not-allowed");
    rig
      .on({ kind: "rights" })
      .answer("claim", HELD)
      .answer("catchup", page([2]));
    const heard = rig.since().filter((what) => /^(told|give)/.test(what));
    expect(heard).toEqual(["told held", "give m2"]);
  });

  test("C4: an old refusal after claim_again for a newer epoch says nothing", () => {
    const rig = new Rig()
      .start()
      .wait(5 * SECOND)
      .answer("claim", { ...HELD, holder_epoch: 3n });
    rig
      .answer("catchup", page([1]))
      .word("m1", "handled")
      .answer("receipt", { result: "claim_again" });
    rig.since();
    const claims = rig.timesOf("claim").length;
    rig.answer("claim", lostTo("s2"), claims - 1).wait(SECOND);
    rig.answer("claim", { ...HELD, holder_epoch: 4n });
    const seen = rig.since();
    expect(seen).toContain("receipt 4 m1");
    expect(seen.filter((what) => /^(told lost|release)/.test(what))).toEqual([]);
  });

  test("rule 8: a late grant of the same epoch does not weaken the no_lease of a newer read", () => {
    const rig = new Rig().holds(1).on({ kind: "down" }).on({ kind: "up" }).wait(4_500);
    rig.on({ kind: "who", ask: 1 }).wait(700);
    expect(rig.timesOf("read")).toHaveLength(1);
    rig.answer("claim", HELD).answer("read", NOBODY).word("m1", "handled").wait(SECOND);
    expect(rig.since()).not.toContain("receipt 7 m1");
  });

  test("section 2: a look during a named wait of the claim names the next holder too", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "want" });
    rig.answer("receipt", { result: "superseded" }).answer("read", byOther("s2", 8n));
    rig.answer("claim", { result: "unavailable", retry_after_ms: 30 * MINUTE }).since();
    rig
      .wait(90 * SECOND)
      .on({ kind: "beat" })
      .answer("read", byOther("s3", 9n));
    expect(rig.since()).toContain("told lost");
  });

  test("rule 11: the looks go on while the release is told to wait and a claim can still win", () => {
    const rig = new Rig()
      .start()
      .wait(5 * SECOND)
      .answer("claim", HELD)
      .answer("catchup", page([]));
    rig.on({ kind: "let-go", mode: "release" });
    rig.answer("release", { result: "unavailable", retry_after_ms: 30 * MINUTE }).since();
    rig.wait(MINUTE).on({ kind: "beat" });
    expect(rig.since()).toContain("read");
  });

  test("C4: an old refusal says nothing after the release of a newer epoch and a new wish", () => {
    const rig = new Rig()
      .start()
      .wait(5 * SECOND)
      .answer("claim", { ...HELD, holder_epoch: 3n });
    rig.on({ kind: "let-go", mode: "release" }).answer("release", DONE).on({ kind: "want" });
    rig.answer("read", NOBODY).since();
    rig.answer("claim", lostTo("s2"), rig.timesOf("claim").length - 1);
    expect(rig.since().filter((what) => what.startsWith("told"))).toEqual([]);
    rig.answer("claim", { ...HELD, holder_epoch: 4n });
    expect(rig.since()).toContain("told held");
  });

  test("C4: after a read has named a newer holder, an old refusal does not name another", () => {
    const rig = new Rig().holds().on({ kind: "down" }).on({ kind: "up" });
    rig.answer("catchup", { result: "superseded" }).answer("read", byOther("s3", 9n));
    expect(rig.since()).toContain("told lost");
    rig.answer("claim", lostTo("s2")).wait(SECOND);
    expect(rig.since().filter((what) => what.startsWith("told"))).toEqual([]);
  });

  const contradicted = (isForced: boolean, read: Answer) => {
    const rig = new Rig().start().answer("claim", lostTo("s2")).wait(SECOND);
    rig.on({ kind: isForced ? "take" : "want" });
    if (isForced) rig.answer("read", { result: "lease", holder: null, holder_epoch: 7n });
    rig.wait(2 * SECOND);
    rig.on({ kind: "who", ask: 1 }).wait(3_200);
    rig.since();
    rig.answer("read", read).wait(50);
    rig.answer("claim", lostTo("s2"), rig.timesOf("claim").length - 2).wait(100);
    return rig;
  };

  for (const isForced of [false, true]) {
    test(`C4: where a newer read finds nobody, the ${isForced ? "force" : "wish"} goes on softly`, () => {
      const rig = contradicted(isForced, { result: "lease", holder: null, holder_epoch: 7n });
      expect(rig.since()).toEqual(["holder lease", "claim soft"]);
      expect(rig.answer("claim", { ...HELD, holder_epoch: 9n }).since()).toContain("told held");
    });
  }

  test("C4: where a newer read names a holder, the host does not hear the one of the old refusal, and hears that name with the answer to the last claim", () => {
    const rig = contradicted(false, byOther("s3", 8n));
    const told = () => rig.since().filter((what) => what.startsWith("told"));
    expect(told()).toEqual([]);
    rig.answer("claim", lostTo("s3"));
    expect(told()).toEqual(["told lost"]);
    expect(rig.role.lease.said?.notice).toEqual({ kind: "lost", holder: "s3" });
  });

  test("rule 5: slow claims beside quick looks do not go round", () => {
    const rig = new Rig().start().answer("claim", lostTo("s2")).on({ kind: "want" });
    let answered = rig.timesOf("claim").length - 1;
    for (let second = 0; second < 120; second += 1) {
      rig.wait(SECOND);
      if (second % 5 === 0) rig.on({ kind: "who", ask: second });
      if (rig.timesOf("read").length > 0) rig.answer("read", byOther("s2", 8n));
      const sent = rig.timesOf("claim");
      while (answered < sent.length && rig.now - (sent[answered] ?? 0) >= 6 * SECOND) {
        rig.answer("claim", lostTo("s2"), sent.length - 1 - answered);
        answered += 1;
      }
    }
    expect(rig.timesOf("claim").length).toBeLessThan(6);
  });
});

describe("a claim of ours that won unheard", () => {
  test("rule 12: the host lets the role go after the claim was told to wait: a read goes at once", () => {
    const rig = new Rig().holds(1).on({ kind: "beat" }).answer("read", { result: "no_lease" });
    rig.word("m1", "handled").answer("claim", NO_ANSWER).since();
    rig.on({ kind: "let-go", mode: "release" });
    expect(rig.since()).toEqual(["read"]);
    expect(rig.role.hasLetGo).toBeLessThan(rig.role.letsGo);
    expect(rig.answer("read", mine(8n)).since()).toEqual(["receipt 8 m1"]);
    expect(rig.answer("receipt", DONE).since()).toEqual(["release 8"]);
    rig.answer("release", DONE);
    expect(rig.role.hasLetGo).toBe(rig.role.letsGo);
  });

  for (const when of ["before", "after"] as const) {
    for (const [what, answer, isSettled] of [
      ["no epoch", refused("s2"), true],
      ["another epoch", { ...HELD, holder_epoch: 8n }, true],
      ["the same epoch", { ...HELD, holder_epoch: 9n }, false],
    ] as const) {
      test(`rule 15: the first of two claims is answered ${when} the read that names an epoch, and names ${what}`, () => {
        const rig = new Rig().holds(1).on({ kind: "down" }).on({ kind: "up" });
        rig
          .wait(5 * SECOND)
          .word("m1", "handled")
          .answer("receipt", { result: "superseded" });
        expect(rig.timesOf("claim")).toEqual([0, 0, 5 * SECOND]);
        if (when === "before") rig.answer("claim", answer, 1);
        rig.answer("read", mine(9n));
        if (when === "after") rig.answer("claim", answer, 1);
        rig
          .answer("receipt", DONE)
          .on({ kind: "let-go", mode: "release" })
          .wait(5 * SECOND);
        expect(rig.answer("release", DONE).timesOf("read")).toHaveLength(isSettled ? 1 : 2);
        expect(rig.role.hasLetGo === rig.role.letsGo).toBe(isSettled);
      });
    }
  }

  test("rule 15: a claim that was told to wait is settled by a read that goes out after that, also where the epoch of that read can be another claim's", () => {
    const rig = new Rig()
      .start()
      .wait(5 * SECOND)
      .answer("claim", NO_ANSWER);
    rig.on({ kind: "let-go", mode: "release" });
    expect(rig.since()).toEqual(["claim soft", "claim soft", "read"]);
    rig.answer("read", mine(9n)).answer("claim", { ...HELD, holder_epoch: 9n }, 1);
    expect(rig.answer("release", DONE).since()).toEqual(["release 9"]);
    expect(rig.role.hasLetGo).toBe(rig.role.letsGo);
  });

  test("rule 15: a read that was out when the claim was told to wait does not settle it, and the next one goes at once and does", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "want" });
    rig.answer("receipt", { result: "superseded" }).answer("claim", NO_ANSWER);
    rig.on({ kind: "let-go", mode: "release" }).since();
    expect(rig.answer("read", { result: "no_lease" }).since()).toEqual(["read"]);
    expect(rig.role.hasLetGo).toBeLessThan(rig.role.letsGo);
    rig.answer("read", { result: "no_lease" });
    expect(rig.role.hasLetGo).toBe(rig.role.letsGo);
  });

  test("rule 15: a claim that goes out before the read is answered can have won the epoch that it names", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "want" });
    rig.answer("receipt", { result: "superseded" }).wait(5 * SECOND);
    expect(rig.since()).toEqual(["receipt 7 m1", "claim soft", "read", "told lost", "claim soft"]);
    rig.answer("read", mine(9n)).on({ kind: "let-go", mode: "release" });
    rig.answer("claim", refused("s2")).answer("receipt", DONE).answer("release", DONE);
    expect(rig.role.hasLetGo).not.toBe(rig.role.letsGo);
    expect(rig.since()).toEqual([
      "told held",
      "catchup 9 after 0",
      "receipt 9 m1",
      "release 9",
      "read",
    ]);
  });

  test("rule 2: not_allowed for an earlier try of a claim ends the wish", () => {
    const rig = new Rig().start().wait(5 * SECOND);
    rig.answer("claim", { result: "refused", reason: "not_allowed" }, 1);
    expect(rig.since()).toEqual(["claim soft", "claim soft", "told not-allowed"]);
    expect(rig.wait(MINUTE).since()).not.toContain("claim soft");
  });

  test("rule 2: held_by_other for an earlier try leaves the next claim due", () => {
    const rig = new Rig().start().wait(5 * SECOND);
    rig.answer("claim", refused("s2"), 1);
    expect(rig.since()).toEqual(["claim soft", "claim soft"]);
    expect(rig.wait(10 * SECOND).since()).toEqual(["claim soft"]);
  });

  test("rule 2: held_by_other for an earlier try brings no claim after the later one is held", () => {
    const rig = new Rig().holds(1).word("m1", "handled");
    rig.answer("receipt", { result: "claim_again" }).wait(5 * SECOND);
    rig.answer("claim", refused("s2"), 1).answer("claim", { ...HELD, holder_epoch: 8n });
    const claims = rig
      .wait(20 * SECOND)
      .since()
      .filter((what) => what.startsWith("claim"));
    expect(claims).toEqual(["claim soft", "claim soft"]);
  });

  for (const [what, answer] of [
    ["no_lease", { result: "no_lease" }],
    ["another session", { result: "lease", holder: holder("s2"), holder_epoch: 8n }],
  ] as const) {
    test(`E5: ${what} does not end the search while a claim can still win`, () => {
      const rig = new Rig().start().on({ kind: "let-go", mode: "release" }).on({ kind: "end" });
      rig.since();
      rig.answer("read", answer).since();
      expect(rig.wait(SECOND).since()).toContain("read");
    });
  }

  test("rule 16: at the end the answer to an earlier read counts too", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "down" }).on({ kind: "up" });
    rig.answer("receipt", { result: "claim_again" }).on({ kind: "end" }).wait(1_100);
    expect(rig.timesOf("read").length).toBeGreaterThan(1);
    rig.since();
    expect(rig.answer("read", mine(8n), 1).since()).toContain("receipt 8 m1");
  });

  test("rule 8: what is owed goes under the new epoch after the release of the old is superseded", () => {
    const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "down" }).on({ kind: "up" });
    rig.on({ kind: "let-go", mode: "release" }).wait(10 * SECOND);
    expect(rig.since()).toContain("release 7");
    expect(rig.answer("release", { result: "superseded" }).since()).toEqual(["read"]);
    expect(rig.answer("read", mine(8n)).since()).toEqual(["receipt 8 m1"]);
    expect(rig.answer("receipt", DONE).since()).toEqual(["release 8"]);
  });
});

test("K14: a claim that wins after the word lost goes by release, also after an earlier hand-back", () => {
  const rig = new Rig().holds().on({ kind: "let-go", mode: "hand_back" });
  rig.answer("release", NO_ANSWER).on({ kind: "want" }).answer("claim", NO_ANSWER);
  rig.on({ kind: "beat" }).answer("read", {
    result: "lease",
    holder: holder("s2"),
    holder_epoch: 8n,
  });
  rig.wait(MINUTE).answer("claim", refused("s2"));
  expect(rig.since()).toContain("told lost");
  rig.on({ kind: "beat" }).answer("read", mine(9n));
  expect(rig.wait(5 * SECOND).since()).toContain("release 9");
});

test("rule 5: a read that the service told to wait is not hurried by a superseded", () => {
  const rig = new Rig().holds(1).on({ kind: "who", ask: 1 }).answer("read", NO_ANSWER);
  rig
    .word("m1", "handled")
    .answer("receipt", { result: "superseded" })
    .wait(MINUTE - 1);
  expect(rig.timesOf("read")).toHaveLength(1);
  expect(rig.since()).toContain("told lost");
  expect(rig.wait(1).since()).toEqual(["read"]);
});

test("P5: two minutes without an answer are told, though the connection breaks again and again", () => {
  const rig = new Rig().start();
  for (let turn = 0; turn < 3; turn += 1) {
    rig
      .wait(39 * SECOND)
      .on({ kind: "down" })
      .wait(SECOND)
      .on({ kind: "up" });
  }
  expect(rig.wait(SECOND).since()).toContain("told silent");
});

test("P14: a role that was let go is not silent, though its lease is gone and a receipt has no answer", () => {
  const rig = new Rig().holds(1).word("m1", "handled").on({ kind: "beat" });
  rig.on({ kind: "let-go", mode: "release" }).answer("read", { result: "no_lease" });
  expect(rig.wait(5 * MINUTE).since()).not.toContain("told silent");
});

test("rule 2: a page that was given up still ends the epoch, also with claim_again", () => {
  for (const result of ["superseded", "claim_again"] as const) {
    const rig = new Rig().start().answer("claim", HELD).on({ kind: "let-go", mode: "release" });
    rig.answer("catchup", { result }).since();
    expect(epochOf(rig.role.lease)).toBeUndefined();
  }
});

test("P5: a claim without an answer goes on for hours", () => {
  const rig = new Rig().start().wait(3 * 60 * MINUTE);
  const last = rig.timesOf("claim").at(-1) ?? 0;
  expect(rig.now - last).toBeLessThan(MINUTE);
});

test("rule 11: the looks for a role that was handed back go with each heartbeat until one from after the 12 minutes, and then with each fourth", () => {
  const rig = new Rig().holds().on({ kind: "let-go", mode: "hand_back" }).answer("release", DONE);
  for (let beat = 1; beat <= 20; beat += 1) {
    rig.wait(90 * SECOND).on({ kind: "beat" });
    rig.answer("read", { result: "lease", holder: null, holder_epoch: 7n });
  }
  const looks = [1, 2, 3, 4, 5, 6, 7, 8, 12, 16, 20];
  expect(rig.timesOf("read")).toEqual(looks.map((beat) => beat * 90 * SECOND));
});

describe("section 2: a role that is let go and wanted again while the connection is down", () => {
  const wantedAgain = () => {
    const rig = new Rig().holds().on({ kind: "down" }).on({ kind: "let-go", mode: "release" });
    expect(rig.on({ kind: "want" }).since()).toEqual(["told held"]);
    expect(rig.wait(MINUTE).since()).toEqual([]);
    expect(rig.on({ kind: "up" }).since()).toEqual(["claim soft", "catchup 7 after 0"]);
    return rig;
  };

  test("is still ours after the break, and its mail comes by the page of the new connection", () => {
    const rig = wantedAgain()
      .answer("claim", HELD)
      .answer("catchup", page([2]));
    expect(rig.since()).toEqual(["give m2"]);
  });

  test("is another session's by then, and the host hears that it is lost", () => {
    const rig = wantedAgain()
      .answer("claim", refused("s2"))
      .answer("catchup", { result: "superseded" });
    expect(rig.since()).toEqual(["told lost"]);
  });
});
