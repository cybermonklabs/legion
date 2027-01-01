import { describe, expect, test } from "bun:test";
import {
  decodeSessionListRequest,
  decodeSessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import { until } from "@legion/test-fixtures/wait";
import { SESSION } from "../../test/native/hub-bench";
import { MoveBench } from "../../test/native/move-bench";
import { OldPath } from "../../test/native/old-path";
import { movingHost } from "../../test/native/readme-session-move";
import { RecordedHost } from "../../test/native/recorded-host";
import { sessionNo } from "../../test/native/session-mail/words";
import type { TopicChange } from "../native/host";

const NEXT = sessionNo(1);
const follow = (id: string, topic: string): TopicChange => ({ id, topic, kind: "follow" });
const unfollow = (id: string, topic: string): TopicChange => ({ id, topic, kind: "unfollow" });

function lists(b: MoveBench) {
  return b
    .calls("list")
    .map(({ at, request }) => ({ at, ...decodeSessionListRequest(request.body) }));
}

test("MV1: while the old side is not through, the session waits, and then its whole list has the old side's changes", async () => {
  const b = new MoveBench();
  b.says = { path: "native", place: 7 };
  b.service.move(SESSION, 7n, ["T0", "U"]);
  b.service.settings.unavailable = 30_000;
  const host = new RecordedHost(["T0", "U"], [follow("f1", "T"), unfollow("u1", "U")]);
  const mail = b.over(host);
  await b.run(360_000);
  const since = b.startedAt;
  expect(host.notices).toEqual([
    { kind: "mail-silent", since },
    { kind: "changes-silent", since, topics: ["T", "U"] },
  ]);
  const waited = lists(b).map(({ at }) => at - b.startedAt);
  expect(waited.slice(1).every((at, nth) => at - (waited[nth] ?? 0) >= 30_000)).toBe(true);
  expect(b.hub.dials).toBe(2);
  const before = lists(b).length;
  delete b.service.settings.unavailable;
  await b.run(60_000);
  expect(lists(b).slice(before)).toMatchObject([
    { start: true, whole: false, add: [] },
    { start: true, whole: true, add: ["T0", "T"], remove: [], came_by: 7n },
    { start: false, remove: ["U"] },
  ]);
  expect(b.service.list(SESSION)?.topics).toEqual(["T0", "T"]);
  expect(host.changes).toEqual([]);
  expect(host.told).toEqual(["U on: move"]);
  await mail.close(0);
});

describe("MV2: the first list after a move", () => {
  const moved = (b: MoveBench, host: RecordedHost) => {
    b.says = { path: "native", place: 7 };
    b.service.move(SESSION, 7n, host.topics);
  };

  test("its refused and its late topic are saved with its word, and a program that starts again goes on from there", async () => {
    const b = new MoveBench();
    const host = new RecordedHost(["REFUSED", "LATE"]);
    moved(b, host);
    b.service.topic("REFUSED", { refused: "no_right" });
    b.service.topic("LATE", { later: 60_000 });
    host.wholeList = async () => [];
    const before = b.over(host);
    await b.run(1_000);
    expect(host.told).toEqual(["REFUSED refused: no_right"]);
    expect(host.changes).toMatchObject([{ topic: "LATE", kind: "follow" }]);
    expect(host.saved.pathChangeSaved).toBe("7.log-1");
    await before.close(0);
    b.service.topic("LATE");
    const mail = b.over(host);
    await b.run(61_000);
    expect(b.service.list(SESSION)?.topics).toEqual(["LATE"]);
    expect(host.changes).toEqual([]);
    expect(host.told).toEqual(["REFUSED refused: no_right"]);
    await mail.close(0);
  });

  test("where its answer is lost, the next one names the old topics, and the agent hears once of those that it does not follow", async () => {
    const b = new MoveBench();
    const host = new RecordedHost(["T"]);
    moved(b, new RecordedHost(["T", "OTHER"]));
    b.service.plan("list", {}, { answer: "lost" });
    const mail = b.over(host);
    await b.run(100);
    expect(b.service.list(SESSION)?.topics).toEqual(["T", "OTHER"]);
    expect(host.saved.savedList).toBeUndefined();
    await b.run(60_000);
    expect(host.told).toEqual(["OTHER on: move"]);
    expect(host.topics).toEqual(["T", "OTHER"]);
    await mail.close(0);
    const next = b.over(host);
    await b.run(60_000);
    expect(host.told).toEqual(["OTHER on: move"]);
    await next.close(0);
  });

  test.each(["log", "records"] as const)(
    "a topic that the agent has ended since stays ended where the service gets back its older %s",
    async (store) => {
      const b = new MoveBench();
      const host = new RecordedHost(["T", "OTHER"]);
      moved(b, host);
      const mail = b.over(host);
      await b.run(100);
      const { [store]: older } = b.service.moment();
      host.changes = [unfollow("t1", "T")];
      mail.change(host.changes);
      await b.run(1_000);
      expect(b.service.list(SESSION)?.topics).toEqual(["OTHER"]);
      b.service.restore({ [store]: older });
      await b.run(300_000);
      await mail.close(0);
      const next = b.over(host);
      await b.run(300_000);
      expect(b.service.list(SESSION)?.topics).toEqual(["OTHER"]);
      expect(host.topics).toEqual(["OTHER"]);
      expect(host.told).toEqual([]);
      await next.close(0);
    }
  );
});

describe("MV4: the move that each start names", () => {
  test("is the one of the present token, and the waits of the service are kept until it is the newest", async () => {
    const b = new MoveBench();
    b.says = { path: "native", place: 7 };
    b.service.move(SESSION, 8n, []);
    b.service.settings.unavailable = 20_000;
    const mail = b.session();
    await b.run(60_000);
    b.says = { path: "native", place: 8 };
    b.trade();
    await b.run(20_000);
    const sent = lists(b).map(({ at, ...call }) => [at, "path_change" in call && call.path_change]);
    expect(sent).toEqual([
      [b.startedAt + 10, 7n],
      [b.startedAt + 20_030, 7n],
      [b.startedAt + 40_050, 7n],
      [b.startedAt + 60_070, 8n],
    ]);
    await mail.close(0);
  });
});

describe("MV6: a token that names no path", () => {
  test("with a reason opens nothing, is told once, and is asked for again with the pauses of an unanswered call", async () => {
    const b = new MoveBench();
    b.says = { path: "", problem: "try_again" };
    const mail = b.session();
    await b.run(119_000);
    expect(b.hub.dials).toBe(1);
    expect(b.trades).toEqual([0, 5_000, 15_000, 35_000, 65_000, 95_000]);
    expect(b.notices).toEqual([{ kind: "path-unknown", reason: "try_again" }]);
    await b.run(1_000);
    expect(b.notices.slice(1)).toEqual([
      { kind: "presence-silent", since: b.startedAt },
      { kind: "mail-silent", since: b.startedAt },
    ]);
    b.says = { path: "native" };
    await b.run(6_000);
    b.store(1);
    await b.run(100);
    expect(b.seen).toEqual(["m1"]);
    expect(b.notices.slice(3)).toEqual([{ kind: "presence-answers" }, { kind: "mail-answers" }]);
    await mail.close(0);
  });

  test("and no reason stands for the old path", async () => {
    const b = new MoveBench();
    b.says = { path: "" };
    b.saved = { changes: [follow("f1", "T")] };
    const mail = b.session();
    await b.run(600_000);
    await mail.ready;
    expect(b.hub.dials).toBe(1);
    expect(b.trades).toEqual([0]);
    expect(b.notices).toEqual([{ kind: "old-path", changes: [follow("f1", "T")] }]);
    await mail.close();
  });

  test("at a renewal leaves the standing connection up, and a later one with the new path opens the next", async () => {
    const b = new MoveBench();
    b.says = { path: "native", renewsAtOnce: true };
    const mail = b.session();
    await b.run(100);
    b.says = { path: "", problem: "try_again" };
    await until("the renewal", () => b.trades.length === 2);
    b.store(1);
    await b.run(300_000);
    expect(b.seen).toEqual(["m1"]);
    expect(b.hub.dials).toBe(2);
    b.break();
    b.store(2);
    await b.run(2_000);
    expect(b.notices.at(-1)).toEqual({ kind: "path-unknown", reason: "try_again" });
    expect(b.hub.dials).toBe(2);
    b.says = { path: "native" };
    await b.run(6_000);
    expect(b.hub.dials).toBe(3);
    expect(b.seen).toEqual(["m1", "m2"]);
    await mail.close(0);
  });
});

test("MV5: back on the old path, mail and receipts go on until the connection ends, and no other opens", async () => {
  const b = new MoveBench();
  b.hold = "session";
  const mail = b.session();
  await b.run(100);
  for (const id of [1, 2, 3]) b.store(id);
  await b.run(100);
  expect(b.seen).toEqual(["m1", "m2", "m3"]);
  b.says = { path: "legacy" };
  b.trade();
  b.answer("m1", "handled");
  b.store(4);
  await b.run(60_000);
  expect(b.service.place(SESSION).seq).toBe(1n);
  expect(b.seen).toEqual(["m1", "m2", "m3", "m4"]);
  mail.change([follow("a1", "A"), follow("b1", "B"), unfollow("a2", "A"), unfollow("t1", "T")]);
  b.break();
  await b.run(600_000);
  expect(b.hub.dials).toBe(2);
  expect(b.trades).toHaveLength(2);
  expect(b.notices).toEqual([
    {
      kind: "old-path",
      changes: [follow("a1", "A"), follow("b1", "B"), unfollow("a2", "A"), unfollow("t1", "T")],
    },
  ]);
  b.answer("m2", "handled");
  expect((await mail.end()).handled).toEqual([expect.stringMatching(/2$/)]);
});

test("MV5: a server that refuses the token from before the move back brings the same end", async () => {
  const b = new MoveBench();
  const mail = b.session();
  await b.run(100);
  b.says = { path: "legacy" };
  b.break();
  b.refuse();
  b.refuse();
  await until("the next token", () => b.trades.length === 2);
  await b.run(60_000);
  expect(b.notices).toEqual([{ kind: "old-path", changes: [] }]);
  expect(b.hub.connected).toBe(1);
  await mail.close();
});

test("MV5: a session that replaced another one goes back, and none of that one's mail is confirmed that the host has not handled", async () => {
  const b = new MoveBench();
  const before = b.session();
  await b.run(100);
  b.hold = "session";
  for (const id of [1, 2, 3]) b.store(id);
  await b.run(100);
  const ended = before.end(5_000, "replaced");
  await b.run(5_000);
  const { handled: handledBefore } = await ended;

  b.says = { path: "native", place: 7 };
  b.service.move(NEXT, 7n, ["T"]);
  b.saved = { replaced: [{ session: SESSION }], handledBefore };
  const mail = b.session(undefined, NEXT);
  await b.run(1_000);
  expect(b.news.slice(1)).toMatchObject([
    {
      list: { topics: ["T"] },
      pathChangeSaved: "7.log-1",
      replaced: [{ session: SESSION, answer: "taken" }],
    },
  ]);
  expect(b.seen).toEqual(["m1", "m2", "m3", "m1", "m2", "m3"]);
  b.answer("m1", "handled");
  await b.run(100);

  b.says = { path: "legacy" };
  b.trade();
  const changes = [follow("a1", "A"), unfollow("t1", "T")];
  mail.change(changes);
  b.break();
  await b.run(100);
  const { length: asked } = b.service.asked;
  b.answer("m2", "handled");
  await b.run(600_000);
  expect(b.notices).toEqual([{ kind: "old-path", changes }]);
  expect(b.service.asked).toHaveLength(asked);
  const places = b
    .calls("receipt")
    .map(({ request }) => decodeSessionReceiptRequest(request.body).places.get(SESSION)?.seq);
  expect(places.at(-1)).toBe(1n);
  expect((await mail.end()).handled).toEqual([expect.stringMatching(/2$/)]);
});

test("rule 19: a replaced session whose end is over for the host says nothing of its path any more", async () => {
  for (const says of [{ path: "legacy" }, { path: "", problem: "try_again" }]) {
    const b = new MoveBench();
    const mail = b.session();
    await b.run(100);
    b.service.settings.unavailable = 30_000;
    mail.change([follow("t1", "T")]);
    const ended = mail.end(1_000, "replaced");
    await b.run(1_000);
    await ended;
    expect(b.hub.connected).toBe(2);
    b.says = says;
    b.trade();
    b.break();
    await b.run(60_000);
    expect([b.notices, b.hub.connected]).toEqual([[], 1]);
  }
});

test("there and back: no message is lost or shown twice, and what had no answer on one side is done on the other", async () => {
  const b = new MoveBench();
  const host = new RecordedHost(["A", "B"]);
  const old = new OldPath(host);
  const id = (number: number) => number.toString(16).padStart(64, "0");
  old.topics = ["A", "B"];
  old.start([]);
  host.holds = true;
  old.send(id(1), "m1");
  old.send(id(2), "m2", "A");
  host.changes = [follow("c1", "C"), unfollow("b1", "B")];
  old.stop();

  b.says = { path: "native", place: 7 };
  b.service.move(SESSION, 7n, old.topics);
  const there = b.over(host, movingHost(host, old));
  await b.run(1_000);
  expect(b.service.list(SESSION)?.topics).toEqual(["A", "C"]);
  expect(host.changes).toEqual([]);
  for (const number of [1, 2, 3]) b.store(number);
  await b.run(1_000);
  expect(host.shown).toEqual(["m1", "m2", "m3"]);
  host.finish();
  await b.run(1_000);
  expect(b.service.place(SESSION).seq).toBe(3n);
  b.store(4);
  await b.run(1_000);

  b.says = { path: "legacy" };
  b.trade();
  old.topics = b.service.list(SESSION)?.topics ?? [];
  const changes = [follow("d1", "D"), unfollow("a1", "A")];
  host.changes = changes;
  there.change(changes);
  b.break();
  await b.run(60_000);
  expect(host.notices).toEqual([{ kind: "old-path", changes }]);
  await there.close();
  expect(old.topics).toEqual(["C", "D"]);
  old.send(id(4), "m4");
  old.send(id(5), "m5", "D");
  old.send(id(6), "m6", "A");
  host.finish();
  await b.run(0);
  expect(host.shown).toEqual(["m1", "m2", "m3", "m4", "m5"]);
  expect(old.unread).toEqual([]);
});
