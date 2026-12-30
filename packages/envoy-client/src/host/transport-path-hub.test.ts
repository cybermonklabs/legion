import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import type { CanonicalScope } from "@legion/contracts/envoy-native";
import { until } from "@legion/test-fixtures/wait";
import {
  type ConnectionOptions,
  type NatsConnection,
  nkeyAuthenticator,
  nkeys,
} from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { REVIEWER, rightsTo, SESSION } from "../../test/native/hub-bench";
import { StandInRoleService } from "../../test/native/hub-service";
import { NatsCluster } from "../../test/native/nats-cluster";
import { NATIVE_CAPABLE, pathToken } from "../../test/native/path-token";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import { useNatsServerDirectory } from "../../test/nats-server";
import { deliverSubject } from "../consumer-delivery";
import { brokerSignIn } from "../native/broker-sign-in";
import { type NativeClock, systemClock } from "../native/clock";
import { RoleLinks } from "../native/role-links";
import { RoleMail } from "../native/role-mail";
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
const HURRY = 4;
const HURRIED: NativeClock = {
  now: () => systemClock.now() * HURRY,
  setTimer: (ms, run) => systemClock.setTimer(ms / HURRY, run),
};

function listedToken(
  accessToken: string,
  listDiffers: string,
  authority: CanonicalScope
): NatsToken {
  const given = pathToken(accessToken, "native", listDiffers === "" ? "" : "another_list");
  return { ...given, token: { ...given.token, listDiffers, authority } };
}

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

  async function admittedSession(next: NatsToken) {
    const signs = nkeyAuthenticator(holder.getSeed());
    const signsAsStranger = nkeyAuthenticator(nkeys.createUser().getSeed());
    const first = {
      ...listedToken("token-1", "", rightsTo("ACME")),
      renewsAt: Date.now() + 3_600_000,
    };
    const admits = new Set(["token-1"]);
    const renewal = Promise.withResolvers<void>();
    const shown: string[] = [];
    const told: string[] = [];
    const given: string[] = [];
    const logged: string[] = [];
    let held: NatsToken | undefined = first;
    let isUp = false;
    let dials = 0;
    let connection: NatsConnection | undefined;
    const guest = await connect({ servers: [cluster.url(0)] });
    const service = new StandInRoleService({ calls: guest, pushes: guest, heartbeats: guest });
    const dial = async (options: ConnectionOptions): Promise<NatsConnection> => {
      const { authenticator } = options;
      if (typeof authenticator !== "function") throw new Error("no broker credential");
      connection = await connect({
        ...options,
        reconnectDelayHandler: () => 50,
        authenticator: (nonce) => {
          dials += 1;
          const auth = authenticator(nonce);
          if (auth === undefined || !("auth_token" in auth)) throw new Error("no token");
          shown.push(auth.auth_token);
          return admits.has(auth.auth_token) ? signs(nonce) : signsAsStranger(nonce);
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
        trade: async () => {
          if (isUp) await renewal.promise;
          held ??= next;
          return held;
        },
        held: () => held,
        drop: ({ token }) => {
          if (held?.token.accessToken === token.accessToken) held = undefined;
        },
        admitted: () => {},
      },
      startRelay: async ({ connection: report }) => {
        report(true);
        told.push("relay");
        return { close: async () => {}, sendFrame: () => true, onOrder: () => {} };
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
            warn: (line) => logged.push(line),
            dial,
            clock: HURRIED,
          }),
          log: (_level, line) => logged.push(line),
          presence: () => HUB_PRESENCE,
        });
        const mail = new RoleMail({
          session: SESSION,
          process: HUB_PRESENCE.client_instance_id,
          wire: links,
          capabilities: links.capabilities,
          host: {
            give: (item) => {
              given.push(item.kind === "copy" ? item.envelope.payload_summary : "gap");
              item.answer("handled");
            },
            tell: () => {},
            tellSession: () => {},
          },
          log: () => {},
        });
        links.start({
          up: () => {
            told.push("up");
            isUp = true;
            report(true);
            mail.up();
          },
          down: () => {
            told.push("down");
            isUp = false;
            report(false);
            mail.down();
          },
          heartbeatUp: () => mail.heartbeatUp(),
          rightsEnd: () => {
            told.push("rights end");
            mail.rightsEnd();
          },
          rights: () => {
            told.push("rights");
            isUp = true;
            report(true);
            mail.rights();
          },
          noRights: () => mail.noRights(),
          push: (role, epoch) => mail.push(role, epoch),
        });
        mail.want(REVIEWER);
        return {
          close: async () => {
            mail.crash();
            await connection?.close();
          },
          sendFrame: () => true,
          onOrder: () => {},
        };
      },
      tell: () => {},
      onError: () => {},
    });
    const delivers = async (summary: string): Promise<void> => {
      service.store(summary);
      await until(`"${summary}" to be confirmed`, () => service.waiting() === 0);
      expect(given.at(-1)).toBe(summary);
    };
    await controller.start();
    await delivers("before the drop");
    expect(told).toEqual(["down", "up"]);
    return {
      controller,
      first,
      admits,
      renewal,
      service,
      shown,
      told,
      given,
      delivers,
      drops: () => connection?.reconnect(),
      closes: () => connection?.close(),
      shows: (count: number) =>
        until(`${count} tokens to be shown`, () => shown.length >= count || dials >= 60),
      isToldOfTheList: () =>
        until("the wait for the list to be told", () =>
          logged.some((line) => line.includes("holds another list of projects"))
        ),
      close: async () => {
        await controller.close();
        await guest.close();
      },
    };
  }

  test("after a drop, a session with another list of projects shows its admitted token, keeps its role, and gets the new rights with the renewal", async () => {
    const session = await admittedSession(
      listedToken("token-2", "projects", rightsTo("ACME", "OPS"))
    );
    const { told, shown, delivers } = session;
    try {
      session.first.renewsAt = 0;
      await session.drops();
      await until("the library to be told what follows the drop", () => told.length >= 4);
      expect(told).toEqual(["down", "up", "down", "up"]);
      await delivers("under the admitted token");
      expect(shown).toEqual(["token-1", "token-1"]);
      expect(told).toHaveLength(4);

      session.admits.add("token-2");
      session.renewal.resolve();
      await until("the library to be told of the renewal", () => told.length >= 6);
      expect(told.slice(4)).toEqual(["rights end", "rights"]);
      await delivers("under the new rights");
      expect(shown).toEqual(["token-1", "token-1", "token-2"]);
      expect(session.given).toHaveLength(3);
      expect(session.service.faults).toEqual([]);
    } finally {
      await session.close();
    }
  });

  test("an admitted token that expired is not shown again, and the wait for the list is told", async () => {
    const session = await admittedSession(
      listedToken("token-2", "projects", rightsTo("ACME", "OPS"))
    );
    try {
      session.first.token.expiresAt.setTime(Date.now());
      await session.drops();
      await session.shows(2);
      expect(session.shown.slice(0, 2)).toEqual(["token-1", "token-2"]);
      await session.isToldOfTheList();
      expect(session.shown.filter((token) => token === "token-1")).toHaveLength(1);
      expect(session.told).toEqual(["down", "up", "down", "rights end"]);
    } finally {
      await session.close();
    }
  });

  test("an admitted token that the hub refuses after the drop is shown once, then only the new one", async () => {
    const session = await admittedSession(
      listedToken("token-2", "projects", rightsTo("ACME", "OPS"))
    );
    try {
      session.admits.clear();
      await session.drops();
      await session.shows(3);
      expect(session.shown.slice(0, 3)).toEqual(["token-1", "token-1", "token-2"]);
      await session.isToldOfTheList();
      expect(session.shown.filter((token) => token === "token-1")).toHaveLength(2);
      expect(session.told).toEqual(["down", "up", "down", "rights end"]);
    } finally {
      await session.close();
    }
  });

  test("an answer that names the relay after the drop shows no token on native again", async () => {
    const session = await admittedSession(pathToken("token-2", "legacy"));
    const { controller, shown, told } = session;
    try {
      await session.drops();
      await until("the session to be told what follows the drop", () => told.length >= 4);
      expect(told).toEqual(["down", "up", "down", "relay"]);
      expect(shown).toEqual(["token-1"]);
      expect(controller.status()).toEqual({ kind: "connected", path: "relay" });
    } finally {
      await session.close();
    }
  });

  test.each([
    ["other rights and no other list", "", rightsTo("ACME", "OPS")],
    ["another person", "identity", { ...rightsTo("ACME"), on_behalf_of: "person:another" }],
  ])("an answer with %s shows its own token after the drop", async (_what, listDiffers, rights) => {
    const session = await admittedSession(listedToken("token-2", listDiffers, rights));
    const { told, delivers } = session;
    try {
      session.admits.add("token-2");
      await session.drops();
      await until("the library to be told what follows the drop", () => told.length >= 4);
      expect(told[3]).toBe("rights end");
      await until("the library to be told of the new rights", () => told.length >= 5);
      expect(told).toEqual(["down", "up", "down", "rights end", "rights"]);
      await delivers("under the new rights");
      expect(session.shown).toEqual(["token-1", "token-2"]);
    } finally {
      await session.close();
    }
  });

  test("zz review: a connection that closed whole is signed in anew with the admitted token, once refused never again", async () => {
    const session = await admittedSession(
      listedToken("token-2", "projects", rightsTo("ACME", "OPS"))
    );
    try {
      await session.closes();
      await until("the library to be told what follows the close", () => session.told.length >= 4);
      expect(session.told).toEqual(["down", "up", "down", "up"]);
      expect(session.shown).toEqual(["token-1", "token-1"]);
      await session.delivers("after the close");
      session.admits.clear();
      await session.closes();
      await session.shows(5);
      expect(session.shown.slice(0, 5)).toEqual([
        "token-1",
        "token-1",
        "token-1",
        "token-2",
        "token-2",
      ]);
      expect(session.shown.filter((token) => token === "token-1")).toHaveLength(3);
      session.admits.add("token-2");
      await until("the session to stand under the new list", () => session.told.at(-1) !== "down" && session.told.at(-1) !== "rights end");
      await session.delivers("under the new list");
    } finally {
      await session.close();
    }
  });

  test("zz review: a drop while the hub still refuses the new list brings the admitted token back, and the two do not take turns", async () => {
    const session = await admittedSession(
      listedToken("token-2", "projects", rightsTo("ACME", "OPS"))
    );
    try {
      session.first.renewsAt = 0;
      session.renewal.resolve();
      await session.drops();
      await session.shows(3);
      await Bun.sleep(3_000);
      const before = [...session.shown];
      console.log("zz shown before", JSON.stringify(before), JSON.stringify(session.told));
      await session.closes();
      await Bun.sleep(4_000);
      console.log("zz shown after", JSON.stringify(session.shown), JSON.stringify(session.told));
      const turns = session.shown.filter((token, at) => at > 0 && token !== session.shown[at - 1]).length;
      expect(turns).toBeLessThanOrEqual(5);
      session.admits.add("token-2");
      await until("the new list to stand", () => session.shown.at(-1) === "token-2" && session.told.at(-1) !== "down" && session.told.at(-1) !== "rights end");
      await session.delivers("at the end");
    } finally {
      await session.close();
    }
  });
});
