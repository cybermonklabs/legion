import { describe, expect, test } from "bun:test";
import {
  bench,
  HOUR,
  listAt,
  lost,
  openLost,
  SESSION,
  START,
} from "../../test/native/session-mail/bench";

const away = { kind: "went_back" };

describe("the id of a gap", () => {
  test("a second loss that is the same but for its id outlives each late receipt for the first", async () => {
    const { service, program } = bench();
    await program.signIn();
    const { log } = service.moment();
    service.restore({ log }, { log: "log-2" });
    const { gaps: first } = await program.page();
    await program.receipt({ log_id: "log-2", gaps: first });
    service.restore({ log }, { log: "log-3" });
    await program.receipt({ log_id: "log-3", gaps: first });
    const { gaps: second } = await program.page();
    expect(second).toEqual([lost(0)]);
    expect(second[0]?.gap_id).not.toBe(first[0]?.gap_id);
    await program.receipt({ log_id: "log-3", gaps: first });
    expect((await program.page()).gaps).toEqual(second);
  });

  test("no id comes again after a restore of all stores", async () => {
    const { service, program } = bench();
    await program.signIn();
    const { log, records, mailboxes } = service.moment();
    const first = service.noteGap(SESSION);
    service.restore({ log, records, mailboxes }, { mailboxes: "mailbox-2" });
    const second = service.noteGap(SESSION);
    expect(second.since).toBe(first.since);
    expect(second.gap_id).not.toBe(first.gap_id);
  });

  test("a receipt finds a gap by its id alone, whatever session it names, and an unknown id ends nothing", async () => {
    const { service, program } = bench();
    await program.signIn();
    const { gap_id } = service.noteGap(SESSION);
    await program.receipt({ gaps: [{ session: SESSION, gap_id: "f".repeat(32) }] });
    expect(service.gaps(SESSION)).toHaveLength(1);
    await program.receipt({ gaps: [{ session: "a-replaced-session", gap_id }] });
    expect(service.gaps(SESSION)).toEqual([]);
  });

  test("a joined gap has an id of its own and keeps the earlier start, the higher number and open_start", async () => {
    const { service, program } = bench();
    await program.signIn();
    for (let n = 1; n <= 31; n += 1) service.noteGap(SESSION, away);
    const old = service.noteGap(SESSION, { since: START + 5, last_lost: 7n });
    const joined = service.noteGap(SESSION, { since: START + 9, last_lost: 3n, open_start: true });
    expect(joined).toEqual({ ...lost(5, 7), open_start: true });
    expect(service.gaps(SESSION).at(-1)).toEqual(joined);
    expect(joined.gap_id).not.toBe(old.gap_id);
    await program.receipt({ gaps: [old] });
    expect(service.gaps(SESSION)).toHaveLength(32);
  });

  test("a receipt first ends its gaps and then notes what it finds", async () => {
    const { service, program } = bench();
    await program.signIn();
    for (let n = 1; n <= 32; n += 1) service.noteGap(SESSION, away);
    const gaps = service.gaps(SESSION).slice(0, 1);
    service.restore({ log: service.moment().log }, { log: "log-2" });
    await program.receipt({ log_id: "log-2", gaps });
    expect(service.gaps(SESSION)).toHaveLength(32);
    expect(service.gaps(SESSION).at(-1)).toEqual(lost(0));
  });

  test("a receipt for another mailbox ends nothing", async () => {
    const { service, program } = bench();
    await program.signIn();
    const gap = service.noteGap(SESSION);
    service.restore({ mailboxes: service.moment().mailboxes }, { mailboxes: "mailbox-2" });
    expect(await program.receipt({ gaps: [gap] })).toEqual({
      code: "other_mailbox",
      mailbox_id: "mailbox-2",
    });
    expect(service.gaps(SESSION)).toContainEqual(gap);
  });

  test("a lost list joins a gap of its own mailbox alone, and no other loss joins one with room left", async () => {
    const { service, program } = bench();
    await program.signIn();
    service.noteGap(SESSION);
    service.restore({ mailboxes: service.moment().mailboxes }, { mailboxes: "mailbox-2" });
    await program.known();
    const [own, other] = service.gaps(SESSION);
    expect([own, other]).toEqual([lost(0), lost(-72 * HOUR, undefined, "mailbox-2")]);
    await program.receipt({ mailbox_id: "mailbox-2", gaps: other === undefined ? [] : [other] });
    service.growLog(2n);
    await program.list({ base: listAt(2, 0) });
    expect(service.gaps(SESSION)).toEqual([lost(0), openLost(0, undefined, "mailbox-2")]);
  });
});
