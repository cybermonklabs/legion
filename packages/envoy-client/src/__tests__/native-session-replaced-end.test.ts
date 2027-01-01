import { describe, expect, test } from "bun:test";
import { decodeSessionListRequest } from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";
import { Bench } from "../../test/native/mail-bench";
import { answerTo, idle, known, list, type Rig, STORED } from "../../test/native/session-bench";
import type { Fault } from "../../test/native/session-mail/types";
import { openSessionMail } from "../native/mail-open";
import { heartbeatFence } from "../native/session";
import { NatsListHeldError } from "../nats-connection";

const ends = (rig: Rig) =>
  rig
    .calls("list")
    .flatMap(({ request }) =>
      request.verb === "list" && "end" in request.request ? [request.request.list_id] : []
    );
const presences = (rig: Rig) => rig.acts.filter(({ kind }) => kind === "end-presence").length;

/** A replaced session whose end came while a sign-in was out, with the number of that sign-in. */
function endedAtSignIn(): { readonly rig: Rig; readonly call: number } {
  const rig = idle();
  const mail = { ...known(), replaces_wanted: true };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  const { call } = rig.last("list");
  rig.event({ kind: "end", withinMs: 5_000, isReplaced: true }).run();
  return { rig, call };
}

describe("SU18: the ends of a replaced session", () => {
  test("they wait one second for a sign-in that is out, and name the list of its answer", () => {
    const { rig, call } = endedAtSignIn();
    rig.advance(999);
    expect([presences(rig), ends(rig)]).toEqual([0, []]);
    const result = { ...STORED, list: { ...list, list_id: "new", list_seq: 2n } };
    answerTo(rig, { call }, { result });
    expect([presences(rig), ends(rig)]).toEqual([1, ["new"]]);
  });

  test("a sign-in that is stored after them is ended too, and one that is not leads to nothing", () => {
    for (const [status, more] of [
      ["stored", ["late"]],
      ["changed", []],
    ] as const) {
      const { rig, call } = endedAtSignIn();
      rig.advance(1_000);
      expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
      rig.answer("list", { status: "ended" });
      rig.event({ kind: "presence-ended" }).run();
      rig.advance(10_000);
      const before = rig.state.follows;
      const late = { ...list, list_id: "late", list_seq: 2n };
      answerTo(
        rig,
        { call },
        { result: { ...(status === "stored" ? STORED : { status, context_id: "c" }), list: late } }
      );
      expect([presences(rig), ends(rig)]).toEqual([1 + more.length, ["list1", ...more]]);
      expect(rig.state.follows).toBe(before);
    }
  });
});

describe("SU18: the connection of a replaced session", () => {
  const lost = (times: number): readonly Fault[] => Array(times).fill({ request: "lost" });

  async function endedWith(
    before: readonly Fault[],
    after: readonly Fault[],
    rightsEndAt?: number
  ) {
    const bench = new Bench();
    bench.service.plan("list", ...before);
    const opening = bench.opening();
    const connections: NatsConnection[] = [];
    let hasRights = true;
    const mail = openSessionMail({
      ...opening,
      signIn: async (signal) => {
        const signedIn = await opening.signIn(signal);
        connections.push(signedIn.connection);
        return hasRights ? signedIn : { ...signedIn, rights: undefined };
      },
    });
    await bench.run(100);
    bench.service.plan("list", ...after);
    const from = bench.clock.now();
    if (rightsEndAt !== undefined)
      bench.clock.setTimer(rightsEndAt, () => {
        hasRights = false;
        bench.rights([]);
      });
    const ended = mail.end(5_000, "replaced").then(() => bench.clock.now() - from);
    await bench.run(5_000);
    expect(await ended).toBeLessThanOrEqual(2_000);
    const isOpen = () => connections.some((one) => !one.isClosed());
    return { bench, isOpen };
  }
  const lastList = (bench: Bench) =>
    decodeSessionListRequest(bench.calls("list").at(-1)?.request.body ?? new Uint8Array());

  test("it stays until the end of the list has its answer", async () => {
    const { bench, isOpen } = await endedWith([], lost(9));
    expect(isOpen()).toBe(true);
    await bench.run(15_000);
    expect(isOpen()).toBe(false);
    expect(bench.calls("list").at(-1)?.answers).toHaveLength(1);
  });

  test("it closes after 30 seconds without an answer, and the tries become rare", async () => {
    const { bench, isOpen } = await endedWith([], lost(100));
    await bench.run(26_000);
    expect(isOpen()).toBe(true);
    await bench.run(2_000);
    expect(isOpen()).toBe(false);
    expect(bench.calls("list").length).toBeLessThan(20);
  });

  test("a sign-in that the service takes after the ends is ended, and then it closes", async () => {
    const { bench, isOpen } = await endedWith([{}, { request: { lateBy: 8_000 } }], []);
    expect(isOpen()).toBe(true);
    await bench.run(5_000);
    expect(lastList(bench)).toMatchObject({ end: true });
    expect(isOpen()).toBe(false);
  });

  test("it closes at once without rights, and the host hears of them only while its end waits", async () => {
    for (const [at, notices] of [
      [1_000, [{ kind: "no-rights" }]],
      [5_500, []],
    ] as const) {
      const { bench, isOpen } = await endedWith([], lost(100), at);
      await bench.run(1_000);
      expect([bench.notices, isOpen()]).toEqual([[...notices], false]);
    }
  });

  test("it dials again after the end, and a list that holds the sign-in up is told to nobody", async () => {
    const { bench } = await endedWith([], lost(100));
    bench.beforeSignIn = async () => {
      throw new NatsListHeldError("projects");
    };
    bench.giveUp();
    await bench.run(10_000);
    expect(bench.logs.at(-1)).toContain("another list of projects");
    expect(bench.notices).toEqual([]);
  });
});
