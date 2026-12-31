import { describe, expect, test } from "bun:test";
import {
  decodeHeartbeatRequest,
  encodeHeartbeatAnswer,
  type HeartbeatMail,
  sessionServiceReplyPrefix,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import {
  beat,
  gap,
  known,
  list,
  page,
  type Rig,
  reconnect,
  STORED,
  under,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import type { TopicChange } from "../native/session-news";

const lost = gap();
const slept = { ...lost, followsSlept: true as const };
const follow = (topic: string): TopicChange => ({ id: `on-${topic}`, topic, kind: "follow" });
const unfollow = (topic: string): TopicChange => ({ id: `off-${topic}`, topic, kind: "unfollow" });
const listOf = (list_seq: bigint, topics: readonly string[], rest: object = {}) => ({
  ...list,
  list_seq,
  topics,
  ...rest,
});
const stored = (value: object, rest: object = {}) => ({ ...STORED, list: value, ...rest });
const changed = (value: object, rest: object = {}) => ({
  status: "changed",
  context_id: under.context_id,
  list: value,
  ...rest,
});
const noList = (rest: object = {}) => ({ status: "no_list", last_write: null, ...rest });
const hostWith = (listSeq: bigint, topics: readonly string[], cameBy?: bigint): SessionRecord =>
  new SessionRecord({
    changes: [],
    isNew: false,
    savedList: {
      at: { logId: "l1", listSeq, write: list.write, ...(cameBy === undefined ? {} : { cameBy }) },
      topics,
    },
  });
const lists = (rig: Rig): number => rig.calls("list").length;
const asks = (rig: Rig) => {
  const { request } = rig.last("list").request;
  if (!("base" in request)) throw new Error("no list that asks");
  return request;
};
function standing(host: SessionRecord): Rig {
  const { savedList } = host.options;
  if (savedList === undefined) throw new Error("no saved list");
  const { at, topics } = savedList;
  const rig = host
    .start()
    .answer("list", stored(listOf(at.listSeq, topics)))
    .answer("mail", page());
  host.saveAll(rig);
  return rig;
}

describe("FO3, third run: each changed names rights that no answer before has named", () => {
  test.each([
    ["on one connection", false],
    ["with a new connection for each token", true],
  ])("the token is asked for at once and the list goes with growing pauses, %s", (_name, isNew) => {
    const host = hostWith(1n, []);
    const rig = standing(host);
    host.change(rig, [follow("T")]);
    const sent: number[] = [];
    for (let n = 0; n < 6; n += 1) {
      const count = lists(rig);
      const tokens = rig.acts.filter(({ kind }) => kind === "sign-in-again").length;
      const own = { ...under, context_id: `c${n}` };
      rig.answer("list", changed(listOf(BigInt(n + 2), []), { context_id: own.context_id }));
      host.saveAll(rig);
      expect(rig.acts.filter(({ kind }) => kind === "sign-in-again")).toHaveLength(tokens + 1);
      rig.event({ kind: "signed-in-again" });
      if (isNew) rig.event({ kind: "down" });
      else rig.event({ kind: "rights", under: own });
      rig.event({ kind: "up", under: own }).run();
      host.saveAll(rig);
      while (lists(rig) === count) rig.advance(rig.at ?? Infinity);
      sent.push(rig.now);
    }
    expect(sent).toEqual([0, 5_000, 15_000, 35_000, 65_000, 95_000]);
  });
});

describe("FO4 with came_by: the empty list after the host's not known is answered changed with a list that has T", () => {
  test.each([
    ["with a saved list of the same stay", 7n],
    ["without a saved list", undefined],
    ["with a saved list of another stay", 5n],
  ])("each topic of the service's list comes once in takenOn, %s", (_name, stay) => {
    const host =
      stay === undefined
        ? new SessionRecord({ changes: [], isNew: false })
        : hostWith(10n, ["T"], stay);
    const rig = host.start();
    if (stay === 7n) {
      rig.answer("list", stored(listOf(10n, ["T"], { came_by: 7n }))).answer("mail", page());
      host.saveAll(rig);
      beat(rig, { ...known(), log_id: "l2", list_seq: null, list_write: null });
      expect(asks(rig)).toMatchObject({ start: true, base: null });
    }
    rig.answer("list", noList({ came_by: 7n }));
    host.untilAsked(rig);
    rig.event({ kind: "whole", words: "not-known" }).run();
    host.saveAll(rig);
    expect(asks(rig)).toMatchObject({ whole: true, add: [], came_by: 7n });
    rig.answer("list", changed(listOf(20n, ["T", "V"], { came_by: 7n })));
    host.saveAll(rig);
    rig.answer("list", stored(listOf(21n, ["T", "V"], { came_by: 7n })));
    host.saveAll(rig);
    expect(host.saved.filter(({ followsGone }) => followsGone)).toHaveLength(1);
    expect([...host.told().on].sort()).toEqual(["T", "V"]);
    expect(host.told().off).toEqual([]);
    expect(host.options.savedList).toMatchObject({ at: { cameBy: 7n }, topics: ["T", "V"] });
  });
});

describe("FO20 with a gap: both stores have lost the base, and the whole list's answer names the loss", () => {
  const whole = (host: SessionRecord): Rig => {
    const rig = host.start().answer("list", noList());
    host.saveAll(rig);
    expect(asks(rig)).toMatchObject({
      start: true,
      whole: true,
      base: { log_id: "l1", list_seq: 90_211n, write: list.write },
      add: ["T"],
    });
    return rig;
  };
  const answer = stored(listOf(90_300n, ["T"]), { gap: lost });

  test("a crash before that save recovers from the old base and hears of the loss again", () => {
    const host = hostWith(90_211n, ["T"]);
    whole(host).answer("list", answer);
    expect(host.options).toMatchObject({
      listWasAsked: true,
      savedList: { at: { listSeq: 90_211n, write: list.write } },
    });
    expect(host.gaps).toEqual([]);
    host.saveAll(whole(host).answer("list", answer));
    expect(host.gaps).toEqual([slept]);
  });

  test("a crash after that write keeps the loss, though the service has lost its record of it", () => {
    const host = hostWith(90_211n, ["T"]);
    host.write(whole(host).answer("list", answer));
    const rig = host.start();
    expect(asks(rig)).toMatchObject({
      start: true,
      whole: false,
      base: { log_id: "l1", list_seq: 90_300n, write: list.write },
    });
    rig.answer("list", stored(listOf(90_301n, ["T"]))).answer("mail", page());
    host.saveAll(rig);
    expect(host.gaps).toEqual([slept]);
    expect(host.options.listWasAsked).toBe(false);
  });
});

describe("LO11 with a gap: a heartbeat names a lower number, and the one reconciliation names a loss", () => {
  const reconciling = (host: SessionRecord): Rig => {
    const rig = standing(host);
    for (let n = 0; n < 3; n += 1) beat(rig, { ...known(), list_seq: 90_180n });
    expect(lists(rig)).toBe(2);
    expect(asks(rig)).toMatchObject({ start: false, whole: false, base: { list_seq: 90_211n } });
    return rig;
  };

  test("a higher changed is saved with it, in one write", () => {
    const host = hostWith(90_211n, ["T", "U"]);
    const rig = reconciling(host).answer("list", changed(listOf(90_301n, ["U"]), { gap: lost }));
    const before = host.saved.length;
    host.saveAll(rig);
    expect(host.saved.slice(before)).toMatchObject([
      { gap: lost, list: { at: { listSeq: 90_301n } }, takenOff: [{ topic: "T" }] },
    ]);
    expect(host.gaps).toEqual([lost]);
    expect(lists(rig)).toBe(2);
  });

  test("a lower changed saves the host's topics first, then the list, the loss and the notice together", () => {
    const host = hostWith(90_211n, ["T", "U"]);
    const lower = changed(listOf(90_180n, ["U"]), { gap: lost });
    host.whole(reconciling(host).answer("list", lower), [follow("T"), follow("U")]);
    expect(host.options).toMatchObject({
      changes: [{ topic: "T" }, { topic: "U" }],
      savedList: { at: { listSeq: 90_211n } },
    });
    expect(host.gaps).toEqual([]);

    const rig = host.start().answer("list", lower);
    host.whole(rig, [follow("T"), follow("U")]);
    const before = host.saved.length;
    host.save(rig);
    expect(host.saved.slice(before)).toMatchObject([
      {
        gap: lost,
        list: { at: { listSeq: 90_180n } },
        takenOn: [{ topic: "T", reason: "changed_elsewhere" }],
        takenOff: [],
      },
    ]);
    host.saveAll(rig);
    expect(host.gaps).toEqual([lost]);
    expect(host.options.listWasAsked).toBeFalsy();
  });

  test.each([90_301n, 90_180n])(
    "a whole list that is stored at %p after no_list ends the mark with it",
    (seq) => {
      const host = hostWith(90_211n, ["T", "U"]);
      const rig = reconciling(host).answer("list", noList());
      host.saveAll(rig);
      expect(asks(rig)).toMatchObject({
        whole: true,
        base: { list_seq: 90_211n },
        add: ["T", "U"],
      });
      rig.answer("list", stored(listOf(seq, ["T", "U"]), { gap: lost }));
      expect(host.options.listWasAsked).toBe(true);
      host.saveAll(rig);
      expect(host.gaps).toEqual([slept]);
      expect(host.options).toMatchObject({
        listWasAsked: false,
        savedList: { at: { listSeq: seq }, topics: ["T", "U"] },
      });
    }
  );
});

describe("LO13 with a gap: a program learns of another one's newer list, and changed names a loss", () => {
  const overtaken = (own?: (rig: Rig, host: SessionRecord) => void) => {
    const host = hostWith(10n, ["T"]);
    const rig = standing(host);
    own?.(rig, host);
    if (own === undefined) {
      beat(rig, { ...known(), list_seq: 12n });
      expect(asks(rig)).toMatchObject({ start: false, whole: false, base: { list_seq: 10n } });
    }
    return { host, rig, count: lists(rig) };
  };
  const newer = changed(listOf(12n, ["U"]), { gap: lost });

  test("a passive program saves it once, tells each difference once, and sends no list for it", () => {
    const { host, rig, count } = overtaken();
    host.saveAll(rig.answer("list", newer));
    for (let n = 0; n < 3; n += 1) beat(rig, { ...known(), list_seq: 12n });
    rig.advance(120_000);
    host.saveAll(rig);
    expect(lists(rig)).toBe(count);
    expect(host.gaps).toEqual([lost]);
    expect(host.told()).toEqual({ on: ["U"], off: ["T"] });
  });

  test("an own change stays owed until its own answer, and the loss is told once", () => {
    const { host, rig, count } = overtaken((rig, host) => host.change(rig, [follow("V")]));
    host.saveAll(rig.answer("list", newer));
    expect(lists(rig)).toBe(count + 1);
    expect(asks(rig)).toMatchObject({ start: false, base: { list_seq: 12n }, add: ["V"] });
    expect(host.options.changes).toMatchObject([{ topic: "V" }]);
    host.saveAll(rig.answer("list", stored(listOf(13n, ["U", "V"]))));
    expect(host.options.changes).toEqual([]);
    expect(host.gaps).toEqual([lost]);
  });

  test("so does the word that a removal is saved", () => {
    const taken_off = new Map([["closed", ["T"]]]);
    const { host, rig, count } = overtaken((rig, host) => {
      beat(rig, { ...known(), list_seq: 10n, taken_off });
      host.saveAll(rig);
      expect(asks(rig)).toMatchObject({ saved: ["T"] });
    });
    host.saveAll(rig.answer("list", changed(listOf(12n, ["U"], { taken_off }), { gap: lost })));
    expect(lists(rig)).toBe(count + 1);
    expect(asks(rig)).toMatchObject({ base: { list_seq: 12n }, saved: ["T"] });
    host.saveAll(rig.answer("list", stored(listOf(13n, ["U"]))));
    rig.advance(120_000);
    expect(lists(rig)).toBe(count + 1);
    expect(host.gaps).toEqual([lost]);
  });

  test("so do new rights, and no read goes before their list is stored", () => {
    const own = { ...under, context_id: "new" };
    const { host, rig, count } = overtaken((rig) =>
      rig.event({ kind: "rights", under: own }).event({ kind: "up", under: own }).run()
    );
    const reads = rig.calls("mail").length;
    host.saveAll(rig.answer("list", { ...newer, context_id: own.context_id }));
    expect([lists(rig), rig.calls("mail").length]).toEqual([count + 1, reads]);
    expect(asks(rig)).toMatchObject({ base: { list_seq: 12n }, add: [] });
    host.saveAll(rig.answer("list", stored(listOf(13n, ["U"]))));
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect(host.gaps).toEqual([lost]);
  });
});

describe("MV3, second move: the session is here again, and the saved list is of its first stay", () => {
  const FIRST = 5n;
  const AGAIN = 9n;
  const words = [follow("T2"), follow("T4")];
  const back = { came_by: AGAIN };
  const here = (isRunning: boolean) => {
    const host = hostWith(10n, ["T1", "T2"], FIRST);
    const rig = host.start();
    if (isRunning) {
      rig
        .answer("list", stored(listOf(10n, ["T1", "T2"], { came_by: FIRST })))
        .answer("mail", page());
      host.saveAll(rig);
      beat(rig, { ...known(), list_seq: null, list_write: null });
    }
    expect(asks(rig)).toMatchObject({ whole: false, base: { log_id: "l1", list_seq: 10n } });
    return { host, rig };
  };

  test.each([
    ["ran through both moves", true],
    ["was stopped during both", false],
  ])(
    "no_list asks the host, whose T4 goes and whose T1 does not, in a program that %s",
    (_name, isRunning) => {
      const { host, rig } = here(isRunning);
      host.whole(rig.answer("list", noList(back)), words);
      host.saveAll(rig);
      expect(asks(rig)).toMatchObject({
        whole: true,
        base: { list_seq: 10n },
        came_by: AGAIN,
      });
      expect([...asks(rig).add].sort()).toEqual(["T2", "T4"]);
      rig.answer("list", stored(listOf(11n, ["T2", "T4"], back)));
      if (!isRunning) {
        const again = host.start();
        expect(asks(again)).toMatchObject({ base: { list_seq: 10n } });
        host.whole(again.answer("list", changed(listOf(11n, ["T2", "T4"], back))), words);
        host.saveAll(again);
      }
      host.saveAll(rig);
      expect(host.told().off).toEqual([]);
      expect(host.options.savedList).toMatchObject({
        at: { listSeq: 11n, cameBy: AGAIN },
        topics: ["T2", "T4"],
      });
    }
  );

  test.each([
    ["stored", stored],
    ["changed", changed],
  ])("a list that is %s for the new stay is compared with nothing", (_name, reply) => {
    const { host, rig } = here(false);
    host.saveAll(rig.answer("list", reply(listOf(12n, ["T2", "T4"], back))));
    expect(host.told()).toEqual({ on: [], off: [] });
    expect(host.options.savedList).toMatchObject({ at: { cameBy: AGAIN }, topics: ["T2", "T4"] });
  });

  test.each([
    ["the program runs on, and hears of its end", true],
    ["the program starts again", false],
  ])(
    "where no list has ever stood here the host is asked again, and T1 is not followed: %s",
    (_name, isRunning) => {
      const host = new SessionRecord({ changes: [], isNew: false });
      let rig = host.start().answer("list", noList({ came_by: FIRST }));
      host.whole(rig, [follow("T1"), follow("T2")]);
      host.saveAll(rig);
      expect(asks(rig)).toMatchObject({ whole: true, add: ["T1", "T2"], came_by: FIRST });
      if (isRunning) host.change(rig, [unfollow("T1"), follow("T4")]);
      else {
        host.options = { ...host.options, changes: [] };
        rig = host.start();
      }
      if (isRunning) reconnect(rig);
      host.whole(rig.answer("list", noList(back)), words);
      host.saveAll(rig);
      expect(asks(rig)).toMatchObject({ whole: true, came_by: AGAIN });
      expect([...asks(rig).add].sort()).toEqual(["T2", "T4"]);
    }
  );

  const namedTwice = (wasFollowed: { readonly wasFollowed?: true }) => {
    const host = new SessionRecord({ changes: [], isNew: false });
    const rig = host.start();
    host.change(rig, [follow("OWN")]);
    rig.answer("list", noList({ came_by: FIRST }));
    const first = [follow("T1"), follow("T2")].map((word) => ({ ...word, ...wasFollowed }));
    host.whole(rig, first);
    host.saveAll(rig);
    expect([...asks(rig).add].sort()).toEqual(["OWN", "T1", "T2"]);
    reconnect(rig).answer("list", noList(back));
    host.whole(rig, [
      { ...follow("T2"), ...wasFollowed },
      { ...follow("T4"), ...wasFollowed },
    ]);
    host.saveAll(rig);
    return { host, rig };
  };
  const MARKS = [
    ["with the mark wasFollowed", { wasFollowed: true }],
    ["without it", {}],
  ] as const;

  test.each(MARKS)(
    "a follow that the host has named goes no more once its next naming leaves the topic out, and one that the agent made still goes, %s",
    (_name, wasFollowed) => {
      const { host, rig } = namedTwice(wasFollowed);
      expect(asks(rig)).toMatchObject({ whole: true, remove: [], came_by: AGAIN });
      expect([...asks(rig).add].sort()).toEqual(["OWN", "T2", "T4"]);
      const count = lists(rig);
      host.saveAll(rig.answer("list", stored(listOf(11n, ["OWN", "T2", "T4"], back))));
      rig.advance(120_000);
      expect(lists(rig)).toBe(count);
      expect(host.told()).toEqual({ on: [], off: [] });
    }
  );

  test.each(MARKS)(
    "an end of that topic just after the names answers the end and the old follow, %s",
    (_name, wasFollowed) => {
      const { host, rig } = namedTwice(wasFollowed);
      expect(host.options.changes.map(({ id }) => id)).toContain("on-T1");
      host.change(rig, [unfollow("T1")]);
      host.saveAll(rig.answer("list", stored(listOf(11n, ["OWN", "T2", "T4"], back))));
      expect(asks(rig)).toMatchObject({ whole: false, add: [], remove: ["T1"] });
      host.saveAll(rig.answer("list", stored(listOf(12n, ["OWN", "T2", "T4"], back))));
      expect(host.saved.flatMap(({ answered }) => answered)).toEqual(
        expect.arrayContaining(["on-T1", "off-T1"])
      );
      expect(host.options.changes).toEqual([]);
      const again = host.start().answer("list", stored(listOf(13n, ["OWN", "T2", "T4"], back)));
      host.saveAll(again);
      expect(lists(again)).toBe(1);
    }
  );

  const gone = () => {
    const host = hostWith(10n, ["T1", "T2"], 3n);
    const rig = host.start().answer("list", noList({ came_by: FIRST }));
    host.untilAsked(rig);
    rig.event({ kind: "whole", words: "not-known" }).run();
    host.saveAll(rig);
    expect(asks(rig)).toMatchObject({ whole: true, add: [], came_by: FIRST });
    return { host, rig: reconnect(rig) };
  };

  test("after not known in the stay before, no_list asks the host again, and its list with T4 goes", () => {
    const { host, rig } = gone();
    host.whole(rig.answer("list", noList(back)), [follow("T4")]);
    host.saveAll(rig);
    expect(asks(rig)).toMatchObject({ whole: true, add: ["T4"], came_by: AGAIN });
  });

  test("after not known in the stay before, a changed that has T4 is compared with nothing", () => {
    const { host, rig } = gone();
    host.whole(rig.answer("list", changed(listOf(12n, ["T4", "V"], back))), [follow("T4")]);
    host.saveAll(rig);
    expect(host.told()).toEqual({ on: [], off: [] });
    expect(host.options.savedList).toMatchObject({ at: { cameBy: AGAIN }, topics: ["T4", "V"] });
  });
});

describe("HB2 with gaps_full: the mail part says unknown", () => {
  const plain: HeartbeatMail = { state: "unknown", retry_after_ms: 3_000 };
  const full: HeartbeatMail = { ...plain, gaps_full: true };

  test.each([
    ["with gaps_full", full],
    ["without it", plain],
  ])(
    "the presence stands, and the next heartbeat goes under a new id after the named wait, %s",
    async (_name, mail) => {
      const bench = new Bench();
      bench.start();
      await bench.run(100);
      const raw = JSON.stringify({
        request_id: "$request_id",
        result: { presence: "stands", mail },
      });
      bench.service.plan("heartbeat", { answer: { raw } }, { answer: { raw } });
      await bench.run(89_910);
      const first = bench.calls("heartbeat").length;
      const starts = bench.calls("list").length;
      await bench.run(2_500);
      expect(bench.calls("heartbeat")).toHaveLength(first);
      expect(bench.mail.status().listConfirmedAt).toBeUndefined();
      await bench.run(1_500);
      expect(bench.calls("heartbeat")).toHaveLength(first + 1);
      await bench.run(4_000);
      const ids = bench
        .calls("heartbeat")
        .slice(-3)
        .map(({ request }) => decodeHeartbeatRequest(request.body, SESSION).request_id);
      expect(new Set(ids).size).toBe(3);
      expect(bench.mail.status().listConfirmedAt).toBeDefined();
      expect(bench.calls("list")).toHaveLength(starts);
      bench.mail.crash();
    }
  );

  test("of two mail parts under one request, one with gaps_full that comes second counts for nothing", async () => {
    const bench = new Bench();
    bench.start();
    await bench.run(100);
    bench.service.plan("heartbeat", { answer: "lost" });
    await bench.run(89_910);
    const sent = bench.calls("heartbeat").at(-1);
    const { request_id } = decodeHeartbeatRequest(sent?.request.body ?? "", SESSION);
    const own = bench.service.list(SESSION);
    const context = tokenAnswerContextId(rightsTo("ACME"), SESSION);
    const stands: HeartbeatMail = {
      ...known(),
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      list_seq: own?.list_seq ?? null,
      list_write: own?.write ?? null,
      newest: new Map([[SESSION, 0n]]),
    };
    const beats = bench.calls("heartbeat").length;
    const reads = bench.calls("mail").length;
    for (const mail of [stands, full])
      bench.server.publish(
        `${sessionServiceReplyPrefix(SESSION, context)}.${request_id}`,
        encodeHeartbeatAnswer({ request_id, result: { presence: "stands", mail } })
      );
    await bench.run(4_000);
    expect(bench.calls("heartbeat")).toHaveLength(beats);
    expect(bench.calls("mail")).toHaveLength(reads);
    expect(bench.mail.status().listConfirmedAt).toBe(bench.startedAt + 90_000);
    bench.mail.crash();
  });
});
