import { afterEach, beforeEach, describe, expect, setDefaultTimeout, test } from "bun:test";
import {
  type CanonicalScope,
  ENVOY_CATCHUP_PREFIX,
  ENVOY_CATCHUP_REPLY_TOKEN,
  ENVOY_HEARTBEAT_VERB,
  type EnvoyPresence,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { NatsConnectionImpl } from "@nats-io/nats-core/internal";
import { connect } from "@nats-io/transport-node";
import grants from "../../../contracts/fixtures/native-session-grant.json";
import { NatsCluster, type ServerIndex } from "../../test/native/nats-cluster";
import { rightsTo } from "../../test/native/hub-bench";
import { StandInRoleService } from "../../test/native/hub-service";
import { useNatsServerDirectory } from "../../test/nats-server";
import type { RoleHost } from "../native/host";
import { openRoleMail, RoleLinks } from "../native/role-links";
import { RoleMail } from "../native/role-mail";

setDefaultTimeout(HANG_GUARD_MS);

const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";
const REVIEWER = { role: "reviewer", project: "ACME" };
const WAITING = 250;
const PUSH_AGAIN_MS = 200;
const FIRST = rightsTo("ACME");
const LATER = rightsTo("ACME", "OPS");
const PRESENCE: EnvoyPresence = {
  protocol: 1,
  session_id: SESSION,
  client_instance_id: "process-1",
  instance_missing: false,
  plugin: "test",
  plugin_version: "1.0.0",
  machine_id: "machine",
  host: "host",
  dir: "/",
  title: "a session",
  capabilities: ["ordinary"],
};

interface Grant {
  readonly publish: readonly string[];
  readonly subscribe: readonly string[];
  readonly publish_deny?: readonly string[];
  readonly subscribe_deny?: readonly string[];
}

const contextOf = (rights: CanonicalScope) => tokenAnswerContextId(rights, SESSION);

function userOf(name: string, grant: Grant, context = ""): string {
  const list = (subjects: readonly string[] = []) =>
    JSON.stringify(
      subjects.map((subject) =>
        subject.replaceAll(grants.session_id, SESSION).replaceAll(grants.context_id, context)
      )
    );
  return `{ user: "${name}", password: "${name}", permissions: {
    publish: { allow: ${list(grant.publish)}, deny: ${list(grant.publish_deny)} }
    subscribe: { allow: ${list(grant.subscribe)}, deny: ${list(grant.subscribe_deny)} }
  } }`;
}

const ROLE_SERVICE: Grant = {
  publish: ["_INBOX_envoy.session.*.*.roles.>"],
  subscribe: [
    "envoy.roles.v1.claim.>",
    "envoy.roles.v1.read.>",
    "envoy.roles.v1.catchup.>",
    "envoy.roles.v1.receipt.>",
    "envoy.roles.v1.refuse.>",
    "envoy.roles.v1.release.>",
  ],
};
const PUSH_SERVICE: Grant = { publish: ["envoy.live.session.*.*"], subscribe: [] };
const READ_SERVICE: Grant = {
  publish: [`_INBOX_envoy.session.*.*.${ENVOY_CATCHUP_REPLY_TOKEN}.>`],
  subscribe: [`${ENVOY_CATCHUP_PREFIX}${ENVOY_HEARTBEAT_VERB}.>`],
};

const AUTHORIZATION = `authorization { users: [
${userOf("service", ROLE_SERVICE)}
${userOf("storage", PUSH_SERVICE)}
${userOf("read-service", READ_SERVICE)}
${userOf(contextOf(FIRST), grants, contextOf(FIRST))}
${userOf(contextOf(LATER), grants, contextOf(LATER))}
] }`;

describe.skipIf(process.env.LEGION_E2E !== "1")("role mail over three NATS servers", () => {
  const directory = useNatsServerDirectory();
  let cluster: NatsCluster;
  let mail: RoleMail | undefined;
  let stopPushing: (() => void) | undefined;
  const connections: NatsConnection[] = [];

  beforeEach(async () => {
    cluster = new NatsCluster(directory, AUTHORIZATION);
    await cluster.start();
  });

  afterEach(async () => {
    await mail?.close();
    stopPushing?.();
    await Promise.all(connections.splice(0).map((connection) => connection.close()));
    await cluster.stop();
  });

  async function dial(server: ServerIndex, name: string): Promise<NatsConnection> {
    const connection = await connect({
      servers: [cluster.url(server)],
      user: name,
      pass: name,
      reconnectTimeWait: 50,
    });
    connections.push(connection);
    return connection;
  }

  test("R1, P3, A3: the native session grant permits claim, push, pages, receipts, server loss, new rights and release", async () => {
    const service = new StandInRoleService({
      calls: await dial(1, "service"),
      pushes: await dial(2, "storage"),
      heartbeats: await dial(2, "read-service"),
    });
    stopPushing = service.pushAgainEvery(PUSH_AGAIN_MS);
    const stored: string[] = [];
    const store = (count: number, options?: { readonly push: boolean }) => {
      for (let i = 0; i < count; i += 1) {
        stored.push(`m${stored.length + 1}`);
        service.store(stored.at(-1) ?? "", options);
      }
    };
    store(WAITING);

    const given: string[] = [];
    const told: string[] = [];
    const logged: string[] = [];
    const sessions: NatsConnection[] = [];
    let rights = FIRST;
    let signInAgain = () => {};
    mail = openRoleMail({
      session: SESSION,
      process: PRESENCE.client_instance_id,
      host: {
        give: (item) => {
          given.push(item.kind === "copy" ? item.envelope.payload_summary : "gap");
          setTimeout(() => item.answer("handled"), 1);
        },
        tell: ({ role }, { kind }) => told.push(`${role} ${kind}`),
        tellSession: ({ kind }) => told.push(kind),
      },
      signIn: async () => {
        const stated = rights;
        const connection = await dial(0, contextOf(stated));
        sessions.push(connection);
        return {
          connection,
          rights: stated,
          current: () => stated === rights,
          follow: (changed) => {
            signInAgain = changed;
            return () => {};
          },
        };
      },
      presence: () => PRESENCE,
      log: (level, text) => logged.push(`${level}: ${text}`),
    });
    mail.want(REVIEWER);
    const allConfirmed = () => until("each receipt", () => service.waiting() === 0);

    await until("the first messages", () => given.length >= 60);
    store(20);
    await allConfirmed();

    store(1, { push: false });
    store(1);
    await allConfirmed();

    service.planRequests("receipt", "lost", { lateBy: 300 });
    service.asked.length = 0;
    store(1);
    await until("the receipt that is not taken", () => service.seen.includes("receipt"));
    const [first] = sessions;
    const stopped = first?.getServer();
    await cluster.stopServer(0);
    store(2);
    await allConfirmed();
    expect(first?.getServer()).not.toBe(stopped);
    await cluster.startServer(0);

    store(3);
    rights = LATER;
    signInAgain();
    store(3);
    await until("the old connection to end", () => first?.isClosed());
    store(3);
    await allConfirmed();

    expect(await mail.release(REVIEWER, "release")).toBe("taken");
    expect(service.role("reviewer").holder?.released).toBe(true);

    expect(given).toEqual(stored);
    expect(told).toEqual(["reviewer held"]);
    expect(service.faults).toEqual([]);
    expect(sessions).toHaveLength(2);
    expect(cluster.refusals()).toEqual([]);
    expect(logged).toEqual([]);
  });

  test("rule 9: a real receipt disconnect is reported outside send and stops the old page", async () => {
    const service = new StandInRoleService({
      calls: await dial(1, "service"),
      pushes: await dial(2, "storage"),
      heartbeats: await dial(2, "read-service"),
    });
    service.store("first", { push: false });
    service.store("second", { push: false });
    const connection = await dial(0, contextOf(FIRST));
    if (!(connection instanceof NatsConnectionImpl)) throw new Error("no real NATS connection");
    const publish = connection.publish.bind(connection);
    let broke = false;
    let insideSend = false;
    let downInsideSend = false;
    let afterDown = false;
    const givenWhileDown: string[] = [];
    connection.publish = (subject, body, options) => {
      publish(subject, body, options);
      if (!broke && subject.startsWith("envoy.roles.v1.receipt.")) {
        broke = true;
        connection.protocol.disconnect();
      }
    };
    const given: string[] = [];
    const links = new RoleLinks({
      session: SESSION,
      process: PRESENCE.client_instance_id,
      presence: () => PRESENCE,
      log: () => {},
      signIn: async () => ({
        connection,
        rights: FIRST,
        current: () => true,
        follow: () => () => {},
      }),
    });
    const host: RoleHost = {
      give: (item) => {
        if (afterDown) givenWhileDown.push(item.kind);
        given.push(item.kind === "copy" ? item.envelope.payload_summary : "gap");
        item.answer("handled");
      },
      tell: () => {},
      tellSession: () => {},
    };
    mail = new RoleMail({
      session: SESSION,
      process: PRESENCE.client_instance_id,
      wire: {
        send: (request, answer) => {
          insideSend = true;
          try {
            return links.send(request, answer);
          } finally {
            insideSend = false;
          }
        },
        beat: links.beat,
        close: links.close,
      },
      capabilities: links.capabilities,
      host,
      log: () => {},
    });
    const running = mail;
    let downsAfterBreak = 0;
    links.start({
      up: () => {
        afterDown = false;
        running.up();
      },
      heartbeatUp: () => running.heartbeatUp(),
      down: () => {
        if (broke) {
          downsAfterBreak += 1;
          afterDown = true;
        }
        downInsideSend ||= insideSend;
        running.down();
      },
      rightsEnd: () => running.rightsEnd(),
      rights: () => running.rights(),
      noRights: () => running.noRights(),
      push: (role, epoch) => running.push(role, epoch),
    });
    running.want(REVIEWER);
    await until("the real connection to report its break", () => downsAfterBreak > 0);
    await until("both copies to have receipts after reconnect", () => service.waiting() === 0);
    expect(broke).toBe(true);
    expect(downInsideSend).toBe(false);
    expect(given).toEqual(["first", "second"]);
    expect(givenWhileDown).toEqual([]);
    expect(service.receipts).toEqual(["0".repeat(63) + "1", "0".repeat(63) + "2"]);
    running.crash();
  });
});
