import { expect, test } from "bun:test";
import {
  answerTo,
  beat,
  copy,
  idle,
  known,
  page,
  Rig,
  saveAll,
} from "../../test/native/session-bench";

const MINUTE = 60_000;
const silentSince = (rig: Rig) =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind === "mail-silent" ? [act.notice.since] : []
  );
const lines = (rig: Rig) =>
  rig.acts.flatMap((act) => (act.kind === "line" ? [{ what: act.what, moves: act.moves }] : []));
const wait = (rig: Rig, retry_after_ms: number) =>
  answerTo(rig, rig.last("mail"), { refusal: { code: "unavailable", retry_after_ms } });

test("section 2: a session that waits for nothing has no alarm", () => {
  const rig = idle();
  saveAll(rig);
  expect(rig.at).toBeUndefined();
});

for (const kind of ["down", "rights"] as const)
  test(`rule 12: the host hears two minutes after ${kind === "down" ? "the connection broke" : "its rights changed"} that no new one stands`, () => {
    const rig = idle();
    saveAll(rig);
    rig.advance(1_000).event({ kind }).advance(2 * MINUTE + 999);
    expect(silentSince(rig)).toEqual([]);
    rig.advance(2 * MINUTE + 1_000);
    expect(silentSince(rig)).toEqual([1_000]);
    expect(lines(rig)).toEqual([{ what: "connection", moves: false }]);
  });

test("rule 12: a read that is told to wait again and again is one pause in the log", () => {
  const rig = beat(idle(), known(1n));
  for (let now = 0; now <= 4 * MINUTE; now += 20_000) wait(rig.advance(now), 20_000);
  expect(silentSince(rig)).toEqual([0]);
  expect(lines(rig)).toEqual([{ what: "pause", moves: false }]);
});

test("rule 12: a read without an answer that is then told to wait stays one standstill in the log", () => {
  const rig = beat(idle(), known(1n)).advance(2 * MINUTE);
  expect(lines(rig)).toEqual([{ what: "answer", moves: false }]);
  wait(rig, 10 * MINUTE).advance(5 * MINUTE);
  expect(silentSince(rig)).toEqual([0]);
  expect(lines(rig)).toEqual([{ what: "answer", moves: false }]);
});

test("rule 12: after its own word to stop the host hears of no standstill", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  saveAll(rig);
  rig.event({ kind: "close", withinMs: 10 * MINUTE }).advance(5 * MINUTE);
  expect(silentSince(rig)).toEqual([]);
  expect(lines(rig)).toEqual([]);
});
