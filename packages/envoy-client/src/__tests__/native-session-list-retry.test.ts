import { expect, test } from "bun:test";
import { known, list, page, Rig, STORED, saveAll, under } from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

const own = { ...under, context_id: "a".repeat(64) };
const other = "b".repeat(64);

function contended(second = other): Rig {
  const rig = new Rig()
    .event({ kind: "up", under: own })
    .run()
    .answer("list", STORED)
    .answer("mail", page());
  saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 2n },
    })
    .run();
  rig.answer("list", { status: "changed", context_id: other, list: { ...list, list_seq: 2n } });
  rig.event({ kind: "signed-in-again" }).run();
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n } });
  saveAll(rig);
  rig
    .advance(1000)
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 4n },
    })
    .run();
  rig.answer("list", { status: "changed", context_id: second, list: { ...list, list_seq: 4n } });
  saveAll(rig);
  return rig;
}

const MINUTE = 60_000;
const third = "d".repeat(64);
const changed = (list_seq: bigint, context_id = other) => ({
  status: "changed",
  context_id,
  list: { ...list, list_seq },
});
const signIns = (rig: Rig) => rig.acts.filter((act) => act.kind === "sign-in-again").length;

/** The list that waited its ten minutes is out, and its answer is still to come. */
function due(): Rig {
  const rig = contended().advance(10 * MINUTE);
  return rig.event({ kind: "signed-in-again" }).run();
}

test("S3 brake B8: a due list that hears changed goes again after 5, 10, 20 and 30 seconds with its one token", () => {
  const rig = due();
  const signs = signIns(rig);
  let lists = rig.calls("list").length;
  let seq = 5n;
  for (const pause of [5_000, 10_000, 20_000, 30_000, 30_000]) {
    rig.answer("list", changed(seq));
    saveAll(rig);
    const at = rig.now + pause;
    rig.advance(at - 1);
    expect(rig.calls("list")).toHaveLength(lists);
    rig.advance(at);
    lists += 1;
    expect(rig.calls("list")).toHaveLength(lists);
    expect(rig.last("list").request).toMatchObject({
      request: { start: false, base: { list_seq: seq }, add: [], remove: [] },
    });
    seq += 1n;
  }
  expect(signIns(rig)).toBe(signs);
});

test("S3 brake B9: only a stored list begins the next ten minutes, and the pauses begin anew after it", () => {
  const rig = due().answer("list", changed(5n));
  rig.advance(rig.now + 5_000).answer("list", { ...STORED, list: { ...list, list_seq: 6n } });
  saveAll(rig);
  const stored = rig.now;
  const mail = { ...known(), list_seq: 7n };
  rig.advance(stored + MINUTE);
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail }).run();
  rig.answer("list", changed(7n));
  saveAll(rig);
  const signs = signIns(rig);
  rig.advance(stored + 10 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(stored + 10 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
  rig.event({ kind: "signed-in-again" }).run().answer("list", changed(8n));
  const lists = rig.calls("list").length;
  rig.advance(rig.now + 5_000);
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test("S3 brake B10: a due list that hears of other rights keeps its pause and asks for a new token", () => {
  const rig = due().answer("list", changed(5n, third));
  saveAll(rig);
  const signs = signIns(rig);
  const lists = rig.calls("list").length;
  rig.advance(rig.now + 4_999);
  expect(signIns(rig)).toBe(signs);
  rig.advance(rig.now + 1);
  expect(signIns(rig)).toBe(signs + 1);
  expect(rig.calls("list")).toHaveLength(lists);
  rig.event({ kind: "signed-in-again" }).run().answer("list", changed(6n, third));
  rig.advance(rig.now + 10_000);
  expect(signIns(rig)).toBe(signs + 1);
  expect(rig.calls("list")).toHaveLength(lists + 2);
});

test("S3 brake B11: other rights whose own ten minutes still run keep them", () => {
  const rig = contended(third).event({ kind: "signed-in-again" }).run();
  rig.advance(5 * MINUTE).answer("list", { ...STORED, list: { ...list, list_seq: 5n } });
  saveAll(rig);
  const mail = { ...known(), list_seq: 6n };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail }).run();
  rig.answer("list", changed(6n));
  saveAll(rig);
  rig
    .advance(10 * MINUTE)
    .event({ kind: "signed-in-again" })
    .run();
  rig.answer("list", changed(7n, third));
  saveAll(rig);
  const signs = signIns(rig);
  rig.advance(15 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(15 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
});

test("S3 brake B12: a change of the agent goes at once during a retry pause, with its own sign-in", () => {
  const rig = due().answer("list", changed(5n));
  saveAll(rig);
  const signs = signIns(rig);
  const lists = rig.calls("list").length;
  rig.event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "follow" }] }).run();
  expect(signIns(rig)).toBe(signs + 1);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test.each([
  ["a saved word", { taken_off: new Map([["no_right", ["T"]]]) }, { saved: ["T"] }],
  ["replaces_wanted", { replaces_wanted: true }, { start: true }],
])(
  "S3 brake B13: %s goes at once during a retry pause, with its own sign-in",
  (_what, word, sent) => {
    const rig = due().answer("list", changed(5n));
    saveAll(rig);
    const signs = signIns(rig);
    const mail = { ...known(), list_seq: 5n, ...word };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail }).run();
    saveAll(rig);
    expect(signIns(rig)).toBe(signs + 1);
    rig.event({ kind: "signed-in-again" }).run();
    expect(rig.last("list").request).toMatchObject({ request: sent });
  }
);

test("S3 brake B14: a connection that comes back neither shortens a retry pause nor costs a token", () => {
  const rig = due().answer("list", changed(5n));
  saveAll(rig);
  const signs = signIns(rig);
  const lists = rig.calls("list").length;
  const at = rig.now + 5_000;
  rig
    .advance(at - 1)
    .event({ kind: "down" })
    .event({ kind: "up", under: own })
    .run();
  expect(rig.calls("list")).toHaveLength(lists);
  rig.advance(at);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(signIns(rig)).toBe(signs);
});

test("S3 brake B15: the ten minutes count from when the stored list went out, however late its answer", () => {
  const rig = due();
  const sentAt = rig.now;
  rig.advance(sentAt + 4_000).answer("list", { ...STORED, list: { ...list, list_seq: 5n } });
  saveAll(rig);
  const mail = { ...known(), list_seq: 6n };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail }).run();
  rig.answer("list", changed(6n));
  saveAll(rig);
  const signs = signIns(rig);
  rig.advance(sentAt + 10 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(sentAt + 10 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
});
