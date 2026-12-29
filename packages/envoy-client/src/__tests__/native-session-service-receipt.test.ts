import { describe, expect, test } from "bun:test";
import {
  A,
  at,
  B,
  bench,
  C,
  digest,
  HOUR,
  lost,
  numbers,
  Program,
  rightsTo,
  rules,
  SESSION,
  START,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

describe("the receipt", () => {
  test("neither the place nor the last handled copy goes back", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    for (const n of [1, 2]) store(n);
    await program.page();
    for (const n of [1, 2]) service.hostHandled(SESSION, digest(n));
    const second = { log_id: "log-1", log_seq: 3n, message_id: digest(2) };
    expect(await program.receipt({ place: at(2, 3), handled: second })).toEqual(at(2, 3));
    const first = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    expect(await program.receipt({ place: at(1, 2), handled: first })).toEqual(at(2, 3));
    expect(service.handled(SESSION)).toEqual(second);
    expect(service.left(SESSION)).toEqual([]);
  });

  test("a late receipt under earlier rights moves no place, and the rest of it counts", async () => {
    const { service, clock, program, store, pass } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    store(2, { project: "OTHER" });
    const gap = service.noteGap(SESSION);
    const { through } = await program.page();
    service.hostHandled(SESSION, digest(1));
    service.hostSaved(SESSION, gap);
    service.plan("receipt", { request: { lateBy: 50 } });
    const handled = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    program.send(
      "receipt",
      program.receiptBody({ place: through.get(SESSION), handled, gaps: [gap] })
    );
    const wider = new Program(service, clock, "program-1", rightsTo("ACME", "OTHER"));
    await wider.stored({ start: false, base: { log_id, list_seq } });
    await pass(50);
    expect(service.place(SESSION)).toEqual(at(0, 0));
    expect(service.handled(SESSION)).toEqual(handled);
    expect(service.gaps(SESSION)).toEqual([]);
    expect(numbers(await wider.page())).toEqual([1, 2]);
    expect(service.broken).toEqual([]);
  });

  test("a last handled copy of the present log replaces one of a log that is gone, never the other way", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    await program.page();
    service.hostHandled(SESSION, digest(1));
    const old = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    await program.receipt({ handled: old });
    service.restore({ log: service.moment().log }, { log: "log-2" });
    await program.known();
    service.copyAgain(SESSION, digest(1));
    const now = { log_id: "log-2", log_seq: 2n, message_id: digest(1) };
    await program.receipt({ log_id: "log-2", handled: now });
    await program.receipt({ log_id: "log-2", handled: old });
    expect(service.handled(SESSION)).toEqual(now);
  });

  test("two losses in one moment have two names, and a receipt ends the one that it names whole", async () => {
    const { service, program } = bench();
    await program.signIn();
    const first = service.noteGap(SESSION);
    const second = service.noteGap(SESSION);
    expect([first, second]).toEqual([lost(0), lost(1)]);
    await program.page();
    service.hostSaved(SESSION, first);
    await program.receipt({ gaps: [first] });
    expect((await program.page()).gaps).toEqual([second]);
  });

  test("a 33rd gap is joined with the one before it, and the old name ends nothing", async () => {
    const { service, program } = bench();
    await program.signIn();
    for (let n = 1; n <= 32; n += 1) service.noteGap(SESSION, { last_lost: BigInt(n) });
    const old = lost(0, 32);
    service.hostSaved(SESSION, old);
    await program.page();
    service.noteGap(SESSION, { last_lost: 33n });
    await program.receipt({ gaps: [old] });
    const { gaps } = await program.page();
    expect(gaps).toHaveLength(32);
    expect(gaps.slice(-2)).toEqual([lost(0, 31), lost(-1, 33)]);
    service.noteGap(SESSION);
    expect(service.gaps(SESSION).at(-1)).toEqual(lost(-2));
  });
});
describe("the refusal", () => {
  test("a refusal sent again tells the sender once, and no page brings the copy any more", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    store(2);
    await program.page();
    const reason = { kind: "newer_format", format: 3 };
    service.plan("refuse", { answer: "lost" });
    program.send("refuse", program.refuseBody(1, reason));
    expect(await program.refuse(1, reason)).toBe("refused");
    expect(service.notices).toEqual([
      { session: SESSION, seq: 1n, reason, notice: "1".padStart(32, "0") },
    ]);
    expect(numbers(await program.page())).toEqual([2]);
    expect(await program.receipt({ place: at(1, 2) })).toEqual(at(1, 2));
    expect(service.broken).toEqual([]);
  });

  test("a copy that is hidden, lost, passed or never there is not here, and nobody is told", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    store(2, { project: "OTHER" });
    store(3);
    await program.page();
    service.hostHandled(SESSION, digest(1));
    await program.receipt({ place: at(1, 2) });
    service.loseCopy(SESSION, 3n);
    for (const seq of [1, 2, 3, 4]) expect(await program.refuse(seq)).toBe("not_here");
    expect(service.notices).toEqual([]);
  });
});
describe("review: the receipt", () => {
  test("open gaps keep distinct names when the newest two are joined", async () => {
    const { service, program } = bench();
    await program.signIn();
    const noted = Array.from({ length: 33 }, () => service.noteGap(SESSION));
    expect(new Set(service.gaps(SESSION).map(({ since }) => since)).size).toBe(32);
    const old = noted[30];
    if (old === undefined) throw new Error("no 31st gap");
    await program.page();
    service.hostSaved(SESSION, old);
    await program.receipt({ gaps: [old] });
    expect(service.gaps(SESSION)).toHaveLength(31);
  });
});
