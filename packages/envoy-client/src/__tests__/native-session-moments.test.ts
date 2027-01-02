import { describe, expect, test } from "bun:test";
import type { SessionMailCopy, SessionMailPage } from "@legion/contracts/envoy-native";
import { gapIdOf } from "../../test/native/hex-id";
import {
  ack,
  answerTo,
  comes,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
  zero,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

for (const when of ["before the first mailbox", "with another mailbox"] as const)
  test(`LO3: another log begins the sign-in ${when}`, () => {
    const rig = when === "before the first mailbox" ? new Rig().start() : idle();
    const store = when === "before the first mailbox" ? "m1" : "m2";
    rig
      .event({
        kind: "live",
        own: true,
        live: { mailbox_id: store, copy: copy(1, { log_id: "l2" }) },
      })
      .run();
    expect(rig.calls("list")).toHaveLength(2);
    expect(rig.last("list").request).toMatchObject({ request: { start: true, base: null } });
    expect(messages(rig)).toEqual([]);
  });

test("LO3: one live copy for each sign-in round trip leaves at most two lists and reads after the first trip", () => {
  const rig = idle();
  const stored = { ...STORED, list: { ...list, log_id: "l2", list_seq: 2n } };
  rig
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1, { log_id: "l2" }) } })
    .run();
  const call = rig.last("list");
  const reads = rig.calls("mail").length;
  for (let seq = 2; seq <= 9; seq++) {
    rig
      .event({
        kind: "live",
        own: true,
        live: { mailbox_id: "m1", copy: copy(seq, { log_id: "l2", list_seq: 2n }) },
      })
      .run();
    rig
      .event({ kind: "answer", call: call.call, answer: { request_id: "stored", result: stored } })
      .run();
    saveAll(rig);
    expect(rig.calls("list").length).toBeLessThanOrEqual(2);
    expect(rig.calls("mail").length).toBeGreaterThan(reads);
  }
});

const notices = (rig: Rig) =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && (act.notice.kind === "mail-silent" || act.notice.kind === "mail-answers")
      ? [act.notice]
      : []
  );

function waiting(fromStart: boolean): Rig {
  const rig = fromStart ? new Rig().start() : idle();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(2n) })
    .run();
  return rig;
}

function emptyPages(rig: Rig, through: bigint, count: number): void {
  for (let at = 0; at < count; at++) {
    rig.answer("mail", page([], through, { retry_after_ms: 2000 }));
    rig.advance(rig.now + 2000);
    if (rig.calls("receipt").length > 0) ack(rig);
  }
}

describe("rule 12: a page that brings no mail and leaves a read owed is no progress", () => {
  for (const fromStart of [false, true])
    test(`300 pages with a two-second wait tell one standstill, ${fromStart ? "from the start" : "after a number"}`, () => {
      const rig = waiting(fromStart);
      emptyPages(rig, fromStart ? 0n : 0n, 300);
      expect(notices(rig)).toEqual([{ kind: "mail-silent", since: 0 }]);
      expect(rig.calls("mail").length).toBeGreaterThanOrEqual(300);
    });

  for (const how of ["a new copy", "a higher through", "nothing left owed"] as const)
    test(`a page ends that standstill with ${how}`, () => {
      const rig = waiting(false);
      emptyPages(rig, 0n, 61);
      expect(notices(rig)).toEqual([{ kind: "mail-silent", since: 0 }]);
      const copies = how === "a new copy" ? [copy(2)] : [];
      const rest = how === "nothing left owed" ? {} : { more: true };
      const through = how === "nothing left owed" ? 2n : 3n;
      rig.answer("mail", page(copies, through, rest));
      expect(notices(rig)).toEqual([{ kind: "mail-silent", since: 0 }, { kind: "mail-answers" }]);
    });

  for (const [isNamed, through] of [
    [true, 8n],
    [true, 7n],
    [false, 8n],
  ] as const)
    test(`a page that ends at ${through} for a replaced session whose place the read ${isNamed ? "names as 7" : "leaves out"}`, () => {
      const replaced = "01a267a6-17fb-7979-a5bc-036fb89fb69b";
      const rig = waiting(false);
      emptyPages(rig, 0n, 61);
      const { call } = rig.last("mail");
      const attempts = rig.state.attempts.map((open) => {
        if (open.kind !== "mail" || open.call !== call || !isNamed) return open;
        const after = new Map([...open.read.after, [replaced, 7n] as const]);
        return { ...open, read: { ...open.read, after } };
      });
      rig.state = { ...rig.state, attempts };
      const places = new Map([
        [session, zero],
        [replaced, { ...zero, seq: through }],
      ]);
      rig.answer("mail", page([], 0n, { through: places, retry_after_ms: 2000 }));
      expect(notices(rig).at(-1)?.kind).toBe(
        isNamed && through > 7n ? "mail-answers" : "mail-silent"
      );
    });
});

describe("rule 12: a page that ends where its mailbox had been read before is no step", () => {
  /** Every 25 seconds the connection or the mailbox changes. Each mailbox has pages of 4, and the one behind its first two never comes. */
  function changing(stores: readonly string[], untilMs: number): Rig {
    const rig = new Rig().start();
    const answered = new Set<number>();
    const serves = (mailbox_id: string) => {
      const { call, request } = rig.last("mail");
      if (request.verb !== "mail" || answered.has(call)) return;
      const named = request.request.mailbox_id ?? mailbox_id;
      const from = named === mailbox_id ? (request.request.after.get(session) ?? 0n) : 0n;
      if (from >= 8n) return;
      answered.add(call);
      if (named !== mailbox_id)
        answerTo(rig, rig.last("mail"), { refusal: { code: "other_mailbox", mailbox_id } });
      else {
        const copies = [1, 2, 3, 4].map((nth) => {
          const seq = Number(from) + nth;
          return copy(seq, { message_id: `${mailbox_id} ${seq}` });
        });
        const given = rig.given().length;
        rig.answer("mail", page(copies, from + 4n, { mailbox_id, more: true }));
        for (const { call: asked } of rig.given().slice(given))
          rig.event({ kind: "word", call: asked, word: "handled" }).run();
      }
      serves(mailbox_id);
    };
    for (let turn = 0; rig.now < untilMs; turn++) {
      if (turn > 0) reconnect(rig);
      for (let second = 0; second < 25; second++) {
        serves(stores[turn % stores.length] ?? "m1");
        rig.advance(rig.now + 1_000);
      }
    }
    return rig;
  }

  test("HB16: with a new connection every 25 seconds the host hears of the standstill after two minutes, once", () => {
    const told = notices(changing(["m1"], 20 * 60_000));
    expect(told).toEqual([{ kind: "mail-silent", since: 0 }]);
  });

  test("HB16: with two mailboxes in turn every 25 seconds the host hears of it two minutes after the first page of the second one, once", () => {
    const told = notices(changing(["m1", "m2"], 20 * 60_000));
    expect(told).toEqual([{ kind: "mail-silent", since: 25_000 }]);
  });

  test("the library keeps such a place for the 16 mailboxes with the newest pages", () => {
    const rig = new Rig().start();
    for (let nth = 1; nth <= 20; nth++) {
      const mailbox_id = `m${nth}`;
      if (nth > 1) reconnect(rig);
      if (nth > 1)
        answerTo(rig, rig.last("mail"), { refusal: { code: "other_mailbox", mailbox_id } });
      rig.answer("mail", page([copy(1, { message_id: mailbox_id })], 1n, { mailbox_id }));
    }
    const newest = Array.from({ length: 16 }, (_, n) => `m${n + 5}`);
    expect([...rig.state.furthest.keys()]).toEqual(newest);
  });
});

describe("rule 12: no other answer than a page with mail ends a standstill of the reads", () => {
  const silent = { kind: "mail-silent", since: 0 } as const;

  test("a refusal that names another mailbox leaves it, and the next read goes at once", () => {
    const rig = waiting(false).advance(120_000);
    expect(notices(rig)).toEqual([silent]);
    const { call } = rig.last("mail");
    const refusal = { code: "other_mailbox", mailbox_id: "m2" } as const;
    rig.event({ kind: "answer", call, answer: { request_id: "x", refusal } }).run();
    expect(rig.last("mail").call).toBeGreaterThan(call);
    expect(notices(rig)).toEqual([silent]);
    rig.answer("mail", page([copy(1)], 1n, { mailbox_id: "m2", more: true }));
    expect(notices(rig)).toEqual([silent, { kind: "mail-answers" }]);
  });

  test("a list that is lost while no read is out leaves it", () => {
    const rig = waiting(false);
    emptyPages(rig, 0n, 61);
    rig.answer("mail", page([], 0n, { retry_after_ms: 2000 }));
    expect(notices(rig)).toEqual([silent]);
    const mail = { ...known(2n), list_seq: 2n };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    rig.answer("list", { status: "no_list", last_write: null });
    expect(notices(rig)).toEqual([silent]);
  });
});

type Mail = (nth: number, at: number) => Parameters<typeof answerTo>[2] | undefined;

class Play {
  readonly #rig = idle();
  readonly #answered = new Set(
    this.#rig.acts.flatMap((act) => (act.kind === "call" ? [act.call] : []))
  );
  #reads = 0;

  until(seconds: number, mail: Mail): this {
    const rig = this.#rig;
    for (const end = seconds * 1_000; ; ) {
      for (const act of [...rig.acts]) {
        if (act.kind === "give" && !this.#answered.has(-act.call)) {
          this.#answered.add(-act.call);
          rig.event({ kind: "word", call: act.call, word: "handled" }).run();
        }
        if (act.kind !== "call" || this.#answered.has(act.call)) continue;
        this.#answered.add(act.call);
        if (act.request.verb === "receipt") {
          const { mailbox_id, log_id, places } = act.request.request;
          answerTo(rig, act, { result: { mailbox_id, log_id, places } });
        } else if (act.request.verb === "list") answerTo(rig, act, { result: STORED });
        else if (act.request.verb === "mail") {
          const answer = mail(++this.#reads, rig.now / 1_000);
          if (answer !== undefined) answerTo(rig, act, answer);
        }
      }
      saveAll(rig);
      if (rig.now === end && (rig.at ?? Infinity) > end && !this.#isBehind()) return this;
      if (!this.#isBehind()) rig.advance(Math.min(rig.at ?? end, end));
    }
  }

  #isBehind(): boolean {
    return this.#rig.acts.some(
      (act) =>
        (act.kind === "call" && !this.#answered.has(act.call)) ||
        (act.kind === "give" && !this.#answered.has(-act.call))
    );
  }

  hears(newest: bigint): this {
    beat(this.#rig, known(newest));
    return this;
  }

  connects(): this {
    reconnect(this.#rig);
    return this;
  }

  get told() {
    return notices(this.#rig).map((notice) =>
      notice.kind === "mail-silent" ? notice.since / 1_000 : "moves"
    );
  }
}

const lost: Mail = () => undefined;
const busy: Mail = () => ({ refusal: { code: "unavailable", retry_after_ms: 20_000 } });
const empty: Mail = () => ({ result: page([], 5n) });
const HOURS = 5 * 3_600;

describe("rule 13: the two minutes of the mail begin with the first moment at which a page is wanted", () => {
  test("HB15: after hours of quiet they begin with the first read that has no answer", () => {
    const quiet = () => new Play().until(HOURS, empty).hears(9n);
    expect(quiet().until(HOURS + 119, lost).told).toEqual([]);
    expect(quiet().until(HOURS + 120, lost).told).toEqual([HOURS]);
    const once: Mail = (nth) => (nth === 1 ? undefined : { result: page([copy(9)], 9n) });
    expect(quiet().until(HOURS + 600, once).told).toEqual([]);
  });

  test.each([
    { what: "no read has an answer", mail: lost, every: 50 },
    { what: "each read hears try again", mail: busy, every: 50 },
    { what: "each page is empty", mail: empty, every: 50 },
    { what: "each page is empty", mail: empty, every: 150 },
  ])(
    "HB15: a new connection every $every seconds begins them no anew where $what",
    ({ mail, every }) => {
      const play = new Play().hears(9n);
      for (let at = every; at <= 1_200; at += every) play.until(at, mail).connects().hears(9n);
      expect(play.told).toEqual([0]);
      expect(play.until(1_260, () => ({ result: page([copy(9)], 9n) })).told).toEqual([0, "moves"]);
    }
  );

  test("HB15: an hour of new connections with nothing more to read is no standstill, and neither is a message every 100 seconds", () => {
    const quiet = new Play();
    const slow = new Play().hears(99n);
    const next: Mail = (nth) => ({
      result: page([copy(nth)], BigInt(nth), { more: true, retry_after_ms: 100_000 }),
    });
    for (let at = 50; at <= 3_600; at += 50) {
      quiet.until(at, () => ({ result: page() })).connects();
      slow.until(at, next);
    }
    expect([quiet.told, slow.told]).toEqual([[], []]);
  });

  test("HB15: a wait that a page names counts where more is known, and not where nothing is", () => {
    const second: Mail = (nth) => ({
      result:
        nth === 1 ? page([copy(41)], 41n, { retry_after_ms: 170_000 }) : page([copy(42)], 42n),
    });
    const waits = (newest: bigint) => new Play().hears(newest).until(119, second);
    expect(waits(42n).told).toEqual([]);
    expect(waits(42n).until(120, second).told).toEqual([0]);
    expect(waits(42n).until(400, second).told).toEqual([0, "moves"]);
    expect(waits(41n).until(400, second).told).toEqual([]);
  });

  test("waits that empty pages name in a row begin nothing anew", () => {
    for (const ms of [1_500, 30_000, 130_000]) {
      const mail: Mail = () => ({ result: page([], 5n, { retry_after_ms: ms }) });
      expect(new Play().hears(9n).until(900, mail).told).toEqual([0]);
      expect(new Play().hears(5n).until(900, mail).told).toEqual([]);
    }
  });

  test("a no_list that comes late begins nothing anew where the service has named a wait to a newer try, also while the host is asked", () => {
    const rig = idle();
    saveAll(rig);
    const busy = { refusal: { code: "unavailable", retry_after_ms: 20_000 } };
    beat(rig, { ...known(1n), log_id: "l2", list_seq: null });
    const first = rig.last("list");
    rig.advance(10_000);
    expect(rig.last("list").call).toBeGreaterThan(first.call);
    answerTo(rig, rig.last("list"), busy);
    rig.advance(12_000);
    answerTo(rig, first, { result: { status: "no_list", last_write: null } });
    saveAll(rig);
    rig.advance(15_000);
    rig.event({ kind: "whole", words: "not-known" }).run();
    saveAll(rig);
    for (let calls = rig.calls("list").length; rig.now < 119_999; ) {
      rig.advance(Math.min(rig.at ?? 119_999, 119_999));
      if (rig.calls("list").length === calls) continue;
      calls = rig.calls("list").length;
      answerTo(rig, rig.last("list"), busy);
    }
    expect(notices(rig)).toEqual([]);
    expect(notices(rig.advance(120_000))).toEqual([{ kind: "mail-silent", since: 0 }]);
  });

  test("mail that waits for a sign-in is told once after two minutes, though each sign-in hears changed", () => {
    const rig = idle();
    saveAll(rig);
    beat(rig, { ...known(1n), log_id: "l2" });
    for (let seq = 7n; rig.now < 600_000; rig.advance(Math.min(rig.at ?? 600_000, 600_000))) {
      if (!rig.state.attempts.some(({ kind }) => kind === "list")) continue;
      const other = { ...list, log_id: "l2", list_seq: seq++ };
      rig.answer("list", { status: "changed", context_id: "c", list: other });
      saveAll(rig);
    }
    expect(rig.calls("list").length).toBeGreaterThan(10);
    expect(notices(rig)).toEqual([{ kind: "mail-silent", since: 0 }]);
  });

  test("the time in which the host saves that its list is gone counts, since the mail waits for that list", () => {
    const rig = idle();
    saveAll(rig);
    beat(rig, { ...known(1n), log_id: "l2", list_seq: null });
    rig.answer("list", { status: "no_list", last_write: null });
    rig.advance(40_000);
    saveAll(rig);
    rig.event({ kind: "whole", words: "not-known" }).run();
    saveAll(rig);
    expect(rig.last("list").request).toMatchObject({ request: { whole: true } });
    answerTo(rig, rig.last("list"), {
      refusal: { code: "unavailable", retry_after_ms: 200_000 },
    });
    expect(notices(rig.advance(119_999))).toEqual([]);
    expect(notices(rig.advance(120_000))).toEqual([{ kind: "mail-silent", since: 0 }]);
  });
});

describe("rule 4: the service has confirmed 7, its records go back to 0, and the hidden 6 comes live", () => {
  const places = (rig: Rig) =>
    rig.calls("receipt").map(({ request }) => {
      if (request.verb !== "receipt") throw new Error("not a receipt");
      return request.request.places.get(session)?.seq;
    });
  const confirmed = () => {
    const rig = new Rig().start();
    rig.answer("mail", page([copy(5), copy(7, { before: 5n })]));
    ack(rig.word("m5", "handled"));
    ack(rig.word("m7", "handled"));
    expect(places(rig)).toEqual([5n, 7n]);
    return rig;
  };
  const shown = () => page([copy(5, { before: 0n }), copy(6), copy(7)]);
  const forms = [
    ["", (rig: Rig) => comes(rig, copy(6))],
    [
      ", also where only its mailbox and its number can be read",
      (rig: Rig) => {
        const mailbox = { id: "m1", seq: 6n };
        return rig.event({ kind: "live-unreadable", own: true, mailbox }).run();
      },
    ],
  ] as const;

  test.each(forms)(
    "LO17: a gap that a heartbeat tells of then confirms no place above 5 before 6 is handled%s",
    (_, hears6) => {
      const rig = hears6(confirmed());
      beat(rig, { ...known(7n), gaps: true });
      const { request } = rig.last("mail");
      expect(request.verb === "mail" ? request.request.after : undefined).toEqual(new Map());
      rig.answer("mail", page([copy(5, { before: 0n }), copy(6), copy(7)], 7n, { gaps: [gap()] }));
      expect(messages(rig)).toEqual(["m5", "m7", "m5", "m6", "m7"]);
      expect(giveGap(rig, "handled").calls("receipt").length).toBeGreaterThanOrEqual(2);
      ack(rig.word("m5", "handled").word("m7", "handled"));
      rig.advance(rig.now + 60_000);
      expect(
        places(rig)
          .slice(2)
          .filter((place) => (place ?? 0n) > 5n)
      ).toEqual([]);
      ack(rig.word("m6", "handled")).advance(rig.now + 60_000);
      expect(places(rig).at(-1)).toBe(7n);
    }
  );

  test.each(forms)(
    "LO17: a newer message that is handled first is confirmed only with it%s",
    (_, hears6) => {
      const rig = comes(hears6(confirmed()), copy(8)).word("m8", "handled");
      expect(places(rig).filter((place) => (place ?? 0n) > 7n)).toEqual([]);
      rig.answer("mail", page([...shown().copies, copy(8)]));
      for (const id of ["m5", "m6", "m7"]) rig.word(id, "handled");
      ack(rig).advance(rig.now + 60_000);
      expect(messages(rig).filter((id) => id === "m6")).toHaveLength(1);
      expect(places(rig).at(-1)).toBe(8n);
    }
  );

  const behind = () => page([copy(5, { before: 0n })], 5n);

  test.each(forms)(
    "after a break the read for 6 stays owed where the first page ends at 5%s",
    (_, hears6) => {
      const rig = reconnect(hears6(confirmed()));
      expect(rig.last("mail").request).toMatchObject({ request: { after: new Map(), reach: 6n } });
      rig.answer("mail", behind());
      const after = new Map([[session, 5n]]);
      expect(rig.last("mail").request).toMatchObject({ request: { after, reach: 6n } });
      rig.answer("mail", page([copy(6), copy(7)]));
      expect(messages(rig).slice(-2)).toEqual(["m6", "m7"]);
      const reads = rig.calls("mail").length;
      rig.advance(rig.now + 60_000);
      expect(rig.calls("mail")).toHaveLength(reads);
    }
  );

  test.each(forms)(
    "after a second break too, and while each page ends at 5 the reads go with growing pauses%s",
    (_, hears6) => {
      const rig = reconnect(hears6(confirmed())).answer("mail", behind());
      reconnect(rig).answer("mail", behind());
      const since = rig.now;
      const at: number[] = [];
      let answered = 0;
      while (rig.now < since + 120_000) {
        const { call } = rig.last("mail");
        if (call !== answered) at.push((rig.now - since) / 1_000);
        if (call !== answered) rig.answer("mail", page([], 5n));
        answered = call;
        rig.advance(rig.now + 1_000);
      }
      expect(at).toEqual([0, 5, 15, 35, 65, 95]);
    }
  );

  test("after a break no read names a number that came while another mailbox was the present one", () => {
    const rig = confirmed();
    comes(rig, copy(1, { message_id: "way" }), "m2");
    rig.answer("mail", page([], 1n, { mailbox_id: "m2" }));
    comes(rig, copy(1, { message_id: "back" }));
    const read = rig.last("mail");
    comes(rig, copy(3, { message_id: "early" }));
    answerTo(rig, read, { result: page([], 5n) });
    expect(rig.state.mailbox).toMatchObject({ store: "m1", number: { seq: 5n } });
    expect(rig.state.mailbox.dropped).toMatchObject([{ id: "early", isAway: true }]);
    reconnect(rig);
    expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  });

  test("a page that was asked for before such a copy ends no hold of it, and the next one from the start does", () => {
    const rig = reconnect(confirmed());
    rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 6n } }).run();
    const reads = rig.calls("mail").length;
    ack(rig.answer("mail", page([], 7n)));
    comes(rig, copy(8)).word("m8", "handled");
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect(places(rig).filter((place) => (place ?? 0n) > 7n)).toEqual([]);
    ack(rig.answer("mail", page([copy(8)]))).advance(rig.now + 60_000);
    expect(places(rig).at(-1)).toBe(8n);
  });

  test("RD14: a late page from the start that shows the 0 lets the receipt for 5 go, and none for more before 6 is handled", () => {
    const rig = confirmed();
    reconnect(rig).advance(rig.now + 5_000);
    const [older, newer] = rig.calls("mail").slice(-2);
    if (older === undefined || newer === undefined) throw new Error("no second try");
    answerTo(rig, newer, { result: page([], 7n) });
    comes(ack(rig), copy(6));
    const sent = places(rig).length;
    const since = () =>
      places(rig)
        .slice(sent)
        .filter((place) => place !== undefined);
    answerTo(rig, older, { result: shown() });
    rig.advance(rig.now + 4_000);
    expect(since()).toEqual([]);
    expect(messages(rig)).toEqual(["m5", "m7"]);
    rig.answer("mail", shown());
    rig.word("m5", "handled").word("m7", "handled");
    rig.advance(rig.now + 60_000);
    expect(new Set(since())).toEqual(new Set([5n]));
    ack(rig.word("m6", "handled")).advance(rig.now + 60_000);
    expect(places(rig).at(-1)).toBe(7n);
  });
});

describe("a try of a read is heard until its answer, for two minutes at most", () => {
  const both = [copy(1), copy(2)];
  const answers = (rig: Rig, call: number, result: SessionMailPage): Rig =>
    rig.event({ kind: "answer", call, answer: { request_id: `${call}`, result } }).run();

  function twoTries() {
    const rig = reconnect(new Rig().start().answer("mail", page(both))).answer("mail", page(both));
    rig.word("m1", "handled").word("m2", "not-now");
    rig.advance(5000).advance(10_000);
    const [older, newer] = rig.calls("mail").slice(-2);
    if (older === undefined || newer === undefined) throw new Error("no second try");
    expect(newer.request.request).toEqual(expect.objectContaining({ after: new Map() }));
    return { rig, older: older.call, newer: newer.call };
  }

  for (const when of ["before", "after"] as const)
    test(`RD14: the dropped page of the older try alone shows message 1, ${when} the receipt's answer, and the receipt goes once more`, () => {
      const { rig, older, newer } = twoTries();
      answers(rig, newer, page([copy(2)]));
      const receipts = rig.calls("receipt").length;
      if (when === "after") ack(rig);
      answers(rig, older, page(both));
      if (when === "before") ack(rig);
      expect(rig.calls("receipt")).toHaveLength(receipts + 1);
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
      reconnect(rig).answer("mail", page(both));
      expect(messages(rig)).toEqual(["m1", "m2", "m2"]);
    });

  test("rule 9: a gap that a page names while its receipt is out is told once and goes once more", () => {
    const rig = idle();
    const mail = { ...known(), gaps: true };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    rig.answer("mail", page([], 0n, { gaps: [gap()] }));
    giveGap(rig, "handled");
    const receipts = rig.calls("receipt").length;
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap())]);
    rig
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
      .run();
    rig.answer("mail", page([copy(1)], 1n, { gaps: [gap()] }));
    ack(rig);
    expect(rig.calls("receipt")).toHaveLength(receipts + 1);
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap())]);
    expect(rig.given().filter(({ item }) => item.kind === "gap")).toHaveLength(1);
  });

  test("rule 11: the wait of a dropped page holds the next read", () => {
    const { rig, older, newer } = twoTries();
    answers(rig, newer, page(both, 2n));
    answers(rig, older, page([], 2n, { retry_after_ms: 60_000 }));
    rig
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(3n) })
      .run();
    const reads = rig.calls("mail").length;
    rig.advance(69_999);
    expect(rig.calls("mail")).toHaveLength(reads);
    rig.advance(70_000);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
  });

  for (const [ms, isHeld] of [
    [119_999, true],
    [120_000, false],
  ] as const)
    test(`a refusal of it is heard for less than two minutes: after ${ms} ms its wait of an hour holds the next read: ${isHeld}`, () => {
      const rig = waiting(false);
      const { call } = rig.last("mail");
      rig.advance(95_000);
      const reads = rig.calls("mail").length;
      rig.now = ms;
      const refusal = { code: "unavailable", retry_after_ms: 60 * 60_000 } as const;
      rig.event({ kind: "answer", call, answer: { request_id: "x", refusal } }).run();
      rig.advance(150_000);
      expect(rig.calls("mail").length === reads).toBe(isHeld);
    });
});

test("NF7: one message with two numbers is given once and both numbers pass after its refusal is answered", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6, { message_id: "m5" })]));
  expect(messages(rig)).toEqual(["m5"]);
  rig.word("m5", "never");
  expect(rig.calls("refuse")).toHaveLength(1);
  expect(rig.calls("receipt")).toHaveLength(0);
  rig.answer("refuse", { status: "refused" });
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(6n);
  expect(messages(rig)).toEqual(["m5"]);
});

test("rule 3: a page without the own mailbox in its through leaves the word on the last handled message to the first normal page", () => {
  const host_handled = { message_id: "m1", log_id: "l1", log_seq: 10n };
  const rig = new Rig().start();
  rig.answer("mail", page([], 0n, { through: new Map(), retry_after_ms: 2000 }));
  rig.advance(rig.now + 2000).answer("mail", page([], 1n, { host_handled }));
  expect(rig.acts).toContainEqual({
    kind: "tell",
    notice: { kind: "last-handled", messageId: "m1" },
  });
});

const beat = (rig: Rig, mail: ReturnType<typeof known>): Rig =>
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
const second = { mailbox_id: "m2" } as const;
const moved = (rig: Rig, newest = 0n): Rig => beat(rig, { ...known(newest), ...second });
const liveOfFirst = (rig: Rig): Rig =>
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
const unnamed = { verb: "mail", request: { after: new Map() } } as const;

describe("LV12: a mailbox that was left is named again", () => {
  for (const by of ["a live copy", "a heartbeat from before the move"] as const)
    test(`third run: ${by} names it, and the wait of the present one holds the read`, () => {
      const rig = idle();
      const fence = heartbeatFence(rig.state, rig.now);
      moved(rig).answer("mail", page([], 5n, { ...second, retry_after_ms: 60_000 }));
      const reads = rig.calls("mail").length;
      if (by === "a live copy") liveOfFirst(rig);
      else rig.event({ kind: "heartbeat", fence, mail: known(1n) }).run();
      rig.advance(59_999);
      expect(rig.calls("mail")).toHaveLength(reads);
      rig.advance(60_000);
      expect(rig.calls("mail")).toHaveLength(reads + 1);
      expect(rig.last("mail").request).toEqual(unnamed);
      rig.answer("mail", page([copy(1)]));
      expect(messages(rig)).toEqual(["m1"]);
    });

  test("neither a full row nor what waits in memory holds that read", () => {
    const three = [1, 2, 3].map((seq) => copy(seq, { message_id: `x${seq}` }));
    const rig = moved(idle(2)).answer("mail", page(three, 3n, second));
    const reads = rig.calls("mail").length;
    liveOfFirst(rig);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect(rig.last("mail").request).toEqual(unnamed);
    rig.answer("mail", page(three, 3n, second)).word("x1", "handled");
    expect(messages(rig)).toEqual(["x1", "x2", "x3"]);
  });
});

describe("LV12, sixth run: 16 messages are open, and the read for another mailbox fails", () => {
  const full = Array.from({ length: 16 }, (_, index) =>
    copy(index + 1, { message_id: `x${index}` })
  );
  const refusal = { code: "unavailable" as const, retry_after_ms: 9_000 };
  for (const [how, next] of [
    ["has no answer", 5_000],
    ["is answered `unavailable`", 9_000],
  ] as const)
    for (const isLeft of [true, false])
      test(`the read ${how} and goes again though no slot is free, for a mailbox that was ${isLeft ? "left" : "never seen"}`, () => {
        const rig = isLeft ? moved(idle()) : new Rig().start();
        rig.answer("mail", page(full, 16n, isLeft ? second : {}));
        expect(messages(rig)).toHaveLength(16);
        const reads = rig.calls("mail").length;
        if (isLeft) liveOfFirst(rig);
        else moved(rig);
        expect(rig.calls("mail")).toHaveLength(reads + 1);
        const { call } = rig.last("mail");
        if (next === 9_000)
          rig.event({ kind: "answer", call, answer: { request_id: "x", refusal } }).run();
        rig.advance(next - 1);
        expect(rig.calls("mail")).toHaveLength(reads + 1);
        rig.advance(next);
        expect(rig.calls("mail")).toHaveLength(reads + 2);
        expect(rig.last("mail").request).toEqual(unnamed);
      });
});

describe("LV12, fourth run: the host puts off a copy of m1 while m2 is present", () => {
  const openInFirst = (copies: readonly SessionMailCopy[]): Rig => {
    const rig = new Rig().start().answer("mail", page([copy(1)]));
    return moved(rig)
      .answer("mail", page(copies, undefined, second))
      .advance(1_000);
  };
  const again = (seq: number) => copy(seq, { message_id: "m1" });

  test("m2 has shown the message: it is read anew at once, and the host gets it after five seconds", () => {
    const rig = openInFirst([again(4)]);
    const reads = rig.calls("mail").length;
    rig.word("m1", "not-now");
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect(rig.last("mail").request).toEqual(
      expect.objectContaining({
        request: expect.objectContaining({ after: new Map() }),
      })
    );
    rig.answer("mail", page([again(4)], 4n, second)).advance(5_999);
    expect(messages(rig)).toEqual(["m1"]);
    rig.advance(6_000);
    expect(messages(rig)).toEqual(["m1", "m1"]);
    expect(currentReceipt(rig.word("m1", "handled"))).toEqual(
      expect.objectContaining({
        mailbox_id: "m2",
        places: new Map([[session, { seq: 4n, log_seq: 40n, log_id: "l1" }]]),
      })
    );
  });

  test("m2 has not shown it: that holds neither a read nor a message of m2", () => {
    const rig = openInFirst([copy(1, { message_id: "x" })]);
    const reads = rig.calls("mail").length;
    rig.word("m1", "not-now");
    expect(rig.calls("mail")).toHaveLength(reads);
    moved(rig, 2n);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect(rig.last("mail").request).toEqual(
      expect.objectContaining({
        request: expect.objectContaining({ after: new Map([[session, 1n]]) }),
      })
    );
    rig.answer("mail", page([copy(2, { message_id: "y" })], 2n, second));
    expect(messages(rig)).toEqual(["m1", "x", "y"]);
  });

  for (const [at, isHeld] of [
    [5_999, true],
    [6_000, false],
  ] as const)
    test(`the five seconds stay with the copy where m2 shows it only then, at ${at}: ${isHeld}`, () => {
      const rig = openInFirst([copy(1, { message_id: "x" })]);
      moved(rig.word("m1", "not-now"), 2n).advance(at);
      rig.answer("mail", page([again(2)], 2n, second));
      expect(messages(rig)).toEqual(isHeld ? ["m1", "x"] : ["m1", "x", "m1"]);
      rig.advance(6_000);
      expect(messages(rig)).toEqual(["m1", "x", "m1"]);
    });

  test("the five seconds stay with a copy that the host put off before the move, also where a second page brings it", () => {
    const rig = moved(
      new Rig()
        .start()
        .answer("mail", page([copy(1)]))
        .word("m1", "not-now"),
      2n
    );
    const more = { ...second, more: true };
    rig.answer("mail", page([copy(1, { message_id: "x" })], 1n, more));
    rig.answer("mail", page([again(2)], 2n, second)).advance(4_999);
    expect(messages(rig)).toEqual(["m1", "x"]);
    expect(messages(rig.advance(5_000))).toEqual(["m1", "x", "m1"]);
  });

  test("what stands before it goes at once, a gap too, and what stands behind it waits with it", () => {
    const rig = openInFirst([copy(1, { message_id: "x" })]);
    moved(rig.word("m1", "not-now"), 4n);
    const lost = { ...gap(20), mailbox_id: "m2" };
    const copies = [copy(2, { message_id: "y" }), again(3), copy(4, { message_id: "z" })];
    rig.answer("mail", page(copies, 4n, { ...second, gaps: [lost] }));
    expect(rig.given().filter(({ item }) => item.kind === "gap")).toHaveLength(1);
    expect(messages(giveGap(rig, "handled"))).toEqual(["m1", "x", "y"]);
    rig.advance(3_000).word("y", "handled").advance(5_999);
    expect(messages(rig)).toEqual(["m1", "x", "y"]);
    expect(messages(rig.advance(6_000))).toEqual(["m1", "x", "y", "m1", "z"]);
  });
});

test("rule 3: the page after a recovery gives its gap at once, though the host has just put off a copy", () => {
  const rig = idle();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(2n) })
    .run();
  rig.answer("mail", page([copy(1), copy(2)])).word("m2", "not-now");
  const none = { ...known(2n), list_seq: null };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: none }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  rig.answer("list", STORED);
  saveAll(rig);
  rig.answer("mail", page([copy(3)], 3n, { gaps: [gap()] }));
  expect(rig.given().filter(({ item }) => item.kind === "gap")).toHaveLength(1);
  giveGap(rig, "handled").advance(4_999);
  expect(messages(rig)).toEqual(["m1", "m2"]);
  expect(messages(rig.advance(5_000))).toEqual(["m1", "m2", "m2", "m3"]);
});

describe("rule 3 and RD13: the read of a recovery beside an older read", () => {
  const lost = () => {
    const rig = idle();
    rig
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(2n) })
      .run();
    for (const at of [5_000, 15_000, 35_000]) rig.advance(at);
    return rig;
  };
  const recover = (rig: Rig) => {
    rig.answer("list", { status: "no_list", last_write: null });
    saveAll(rig);
    rig.answer("list", STORED);
    saveAll(rig);
  };

  test("it goes at once where the newest try was answered, though older tries are out and their pause runs", () => {
    const rig = lost();
    const answer = { request_id: "x", refusal: { code: "no_list" as const } };
    rig.event({ kind: "answer", call: rig.last("mail").call, answer }).run();
    const reads = rig.calls("mail").length;
    recover(rig);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
  });

  test("it waits while the newest try has no answer, and goes at once when that answer comes and is dropped", () => {
    const rig = lost();
    const reads = rig.calls("mail").length;
    const none = { ...known(2n), list_seq: null };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: none }).run();
    recover(rig);
    expect(rig.calls("mail")).toHaveLength(reads);
    rig.answer("mail", page([copy(1)], 1n));
    expect(messages(rig)).toEqual([]);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect(rig.last("mail").request).toEqual(
      expect.objectContaining({
        request: expect.objectContaining({ after: new Map([[session, 0n]]) }),
      })
    );
  });
});

test("rule 3: each message that is put off waits out its own five seconds, whatever the host says of another", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig.word("m2", "not-now").advance(3_000).word("m3", "handled").word("m4", "not-now");
  expect(messages(rig.advance(4_000).word("m1", "handled").advance(4_999))).toHaveLength(4);
  expect(messages(rig.advance(5_000)).slice(4)).toEqual(["m2"]);
  expect(messages(rig.advance(7_999)).slice(4)).toEqual(["m2"]);
  expect(messages(rig.advance(8_000)).slice(4)).toEqual(["m2", "m4"]);
});

test("rule 9: gaps that came to a full row go at once, in order, when the host puts off a message from before them", () => {
  const full = Array.from({ length: 16 }, (_, n) => copy(n + 1));
  const rig = reconnect(new Rig().start().answer("mail", page(full)));
  rig.answer("mail", page([copy(17)], 17n, { gaps: [gap(20), gap(21)] }));
  const gaps = () => rig.given().flatMap(({ item }) => (item.kind === "gap" ? [item.gap] : []));
  rig.word("m2", "not-now");
  expect(gaps()).toEqual([gap(20)]);
  rig.word("m1", "handled");
  expect(gaps()).toEqual([gap(20), gap(21)]);
});

describe("rule 5: a receipt names the newest message that the host handled, also after its mailbox has gone", () => {
  const first = { message_id: "m1", log_id: "l1", log_seq: 10n };

  test("the receipt of its own mailbox is answered other_mailbox", () => {
    const rig = new Rig()
      .start()
      .answer("mail", page([copy(1)]))
      .word("m1", "handled");
    const { call } = rig.last("receipt");
    const refusal = { code: "other_mailbox", mailbox_id: "m2" } as const;
    rig.event({ kind: "answer", call, answer: { request_id: "x", refusal } }).run();
    rig.answer("mail", page([], 0n, second));
    expect(currentReceipt(rig)).toMatchObject({ mailbox_id: "m2", handled: first });
    const receipts = ack(rig).calls("receipt").length;
    rig.advance(60_000);
    expect(rig.calls("receipt")).toHaveLength(receipts);
  });

  test("a page has named the mailbox before that answer does, and the next receipt goes at once", () => {
    const rig = new Rig()
      .start()
      .answer("mail", page([copy(1)]))
      .word("m1", "handled");
    const { call } = rig.last("receipt");
    moved(rig).answer("mail", page([], 0n, second));
    expect(rig.last("receipt").call).toBe(call);
    const refusal = { code: "other_mailbox", mailbox_id: "m2" } as const;
    rig.event({ kind: "answer", call, answer: { request_id: "x", refusal } }).run();
    expect(currentReceipt(rig)).toMatchObject({ mailbox_id: "m2", handled: first });
  });

  const refusedByLeft = () => {
    const rig = new Rig().start().answer("mail", page([], 0n));
    ack(rig);
    ack(moved(rig).answer("mail", page([copy(1)], 1n, second)));
    rig.word("m1", "handled");
    const refusal = { code: "other_mailbox", mailbox_id: "m1" } as const;
    const answered = ({ call } = rig.last("receipt")) => {
      rig.event({ kind: "answer", call, answer: { request_id: "x", refusal } }).run();
      return rig.calls("receipt").length;
    };
    return { rig, answered };
  };

  test("a receipt answered with a mailbox that was left goes again after growing pauses", () => {
    const { rig, answered } = refusedByLeft();
    const sent = answered();
    const start = rig.now;
    expect(rig.advance(start + 4_999).calls("receipt")).toHaveLength(sent);
    expect(rig.advance(start + 5_000).calls("receipt")).toHaveLength(sent + 1);
    answered();
    expect(rig.advance(start + 14_999).calls("receipt")).toHaveLength(sent + 1);
    expect(rig.advance(start + 15_000).calls("receipt")).toHaveLength(sent + 2);
  });

  test("that pause ends with the page that says that m1 stands", () => {
    const { rig, answered } = refusedByLeft();
    const sent = answered();
    rig.answer("mail", page([copy(1)], 1n));
    expect(rig.calls("receipt")).toHaveLength(sent + 1);
    expect(currentReceipt(rig)).toMatchObject({ mailbox_id: "m1" });
  });

  test("a page that says that m2 stands leaves that pause as it is", () => {
    const { rig, answered } = refusedByLeft();
    const sent = answered();
    rig.answer("mail", page([copy(1)], 1n, second));
    expect(rig.advance(4_999).calls("receipt")).toHaveLength(sent);
    expect(rig.advance(5_000).calls("receipt")).toHaveLength(sent + 1);
    expect(currentReceipt(rig)).toMatchObject({ mailbox_id: "m2" });
  });

  test("a newer try that has no answer yet keeps its own pause", () => {
    const { rig, answered } = refusedByLeft();
    const first = rig.last("receipt");
    rig.advance(5_000);
    expect(rig.last("receipt").call).toBeGreaterThan(first.call);
    const sent = answered(first);
    rig.answer("mail", page([copy(1)], 1n, second));
    expect(rig.calls("receipt")).toHaveLength(sent);
  });

  test("the host handles it only after the move", () => {
    const rig = new Rig().start().answer("mail", page([copy(1)]));
    ack(moved(rig).answer("mail", page([], 0n, second)));
    rig.word("m1", "handled");
    expect(currentReceipt(rig)).toMatchObject({ mailbox_id: "m2", handled: first });
  });
});

describe("RC7: the refusal goes first", () => {
  const verbs = (rig: Rig, from: number) =>
    rig.acts.slice(from).flatMap((act) => (act.kind === "call" ? [act.request.verb] : []));

  for (const isEnding of [false, true])
    test(`one that can go now goes before the receipt of the same moment, at the end of the session: ${isEnding}`, () => {
      const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
      const [one, two] = rig.given();
      const from = rig.acts.length;
      if (one === undefined || two === undefined) throw new Error("not given");
      rig.event({ kind: "word", call: one.call, word: "handled" });
      rig.event({ kind: "word", call: two.call, word: "never" });
      if (isEnding) rig.event({ kind: "close", withinMs: 1_000 });
      expect(verbs(rig.run(), from)).toEqual(["refuse", "receipt"]);
    });

  test("one that is out or waits for its pause holds only the places from its copy on", () => {
    const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
    rig.word("m2", "never").advance(1_000).word("m1", "handled");
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    ack(rig).word("m3", "handled");
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    expect(currentReceipt(rig).handled?.message_id).toBe("m3");
  });
});

test("rule 5: a place that was answered lower goes at once after the first page of a new connection", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "handled");
  const low = { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) };
  rig.answer("receipt", low).advance(5_000).answer("receipt", low).advance(6_000);
  const receipts = rig.calls("receipt").length;
  reconnect(rig);
  expect(rig.calls("receipt")).toHaveLength(receipts);
  const host_handled = { message_id: "m1", log_id: "l1", log_seq: 10n };
  rig.answer("mail", page([copy(1)], 1n, { host_handled }));
  expect(rig.calls("receipt")).toHaveLength(receipts + 1);
  expect(currentReceipt(rig).handled).toBeNull();
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});

test("rule 1: a message whose higher number came live and was dropped is given once, though a first page passes that number without it", () => {
  const twice = (seq: number) => copy(seq, { message_id: "b" });
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: twice(3) } }).run();
  reconnect(rig).answer("mail", page([copy(1)], 3n));
  reconnect(rig).answer("mail", page([copy(1), twice(2)], 2n));
  ack(ack(rig.word("m1", "handled").word("b", "handled")));
  beat(rig, known(3n)).answer("mail", page([twice(3)], 3n));
  expect(messages(rig)).toEqual(["m1", "b"]);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(3n);
});

describe("rule 8: a refused message stays known while the program runs", () => {
  const refused = (): Rig => {
    const rig = new Rig()
      .start()
      .answer("mail", page([copy(1)]))
      .word("m1", "never");
    return ack(rig.answer("refuse", { status: "refused" }));
  };

  test("a first page that shows it much later brings neither a give nor another refusal", () => {
    const rig = reconnect(refused().advance(600_000)).answer("mail", page([copy(1)]));
    expect(messages(rig)).toEqual(["m1"]);
    expect(rig.calls("refuse")).toHaveLength(1);
  });

  test("and it holds back no end of the session", () => {
    const rig = refused().event({ kind: "down" }).event({ kind: "up" });
    rig.event({ kind: "close", withinMs: 10_000 }).run();
    expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toHaveLength(1);
  });
});
