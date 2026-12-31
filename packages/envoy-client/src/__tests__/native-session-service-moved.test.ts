import { describe, expect, test } from "bun:test";
import { A, B, bench, C, noList, SESSION, TRY_AGAIN } from "../../test/native/session-mail/bench";

const D = "notifications.dispatch.ACME-4.>";
const WORD = "7.log-1";
const later = { topics: [D], retry_after_ms: 5_000 };
const closed = { topic: C, reason: "no_right" };

/** @internal The session has moved with four topics and the name of an own subagent. ACME-3 is closed, and ACME-4 can't be judged yet. */
function moved(topics: readonly string[] = [A, B, C, D]) {
  const all = bench();
  const { service } = all;
  service.topic(C, { refused: "no_right" });
  service.topic(D, { later: 5_000 });
  const own = `notifications.agent.subagent~${Buffer.from(SESSION).toString("base64url")}~child`;
  service.move(SESSION, 7n, [...topics, own]);
  return all;
}

async function signedIn() {
  const all = moved();
  await all.program.list();
  const answer = await all.program.stored({ whole: true, add: [A] });
  return { ...all, answer, base: answer.list };
}

describe("the topics of the old path", () => {
  test("go into the first list after the move, and its answer names each once", async () => {
    const { answer, service } = await signedIn();
    expect(answer).toMatchObject({ added: [B], refused: [closed], later, path_change_saved: WORD });
    expect(answer.list.topics).toEqual([A, B]);
    expect([...(service.moment().records.lists.get(SESSION)?.waiting ?? [])]).toHaveLength(1);
    expect(service.gaps(SESSION)).toEqual([]);
  });

  test("stand in no answer to a start that has the word of this move, or to a change", async () => {
    const { program, base } = await signedIn();
    const again = await program.stored({ base, path_change_saved: WORD });
    expect(again).toMatchObject({ added: [], refused: [], path_change_saved: WORD });
    expect(again).not.toHaveProperty("later");
    const change = await program.stored({ start: false, base: again.list, remove: [B] });
    expect(change).toMatchObject({ added: [], refused: [] });
    expect(change).not.toHaveProperty("path_change_saved");
  });

  test.each([undefined, "6.log-1", "70.log-1"])(
    "stand in the answer to a later start with the word %p once more",
    async (path_change_saved) => {
      const { program, service, base } = await signedIn();
      const { list } = await program.stored({ start: false, base, remove: [B] });
      service.topic(C);
      const answer = await program.stored({
        base: list,
        ...(path_change_saved === undefined ? {} : { path_change_saved }),
      });
      expect(answer).toMatchObject({ added: [A], later, path_change_saved: WORD });
      expect(answer.refused).toEqual([
        { topic: B, reason: "not_taken_over" },
        { topic: C, reason: "not_taken_over" },
      ]);
      expect(answer.list.topics).toEqual([A]);
    }
  );

  test("are left out where the same call names them", async () => {
    const { program, base } = await signedIn();
    expect(await program.stored({ base, add: [A], remove: [B], saved: [C, D] })).toMatchObject({
      added: [],
      refused: [],
      list: { topics: [A] },
    });
    const first = moved();
    await first.program.list();
    const answer = await first.program.stored({ whole: true, add: [A], remove: [B], saved: [C] });
    expect(answer).toMatchObject({ added: [], refused: [], later, list: { topics: [A] } });
  });

  test("stand in `taken_off` alone where the service took them off, and in `refused` of a whole list", async () => {
    const { program, service, base } = await signedIn();
    service.topic(B, { refused: "private_project" });
    await program.known();
    const taken = await program.stored({ base: service.list(SESSION) ?? base });
    expect(taken.refused).toEqual([closed]);
    expect(taken.list.taken_off).toEqual(new Map([["private_project", [B]]]));
    const { log, records } = service.moment();
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    expect(await program.list({ base: null })).toMatchObject({ status: "no_list" });
    const whole = await program.stored({ whole: true, add: [A] });
    expect(whole.refused).toEqual([
      { topic: B, reason: "private_project" },
      closed,
      { topic: D, reason: "not_taken_over" },
    ]);
    expect(whole).toMatchObject({ added: [], path_change_saved: "7.log-2" });
  });

  test("stand in `refused` with `list_full` where the first list has no room for them", async () => {
    const long = `notifications.dispatch.ACME-5.${"x".repeat(63_950)}`;
    const { program } = moved([B, long]);
    await program.list();
    const answer = await program.stored({ whole: true, add: [A] });
    expect(answer).toMatchObject({ added: [B], refused: [{ topic: long, reason: "list_full" }] });
  });
});

describe("the record of the move", () => {
  test("holds up the first list while it can't be read, and no later one", async () => {
    const { service, program } = moved();
    service.settings.canReadMoves = false;
    expect(await program.list()).toEqual(TRY_AGAIN);
    expect(await program.list({ whole: true, add: [A] })).toEqual(TRY_AGAIN);
    service.settings.canReadMoves = true;
    expect(await program.list()).toEqual(noList(null, 7n));
    const { list: base } = await program.stored({ whole: true, add: [A] });
    service.settings.canReadMoves = false;
    const unread = await program.stored({ base });
    expect(unread).toMatchObject({ added: [], refused: [] });
    expect(unread).not.toHaveProperty("path_change_saved");
    service.settings.canReadMoves = true;
    expect(await program.stored({ base: unread.list })).toMatchObject({
      added: [A, B],
      path_change_saved: WORD,
    });
  });

  test("keeps the first list open until it stands, also after a return of the stores", async () => {
    const { service, program } = moved();
    const { log, records } = service.moment();
    await program.list();
    await program.stored({ whole: true, add: [A] });
    service.restore({ log, records });
    service.growLog(1n);
    await program.list();
    expect(await program.stored({ whole: true, add: [A] })).toMatchObject({ added: [B] });
  });

  test.each([
    { log: "log-1", hasGap: false },
    { log: "log-2", hasGap: true },
  ])(
    "gives the first list a gap only under another log than its own: $log",
    async ({ log, hasGap }) => {
      const { service, program } = bench();
      const { log: entries, records, fanout } = service.moment();
      service.move(SESSION, 7n, [B]);
      await program.list();
      await program.stored({ whole: true, add: [A] });
      service.restore({ log: entries, records, fanout }, { log });
      await program.list();
      const answer = await program.stored({ whole: true, add: [A] });
      expect(answer.added).toEqual([B]);
      expect(answer.gap !== undefined).toBe(hasGap);
    }
  );

  test.each([
    { what: "a copy of this stay", mails: 1, word: undefined, isFirst: false },
    { what: "the word of this move under this log", mails: 0, word: WORD, isFirst: false },
    { what: "the word of this move under another log", mails: 0, word: "7.log-0", isFirst: true },
    { what: "nothing", mails: 0, word: undefined, isFirst: true },
  ])(
    "says no more whether a list stood once the session's record is lost, but $what does",
    async ({ mails, word, isFirst }) => {
      const { service, program, store } = bench();
      const empty = service.moment();
      service.move(SESSION, 7n, [B]);
      await program.list();
      await program.stored({ whole: true, add: [A] });
      for (let n = 1; n <= mails; n += 1) store(n);
      service.restore({ log: empty.log, records: empty.records, fanout: empty.fanout });
      await program.list();
      await program.receipt({ gaps: service.gaps(SESSION) });
      const saved = word === undefined ? {} : { path_change_saved: word };
      const answer = await program.stored({ whole: true, add: [A], ...saved });
      expect(answer.added).toEqual(isFirst && word === undefined ? [B] : []);
      expect(answer.refused).toEqual(
        isFirst || word !== undefined ? [] : [{ topic: B, reason: "not_taken_over" }]
      );
      expect(answer.gap === undefined).toBe(isFirst);
    }
  );
});
