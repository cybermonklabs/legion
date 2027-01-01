import { describe, expect, test } from "bun:test";
import {
  at,
  bench,
  HOUR,
  numbers,
  type Program,
  rightsTo,
  SESSION,
  sessionNo,
} from "../../test/native/session-mail/bench";

const A = sessionNo(1);

const given = ({ given_again }: Awaited<ReturnType<Program["page"]>>) =>
  given_again.map(({ seq, given_at }) => [Number(seq), given_at]);

const seqs = (page: Awaited<ReturnType<Program["page"]>>) => given(page).map(([seq]) => seq);

/** So many messages, of which the session has handled those up to `handled`. */
async function handledUpTo(handled: number, all: number) {
  const made = bench();
  await made.program.signIn();
  for (let n = 1; n <= all; n++) made.store(n);
  await made.program.receipt({ place: at(handled, handled + 1) });
  const confirms = (given_at: number, seq: number, session = SESSION) =>
    made.program.receipt({ given_again: [{ given_at, session, seq: BigInt(seq) }] });
  return { ...made, confirms };
}

function marked(answer: ReturnType<ReturnType<typeof bench>["service"]["giveAgain"]>) {
  if (answer.status !== "marked") throw new Error("nothing is given again");
  return answer;
}

describe("mail given again", () => {
  test("handled copies come again, sixteen in a page, and only a receipt for them moves the stretch", async () => {
    const { service, program, confirms } = await handledUpTo(18, 20);
    expect((await program.known()).given_again).toBe(false);
    const first = marked(service.giveAgain(SESSION));
    expect(first).toMatchObject({ from: 1n, to: 18n, ends_open: false });
    const page = await program.page();
    expect(numbers(page)).toEqual([19, 20]);
    expect(given(page)).toEqual(
      Array.from({ length: 16 }, (_, n) => [n + 1, first.given_at])
    );
    await confirms(first.given_at - 1, 16);
    await confirms(first.given_at, 16, A);
    expect(seqs(await program.page())).toHaveLength(16);
    await confirms(first.given_at, 16);
    expect(seqs(await program.page())).toEqual([17, 18]);

    const second = marked(service.giveAgain(SESSION));
    expect(second.ends_open).toBe(true);
    expect(second.given_at).toBeGreaterThan(first.given_at);
    await confirms(first.given_at, 18);
    expect(seqs(await program.page())).toHaveLength(16);
    await confirms(second.given_at, 18);
    expect((await program.known()).given_again).toBe(false);
    expect(service.place(SESSION).seq).toBe(18n);
  });

  test("a copy that came late is a stretch of its own, and leaves with its own receipt alone", async () => {
    const { service, program, confirms } = await handledUpTo(4, 4);
    const late = service.bringLate(SESSION, 3n);
    const { given_at } = marked(service.giveAgain(SESSION));
    expect(given_at).toBeGreaterThan(late);
    expect(given(await program.page())).toEqual([
      [1, given_at],
      [2, given_at],
      [3, given_at],
      [3, late],
      [4, given_at],
    ]);
    await confirms(given_at, 4);
    await confirms(late, 4);
    expect(given(await program.page())).toEqual([[3, late]]);
    await confirms(late, 3);
    expect((await program.known()).given_again).toBe(false);
  });

  test("the stretch passes over what has ended or may not be seen, and waits before a copy that nobody can judge", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    await pass(HOUR);
    store(2, { project: "OTHER" });
    for (const n of [3, 4, 5]) store(n);
    await program.receipt({ place: at(5, 6) });
    marked(service.giveAgain(SESSION));
    service.hold(4n, 1_000);
    expect(seqs(await program.page())).toEqual([1, 3]);
    service.hold(4n);
    await pass(71 * HOUR);
    await program.beat();
    expect(seqs(await program.page())).toEqual([3, 4, 5]);
    service.loseCopy(SESSION, 3n);
    expect(seqs(await program.page())).toEqual([4, 5]);
    await pass(HOUR);
    expect((await program.page()).given_again).toEqual([]);
    expect((await program.known()).given_again).toBe(false);
  });

  test("the stretch of a replaced session goes to the one that reads its mailbox, and ends when it wakes", async () => {
    const { service, program, storeFor } = bench();
    const rights = rightsTo("ACME");
    service.predecessor(A, "live", rights);
    for (const n of [1, 2, 3]) storeFor(A, n);
    service.predecessor(A, "ended", rights);
    await program.replaces([A]);
    const page = await program.page();
    await program.places(Object.fromEntries(page.through));
    expect((await program.page()).through.has(A)).toBe(false);
    const { given_at, from, to } = marked(service.giveAgain(A));
    expect([from, to]).toEqual([1n, 3n]);
    expect((await program.known()).given_again).toBe(true);
    const again = await program.page();
    expect(again.through.has(A)).toBe(true);
    expect(again.given_again.map(({ session, seq }) => [session, seq])).toEqual([
      [A, 1n],
      [A, 2n],
      [A, 3n],
    ]);
    await program.receipt({ given_again: [{ given_at, session: A, seq: 1n }] });
    expect(seqs(await program.page())).toEqual([2, 3]);

    service.predecessor(A, "live", rights);
    expect((await program.page()).given_again).toEqual([]);
  });
});
