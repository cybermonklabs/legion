import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import {
  type ConnectionOptions,
  type NatsConnection,
  nkeyAuthenticator,
  nkeys,
} from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { SESSION } from "../../test/native/hub-bench";
import { NatsCluster } from "../../test/native/nats-cluster";
import { NATIVE_CAPABLE, pathToken } from "../../test/native/path-token";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import { useNatsServerDirectory } from "../../test/nats-server";
import { deliverSubject } from "../consumer-delivery";
import { brokerSignIn } from "../native/broker-sign-in";
import { RoleLinks } from "../native/role-links";
import type { NatsToken } from "../nats-credential";
import { createTransportPath } from "./transport-path";

const FALLBACK = "fallback";
const OTHERS_MAIL = deliverSubject("ses_someone_else");
const holder = nkeys.createUser();
const AUTHORIZATION = `authorization { users: [
{ nkey: "${holder.getPublicKey()}", permissions: { subscribe: { deny: ["${OTHERS_MAIL}"] } } }
{ user: "${FALLBACK}", password: "${FALLBACK}" }
] }
no_auth_user: "${FALLBACK}"`;

describe.skipIf(process.env.LEGION_E2E !== "1")("a server with a fallback user", () => {
  const directory = useNatsServerDirectory();
  let cluster: NatsCluster;

  beforeEach(async () => {
    cluster = new NatsCluster(directory, AUTHORIZATION);
    await cluster.startServer(0);
  });

  afterEach(() => cluster.stop());

  test("a path-selected redial stays off the server until the broker answers", async () => {
    const signs = nkeyAuthenticator(holder.getSeed());
    const answer = Promise.withResolvers<NatsToken>();
    const shown: string[] = [];
    const read: string[] = [];
    let held: NatsToken | undefined = pathToken("token-1", "native");
    let dials = 0;
    let toldUp = 0;
    let connection: NatsConnection | undefined;
    const dial = async (options: ConnectionOptions): Promise<NatsConnection> => {
      const { authenticator } = options;
      if (typeof authenticator !== "function") throw new Error("no broker credential");
      connection = await connect({
        ...options,
        reconnectDelayHandler: () => 50,
        authenticator: (nonce) => {
          dials += 1;
          const auth = authenticator(nonce);
          if (auth === undefined || !("auth_token" in auth)) {
            shown.push("no credential");
            return undefined;
          }
          shown.push(auth.auth_token);
          return signs(nonce);
        },
      });
      return connection;
    };
    const controller = createTransportPath({
      context: {},
      capabilities: NATIVE_CAPABLE,
      firstConnectionStands: true,
      deliveryModes: { kind: "known", takes: [] },
      broker: {
        trade: async () => held ?? answer.promise,
        held: () => held,
        drop: (token) => {
          if (held === token) held = undefined;
        },
        admitted: () => {},
      },
      startRelay: async () => {
        throw new Error("no answer selects the relay");
      },
      startNative: async ({ tokens, connection: report }) => {
        const links = new RoleLinks({
          session: SESSION,
          process: HUB_PRESENCE.client_instance_id,
          signIn: brokerSignIn({
            env: {},
            session: SESSION,
            tokens,
            servers: [cluster.url(0)],
            connectionName: "native",
            warn: () => {},
            dial,
          }),
          log: () => {},
          presence: () => HUB_PRESENCE,
        });
        links.start({
          up: () => {
            toldUp += 1;
            report(true);
          },
          down: () => report(false),
          heartbeatUp: () => {},
          rightsEnd: () => {},
          rights: () => {},
          noRights: () => {},
          push: () => {},
        });
        return {
          close: async () => {
            links.close();
            await connection?.close();
          },
          sendFrame: () => true,
          onOrder: () => {},
        };
      },
      tell: () => {},
      onError: () => {},
    });
    const guest = await connect({ servers: [cluster.url(0)] });
    try {
      expect(await cluster.users(0)).toEqual([FALLBACK]);
      await controller.start();
      await until("the session to stand", () => controller.status().kind === "connected");

      await connection?.reconnect();
      await until("two redials", () => dials >= 3 || shown.length > 1);
      expect(shown).toEqual(["token-1"]);
      expect(controller.status()).toEqual({ kind: "connecting", path: "native" });
      expect(toldUp).toBe(1);

      connection?.subscribe(OTHERS_MAIL, {
        callback: (error, message) => {
          if (error === null) read.push(message.string());
        },
      });
      held = pathToken("token-2", "native");
      answer.resolve(held);
      await until("the session to stand again", () => controller.status().kind === "connected");
      await connection?.flush();
      guest.publish(OTHERS_MAIL, "for someone else");
      await guest.flush();
      await connection?.flush();
      expect(read).toEqual([]);
      expect(shown).toEqual(["token-1", "token-2"]);
      expect(toldUp).toBe(2);
      expect((await cluster.users(0)).filter((user) => user === FALLBACK)).toHaveLength(1);
    } finally {
      await controller.close();
      await guest.close();
    }
  });
});
