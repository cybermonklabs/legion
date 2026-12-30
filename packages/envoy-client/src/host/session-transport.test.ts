import { describe, expect, test } from "bun:test";
import { ENVOY_PRESENCE_PROTOCOL } from "@legion/contracts/envoy-native";
import { rightsTo } from "../../test/native/hub-bench";
import { type MemoryConnection, MemoryHub } from "../../test/native/memory-nats";
import { NATIVE_CAPABLE, pathToken } from "../../test/native/path-token";
import type { RoleName, SessionGiven, TopicChange } from "../native/host";
import type { RoleHolder } from "../native/role-mail";
import type { SessionMail, SessionMailOpening } from "../native/session-mail";
import type { NatsToken } from "../nats-credential";
import type { RecordRuntime } from "./record-runtime";
import type { NativeSessionPayload } from "./records-native";
import { T0 } from "./records-test-fixtures";
import {
  list,
  message,
  type NewRecord,
  news,
  type Process,
  SESSION,
  World,
} from "./session-mail-host-test-fixtures";
import { movingWords, roleWords, silentWords } from "./session-mail-words";
import {
  openSessionTransport,
  type RelayStart,
  type SessionTransport,
  type SessionTransportSetup,
} from "./session-transport";
import type { TokenPathRequest } from "./transport-path";

const ROLE = { role: "deployer", project: "project-a" };
const HOLDER = "other-c";

const follows = (...topics: readonly string[]): NewRecord => ({
  kind: "follow-change",
  payload: { operation: "replace", topics },
});
const named = (payload: NativeSessionPayload): NewRecord => ({ kind: "native-session", payload });

class StandInLibrary implements SessionMail {
  readonly options: SessionMailOpening;
  readonly changes: TopicChange[] = [];
  readonly #desk: Desk;
  readonly #life = new AbortController();

  constructor(options: SessionMailOpening, desk: Desk) {
    this.options = options;
    this.#desk = desk;
    void this.signIn();
  }

  async signIn(): Promise<void> {
    await this.options.signIn(this.#life.signal).catch(() => undefined);
  }

  change(changes: readonly TopicChange[]): void {
    this.changes.push(...changes);
  }

  status() {
    return { nothingMissingAt: new Map<string, number>() };
  }

  sendFrame(): boolean {
    return true;
  }

  onOrder(): void {}

  want(role: RoleName, previous?: string): void {
    this.#desk.steps.push(`want ${role.role} after ${previous}`);
  }

  take(role: RoleName, seen?: bigint): void {
    const { host } = this.options;
    this.#desk.steps.push(`take ${role.role} at ${seen}`);
    if (this.#desk.holder === HOLDER && seen !== this.#desk.epoch) {
      host.tell(role, { kind: "lost", holder: HOLDER });
      return;
    }
    this.#desk.holder = SESSION;
    host.tell(role, { kind: "held" });
  }

  release(): Promise<"taken"> {
    return Promise.resolve("taken");
  }

  holder(): Promise<RoleHolder> {
    return Promise.resolve(this.#desk.saysHolder());
  }

  async close(): Promise<void> {
    this.#desk.steps.push("the library stops");
    await this.#desk.beforeStopped(this);
    this.#life.abort();
    this.#desk.steps.push("the library has stopped");
  }

  async end(withinMs?: number) {
    this.#desk.steps.push(`the session ends within ${withinMs}`);
    return this.#desk.end();
  }
}

class Desk {
  readonly world: World;
  readonly process: Process;
  readonly runtime: RecordRuntime;
  readonly hub: MemoryHub;
  readonly steps: string[] = [];
  readonly libraries: StandInLibrary[] = [];
  readonly requests: TokenPathRequest[] = [];
  readonly connections: MemoryConnection[] = [];
  readonly transport: SessionTransport;
  relay: RelayStart | undefined;
  path = "native";
  holder = HOLDER;
  readonly epoch = 7n;
  saysHolder: () => RoleHolder = () => ({
    result: "lease",
    holder: {
      session: HOLDER,
      client_instance_id: "process-c",
      holder_state: "live",
      last_seen: T0,
      handed_back: false,
    },
    holder_epoch: this.epoch,
  });
  beforeStopped: (library: StandInLibrary) => Promise<void> = async () => undefined;
  end = async () => ({ handled: ["m-9"] });
  #held: NatsToken | undefined;
  #tokens = 0;

  constructor(world: World, setup: Partial<SessionTransportSetup> = {}) {
    this.world = world;
    this.process = world.launch();
    this.runtime = world.relayRecords();
    this.hub = new MemoryHub(world.timeline);
    const { library: _, ...capabilities } = NATIVE_CAPABLE;
    this.transport = openSessionTransport({
      sessionId: SESSION,
      process: "process-1",
      capabilities,
      deliveryModes: { kind: "known", takes: [] },
      harness: this.process.harness,
      told: new Set(),
      clock: world.timeline,
      log: (_level, text) => world.logged.push(text),
      view: () => this.runtime.view(),
      mail: async () => this.process.setup(),
      openSessionMail: (options) => {
        this.steps.push("the library starts");
        const library = new StandInLibrary(options, this);
        this.libraries.push(library);
        return library;
      },
      broker: (request) => {
        this.requests.push(request);
        return {
          trade: async () => this.#trade(),
          held: () => this.#held,
          drop: () => {
            this.#held = undefined;
          },
          admitted: () => undefined,
        };
      },
      signIn: (tokens) => async () => {
        await tokens?.trade();
        const connection = this.hub.connect();
        this.connections.push(connection);
        return { connection, rights: rightsTo("ACME"), current: () => true };
      },
      presence: (takes) => ({
        protocol: ENVOY_PRESENCE_PROTOCOL,
        session_id: SESSION,
        client_instance_id: "process-1",
        instance_missing: false,
        plugin: "test",
        plugin_version: "1.0.0",
        machine_id: "machine",
        host: "host",
        dir: "/",
        title: "a session",
        capabilities: [...takes],
      }),
      startRelay: async (given) => {
        this.steps.push("the relay starts");
        this.relay = given;
        given.connection(true);
        return {
          close: async () => {
            this.steps.push("the relay stops");
          },
          sendFrame: () => true,
          onOrder: () => undefined,
        };
      },
      ...setup,
    });
  }

  get library(): StandInLibrary {
    const library = this.libraries.at(-1);
    if (library === undefined) throw new Error("no library runs");
    return library;
  }

  async start(): Promise<void> {
    void this.transport.start();
    await this.world.settle();
  }

  async moveTo(path: "native" | "legacy"): Promise<void> {
    const from = this.path;
    this.path = path;
    this.#held = undefined;
    if (from === "native") void this.library.signIn();
    else void this.relay?.tokens?.trade().catch(() => undefined);
    await this.world.settle();
  }

  #trade(): NatsToken {
    this.#tokens += 1;
    this.#held = pathToken(`token-${this.#tokens}`, this.path);
    return this.#held;
  }
}

describe("one owner of a session's transport", () => {
  test("the next transport starts only once the one before has stopped, both ways", async () => {
    const desk = new Desk(new World());
    await desk.start();
    const stopped = Promise.withResolvers<void>();
    desk.beforeStopped = () => stopped.promise;
    await desk.moveTo("legacy");
    expect(desk.steps).toEqual(["the library starts", "the library stops"]);
    expect(desk.transport.native()).toBeUndefined();
    stopped.resolve();
    await desk.world.settle();
    await desk.moveTo("native");
    expect(desk.steps).toEqual([
      "the library starts",
      "the library stops",
      "the library has stopped",
      "the relay starts",
      "the relay stops",
      "the library starts",
    ]);
    expect(desk.transport.status()).toEqual({ kind: "connected", path: "native" });
    await desk.transport.close();
  });

  test("the library's last receipts still have their host while it stops", async () => {
    const world = new World();
    const desk = new Desk(world);
    await desk.start();
    let word: unknown;
    desk.beforeStopped = async ({ options }) => {
      await options.host.give({
        ...message("m-1", "hello"),
        answer: (given) => {
          word = given;
        },
      } as SessionGiven);
    };
    await desk.transport.close();
    expect([word, world.read]).toEqual(["handled", ["hello"]]);
  });

  test("a close that comes while the records are silent opens no mail", async () => {
    const world = new World();
    const desk = new Desk(world);
    const opening = Promise.withResolvers<void>();
    const setup = desk.process.setup.bind(desk.process);
    desk.process.setup = () => {
      world.store.setOutage("read");
      opening.resolve();
      return setup();
    };
    const started = desk.transport.start();
    await opening.promise;
    await world.settle();
    void desk.transport.close().then(() => desk.steps.push("the transport is closed"));
    await world.settle();
    expect(desk.steps).toEqual(["the transport is closed"]);
    await started;
    world.store.setOutage();
    await world.pass(1_000);
    expect(desk.steps).toEqual(["the transport is closed"]);
  });

  test("a library that does not start leaves no open mail behind", async () => {
    const world = new World();
    const hosts: SessionMailOpening["host"][] = [];
    const desk = new Desk(world, {
      openSessionMail: ({ host }) => {
        hosts.push(host);
        throw new Error("no such session");
      },
    });
    await desk.start();
    let word: unknown;
    await hosts[0]?.give({
      ...message("m-1", "hello"),
      answer: (given) => {
        word = given;
      },
    } as SessionGiven);
    expect([word, world.read]).toEqual(["not-now", []]);
    await desk.transport.close();
  });

  test("the library starts once the delivery modes are known, and its presence names them", async () => {
    const desk = new Desk(new World(), { deliveryModes: { kind: "pending" } });
    await desk.start();
    expect(desk.steps).toEqual([]);
    void desk.transport.setDeliveryModes({ kind: "known", takes: ["aside"] });
    await desk.world.settle();
    expect(desk.steps).toEqual(["the library starts"]);
    expect(desk.library.options.presence().capabilities).toEqual(["aside"]);
    void desk.transport.setDeliveryModes({ kind: "known", takes: ["aside", "steer"] });
    await desk.world.settle();
    expect(desk.steps).toEqual(["the library starts"]);
    expect(desk.library.options.presence().capabilities).toEqual(["aside", "steer"]);
    await desk.transport.close();
  });

  test("the connection of the newest sign-in alone says whether the session stands", async () => {
    const desk = new Desk(new World());
    await desk.start();
    const { status } = desk.transport;
    desk.connections[0]?.break();
    await desk.world.settle();
    expect(status().kind).toBe("connecting");
    desk.connections[0]?.comeBack();
    await desk.world.settle();
    expect(status().kind).toBe("connected");
    await desk.library.signIn();
    await desk.connections[0]?.close();
    await desk.world.settle();
    expect(status().kind).toBe("connected");
    await desk.connections[1]?.close();
    await desk.world.settle();
    expect(status().kind).toBe("connecting");
    await desk.transport.close();
  });

  test("a silence that the library told ends with the relay's connection", async () => {
    const world = new World();
    const desk = new Desk(world);
    await desk.start();
    desk.library.options.host.tellSession({ kind: "presence-silent", since: T0 });
    await desk.moveTo("legacy");
    expect(world.read).toEqual([silentWords(T0), movingWords()]);
    await desk.transport.close();
  });
});

describe("a session that another one replaces", () => {
  const open = async (world = new World()) => {
    const desk = new Desk(world);
    await desk.start();
    return desk;
  };

  test("the new session's record names it before it ends, and the new one gets what it handled", async () => {
    const desk = await open();
    const saved = Promise.withResolvers<void>();
    let names: NativeSessionPayload = {};
    const handled = desk.transport.replacedBy((payload) => {
      names = payload;
      return saved.promise;
    });
    await desk.world.settle();
    expect(names.replaces).toMatchObject([{ session: SESSION, path: "native" }]);
    expect(desk.steps).toEqual(["the library starts"]);
    saved.resolve();
    expect(await handled).toEqual(["m-9"]);
    expect(desk.steps).toEqual(["the library starts", "the session ends within 5000"]);
    expect(desk.transport.status()).toEqual({ kind: "closed" });
  });

  test("an end that Envoy did not take is not sent again, and the next start names the session", async () => {
    const desk = await open();
    desk.end = () => Promise.reject(new Error("no answer"));
    let names: NativeSessionPayload = {};
    const handled = await desk.transport.replacedBy(async (payload) => {
      names = payload;
    });
    expect(handled).toEqual([]);
    expect(desk.steps.filter((step) => step.startsWith("the session ends"))).toHaveLength(1);

    const next = await open(new World(named(names)));
    expect(next.requests).toEqual([{ paths: ["legacy", "native"], replaces: [SESSION] }]);
    expect(next.library.options.start.replaced).toEqual([{ session: SESSION }]);
    await next.transport.close();
  });

  test("on the relay it has no end at Envoy, and its record says on which path it was", async () => {
    const world = new World();
    const desk = new Desk(world);
    desk.path = "legacy";
    await desk.start();
    let names: NativeSessionPayload = {};
    const handled = await desk.transport.replacedBy(async (payload) => {
      names = payload;
    });
    expect(handled).toEqual([]);
    expect(names.replaces).toMatchObject([{ session: SESSION, path: "relay" }]);
    expect(desk.steps).toEqual(["the relay starts", "the relay stops"]);
  });

  test("a replaced session that Envoy has answered for is not named in the token request", async () => {
    const desk = await open(
      new World(
        named({
          replaces: [
            { session: "old-a", path: "native", answer: { answer: "taken" } },
            { session: "old-b", path: "native" },
          ],
        })
      )
    );
    expect(desk.requests).toEqual([{ paths: ["legacy", "native"], replaces: ["old-b"] }]);
    await desk.transport.close();
  });
});

test("a role that the library lost without a name is claimed again, and not by force", async () => {
  const desk = new Desk(new World());
  await desk.start();
  const { host } = desk.library.options;
  host.tell(ROLE, { kind: "held" });
  host.tell(ROLE, { kind: "lost" });
  expect(desk.steps).toEqual(["the library starts", "want deployer after undefined"]);
  await desk.transport.close();
  await desk.world.pass(120_000);
  host.tell(ROLE, { kind: "held" });
  host.tell(ROLE, { kind: "lost" });
  expect(desk.steps.filter((step) => step.startsWith("want"))).toHaveLength(1);
});

describe("a role that is taken by force", () => {
  test("moves from a session at work with the epoch that its lease names", async () => {
    const world = new World();
    const desk = new Desk(world);
    await desk.start();
    await desk.transport.native()?.takeRole(ROLE);
    await world.settle();
    expect([desk.holder, world.read]).toEqual([SESSION, []]);
    await desk.transport.close();
  });

  test("stays where it is without one, and the agent reads who has it", async () => {
    const world = new World();
    const desk = new Desk(world);
    desk.saysHolder = () => "not-known";
    await desk.start();
    await desk.transport.native()?.takeRole(ROLE);
    await world.settle();
    expect(desk.holder).toBe(HOLDER);
    expect(world.read).toEqual([roleWords(ROLE, { kind: "lost", holder: HOLDER })]);
    await desk.transport.close();
  });
});

describe("one list of topics for both paths", () => {
  test.each([
    ["in one program", false],
    ["with a stop at both moves", true],
  ] as const)(
    "a topic followed on native and ended on the relay stays ended, %s",
    async (_how, isStoppedBetween) => {
      const world = new World(follows());
      let desk = new Desk(world);
      const move = async (path: "native" | "legacy"): Promise<void> => {
        if (!isStoppedBetween) return desk.moveTo(path);
        await desk.transport.close();
        desk = new Desk(world);
        desk.path = path;
        await desk.start();
      };
      await desk.start();
      await desk.transport.native()?.change([{ topic: "one", kind: "follow" }]);
      const answered = desk.library.changes.map(({ id }) => id);
      await desk.library.options.host.save(news({ answered, list: list("one") }));

      await move("legacy");
      await desk.runtime.saveFollows({ topics: ["four"], unfollowed: ["one"] });
      await desk.runtime.followsAnswered(["one", "four"]);

      await move("native");
      expect(desk.library.options.start.changes).toEqual([]);
      expect(await desk.library.options.host.wholeList()).toMatchObject([
        { topic: "four", kind: "follow" },
      ]);
      await desk.transport.close();
    }
  );
});
