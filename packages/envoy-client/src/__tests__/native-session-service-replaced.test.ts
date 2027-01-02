import { describe, expect, test } from "bun:test";
import {
  at,
  bench,
  SESSION as C,
  digest,
  numbers,
  type Program,
  rightsTo,
  START,
  sessionNo,
  A as T,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

const A = sessionNo(1);
const B = sessionNo(2);
const D = sessionNo(3);
const E = sessionNo(4);
const RIGHTS = rightsTo("ACME");
const MINUTE = 60_000;
const DIRECT = { origin_subject: `notifications.agent.${A}` };

const from = ({ copies }: Awaited<ReturnType<Program["page"]>>) =>
  copies.map(({ session, seq }) => [session, Number(seq)]);
const through = (page: Awaited<ReturnType<Program["page"]>>) =>
  Object.fromEntries([...page.through].map(([session, { seq }]) => [session, Number(seq)]));

/** A has ended with `mail` unread messages, and C has signed in with its name. */
async function replacedBy(mail = 2) {
  const all = bench();
  all.service.predecessor(A, "live", RIGHTS);
  for (let n = 1; n <= mail; n++) all.storeFor(A, n);
  all.service.predecessor(A, "ended", RIGHTS);
  const answer = await all.program.replaces([A]);
  return { ...all, answer };
}

describe("a session whose predecessor has ended", () => {
  test("is told taken, and reads the predecessor's mail before its own", async () => {
    const { program, answer, store } = await replacedBy();
    expect(answer.replaced).toEqual(new Map([[A, { status: "taken" }]]));
    store(3);
    const page = await program.page();
    expect(from(page)).toEqual([
      [A, 1],
      [A, 2],
      [C, 3],
    ]);
    expect([page.more, page.gaps]).toEqual([false, []]);
    expect(through(page)).toEqual({ [A]: 2, [C]: 3 });
    expect(Object.fromEntries((await program.known()).newest)).toEqual({ [A]: 2n, [C]: 3n });
  });

  test("confirms both mailboxes in one receipt, and then reads its own alone", async () => {
    const { program, store } = await replacedBy();
    store(3);
    expect(await program.places({ [A]: at(1, 2), [C]: at(3, 6) })).toEqual(
      new Map([
        [C, at(3, 6)],
        [A, at(1, 2)],
      ])
    );
    expect(from(await program.page())).toEqual([[A, 2]]);
    await program.places({ [A]: at(2, 3) });
    expect(through(await program.page())).toEqual({ [C]: 3 });
    expect([...(await program.known()).newest.keys()]).toEqual([C]);
    expect([...((await program.places({})) as Map<string, unknown>).keys()]).toEqual([C]);
  });
});

describe("what becomes of each name", () => {
  test("later while the predecessor lives, and a heartbeat names its mailbox once it is gone", async () => {
    const { program, service, storeFor, store, pass } = bench();
    service.predecessor(A, "suspended", RIGHTS);
    storeFor(A, 1);
    const { replaced } = await program.replaces([A]);
    expect(replaced).toEqual(new Map([[A, { status: "later" }]]));
    store(2);
    expect(through(await program.page())).toEqual({ [C]: 2 });
    await pass(4 * MINUTE);
    await program.known();
    await pass(MINUTE);
    expect((await program.known()).newest.get(A)).toBe(1n);
    expect(from(await program.page({ after: { [C]: 2 } }))).toEqual([[A, 1]]);
  });

  test("held where another session has its mail, and by whom", async () => {
    const { program, service, storeFor } = bench();
    service.predecessor(D, "live", RIGHTS);
    storeFor(D, 1);
    service.predecessor(D, { heldBy: E }, RIGHTS);
    const { replaced } = await program.replaces([D]);
    expect(replaced).toEqual(new Map([[D, { status: "held", by: E }]]));
    expect(from(await program.page())).toEqual([]);
  });

  test("a name whose mail leads to another of the names hears what that one hears", async () => {
    for (const situation of ["gone", "live"] as const) {
      const { program, service, storeFor } = bench();
      service.predecessor(A, "live", RIGHTS);
      storeFor(A, 1);
      service.predecessor(B, "live", RIGHTS);
      storeFor(B, 2);
      service.predecessor(A, { heldBy: B }, RIGHTS);
      service.predecessor(B, situation, RIGHTS);
      const { replaced } = await program.replaces([A, B]);
      const status = situation === "gone" ? "taken" : "later";
      expect([replaced?.get(A), replaced?.get(B)]).toEqual([{ status }, { status }]);
      const mail = new Map(from(await program.page()) as [string, number][]);
      expect(mail).toEqual(
        new Map<string, number>(
          situation === "gone"
            ? [
                [A, 1],
                [B, 2],
              ]
            : []
        )
      );
    }
  });

  test("unknown for a session that never was, and for one of another person", async () => {
    const { program, service, storeFor } = bench();
    service.predecessor(B, "unknown", RIGHTS);
    storeFor(B, 1);
    const { replaced } = await program.replaces([A, B]);
    expect(replaced).toEqual(
      new Map([
        [A, { status: "unknown" }],
        [B, { status: "unknown" }],
      ])
    );
    expect(through(await program.page())).toEqual({ [C]: 0 });
  });

  test("try_again beside a stored list, and the repeat without a sign-in settles the name", async () => {
    const { program, service, storeFor } = bench();
    service.predecessor(A, "gone", RIGHTS);
    storeFor(A, 1);
    service.sayReplaced(A, { status: "try_again", retry_after_ms: 5_000 });
    const { replaced, list } = await program.replaces([A]);
    expect(replaced?.get(A)).toEqual({ status: "try_again", retry_after_ms: 5_000 });
    service.sayReplaced(A);
    const again = await program.stored({ start: false, base: list, replaces: [A] });
    expect(again.replaced?.get(A)).toEqual({ status: "taken" });
    expect(again.list.list_id).toBe(list.list_id);
    expect(from(await program.page())).toEqual([[A, 1]]);
  });

  test("the names that no longer count stand in each later list", async () => {
    const { program, service } = bench();
    const { list } = await program.replaces([]);
    service.leaveOut(C, 12, START);
    const next = await program.stored({ base: list, replaces: [A] });
    expect(next.list).toMatchObject({ left_out: 12n, left_out_since: START });
    const many = Array.from({ length: 1_000 }, (_, n) => sessionNo(n + 16));
    const last = await program.stored({ base: next.list, replaces: many });
    expect(last.list).toMatchObject({ left_out: 13n, left_out_since: START });
  });
});

describe("a replaced session that runs again", () => {
  test("gets its mail back by its sign-in, with the word of where it went", async () => {
    const all = bench();
    const { program, service, storeFor, another, pass } = all;
    const before = another(A);
    const own = await before.signIn([T]);
    await before.beat();
    for (let n = 1; n <= 3; n++) storeFor(A, n);
    await pass(6 * MINUTE);
    const at0 = all.clock.now();
    expect((await program.replaces([A])).replaced?.get(A)).toEqual({ status: "taken" });
    await program.beat();
    await program.places({ [A]: at(1, 2) });

    expect(await before.mail()).toEqual(TRY_AGAIN);
    expect(await before.known()).toMatchObject({ replaces_wanted: true, list_write: own.write });
    expect(await before.list({ start: false, base: own, add: ["notifications.a.b"] })).toEqual(
      TRY_AGAIN
    );
    const { list } = await before.stored({ base: own });
    expect(list.topics).toEqual([T]);
    const page = await before.page();
    expect(
      page.copies.map((copy) => "handled_elsewhere" in copy && copy.handled_elsewhere)
    ).toEqual(["yes", "no", "no"]);
    expect(page.gaps).toMatchObject([{ kind: "went_to", session: A, to: C, since: at0 }]);
    expect((await before.known()).replaces_wanted).toBe(false);

    expect(through(await program.page({ after: { [A]: 1 } }))).toEqual({ [C]: 0 });
    expect([...((await program.places({ [A]: at(3, 4) })) as Map<string, unknown>).keys()]).toEqual(
      [C]
    );
    expect(service.place(A).seq).toBe(0n);
    await before.leave();
    await pass(4 * MINUTE);
    expect((await program.known()).newest.has(A)).toBe(false);
    await pass(MINUTE);
    await program.beat();
    expect((await program.known()).newest.get(A)).toBe(3n);
    expect(from(await program.page())).toEqual([
      [A, 2],
      [A, 3],
    ]);
  });

  test("hears maybe of each event that its reader can have finished in another mailbox, and never of mail to it alone, to a role or with a mention of it", async () => {
    const all = bench();
    const { program, service, another } = all;
    for (const session of [A, B]) service.predecessor(session, "gone", RIGHTS);
    const event = (n: number, more = {}) =>
      service.storeForAll([B, A], { id: digest(n), body: "{}", ...more });
    event(1);
    event(2, DIRECT);
    event(3, { origin_subject: "notifications.role.ACME.reviewer" });
    event(4, { origin_subject: `notifications.dispatch.agent.ACME.${A}` });
    event(5, { mentions: [A] });
    event(6, { mentions: [B], origin_subject: "notifications.envoy.github_rate.core" });
    event(7);
    event(8);
    await program.replaces([B, A]);
    const finished = (await program.page()).copies.find(
      ({ message_id }) => message_id === digest(7)
    );
    if (finished === undefined) throw new Error("no seventh event");
    const { message_id, log_id, log_seq } = finished;
    await program.receipt({ handled: { message_id, log_id, log_seq } });

    const before = another(A);
    await before.stored({ base: service.list(A) ?? null });
    const page = await before.page();
    expect(
      page.copies.map((copy) => "handled_elsewhere" in copy && copy.handled_elsewhere)
    ).toEqual(["maybe", "no", "no", "no", "no", "maybe", "maybe", "no"]);
  });

  test("keeps the higher number of two readers until its own place has reached it", async () => {
    const all = bench();
    const { program, service, another } = all;
    for (const session of [A, B]) service.predecessor(session, "gone", RIGHTS);
    for (const n of [1, 2, 3, 4]) service.storeForAll([A, B, D], { id: digest(n), body: "{}" });
    const finishes = async (reader: Program, n: number) => {
      const copy = (await reader.page()).copies.find(({ message_id }) => message_id === digest(n));
      if (copy === undefined) throw new Error(`no event ${n}`);
      const { message_id, log_id, log_seq } = copy;
      await reader.receipt({ handled: { message_id, log_id, log_seq } });
    };
    const runsAgain = async () => {
      const again = another(A);
      await again.stored({ base: service.list(A) ?? null });
      return again;
    };
    const words = async (reader: Program) =>
      (await reader.page()).copies.map(
        (copy) => "handled_elsewhere" in copy && copy.handled_elsewhere
      );
    await program.replaces([B, A]);
    await finishes(program, 3);
    expect(await words(await runsAgain())).toEqual(["maybe", "maybe", "maybe", "no"]);

    service.predecessor(A, "gone", RIGHTS);
    const second = another(D);
    await second.replaces([A]);
    await finishes(second, 1);
    const last = await runsAgain();
    expect(await words(last)).toEqual(["maybe", "maybe", "maybe", "no"]);
    const noted = () => service.snapshot().records.sessions.get(A)?.former_handled;
    expect(noted()).toBeDefined();
    const third = (await last.page()).copies[2];
    if (third === undefined) throw new Error("no third copy");
    const { seq, log_id, log_seq } = third;
    await last.receipt({ place: { seq, log_id, log_seq } });
    expect([service.place(A).seq, noted()]).toEqual([seq, undefined]);
  });

  test("after its own end it hears no_list, and an end over the handover ends nothing", async () => {
    const all = bench();
    const before = all.another(A);
    const { list_id } = await before.signIn([T]);
    all.storeFor(A, 1);
    await before.end(list_id);
    await before.leave();
    await all.program.replaces([A]);
    expect(await before.end(list_id)).toEqual({ status: "ended" });
    expect(from(await all.program.page())).toEqual([[A, 1]]);
    expect(await before.list()).toMatchObject({ status: "no_list" });
    expect(from(await all.program.page())).toEqual([[A, 1]]);
    await before.stored({ whole: true, add: [T] });
    expect(from(await before.page())).toEqual([[A, 1]]);
  });

  test("once it is gone its mail comes to the successor of the one that had it", async () => {
    const { program, service, storeFor, another, pass } = bench();
    service.predecessor(A, "live", RIGHTS);
    storeFor(A, 1);
    service.predecessor(A, "ended", RIGHTS);
    const { list } = await program.replaces([A]);
    service.predecessor(A, "live", RIGHTS);
    await program.end(list.list_id);
    await program.leave();
    const next = another(E);
    expect((await next.replaces([C])).replaced?.get(C)).toEqual({ status: "taken" });
    service.predecessor(A, "ended", RIGHTS);
    await pass(5 * MINUTE);
    await next.beat();
    expect((await next.known()).newest.get(A)).toBe(1n);
    expect(from(await next.page())).toEqual([[A, 1]]);
  });
});

describe("mail that goes another way", () => {
  test("of two that asked the one that is there gets it, and the other hears where it went", async () => {
    const { program, service, storeFor, another } = bench();
    service.predecessor(A, "live", RIGHTS);
    storeFor(A, 1);
    const other = another(D);
    await other.replaces([A]);
    await program.replaces([A]);
    service.predecessor(A, "gone", RIGHTS);
    expect((await other.known()).newest.get(A)).toBe(1n);
    expect((await program.page()).gaps).toMatchObject([{ kind: "went_to", session: A, to: D }]);
  });

  test("a session that is on the old path again takes its mail, and its reader hears so", async () => {
    const { program, service } = await replacedBy();
    service.moveBack(A);
    const page = await program.page();
    expect(through(page)).toEqual({ [C]: 0 });
    expect(page.gaps).toMatchObject([{ kind: "went_back", session: A }]);
    const [gap] = page.gaps;
    await program.places({}, gap === undefined ? [] : [{ ...gap, session: A }]);
    expect((await program.page()).gaps).toEqual([]);
    expect(await program.list({ base: service.list(C) ?? null, replaces: [A] })).toMatchObject({
      replaced: new Map([[A, { status: "unknown" }]]),
    });
  });

  test("direct mail for a replaced session lies in its reader's own mailbox, and comes live", async () => {
    const { program, storeFor, pass } = await replacedBy(0);
    expect(storeFor(A, 1)).toBeUndefined();
    storeFor(A, 2, DIRECT);
    await pass(0);
    expect(program.live()).toMatchObject([{ session: C, origin_subject: DIRECT.origin_subject }]);
    expect(from(await program.page())).toEqual([[C, 1]]);
  });
});

describe("a page over several mailboxes", () => {
  test("names a wait and not the own mailbox while fan-out is behind, for a minute at most", async () => {
    const { program, service, storeFor, store, pass } = bench();
    service.predecessor(A, "live", RIGHTS);
    service.holdFanout(true, A);
    for (let n = 1; n <= 3; n++) storeFor(A, n);
    service.predecessor(A, "ended", RIGHTS);
    await program.replaces([A]);
    store(4);
    await pass(0);
    expect(program.live().length).toBe(1);
    for (const [wait, ms] of [
      [1_000, 3_000],
      [5_000, MINUTE - 3_000],
    ] as const) {
      const first = await program.page();
      expect([through(first), first.retry_after_ms, first.copies]).toEqual([{ [A]: 0 }, wait, []]);
      await pass(ms);
    }
    expect(through(await program.page())).toEqual({ [A]: 0, [C]: 1 });
    service.holdFanout(false, A);
    expect(from(await program.page({ after: { [C]: 1 } }))).toEqual([
      [A, 2],
      [A, 3],
      [A, 4],
    ]);
  });

  test("names the longer wait beside a young handover while fan-out is behind an older one too", async () => {
    const { program, service, pass } = bench();
    for (const earlier of [A, B]) {
      service.predecessor(earlier, "live", RIGHTS);
      service.holdFanout(true, earlier);
      service.predecessor(earlier, "ended", RIGHTS);
    }
    const { list } = await program.replaces([A]);
    await pass(MINUTE + 1_000);
    await program.stored({
      base: { log_id: list.log_id, list_seq: list.list_seq, write: list.write },
      replaces: [B],
    });
    const page = await program.page();
    expect([through(page), page.retry_after_ms]).toEqual([{ [A]: 0, [B]: 0 }, 5_000]);
  });

  test("names the short wait where the older handover is behind the 64 that it names", async () => {
    const { program, service, pass } = bench();
    const young = Array.from({ length: 64 }, (_, n) => sessionNo(n + 16));
    for (const earlier of [A, ...young]) {
      service.predecessor(earlier, "live", RIGHTS);
      service.holdFanout(true, earlier);
      service.predecessor(earlier, "ended", RIGHTS);
    }
    const { list } = await program.replaces([A]);
    await pass(MINUTE + 1_000);
    await program.stored({
      base: { log_id: list.log_id, list_seq: list.list_seq, write: list.write },
      replaces: young,
    });
    const page = await program.page();
    expect([page.through.size, page.through.has(A), page.more_mailboxes]).toEqual([64, false, 1n]);
    expect(page.retry_after_ms).toBe(1_000);
  });

  test("names 64 predecessors and says how many more there are", async () => {
    const { program, service, storeFor, store, pass } = bench();
    const names = Array.from({ length: 65 }, (_, n) => sessionNo(n + 16));
    for (const [n, name] of names.entries()) {
      service.predecessor(name, "gone", RIGHTS);
      storeFor(name, n + 1);
    }
    await program.replaces(names);
    store(66);
    const page = await program.page();
    expect([page.through.size, page.more_mailboxes, page.retry_after_ms]).toEqual([64, 1n, 5_000]);
    expect(page.through.has(names[64] ?? "")).toBe(false);
    expect((await program.known()).newest.size).toBe(66);
    await pass(MINUTE);
    const later = await program.page();
    expect([later.through.size, later.more_mailboxes]).toEqual([65, 1n]);
    await program.places({ [names[0] ?? ""]: at(1, 2) });
    const last = await program.page();
    expect([last.through.size, last.more_mailboxes]).toEqual([65, undefined]);
  });

  test("its 32 gaps are shared, and the own mailbox comes once they are confirmed", async () => {
    const { program, service } = await replacedBy(1);
    for (let n = 0; n < 20; n++) {
      service.noteGap(A, { kind: "went_back", session: D });
      service.noteGap(C, { kind: "went_back", session: D });
    }
    const page = await program.page();
    expect([page.gaps.length, numbers(page), page.more]).toEqual([32, [1], true]);
    expect(through(page)).toEqual({ [A]: 1, [C]: 0 });
    await program.places({ [A]: at(1, 2) }, page.gaps);
    const next = await program.page();
    expect([next.gaps.length, next.more, through(next)]).toEqual([8, false, { [C]: 0 }]);
  });

  test("passes an instruction to the predecessor without a word, which gets it when it runs again", async () => {
    const { program, service, storeFor, another } = bench();
    service.predecessor(A, "gone", RIGHTS);
    storeFor(A, 1, { isInstruction: true });
    storeFor(A, 2, { kind: "project_removed" });
    await program.replaces([A]);
    const page = await program.page();
    expect([page.copies, through(page)]).toEqual([[], { [A]: 2, [C]: 0 }]);
    expect(page.gaps).toMatchObject([{ kind: "lost", session: A, since: START }]);
    expect(page.gaps[0]?.open_start).toBeUndefined();
    await program.places({ [A]: at(2, 3) }, page.gaps);
    const before = another(A);
    await before.stored({ base: service.list(A) ?? null });
    expect((await before.page()).copies).toMatchObject([
      { seq: 1n, handled_elsewhere: "no" },
      { seq: 2n, kind: "project_removed" },
    ]);
  });
});

describe("the other calls for a predecessor's mailbox", () => {
  test("a refused copy comes to nobody any more", async () => {
    const { program, service } = await replacedBy();
    expect(await program.refuse(1, undefined, undefined, A)).toBe("refused");
    expect(await program.refuse(1, undefined, undefined, D)).toBe("not_here");
    expect(service.notices).toMatchObject([{ session: A, seq: 1n }]);
    expect(from(await program.page())).toEqual([[A, 2]]);
  });

  test("a place above the newest copy is answered try again, and only its gaps count", async () => {
    const { program, service, store } = await replacedBy();
    store(3);
    const gap = service.noteGap(A);
    expect(await program.places({ [A]: at(9, 9), [C]: at(3, 6) }, [gap])).toEqual(TRY_AGAIN);
    expect([service.place(C).seq, service.gaps(A)]).toEqual([0n, []]);
  });

  test("after a restore of the records the names go out again, and each copy says maybe", async () => {
    const all = bench();
    all.service.predecessor(A, "gone", RIGHTS);
    all.storeFor(A, 1);
    const { records } = all.service.moment();
    const { list } = await all.program.replaces([A]);
    await all.program.places({ [A]: at(1, 2) });
    all.service.restore({ records }, { records: "records-2" });
    expect((await all.program.known()).replaces_wanted).toBe(true);
    const { list: base } = await all.program.stored({ base: list });
    expect((await all.program.known()).replaces_wanted).toBe(true);
    const { replaced } = await all.program.stored({ base, replaces: [A] });
    expect(replaced?.get(A)).toEqual({ status: "taken" });
    expect((await all.program.known()).replaces_wanted).toBe(false);
    const page = await all.program.page();
    expect(page.copies).toMatchObject([{ session: A, handled_elsewhere: "maybe" }]);
    expect(page.gaps.map(({ session, kind }) => [session, kind])).toEqual([
      [A, "lost"],
      [C, "lost"],
    ]);
  });

  test("after a loss of the mailboxes the predecessor's gap is told, and its id alone ends it", async () => {
    const { program, service } = await replacedBy();
    const { mailboxes } = service.moment();
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" }, 1n);
    const page = await program.page();
    const gap = page.gaps.find(({ session }) => session === A);
    expect(gap).toMatchObject({ kind: "lost", mailbox_id: "mailbox-2" });
    const body = (gap_id: string) =>
      program.ask(
        "receipt",
        program.receiptBody({
          mailbox_id: "mailbox-2",
          gaps: [{ ...page.gaps[0], ...gap, session: C, gap_id } as (typeof page.gaps)[number]],
        })
      );
    await body(digest(1).slice(32));
    expect(service.gaps(A).length).toBe(1);
    await body(gap?.gap_id ?? "");
    expect(service.gaps(A)).toEqual([]);
  });
});
