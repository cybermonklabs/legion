import {
  afterAll,
  afterEach,
  beforeAll,
  describe,
  expect,
  setDefaultTimeout,
  test,
} from "bun:test";
import {
  type CanonicalScope,
  type EnvoyPresence,
  encodeHeartbeatAnswer,
  sessionReplyPrefix,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { until } from "@legion/test-fixtures/wait";
import type { Msg, NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { Bench } from "../../test/native/role-bench";
import { StandInRoleService } from "../../test/native/role-service";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServerWithConfig,
  useNatsServerDirectory,
} from "../../test/nats-server";
import { type NativeClock, systemClock } from "../native/clock";
import type { RoleHost } from "../native/host";
import { ReplyInbox } from "../native/reply-inbox";
import { RoleLink } from "../native/role-link";
import { openRoleMail, type SignedIn } from "../native/role-links";
import type { RoleMail } from "../native/role-mail";

setDefaultTimeout(HANG_GUARD_MS);

const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";
const PROCESS = "process-1";
const REVIEWER = { role: "reviewer", project: "ACME" };
const directory = useNatsServerDirectory();

const PRESENCE: EnvoyPresence = {
  protocol: 1,
  session_id: SESSION,
  client_instance_id: PROCESS,
  instance_missing: false,
  plugin: "test",
  plugin_version: "1.0.0",
  machine_id: "machine",
  host: "host",
  dir: "/",
  title: "a session",
  capabilities: [],
};

function rightsTo(...projects: readonly string[]): CanonicalScope {
  return {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects,
    binding_generation: 0,
    on_behalf_of: "person:someone",
  };
}

function faster(times: number): NativeClock {
  const from = systemClock.now();
  return {
    now: () => from + (systemClock.now() - from) * times,
    setTimer: (ms, run) => systemClock.setTimer(ms / times, run),
  };
}

test("after a reconnect the session listens again where the hub refused it before", async () => {
  const bench = new Bench();
  bench.hub.refuses = (subject) => subject.includes(".catchup.");
  const program = bench.start({ session: SESSION });
  await bench.run(10 * 60);
  expect(bench.hears()).toEqual(["reviewer held", "presence-silent"]);
  expect(bench.logged).toHaveLength(1);
  bench.hub.refuses = () => false;
  program.break();
  program.comeBack();
  await bench.run(10);
  expect(bench.hears()).toEqual(["presence-answers"]);
});

describe.skipIf(process.env.LEGION_E2E !== "1")("role mail over a real NATS server", () => {
  const refusing = `${sessionReplyPrefix(SESSION, tokenAnswerContextId(rightsTo("ACME"), SESSION))}.catchup.>`;
  const server = natsServerWithConfig(
    directory,
    `no_auth_user: any
authorization { users: [
  { user: any, password: any }
  { user: older, password: older, permissions: { subscribe: { deny: ${JSON.stringify(refusing)} } } }
] }
`
  );
  let serviceConnection: NatsConnection;
  let service: StandInRoleService;
  const mails: RoleMail[] = [];

  beforeAll(async () => {
    await server.start(natsHookDeadline(NATS_START_HOOK_MS));
  }, NATS_START_HOOK_MS);

  afterEach(async () => {
    await Promise.all(mails.splice(0).map((mail) => mail.close()));
    await serviceConnection.close();
  });

  afterAll(async () => {
    await server.stop(natsHookDeadline(NATS_STOP_HOOK_MS));
  }, NATS_STOP_HOOK_MS);

  async function open(rights: CanonicalScope | undefined, clock = systemClock) {
    serviceConnection = await connect({ servers: [server.url] });
    service = new StandInRoleService({
      calls: serviceConnection,
      pushes: serviceConnection,
      heartbeats: serviceConnection,
    });
    await serviceConnection.flush();
    const connections: NatsConnection[] = [];
    const said: string[] = [];
    const logged: string[] = [];
    let present = rights;
    let failures = 0;
    let user = "any";
    let signInHeld: Promise<void> | undefined;
    let changed = () => {};
    const signIn = async (): Promise<SignedIn> => {
      if (failures > 0) {
        failures -= 1;
        throw new Error("the broker is away");
      }
      const stated = present;
      await signInHeld;
      const connection = await connect({
        servers: [server.url],
        reconnectTimeWait: 50,
        user,
        pass: user,
      });
      connections.push(connection);
      return {
        connection,
        rights: stated,
        follow: (tell) => {
          changed = tell;
          return () => {
            if (changed === tell) changed = () => {};
          };
        },
      };
    };
    const host: RoleHost = {
      give: ({ item, answer }) => {
        said.push(item.kind === "copy" ? item.envelope.payload_summary : "gap");
        answer("handled");
      },
      tell: (role, { kind }) => said.push(`${role.role} ${kind}`),
      tellSession: ({ kind }) => said.push(kind),
    };
    const start = () => {
      const mail = openRoleMail({
        session: SESSION,
        process: PROCESS,
        host,
        signIn,
        presence: () => PRESENCE,
        clock,
        log: (level, text) => logged.push(`${level}: ${text}`),
      });
      mails.push(mail);
      return mail;
    };
    return {
      said,
      logged,
      connections,
      start,
      signInToAnOlderHub: () => {
        user = "older";
      },
      holdSignIn: () => {
        const { promise, resolve } = Promise.withResolvers<void>();
        signInHeld = promise;
        return () => {
          signInHeld = undefined;
          resolve();
        };
      },
      fail: (times: number) => {
        failures = times;
      },
      signInAgain: (next: CanonicalScope | undefined) => {
        present = next;
        changed();
      },
    };
  }

  const count = (verb: string) => service.seen.filter((seen) => seen === verb).length;

  test("a hub that refuses the heartbeat's answers costs no connection and no role", async () => {
    const { said, logged, connections, start, signInToAnOlderHub } = await open(
      rightsTo("ACME"),
      faster(60)
    );
    signInToAnOlderHub();
    start().want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    service.store("first");
    await until("the receipt", () => service.waiting() === 0);
    await until("the word on the presence", () => said.includes("presence-silent"));
    service.store("second");
    await until("the second receipt", () => service.waiting() === 0);
    expect(said).toEqual(["reviewer held", "first", "presence-silent", "second"]);
    expect(count("heartbeat")).toBeGreaterThan(2);
    expect(logged).toHaveLength(1);
    expect(logged[0]).toContain(refusing.replace(".>", ""));
    expect(connections).toHaveLength(1);
    expect(connections[0]?.stats().inMsgs).toBeGreaterThan(0);
    expect(connections[0]?.isClosed()).toBe(false);
  });

  test("a stored message comes by a push, and its receipt ends it", async () => {
    const { said, logged, start } = await open(rightsTo("ACME"));
    start().want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    service.store("first");
    await until("the message to end", () => service.waiting() === 0);
    expect(said).toEqual(["reviewer held", "first"]);
    expect(service.seen.slice(0, 2)).toEqual(["heartbeat", "claim"]);
    expect([service.faults, logged]).toEqual([[], []]);
  });

  test("a frame of the listener on the live name, and a push for an older epoch, bring no read", async () => {
    const { said, logged, start } = await open(rightsTo("ACME"));
    start().want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    await until("the first read", () => service.seen.includes("catchup"));
    service.push("reviewer", "ACME", undefined, { "Nats-Stream": "ENVOY_NOTIFICATIONS" });
    service.push("reviewer", "ACME", 1n);
    service.store("first");
    await until("the message to end", () => service.waiting() === 0);
    expect(service.seen.filter((verb) => verb === "catchup")).toHaveLength(2);
    expect(logged).toEqual([]);
  });

  test("P3: after a broken connection the heartbeat goes first, then the claim, and mail goes on", async () => {
    const { said, connections, start } = await open(rightsTo("ACME"));
    start().want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    await until("the first read", () => service.seen.includes("catchup"));
    service.asked.length = 0;
    await connections[0]?.reconnect();
    await until("the claim on the new connection", () => service.seen.includes("claim"));
    expect(service.seen[0]).toBe("heartbeat");
    service.store("after the break");
    await until("the message to end", () => service.waiting() === 0);
    expect(said).toEqual(["reviewer held", "after the break"]);
  });

  test("A3 and A4: other rights get a connection of their own, state themselves, and the old one ends", async () => {
    const { said, connections, start, signInAgain } = await open(rightsTo("ACME"));
    start().want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    service.store("hidden", { about: "OPS" });
    service.store("seen");
    await until("the message that it may see", () => service.waiting() === 1);
    signInAgain(rightsTo("ACME", "OPS"));
    await until("the hidden one", () => service.waiting() === 0);
    expect(said).toEqual(["reviewer held", "seen", "hidden"]);
    expect(service.faults).toEqual([]);
    await until("the old connection to end", () => connections[0]?.isClosed() === true);
    expect(connections.map((connection) => connection.isClosed())).toEqual([true, false]);
  });

  test("A6: rights that change during a sign-in lead to one more", async () => {
    const { said, connections, start, signInAgain, holdSignIn } = await open(rightsTo("ACME"));
    start().want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    service.store("hidden", { about: "OPS" });
    const letGo = holdSignIn();
    signInAgain(rightsTo("ACME", "DEV"));
    signInAgain(rightsTo("ACME", "OPS"));
    letGo();
    await until("the hidden one", () => service.waiting() === 0);
    await until("the last connection alone", () => connections[1]?.isClosed() === true);
    expect(connections).toHaveLength(3);
  });

  test("an answer to a request that was dropped, or a word that nobody answers, reaches no one", async () => {
    await open(undefined);
    const connection = await connect({ servers: [server.url] });
    const inbox = new ReplyInbox(connection, "_INBOX.test");
    const asked: Msg[] = [];
    connection.subscribe("ask", {
      callback: (_error, message) => {
        asked.push(message);
      },
    });
    const taken: string[] = [];
    const take = (name: string) => () => taken.push(name);
    inbox.request("nobody", "", take("nobody"));
    const drop = inbox.request("ask", "", take("dropped"));
    inbox.request("ask", "", take("kept"));
    await until("both requests", () => asked.length === 2);
    drop();
    for (const message of asked) message.respond("answer");
    await until("the answer", () => taken.length > 0);
    await connection.flush();
    expect(taken).toEqual(["kept"]);
    await connection.close();
  });

  test("a sign-in again with the same rights keeps the role and its epoch", async () => {
    const { said, connections, start, signInAgain } = await open(rightsTo("ACME"));
    const mail = start();
    mail.want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    const before = await mail.holder(REVIEWER);
    signInAgain(rightsTo("ACME"));
    await until("the second connection alone", () => connections[0]?.isClosed() === true);
    expect(await mail.holder(REVIEWER)).toEqual(before);
    expect(said).toEqual(["reviewer held"]);
  });

  test("a role that the old rights did not allow is claimed under the new ones, and not under the same", async () => {
    const { said, connections, start, signInAgain } = await open(rightsTo("OPS"));
    start().want(REVIEWER);
    await until("the refusal", () => said.includes("reviewer not-allowed"));
    signInAgain(rightsTo("OPS"));
    await until("the first connection to end", () => connections[0]?.isClosed() === true);
    await until("the heartbeat on the second", () => count("heartbeat") === 2);
    signInAgain(rightsTo("ACME"));
    await until("the role to be held", () => said.includes("reviewer held"));
    expect([said, count("claim")]).toEqual([["reviewer not-allowed", "reviewer held"], 2]);
  });

  test("a heartbeat's answer to another request confirms nothing", async () => {
    const { start } = await open(rightsTo("ACME"), faster(25));
    service.instead = (verb) =>
      verb === "heartbeat"
        ? encodeHeartbeatAnswer({ request_id: "0".repeat(32), result: { presence: "stands" } })
        : undefined;
    start();
    await until("the heartbeat to go again", () => count("heartbeat") > 1);
  });

  test("a link says when its connection breaks and when it is back", async () => {
    const { connections } = await open(undefined);
    const connection = await connect({ servers: [server.url] });
    connections.push(connection);
    const events: string[] = [];
    const link = new RoleLink({
      connection,
      rights: rightsTo("ACME"),
      session: SESSION,
      process: PROCESS,
      presence: () => PRESENCE,
      up: () => events.push("up"),
      down: () => events.push("down"),
      push: () => {},
      warn: () => {},
    });
    await connection.reconnect();
    await until("the connection to be back", () => events.includes("up"));
    expect(events).toEqual(["down", "up"]);
    await link.close();
  });

  test("A5: without rights no call goes out, and the host is told once", async () => {
    const { said, connections, start } = await open(undefined);
    start().want(REVIEWER);
    await until("the word", () => said.length > 0);
    await until("the connection to end", () => connections[0]?.isClosed() === true);
    expect([said, service.seen]).toEqual([["no-rights"], []]);
  });

  test("rights that are gone at a later sign-in end the calls, and nothing is silent after that", async () => {
    const clock = faster(400);
    const { said, connections, start, signInAgain } = await open(rightsTo("ACME"), clock);
    start().want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    signInAgain(undefined);
    await until("the word", () => said.includes("no-rights"));
    await until("both connections to end", () => connections.every((c) => c.isClosed()));
    expect(connections).toHaveLength(2);
    const later = clock.now() + 4 * 60_000;
    await until("four minutes to pass", () => clock.now() > later);
    expect(said).toEqual(["reviewer held", "no-rights"]);
  });

  test("a sign-in that fails is tried again", async () => {
    const { said, logged, start, fail } = await open(rightsTo("ACME"), faster(25));
    fail(1);
    start().want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    expect(logged).toEqual([
      "warn: the session has no connection for its roles, and dials again: Error: the broker is away",
    ]);
  });

  test("an answer that cannot be read is told and waited out", async () => {
    const { said, logged, start } = await open(rightsTo("ACME"), faster(25));
    service.instead = (verb) => (verb === "claim" ? '{"protocol":1,"result":"later"}' : undefined);
    start().want(REVIEWER);
    await until("the warning", () => logged.length > 0);
    service.instead = undefined;
    await until("the role to be held", () => said.includes("reviewer held"));
    expect(logged[0]).toStartWith("warn: the answer to a claim cannot be read: ");
  });

  test("E1: the end of the session goes last, and the connection after it", async () => {
    const { said, connections, start } = await open(rightsTo("ACME"));
    const mail = start();
    mail.want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    await mail.close();
    expect(service.seen.at(-1)).toBe("end");
    expect(service.seen).not.toContain("release");
    await until("the connection to end", () => connections[0]?.isClosed() === true);
  });

  test("a connection that ends for good is replaced", async () => {
    const { said, connections, start } = await open(rightsTo("ACME"));
    start().want(REVIEWER);
    await until("the role to be held", () => said.includes("reviewer held"));
    await connections[0]?.close();
    service.store("on the next one");
    await until("the message to end", () => service.waiting() === 0);
    expect(said).toEqual(["reviewer held", "on the next one"]);
  });
});
