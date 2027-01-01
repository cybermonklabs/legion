import { describe, expect, test } from "bun:test";
import {
  ack,
  answerTo,
  copy,
  currentReceipt,
  idle,
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  saves,
  session,
  withOptions,
} from "../../test/native/session-bench";
import { hasEnded } from "../native/session";

test("EN1: close waits for two host calls and an unanswered receipt, and leaves the list", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m1", "handled").event({ kind: "close", withinMs: 10_000 }).run();
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(0);
  rig.word("m2", "handled").word("m3", "handled");
  ack(rig);
  ack(rig);
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
  expect(rig.calls("list")).toHaveLength(1);
  expect(hasEnded(rig.state, rig.now)).toBe(false);
  rig.event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});

test("EN1: close is not complete before presence-ended", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page())
    .answer("receipt", {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]),
    });
  rig.event({ kind: "close", withinMs: 10_000 }).run();
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
  expect(hasEnded(rig.state, rig.now)).toBe(false);
  rig.event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});

test("EN2: a ready final receipt precedes presence end even inside a one-second bound", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  const before = rig.acts.length;
  rig.event({ kind: "word", call: 1, word: "handled" });
  rig.event({ kind: "close", withinMs: 1000 }).run();
  const acts = rig.acts.slice(before);
  const receipt = acts.findIndex((act) => act.kind === "call" && act.request.verb === "receipt");
  const end = acts.findIndex((act) => act.kind === "end-presence");
  expect(receipt).toBeGreaterThanOrEqual(0);
  expect(end).toBeGreaterThan(receipt);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  expect(hasEnded(rig.state, 1000)).toBe(true);
});

test("EN2: the presence share starts at latest two seconds before the bound", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.event({ kind: "end", withinMs: 1000 }).run();
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
  expect(hasEnded(rig.state, 999)).toBe(false);
  expect(hasEnded(rig.state, 1000)).toBe(true);
});

test("EN3: a late answer to any list-end try completes only this ending", () => {
  const rig = idle().event({ kind: "end", withinMs: 5000 }).run();
  const first = rig.last("list");
  rig.advance(250).advance(500);
  expect(rig.last("list").request).toEqual({
    verb: "list",
    request: { end: true, list_id: "list1" },
  });
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "first", result: { status: "ended" } },
    })
    .event({ kind: "presence-ended" })
    .run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});

for (const isFirst of [true, false])
  test(`EN3: a bad_request to the ${isFirst ? "first" : "newest"} try of a list end answers it, and the host is told once`, () => {
    const rig = idle();
    rig.event({ kind: "end", withinMs: 5_000 }).run().advance(250);
    const tries = rig.calls("list").slice(-2);
    expect(tries.map(({ request }) => request.request)).toMatchObject([
      { end: true },
      { end: true },
    ]);
    const [first, newest] = tries;
    if (first === undefined || newest === undefined) throw new Error("no two tries");
    const before = rig.acts.length;
    const answer = { request_id: "wrong", refusal: { code: "bad_request" } } as const;
    const told = { kind: "tell", notice: { kind: "call-unfit", call: "list" } } as const;
    rig.event({ kind: "answer", call: (isFirst ? first : newest).call, answer }).run();
    expect(rig.acts.slice(before)).toEqual([told]);
    rig.event({ kind: "answer", call: (isFirst ? newest : first).call, answer }).run();
    expect(rig.advance(4_000).acts.slice(before)).toEqual([told]);
    rig.event({ kind: "presence-ended" }).run();
    expect(hasEnded(rig.state, rig.now)).toBe(true);
  });

test("EN3: unavailable list ends repeat after the short pause, not the named wait", () => {
  const rig = idle().event({ kind: "end", withinMs: 5000 }).run();
  const first = rig.last("list");
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "end", refusal: { code: "unavailable", retry_after_ms: 86_400_000 } },
    })
    .run();
  rig.advance(250);
  expect(
    rig.calls("list").filter((act) => act.kind === "call" && "end" in act.request.request)
  ).toHaveLength(2);
  rig.answer("list", { status: "ended" }).event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});

test("EN3: end after close sends its list end without another presence end", () => {
  const rig = idle().event({ kind: "close", withinMs: 5000 }).run();
  rig.event({ kind: "end", withinMs: 5000 }).run();
  expect(rig.last("list").request).toEqual({
    verb: "list",
    request: { end: true, list_id: "list1" },
  });
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
});

test("EN3: the host keeps its saved list over the session's own end, and the next start names it", () => {
  const rig = new Rig().event({ kind: "up" }).run();
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 12n, topics: ["T"] } });
  saveAll(rig);
  rig.answer("mail", page());
  ack(rig);
  rig.event({ kind: "end", withinMs: 5000 }).run();
  rig.answer("list", { status: "ended" }).event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
  const news = saves(rig).map((save) => save.news);
  expect(news.some(({ followsGone }) => followsGone)).toBe(false);
  const savedList = news.flatMap(({ list: saved }) => (saved === undefined ? [] : [saved])).at(-1);
  if (savedList === undefined) throw new Error("the host has no list");
  const next = withOptions({ changes: [], isNew: false, savedList });
  next.event({ kind: "up" }).run();
  expect(next.last("list").request).toMatchObject({
    request: { start: true, base: { log_id: "l1", list_seq: 12n } },
  });
});

for (const isFirst of [true, false])
  test(`EN3: list end repeats quickly and any outstanding try can answer it${isFirst ? "" : ", also the last one"}`, () => {
    const rig = new Rig()
      .start()
      .answer("mail", page())
      .answer("receipt", {
        mailbox_id: "m1",
        log_id: "l1",
        places: new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]),
      });
    rig.event({ kind: "end", withinMs: 5000 }).run();
    const first = rig.last("list");
    expect(first.request.request).toEqual({ end: true, list_id: "list1" });
    rig.advance(250);
    expect(
      rig.calls("list").filter((act) => act.kind === "call" && "end" in act.request.request)
    ).toHaveLength(2);
    rig
      .event({
        kind: "answer",
        call: isFirst ? first.call : rig.last("list").call,
        answer: { request_id: "end", result: { status: "ended" } },
      })
      .run();
    rig.event({ kind: "presence-ended" }).run();
    expect(hasEnded(rig.state, rig.now)).toBe(true);
    const count = rig.calls("list").length;
    rig.advance(1000);
    expect(rig.calls("list")).toHaveLength(count);
  });

test("EN4: close waits for the first page before sending the pending receipt", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  reconnect(rig).event({ kind: "close", withinMs: 5000 }).run();
  expect(rig.calls("receipt")).toHaveLength(1);
  rig.answer("mail", page([copy(1)]));
  expect(rig.calls("receipt")).toHaveLength(2);
  ack(rig);
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
});

function refusedAcrossABreak(copies: Parameters<typeof page>[0], waitMs?: number): Rig {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(3)]));
  ack(rig.word("m1", "handled")).word("m3", "never");
  if (waitMs !== undefined) {
    const refusal = { code: "unavailable", retry_after_ms: waitMs } as const;
    rig.event({
      kind: "answer",
      call: rig.last("refuse").call,
      answer: { request_id: "late", refusal },
    });
  }
  rig
    .event({ kind: "down" })
    .event({ kind: "close", withinMs: 10_000 })
    .event({ kind: "up" })
    .run();
  const host_handled = { message_id: "m1", log_id: "l1", log_seq: 10n };
  return rig.answer("mail", page(copies, 2n, { more: true, host_handled }));
}
const presenceEnds = (rig: Rig): number =>
  rig.acts.filter(({ kind }) => kind === "end-presence").length;

test("EN4: close reads the next page where a refusal without an answer waits for its message, and then ends", () => {
  const rig = ack(refusedAcrossABreak([]));
  expect(presenceEnds(rig)).toBe(0);
  const before = rig.calls("refuse").length;
  rig.answer("mail", page([copy(3)]));
  expect(rig.calls("refuse")).toHaveLength(before + 1);
  expect(presenceEnds(rig)).toBe(0);
  ack(rig.answer("refuse", { status: "refused" }));
  expect(presenceEnds(rig)).toBe(1);
});

test.each([0, 1])(
  "EN4: close with 16 messages open and %d more waiting ends in its time without the refusal that a later page would show",
  (waiting) => {
    const copies = Array.from({ length: 18 + waiting }, (_, n) => copy(n + 1));
    const rig = new Rig().start().answer("mail", page(copies));
    ack(rig.word("m1", "handled")).word("m16", "never");
    expect(messages(rig)).toHaveLength(18);
    rig
      .event({ kind: "down" })
      .event({ kind: "close", withinMs: 10_000 })
      .event({ kind: "up" })
      .run();
    const before = rig.calls("refuse").length;
    const shown = rig.answer("mail", page(copies.slice(1, 15), 15n, { more: true })).state;
    const reads = rig.calls("mail").length;
    expect(shown.attempts.map(({ kind }) => kind)).not.toContain("mail");
    for (const at of [5_000, 7_999]) rig.advance(at);
    expect(presenceEnds(rig)).toBe(0);
    rig.advance(8_000);
    expect(presenceEnds(rig)).toBe(1);
    expect(rig.calls("mail")).toHaveLength(reads);
    expect(rig.calls("refuse")).toHaveLength(before);
    const places = rig
      .calls("receipt")
      .flatMap(({ request }) => (request.verb === "receipt" ? [...request.request.places] : []));
    expect(places.every(([, { seq }]) => seq < 16n)).toBe(true);
  }
);

test("EN4: close reads on for the refusal once the host has finished one of its 16 messages", () => {
  const copies = Array.from({ length: 18 }, (_, n) => copy(n + 1));
  const rig = new Rig().start().answer("mail", page(copies));
  ack(rig.word("m1", "handled")).word("m16", "never");
  rig
    .event({ kind: "down" })
    .event({ kind: "close", withinMs: 10_000 })
    .event({ kind: "up" })
    .run();
  const before = rig.calls("refuse").length;
  rig.answer("mail", page(copies.slice(1, 15), 15n, { more: true }));
  const reads = rig.calls("mail").length;
  rig.word("m17", "handled");
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  rig.answer("mail", page(copies.slice(15)));
  expect(rig.calls("refuse")).toHaveLength(before + 1);
});

function endsWithTheRefusal(rig: Rig): void {
  const before = rig.calls("refuse").length;
  rig.answer("mail", page([copy(3)]));
  expect(rig.calls("refuse")).toHaveLength(before + 1);
  expect(presenceEnds(rig)).toBe(0);
  while (presenceEnds(rig) === 0) {
    const [open] = rig.state.attempts.filter(({ kind }) => kind === "refuse" || kind === "receipt");
    if (open?.kind === "refuse") rig.answer("refuse", { status: "refused" });
    else ack(rig);
  }
  expect(messages(rig)).toEqual(["m1", "m3"]);
}

test("EN4: close reads the page with a refused message also behind a copy that the host gets no more", () => {
  const rig = refusedAcrossABreak([copy(2)]);
  expect(presenceEnds(rig)).toBe(0);
  endsWithTheRefusal(rig);
});

test("EN4: a session that ends keeps no message of the pages on the way to a refused one, and its place stays below them", () => {
  const rig = refusedAcrossABreak([copy(2)]);
  expect(rig.state.row.entries.flatMap(({ key }) => (key === "m2" ? [key] : []))).toEqual([]);
  endsWithTheRefusal(rig);
  const { request } = rig.last("receipt");
  if (request.verb !== "receipt") throw new Error("no receipt");
  expect(request.request.places.get(session)?.seq).toBe(1n);
});

test("EN4: a place whose receipt the connection has lost goes again in the end, behind pages of 8", () => {
  const copies = Array.from({ length: 16 }, (_, n) => copy(n + 1));
  const rig = new Rig().start().answer("mail", page(copies));
  for (const { message_id } of copies) rig.word(message_id, "handled");
  const place = () => currentReceipt(rig).places.get(session)?.seq;
  expect(ack(rig) && place()).toBe(16n);
  reconnect(rig).event({ kind: "close", withinMs: 5_000 }).run();
  rig.answer("mail", page(copies.slice(1, 9), 9n, { more: true }));
  expect([place(), rig.last("mail").request]).toMatchObject([9n, { request: { reach: 16n } }]);
  ack(rig).answer("mail", page(copies.slice(9)));
  expect([rig.now, place(), presenceEnds(rig)]).toEqual([0, 16n, 0]);
  expect(presenceEnds(ack(rig))).toBe(1);
});

describe("EN4: close after a break in which the host has handled 16 messages", () => {
  const copies = Array.from({ length: 16 }, (_, n) => copy(n + 1));
  function handledInABreak(): Rig {
    const rig = new Rig().start().answer("mail", page(copies)).event({ kind: "down" }).run();
    for (const { message_id } of copies) rig.word(message_id, "handled");
    return rig.event({ kind: "close", withinMs: 10_000 }).event({ kind: "up" }).run();
  }
  const after = (rig: Rig) => {
    const { request } = rig.last("mail");
    return request.verb === "mail" ? (request.request.after.get(session) ?? 0n) : 0n;
  };

  test("reads the pages of 8 to the last one, and its receipt covers them all", () => {
    const rig = handledInABreak();
    rig.answer("mail", page(copies.slice(0, 8), 8n, { more: true }));
    expect([after(rig), presenceEnds(rig)]).toEqual([8n, 0]);
    rig.answer("mail", page(copies.slice(8)));
    while (presenceEnds(rig) === 0) ack(rig);
    expect(rig.now).toBe(0);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(16n);
  });

  test("reads on behind a page that ends below them without a word on more", () => {
    const rig = handledInABreak().answer("mail", page(copies.slice(0, 8)));
    expect([after(rig), presenceEnds(rig)]).toEqual([8n, 0]);
  });

  test("reads no further page for a receipt that the service has put off beyond the bound", () => {
    for (const [waitMs, ends] of [
      [60_000, 1],
      [2_000, 0],
    ] as const) {
      const rig = handledInABreak();
      rig.answer("mail", page(copies.slice(0, 8), 8n, { more: true }));
      const refusal = { code: "unavailable", retry_after_ms: waitMs } as const;
      answerTo(rig, rig.last("receipt"), { refusal });
      expect([waitMs, presenceEnds(rig)]).toEqual([waitMs, ends]);
    }
  });

  test("reads no page after the last of them, though more is to come", () => {
    const rig = handledInABreak().answer("mail", page(copies, 16n, { more: true }));
    const reads = rig.calls("mail").length;
    while (presenceEnds(rig) === 0) ack(rig);
    expect([rig.now, rig.calls("mail").length]).toEqual([0, reads]);
  });

  test("ends in its time where the service says more again and again and comes no further", () => {
    const rig = handledInABreak();
    const reads = rig.calls("mail").length;
    for (let now = 0; now <= 8_000; now += 50) {
      if (rig.state.attempts.some(({ kind }) => kind === "mail"))
        rig.answer("mail", page(copies.slice(0, 8), 8n, { more: true }));
      if (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
      rig.advance(now);
    }
    expect(presenceEnds(rig)).toBe(1);
    expect(rig.calls("mail").length - reads).toBeLessThan(8);
  });
});

test("EN4: the 5 seconds of a not now hold no read of a session that ends", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1), copy(3)]))
    .word("m3", "never");
  rig.event({ kind: "down" }).event({ kind: "end", withinMs: 10_000 }).event({ kind: "up" }).run();
  rig.answer("mail", page([copy(1)], 2n, { more: true })).word("m1", "not-now");
  rig.answer("mail", page([copy(3)]));
  expect(rig.last("mail").request).toMatchObject({ request: { after: new Map() } });
  rig.answer("mail", page([copy(1)], 2n, { more: true }));
  endsWithTheRefusal(rig);
});

test("EN4: close reads no further page for a refusal that the service has put off beyond the bound", () => {
  expect(presenceEnds(refusedAcrossABreak([], 60_000))).toBe(1);
  expect(presenceEnds(refusedAcrossABreak([], 2_000))).toBe(0);
});

test("EN4: close under new rights signs in before the page and pending receipt", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig
    .word("m1", "handled")
    .event({ kind: "rights" })
    .event({ kind: "up" })
    .event({ kind: "close", withinMs: 8000 })
    .run();
  expect(rig.calls("list")).toHaveLength(2);
  rig.answer("list", { status: "stored", list, added: [], refused: [] });
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page([copy(1)]));
  expect(rig.calls("receipt")).toHaveLength(2);
  ack(rig);
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
});

for (const forever of [false, true]) {
  test(`EN5: ${forever ? "end" : "close"} from inside give starts no later buffered copy`, () => {
    const rig = new Rig().start();
    const read = rig.last("mail");
    rig.event({
      kind: "answer",
      call: read.call,
      answer: {
        request_id: "read",
        result: page(Array.from({ length: 6 }, (_, n) => copy(n + 1))),
      },
    });
    while (rig.given().length === 0) rig.event({ kind: "time" });
    rig.event({ kind: forever ? "end" : "close", withinMs: 5000 }).word("m1", "handled");
    expect(messages(rig)).toEqual(["m1"]);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  });
}
