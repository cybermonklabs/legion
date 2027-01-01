import { describe, expect, test } from "bun:test";
import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import { hexId } from "../../test/native/hex-id";
import {
  A,
  after,
  B,
  handles,
  handlesAll,
  items,
  mailOf,
  names,
  pageOf,
  placesOf,
  reads,
  shown,
  some,
  takesReceipt,
} from "../../test/native/replaced-bench";
import {
  answerTo,
  beat,
  comes,
  currentReceipt,
  gap,
  giveGap,
  session as OWN,
  type Rig,
} from "../../test/native/session-bench";
import { heartbeatFence, heartbeatMail } from "../native/session";

const ids = (of: string, from: number, to: number) =>
  some(of, from, to).map(({ message_id }) => message_id);
const TAKEN = { [A]: { status: "taken" } } as const;
const gapsOf = (rig: Rig) => rig.given().flatMap(({ item }) => ("gap" in item ? [item.gap] : []));

/** @internal 16 of A's messages are at the host, ten of them handled without a receipt's answer, and the own mail waits. */
function halfDone(): Rig {
  const rig = after(TAKEN).answer(
    "mail",
    pageOf({ [A]: 20, [OWN]: 20 }, [...some(A, 1, 20), ...some(OWN, 1, 20)])
  );
  return handles(rig, ...ids(A, 7, 16));
}

describe("a replaced session that gets its mail itself again", () => {
  test("SU3: gives its handled copies' slots back, and what the host puts off then is gone", () => {
    const rig = halfDone();
    expect(shown(rig)).toEqual(ids(A, 1, 16));
    beat(rig, names({ [OWN]: 20 }));
    rig.answer("mail", pageOf({ [OWN]: 20 }, some(OWN, 1, 20)));
    expect(shown(rig)).toEqual([...ids(A, 1, 16), ...ids(OWN, 1, 10)]);
    rig.word("A1", "not-now");
    rig.advance(rig.now + 60_000);
    expect(shown(handlesAll(rig))).toEqual([...ids(A, 1, 16), ...ids(OWN, 1, 20)]);
  });

  test("SU3: another mailbox_id gives the slots back too, and what was handled stays known", () => {
    const rig = halfDone();
    const refusal = { code: "other_mailbox", mailbox_id: "m2" };
    answerTo(rig, rig.last("receipt"), { refusal });
    const moved = [...some(A, 1, 1), mailOf(A, 2, { message_id: "A8" }), ...some(A, 31, 40)];
    reads(rig, pageOf({ [A]: 40 }, moved, { mailbox_id: "m2" }));
    expect(shown(rig)).toEqual([...ids(A, 1, 16), ...ids(A, 31, 39)]);
  });

  test("SU11: and comes back: a late answer changes nothing, and open calls are not given again", () => {
    const rig = after(TAKEN).answer("mail", pageOf({ [A]: 3 }, some(A, 1, 3)));
    const late = heartbeatFence(rig.state, rig.now);
    beat(rig, names({ [OWN]: 0 }));
    beat(rig, names({ [A]: 5, [OWN]: 0 }));
    rig.event({ kind: "heartbeat", fence: late, mail: names({ [OWN]: 0 }) }).run();
    reads(rig, pageOf({ [A]: 5 }, some(A, 1, 5)));
    expect(shown(rig)).toEqual(ids(A, 1, 5));
  });

  test("SU11: nothing of it is given from the page of a read that was out", () => {
    const rig = after({});
    beat(rig, names({ [A]: 60, [OWN]: 1 }));
    beat(rig, names({ [OWN]: 1 }));
    rig.answer("mail", pageOf({ [A]: 60 }, some(A, 1, 60), { more: true }));
    rig.answer("mail", pageOf({ [OWN]: 1 }, [mailOf(OWN, 1)]));
    expect(shown(rig)).toEqual(["own1"]);
  });

  test("SU12: ends with the mail of each session behind it, or alone", () => {
    const both = { ...TAKEN, [B]: { status: "taken" } } as const;
    const mail = [...some(A, 1, 2), ...some(B, 1, 20)];
    for (const [named, rest] of [
      [{ [OWN]: 1 }, ["own1"]],
      [{ [B]: 20, [OWN]: 1 }, [...ids(B, 15, 20), "own1"]],
    ] as const) {
      const rig = after(both).answer("mail", pageOf({ [A]: 2, [B]: 20 }, mail));
      const before = shown(rig).length;
      beat(rig, names(named));
      reads(handlesAll(rig), pageOf({ ...named }, [mailOf(OWN, 1)]));
      expect(shown(handlesAll(rig)).slice(before)).toEqual([...rest]);
    }
  });

  test("SU14: a mailbox that the host has never named is read once a heartbeat names it", () => {
    const rig = after({}).answer("mail", pageOf({ [OWN]: 0 }));
    beat(rig, names({ [A]: 1, [OWN]: 0 }));
    reads(rig, pageOf({ [A]: 1 }, [mailOf(A, 1)]));
    expect(items(rig).map(({ mail, from }) => [mail.message_id, from])).toEqual([["A1", A]]);
  });

  test("SU15: a mailbox that was finished is read from its place once an answer names it again", () => {
    const rig = after(TAKEN).answer("mail", pageOf({ [A]: 2, [OWN]: 0 }, some(A, 1, 2)));
    handlesAll(rig);
    beat(rig, names({ [OWN]: 0 }));
    beat(rig, names({ [A]: 3, [OWN]: 0 }));
    reads(rig, pageOf({ [A]: 3, [OWN]: 0 }, some(A, 1, 3)));
    expect(shown(rig)).toEqual(ids(A, 1, 3));
  });

  test("SU21: after a restore of the records the open ones are not given again, and the others say maybe", () => {
    const rig = after(TAKEN).answer("mail", pageOf({ [A]: 3 }, some(A, 1, 3)));
    const maybe = some(A, 1, 5).map((mail) => ({ ...mail, handled_elsewhere: "maybe" as const }));
    beat(rig, { ...names({ [A]: 5, [OWN]: 0 }), mailbox_id: "m2" });
    const refusal = { code: "other_mailbox", mailbox_id: "m2" };
    answerTo(rig, rig.last("mail"), { refusal });
    reads(rig, pageOf({ [A]: 5 }, maybe, { mailbox_id: "m2" }));
    expect(
      items(rig).map(({ mail, handledElsewhere }) => [mail.message_id, handledElsewhere])
    ).toEqual([
      ["A1", undefined],
      ["A2", undefined],
      ["A3", undefined],
      ["A4", "maybe"],
      ["A5", "maybe"],
    ]);
  });

  test("SU22: on the old path its waiting copies are dropped, and the gap that says so is given and confirmed", () => {
    const rig = after(TAKEN, {}).answer("mail", pageOf({ [A]: 20 }, some(A, 1, 20)));
    handles(rig, ...ids(A, 1, 15));
    takesReceipt(rig);
    const back = { ...gap(), kind: "went_back", session: A };
    beat(rig, { ...names({ [OWN]: 0 }), gaps: true });
    reads(rig, pageOf({ [OWN]: 0 }, [], { gaps: [back] }));
    giveGap(rig, "handled");
    handlesAll(rig);
    expect(shown(rig)).toEqual(ids(A, 1, 17));
    expect(currentReceipt(rig)).toMatchObject({ gaps: [{ session: A, gap_id: back.gap_id }] });
    expect(placesOf(rig)).toEqual({ own: 0 });
  });

  test("SU36: where its mail went is told of it and confirmed under its name, also after a restart", () => {
    const went = { ...gap(), kind: "went_to", session: A, to: B };
    for (let starts = 0; starts < 2; starts++) {
      const rig = after({ [A]: { status: "later" } });
      rig.answer("mail", pageOf({ [OWN]: 0 }, [], { gaps: [went] }));
      expect(gapsOf(rig)).toEqual([went]);
      if (starts === 0) continue;
      giveGap(takesReceipt(rig), "handled");
      expect(currentReceipt(rig).gaps).toEqual([{ session: A, gap_id: went.gap_id }]);
    }
  });

  test("RD13: the wait that a page names for it ends with it, and the own mailbox is read at once", () => {
    const wait = { retry_after_ms: 600_000 };
    const rig = after(TAKEN).answer("mail", pageOf({ [A]: 0 }, [], wait));
    comes(rig, mailOf(OWN, 1));
    const before = rig.calls("mail").length;
    beat(rig, names({ [A]: 0, [OWN]: 1 }));
    expect(rig.calls("mail").length).toBe(before);
    beat(rig, names({ [OWN]: 1 }));
    rig.answer("mail", pageOf({ [OWN]: 1 }, [mailOf(OWN, 1)]));
    expect(shown(rig)).toEqual(["own1"]);
  });

  test("SU35: a page that leaves mailboxes out takes none away, and a whole one does", () => {
    const rig = after(TAKEN).answer("mail", pageOf({ [A]: 20 }, some(A, 1, 20)));
    beat(rig, { ...names({ [A]: 21, [B]: 1, [OWN]: 0 }) });
    reads(handlesAll(rig), pageOf({ [B]: 1 }, [mailOf(B, 1)], { more_mailboxes: 1n }));
    handlesAll(rig);
    expect(shown(rig)).toEqual([...ids(A, 1, 20), "B1"]);
    expect([...rig.state.others.read.keys()]).toEqual([A, B]);
    beat(rig, names({ [A]: 20, [B]: 2, [OWN]: 0 })).advance(rig.now + 60_000);
    reads(rig, pageOf({ [B]: 2, [OWN]: 0 }, [mailOf(B, 2)]));
    expect([...rig.state.others.read.keys()]).toEqual([B]);
  });
});

describe("what each mailbox keeps for itself", () => {
  test("GP7: two gaps that differ in their ids alone are told and confirmed each, with A's own number", () => {
    const gaps = [1, 2].map((id) => ({ ...gap(id), since: 10, session: A, last_lost: 12n }));
    const page = pageOf({ [A]: 2, [OWN]: 0 }, [mailOf(A, 2, { log_seq: 90_001n })], { gaps });
    const rig = after(TAKEN).answer("mail", page);
    expect(gapsOf(rig)).toEqual(gaps);
    for (const { call } of rig.given()) rig.event({ kind: "word", call, word: "handled" }).run();
    handlesAll(rig);
    const receipts = rig
      .calls("receipt")
      .flatMap(({ request }) => (request.verb === "receipt" ? request.request.gaps : []));
    expect(receipts).toEqual(gaps.map(({ gap_id }) => ({ session: A, gap_id })));
  });

  test("SU29: a refusal, a gap and a good copy of a replaced session stand under its name", () => {
    const rig = after(TAKEN);
    const newer = mailOf(A, 1, { kind: "newer_format", body: "{}" } as Partial<SessionMailCopy>);
    const gaps = [{ ...gap(), session: A, last_lost: 12n }];
    rig.answer("mail", pageOf({ [A]: 2, [OWN]: 0 }, [newer, mailOf(A, 2)], { gaps }));
    const given = rig.given().map(({ item }) => item.kind);
    expect(given.sort()).toEqual(["gap", "message", "unreadable"]);
    for (const { call, item } of rig.given())
      if (item.kind === "unreadable") rig.event({ kind: "word", call, word: "handled" }).run();
    const { request } = rig.last("refuse");
    expect(request).toMatchObject({ request: { mailbox_id: "m1", session: A, seq: 1n } });
    handlesAll(giveGap(rig, "handled"));
    expect(currentReceipt(rig).gaps).toEqual([{ session: A, gap_id: hexId("gap", 10) }]);
  });

  test("SU30: a message to the replaced session in the own mailbox is own mail", () => {
    const rig = after(TAKEN).answer("mail", pageOf({ [OWN]: 0 }));
    const direct = mailOf(OWN, 1, { origin_subject: `notifications.agent.ACME.${A}` });
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: direct } }).run();
    expect(items(rig).map(({ mail, from }) => [mail.message_id, from])).toEqual([
      ["own1", undefined],
    ]);
  });

  test("HB13: a heartbeat names the highest copy at the host for each mailbox that is read", () => {
    const rig = after(TAKEN).answer(
      "mail",
      pageOf({ [A]: 10, [OWN]: 20 }, [...some(A, 1, 10), ...some(OWN, 1, 20)])
    );
    expect(heartbeatMail(rig.state).at_host).toEqual(
      new Map([
        [A, 10n],
        [OWN, 6n],
      ])
    );
    beat(rig, names({ [OWN]: 20 }));
    expect(heartbeatMail(rig.state).at_host).toEqual(new Map([[OWN, 6n]]));
  });

  test("HB10: a heartbeat names the own mailbox and 64 others at most", () => {
    const many = Array.from(
      { length: 70 },
      (_, n) => `${OWN.slice(0, -4)}1${`${n}`.padStart(3, "0")}`
    );
    const rig = after({}).answer("mail", pageOf({ [OWN]: 0 }));
    const atHost = new Map([...many, OWN].map((one) => [one, 1n]));
    rig.state = { ...rig.state, atHost };
    const { at_host } = heartbeatMail(rig.state);
    expect(at_host?.size).toBe(65);
    expect(at_host?.get(OWN)).toBe(1n);
  });
});
