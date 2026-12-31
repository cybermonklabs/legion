import { expect, test } from "bun:test";
import {
  decodeHeartbeatRequest,
  decodeRoleRequestAuthority,
  decodeSessionListRequest,
  encodeHeartbeatAnswer,
  encodeSessionListAnswer,
  encodeSessionMailAnswer,
  encodeSessionReceiptAnswer,
  encodeSessionRefuseAnswer,
  type HeartbeatMail,
  ROLE_AUTHORITY_HEADER,
} from "@legion/contracts/envoy-native";
import { SESSION } from "../../test/native/hub-bench";
import { linked as rig } from "../../test/native/mail-link-bench";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import type { SessionRequest } from "../native/session";

const requests: readonly [SessionRequest, SessionRequest, ...SessionRequest[]] = [
  {
    verb: "list",
    request: {
      start: true,
      base: null,
      add: [],
      remove: [],
      whole: false,
      saved: [],
      new_session: false,
    },
  },
  { verb: "mail", request: { after: new Map() } },
  {
    verb: "receipt",
    request: {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map(),
      handled: null,
      gaps: [],
      given_again: [],
    },
  },
  {
    verb: "refuse",
    request: { mailbox_id: "m1", session: SESSION, seq: 1n, reason: { kind: "unreadable" } },
  },
];
const mail: HeartbeatMail = {
  state: "known",
  mailbox_id: "m1",
  log_id: "l1",
  list_seq: 1n,
  list_write: "4".repeat(32),
  list_read: true,
  newest: new Map([[SESSION, 1n]]),
  taken_off: new Map(),
  gaps: false,
  given_again: false,
  replaces_wanted: false,
};

function answer(verb: SessionRequest["verb"], request_id: string): string {
  switch (verb) {
    case "list":
      return encodeSessionListAnswer({ request_id, result: { status: "ended" } });
    case "mail":
      return encodeSessionMailAnswer({
        request_id,
        result: {
          mailbox_id: "m1",
          log_id: "l1",
          through: new Map([[SESSION, { seq: 0n, log_seq: 0n, log_id: "l1" }]]),
          copies: [],
          gaps: [],
          given_again: [],
          more: false,
        },
      });
    case "receipt":
      return encodeSessionReceiptAnswer({
        request_id,
        result: { mailbox_id: "m1", log_id: "l1", places: new Map() },
      });
    case "refuse":
      return encodeSessionRefuseAnswer({ request_id, result: { status: "refused" } });
  }
}

for (const request of requests) {
  test(`${request.verb} uses the shared inbox, authority and a fresh matching id`, async () => {
    const r = rig();
    const answers: unknown[] = [];
    for (const _ of [1, 2])
      r.link.ask(
        request,
        (value) => answers.push(value),
        () => {}
      );
    const ids = r.hub.published.map(
      ({ data }) => JSON.parse(new TextDecoder().decode(data)).request_id
    );
    expect(new Set(ids).size).toBe(2);
    for (const sent of r.hub.published) {
      expect(sent.subject).toBe(`envoy.catchup.v1.${request.verb}.session.${SESSION}.${r.context}`);
      expect(sent.reply).toBeUndefined();
      expect(sent.headers?.get(ROLE_AUTHORITY_HEADER)).toBeDefined();
      expect(decodeRoleRequestAuthority(sent.headers?.get(ROLE_AUTHORITY_HEADER) ?? "")).toEqual({
        scope: r.rights,
      });
    }
    r.reply(0, answer(request.verb, "0".repeat(32)));
    await r.clock.runUntil(10);
    expect(answers).toEqual([]);
    r.reply(0, answer(request.verb, ids[0]));
    await r.clock.runUntil(20);
    expect(answers).toHaveLength(1);
    await r.link.close();
  });

  test(`malformed ${request.verb} settles that call exactly once`, async () => {
    const r = rig();
    let malformed = 0;
    const taken: unknown[] = [];
    r.link.ask(
      request,
      (value) => taken.push(value),
      () => malformed++
    );
    const id = JSON.parse(new TextDecoder().decode(r.hub.published[0]?.data)).request_id;
    r.reply(0, "not JSON");
    await r.clock.runUntil(10);
    r.reply(0, answer(request.verb, id));
    await r.clock.runUntil(20);
    expect(malformed).toBe(1);
    expect(taken).toEqual([]);
    await r.link.close();
  });
}

test("cancellation ignores queued answers", async () => {
  const r = rig();
  let taken = 0;
  const drop = r.link.ask(
    requests[1],
    () => taken++,
    () => taken++
  );
  r.reply(0, "not JSON");
  drop();
  await r.clock.runUntil(20);
  expect(taken).toBe(0);
  await r.link.close();
});

for (const pathChange of [undefined, 0n, 7n]) {
  test(`a start carries presence and its token's path change ${pathChange}`, async () => {
    const r = rig(() => pathChange);
    r.link.ask(
      requests[0],
      () => {},
      () => {}
    );
    const sent = r.hub.published[0];
    const read = decodeSessionListRequest(sent?.data ?? "");
    expect(read).toMatchObject({ start: true, presence: HUB_PRESENCE });
    expect("path_change" in read ? read.path_change : undefined).toBe(pathChange);
    expect(r.written).toEqual([HUB_PRESENCE.capabilities]);
    await r.link.close();
  });
}

test("heartbeat mail is optional and never damages readable presence", async () => {
  const r = rig();
  const answers: unknown[] = [];
  r.link.beat(false, (value) => answers.push(value), {});
  const request = decodeHeartbeatRequest(r.hub.published[0]?.data ?? "", SESSION);
  expect(request).toMatchObject({ mail: {} });
  r.reply(
    0,
    encodeHeartbeatAnswer({ request_id: request.request_id, result: { presence: "stands", mail } })
  );
  await r.clock.runUntil(10);
  expect(answers).toEqual([{ result: "stands", mail }]);
  r.link.beat(false, (value) => answers.push(value), {});
  const second = JSON.parse(new TextDecoder().decode(r.hub.published[2]?.data));
  r.reply(
    2,
    JSON.stringify({
      request_id: second.request_id,
      result: { presence: "stands", mail: { state: "known", list_seq: "bad" } },
    })
  );
  await r.clock.runUntil(20);
  expect(answers.at(-1)).toEqual({ result: "stands" });
  r.link.beat(false, (value) => answers.push(value));
  const third = decodeHeartbeatRequest(r.hub.published[4]?.data ?? "", SESSION);
  expect("mail" in third).toBe(false);
  r.reply(
    4,
    encodeHeartbeatAnswer({ request_id: third.request_id, result: { presence: "stands", mail } })
  );
  await r.clock.runUntil(30);
  expect(answers.at(-1)).toEqual({ result: "stands" });
  await r.link.close();
});

for (const first of ["stands", "unavailable"] as const) {
  test(`rule 14: the wire takes only the first heartbeat answer, ${first} first`, async () => {
    const r = rig();
    const answers: unknown[] = [];
    r.link.beat(false, (value) => answers.push(value), {});
    const request = decodeHeartbeatRequest(r.hub.published[0]?.data ?? "", SESSION);
    const stands = encodeHeartbeatAnswer({
      request_id: request.request_id,
      result: { presence: "stands", mail },
    });
    const unavailable = encodeHeartbeatAnswer({
      request_id: request.request_id,
      refusal: { code: "unavailable", retry_after_ms: 20000 },
    });
    r.reply(0, first === "stands" ? stands : unavailable);
    r.reply(0, first === "stands" ? unavailable : stands);
    await r.clock.runUntil(10);
    expect(answers).toEqual([
      first === "stands"
        ? { result: "stands", mail }
        : { result: "unavailable", retry_after_ms: 20000 },
    ]);
    await r.link.close();
  });
}

test("the end of the presence names the link's own process, and carries nothing else", async () => {
  const r = rig();
  r.link.beat(true, () => {});
  expect(r.hub.published).toHaveLength(1);
  expect(JSON.parse(new TextDecoder().decode(r.hub.published[0]?.data))).toEqual({
    request_id: expect.stringMatching(/^[0-9a-f]{32}$/),
    end: "p1",
  });
  await r.link.close();
});
