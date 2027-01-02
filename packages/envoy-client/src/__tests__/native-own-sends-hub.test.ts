import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { tokenAnswerContextId } from "@legion/contracts/envoy-native";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import grants from "../../../contracts/fixtures/native-session-grant.json";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { userOf } from "../../test/native/nats-users";
import { toPeer, toTeam } from "../../test/native/own-sends-bench";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  type NatsServer,
  natsHookDeadline,
  natsServerWithConfig,
  useNatsServerDirectory,
} from "../../test/nats-server";
import { systemClock } from "../native/clock";
import { MailLinks } from "../native/mail-links";

const RIGHTS = { ...rightsTo("ACME", "OPS"), member: "full" } as const;
const CONTEXT = tokenAnswerContextId(RIGHTS, SESSION);
const EVERYTHING = { publish: [">"], subscribe: [">"] };
const STREAM = "ENVOY_NOTIFICATIONS";
const FASTER = 50;

const CONFIGURATION = `jetstream {}
authorization { users: [
${userOf("operator", EVERYTHING)}
${userOf(
  "session",
  { ...grants, publish: [...grants.publish, "notifications.agent.ACME.*"] },
  { session: SESSION, context: CONTEXT }
)}
] }`;

describe.skipIf(process.env["LEGION_E2E"] !== "1")("own sends at a NATS server", () => {
  const directory = useNatsServerDirectory();
  const connections: NatsConnection[] = [];
  const logs: string[] = [];
  let server: NatsServer;
  let operator: NatsConnection;
  let links: MailLinks;
  let isDeaf = false;

  async function dial(user: string): Promise<NatsConnection> {
    const connection = await connect({ servers: [server.url], user, pass: user });
    connections.push(connection);
    return connection;
  }

  const stored = async () => {
    const { state } = await (await jetstreamManager(operator)).streams.info(STREAM);
    return state.messages;
  };

  beforeAll(async () => {
    server = natsServerWithConfig(directory, CONFIGURATION);
    await server.start(natsHookDeadline(NATS_START_HOOK_MS));
    operator = await dial("operator");
    await (await jetstreamManager(operator)).streams.add({
      name: STREAM,
      subjects: ["notifications.>"],
    });
    links = new MailLinks({
      session: SESSION,
      process: "p1",
      presence: () => HUB_PRESENCE,
      log: (_level, text) => logs.push(text),
      clock: {
        now: systemClock.now,
        setTimer: (ms, run) => systemClock.setTimer(ms / FASTER, run),
      },
      signIn: async () => {
        const connection = await dial("session");
        const subscribe = connection.subscribe.bind(connection);
        connection.subscribe = (subject, options) =>
          subscribe(subject, {
            ...options,
            callback: (error, message) => {
              if (!isDeaf) options?.callback?.(error, message);
            },
          });
        return { connection, rights: RIGHTS, current: () => true };
      },
    });
    const isUp = Promise.withResolvers<void>();
    const nothing = () => {};
    links.start({
      up: () => isUp.resolve(),
      down: nothing,
      heartbeatUp: nothing,
      rightsEnd: nothing,
      rights: nothing,
      noRights: nothing,
      push: nothing,
    });
    await isUp.promise;
  }, NATS_START_HOOK_MS);

  afterAll(async () => {
    links?.close();
    await Promise.all(connections.map((connection) => connection.close()));
    await server?.stop(natsHookDeadline(NATS_STOP_HOOK_MS));
  }, NATS_STOP_HOOK_MS);

  const toPeerOf = (project: string) => {
    const { to, said } = toPeer();
    return { to: { ...to, project }, said };
  };

  test("a message for an own project is stored once", async () => {
    const before = await stored();
    expect(await links.sends.send(toPeerOf("ACME"))).toMatchObject({ outcome: "stored" });
    expect(await stored()).toBe(before + 1);
  });

  test("the hub refuses a subject that the session has no right to, and the sender hears so", async () => {
    const before = await stored();
    const quoted = ['"a\\b"', "\u{200b}", "\u{e0001}"].map((word) =>
      toTeam(`notifications.team.ops.${word}`)
    );
    for (const request of [toPeerOf("OPS"), ...quoted])
      expect(await links.sends.send(request)).toMatchObject({
        outcome: "refused",
        reason: "outside_grant",
      });
    expect(await stored()).toBe(before);
  });

  test("a message whose answer is lost is sent again under its id, and the log holds it once", async () => {
    const before = await stored();
    isDeaf = true;
    const answer = await links.sends.send(toPeerOf("ACME"));
    expect(answer).toMatchObject({ outcome: "kept", reason: "no_acknowledgement" });
    expect(await stored()).toBe(before + 1);
    isDeaf = false;
    if (answer.outcome !== "kept") throw new Error("the message is not kept");
    expect(await answer.later).toMatchObject({ outcome: "stored", repeat: true });
    expect(await stored()).toBe(before + 1);
    expect(logs).toContain(`Envoy send stored: ${answer.id}`);
  });
});
