import { describe, expect, test } from "bun:test";
import type { RoleClaimAnswer, RoleLeaseRead } from "@legion/contracts/envoy-native";
import {
  again,
  claimAgain,
  claimAnswered,
  connected,
  type Definite,
  giveUp,
  heartbeat,
  holderBy,
  type Lease,
  type LeaseCall,
  type LeaseChange,
  newLease,
  nextCall,
  notAllowed,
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
  readonly calls: string[] = [];
  readonly told: string[] = [];
  readonly mail: string[] = [];
  #epoch = 0n;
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

  run(): this {
    for (let step = 0; ; step += 1) {
      if (step > 50) throw new Error("the lease goes round without a pause");
      if (this.lease.open !== undefined) return this;
      const { call } = nextCall(this.lease, this.now, true);
      if (call === undefined) return this;
      this.#send(call);
    }
  }

  repeat(): this {
    const { open } = this.lease;
    if (open === undefined) throw new Error("no call about the role is open");
    this.#send(again(open, this.lease, this.now, true));
    return this.run();
  }

  #send(call: LeaseCall): void {
    this.lease = sent(this.lease, call, this.now);
    this.calls.push(textOf(call));
    if (!this.#silent.has(call.verb)) this.answer(call);
  }

  answer(call: LeaseCall): this {
    if (call.verb === "claim")
      return this.take(claimAnswered(this.lease, this.claim(call), this.now, least));
    if (call.verb === "read")
      return this.take(readAnswered(this.lease, this.read(), this.now, least));
    this.release(call.epoch, call.mode === "hand_back");
    return this.take(released(this.lease, this.now));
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
    if (!free && !forced)
      return { result: "refused", reason: "held_by_other", holder: holderOf(held) };
    this.someone(ME.session, process);
    return { result: "held", holder_epoch: this.#epoch };
  }

  read(): Definite<RoleLeaseRead> {
    const { held } = this;
    if (held === undefined) return { result: this.allowed ? "no_lease" : "not_allowed" };
    if (!this.allowed && held.session !== ME.session) return { result: "not_allowed" };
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
    if (change.mail !== undefined) this.mail.push(change.mail);
    return this;
  }

  wait(ms: number): this {
    const until = this.now + ms;
    for (;;) {
      this.run();
      const { at } = nextCall(this.lease, this.now, true);
      if (at === undefined || at > until || this.lease.open !== undefined) break;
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

function idOf({ session, process }: typeof ME) {
  return { session, client_instance_id: process };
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
    expect([taken.calls, taken.told, taken.mail]).toEqual([["claim soft"], ["lost s2"], []]);
    expect(taken.wait(MINUTE).since()).toEqual(["claim soft"]);
  });

  test("K2: while the process before it counts as live the role is pending, and claims go with growing waits", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start();
    const at: number[] = [];
    for (let i = 0; i < 6; i += 1) {
      const { at: next = 0 } = nextCall(desk.lease, desk.now, true);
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
    desk.lease = take(desk.lease, 1n);
    desk.run().silent().someone("s3").repeat();
    expect(desk.calls).toEqual(["claim hard if 1", "claim hard if 1"]);
    expect([desk.held?.session, desk.told]).toEqual(["s3", ["lost s3"]]);
  });

  test("K4: without an epoch it does not go again by itself, but reads the holder first", () => {
    const desk = new Desk().someone("s2").silent("claim");
    desk.lease = take(desk.lease, undefined);
    desk.run().silent().someone("s3").repeat();
    expect(desk.calls).toEqual(["claim hard", "read"]);
    expect([desk.held?.session, desk.told]).toEqual(["s3", ["lost s3"]]);
  });

  test("K5 and K7: a claim waits for the end of the release, and gives a higher epoch", () => {
    for (const mode of ["release", "hand_back"] as const) {
      const desk = new Desk().start().silent("release");
      desk.lease = giveUp(desk.lease, mode);
      desk.run().start();
      expect(desk.since()).toEqual(["claim soft", `${mode} 1`]);
      desk.silent().repeat();
      expect(desk.since()).toEqual([`${mode} 1`, "claim soft"]);
      expect(desk.lease.epoch).toBe(2n);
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
    desk.lease = giveUp(desk.lease, "release");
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
    expect(desk.beat().since()).toEqual(["read", "claim soft"]);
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
      const { epoch } = desk.lease;
      if (epoch === undefined) throw new Error("not held");
      desk.take(claimAgain(desk.lease, desk.now, least));
      const { call, at = desk.now } = nextCall(desk.lease, desk.now, true);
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
    ["the host's word", (desk: Desk) => want(desk.lease, desk.now)],
    ["a heartbeat", (desk: Desk) => heartbeat({ ...desk.lease, rightsAt: desk.now }, desk.now)],
  ] as const) {
    for (const isBefore of [true, false]) {
      test(`rule 10: a claim after no_lease counts where ${reason} came ${isBefore ? "before" : "after"} that`, () => {
        const desk = new Desk().start();
        desk.held = undefined;
        if (isBefore) desk.lease = due(desk);
        desk.lease = { ...desk.lease, open: { verb: "read" } };
        desk.answer({ verb: "read" });
        if (!isBefore) desk.lease = due(desk);
        expect(desk.run().since()).toEqual(["claim soft", "claim soft"]);
        desk.held = undefined;
        desk.take(claimAgain(desk.lease, desk.now, least));
        expect(nextCall(desk.lease, desk.now, true)).toEqual({ at: desk.now + 5 * SECOND });
      });
    }
  }

  for (const [what, comes] of [
    ["new connection", connected],
    ["heartbeat", heartbeat],
  ] as const) {
    test(`rule 10: a ${what} does not shorten the pause after claim_again`, () => {
      const desk = new Desk().start();
      for (let i = 0; i < 2; i += 1) {
        desk.held = undefined;
        desk.take(claimAgain(desk.lease, desk.now, least)).run();
      }
      desk.since();
      desk.wait(SECOND).lease = comes(desk.lease, desk.now);
      expect(desk.wait(3 * SECOND).since()).toEqual([]);
      expect(desk.wait(SECOND).since()).toEqual(["claim soft"]);
    });

    test(`a ${what} brings no claim for a role that waits for its release`, () => {
      const desk = new Desk().start();
      desk.lease = comes(giveUp(desk.lease, "release"), desk.now);
      desk.since();
      expect(desk.wait(MINUTE).since()).toEqual(["release 1"]);
      expect(desk.held).toBeUndefined();
    });
  }

  test("K11: a role that the host lets go while its claim has no answer is not claimed again, but looked for and released", () => {
    const desk = new Desk().silent("claim").start();
    desk.claim({ verb: "claim", mode: "soft" });
    desk.lease = giveUp(desk.lease, "release");
    desk.silent().run().repeat();
    expect(desk.calls).toEqual(["claim soft", "read", "release 1"]);
    expect(desk.told).toEqual([]);
  });

  test("K11: the answer to such a claim leaves the session without the role", () => {
    const desk = new Desk().silent("claim").start();
    desk.lease = giveUp(desk.lease, "release");
    desk.silent();
    if (desk.lease.open !== undefined) desk.answer(desk.lease.open).run();
    expect(desk.calls).toEqual(["claim soft", "release 1"]);
    expect([desk.told, desk.mail]).toEqual([[], ["hold", "lose"]]);
  });

  test("K11: a pending role that the host lets go is not claimed again", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().lease = giveUp(desk.lease, "release");
    expect(desk.wait(MINUTE).since()).toEqual(["claim soft"]);
  });

  test("K12: a late claim_again for a role that the host has let go brings no claim", () => {
    const desk = new Desk().start();
    desk.lease = giveUp(desk.lease, "release");
    desk.take(claimAgain(desk.lease, desk.now, least));
    expect(desk.wait(MINUTE).since()).toEqual(["claim soft"]);
    expect(desk.lease.epoch).toBeUndefined();
  });

  test("K13: a claim by force goes after the open read, whose earlier holder does not end the new hold", () => {
    const desk = new Desk().someone("s2").start().silent("read").beat();
    desk.lease = take(desk.lease, 1n);
    desk.run();
    expect(desk.since()).toEqual(["claim soft", "read"]);
    desk.silent().repeat();
    expect(desk.since()).toEqual(["read", "claim hard if 1"]);
    expect(desk.told).toEqual(["lost s2", "held"]);
  });
});

test("E3: the release waits for the last receipt", () => {
  const desk = new Desk().start();
  const leaving = giveUp(desk.lease, "release");
  expect(nextCall(leaving, desk.now, false)).toEqual({});
  expect(nextCall(leaving, desk.now, true).call).toEqual({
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
  expect([desk.start().lease.epoch, desk.told, desk.mail]).toEqual([
    3n,
    ["held"],
    ["hold", "hold"],
  ]);
});

test("a heartbeat during an open read asks for no second one", () => {
  const desk = new Desk().start().silent("read").beat().beat();
  desk.silent();
  if (desk.lease.open !== undefined) desk.answer(desk.lease.open).run();
  expect(desk.calls).toEqual(["claim soft", "read"]);
});

describe("a loss", () => {
  test("C4: three claim_again lead to one claim, and nothing names the old epoch before its answer", () => {
    const desk = new Desk().start().silent("claim");
    desk.held = undefined;
    for (let i = 0; i < 3; i += 1) {
      desk.take(claimAgain(desk.lease, desk.now, least)).run();
    }
    expect(desk.since()).toEqual(["claim soft", "claim soft"]);
    expect(desk.lease.stale).toBe(true);
    desk.silent().someone("s2").repeat();
    expect(desk.wait(MINUTE).since()).toEqual(["claim soft"]);
    expect(desk.told).toEqual(["held", "lost s2"]);
    expect(desk.mail).toEqual(["hold", "lose"]);
  });

  test("C4: another claim_again does not put off the claim that waits", () => {
    const desk = new Desk().start();
    desk.take(claimAgain(desk.lease, desk.now, least)).run();
    desk.take(claimAgain(desk.lease, desk.now, least));
    const due = nextCall(desk.lease, desk.now, true).at;
    expect(due).toBeGreaterThan(desk.now);
    desk.now += SECOND;
    desk.take(claimAgain(desk.lease, desk.now, least));
    expect(nextCall(desk.lease, desk.now, true).at).toBe(due);
  });

  test("a role that is wanted again before its release is claimed after it, also under new rights", () => {
    const desk = new Desk().start();
    desk.lease = rightsChanged(want(giveUp(desk.lease, "release"), desk.now), desk.now);
    expect(desk.run().calls).toEqual(["claim soft", "release 1", "claim soft"]);
  });

  test("a claim after claim_again that gives the same epoch lets the mail go on", () => {
    const desk = new Desk().start();
    desk.take(claimAgain(desk.lease, desk.now, least)).run();
    expect([desk.lease.epoch, desk.lease.stale]).toEqual([1n, false]);
    expect(desk.mail).toEqual(["hold", "hold"]);
  });

  test("C6: superseded by another process of the session is pending, after one read", () => {
    const desk = new Desk().start().someone(ME.session, "p2");
    desk.otherProcessLives = true;
    desk.since();
    desk.take(superseded(desk.lease, desk.now)).run();
    expect(desk.since()).toEqual(["read"]);
    expect(desk.told).toEqual(["held", "pending"]);
    expect(desk.mail).toEqual(["hold", "lose"]);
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
      desk.take(superseded(desk.lease, desk.now));
      expect(desk.told).toEqual(["held"]);
      desk.run().wait(MINUTE);
      expect(desk.since()).toEqual(["read"]);
      expect(desk.told).toEqual(["held", word]);
    }
  });

  test("rule 8: after 5 seconds without an answer the host is told once that the role is gone", () => {
    const desk = new Desk().start().someone("s2").silent("read");
    desk.take(superseded(desk.lease, desk.now)).run();
    expect(holderBy(desk.lease, 5 * SECOND - 1).tell).toEqual([]);
    desk.now = 5 * SECOND;
    desk.take(holderBy(desk.lease, desk.now));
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
    page.take(notAllowed(page.lease)).run();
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
    expect(desk.lease.epoch).toBe(1n);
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
    desk.lease = giveUp(desk.lease, "hand_back");
    desk.run().since();
    desk.lease = rightsChanged(desk.lease, desk.now);
    expect(desk.run().since()).toEqual([]);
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
    release.lease = giveUp(release.lease, "hand_back");
    expect(changed(release.run())).toEqual(["claim soft", "hand_back 1", "hand_back 1"]);
  });

  test("a claim that the host no longer wants is looked for in place of going again", () => {
    const desk = new Desk().silent("claim").start();
    desk.lease = giveUp(desk.lease, "release");
    expect(changed(desk)).toEqual(["claim soft", "read"]);
  });

  for (const [what, seen] of [
    ["an epoch", 1n],
    ["no epoch", undefined],
  ] as const) {
    test(`a claim by force that saw ${what} still goes after the refusal of an earlier claim, also under new rights`, () => {
      const late = new Desk().someone("s2").silent("claim").start();
      late.lease = take(late.lease, seen);
      late.since();
      late.silent().answer({ verb: "claim", mode: "soft" }).run();
      const hard = seen === undefined ? "claim hard" : `claim hard if ${seen}`;
      expect(late.since()).toEqual([hard]);
      expect(late.told).toEqual(["lost s2", "held"]);

      const rights = new Desk().someone("s2").silent("claim").start();
      rights.lease = take(rights.lease, seen);
      rights.lease = rightsChanged(rights.lease, rights.now);
      rights.since();
      expect(rights.silent().run().since()).toEqual([hard]);
      expect(rights.told.at(-1)).toBe("held");
    });
  }

  test("a claim by force goes again with the epoch that the host named last", () => {
    for (const later of [undefined, 2n]) {
      const desk = new Desk().someone("s2").silent("claim");
      desk.lease = take(desk.lease, 1n);
      desk.run();
      if (later !== undefined) desk.lease = take(desk.lease, later);
      desk.lease = rightsChanged(desk.lease, desk.now);
      expect(desk.run().since()).toEqual(["claim hard if 1", `claim hard if ${later ?? 1n}`]);
    }
  });

  test("K4: a claim by force that saw no epoch does not go again", () => {
    const desk = new Desk().someone("s2").silent("claim");
    desk.lease = take(desk.lease, undefined);
    expect(changed(desk.run())).toEqual(["claim hard", "read"]);
    expect(desk.told).toEqual(["lost s2"]);
  });

  test("rule 8: a role that another session has is not claimed under the new rights", () => {
    const desk = new Desk().start().someone("s2");
    desk.take(superseded(desk.lease, desk.now)).run().since();
    expect(changed(desk)).toEqual([]);
    expect(desk.told).toEqual(["held", "lost s2"]);
  });

  test("K14: a claim that is answered after the word lost gives the role back without a word", () => {
    const desk = new Desk().start().silent("claim");
    desk.lease = connected(desk.lease, desk.now);
    desk.run().take(superseded(desk.lease, desk.now));
    desk.now += 5 * SECOND;
    desk.take(holderBy(desk.lease, desk.now)).since();
    const { open } = desk.lease;
    if (open === undefined) throw new Error("no claim is open");
    desk.held = undefined;
    desk.silent().answer(open).run();
    expect(desk.since()).toEqual(["release 2", "read"]);
    expect([desk.told, desk.held]).toEqual([["held", "lost ?"], undefined]);
  });

  test("A8 and K14: a claim refused after the loss or the release still leaves no lease behind", () => {
    for (const end of [
      (desk: Desk) => {
        desk.take(superseded(desk.lease, desk.now));
        desk.now += 5 * SECOND;
        desk.take(holderBy(desk.lease, desk.now));
      },
      (desk: Desk) => {
        desk.lease = giveUp(desk.lease, "release");
      },
    ]) {
      const desk = new Desk().start().silent("claim", "release");
      desk.lease = connected(desk.lease, desk.now);
      desk.run();
      end(desk);
      desk.claim({ verb: "claim", mode: "soft" }, "p2");
      desk.claim({ verb: "claim", mode: "soft" });
      const { open } = desk.lease;
      if (open === undefined) throw new Error("no claim is open");
      desk.silent().allowed = false;
      desk.answer(open).run();
      expect(desk.held).toBeUndefined();
      expect(desk.told).not.toContain("not-allowed");
    }
  });

  test("K14: what the host asks for after the loss is still its request under new rights", () => {
    for (const ask of [(lease: Lease) => want(lease, 0), (lease: Lease) => take(lease, 1n)]) {
      const desk = new Desk().start().silent("claim", "read");
      desk.run().take(superseded(desk.lease, desk.now));
      desk.lease = ask(desk.lease);
      desk.run();
      desk.lease = rightsChanged(desk.lease, desk.now);
      desk.now += 5 * SECOND;
      desk.take(holderBy(desk.lease, desk.now)).run();
      desk.held = undefined;
      desk.silent().repeat();
      expect(desk.told).toEqual(["held", "lost ?", "held"]);
    }
  });

  test("rule 8: after superseded the read still comes before any claim", () => {
    const desk = new Desk().start().someone("s2").silent("read");
    desk.take(superseded(desk.lease, desk.now)).run().since();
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
    expect(desk.run().since()).toEqual([]);
  });
});

describe("the host's request", () => {
  const opened = (desk: Desk, verb: "claim" | "release") => {
    const { open } = desk.lease;
    if (open?.verb !== verb) throw new Error(`no ${verb} is open`);
    return open;
  };
  const answered = (desk: Desk, answer: Definite<RoleClaimAnswer>) =>
    desk
      .take(claimAnswered(desk.lease, answer, desk.now, least))
      .silent()
      .run();
  const readAs = (desk: Desk, answer: Definite<RoleLeaseRead>) =>
    desk
      .take(readAnswered(desk.lease, answer, desk.now, least))
      .silent()
      .run();
  const reconnected = () => {
    const desk = new Desk().start().silent("claim");
    desk.lease = connected(desk.lease, desk.now);
    desk.run().since();
    return { desk, late: { result: "held", holder_epoch: 1n } as const };
  };

  test("the answer to an older claim does not end it", () => {
    const wish = reconnected();
    wish.desk.someone("s2").held = undefined;
    wish.desk.lease = want(wish.desk.lease, wish.desk.now);
    expect(answered(wish.desk, wish.late).since()).toEqual(["claim soft"]);
    const force = reconnected();
    force.desk.someone("s2");
    force.desk.lease = take(force.desk.lease, 2n);
    expect(answered(force.desk, force.late).since()).toEqual(["claim hard if 2"]);
    for (const { desk } of [wish, force]) {
      expect([desk.held?.session, desk.lease.epoch]).toEqual([ME.session, 3n]);
      expect(desk.told.at(-1)).toBe("held");
    }
  });

  test("K4: the read in place of a claim by force without an epoch ends that claim, also beside an old epoch", () => {
    const forced = () => {
      const desk = new Desk().start().silent("claim", "read");
      desk.lease = take(desk.lease, undefined);
      return desk.run().repeat();
    };
    const free = forced();
    free.someone("s2").held = undefined;
    free.since();
    readAs(free, { result: "lease", holder: null, holder_epoch: 2n });
    expect([free.since(), free.told]).toEqual([["claim soft"], ["held", "held"]]);
    expect(free.mail).toEqual(["hold", "lose", "hold"]);
    const own = forced();
    own.silent().since();
    readAs(own, own.read());
    expect([own.since(), own.told]).toEqual([["claim soft"], ["held", "held"]]);
    own.someone("s2").take(superseded(own.lease, own.now));
    own.run();
    expect([own.since(), own.told.at(-1)]).toEqual([["read"], "lost s2"]);
  });

  test("A1: a role that the rights refuse goes by release, also after a hand-back", () => {
    const claimed = new Desk().silent("claim").start();
    claimed.claim({ verb: "claim", mode: "soft" });
    claimed.allowed = false;
    claimed.lease = giveUp(claimed.lease, "hand_back");
    claimed.since();
    answered(claimed, { result: "refused", reason: "not_allowed" });
    expect(claimed.since()).toEqual(["read", "release 1"]);
    const open = new Desk().start().silent("release");
    open.lease = giveUp(open.lease, "hand_back");
    open.run().allowed = false;
    open.take(notAllowed(open.lease)).silent().since();
    expect(open.repeat().since().slice(0, 1)).toEqual(["release 1"]);
  });

  test("K20: a claim by force whose end the host has heard does not go under new rights", () => {
    const desk = new Desk().start().someone("s2").silent("claim");
    desk.lease = take(desk.lease, 2n);
    desk.run().allowed = false;
    desk.lease = rightsChanged(desk.lease, desk.now);
    desk.run().take(notAllowed(desk.lease)).since();
    desk.allowed = true;
    desk.lease = rightsChanged(desk.lease, desk.now);
    desk.silent().run();
    expect(desk.since().filter((call) => call.startsWith("claim hard"))).toEqual([]);
    expect([desk.held?.session, desk.told]).toEqual(["s2", ["held", "not-allowed", "lost s2"]]);
  });

  test("its end is told also after the same word for an older loss, and so is another holder", () => {
    const lost = new Desk().start().someone("s2").silent("read");
    lost.take(superseded(lost.lease, lost.now)).run();
    lost.lease = want(lost.lease, lost.now);
    lost.now += 5 * SECOND;
    lost.take(holderBy(lost.lease, lost.now)).someone("s3").silent().repeat().run();
    expect(lost.told).toEqual(["held", "lost ?", "lost s3"]);
    const older = new Desk().silent("claim").start();
    older.lease = want(older.lease, older.now);
    answered(older.someone("s2"), {
      result: "refused",
      reason: "held_by_other",
      holder: holderOf({ session: "s3", process: "x", epoch: 1n, handedBack: false }),
    });
    expect(older.told).toEqual(["lost s3", "lost s2"]);
  });

  test("K8: no later claim names the session before, also where a read has found the hold", () => {
    const desk = new Desk().silent("claim");
    desk.lease = want(desk.lease, desk.now, "s0");
    desk.run().claim(opened(desk, "claim") as Extract<LeaseCall, { verb: "claim" }>);
    desk.lease = giveUp(desk.lease, "release");
    desk.silent().repeat().since();
    expect(desk.held).toBeUndefined();
    expect(desk.start().since()).toEqual(["claim soft"]);
  });

  test("K2: a new pending time starts at five seconds again", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().wait(5 * MINUTE).otherProcessLives = false;
    desk.wait(2 * MINUTE).now += 60 * MINUTE;
    desk.someone(ME.session, "p0").otherProcessLives = true;
    desk.lease = connected(desk.lease, desk.now);
    desk.run();
    expect(desk.told).toEqual(["pending", "held", "pending"]);
    expect((nextCall(desk.lease, desk.now, true).at ?? 0) - desk.now).toBe(5 * SECOND);
  });

  test("K2: the claims after lost leases do not lengthen the first wait of a pending role", () => {
    const desk = new Desk().start();
    desk.someone(ME.session, "p0").otherProcessLives = true;
    desk.take(claimAgain(desk.lease, desk.now, least)).run();
    expect(desk.told).toEqual(["held", "pending"]);
    expect((nextCall(desk.lease, desk.now, true).at ?? 0) - desk.now).toBe(5 * SECOND);
  });

  test("K8: a claim by force before the first answer still names the session before", () => {
    const desk = new Desk().silent("claim");
    desk.lease = want(desk.lease, desk.now, "s0");
    desk.run().lease = take(desk.lease, 1n);
    expect(desk.repeat().calls).toEqual(["claim soft after s0", "claim hard if 1 after s0"]);
  });

  test("E3: a role that is handed back and wanted again before its release goes by hand back", () => {
    const desk = new Desk().start();
    desk.lease = giveUp(desk.lease, "hand_back");
    expect(desk.start().since()).toEqual(["claim soft", "hand_back 1", "claim soft"]);
    expect(desk.told).toEqual(["held", "held"]);
  });

  test("a role that the host knows as lost is not claimed under new rights", () => {
    const desk = new Desk().someone("s2").start();
    desk.lease = rightsChanged(desk.lease, desk.now);
    expect(desk.run().since()).toEqual(["claim soft"]);
    expect(desk.told).toEqual(["lost s2"]);
  });

  test("K4: new rights while the holder is read for a claim by force without an epoch read it again", () => {
    const desk = new Desk().someone("s2").silent("claim", "read");
    desk.lease = take(desk.lease, undefined);
    desk.run().repeat().lease = rightsChanged(desk.lease, desk.now);
    expect(desk.run().calls).toEqual(["claim hard", "read", "read"]);
  });

  test("K10: the claims of a pending role do not lengthen the waits after lost leases", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().wait(75 * SECOND).otherProcessLives = false;
    desk.wait(MINUTE).since();
    desk.held = undefined;
    desk.take(claimAgain(desk.lease, desk.now, least)).run();
    expect([desk.told, desk.since()]).toEqual([["pending", "held"], ["claim soft"]]);
  });

  test("a role that was never claimed is not looked for", () => {
    expect(nextCall(heartbeat(newLease(ME), 0), 0, true)).toEqual({});
  });

  test("a lease that a late claim gave is looked for again where the host gives the role up first", () => {
    const now = 13 * MINUTE;
    const claimed = sent(take(newLease(ME), undefined), { verb: "claim", mode: "hard" }, 0);
    const found = readAnswered(
      sent(claimed, { verb: "read" }, now),
      { result: "lease", holder: { ...holderOf(undefined), ...idOf(ME) }, holder_epoch: 1n },
      now,
      least
    );
    const looked = heartbeat(giveUp(found.lease, "release"), now);
    expect(nextCall(looked, now, true)).toEqual({ call: { verb: "read" } });
  });

  test("a newer epoch of a role that is on its way out is read from the start, and then released", () => {
    const desk = new Desk().start();
    const leaving = giveUp(desk.lease, "release");
    desk.someone(ME.session, ME.process);
    const found = readAnswered(sent(leaving, { verb: "read" }, 0), desk.read(), 0, least);
    expect(found.mail).toBe("hold");
    expect(nextCall(found.lease, 0, true)).toEqual({
      call: { verb: "release", epoch: 2n, mode: "release" },
    });
  });

  test("K2: a read in between leaves the next claim of a pending role where it was", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().wait(20 * SECOND);
    const { at } = nextCall(desk.lease, desk.now, true);
    desk.now += SECOND;
    expect(desk.beat().calls.at(-1)).toBe("read");
    expect(nextCall(desk.lease, desk.now, true).at).toBe(at);
  });

  test("a release of an epoch that is gone meanwhile does not go again", () => {
    const desk = new Desk().start().silent("release");
    desk.lease = giveUp(desk.lease, "release");
    desk.run().take(superseded(desk.lease, desk.now));
    expect([desk.lease.open, nextCall(desk.lease, desk.now, true)]).toEqual([undefined, {}]);
  });

  test("K10: a second word of the same loss does not start the growing waits again", () => {
    const most = () => 1;
    const desk = new Desk().start();
    const waits: number[] = [];
    for (let i = 0; i < 7; i += 1) {
      desk.take(claimAgain(desk.lease, desk.now, most));
      const { at = desk.now } = nextCall(desk.lease, desk.now, true);
      waits.push((at - desk.now) / SECOND);
      if (at - desk.now > MINUTE) {
        desk.now += 61 * SECOND;
        desk.take(claimAgain(desk.lease, desk.now, most));
      }
      desk.now = at;
      desk.run();
    }
    expect(waits).toEqual([0, 6.25, 12.5, 25, 50, 75, 75]);
  });

  test("E3: a role that is wanted again before the open claim has its answer is not released", () => {
    const desk = new Desk().silent("claim").start();
    desk.lease = giveUp(desk.lease, "release");
    desk.lease = want(desk.lease, desk.now);
    expect(desk.silent().repeat().since()).toEqual(["claim soft", "claim soft"]);
  });

  test("K9: a release that goes again has the host's last word, also while its calls are open", () => {
    const desk = new Desk().start().silent("release");
    desk.lease = giveUp(desk.lease, "release");
    desk.run().lease = giveUp(desk.lease, "hand_back");
    const { open } = desk.lease;
    expect(open && again(open, desk.lease, desk.now, false)).toEqual({
      verb: "release",
      epoch: 1n,
      mode: "hand_back",
    });
  });

  test("E3: a claim of a held role that has no answer gives way to the host's release", () => {
    const desk = new Desk().start().silent("claim");
    desk.lease = connected(desk.lease, desk.now);
    desk.run().lease = giveUp(desk.lease, "release");
    expect(desk.repeat().since()).toEqual(["claim soft", "claim soft", "release 1"]);
  });

  test("A1: a role that is held again after a refusal goes by the host's word", () => {
    const desk = new Desk().start();
    desk.take(notAllowed(desk.lease)).run().start();
    desk.lease = giveUp(desk.lease, "hand_back");
    expect(desk.run().since().at(-1)).toBe("hand_back 2");
  });

  test("a grant settles what else was due: a read, a claim after lost leases, and the word lost", () => {
    const renewing = () => {
      const desk = new Desk().start().silent("claim");
      desk.lease = connected(desk.lease, desk.now);
      return desk.run();
    };
    const granted = (desk: Desk) => {
      const { open } = desk.lease;
      if (open === undefined) throw new Error("no claim is open");
      desk.since();
      return desk.silent().answer(open).run();
    };
    const stale = renewing().beat();
    stale.take(claimAgain(stale.lease, stale.now, least));
    expect(granted(stale).since()).toEqual([]);
    expect(nextCall(stale.lease, stale.now + MINUTE, true)).toEqual({});
    const passed = renewing();
    granted(passed.take(superseded(passed.lease, passed.now)));
    passed.take(holderBy(passed.lease, passed.now + MINUTE));
    expect(passed.told).toEqual(["held"]);
  });

  test("K9: a late epoch goes again by the first release's word once the host wants the role", () => {
    const desk = new Desk().silent("claim").start().silent("release");
    const { open } = desk.lease;
    desk.lease = giveUp(desk.lease, "hand_back");
    desk.lease = { ...desk.lease, leaving: undefined };
    if (open !== undefined) desk.answer(open).run();
    desk.lease = want(desk.lease, desk.now);
    expect(desk.repeat().since()).toEqual(["claim soft", "hand_back 1", "hand_back 1"]);
  });

  test("a lease that is gone needs no release", () => {
    for (const gone of [claimAgain, superseded]) {
      const desk = new Desk().start();
      desk.lease = giveUp(desk.lease, "release");
      desk.take(gone(desk.lease, desk.now, least)).run();
      expect(desk.since()).toEqual(["claim soft"]);
    }
  });

  test("A1: a claim that waits does not go once the rights refuse the role", () => {
    const desk = new Desk().someone(ME.session, "p0");
    desk.otherProcessLives = true;
    desk.start().take(notAllowed(desk.lease));
    desk.allowed = false;
    expect(desk.wait(5 * MINUTE).since()).toEqual(["claim soft", "read"]);
  });

  test("K8: each claim names the session before until the role is held, whatever the host has said", () => {
    const desk = new Desk().someone("s2");
    desk.lease = want(desk.lease, desk.now, "s0");
    desk.run().start();
    desk.lease = giveUp(desk.lease, "release");
    desk.held = undefined;
    desk.start();
    desk.lease = giveUp(desk.lease, "release");
    desk.run().start();
    expect(desk.since()).toEqual([
      "claim soft after s0",
      "claim soft after s0",
      "claim soft after s0",
      "release 2",
      "claim soft",
    ]);
  });
});
