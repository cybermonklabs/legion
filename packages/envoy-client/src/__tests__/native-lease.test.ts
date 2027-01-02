import { describe, expect, test } from "bun:test";
import type { RoleClaimAnswer, RoleLeaseRead } from "@legion/contracts/envoy-native";
import {
  type Beside,
  canStillWin,
  claimAgain,
  claimAnswered,
  concluded,
  connected,
  type Definite,
  epochInUse,
  epochOf,
  giveUp,
  heartbeat,
  type Lease,
  type LeaseCall,
  type LeaseChange,
  type NextCall,
  newLease,
  nextCall,
  notAllowed,
  putOff,
  readAnswered,
  released,
  rightsChanged,
  sent,
  superseded,
  take,
  want,
} from "../native/lease";

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const ME = { session: "s1", process: "p1" };
const least = () => 0;
const CLEAR: Beside = { isClear: true, isOwing: false, lateAt: Number.POSITIVE_INFINITY };
const OWING: Beside = { ...CLEAR, isClear: false, isOwing: true };

function nextOf(lease: Lease, now: number, beside = CLEAR): Omit<NextCall, "due"> {
  const { due: _, ...next } = nextCall(lease, now, beside);
  return next;
}

interface SentCall {
  readonly number: number;
  readonly call: LeaseCall;
}

interface Held {
  readonly session: string;
  readonly process: string;
  readonly epoch: bigint;
  readonly handedBack: boolean;
}

class Desk {
  lease: Lease = newLease(ME);
  now = 0;
  held: Held | undefined;
  allowed = true;
  otherProcessLives = false;
  hidden: string | undefined;
  readonly calls: string[] = [];
  readonly told: string[] = [];
  readonly mail: string[] = [];
  #epoch = 0n;
  #calls = 0;
  #inUse: bigint | undefined;
  readonly #sent: SentCall[] = [];
  readonly #silent = new Set<string>();

  silent(...verbs: readonly string[]): this {
    this.#silent.clear();
    for (const verb of verbs) this.#silent.add(verb);
    return this;
  }

  someone(session: string, process = "x"): this {
    this.#epoch += 1n;
    this.held = { session, process, epoch: this.#epoch, handedBack: false };
    return this;
  }

  behindHolder(session: string): this {
    this.hidden = session;
    return this.someone(session);
  }

  loseLease(): this {
    this.held = undefined;
    return this;
  }

  get last(): SentCall {
    const last = this.#sent.at(-1);
    if (last === undefined) throw new Error("no call about the role went out");
    return last;
  }

  run(): this {
    for (let step = 0; ; step += 1) {
      if (step > 50) throw new Error("the lease goes round without a pause");
      this.take(concluded(this.lease, this.now, least));
      const { call } = nextOf(this.lease, this.now);
      if (call === undefined) return this;
      this.#send(call);
    }
  }

  repeat(): this {
    const { call, at = this.now } = nextOf(this.lease, this.now);
    if (call === undefined && at === this.now) throw new Error("no call about the role is due");
    this.now = at;
    return this.run();
  }

  #send(call: LeaseCall): void {
    this.#calls += 1;
    const number = this.#calls;
    this.lease = sent(this.lease, call, number, this.now, least);
    this.#sent.push({ number, call });
    this.calls.push(textOf(call));
    if (!this.#silent.has(call.verb)) this.answer();
  }

  page(): number {
    this.#calls += 1;
    return this.#calls;
  }

  answer({ number, call } = this.last): this {
    if (call.verb === "claim")
      return this.take(claimAnswered(this.lease, number, this.claim(call), this.now, least));
    if (call.verb === "read")
      return this.take(readAnswered(this.lease, number, this.read(), this.now, least));
    this.release(call.epoch, call.mode === "hand_back");
    return this.take(released(this.lease, number, { result: "done" }, this.now, least));
  }

  claim(
    call: Extract<LeaseCall, { verb: "claim" }>,
    process = ME.process
  ): Definite<RoleClaimAnswer> {
    const { held } = this;
    if (!this.allowed) return { result: "refused", reason: "not_allowed" };
    const mine =
      held?.session === ME.session || (held !== undefined && held.session === call.previous);
    if (
      held !== undefined &&
      held.session === ME.session &&
      held.process === process &&
      !held.handedBack
    ) {
      return { result: "held", holder_epoch: held.epoch };
    }
    const free = held === undefined || held.handedBack || (mine && !this.otherProcessLives);
    const forced = call.mode === "hard" && (call.seen === undefined || held?.epoch === call.seen);
    if (!free && !forced) {
      const holder = held?.session === this.hidden ? {} : { holder: holderOf(held) };
      return { result: "refused", reason: "held_by_other", ...holder };
    }
    this.someone(ME.session, process);
    return { result: "held", holder_epoch: this.#epoch };
  }

  read(): Definite<RoleLeaseRead> {
    const { held } = this;
    if (held === undefined) return { result: this.allowed ? "no_lease" : "not_allowed" };
    if (!this.allowed && held.session !== ME.session) return { result: "not_allowed" };
    if (held.session === this.hidden) return { result: "no_lease" };
    return { result: "lease", holder: holderOf(held), holder_epoch: held.epoch };
  }

  release(epoch: bigint, handBack = false): void {
    if (this.held?.epoch !== epoch) return;
    this.held = handBack ? { ...this.held, handedBack: true } : undefined;
  }

  take(change: LeaseChange): this {
    this.lease = change.lease;
    for (const notice of change.tell) {
      const holder = notice.kind === "lost" ? ` ${notice.holder ?? "?"}` : "";
      this.told.push(`${notice.kind}${holder}`);
    }
    const epoch = epochInUse(this.lease);
    if (epoch !== undefined && epoch !== this.#inUse) this.mail.push("hold");
    else if (change.mail !== undefined) this.mail.push(change.mail);
    this.#inUse = epoch ?? (change.mail === undefined ? this.#inUse : undefined);
    return this;
  }

  wait(ms: number): this {
    const until = this.now + ms;
    for (;;) {
      this.run();
      const { at } = nextOf(this.lease, this.now);
      if (at === undefined || at > until) break;
      this.now = at;
    }
    this.now = until;
    return this.run();
  }

  beat(): this {
    this.lease = heartbeat(this.lease, this.now);
    return this.run();
  }

  start(): this {
    this.lease = want(this.lease, this.now);
    return this.run();
  }

  since(): string[] {
    return this.calls.splice(0);
  }
}

function holderOf(held: Held | undefined) {
  return {
    session: held?.session ?? "",
    client_instance_id: held?.process ?? "",
    holder_state: "live" as const,
    last_seen: 0,
    handed_back: held?.handedBack ?? false,
  };
}

function claimsOf(desk: Desk): string[] {
  return desk.since().filter((call) => call.startsWith("claim"));
}

function textOf(call: LeaseCall): string {
  if (call.verb === "read") return "read";
  if (call.verb === "release") return `${call.mode} ${call.epoch}`;
  const seen = call.seen === undefined ? "" : ` if ${call.seen}`;
  return `claim ${call.mode}${seen}${call.previous === undefined ? "" : ` after ${call.previous}`}`;
}

describe("a claim", () => {
  test("K1: a free role is held, and one that another session holds is told with its holder", () => {
    const free = new Desk().start();
    expect([free.calls, free.told, free.mail]).toEqual([["claim soft"], ["held"], ["hold"]]);
    const taken = new Desk().someone("s2").start();
    expect([taken.calls, taken.told, taken.mail]).toEqual([["claim soft"], ["lost s2"], ["drop"]]);
    expect(taken.wait(MINUTE).since()).toEqual(["claim soft"]);
  });

  test("K2: while the process before it counts as live the role is pending, and claims go with growing waits", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start();
    const at: number[] = [];
    for (let i = 0; i < 6; i += 1) {
      const { at: next = 0 } = nextOf(desk.lease, desk.now);
      at.push((next - desk.now) / SECOND);
      desk.wait(next - desk.now);
    }
    expect(at).toEqual([5, 10, 20, 40, 60, 60]);
    desk.otherProcessLives = false;
    expect(desk.wait(MINUTE).told).toEqual(["pending", "held"]);
  });

  test("K3: after a loss of the leases one soft claim goes, and the host sees no loss", () => {
    const desk = new Desk().start();
    desk.held = undefined;
    desk.since();
    expect(desk.wait(MINUTE).beat().since()).toEqual(["read", "claim soft"]);
    expect(desk.told).toEqual(["held"]);
    expect(desk.mail).toEqual(["hold", "hold"]);
  });

  test("K4: a claim by force goes again with the epoch that it saw, and is refused after another took the role", () => {
    const desk = new Desk().someone("s2").silent("claim");
    desk.lease = take(desk.lease, desk.now, 1n);
    desk.run().silent().someone("s3").repeat();
    expect(desk.calls).toEqual(["claim hard if 1", "claim hard if 1"]);
    expect([desk.held?.session, desk.told]).toEqual(["s3", ["lost s3"]]);
  });

  test("K4: without an epoch it does not go again by itself, but reads the holder first", () => {
    const desk = new Desk().behindHolder("s2").silent("claim");
    desk.lease = take(desk.lease, desk.now, undefined);
    desk.run().answer().run().silent().someone("s3").repeat();
    expect(desk.calls).toEqual(["read", "claim soft", "claim hard", "read"]);
    expect([desk.held?.session, desk.told]).toEqual(["s3", ["lost s3"]]);
  });

  test("K5 and K7: a claim waits for the end of the release, and gives a higher epoch", () => {
    for (const mode of ["release", "hand_back"] as const) {
      const desk = new Desk().start().silent("release");
      desk.lease = giveUp(desk.lease, desk.now, mode);
      desk.run().start();
      expect(desk.since()).toEqual(["claim soft", `${mode} 1`]);
      desk.silent().repeat();
      expect(desk.since()).toEqual([`${mode} 1`, "claim soft"]);
      expect(epochOf(desk.lease)).toBe(2n);
    }
  });

  test("K8: each claim names the session before until the role is held, and none afterwards", () => {
    const desk = new Desk().someone("s0").silent("claim");
    desk.lease = want(desk.lease, desk.now, "s0");
    desk.run().silent().repeat();
    expect(desk.since()).toEqual(["claim soft after s0", "claim soft after s0"]);
    expect(desk.told).toEqual(["held"]);
    desk.held = undefined;
    expect(desk.beat().since()).toEqual(["read", "claim soft"]);
  });

  test("K9 and K11: a claim that arrives after the host has let the role go is found and released", () => {
    const desk = new Desk().start();
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk.run();
    desk.claim({ verb: "claim", mode: "soft" });
    desk.since();
    expect(
      desk
        .wait(90 * SECOND)
        .beat()
        .since()
    ).toEqual(["read", "release 2"]);
    expect(desk.held).toBeUndefined();
    expect(desk.told).toEqual(["held"]);
  });

  test("K9: such a claim is taken up where the host wants the role again", () => {
    const desk = new Desk().someone("s2").start();
    desk.held = undefined;
    desk.claim({ verb: "claim", mode: "soft" });
    desk.lease = want(desk.lease, desk.now);
    desk.since();
    expect(desk.beat().since()).toEqual(["claim soft"]);
    expect(desk.told).toEqual(["lost s2", "held"]);
  });

  test("rule 11: the looks end once one that went out after the 12 minutes is answered", () => {
    const desk = new Desk().someone("s2").start();
    desk.since();
    desk.wait(12 * MINUTE - 1).beat();
    expect(desk.since()).toEqual(["read"]);
    desk.silent("read").wait(1).beat();
    expect(desk.since()).toEqual(["read"]);
    expect(desk.silent().repeat().since()).toEqual(["read"]);
    expect(desk.beat().since()).toEqual([]);
  });

  test("K10: leases that are lost again and again are claimed at once, then after 5 to 60 seconds, and at once after a quiet minute", () => {
    const desk = new Desk().start();
    const waits: number[] = [];
    const lost = () => {
      desk.held = undefined;
      if (epochOf(desk.lease) === undefined) throw new Error("not held");
      desk.take(claimAgain(desk.lease, desk.page(), desk.now, least));
      const { call, at = desk.now } = nextOf(desk.lease, desk.now);
      waits.push(call === undefined ? (at - desk.now) / SECOND : 0);
      desk.wait(at - desk.now);
    };
    for (let i = 0; i < 7; i += 1) lost();
    desk.wait(MINUTE);
    lost();
    expect(waits).toEqual([0, 5, 10, 20, 40, 60, 60, 0]);
    expect(desk.told).toEqual(["held"]);
  });

  for (const [reason, due] of [
    ["a new connection", (desk: Desk) => connected(desk.lease, desk.now)],
    ["new rights", (desk: Desk) => rightsChanged(desk.lease, desk.now)],
    ["a heartbeat", (desk: Desk) => heartbeat({ ...desk.lease, rightsAt: desk.now }, desk.now)],
  ] as const) {
    for (const isBefore of [true, false]) {
      test(`rule 10: a claim after no_lease counts where ${reason} came ${isBefore ? "before" : "after"} that`, () => {
        const desk = new Desk().start();
        desk.held = undefined;
        if (isBefore) desk.lease = due(desk);
        desk.take(claimAgain(desk.lease, desk.page(), desk.now, least));
        if (!isBefore) desk.lease = due(desk);
        expect(claimsOf(desk.run())).toEqual(["claim soft", "claim soft"]);
        desk.held = undefined;
        desk.take(claimAgain(desk.lease, desk.page(), desk.now, least));
        expect(nextOf(desk.lease, desk.now)).toEqual({ at: desk.now + 5 * SECOND });
      });
    }
  }

  test("rule 10: a claim after no_lease that goes for a word of the host does not count", () => {
    for (const isBefore of [true, false]) {
      const desk = new Desk().start().loseLease();
      if (isBefore) desk.lease = want(desk.lease, desk.now);
      desk.take(claimAgain(desk.lease, desk.page(), desk.now, least));
      if (!isBefore) desk.lease = want(desk.lease, desk.now);
      desk.run().loseLease().since();
      desk.take(claimAgain(desk.lease, desk.page(), desk.now, least));
      expect(desk.run().since()).toEqual(["claim soft"]);
    }
  });

  for (const [what, comes] of [
    ["new connection", connected],
    ["heartbeat", heartbeat],
  ] as const) {
    test(`rule 10: a ${what} does not shorten the pause after claim_again`, () => {
      const desk = new Desk().start();
      for (let i = 0; i < 2; i += 1) {
        desk.held = undefined;
        desk.take(claimAgain(desk.lease, desk.page(), desk.now, least)).run();
      }
      desk.since();
      desk.wait(SECOND).lease = comes(desk.lease, desk.now);
      expect(claimsOf(desk.wait(3 * SECOND))).toEqual([]);
      expect(claimsOf(desk.wait(SECOND))).toEqual(["claim soft"]);
    });

    test(`a ${what} brings no claim for a role that waits for its release`, () => {
      const desk = new Desk().start();
      desk.lease = comes(giveUp(desk.lease, desk.now, "release"), desk.now);
      desk.since();
      expect(desk.wait(MINUTE).since()).toEqual(["release 1"]);
      expect(desk.held).toBeUndefined();
    });
  }

  test("K11: a role that the host lets go while its claim has no answer is not claimed again, but looked for and released", () => {
    const desk = new Desk().silent("claim").start();
    desk.claim({ verb: "claim", mode: "soft" });
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk.silent().run().repeat();
    expect(desk.calls).toEqual(["claim soft", "read", "release 1"]);
    expect(desk.told).toEqual([]);
  });

  test("K11: the answer to such a claim leaves the session without the role", () => {
    const desk = new Desk().silent("claim").start();
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk.silent();
    desk.answer().run();
    expect(desk.calls).toEqual(["claim soft", "release 1"]);
    expect([desk.told, desk.mail]).toEqual([[], ["hold", "lose"]]);
  });

  test("K11: a pending role that the host lets go is not claimed again", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().lease = giveUp(desk.lease, desk.now, "release");
    expect(desk.wait(MINUTE).since()).toEqual(["claim soft"]);
  });

  test("K12: a late claim_again for a role that the host has let go brings no claim", () => {
    const desk = new Desk().start();
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk.take(claimAgain(desk.lease, desk.page(), desk.now, least));
    expect(desk.wait(MINUTE).since()).toEqual(["claim soft"]);
    expect(epochOf(desk.lease)).toBeUndefined();
  });

  test("K13: a claim by force goes after the open read, whose earlier holder does not end the new hold", () => {
    const desk = new Desk().someone("s2").start().silent("read").beat();
    desk.lease = take(desk.lease, desk.now, 1n);
    desk.run();
    expect(desk.since()).toEqual(["claim soft", "read"]);
    desk.silent().answer().run();
    expect(desk.since()).toEqual(["claim hard if 1"]);
    expect(desk.told).toEqual(["lost s2", "held"]);
  });
});

test("E3: the release waits for the last receipt", () => {
  const desk = new Desk().start();
  const leaving = giveUp(desk.lease, desk.now, "release");
  expect(nextOf(leaving, desk.now, OWING)).toEqual({});
  expect(nextOf(leaving, desk.now).call).toEqual({
    verb: "release",
    epoch: 1n,
    mode: "release",
  });
});

test("a held role is claimed again at the host's word, since another session can have had it", () => {
  const desk = new Desk().start().start();
  expect([desk.calls, desk.told, desk.mail]).toEqual([
    ["claim soft", "claim soft"],
    ["held"],
    ["hold"],
  ]);
  desk.someone("s2").release(2n);
  expect([epochOf(desk.start().lease), desk.told, desk.mail]).toEqual([
    3n,
    ["held"],
    ["hold", "hold"],
  ]);
});

test("a heartbeat during an open read asks for no second one", () => {
  const desk = new Desk().start().silent("read").beat().beat();
  desk.silent();
  desk.answer().run();
  expect(desk.calls).toEqual(["claim soft", "read"]);
});

describe("a loss", () => {
  test("C4: three claim_again lead to one claim, and nothing names the old epoch before its answer", () => {
    const desk = new Desk().start().silent("claim");
    desk.held = undefined;
    for (let i = 0; i < 3; i += 1) {
      desk.take(claimAgain(desk.lease, desk.page(), desk.now, least)).run();
    }
    expect(desk.since()).toEqual(["claim soft", "claim soft"]);
    expect(epochOf(desk.lease)).toBeUndefined();
    desk.silent().someone("s2").repeat();
    expect(desk.wait(MINUTE).since()).toEqual(["claim soft"]);
    expect(desk.told).toEqual(["held", "lost s2"]);
    expect(desk.mail).toEqual(["hold", "drop"]);
  });

  test("C4: another claim_again does not put off the claim that waits", () => {
    const desk = new Desk().start();
    desk.take(claimAgain(desk.lease, desk.page(), desk.now, least)).run();
    desk.take(claimAgain(desk.lease, desk.page(), desk.now, least));
    const due = nextOf(desk.lease, desk.now).at;
    expect(due).toBeGreaterThan(desk.now);
    desk.now += SECOND;
    desk.take(claimAgain(desk.lease, desk.page(), desk.now, least));
    expect(nextOf(desk.lease, desk.now).at).toBe(due);
  });

  test("E3: a role that is wanted again before its release is not released, also under new rights", () => {
    const desk = new Desk().start();
    desk.lease = rightsChanged(want(giveUp(desk.lease, desk.now, "release"), desk.now), desk.now);
    expect(desk.run().calls).toEqual(["claim soft", "claim soft"]);
    expect(epochOf(desk.lease)).toBe(1n);
  });

  test("a claim after claim_again gives a new epoch, and the mail goes on under it", () => {
    const desk = new Desk().start().loseLease();
    desk.take(claimAgain(desk.lease, desk.page(), desk.now, least)).run();
    expect(epochInUse(desk.lease)).toBe(2n);
    expect(desk.mail).toEqual(["hold", "hold"]);
  });

  test("C6: superseded by another process of the session is pending, after one read", () => {
    const desk = new Desk().start().someone(ME.session, "p2");
    desk.otherProcessLives = true;
    desk.since();
    desk.take(superseded(desk.lease, desk.page(), desk.now, least)).run();
    expect(desk.since()).toEqual(["read"]);
    expect(desk.told).toEqual(["held", "pending"]);
    expect(desk.mail).toEqual(["hold", "lose", "drop"]);
  });

  test("rule 8: superseded tells who has the role, and no claim follows", () => {
    for (const [other, word] of [
      ["s2", "lost s2"],
      [undefined, "lost ?"],
    ] as const) {
      const desk = new Desk().start();
      if (other === undefined) desk.held = undefined;
      else desk.someone(other);
      desk.since();
      desk.take(superseded(desk.lease, desk.page(), desk.now, least));
      expect(desk.told).toEqual(["held"]);
      desk.run().wait(MINUTE);
      expect(desk.since()).toEqual(["read"]);
      expect(desk.told).toEqual(["held", word]);
    }
  });

  test("rule 8: after 5 seconds without an answer the host is told once that the role is gone", () => {
    const desk = new Desk().start().someone("s2").silent("read");
    desk.take(superseded(desk.lease, desk.page(), desk.now, least)).run();
    expect(concluded(desk.lease, 5 * SECOND - 1, least).tell).toEqual([]);
    desk.now = 5 * SECOND;
    desk.take(concluded(desk.lease, desk.now, least));
    expect(desk.told).toEqual(["held", "lost ?"]);
    desk.silent().repeat();
    expect(desk.told).toEqual(["held", "lost ?"]);
  });
});

describe("rights", () => {
  test("A1: not_allowed on a page, a claim or a read gives the role up, and says why once", () => {
    const page = new Desk().start();
    page.allowed = false;
    page.since();
    page.take(notAllowed(page.lease, page.page(), page.now, least)).run();
    expect(page.since()).toEqual(["release 1", "read"]);
    const read = new Desk().start();
    read.allowed = false;
    read.held = undefined;
    read.since();
    expect(read.beat().since()).toEqual(["read", "release 1"]);
    for (const desk of [page, read]) {
      expect(desk.wait(MINUTE).beat().told).toEqual(["held", "not-allowed"]);
      expect(desk.mail).toEqual(["hold", "lose"]);
      expect(desk.since()).toEqual(["read"]);
    }
  });

  test("A3: after new rights one soft claim goes, and the epoch stays", () => {
    const desk = new Desk().start();
    desk.since();
    desk.lease = rightsChanged(desk.lease, desk.now);
    expect(desk.run().since()).toEqual(["claim soft"]);
    expect(epochOf(desk.lease)).toBe(1n);
    expect([desk.told, desk.mail]).toEqual([["held"], ["hold"]]);
  });

  test("A role that the old rights did not allow is claimed under the new ones", () => {
    const desk = new Desk();
    desk.allowed = false;
    desk.start();
    desk.allowed = true;
    desk.lease = rightsChanged(desk.lease, desk.now);
    expect(desk.run().told).toEqual(["not-allowed", "held"]);
  });

  test("A7: each heartbeat claims a held role until a claim from after the 12 minutes is answered, and then it reads", () => {
    const desk = new Desk().start();
    desk.lease = rightsChanged(desk.lease, desk.now);
    desk.run().since();
    desk.wait(12 * MINUTE - 1).beat();
    expect(desk.since()).toEqual(["claim soft"]);
    desk.silent("claim").wait(1).beat();
    expect(desk.since()).toEqual(["claim soft"]);
    expect(desk.silent().repeat().since()).toEqual(["claim soft"]);
    expect(desk.beat().since()).toEqual(["read"]);
  });

  test("A7: a role that was handed back is read and not claimed", () => {
    const desk = new Desk().start();
    desk.lease = giveUp(desk.lease, desk.now, "hand_back");
    desk.run().since();
    desk.lease = rightsChanged(desk.lease, desk.now);
    expect(desk.run().since()).toEqual(["read"]);
    expect(desk.beat().since()).toEqual(["read"]);
  });

  test("A8: a claim that won while its answer was lost is released once the rights no longer allow the role", () => {
    const desk = new Desk().silent("claim").start();
    desk.claim({ verb: "claim", mode: "soft" });
    desk.allowed = false;
    desk.silent().repeat();
    expect(desk.calls).toEqual(["claim soft", "claim soft", "read", "release 1"]);
    expect(desk.told).toEqual(["not-allowed"]);
    expect(desk.held).toBeUndefined();
  });
});

describe("new rights while a call has no answer", () => {
  const changed = (desk: Desk) => {
    desk.lease = rightsChanged(desk.lease, desk.now);
    return desk.silent().run().since();
  };

  test("the claim goes again, a read too, and a release too", () => {
    expect(changed(new Desk().silent("claim").start())).toEqual(["claim soft", "claim soft"]);
    const read = new Desk().start().silent("read").beat();
    expect(changed(read)).toEqual(["claim soft", "read", "read", "claim soft"]);
    const release = new Desk().start().silent("release");
    release.lease = giveUp(release.lease, release.now, "hand_back");
    expect(changed(release.run())).toEqual(["claim soft", "hand_back 1", "hand_back 1", "read"]);
  });

  test("a claim that the host no longer wants is looked for in place of going again", () => {
    const desk = new Desk().silent("claim").start();
    desk.lease = giveUp(desk.lease, desk.now, "release");
    expect(changed(desk)).toEqual(["claim soft", "read"]);
  });

  for (const [what, seen, calls, end] of [
    ["an epoch goes", 1n, ["claim hard if 1"], ["held"]],
    ["no epoch is over", undefined, ["read"], ["lost s2"]],
  ] as const) {
    test(`a claim by force that saw ${what} after the refusal of an earlier claim, also under new rights`, () => {
      const late = new Desk().someone("s2").silent("claim").start();
      late.lease = take(late.lease, late.now, seen);
      late.since();
      late.silent().answer().run();
      expect(late.since()).toEqual([...calls]);
      expect(late.told).toEqual([...end]);

      const rights = new Desk().someone("s2").silent("claim").start();
      rights.lease = take(rights.lease, rights.now, seen);
      rights.lease = rightsChanged(rights.lease, rights.now);
      rights.since();
      expect(rights.silent().run().since()).toEqual([...calls]);
      expect(rights.told).toEqual(seen === undefined ? [] : ["held"]);
      rights.now += 5_000;
      expect(rights.run().since()).toEqual(seen === undefined ? ["read"] : []);
      expect(rights.told.at(-1)).toBe(end.at(-1));
    });
  }

  test("a claim by force goes again with the epoch that the host named last", () => {
    for (const later of [undefined, 2n]) {
      const desk = new Desk().someone("s2").silent("claim");
      desk.lease = take(desk.lease, desk.now, 1n);
      desk.run();
      if (later !== undefined) desk.lease = take(desk.lease, desk.now, later);
      desk.lease = rightsChanged(desk.lease, desk.now);
      expect(desk.run().since()).toEqual(["claim hard if 1", `claim hard if ${later ?? 1n}`]);
    }
  });

  test("K4: a claim by force that saw no epoch looks again where the connection changes after the refusal that it follows", () => {
    const desk = new Desk().behindHolder("s2").silent("claim");
    desk.lease = take(desk.lease, desk.now, undefined);
    desk.run().answer();
    desk.lease = connected(desk.lease, desk.now);
    expect(desk.run().since()).toEqual(["read", "claim soft", "read", "claim soft"]);
    expect(desk.answer().run().since()).toEqual(["claim hard"]);
  });

  test("K4: a claim by force that saw no epoch does not go again", () => {
    const desk = new Desk().behindHolder("s2").silent("claim");
    desk.lease = take(desk.lease, desk.now, undefined);
    desk.run().answer().run().someone("s3");
    expect(changed(desk)).toEqual(["read", "claim soft", "claim hard", "read"]);
    expect(desk.told).toEqual([]);
    desk.now += 5_000;
    expect(desk.run().since()).toEqual(["read"]);
    expect(desk.told).toEqual(["lost s3"]);
  });

  test("rule 8: a role that another session has is not claimed under the new rights", () => {
    const desk = new Desk().start().someone("s2");
    desk
      .take(superseded(desk.lease, desk.page(), desk.now, least))
      .run()
      .since();
    expect(changed(desk)).toEqual(["read"]);
    expect(desk.told).toEqual(["held", "lost s2"]);
  });

  test("K14: a claim that arrives after the word lost gives the role back without a word", () => {
    const desk = new Desk().start().silent("claim");
    desk.lease = connected(desk.lease, desk.now);
    desk.run().held = undefined;
    desk
      .silent()
      .take(superseded(desk.lease, desk.page(), desk.now, least))
      .run();
    expect(desk.told).toEqual(["held", "lost ?"]);
    desk.claim({ verb: "claim", mode: "soft" });
    expect(desk.since()).toEqual(["claim soft", "claim soft", "read"]);
    desk.now += MINUTE;
    desk.beat().run();
    expect(desk.since().slice(0, 2)).toEqual(["read", "release 2"]);
    expect([desk.told, desk.held]).toEqual([["held", "lost ?"], undefined]);
  });

  test("A8: a claim refused after the release still leaves no lease behind", () => {
    const desk = new Desk().start().silent("claim", "release");
    desk.lease = connected(desk.lease, desk.now);
    desk.run().lease = giveUp(desk.lease, desk.now, "release");
    desk.claim({ verb: "claim", mode: "soft" }, "p2");
    desk.claim({ verb: "claim", mode: "soft" });
    desk.silent().allowed = false;
    desk.answer().run();
    expect(desk.held).toBeUndefined();
    expect(desk.told).not.toContain("not-allowed");
  });

  test("K14: what the host asks for after the loss is still its request under new rights", () => {
    for (const ask of [(lease: Lease) => want(lease, 0), (lease: Lease) => take(lease, 0, 1n)]) {
      const desk = new Desk().start().silent("claim", "read");
      desk.run().take(superseded(desk.lease, desk.page(), desk.now, least));
      desk.lease = ask(desk.lease);
      desk.run();
      desk.lease = rightsChanged(desk.lease, desk.now);
      desk.now += 5 * SECOND;
      desk.take(concluded(desk.lease, desk.now, least)).run();
      desk.held = undefined;
      desk.silent().repeat();
      expect(desk.told).toEqual(["held", "lost ?", "held"]);
    }
  });

  test("rule 8: after superseded the read still comes before any claim", () => {
    const desk = new Desk().start().someone("s2").silent("read");
    desk
      .take(superseded(desk.lease, desk.page(), desk.now, least))
      .run()
      .since();
    expect(changed(desk)).toEqual(["read"]);
    expect(desk.told).toEqual(["held", "lost s2"]);
  });
});

describe("a new connection", () => {
  test("P6: a held role is claimed again, and a refusal says who has it now", () => {
    const desk = new Desk().start().someone("s2");
    desk.since();
    desk.lease = connected(desk.lease, desk.now);
    expect(desk.run().since()).toEqual(["claim soft"]);
    expect(desk.told).toEqual(["held", "lost s2"]);
  });

  test("a role that another session has is not claimed again", () => {
    const desk = new Desk().someone("s2").start();
    desk.since();
    desk.lease = connected(desk.lease, desk.now);
    expect(desk.run().since()).toEqual(["read"]);
  });
});

describe("the host's request", () => {
  test("K2: a new pending time starts at five seconds again", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().wait(5 * MINUTE).otherProcessLives = false;
    desk.wait(2 * MINUTE).now += 60 * MINUTE;
    desk.someone(ME.session, "p0").otherProcessLives = true;
    desk.lease = connected(desk.lease, desk.now);
    desk.run();
    expect(desk.told).toEqual(["pending", "held", "pending"]);
    expect((nextOf(desk.lease, desk.now).at ?? 0) - desk.now).toBe(5 * SECOND);
  });

  test("K2: the claims after lost leases do not lengthen the first wait of a pending role", () => {
    const desk = new Desk().start();
    desk.someone(ME.session, "p0").otherProcessLives = true;
    desk.take(claimAgain(desk.lease, desk.page(), desk.now, least)).run();
    expect(desk.told).toEqual(["held", "pending"]);
    expect((nextOf(desk.lease, desk.now).at ?? 0) - desk.now).toBe(5 * SECOND);
  });

  test("K8: a claim by force before the first answer still names the session before", () => {
    const desk = new Desk().silent("claim");
    desk.lease = want(desk.lease, desk.now, "s0");
    desk.run().lease = take(desk.lease, desk.now, 1n);
    expect(desk.repeat().calls).toEqual(["claim soft after s0", "claim hard if 1 after s0"]);
  });

  test("E3: a role that is handed back and wanted again before that has gone out stays held", () => {
    const desk = new Desk().start();
    desk.lease = giveUp(desk.lease, desk.now, "hand_back");
    expect(desk.start().since()).toEqual(["claim soft", "claim soft"]);
    expect([desk.told, desk.mail]).toEqual([["held", "held"], ["hold"]]);
  });

  test("a role that the host knows as lost is not claimed under new rights", () => {
    const desk = new Desk().someone("s2").start();
    desk.lease = rightsChanged(desk.lease, desk.now);
    expect(desk.run().since()).toEqual(["claim soft", "read"]);
    expect(desk.told).toEqual(["lost s2"]);
  });

  test("K4: new rights while the holder is read for a claim by force without an epoch read it again", () => {
    const desk = new Desk().someone("s2").silent("claim", "read");
    desk.lease = take(desk.lease, desk.now, undefined);
    desk.run().lease = rightsChanged(desk.lease, desk.now);
    expect(desk.run().calls).toEqual(["read", "read"]);
  });

  test("K10: the claims of a pending role do not lengthen the waits after lost leases", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().wait(75 * SECOND).otherProcessLives = false;
    desk.wait(MINUTE).since();
    desk.held = undefined;
    desk.take(claimAgain(desk.lease, desk.page(), desk.now, least)).run();
    expect([desk.told, desk.since()]).toEqual([["pending", "held"], ["claim soft"]]);
  });

  test("a role that was never claimed is not looked for", () => {
    expect(nextOf(heartbeat(newLease(ME), 0), 0)).toEqual({});
  });

  test("a lease that a read has named is released though the host gives the role up before the next claim", () => {
    const desk = new Desk().someone(ME.session, ME.process).silent("claim");
    desk.lease = take(desk.lease, desk.now, undefined);
    desk.run().now += 13 * MINUTE;
    desk.lease = sent(desk.lease, { verb: "read" }, 9, desk.now, least);
    desk.take(readAnswered(desk.lease, 9, desk.read(), desk.now, least));
    desk.lease = heartbeat(giveUp(desk.lease, desk.now, "release"), desk.now);
    expect(nextOf(desk.lease, desk.now)).toEqual({
      call: { verb: "release", epoch: 1n, mode: "release" },
    });
  });

  test("a newer epoch of a role that is on its way out is read from the start, and then released", () => {
    const desk = new Desk().start();
    desk.lease = giveUp(connected(desk.lease, desk.now), desk.now, "release");
    desk.someone(ME.session, ME.process).lease = sent(desk.lease, { verb: "read" }, 9, 0, least);
    const found = readAnswered(desk.lease, 9, desk.read(), 0, least);
    expect(epochInUse(found.lease)).toBeDefined();
    expect(nextOf(found.lease, 0)).toEqual({
      call: { verb: "release", epoch: 2n, mode: "release" },
    });
  });

  test("K2: a read in between leaves the next claim of a pending role where it was", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().wait(20 * SECOND);
    const { at } = nextOf(desk.lease, desk.now);
    desk.now += SECOND;
    expect(desk.beat().calls.at(-1)).toBe("read");
    expect(nextOf(desk.lease, desk.now).at).toBe(at);
  });

  test("a release of an epoch that is gone meanwhile does not go again", () => {
    const desk = new Desk().start().silent("release", "read");
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk
      .run()
      .take(superseded(desk.lease, desk.page(), desk.now, least))
      .run();
    expect(desk.since()).toEqual(["claim soft", "release 1", "read"]);
    expect(desk.repeat().since()).toEqual(["read"]);
  });

  test("K10: a second word of the same loss does not start the growing waits again", () => {
    const most = () => 1;
    const desk = new Desk().start();
    const waits: number[] = [];
    for (let i = 0; i < 7; i += 1) {
      desk.loseLease().take(claimAgain(desk.lease, desk.page(), desk.now, most));
      const { at = desk.now } = nextOf(desk.lease, desk.now);
      waits.push((at - desk.now) / SECOND);
      if (at - desk.now > MINUTE) {
        desk.now += 61 * SECOND;
        desk.take(claimAgain(desk.lease, desk.page(), desk.now, most));
      }
      desk.now = at;
      desk.run();
    }
    expect(waits).toEqual([0, 6.25, 12.5, 25, 50, 75, 75]);
  });

  test("E3: a role that is wanted again before the open claim has its answer is not released", () => {
    const desk = new Desk().silent("claim").start();
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk.lease = want(desk.lease, desk.now);
    expect(desk.silent().repeat().since()).toEqual(["claim soft", "claim soft"]);
  });

  test("K9: a release that goes again has the host's last word, also while its calls are open", () => {
    const desk = new Desk().start().silent("release");
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk.run().lease = giveUp(desk.lease, desk.now, "hand_back");
    const isBusy = { ...CLEAR, isClear: false };
    expect(nextOf(desk.lease, desk.now, isBusy)).toEqual({ at: desk.now + 5 * SECOND });
    expect(nextOf(desk.lease, desk.now + 5 * SECOND, isBusy).call).toEqual({
      verb: "release",
      epoch: 1n,
      mode: "hand_back",
    });
  });

  test("E3: a claim of a held role that has no answer gives way to the host's release", () => {
    const desk = new Desk().start().silent("claim");
    desk.lease = connected(desk.lease, desk.now);
    desk.run().lease = giveUp(desk.lease, desk.now, "release");
    expect(desk.repeat().since()).toEqual(["claim soft", "claim soft", "release 1", "read"]);
  });

  test("A1: a role that is held again after a refusal goes by the host's word", () => {
    const desk = new Desk().start();
    desk.take(notAllowed(desk.lease, desk.page(), desk.now, least)).run();
    desk.lease = rightsChanged(desk.lease, desk.now);
    desk.start().lease = giveUp(desk.lease, desk.now, "hand_back");
    expect(desk.run().since().at(-1)).toBe("hand_back 2");
  });

  test("a grant settles what else was due: a read, a claim after lost leases, and the word lost", () => {
    const renewing = () => {
      const desk = new Desk().start().silent("claim");
      desk.lease = connected(desk.lease, desk.now);
      return desk.run();
    };
    const granted = (desk: Desk, claim: SentCall) => {
      desk.since();
      return desk.silent().answer(claim).run();
    };
    const stale = renewing();
    const { last } = stale;
    stale.beat();
    stale.loseLease().take(claimAgain(stale.lease, stale.page(), stale.now, least));
    expect(granted(stale, last).since()).toEqual([]);
    expect(nextOf(stale.lease, stale.now + MINUTE)).toEqual({});
    const passed = renewing();
    passed
      .take(superseded(passed.lease, passed.page(), passed.now, least))
      .someone(ME.session, ME.process);
    passed.silent().run();
    passed.take(concluded(passed.lease, passed.now + MINUTE, least));
    expect(passed.told).toEqual(["held"]);
  });

  test("K9: a late epoch goes again by the first release's word once the host wants the role", () => {
    const desk = new Desk().silent("claim").start().silent("release");
    desk.lease = giveUp(desk.lease, desk.now, "hand_back");
    desk.answer().run();
    desk.lease = want(desk.lease, desk.now);
    expect(desk.repeat().since()).toEqual(["claim soft", "hand_back 1", "hand_back 1"]);
  });

  test("a lease that is gone needs no release", () => {
    for (const [gone, looks] of [
      [claimAgain, []],
      [superseded, ["read"]],
    ] as const) {
      const desk = new Desk().start().silent("read");
      desk.lease = giveUp(desk.lease, desk.now, "release");
      desk.take(gone(desk.lease, desk.page(), desk.now, least)).run();
      expect(desk.since()).toEqual(["claim soft", ...looks]);
    }
  });

  test("A1: a claim that waits does not go once the rights refuse the role", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().take(notAllowed(desk.lease, desk.page(), desk.now, least));
    desk.allowed = false;
    expect(desk.wait(5 * MINUTE).since()).toEqual(["claim soft", "read"]);
  });

  test("K8: each claim names the session before until the role is held, whatever the host has said", () => {
    const desk = new Desk().someone("s2");
    desk.lease = want(desk.lease, desk.now, "s0");
    desk.run().start();
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk.held = undefined;
    desk.start();
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk.run().start();
    expect(desk.since()).toEqual([
      "claim soft after s0",
      "claim soft after s0",
      "claim soft after s0",
      "release 2",
      "claim soft",
    ]);
  });

  test("A1: a late grant of an epoch that the rights ended does not lift the refusal", () => {
    const desk = new Desk().start().silent("claim");
    desk.lease = connected(desk.lease, desk.now);
    desk.run();
    desk
      .take(notAllowed(desk.lease, desk.page(), desk.now, least))
      .silent()
      .answer();
    desk.lease = giveUp(desk.lease, desk.now, "hand_back");
    expect(desk.run().since()).toEqual(["claim soft", "claim soft", "hand_back 1", "read"]);
    expect(desk.told).toEqual(["held", "not-allowed"]);
  });

  test("a hand-back after the refusal counts for the release that goes again, also once the host wants the role", () => {
    const desk = new Desk().start();
    desk
      .take(notAllowed(desk.lease, desk.page(), desk.now, least))
      .silent("release")
      .run();
    desk.lease = want(giveUp(desk.lease, desk.now, "hand_back"), desk.now);
    expect(desk.repeat().since().at(-1)).toBe("hand_back 1");
  });

  test("section 2: the refusal of a claim from before the host's last word tells it no loss, a soft word and one by force", () => {
    const desk = new Desk().someone("s2").silent("claim").start();
    desk.lease = want(desk.lease, desk.now);
    for (const isForced of [false, true]) {
      const { last } = desk.run();
      if (isForced) desk.lease = take(desk.lease, desk.now, 1n);
      desk.answer(last);
    }
    expect(desk.told).toEqual([]);
  });

  test("a page that refuses a role after its release tells the host nothing", () => {
    const desk = new Desk().start();
    desk.lease = giveUp(desk.lease, desk.now, "release");
    desk.take(notAllowed(desk.lease, desk.page(), desk.now, least)).run();
    expect([desk.told, desk.calls[1]]).toEqual([["held"], "release 1"]);
  });

  test("section 2: a loss that names nobody is not told after one that did, while the wish is open", () => {
    const desk = new Desk().start().silent("claim");
    desk.lease = connected(desk.lease, desk.now);
    const { number } = desk.run().last;
    desk.someone("s2").take(superseded(desk.lease, desk.page(), desk.now, least));
    desk.lease = want(desk.lease, desk.now);
    desk.run();
    const refused = { result: "refused", reason: "held_by_other" } as const;
    desk.take(claimAnswered(desk.lease, number, refused, desk.now, least));
    expect(desk.told).toEqual(["held", "lost s2"]);
  });

  test("E3: a grant for a role that is wanted again before its release is the word on the new wish", () => {
    const desk = new Desk().start().silent("claim");
    desk.lease = connected(desk.lease, desk.now);
    desk.run().lease = giveUp(desk.lease, desk.now, "release");
    desk.lease = want(desk.lease, desk.now);
    desk.answer();
    expect(desk.told).toEqual(["held", "held"]);
    expect(desk.silent().run().since()).toEqual(["claim soft", "claim soft", "claim soft"]);
    expect(desk.told).toEqual(["held", "held"]);
  });

  test("A1: a refused role goes before its receipts are answered, also one that the host has let go", () => {
    const refused = { result: "refused", reason: "not_allowed" } as const;
    const claiming = new Desk().start().silent("claim");
    claiming.lease = giveUp(connected(claiming.lease, claiming.now), claiming.now, "hand_back");
    const claimed = new Desk().start().silent("claim");
    claimed.lease = connected(claimed.lease, claimed.now);
    claimed.run().lease = giveUp(claimed.lease, claimed.now, "hand_back");
    expect(nextOf(claiming.lease, claiming.now, OWING)).toEqual({});
    claimed.take(claimAnswered(claimed.lease, claimed.last.number, refused, claimed.now, least));
    const looking = new Desk().start().silent("read");
    looking.lease = heartbeat(looking.lease, looking.now);
    looking.run().lease = giveUp(looking.lease, looking.now, "hand_back");
    const { number } = looking.last;
    looking.take(
      readAnswered(looking.lease, number, { result: "not_allowed" }, looking.now, least)
    );
    const calls = [claimed, looking].map(({ lease, now }) => nextOf(lease, now, OWING).call);
    expect(calls).toEqual([
      { verb: "release", epoch: 1n, mode: "release" },
      { verb: "release", epoch: 1n, mode: "hand_back" },
    ]);
    expect([claimed.told, looking.told]).toEqual([["held"], ["held"]]);
  });
});

describe("rule 15: a claim that went out can win until it is settled", () => {
  const claim = (call: number, at: number, isSettled = false) => ({
    call,
    at,
    word: 1,
    isOpen: true,
    isSettled,
  });
  const MARGIN = 5 * SECOND;
  const LOOKED = { call: 9, at: 0 };

  test("by a look that went out the margin later, whatever else has gone out", () => {
    for (const first of [0, SECOND]) {
      for (const second of [undefined, first, first + 4 * SECOND]) {
        const claims = [claim(1, first), ...(second === undefined ? [] : [claim(2, second)])];
        const last = second ?? first;
        for (const looked of [Number.NEGATIVE_INFINITY, first, first + MARGIN, last + MARGIN]) {
          const isOpen = looked < last + MARGIN;
          expect(canStillWin(claims, { call: 9, at: looked }, MARGIN)).toBe(isOpen);
        }
      }
    }
  });

  test("and one that is settled by its own answer or by its epoch counts no more", () => {
    expect(canStillWin([], LOOKED, MARGIN)).toBe(false);
    expect(canStillWin([claim(1, 0, true)], LOOKED, MARGIN)).toBe(false);
    expect(canStillWin([claim(1, 0, true), claim(2, 0)], LOOKED, MARGIN)).toBe(true);
  });

  const outs = (count: number) => {
    const desk = new Desk().silent("claim").start();
    for (let i = 1; i < count; i += 1) desk.repeat();
    desk.lease = giveUp(desk.lease, desk.now, "release");
    return desk;
  };
  const isOut = ({ lease }: Desk) => canStillWin(lease.claims, lease.looked, 10 * SECOND);

  test("a look that names a new epoch of ours settles the claim before it, if it is the only one", () => {
    for (const [count, isLeft] of [
      [1, false],
      [2, true],
    ] as const) {
      const desk = outs(count).silent();
      desk.claim({ verb: "claim", mode: "soft" });
      desk.repeat();
      expect([desk.since().slice(-2), isOut(desk)]).toEqual([["read", "release 1"], isLeft]);
    }
  });

  test("a look that names nobody, or another session, settles only the claims that are old enough", () => {
    for (const other of [undefined, "s2"]) {
      const desk = outs(1).silent();
      if (other !== undefined) desk.someone(other);
      expect([desk.repeat().since(), isOut(desk)]).toEqual([["claim soft", "read"], true]);
      desk.now += 5 * SECOND;
      expect([desk.beat().since(), isOut(desk)]).toEqual([["read"], false]);
    }
  });

  test("an answer that tells it to wait settles nothing, and a look that goes out after that answer does", () => {
    const desk = new Desk().silent("claim").start();
    desk.lease = putOff(
      desk.lease,
      desk.last.number,
      { result: "unavailable", retry_after_ms: MINUTE },
      desk.now,
      least
    );
    expect(isOut(desk)).toBe(true);
    expect([desk.beat().since().at(-1), isOut(desk)]).toEqual(["read", false]);
  });
});

test("rule 15: twenty-four hours without answers keep bounded claim facts and a look settles them", () => {
  const desk = new Desk()
    .silent("claim")
    .start()
    .wait(24 * 60 * MINUTE);
  expect(desk.lease.claims.length).toBeLessThanOrEqual(33);
  desk
    .silent()
    .beat()
    .wait(60 * MINUTE)
    .beat();
  expect(desk.lease.claims.length).toBeLessThanOrEqual(33);
  expect(canStillWin(desk.lease.claims, desk.lease.looked, 10 * SECOND)).toBe(false);
});

test("rule 15: an early look that is answered late does not settle the one entry for two old claims", () => {
  const claim = { verb: "claim", mode: "soft" } as const;
  let lease = want(newLease(ME), 0);
  lease = sent(lease, claim, 1, 0, least);
  lease = sent(lease, claim, 2, 5 * SECOND, least);
  lease = sent(lease, { verb: "read" }, 3, 6 * SECOND, least);
  const now = 12 * MINUTE + 6 * SECOND;
  lease = sent(lease, claim, 4, now, least);
  const refused = { result: "refused", reason: "not_allowed" } as const;
  lease = claimAnswered(lease, 4, refused, now, least).lease;
  expect(lease.claims.map(({ call }) => call)).toEqual([2]);
  const holder = holderOf({
    session: ME.session,
    process: ME.process,
    epoch: 1n,
    handedBack: false,
  });
  lease = readAnswered(lease, 3, { result: "lease", holder, holder_epoch: 1n }, now, least).lease;
  expect(epochOf(lease)).toBe(1n);
  expect(canStillWin(lease.claims, lease.looked, 5 * SECOND)).toBe(true);
});
