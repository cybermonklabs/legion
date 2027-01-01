import { describe, expect, test } from "bun:test";
import {
  at,
  bench,
  SESSION as C,
  HOUR,
  type Program,
  rightsTo,
  sessionNo,
  A as T,
} from "../../test/native/session-mail/bench";

const A = sessionNo(1);
const B = sessionNo(2);
const RIGHTS = rightsTo("ACME");
const DAY = 24 * HOUR;
const TAKEN = { status: "taken" };
const DIRECT = { origin_subject: `notifications.agent.${A}` };

const from = ({ copies }: Awaited<ReturnType<Program["page"]>>) =>
  copies.map(({ session, seq }) => [session, Number(seq)]);

/** A was replaced by B, and B by C, each with one unread message. */
async function chain() {
  const all = bench();
  for (const [n, name] of [A, B].entries()) {
    all.service.predecessor(name, "live", RIGHTS);
    all.storeFor(name, n + 1);
  }
  all.service.predecessor(A, { heldBy: B }, RIGHTS);
  all.service.predecessor(B, "ended", RIGHTS);
  const { list } = await all.program.replaces([B]);
  return { ...all, list };
}

describe("a handover over time", () => {
  test("the mail behind a predecessor comes with it, and leaves with it", async () => {
    const both = await chain();
    expect(from(await both.program.page())).toEqual([
      [B, 2],
      [A, 1],
    ]);
    both.service.predecessor(B, "live", RIGHTS);
    expect(from(await both.program.page())).toEqual([]);
    const first = await chain();
    first.service.predecessor(A, "live", RIGHTS);
    expect(from(await first.program.page())).toEqual([[B, 2]]);
  });

  test("stands as long as its reader calls, and proves nothing after three days without", async () => {
    const { program, service, storeFor, list, pass } = await chain();
    for (let day = 0; day < 5; day++) {
      await pass(DAY);
      await program.beat();
    }
    const again = await program.stored({ base: list, replaces: [B, A] });
    expect(again.replaced).toEqual(
      new Map([
        [B, TAKEN],
        [A, TAKEN],
      ])
    );
    storeFor(A, 3, DIRECT);
    expect(from(await program.page())).toEqual([[C, 3]]);
    await pass(4 * DAY);
    expect(await program.list({ base: again.list, replaces: [B, A] })).toMatchObject({
      status: "no_list",
    });
    const last = await program.stored({ whole: true, add: [T], replaces: [B, A] });
    expect([last.replaced?.get(A), last.replaced?.get(B)]).toEqual([
      { status: "unknown" },
      { status: "unknown" },
    ]);
    expect(service.list(A)).toBeUndefined();
  });

  test("that the log has lost goes back in, and a finished mailbox is read again", async () => {
    const { program, service, storeFor } = bench();
    service.predecessor(A, "gone", RIGHTS);
    storeFor(A, 1);
    const { log } = service.moment();
    await program.replaces([A]);
    await program.places({ [A]: at(1, 2) });
    expect((await program.known()).newest.has(A)).toBe(false);
    service.restore({ log }, { log: "log-2" });
    await program.beat();
    service.copyAgain(
      A,
      service.entries(A).flatMap((e) => (e.type === "copy" ? [e.message.id] : []))[0] ?? ""
    );
    expect((await program.known()).newest.get(A)).toBe(2n);
    const page = await program.page();
    expect(from(page)).toEqual([[A, 2]]);
    expect(page.gaps).toMatchObject([
      { kind: "lost", session: A },
      { kind: "lost", session: C },
    ]);
  });

  test("a replaced session that signs in on a log of a new identity hears changed first", async () => {
    const { program, service, storeFor, another } = bench();
    const before = another(A);
    await before.signIn([T]);
    storeFor(A, 1);
    await before.leave();
    await program.replaces([A]);
    service.restore({ log: service.moment().log }, { log: "log-2" });
    expect((await before.known()).replaces_wanted).toBe(true);
    const changed = await before.list({ base: null });
    if (!("status" in changed) || changed.status !== "changed") throw new Error("not changed");
    await before.stored({ base: changed.list });
    const page = await before.page();
    expect(from(page)).toEqual([[A, 1]]);
    expect(page.gaps.map(({ kind }) => kind).sort()).toEqual(["lost", "went_to"]);
  });
});
