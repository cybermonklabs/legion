import { describe, expect, test } from "bun:test";
import { gapIdOf } from "../../test/native/hex-id";
import {
  ack,
  beat,
  copy,
  currentReceipt,
  gap,
  giveGap,
  known,
  list,
  page,
  type Rig,
  reconnect,
  STORED,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { isHostAsked } from "../native/follows";
import { status } from "../native/session";

const NO_LIST = { status: "no_list", last_write: null };
const lost = gap();
const slept = { ...lost, followsSlept: true as const };
const marked = { id: "t", topic: "T", kind: "follow", wasFollowed: true } as const;

const listOf = (list_seq: bigint, topics: readonly string[], log_id = "l1") => ({
  ...list,
  log_id,
  list_seq,
  topics,
});
const storedWith = (rest: object = {}) => ({
  ...STORED,
  list: listOf(11n, ["T"]),
  gap: lost,
  ...rest,
});
const changedWith = (rest: object = {}) => ({
  status: "changed",
  context_id: "c",
  list: listOf(11n, ["T"]),
  gap: lost,
  ...rest,
});

const remembering = (): SessionRecord =>
  new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] },
  });
const empty = (): SessionRecord => new SessionRecord({ changes: [], isNew: false });

/** The mark is on disk and the whole list is out. */
function recovering(host: SessionRecord, words: readonly (typeof marked)[] = [marked]): Rig {
  const rig = host.start().answer("list", NO_LIST);
  expect(host.save(rig).listWasAsked).toBe(true);
  if (rig.state.whole !== undefined) host.whole(rig, words);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: true } });
  return rig;
}

const lists = (rig: Rig): number => rig.calls("list").length;
const gapsGiven = (rig: Rig) => rig.given().filter(({ item }) => item.kind === "gap");
const fails = (rig: Rig): Rig =>
  rig.event({ kind: "save-failed", id: rig.state.saving?.id ?? 0 }).run();

describe("rule 9: the gap of an answer is saved with its list, and that write ends the mark", () => {
  for (const [name, start] of [
    ["FO5.4 to FO5.6, FO29.6 to FO29.9: a remembered list", remembering],
    ["FO20.4 to FO20.6, GP8.1 to GP8.4: a list that the host gives", empty],
  ] as const) {
    test(`${name}: one save holds the list, the gap and the end of the mark`, () => {
      const host = start();
      const rig = recovering(host).answer("list", storedWith());
      const news = host.write(rig);
      expect(news.gap).toEqual(slept);
      expect(news.list).toMatchObject({ at: { listSeq: 11n }, topics: ["T"] });
      expect(news.listAskIsOver).toBeUndefined();
      expect(host.options).toMatchObject({
        listWasAsked: false,
        savedList: { at: { listSeq: 11n } },
      });
      expect(host.gaps).toEqual([slept]);
    });

    test(`${name}: a program that stops before the save has the old list and the mark, and hears of the loss again`, () => {
      const host = start();
      const { savedList } = host.options;
      recovering(host).answer("list", storedWith());
      expect(host.options.savedList).toEqual(savedList);
      expect(host.options.listWasAsked).toBe(true);
      expect(host.gaps).toEqual([]);
      const rig = host.start();
      expect(rig.last("list").request).toMatchObject({
        request: { start: true, base: savedList === undefined ? null : { list_seq: 10n } },
      });
      rig.answer("list", storedWith());
      expect(host.save(rig).gap).toEqual(slept);
      expect(host.options.listWasAsked).toBe(false);
    });

    test(`${name}: after the save the program neither tells the gap again nor names the topics of a later one`, () => {
      const host = start();
      const first = recovering(host).answer("list", storedWith());
      host.saveAll(first);
      const next = () => host.start().answer("list", { ...STORED, list: listOf(12n, ["T"]) });
      for (const rig of [first, next()]) {
        rig.answer("mail", page([copy(1)], 1n, { gaps: [gap(20)] }));
        expect(gapsGiven(rig).map(({ item }) => item)).toEqual([{ kind: "gap", gap: gap(20) }]);
        host.saveAll(rig);
      }
      expect(host.saved.filter(({ listAskIsOver }) => listAskIsOver)).toEqual([]);
      expect(host.gaps).toEqual([slept]);
    });
  }

  test("a no_list after that save writes the mark anew", () => {
    const host = remembering();
    const rig = recovering(host).answer("list", storedWith());
    host.saveAll(rig);
    expect(host.options.listWasAsked).toBe(false);
    beat(rig, { ...known(), list_seq: null, list_write: null }).answer("list", NO_LIST);
    expect(host.save(rig).listWasAsked).toBe(true);
    expect(host.options.listWasAsked).toBe(true);
  });

  test("FO1.3 and LO14.6: without the mark the gap comes beside the list, with no word of topics that slept", () => {
    for (const answer of [storedWith(), changedWith()]) {
      const host = remembering();
      const rig = host.start().answer("list", answer);
      const news = host.save(rig);
      expect(news.gap).toEqual(lost);
      expect(news.list).toMatchObject({ at: { listSeq: 11n } });
      expect(host.options.listWasAsked).toBeFalsy();
    }
  });

  test("LO14.5: an answer without a gap for a lower base tells none", () => {
    const host = remembering();
    const { gap: none, ...answer } = changedWith();
    host.saveAll(host.start().answer("list", answer));
    expect(host.gaps).toEqual([]);
  });

  test("LO15.5: nor does the changed of a newer list in another log, whose service still has the base", () => {
    const host = remembering();
    const { gap: none, ...answer } = changedWith({ list: listOf(12n, ["T", "U"], "l2") });
    const rig = host.start().answer("list", answer);
    expect(isHostAsked(rig.state.follows)).toBe(false);
    host.saveAll(rig);
    expect(host.gaps).toEqual([]);
    expect(host.saved).toMatchObject([
      {
        list: { topics: ["T", "U"], at: { logId: "l2", listSeq: 12n } },
        takenOn: [{ topic: "U", reason: "changed_elsewhere" }],
      },
    ]);
    expect(host.options.listWasAsked).toBeFalsy();
  });

  test("GP8.5: a recovery that is repeated without a confirmation keeps the service's times and names none of its own", () => {
    const host = remembering();
    const service = { ...lost, open_start: true as const };
    recovering(host).answer("list", storedWith({ gap: service }));
    const rig = host.start(5_000).answer("list", changedWith({ gap: service }));
    host.saveAll(rig);
    expect(host.gaps).toEqual([{ ...service, followsSlept: true }]);
    expect(status(rig.state).listConfirmedAt).toBeUndefined();
    expect([...status(rig.state).nothingMissingAt]).toEqual([]);
  });

  test("LO15.6 and LO15.7: the gap is saved with the start that the service gave it, and with its mark where it has one", () => {
    for (const service of [lost, { ...lost, open_start: true as const }]) {
      const host = remembering();
      host.saveAll(recovering(host).answer("list", storedWith({ gap: service })));
      expect(host.gaps).toEqual([{ ...service, followsSlept: true }]);
    }
  });
});

describe("rule 9: what restores a topic goes into the same save", () => {
  test("FO29.5: a changed in another log without T", () => {
    const host = remembering();
    const rig = recovering(host);
    rig.answer("list", changedWith({ list: listOf(3n, [], "l2") }));
    const out = lists(rig);
    host.whole(rig, [marked]);
    const news = host.write(rig);
    expect(news.gap).toEqual(slept);
    expect(news.takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
    expect(news.list).toMatchObject({ at: { logId: "l2", listSeq: 3n } });
    expect(host.options.listWasAsked).toBe(false);
    expect(lists(rig)).toBe(out);
    host.saveAll(rig);
    expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: false } });
  });

  test("FO29.15: with neither a base nor a saved list, a follow that the host marks", () => {
    const host = empty();
    const rig = recovering(host);
    const out = lists(rig);
    rig.answer("list", changedWith({ list: listOf(3n, []) }));
    expect(lists(rig)).toBe(out);
    const news = host.save(rig);
    expect(news.gap).toEqual(slept);
    expect(news.takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
    expect(host.options.changes.map(({ id }) => id)).toEqual(["t"]);
    expect(rig.last("list").request).toMatchObject({ request: { start: true } });
  });

  test("FO29.11: a null base beside a saved list that can be compared", () => {
    const host = remembering();
    const rig = host.start().answer("list", { ...STORED, list: listOf(11n, ["T"]) });
    host.saveAll(rig);
    beat(rig, { ...known(), list_seq: 11n, log_id: "l2" });
    expect(rig.last("list").request).toMatchObject({ request: { start: true, base: null } });
    rig.answer("list", NO_LIST);
    host.saveAll(rig);
    host.whole(rig, [{ id: "t", topic: "T", kind: "follow" } as typeof marked]);
    const out = lists(rig);
    rig.answer("list", changedWith({ list: listOf(3n, [], "l2") }));
    expect(lists(rig)).toBe(out);
    const news = host.save(rig);
    expect(news.gap).toEqual(slept);
    expect(news.takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
    expect(host.options.listWasAsked).toBe(false);
    expect(lists(rig)).toBe(out + 1);
  });

  test("FO29.12: with neither a saved list nor a marked follow the sign-in waits for no save", () => {
    const host = empty();
    const wish = { id: "t", topic: "T", kind: "follow" } as typeof marked;
    const rig = recovering(host, [wish]);
    const out = lists(rig);
    rig.answer("list", changedWith({ list: listOf(3n, []) }));
    expect(lists(rig)).toBe(out + 1);
    const news = host.save(rig);
    expect(news.gap).toEqual(slept);
    expect(news.takenOn).toEqual([]);
    expect(host.options.changes).toEqual([wish]);
  });

  test("FO30.1 to FO30.4: a follow for a topic in later is in the save that fails, and none of it is on disk before", () => {
    const later = { topics: ["T"], retry_after_ms: 30_000 };
    const host = remembering();
    const rig = recovering(host).answer("list", storedWith({ list: listOf(11n, []), later }));
    const { saving } = rig.state;
    fails(rig).answer("mail", page([copy(1)], 1n, { gaps: [lost] }));
    expect(gapsGiven(rig)).toEqual([]);
    rig.word("m1", "handled");
    expect(currentReceipt(rig).gaps).toEqual([]);
    expect(host.options).toMatchObject({ changes: [], listWasAsked: true });
    rig.advance(5_000);
    expect(rig.state.saving?.id).toBe(saving?.id);
    const news = host.save(rig);
    expect(news.gap).toEqual(slept);
    expect(news.changes).toMatchObject([{ topic: "T", kind: "follow" }]);
    expect(host.options).toMatchObject({
      changes: [{ topic: "T", kind: "follow" }],
      listWasAsked: false,
      savedList: { at: { listSeq: 11n } },
    });
  });
});

describe("rule 9: a page beside the save of an answer's gap", () => {
  test("GP4.3, FO29.10 and FO31.4: the gap of an open save is neither given nor confirmed, and its page ends no mark", () => {
    const host = remembering();
    const rig = recovering(host).answer("list", storedWith());
    rig.answer("mail", page([copy(1)], 1n, { gaps: [lost] })).word("m1", "handled");
    expect(gapsGiven(rig)).toEqual([]);
    expect(currentReceipt(rig)).toMatchObject({ handled: { message_id: "m1" }, gaps: [] });
    beat(rig, { ...known(1n), list_seq: 11n, gaps: true });
    expect(rig.calls("mail")).toHaveLength(1);
    expect(host.options.listWasAsked).toBe(true);
    host.save(ack(rig));
    expect(rig.state.saving).toBeUndefined();
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(lost)]);
    ack(rig);
    beat(rig, { ...known(2n), list_seq: 11n }).answer("mail", page([copy(2)], 2n));
    host.saveAll(rig);
    expect(host.saved.filter(({ listAskIsOver }) => listAskIsOver)).toEqual([]);
  });

  test("GP8.3: once it is saved, a receipt names it after the first page, whether or not a page shows it", () => {
    const host = remembering();
    const rig = recovering(host).answer("list", storedWith());
    host.save(rig);
    expect(rig.calls("receipt")).toEqual([]);
    rig.answer("mail", page());
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(lost)]);
    ack(rig);
    expect(rig.state.mailbox.savedGaps).toEqual([]);
  });

  test("FO31.5: a page that brings it after the save tells nothing, and a receipt names it once more", () => {
    const host = remembering();
    const rig = recovering(host).answer("list", storedWith());
    host.save(rig);
    rig.answer("mail", page([], 0n, { gaps: [lost] }));
    ack(rig);
    reconnect(rig).answer("mail", page([], 0n, { gaps: [lost] }));
    expect(gapsGiven(rig)).toEqual([]);
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(lost)]);
  });

  for (const status of ["stored", "changed"])
    test(`GP4.2, FO31.1 and FO31.2: a gap that a page showed before is told again with the list that is ${status}`, () => {
      const host = remembering();
      const rig = host.start().answer("list", { ...STORED, list: listOf(11n, ["T"]) });
      host.saveAll(rig);
      rig.answer("mail", page([], 0n, { gaps: [lost] }));
      giveGap(rig, "handled");
      beat(rig, { ...known(), list_seq: null, list_write: null }).answer("list", NO_LIST);
      host.saveAll(rig);
      const next = { list: listOf(20n, ["T"], status === "stored" ? "l1" : "l2") };
      rig.answer("list", status === "stored" ? storedWith(next) : changedWith(next));
      if (status === "changed") host.whole(rig, [marked]);
      const receipts = rig.calls("receipt").length;
      fails(rig).advance(rig.now + 60_000);
      expect(rig.calls("receipt")).toHaveLength(receipts + 1);
      expect(rig.last("receipt").request).toMatchObject({ request: { gaps: [] } });
      const before = lists(rig);
      const news = host.save(rig);
      expect(news.gap).toEqual(slept);
      expect(host.options.listWasAsked).toBe(false);
      expect(lists(rig)).toBe(before);
      rig.advance(rig.now + 60_000);
      expect(rig.last("receipt").request).toMatchObject({ request: { gaps: [gapIdOf(lost)] } });
    });

  test("FO31.3: the same list a second time, while its save fails, tells the gap no second time", () => {
    const host = remembering();
    const rig = recovering(host).answer("list", storedWith());
    fails(rig);
    host.change(rig, [{ id: "u", topic: "U", kind: "follow" }]);
    rig.answer("list", changedWith()).advance(5_000);
    host.saveAll(rig);
    expect(host.gaps).toEqual([slept]);
  });

  test("a gap that waits for its turn at the host is told once, by the save of the list that brings it", () => {
    const host = remembering();
    const rig = host.start().answer("list", { ...STORED, list: listOf(11n, ["T"]) });
    host.saveAll(rig);
    rig.answer("mail", page([], 0n, { gaps: [lost] }));
    giveGap(rig, "not-now");
    host.change(rig, [{ id: "u", topic: "U", kind: "follow" }]);
    rig.answer("list", changedWith({ list: listOf(12n, ["T"]) })).advance(5_000);
    expect(gapsGiven(rig)).toHaveLength(1);
    host.saveAll(rig);
    rig.advance(10_000);
    expect(gapsGiven(rig)).toHaveLength(1);
    expect(host.gaps).toEqual([lost]);
  });

  test("FO26.19: the wait for the save goes on though another program has confirmed the gap", () => {
    const host = remembering();
    const rig = recovering(host).answer("list", storedWith());
    fails(rig.answer("mail", page()));
    ack(rig);
    beat(rig, { ...known(), list_seq: 11n });
    expect(status(rig.state).listConfirmedAt).toBeUndefined();
    rig.advance(5_000);
    expect(host.save(rig).gap).toEqual(slept);
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(lost)]);
  });
});

describe("rule 9: an answer's gap that waits for its save when a newer no_list comes", () => {
  for (const [name, start] of [
    ["a remembered base", remembering],
    ["a null base", empty],
  ] as const)
    test(`FO5.26: with ${name} the mark is written anew behind it, and only then the recovery goes on`, () => {
      const host = start();
      const rig = recovering(host).answer("list", storedWith());
      if (start === empty) beat(rig, { ...known(), log_id: "l2" });
      else beat(rig, { ...known(), list_seq: null, list_write: null });
      rig.answer("list", NO_LIST);
      const out = lists(rig);
      expect(host.save(rig).gap).toEqual(slept);
      expect(host.options.listWasAsked).toBe(false);
      expect(rig.state.whole).toBeUndefined();
      expect(lists(rig)).toBe(out);
      expect(host.save(rig).listWasAsked).toBe(true);
      expect(host.options.listWasAsked).toBe(true);
      if (start === empty) expect(rig.state.whole).toBeDefined();
      else expect(lists(rig)).toBe(out + 1);
    });

  test("a completion word that fails before that save leaves the newer mark behind it", () => {
    const host = remembering();
    const rig = recovering(host).answer("list", { ...STORED, list: listOf(11n, ["T"]) });
    host.saveAll(rig);
    rig.answer("mail", page([copy(1)], 1n));
    expect(rig.acts.filter((act) => act.kind === "save").at(-1)?.news.listAskIsOver).toBe(true);
    host.change(rig, [{ id: "u", topic: "U", kind: "follow" }]);
    rig.answer("list", changedWith({ list: listOf(12n, ["T"]) }));
    beat(rig, { ...known(1n), list_seq: null, list_write: null }).answer("list", NO_LIST);
    fails(rig);
    const out = lists(rig);
    host.save(rig);
    expect(host.options.listWasAsked).toBe(false);
    expect(lists(rig)).toBe(out);
    host.saveAll(rig);
    expect(host.options.listWasAsked).toBe(true);
    expect(rig.last("list").request).toMatchObject({ request: { whole: true } });
  });
});
