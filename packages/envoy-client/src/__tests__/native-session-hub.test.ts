import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { agentStreamControlSubject } from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { NatsConnectionImpl } from "@nats-io/nats-core/internal";
import grants from "../../../contracts/fixtures/native-session-grant.json";
import { REVIEWER, SESSION, TESTER } from "../../test/native/hub-bench";
import { StandInRoleService } from "../../test/native/hub-service";
import { NatsCluster } from "../../test/native/nats-cluster";
import {
  AUTHORIZATION,
  contextOf,
  expectBegins,
  FIRST,
  LATER,
  SessionHub,
} from "../../test/native/session-hub-bench";
import { CALLS_WITHOUT_RIGHT, COMMITS } from "../../test/native/session-hub-sources";
import type { Call } from "../../test/native/session-mail/types";
import { withoutPublish } from "../../test/native/silent-connection";
import { useNatsServerDirectory } from "../../test/nats-server";
import { HOST_CALLS_MAX } from "../native/row";

const TOPIC = "notifications.dispatch.ACME-1.>";
const OTHER_TOPIC = "notifications.dispatch.ACME-2.>";
const WAITING = 250;
const FRAME = new Uint8Array(1);
const follow = (id: string, topic: string) => ({ id, topic, kind: "follow" }) as const;

const isPresenceEnd = ({ verb, request }: Call): boolean =>
  verb === "heartbeat" && "end" in JSON.parse(new TextDecoder().decode(request.body));

test("the session's rights do not name the four calls that the hub's test adds", () => {
  expect(grants.publish.filter((subject) => CALLS_WITHOUT_RIGHT.includes(subject))).toEqual([]);
});

describe.skipIf(process.env.LEGION_E2E !== "1")(
  `session mail over three NATS servers, with the rights of ${COMMITS.rights} and the stream of ${COMMITS.stream}`,
  () => {
    const directory = useNatsServerDirectory();
    let cluster: NatsCluster;
    let hub: SessionHub;

    beforeAll(() => {
      cluster = new NatsCluster(directory, AUTHORIZATION, { hasStore: true });
    });

    afterAll(() => cluster.stop());

    beforeEach(async () => {
      await cluster.start();
      hub = new SessionHub(cluster);
      await hub.start();
    });

    afterEach(() => hub.stop());

    function expectWhole(): void {
      expect(hub.given).toEqual(hub.stored);
      hub.expectQuiet();
    }

    test("LV1, LV10, RI1: each message once and in order, over a start, a lost server and new rights", async () => {
      const { service } = hub;
      const before = hub.session({ start: { changes: [follow("a", TOPIC)] } });
      await before.ready;
      await before.close();
      hub.store(WAITING);

      hub.latePage();
      const mail = hub.session({ process: "process-2", start: hub.saved(before) });
      await until("the first messages", () => hub.given.length >= 60);
      hub.store(20);
      await hub.allConfirmed();
      const [, second] = hub.callers;
      expectBegins(
        ["list", "mail"],
        service.service.asked.filter((call) => call.connection === second)
      );
      const { live, reads } = mail.status();
      for (let i = 0; i < 3; i += 1) {
        hub.store(1);
        await hub.allConfirmed();
      }
      expect(mail.status()).toMatchObject({ live: live + 3, reads });

      service.service.plan("receipt", { request: "lost" });
      const beforeLost = service.service.asked.length;
      hub.store(1);
      await until("the receipt that is not taken", () => service.calls("receipt", beforeLost)[0]);
      hub.isHolding = () => true;
      hub.store(2);
      await until("two open copies", () => hub.open.size === 2);
      const connection = hub.sessions.at(-1);
      const stopped = connection?.getServer();
      hub.latePage();
      const beforeLoss = service.service.asked.length;
      const answered = hub.onLoss(() => {
        expect(mail.sendFrame(FRAME)).toBe(false);
        hub.answerAll();
      });
      await cluster.stopServer(0);
      await answered;
      hub.store(2);
      await hub.allConfirmed();
      expect(connection?.getServer()).not.toBe(stopped);
      expectBegins(["mail"], service.service.asked.slice(beforeLoss));
      await cluster.start();

      hub.isHolding = () => true;
      hub.store(1);
      await until("an open copy", () => hub.open.size === 1);
      hub.latePage();
      service.holdFanout(true);
      hub.store(1);
      hub.signInWith(LATER);
      hub.answerAll();
      const underLater = () =>
        service.service.asked.filter((call) => call.connection === hub.callers[2]);
      await until(
        "the first page under the new rights",
        () => underLater().find(({ verb }) => verb === "mail")?.answers[0]
      );
      service.holdFanout(false);
      hub.store(1);
      await hub.allConfirmed();
      expectBegins(["list", "mail"], underLater());
      expect(
        service.service
          .entries(SESSION)
          .slice(-2)
          .map(({ context }) => context)
      ).toEqual([contextOf(FIRST), contextOf(LATER)]);
      hub.store(3);
      await hub.allConfirmed();

      expectWhole();
      expect(connection?.isClosed()).toBe(true);
      expect(hub.sessions).toHaveLength(3);
      expect(mail.status().page).toBeGreaterThan(0);
      expect(mail.status().number.seq).toBe(BigInt(hub.stored.length));
    });

    test("a connection that breaks as a receipt goes out: nothing is given twice", async () => {
      hub.service.service.plan("receipt", { request: "lost" });
      let isCut = false;
      const mail = hub.session({
        onConnection: (connection) => {
          if (!(connection instanceof NatsConnectionImpl))
            throw new Error("no real NATS connection");
          const publish = connection.publish.bind(connection);
          connection.publish = (subject, body, options) => {
            publish(subject, body, options);
            if (isCut || !subject.startsWith("envoy.catchup.v1.receipt.")) return;
            isCut = true;
            connection.protocol.disconnect();
          };
        },
      });
      await mail.ready;
      hub.store(HOST_CALLS_MAX + 4);
      await hub.allConfirmed();
      expect(isCut).toBe(true);
      hub.store(2);
      await hub.allConfirmed();
      expectWhole();
      expect(hub.sessions).toHaveLength(1);
    });

    test("a follow and an end of a topic stand in the list, and the host hears each answer once", async () => {
      const mail = hub.session({ start: { changes: [follow("a", TOPIC)] } });
      await mail.ready;
      mail.change([follow("b", OTHER_TOPIC)]);
      await until("the second topic", () =>
        hub.news.some(({ answered }) => answered.includes("b"))
      );
      expect(hub.service.service.list(SESSION)?.topics).toEqual([TOPIC, OTHER_TOPIC]);
      mail.change([{ id: "c", topic: TOPIC, kind: "unfollow" }]);
      await until("the end of it", () => hub.news.some(({ answered }) => answered.includes("c")));
      expect(hub.service.service.list(SESSION)?.topics).toEqual([OTHER_TOPIC]);
      expect(hub.news.flatMap(({ answered }) => answered)).toEqual(["a", "b", "c"]);
      hub.store(1);
      await hub.allConfirmed();
      expectWhole();
    });

    test("an order for the session comes at once while the host has 16 open calls", async () => {
      const mail = hub.session();
      const orders: string[] = [];
      mail.onOrder((order, reply) => {
        orders.push(`${new TextDecoder().decode(order)} at ${hub.open.size}`);
        reply?.(new TextEncoder().encode("stopped"));
      });
      await mail.ready;
      hub.isHolding = () => true;
      hub.store(HOST_CALLS_MAX + 4);
      await until("16 open calls", () => hub.open.size === HOST_CALLS_MAX);
      const view = await hub.dial(2, "operator", `_INBOX.view.${SESSION}`);
      const answer = await view.request(agentStreamControlSubject(SESSION), "stop");
      expect(answer.string()).toBe("stopped");
      expect(orders).toEqual([`stop at ${HOST_CALLS_MAX}`]);
      expect(hub.given).toHaveLength(HOST_CALLS_MAX);
      hub.answerAll();
      await hub.allConfirmed();
      expectWhole();
    });

    test("EN1: a session ends with two open calls and a receipt without an answer: the last receipt is taken, its presence has ended, and nothing follows", async () => {
      const { service } = hub;
      const mail = hub.session({ start: { changes: [follow("a", TOPIC)] } });
      await mail.ready;
      service.service.plan("receipt", { answer: "lost" });
      hub.store(1);
      await until("the receipt without an answer", () => service.calls("receipt")[0]);
      hub.isHolding = () => true;
      hub.store(2);
      await until("two open calls", () => hub.open.size === 2);
      const ended = mail.end();
      hub.answerAll();
      expect(await ended).toEqual({ handled: [] });
      expect(service.isAllConfirmed()).toBe(true);
      expect(service.service.list(SESSION)).toBeUndefined();
      await until("the connection to close", () => hub.sessions[0]?.isClosed());
      mail.change([follow("b", OTHER_TOPIC)]);
      expect(mail.sendFrame(FRAME)).toBe(false);
      await hub.operator.flush();
      await service.flush();
      const calls = service.service.asked;
      const end = calls.findIndex(isPresenceEnd);
      expect(end).toBeGreaterThan(0);
      expect(calls.slice(end).filter((call) => !isPresenceEnd(call))).toEqual([]);
      expect(hub.sessions).toHaveLength(1);
      expectWhole();
    });

    test.each([
      ["another context", { stated: LATER }, contextOf(LATER)],
      ["another session", { session: "01a2a80a-e8ad-7241-9081-1218b905fe01" }, "fe01"],
    ])(
      "the server refuses %s, and the library says so once and pauses",
      async (_, opening, name) => {
        hub.session(opening);
        const refusedBeats = () =>
          hub
            .refusals()
            .filter((line) => line.includes(`catchup.v1.heartbeat.`) && line.includes(name));
        await until("a second try", () => refusedBeats().length >= 2);
        const [first = 0, again = 0] = refusedBeats().map((line) =>
          Date.parse(`${line.match(/\d{4}\/\d\d\/\d\d \d\d:\d\d:\d\d\.\d{3}/)?.[0]}Z`)
        );
        expect(again - first).toBeGreaterThanOrEqual(1_000);
        const [said, refused] = await until("a word for each refused subject", () => {
          const subjects = hub
            .refusals()
            .map((line) => line.match(/(Publish|Subscription).*"([^"]+)"/)?.[0]);
          const words = hub.logged.filter((line) =>
            line.includes("the server refused a permission")
          );
          const counts = [words.length, new Set(subjects).size] as const;
          return counts[0] >= counts[1] ? counts : undefined;
        });
        expect(said).toBe(refused);
        expect(hub.given).toEqual([]);
        expect(hub.service.service.asked).toEqual([]);
        expect(hub.sessions).toHaveLength(1);
      }
    );

    test("role mail and session mail share one connection, and neither disturbs the other", async () => {
      const roles = new StandInRoleService({
        calls: await hub.dial(1, "roles"),
        pushes: await hub.dial(2, "role-storage"),
        heartbeats: withoutPublish(await hub.dial(2, "reads")),
      });
      const mail = hub.session();
      mail.want(REVIEWER);
      await mail.ready;
      const role: string[] = [];
      for (let i = 1; i <= 5; i += 1) {
        role.push(`role ${i}`);
        roles.store(`role ${i}`);
        hub.store(1);
      }
      await hub.allConfirmed();
      await until("each receipt of the role", () => roles.waiting() === 0);
      expect(hub.given.filter((text) => text.startsWith("role"))).toEqual(role);
      expect(hub.given.filter((text) => !text.startsWith("role"))).toEqual(hub.stored);
      expect(await mail.holder(TESTER)).not.toBe("not-known");
      expect(await mail.release(REVIEWER, "release")).toBe("taken");
      expect(roles.faults).toEqual([]);
      hub.expectQuiet();
      expect(hub.sessions).toHaveLength(1);
    });
  }
);
