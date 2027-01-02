import { expect, test } from "bun:test";
import type { EnvoyPresence } from "@legion/contracts/envoy-native";
import {
  decodeHeartbeatRequest,
  decodeRoleRequestAuthority,
  encodeRoleClaimAnswer,
  ROLE_AUTHORITY_HEADER,
  roleServiceReplyPrefix,
  sessionLiveSubject,
  sessionServiceReplyPrefix,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { MemoryHub } from "../../test/native/memory-nats";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { MailLink } from "../native/mail-link";
import type { RoleRequest } from "../native/role";

const PRESENCE: EnvoyPresence = {
  protocol: 1,
  session_id: SESSION,
  client_instance_id: "p1",
  instance_missing: false,
  plugin: "test",
  plugin_version: "1",
  machine_id: "machine",
  host: "host",
  dir: "/",
  title: "session",
  capabilities: ["ordinary"],
};
const REQUESTS: readonly RoleRequest[] = [
  {
    verb: "claim",
    request: { role: "reviewer", project: "ACME", client_instance_id: "p1", mode: "soft" },
  },
  { verb: "read", request: { role: "reviewer", project: "ACME" } },
  { verb: "catchup", request: { role: "reviewer", project: "ACME", holder_epoch: 7n, after: 0n } },
  {
    verb: "receipt",
    request: { role: "reviewer", project: "ACME", holder_epoch: 7n, copy: "a".repeat(64), seq: 1n },
  },
  {
    verb: "refuse",
    request: {
      role: "reviewer",
      project: "ACME",
      holder_epoch: 7n,
      copy: "a".repeat(64),
      seq: 1n,
      reason: { kind: "host_refused" },
    },
  },
  {
    verb: "release",
    request: { role: "reviewer", project: "ACME", holder_epoch: 7n, mode: "release" },
  },
];

function rig() {
  const clock = new Timeline(0, 12);
  const hub = new MemoryHub(clock);
  const connection = hub.connect();
  const rights = rightsTo("ACME");
  const context = tokenAnswerContextId(rights, SESSION);
  const warnings: string[] = [];
  const written: (readonly string[])[] = [];
  const pushes: unknown[] = [];
  const link = new MailLink({
    connection,
    rights,
    session: SESSION,
    process: "p1",
    presence: () => ({ presence: PRESENCE }),
    written: (capabilities) => written.push(capabilities),
    up: () => {},
    down: () => {},
    push: (...push) => pushes.push(push),
    warn: (text) => warnings.push(text),
  });
  return { clock, hub, connection, rights, context, warnings, written, pushes, link };
}

test("rule 6: every role verb states the present authority on its session and context subject", async () => {
  const r = rig();
  for (const request of REQUESTS) r.link.send(request, () => {});
  expect(r.hub.published).toHaveLength(6);
  for (const [index, message] of r.hub.published.entries()) {
    expect(message.subject).toBe(
      `envoy.roles.v1.${REQUESTS[index]?.verb}.session.${SESSION}.${r.context}`
    );
    expect(message.reply).toStartWith(`${roleServiceReplyPrefix("session", SESSION, r.context)}.`);
    expect(decodeRoleRequestAuthority(message.headers?.get(ROLE_AUTHORITY_HEADER) ?? "")).toEqual({
      scope: r.rights,
    });
  }
  await r.link.close();
});

test("rule 14: heartbeat has no NATS reply and uses its fixed request-id inbox", async () => {
  const r = rig();
  r.link.beat(false, () => {});
  const message = r.hub.published[0];
  if (message === undefined) throw new Error("no heartbeat");
  expect(message.reply).toBeUndefined();
  expect(message.subject).toBe(`envoy.catchup.v1.heartbeat.session.${SESSION}.${r.context}`);
  expect(decodeHeartbeatRequest(message.data, SESSION)).toMatchObject({ presence: PRESENCE });
  expect(r.written).toEqual([["ordinary"]]);
  r.link.beat(true, () => {});
  expect(r.written).toEqual([["ordinary"]]);
  expect(sessionServiceReplyPrefix(SESSION, r.context)).toEndWith(".catchup");
  await r.link.close();
});

test("rule 1: unreadable answers are ignored and the next valid reply is accepted", async () => {
  const r = rig();
  const answers: unknown[] = [];
  const request = REQUESTS[0];
  if (request === undefined) throw new Error("no claim");
  r.link.send(request, (answer) => answers.push(answer));
  const reply = r.hub.published[0]?.reply;
  if (reply === undefined) throw new Error("no reply address");
  r.connection.publish(reply, "not JSON");
  await r.clock.runUntil(10);
  expect(answers).toEqual([]);
  expect(r.warnings).toHaveLength(1);
  r.connection.publish(reply, encodeRoleClaimAnswer({ result: "held", holder_epoch: 7n }));
  await r.clock.runUntil(20);
  expect(answers).toEqual([{ result: "held", holder_epoch: 7n }]);
  await r.link.close();
});

test.each([
  '{"stream":"ENVOY_NOTIFICATIONS","seq":5}',
  '{"stream":"ENVOY_NOTIFICATIONS","seq":5,"duplicate":true}',
  '{"error":{"code":503,"err_code":10077,"description":"maximum messages exceeded"},"stream":"ENVOY_NOTIFICATIONS","seq":0}',
])("the log's answer to somebody else's message is no push and no answer: %s", async (receipt) => {
  const r = rig();
  const answers: unknown[] = [];
  const request = REQUESTS[0];
  if (request === undefined) throw new Error("no claim");
  r.link.send(request, (answer) => answers.push(answer));
  const reply = r.hub.published[0]?.reply;
  if (reply === undefined) throw new Error("no reply address");
  for (const address of [
    sessionLiveSubject(SESSION, r.context),
    `${reply.slice(0, reply.lastIndexOf("."))}.guessed`,
    `${sessionServiceReplyPrefix(SESSION, r.context)}.guessed`,
    reply,
  ])
    r.connection.publish(address, receipt);
  await r.clock.runUntil(10);
  expect([r.pushes, answers]).toEqual([[], []]);
  expect(r.warnings).toHaveLength(2);
  r.connection.publish(reply, encodeRoleClaimAnswer({ result: "held", holder_epoch: 7n }));
  await r.clock.runUntil(20);
  expect(answers).toEqual([{ result: "held", holder_epoch: 7n }]);
  await r.link.close();
});

test("P15: unfit identity reports asynchronously and publishes no heartbeat", async () => {
  const r = rig();
  const link = new MailLink({
    connection: r.connection,
    rights: r.rights,
    session: SESSION,
    process: "p1",
    presence: () => ({ unfit: "client_instance_id" }),
    written: () => {},
    up: () => {},
    down: () => {},
    push: () => {},
    warn: () => {},
  });
  const answers: unknown[] = [];
  link.beat(false, (answer) => answers.push(answer));
  expect(answers).toEqual([]);
  await null;
  expect(answers).toEqual([{ result: "unfit", field: "client_instance_id" }]);
  expect(r.hub.published).toEqual([]);
  await link.close();
  expect(sessionLiveSubject(SESSION, r.context)).toContain(r.context);
});
