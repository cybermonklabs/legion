import { afterEach, describe, expect, jest, spyOn, test } from "bun:test";
import { PATH_ASK_EVERY_MS } from "@legion/cipher-client/token-client";
import { ENVOY_PRESENCE_PROTOCOL } from "@legion/contracts/envoy-native";
import { rightsTo } from "../../test/native/hub-bench";
import { type MemoryConnection, MemoryHub } from "../../test/native/memory-nats";
import { NATIVE_CAPABLE, PATH_SERVERS, pathToken } from "../../test/native/path-token";
import { StandInLibrary } from "../../test/native/stand-in-library";
import { messageFor } from "../errors";
import type { HostWord, RoleName } from "../native/host";
import type { RoleHolder } from "../native/mail-options";
import type { NatsToken } from "../nats-credential";
import { encodeProjectRecord } from "../project-record";
import { createNativeRegistry, type NativeRegistry } from "./native-registry";
import type { RecordRuntime } from "./record-runtime";
import type { Binding } from "./records";
import { movedDebt, type NativeSessionPayload, PATH_LOSS, replacedChain } from "./records-native";
import { BINDING, T0 } from "./records-test-fixtures";
import type { SessionGiven, SessionMailOpening } from "./session-mail";
import {
  list,
  message,
  NEXT,
  type NewRecord,
  NextWorld,
  news,
  POST,
  PROTO,
  type Process,
  ProtoWorld,
  personsMessage,
  REMOVED,
  RemovalAgent,
  removalMessage,
  roleCopy,
  SESSION,
  World,
} from "./session-mail-host-test-fixtures";
import {
  COMMAND_NOT_RUN,
  claimedAgainWords,
  HANDLED_ELSEWHERE,
  movingWords,
  roleWords,
  silentWords,
  statusWords,
} from "./session-mail-words";
import {
  openSessionTransport,
  type RelayStart,
  type Replacement,
  type SessionTransport,
  type SessionTransportSetup,
} from "./session-transport";
import type { TokenPathRequest } from "./transport-path";

const ROLE = { role: "deployer", project: "project-a" };
const REVIEWER = { role: "reviewer", project: "project-a" };
const HOLDER = "other-c";

const follows = (...topics: readonly string[]): NewRecord => ({
  kind: "follow-change",
  payload: { operation: "replace", topics },
});
const named = (payload: NativeSessionPayload): NewRecord => ({ kind: "native-session", payload });

afterEach(() => jest.useRealTimers());

class DeskLibrary extends StandInLibrary {
  readonly #desk: Desk;

  constructor(options: SessionMailOpening, desk: Desk) {
    super(options);
    this.#desk = desk;
  }

  override async signIn(): Promise<void> {
    await this.options.signIn(this.life.signal, "session-mail").catch(() => undefined);
  }

  override want(role: RoleName, previous?: string): void {
    this.#desk.steps.push(`want ${role.role} after ${previous}`);
  }

  override take(role: RoleName, seen?: bigint): void {
    const { host } = this.options;
    this.#desk.steps.push(`take ${role.role} at ${seen}`);
    if (this.#desk.holder === HOLDER && seen !== this.#desk.epoch) {
      host.tell(role, { kind: "lost", holder: HOLDER });
      return;
    }
    this.#desk.holder = SESSION;
    host.tell(role, { kind: "held" });
  }

  override async holder(): Promise<RoleHolder> {
    return this.#desk.saysHolder();
  }

  override async close(): Promise<void> {
    this.#desk.steps.push("the library stops");
    await this.#desk.beforeStopped(this);
    this.life.abort();
    this.#desk.steps.push("the library has stopped");
  }

  override async end(withinMs?: number, why?: "replaced") {
    this.#desk.steps.push(`the session ends within ${withinMs}`);
    this.#desk.ends.push(why);
    return this.#desk.end();
  }
}

class Desk {
  readonly world: World;
  readonly process: Process;
  readonly runtime: RecordRuntime;
  readonly hub: MemoryHub;
  readonly steps: string[];
  readonly libraries: DeskLibrary[] = [];
  readonly requests: TokenPathRequest[] = [];
  readonly askedFor: string[] = [];
  readonly connections: MemoryConnection[] = [];
  readonly needs: unknown[] = [];
  readonly ends: unknown[] = [];
  readonly agent = new RemovalAgent(...REMOVED.topics, REMOVED.team);
  readonly transport: SessionTransport;
  relay: RelayStart | undefined;
  path = "native";
  place: number | null = null;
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
  beforeStopped: (library: DeskLibrary) => Promise<void> = async () => undefined;
  end = async () => ({ handled: ["m-9"] });
  #held: NatsToken | undefined;
  #tokens = 0;

  constructor(world: World, setup: Partial<SessionTransportSetup> = {}, steps: string[] = []) {
    this.world = world;
    this.steps = steps;
    this.process = world.launch();
    this.runtime = world.relayRecords();
    this.hub = new MemoryHub(world.timeline);
    const { library: _, ...capabilities } = NATIVE_CAPABLE;
    this.transport = openSessionTransport({
      sessionId: world.binding.sessionId,
      process: "process-1",
      capabilities,
      servers: PATH_SERVERS,
      deliveryModes: { kind: "known", takes: [] },
      harness: this.process.harness,
      told: new Set(),
      clock: world.timeline,
      clockOffset: () => undefined,
      log: (_level, text) => world.logged.push(text),
      view: () => this.runtime.view(),
      save: async (payload) => world.seed(named(payload)),
      mail: async () => this.process.setup(),
      removals: this.agent.removals,
      openSessionMail: (options) => {
        this.steps.push("the library starts");
        const library = new DeskLibrary(options, this);
        this.libraries.push(library);
        return library;
      },
      broker: (request, session) => {
        this.requests.push(request);
        this.askedFor.push(session);
        return {
          trade: async () => this.#trade(),
          held: () => this.#held,
          drop: () => {
            this.#held = undefined;
          },
          admitted: () => undefined,
        };
      },
      signIn: (tokens) => async (_signal, need) => {
        this.needs.push(need);
        await tokens?.trade();
        const connection = this.hub.connect();
        this.connections.push(connection);
        return { connection, rights: rightsTo("ACME"), current: () => true };
      },
      presence: (takes) => ({
        protocol: ENVOY_PRESENCE_PROTOCOL,
        session_id: world.binding.sessionId,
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
      opened: () => undefined,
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

  get library(): DeskLibrary {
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
    this.#held = pathToken(`token-${this.#tokens}`, this.path, "", this.place);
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

  test("the sign-in hears what the library needs the connection for", async () => {
    const desk = new Desk(new World());
    await desk.start();
    expect(desk.needs).toEqual(["session-mail"]);
    await desk.transport.close();
  });

  test("each opening of the library can want the session's roles again", async () => {
    const desk = new Desk(new World(), { opened: (native) => native.wantRole(ROLE) });
    await desk.start();
    await desk.moveTo("legacy");
    await desk.moveTo("native");
    expect(desk.steps.filter((step) => !step.startsWith("the relay"))).toEqual([
      "the library starts",
      "want deployer after undefined",
      "the library stops",
      "the library has stopped",
      "the library starts",
      "want deployer after undefined",
    ]);
    await desk.transport.close();
  });

  test("the plugin hears of each role whether this session holds it", async () => {
    const words: (readonly [string, boolean])[] = [];
    const desk = new Desk(new World(), {
      roleAnswered: ({ role }, isHeld) => words.push([role, isHeld]),
    });
    await desk.start();
    const { host } = desk.library.options;
    host.tell(ROLE, { kind: "held" });
    host.tell(ROLE, { kind: "lost", holder: HOLDER });
    expect(words).toEqual([
      ["deployer", true],
      ["deployer", false],
    ]);
    await desk.transport.close();
  });

  test.each([
    ["grants it", { kind: "held" }],
    ["gives it to nobody", { kind: "lost" }],
    ["does not allow it", { kind: "not-allowed" }],
  ] as const)(
    "a claim of a lost role is under way until Envoy %s, and the plugin hears nothing before",
    async (_, end) => {
      const words: boolean[] = [];
      const desk = new Desk(new World(), { roleAnswered: (_role, isHeld) => words.push(isHeld) });
      await desk.start();
      const { host } = desk.library.options;
      const underWay = () => desk.transport.native()?.claimUnderWay(ROLE);
      host.tell(ROLE, { kind: "held" });
      expect(underWay()).toBeUndefined();
      for (const notice of [{ kind: "lost" }, { kind: "pending" }] as const) {
        host.tell(ROLE, notice);
        expect(underWay()).toBe(claimedAgainWords(ROLE));
      }
      expect(words).toEqual([true]);
      host.tell(ROLE, end);
      expect(underWay()).toBeUndefined();
      expect(words).toEqual([true, end.kind === "held"]);
      await desk.transport.close();
    }
  );

  test("of a role that the plugin waits for, the agent reads only once that it may not have it", async () => {
    const world = new World();
    const words: boolean[] = [];
    const desk = new Desk(world, {
      awaitsRole: () => true,
      roleAnswered: (_role, isHeld) => words.push(isHeld),
    });
    await desk.start();
    const { host } = desk.library.options;
    for (const notice of [
      { kind: "lost", holder: HOLDER },
      { kind: "pending" },
      { kind: "lost" },
      { kind: "not-allowed" },
      { kind: "not-allowed" },
      { kind: "held" },
    ] as const) {
      host.tell(ROLE, notice);
    }
    await world.settle();
    expect(words).toEqual([false, false, false, false, true]);
    expect(world.read).toEqual([roleWords(ROLE, { kind: "not-allowed" })]);
    await desk.transport.close();
  });

  test("an order of the live view comes with its way to answer, also after a new sign-in", async () => {
    const desk = new Desk(new World());
    const answers: string[] = [];
    let answer: ((answer: Uint8Array) => boolean) | undefined;
    desk.transport.onOrder((_order, reply) => {
      answer = reply;
    });
    await desk.start();
    await desk.library.order(Uint8Array.of(1), (given) => {
      answers.push(`${desk.connections.length}: ${given[0]}`);
      return true;
    });
    await desk.library.signIn();
    expect(answer?.(Uint8Array.of(7))).toBe(true);
    expect(answers).toEqual(["2: 7"]);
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
        answer: (given: unknown) => {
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
    let isNoted = false;
    desk.process.setup = () => {
      if (!isNoted) {
        isNoted = true;
        return setup();
      }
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
      answer: (given: unknown) => {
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

  test("the session is ready once the library says so, and not by a list that it saves", async () => {
    const desk = new Desk(new World());
    await desk.start();
    let isReady = false;
    void desk.transport.native()?.ready.then(() => {
      isReady = true;
    });
    await desk.library.options.host.save(news({ list: list("alerts") }));
    await desk.world.settle();
    expect(isReady).toBe(false);
    desk.library.listStored();
    await desk.world.settle();
    expect(isReady).toBe(true);
    await desk.transport.close();
  });

  test("whoever waits for the session to be ready stops waiting at its end", async () => {
    const desk = new Desk(new World());
    await desk.start();
    const ended = desk.transport.native()?.ready.then(
      () => "ready",
      (error: unknown) => messageFor(error)
    );
    await desk.transport.close();
    expect(await ended).toBe("this session has left Envoy's native path");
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

  test.each([
    { killed: "after the end is saved", isSaved: true },
    { killed: "between the line of the end and its save", isSaved: false },
  ])(
    "each silence that a killed program told has its end once, also where the next one is killed $killed",
    async ({ isSaved }) => {
      const world = new World();
      const told: string[] = [];
      for (const since of [T0, T0 + 60_000]) {
        const killed = new Desk(world);
        await killed.start();
        killed.library.options.host.tellSession({ kind: "presence-silent", since });
        await world.settle();
        told.push(silentWords(since), movingWords());
        for (const saves of [isSaved, true, true]) {
          const never = (): Promise<void> => new Promise(() => undefined);
          const desk = new Desk(world, saves ? {} : { save: never });
          await desk.start();
          await world.pass(150_000);
          expect(world.read).toEqual(told);
          await desk.transport.close();
        }
      }
    }
  );

  test.each([
    { killed: "before its line stands", isRead: false },
    { killed: "once its line stands", isRead: true },
  ])(
    "a refusal is read once where the program that saved it is killed $killed",
    async ({ isRead }) => {
      const refusal = { kind: "presence-refused", code: "too_old" } as const;
      const line = statusWords(refusal);
      const world = new World();
      const killed = new Desk(world);
      await killed.start();
      world.isBusy = !isRead;
      killed.library.options.host.tellSession(refusal);
      await world.settle();
      expect(world.read).toEqual(isRead ? [line] : []);
      const desk = new Desk(world);
      world.isBusy = false;
      await desk.start();
      desk.library.options.host.tellSession(refusal);
      await world.settle();
      expect(world.read).toEqual([line]);
      desk.library.options.host.tellSession({ kind: "mail-answers" });
      await world.settle();
      expect(world.read).toEqual([line, movingWords()]);
      await desk.transport.close();
    }
  );
});

describe("a session that another one replaces", () => {
  const open = async (world = new World()) => {
    const desk = new Desk(world);
    await desk.start();
    return desk;
  };

  const replace = async (
    old: Desk,
    {
      save,
      servers,
      view,
      ...replaces
    }: Partial<Replacement & Pick<SessionTransportSetup, "save" | "servers" | "view">> = {},
    path = "native",
    world: World = new NextWorld()
  ): Promise<Desk> => {
    for (const [session, before] of old.world.earlier) world.earlier.set(session, before);
    world.earlier.set(old.world.binding.sessionId, old.world);
    const setup = {
      replaces: { session: old.transport, roles: [], ...replaces },
      ...(save === undefined ? {} : { save }),
      ...(servers === undefined ? {} : { servers }),
      ...(view === undefined ? {} : { view }),
    };
    const next = new Desk(world, setup, old.steps);
    next.path = path;
    await next.start();
    return next;
  };
  const giveRole = async ({ library, world }: Desk, id: string): Promise<unknown> => {
    let word: unknown;
    const answer = (given: unknown): void => {
      word = given;
    };
    void library.options.host.give({ ...roleCopy(message(id)), role: ROLE, answer });
    await world.settle();
    return word;
  };

  const giveOwn = async ({ library, world }: Desk, item: object): Promise<unknown> => {
    let word: unknown;
    const answer = (given: unknown): void => {
      word = given;
    };
    void library.options.host.give({ ...item, answer } as SessionGiven);
    await world.settle();
    return word;
  };

  test("the new session's record names it before it ends, and the new one gets what it handled", async () => {
    const desk = await open();
    const saved = Promise.withResolvers<void>();
    let names: NativeSessionPayload = {};
    const next = await replace(desk, {
      save: (payload) => {
        names = payload;
        return saved.promise;
      },
    });
    expect(names.replaces).toMatchObject([{ session: SESSION, path: "native" }]);
    expect(desk.steps).toEqual(["the library starts"]);
    saved.resolve();
    await next.world.settle();
    expect(await next.library.options.start.handledBefore).toEqual(["m-9"]);
    expect(desk.steps).toEqual([
      "the library starts",
      "the library starts",
      "the session ends within 5000",
    ]);
    expect(desk.ends).toEqual(["replaced"]);
    expect(desk.transport.status()).toEqual({ kind: "closed" });
    await next.transport.close();
  });

  test("its role stands at the new session before it ends", async () => {
    const desk = await open();
    const next = await replace(desk, { roles: [ROLE] });
    const claimed = [
      "the library starts",
      "the library starts",
      `want ${ROLE.role} after ${SESSION}`,
    ];
    expect(desk.steps).toEqual(claimed);
    const { host } = next.library.options;
    host.tell({ ...ROLE, role: "another" }, { kind: "held" });
    host.tell(ROLE, { kind: "silent", since: T0 });
    await next.world.settle();
    expect(desk.steps).toEqual(claimed);
    host.tell(ROLE, { kind: "held" });
    await next.world.settle();
    expect(desk.steps).toEqual([...claimed, "the session ends within 5000"]);

    await next.moveTo("legacy");
    await next.moveTo("native");
    expect(desk.steps.filter((step) => step.startsWith("want"))).toHaveLength(1);
    await next.transport.close();
  });

  const ENDS = "the session ends within 5000";
  const starts = ({ steps }: Desk): number =>
    steps.filter((step) => step === "the library starts").length;

  test("each of its roles has a word at the new session before it ends", async () => {
    const desk = await open();
    const next = await replace(desk, { roles: [ROLE, REVIEWER] });
    expect(desk.steps.slice(2)).toEqual([
      `want ${ROLE.role} after ${SESSION}`,
      `want ${REVIEWER.role} after ${SESSION}`,
    ]);
    const { host } = next.library.options;
    host.tell(ROLE, { kind: "held" });
    await next.world.settle();
    expect(desk.steps).not.toContain(ENDS);
    host.tell(REVIEWER, { kind: "lost", holder: HOLDER });
    await next.world.settle();
    expect(desk.steps).toContain(ENDS);
    expect(next.world.read).toEqual([roleWords(REVIEWER, { kind: "lost", holder: HOLDER })]);
    await next.transport.close();
  });

  test("a role that an earlier session of the program still has is claimed from that one, once", async () => {
    const first = await open();
    const second = await replace(first);
    const third = await replace(second, { roles: [ROLE] }, "native", new ProtoWorld());
    const { host } = third.library.options;
    const claims = () => first.steps.filter((step) => step.startsWith("want"));
    const ends = () => first.steps.filter((step) => step === ENDS).length;
    expect([claims(), ends()]).toEqual([[`want ${ROLE.role} after ${NEXT}`], 1]);

    host.tell(ROLE, { kind: "lost", holder: SESSION });
    await third.world.settle();
    expect(claims()).toEqual([
      `want ${ROLE.role} after ${NEXT}`,
      `want ${ROLE.role} after ${SESSION}`,
    ]);
    expect([ends(), third.world.read]).toEqual([1, []]);

    host.tell(ROLE, { kind: "lost", holder: SESSION });
    await third.world.settle();
    expect([claims().length, ends()]).toEqual([2, 2]);
    expect(third.world.read).toEqual([roleWords(ROLE, { kind: "lost", holder: SESSION })]);
    await third.transport.close();
  });

  test("a lost role is still being claimed where Envoy names an earlier session of the program", async () => {
    const first = await open();
    const next = await replace(first);
    const { host } = next.library.options;
    host.tell(ROLE, { kind: "held" });
    for (const notice of [{ kind: "lost" }, { kind: "lost", holder: SESSION }] as const) {
      host.tell(ROLE, notice);
      expect(next.transport.native()?.claimUnderWay(ROLE)).toBe(claimedAgainWords(ROLE));
    }
    expect(first.steps.filter((step) => step.startsWith("want"))).toEqual([
      `want ${ROLE.role} after undefined`,
      `want ${ROLE.role} after ${SESSION}`,
    ]);
    await next.transport.close();
  });

  test("it ends only after its host has answered for what its agent is being shown", async () => {
    const desk = await open();
    const saving = Promise.withResolvers<void>();
    desk.world.slow.set("m-1", saving.promise);
    let word: unknown;
    void desk.library.options.host.give({
      ...message("m-1"),
      answer: (given: unknown) => {
        word = given;
      },
    } as SessionGiven);
    await desk.world.settle();
    const next = await replace(desk);
    expect([word, desk.steps.includes(ENDS)]).toEqual([undefined, false]);
    saving.resolve();
    await desk.world.settle();
    await next.world.settle();
    expect([word, desk.steps.includes(ENDS)]).toEqual(["handled", true]);
    await next.transport.close();
  });

  test.each([
    ["once that move is over", 0],
    ["after ten seconds where that move does not end", 10_000],
  ])("a further replacement opens %s", async (_when, waitsMs) => {
    const first = await open();
    const ended = Promise.withResolvers<{ handled: string[] }>();
    first.end = () => ended.promise;
    const second = await replace(first);
    const third = await replace(second, {}, "native", new ProtoWorld());
    expect(starts(third)).toBe(2);
    if (waitsMs === 0) ended.resolve({ handled: [] });
    else {
      await third.world.pass(waitsMs - 1);
      expect(starts(third)).toBe(2);
    }
    await third.world.pass(1);
    expect(starts(third)).toBe(3);
    expect(third.library.options.session).toBe(PROTO);
    ended.resolve({ handled: [] });
    await third.transport.close();
  });

  test("what a session showed after it was opened again does not show in the one that replaces it", async () => {
    const first = await open();
    await (await replace(first)).transport.close();
    await first.world.pass(3_600_000);
    const again = await open(first.world);
    const seen = message("m-1", "hello", { mail: { first_at: first.world.timeline.now() } });
    expect(await giveOwn(again, seen)).toBe("handled");
    const world = new ProtoWorld();
    await world.pass(3_600_000);
    const next = await replace(again, {}, "native", world);
    expect([await giveOwn(next, seen), world.read]).toEqual(["handled-before", []]);
    await next.transport.close();
  });

  test("a new session whose library does not open holds its end back for five seconds", async () => {
    jest.useFakeTimers();
    const desk = await open();
    const next = await replace(desk, { roles: [ROLE] }, "no path");
    await next.world.pass(4_999);
    expect([starts(desk), desk.steps.includes(ENDS)]).toEqual([1, false]);
    await next.world.pass(1);
    expect(desk.steps).toContain(ENDS);
    await next.moveTo("native");
    jest.advanceTimersByTime(PATH_ASK_EVERY_MS);
    await next.world.settle();
    expect(desk.steps.at(-1)).toBe(`want ${ROLE.role} after ${SESSION}`);
    await next.transport.close();
  });

  const namesOf = (desk: Desk): readonly string[] =>
    (desk.library.options.start.replaced ?? []).map(({ session }) => session);
  const worldOf = (sessionId: string): World => {
    class OtherWorld extends World {
      override get binding(): Binding {
        return { ...BINDING, sessionId };
      }
    }
    return new OtherWorld();
  };

  test.each([
    { between: "one session", names: ["between-a"], isSaved: true },
    { between: "two sessions", names: ["between-a", "between-b"], isSaved: true },
    { between: "a session, not saved yet,", names: ["between-a"], isSaved: false },
  ])(
    "a role goes from its holder to the last session over $between that never opened",
    async (row) => {
      jest.useFakeTimers();
      const first = await open();
      const save = () => new Promise<void>(() => undefined);
      let between = first;
      const chain = [{ session: SESSION }];
      for (const session of row.names) {
        const setup = { roles: [ROLE], ...(row.isSaved ? {} : { save }) };
        between = await replace(between, setup, "no path", worldOf(session));
        await between.world.pass(4_999);
        chain.unshift({ session });
      }
      const last = await replace(between, { roles: [ROLE] }, "native", worldOf("last"));
      await between.world.pass(20_000);
      await last.world.pass(4_999);
      expect(first.steps).toEqual([
        "the library starts",
        "the library starts",
        `want ${ROLE.role} after ${SESSION}`,
      ]);
      expect(last.library.options.start.replaced).toEqual(chain);
      expect(between.transport.status()).toEqual({ kind: "closed" });

      last.library.options.host.tell(ROLE, { kind: "held" });
      await last.world.settle();
      expect(first.steps.filter((step) => step === ENDS)).toHaveLength(1);
      expect(await last.library.options.start.handledBefore).toEqual(["m-9"]);
      expect(first.transport.status()).toEqual({ kind: "closed" });
      await last.transport.close();
    }
  );

  test("a program that is killed before the last session's claim has won ends no session when it starts again", async () => {
    const first = await open();
    const between = await replace(first, { roles: [ROLE] }, "no path", worldOf("between-a"));
    const killed = await replace(between, { roles: [ROLE] }, "native", worldOf("last"));

    const next = new Desk(killed.world);
    await next.start();
    expect([first, killed].map(({ askedFor }) => askedFor)).toEqual([[SESSION], ["last"]]);
    expect(next.requests).toEqual([
      { paths: ["legacy", "native"], replaces: ["between-a", SESSION] },
    ]);
    expect(next.library.options.start.replaced).toEqual([
      { session: "between-a" },
      { session: SESSION },
    ]);
    expect(next.steps).toEqual(["the library starts"]);
    expect(first.steps).not.toContain(ENDS);
    await next.transport.close();
    await killed.transport.close();
  });

  test.each([
    { what: "has not run again", hasReturned: false, replaces: ["between-a", SESSION] },
    { what: "has run again", hasReturned: true, replaces: [] },
  ])(
    "a session that Envoy first hears of at a later start names the ones before it only where the last of them has not run again: it $what",
    async ({ hasReturned, replaces }) => {
      const first = await open();
      const left = await replace(first, {}, "no path", worldOf("between-a"));
      const killed = await replace(left, {}, "no path", worldOf("last"));
      await killed.transport.close();
      await left.transport.close();
      if (hasReturned) {
        const back = new Desk(left.world);
        await back.start();
        expect(back.requests.at(-1)?.replaces).toEqual([SESSION]);
        await back.transport.close();
      }

      const next = new Desk(killed.world);
      await next.start();
      expect(namesOf(next)).toEqual(replaces);
      const later = await replace(next, {}, "native", worldOf("later"));
      expect(namesOf(later)).toEqual(["last", ...replaces]);
      await later.transport.close();
    }
  );

  test.each([
    { opened: "before the switch and closed again", word: "named" },
    { opened: "after the switch", word: "left out" },
  ])(
    "a session that a second program opened $opened is $word at a later start of the next one",
    async ({ word }) => {
      const isBefore = word === "named";
      const first = await open();
      const look = async (): Promise<void> => {
        const second = new Desk(first.world);
        await second.start();
        await second.transport.close();
        await first.world.settle();
      };
      if (isBefore) await look();
      const next = await replace(first, {}, "no path", worldOf("next"));
      expect(next.requests.at(-1)?.replaces).toEqual([SESSION]);
      await next.transport.close();
      if (!isBefore) await look();

      const later = new Desk(next.world);
      await later.start();
      expect(namesOf(later)).toEqual(isBefore ? [SESSION] : []);
      await later.transport.close();
    }
  );

  test("a session that two programs left, and that runs again, is left out by both sessions after it", async () => {
    const first = await open();
    const second = await open(first.world);
    const next = await replace(first, {}, "no path", worldOf("next"));
    const other = await replace(second, {}, "no path", worldOf("other"));
    await next.transport.close();
    await other.transport.close();
    const again = await open(first.world);
    await again.transport.close();

    for (const { world } of [next, other]) {
      const later = await open(world);
      expect(namesOf(later)).toEqual([]);
      await later.transport.close();
    }
  });

  test.each([
    { went: "nobody", names: [SESSION] },
    { went: "a person", names: [] },
  ])(
    "a session that moves from the relay to the native path names the one before it only where nobody went back: $went did",
    async ({ went, names }) => {
      const first = await open();
      const world = worldOf("next");
      const read = spyOn(world.earlier, "get");
      const next = await replace(first, {}, "legacy", world);
      if (went === "a person") await (await open(first.world)).transport.close();
      expect(read.mock.calls).toEqual([]);
      await next.moveTo("native");
      expect(namesOf(next)).toEqual(names);
      await next.transport.close();
    }
  );

  test("a start on the relay reads no record of an older session", async () => {
    const first = await open();
    const next = await replace(first, {}, "legacy", worldOf("next"));
    await next.transport.close();
    const read = spyOn(next.world.earlier, "get");
    const later = new Desk(next.world);
    later.path = "legacy";
    await later.start();
    expect(later.steps).toEqual(["the relay starts"]);
    expect(read.mock.calls).toEqual([]);
    await later.transport.close();
  });

  test("a close that comes while the native path reads the older sessions does not wait for them", async () => {
    const world = new World();
    let reads = 0;
    const desk = new Desk(world, {
      view: async () => {
        reads += 1;
        return reads === 1 ? await desk.runtime.view() : await new Promise(() => undefined);
      },
    });
    await desk.start();
    expect(reads).toBe(3);
    let hasClosed = false;
    void desk.transport.close().then(() => {
      hasClosed = true;
    });
    await world.settle();
    expect(hasClosed).toBe(true);
    expect(desk.steps).toEqual([]);
  });

  test("a session that a program starts again before it follows the switch stays named", async () => {
    const first = await open();
    const next = await replace(first, {}, "no path", worldOf("next"));
    await next.transport.close();
    const again = await open(first.world);
    const followed = await replace(again, {}, "no path", next.world);
    await followed.transport.close();

    const later = await open(next.world);
    expect(namesOf(later)).toEqual([SESSION]);
    await later.transport.close();
  });

  test("a session that a person went back to is left out also by the one after the next", async () => {
    const first = await open();
    const between = await replace(first, {}, "no path", worldOf("between"));
    const back = await open(first.world);
    const last = await replace(between, {}, "native", worldOf("last"));
    expect(namesOf(last)).toEqual(["between"]);
    await last.transport.close();
    await back.transport.close();
  });

  test.each([
    { where: "this release wrote", reads: [SESSION] },
    { where: "an older release wrote", reads: [] },
    { where: "a host without a native server wrote", reads: [] },
  ])(
    "a switch reads no record of the session that it leaves, and a later start reads $reads from a record that $where",
    async ({ where, reads }) => {
      const isOnRelay = where.startsWith("a host");
      const servers = isOnRelay ? { relay: PATH_SERVERS.relay, native: undefined } : PATH_SERVERS;
      const first = new Desk(new World(), { servers });
      await first.start();
      const world = worldOf("next");
      const read = spyOn(world.earlier, "get");
      const asked = (): string[] => read.mock.calls.map(([session]) => session);
      const save: SessionTransportSetup["save"] = async ({ replaces, ...payload }) => {
        const older = replaces?.map(({ leftId: _, ...entry }) => entry);
        const kept = where.startsWith("an older") ? older : replaces;
        world.seed(named({ ...payload, ...(kept === undefined ? {} : { replaces: kept }) }));
      };
      const path = isOnRelay ? "legacy" : "native";
      const next = await replace(first, { save, servers }, path, world);
      expect(next.steps).toContain(isOnRelay ? "the relay starts" : "the library starts");
      expect(asked()).toEqual([]);
      await next.transport.close();

      const later = await open(world);
      expect(asked()).toEqual([...reads]);
      await later.transport.close();
    }
  );

  test("a claim that Envoy does not answer keeps it open for five seconds", async () => {
    const desk = await open();
    const next = await replace(desk, { roles: [ROLE] });
    await next.world.pass(4_999);
    expect(desk.steps).not.toContain("the session ends within 5000");
    await next.world.pass(1);
    expect(desk.steps).toContain("the session ends within 5000");
    await next.transport.close();
  });

  test("a new session that closes before its claim is answered still ends it", async () => {
    const desk = await open();
    const next = await replace(desk, { roles: [ROLE] });
    await next.transport.close();
    expect(desk.steps).toContain("the session ends within 5000");
    expect(desk.transport.status()).toEqual({ kind: "closed" });
  });

  test("a new session on the relay does not wait for a claim", async () => {
    const desk = await open();
    const next = await replace(desk, { roles: [ROLE] }, "legacy");
    expect([...desk.steps].sort()).toEqual([
      "the library starts",
      "the relay starts",
      "the session ends within 5000",
    ]);
    await next.transport.close();
  });

  test("a role's message right before the claim and one right after show once each", async () => {
    const desk = await open();
    expect(await giveRole(desk, "m-1")).toBe("handled");
    const next = await replace(desk, { roles: [ROLE] });
    expect(await giveRole(desk, "m-2")).toBe("not-now");
    next.library.options.host.tell(ROLE, { kind: "held" });
    await next.world.settle();
    expect(await giveRole(next, "m-1")).toBe("handled-before");
    expect(await giveRole(next, "m-2")).toBe("handled");
    expect([desk.world.read, next.world.read]).toEqual([["m-1"], ["m-2"]]);
    await next.transport.close();
  });

  test("a program that is killed after the claim has won shows no message of the role again", async () => {
    const desk = await open();
    expect(await giveRole(desk, "m-1")).toBe("handled");
    desk.end = () => new Promise(() => undefined);
    const killed = await replace(desk, { roles: [ROLE] });
    killed.library.options.host.tell(ROLE, { kind: "held" });
    await killed.world.settle();
    expect(desk.steps).toContain("the session ends within 5000");

    const next = new Desk(killed.world);
    await next.start();
    expect(await giveRole(next, "m-1")).toBe("handled-before");
    expect(killed.world.read).toEqual([]);
    await next.transport.close();
  });

  test("a library that was not open yet does not open after it has left", async () => {
    const world = new World();
    const desk = new Desk(world);
    const setup = desk.process.setup.bind(desk.process);
    desk.process.setup = () => {
      world.store.setOutage("read");
      return setup();
    };
    await desk.start();
    const left = desk.transport.leave();
    world.store.setOutage();
    await world.pass(1_000);
    expect(desk.steps).toEqual([]);
    await left;
    await desk.transport.close();
  });

  test("an end that Envoy did not take is not sent again, and the next start names the session", async () => {
    const desk = await open();
    desk.end = () => Promise.reject(new Error("no answer"));
    const replaces = await desk.transport.chain();
    expect(await desk.transport.end()).toBe("not-known");
    expect(desk.steps.filter((step) => step.startsWith("the session ends"))).toHaveLength(1);

    const next = await open(new World(named({ replaces })));
    expect(next.requests).toEqual([{ paths: ["legacy", "native"], replaces: [SESSION] }]);
    expect(next.library.options.start.replaced).toEqual([{ session: SESSION }]);
    await next.transport.close();
  });

  test("a session whose record cannot be read is named with the ones it replaced, and the new one gets the mail for each", async () => {
    const broken = new Error("the journal is closed");
    let isClosed = false;
    const between = new NextWorld();
    const records = between.relayRecords();
    const desk = await replace(
      await open(),
      { view: () => (isClosed ? Promise.reject(broken) : records.view()) },
      "native",
      between
    );
    isClosed = true;
    const world = new ProtoWorld();
    let names: NativeSessionPayload = {};
    const save = async (payload: NativeSessionPayload): Promise<void> => {
      names = payload;
      world.seed(named(payload));
    };
    const next = await replace(desk, { save }, "native", world);
    expect(names.replaces).toEqual([
      { session: NEXT, path: "native", connectedAt: "not-known" },
      { session: SESSION, path: "native", connectedAt: "not-known" },
    ]);
    expect(next.library.options.start.replaced).toEqual([{ session: NEXT }, { session: SESSION }]);
    const toTheFirst = message("m-1", "words for the first", { mail: { session: PROTO } });
    expect(await giveOwn(next, toTheFirst)).toBe("handled");
    expect(world.read).toEqual(["words for the first"]);
    await next.transport.close();
  });

  test("on the relay it has no end at Envoy, and its record says on which path it was", async () => {
    const world = new World();
    const desk = new Desk(world);
    desk.path = "legacy";
    await desk.start();
    expect(await desk.transport.chain()).toMatchObject([{ session: SESSION, path: "relay" }]);
    expect(await desk.transport.end()).toBe("not-known");
    expect(desk.steps).toEqual(["the relay starts", "the relay stops"]);
  });

  test("a session that an ended process left is named before the token is asked for, with what its record says, and is not saved twice", async () => {
    const saved = {
      topics: ["alerts"],
      leavesOut: [],
      at: { logId: "log-a", listSeq: "5", write: "a" },
    };
    const before = new World(
      named({ connectedAt: T0, list: saved, replaces: [{ session: "old-a", path: "relay" }] })
    );
    const world = new World();
    world.earlier.set(SESSION, before);
    const process = world.launch();
    const setup = {
      sessionId: NEXT,
      mail: async () => process.setup(),
      replacedBefore: async () => [SESSION, "old-a", "old-b"],
    };
    const desk = new Desk(world, setup);
    await desk.start();
    await desk.transport.named;
    const replaces = [SESSION, "old-a", "old-b"];
    expect(desk.requests).toEqual([{ paths: ["legacy", "native"], replaces }]);
    const chain = (await desk.runtime.view()).native.replaced;
    expect(chain).toMatchObject([
      { session: SESSION, path: "native", connectedAt: T0 },
      { session: "old-a", path: "relay" },
      { session: "old-b", path: "relay", connectedAt: "not-known" },
    ]);
    await desk.transport.close();

    const again = new Desk(world, setup);
    await again.start();
    expect((await again.runtime.view()).native.replaced).toEqual(chain);
    await again.transport.close();
  });

  test("a session whose record does not answer is named alone, and the next start names the ones that it had replaced", async () => {
    const before = new World(named({ replaces: [{ session: "old-a", path: "relay" }] }));
    const world = new World();
    const process = world.launch();
    let isSilent = true;
    const recordOf = async () => {
      const opened = before.openRecord();
      const reason = "the record does not answer";
      const read = async () => ({ kind: "unavailable" as const, reason });
      return isSilent ? { ...opened, records: { ...opened.records, read } } : opened;
    };
    const setup = {
      sessionId: NEXT,
      mail: async () => ({ ...process.setup(), recordOf }),
      replacedBefore: async () => [SESSION],
    };
    let isNamed = false;
    const start = async (): Promise<Desk> => {
      const desk = new Desk(world, setup);
      void desk.transport.named.then(() => {
        isNamed = true;
      });
      await desk.start();
      return desk;
    };
    const first = await start();
    expect(first.requests).toEqual([{ paths: ["legacy", "native"], replaces: [SESSION] }]);
    expect(isNamed).toBe(false);
    await first.transport.close();

    isSilent = false;
    const second = await start();
    const replaces = [SESSION, "old-a"];
    expect(second.requests.at(-1)?.replaces).toEqual(replaces);
    expect(isNamed).toBe(true);
    await second.transport.close();
  });

  test("a session starts also where the ones that it replaces cannot be read, and is then not done with them", async () => {
    const world = new World();
    const process = world.launch();
    const desk = new Desk(world, {
      sessionId: NEXT,
      mail: async () => process.setup(),
      replacedBefore: () => Promise.reject(new Error("the note cannot be read")),
    });
    let isNamed = false;
    void desk.transport.named.then(() => {
      isNamed = true;
    });
    await desk.start();
    expect(desk.requests).toEqual([{ paths: ["legacy", "native"] }]);
    expect(isNamed).toBe(false);
    await desk.transport.close();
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

test.each([
  ["within a minute of its claim", ["held", "lost", "held", "lost"]],
  ["while it is claimed again", ["held", "lost", "lost"]],
] as const)("a role that is lost again %s is claimed by no heartbeat", async (_when, notices) => {
  const role = { role: "deployer", project: "ACME" };
  const claim = { sessionID: SESSION, role: "ACME.deployer" };
  const heard: unknown[] = [];
  const desk = new Desk(new World(), {
    roleAnswered: (name, isHeld) => registry.roleAnswered(name, isHeld),
  });
  await desk.start();
  const registry: NativeRegistry = createNativeRegistry({
    sessionID: SESSION,
    clientInstanceID: "process-1",
    native: desk.transport.native() ?? expect.unreachable(),
    view: () => desk.runtime.view(),
    directory: () => "/",
    listener: {
      getRole: async (name) => ({ role: name, holder: HOLDER, last_seen: T0, state: "live" }),
      getInterest: () => expect.unreachable(),
      unregisterSession: () => expect.unreachable(),
      unsubscribe: () => expect.unreachable(),
    },
    wasNative: () => true,
    clock: desk.world.timeline,
    began: () => undefined,
    ended: () => undefined,
    roleMoved: (isHeld) => {
      if (isHeld) return;
      void registry.setRole({ ...claim, soft: true }).then((word) => heard.push(word));
    },
  });
  const { host } = desk.library.options;
  for (const kind of notices) host.tell(role, { kind });
  await desk.world.settle();
  expect(desk.steps).toEqual(["the library starts", "want deployer after undefined"]);
  expect(heard).toEqual([{ claimed: false, holder: HOLDER }]);
  expect(await registry.setRole(claim)).toEqual({ claimed: true, warnings: [] });
  await desk.transport.close();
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

describe("a side question that runs as the session goes back to the relay", () => {
  const running = async () => {
    const world = new World();
    const desk = new Desk(world);
    await desk.start();
    const asked = Promise.withResolvers<void>();
    world.slow.set("why?", asked.promise);
    void desk.library.options.host.give({
      ...personsMessage("m-1", "why?", {}, { mode: "btw" }),
      answer: () => undefined,
    } as SessionGiven);
    await world.settle();
    await desk.moveTo("legacy");
    const [identity = expect.unreachable()] = (await world.view()).handOvers;
    return { world, desk, answer: asked.resolve, end: () => desk.transport.untilEnded(identity) };
  };

  test("is answered once beside the relay, whose own copy can wait for that", async () => {
    const { world, desk, answer, end } = await running();
    expect(desk.transport.status()).toEqual({ kind: "connected", path: "relay" });
    const ended = end() ?? expect.unreachable();
    answer();
    await ended;
    expect(world.posts).toHaveLength(1);
    expect((await world.view()).completions).toHaveLength(1);
    await desk.transport.close();
  });

  test.each([
    { next: "the next native path", ends: (desk: Desk) => desk.moveTo("native") },
    { next: "the session's end", ends: (desk: Desk) => desk.transport.close() },
  ])("is given up at $next, and the wait for it ends", async ({ ends }) => {
    const { world, desk, answer, end } = await running();
    expect(end()).toBeDefined();
    await ends(desk);
    expect(end()).toBeUndefined();
    answer();
    await world.settle();
    expect(world.posts).toEqual([]);
    await desk.transport.close();
  });
});

describe("a saved card that another session handled", () => {
  test.each([
    { how: "after a move to the relay", isStoppedAtMove: false, movesBack: false },
    { how: "after a stop and a start on the relay", isStoppedAtMove: true, movesBack: false },
    { how: "after a start on the relay and a move back", isStoppedAtMove: true, movesBack: true },
  ])("shows once, without a turn, $how", async ({ isStoppedAtMove, movesBack }) => {
    const world = new World(follows());
    world.hasQueue = true;
    world.isBusy = true;
    let desk = new Desk(world);
    await desk.start();
    const ids = Array.from({ length: 5 }, (_, index) => `m-${index + 10}`);
    const words: HostWord[] = [];
    for (const id of ids) {
      const item = message(id, `words ${id}`, { mail: { handled_elsewhere: "yes" } });
      const answer = (word: HostWord): void => void words.push(word);
      void desk.library.options.host.give({ ...item, answer } as SessionGiven);
    }
    await world.settle();
    expect(words).toEqual(["handled"]);
    if (isStoppedAtMove) {
      await desk.transport.close();
      desk = new Desk(world);
      desk.path = "legacy";
      await desk.start();
    } else await desk.moveTo("legacy");
    const { native, owed } = await world.view();
    const waits = owed.map(({ identity }) => desk.transport.untilEnded(identity));
    expect(waits).toEqual([expect.any(Promise)]);
    if (movesBack) {
      await desk.moveTo("native");
      desk.library.listStored();
    }
    expect(world.read).toEqual([]);
    await world.becomeFree();
    expect(world.read).toEqual([`${HANDLED_ELSEWHERE}\n(card) words m-14`]);
    await Promise.all(waits);
    const after = await world.view();
    expect(after.owed).toEqual([]);
    expect(native.oldestOpenStoredAt).toEqual(expect.any(Number));
    expect(after.native.oldestOpenStoredAt).toBe(native.oldestOpenStoredAt);
    await desk.transport.close();
  });

  const ELSEWHERE = { mail: { handled_elsewhere: "yes", origin_project: "ACME" } } as const;
  const postOf = (id: string) => `${id.slice(2)}${POST.slice(2)}`;
  const savedOnNative = async (
    words: (id: string) => string,
    ...projects: readonly string[]
  ): Promise<World> => {
    const world = new World(follows());
    world.hasQueue = true;
    world.isBusy = true;
    const desk = new Desk(world, { deliveryModes: { kind: "known", takes: ["steer"] } });
    await desk.start();
    const { host } = desk.library.options;
    await host.save(news({ projectRecord: encodeProjectRecord({ losses: [], projects }) }));
    for (let index = 10; index < 15; index += 1) {
      const id = `m-${index}`;
      const item = personsMessage(id, words(id), ELSEWHERE, { post: postOf(id) });
      void host.give({ ...item, answer: () => undefined } as SessionGiven);
    }
    await world.settle();
    await desk.transport.close();
    return world;
  };
  const onRelay = async (world: World): Promise<Desk> => {
    const desk = new Desk(world);
    desk.path = "legacy";
    await desk.start();
    return desk;
  };

  test("is taken back by a Stop on the relay, for good", async () => {
    const world = await savedOnNative((id) => `words ${id}`);
    const desk = await onRelay(world);
    const [saved = expect.unreachable()] = (await world.view()).owed;
    const copyWaits = desk.transport.untilEnded(saved.identity) ?? expect.unreachable();
    const stopped = await desk.transport.stopUnfinished();
    expect(stopped?.map(({ delivery, end }) => [delivery.id, end])).toEqual([
      [postOf("m-14"), "not-known"],
    ]);
    await copyWaits;
    await world.becomeFree();
    await desk.transport.close();
    await (await onRelay(world)).transport.close();
    expect(world.read).toEqual([]);
    expect((await world.view()).owed).toEqual([]);
  });

  test.each([
    { path: "native", project: "ACME", shows: true },
    { path: "native", project: "SECRET", shows: false },
    { path: "legacy", project: "ACME", shows: true },
    { path: "legacy", project: "SECRET", shows: false },
  ])(
    "of $project that a /clear brought along shows on the $path path only once the new session's rights are known: $shows",
    async ({ path, project, shows }) => {
      const left = await savedOnNative((id) => `words ${id}`, "ACME", "SECRET");
      const before = await left.view();
      const world = new World(follows());
      for (const { identity, debt } of before.owed) {
        if (debt.kind !== "card" || debt.handledElsewhere === undefined) continue;
        const handledElsewhere = { ...debt.handledElsewhere, project };
        const moved = movedDebt({ ...debt, handledElsewhere }, "earlier-a", before.native);
        const mine = { ...identity, sessionId: SESSION };
        world.seed({ kind: "owed", payload: { identity: mine, debt: moved } });
      }
      const opening = Promise.withResolvers<void>();
      const desk = new Desk(world, {
        startRelay: async (given) => {
          given.connection(true);
          await opening.promise;
          return { close: async () => undefined, sendFrame: () => true, onOrder: () => undefined };
        },
      });
      desk.path = path;
      await desk.start();
      expect(world.read).toEqual([]);
      if (path === "native") {
        const projectRecord = encodeProjectRecord({ losses: [], projects: ["ACME"] });
        desk.library.listStored();
        await desk.library.options.host.save(news({ projectRecord }));
      }
      opening.resolve();
      await world.settle();
      expect(world.read).toEqual(shows ? [expect.stringContaining("words m-14")] : []);
      expect((await world.view()).owed).toEqual([]);
      await desk.transport.close();
    }
  );

  test.each([
    { which: "that the session has lost since", before: ["ACME", "SECRET"], shows: false },
    { which: "that it never had by name", before: ["ACME"], shows: true },
  ])("of a project $which shows on the relay: $shows", async ({ before, shows }) => {
    const world = await savedOnNative((id) => `words ${id}`, ...before);
    const { owed } = await world.view();
    for (const { identity, debt } of owed) {
      if (debt.kind !== "card" || debt.handledElsewhere === undefined) continue;
      const handledElsewhere = { ...debt.handledElsewhere, project: "SECRET" };
      world.seed({ kind: "owed", payload: { identity, debt: { ...debt, handledElsewhere } } });
    }
    world.isBusy = false;
    const desk = await onRelay(world);
    expect(world.read).toEqual(shows ? [`${HANDLED_ELSEWHERE}\n(card) words m-14`] : []);
    expect((await world.view()).owed).toEqual([]);
    await desk.transport.close();
  });

  test.each([
    { when: "at once", dies: false },
    { when: "after a death between its line and the answer", dies: true },
  ])(
    "that is a command tells its sender on the relay that it did not run, $when",
    async ({ dies }) => {
      const world = await savedOnNative((id) => `!deploy ${id}`);
      world.isBusy = false;
      const neverSaved = new Promise<never>(() => undefined);
      if (dies)
        world.holdWrite = (batch) =>
          batch.some(({ kind, payload }) => kind === "owed" && payload.debt.kind === "answer")
            ? neverSaved
            : undefined;
      let desk = await onRelay(world);
      expect(world.read).toHaveLength(1);
      expect(world.posts).toHaveLength(dies ? 0 : 1);
      world.holdWrite = () => undefined;
      await desk.transport.close();
      desk = await onRelay(world);
      await desk.transport.close();
      expect(world.read).toEqual([expect.stringContaining("!deploy m-14")]);
      expect(world.posts).toEqual([
        { id: postOf("m-14"), result: { body: COMMAND_NOT_RUN, followUp: true } },
      ]);
      expect((await world.view()).owed).toEqual([]);
    }
  );

  test("an answer that the native path had saved goes out on the relay, once", async () => {
    const world = new World(follows());
    const first = new Desk(world);
    await first.start();
    world.refusePost = () => new TypeError("fetch failed");
    const command = personsMessage("m-1", "!deploy");
    void first.library.options.host.give({ ...command, answer: () => undefined } as SessionGiven);
    await world.settle();
    await first.transport.close();
    expect([world.commands, world.posts]).toEqual([["!deploy"], []]);
    world.refusePost = () => undefined;
    for (let start = 0; start < 2; start += 1) {
      const desk = await onRelay(world);
      await world.pass(60_000);
      await desk.transport.close();
    }
    expect(world.posts).toEqual([
      { id: POST, result: { body: "ran !deploy", command_outcome: "ran" } },
    ]);
    expect(world.commands).toEqual(["!deploy"]);
  });

  test("shows although the store gives no answer as the relay starts and the record of another card is damaged", async () => {
    const world = new World(follows());
    world.hasQueue = true;
    world.isBusy = true;
    const first = new Desk(world);
    await first.start();
    for (let index = 10; index < 15; index++) {
      const item = message(`m-${index}`, `words ${index}`, { mail: { handled_elsewhere: "yes" } });
      void first.library.options.host.give({ ...item, answer: () => undefined } as SessionGiven);
    }
    await world.settle();
    await first.transport.close();
    await world.becomeFree();
    const [owed] = (await world.view()).owed;
    if (owed === undefined) throw new Error("no card is saved");
    const identity = { ...owed.identity, eventId: "damaged", publicationDigest: undefined };
    world.seed({ kind: "owed", payload: { ...owed, identity } });

    let isAway = true;
    const desk: Desk = new Desk(world, {
      mail: async () => {
        if (isAway) throw new Error("the store gives no answer");
        return desk.process.setup();
      },
    });
    desk.path = "legacy";
    await desk.start();
    expect([desk.steps, world.read]).toEqual([["the relay starts"], []]);
    isAway = false;
    await world.pass(5_000);
    expect(world.read).toEqual([`${HANDLED_ELSEWHERE}\n(card) words 14`]);
    await world.pass(60_000);
    expect(world.logged.filter((line) => line.includes("has no digest"))).toHaveLength(1);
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

  test("an unfollow on native goes out again until the relay has answered it, and not after that", async () => {
    const desk = new Desk(new World(follows("one")));
    await desk.start();
    await desk.transport.native()?.change([{ topic: "one", kind: "unfollow" }]);
    const { changes } = desk.library;
    expect(changes).toMatchObject([{ topic: "one", kind: "unfollow" }]);
    await desk.moveTo("legacy");
    await desk.runtime.saveFollows({ topics: [], unfollowed: ["one"] });
    await desk.moveTo("native");
    expect(desk.library.options.start.changes).toEqual(changes);
    await desk.moveTo("legacy");
    await desk.runtime.saveFollows({ topics: [] });
    await desk.moveTo("native");
    expect(desk.library.options.start.changes).toEqual([]);
    await desk.transport.close();
  });

  test("a person's end of a follow that waits for Envoy outlives a move to the relay and back", async () => {
    const desk = new Desk(new World(REMOVED.seed));
    await desk.start();
    const { changes, options } = desk.library;
    void options.host.give({ ...removalMessage(), answer: () => undefined } as SessionGiven);
    await desk.world.settle();
    expect(changes).toMatchObject(REMOVED.topics.map((topic) => ({ topic, kind: "unfollow" })));

    await desk.moveTo("legacy");
    await desk.world.pass(300_000);
    await desk.moveTo("native");
    const { start } = desk.library.options;
    expect(start.changes).toEqual(changes);
    expect(desk.agent.steps).not.toContain(`report ${REMOVED.eventId}`);

    const answered = start.changes.map(({ id }) => id);
    await desk.library.options.host.save(news({ answered, list: list(REMOVED.team) }));
    await desk.world.pass(300_000);
    expect(desk.agent.steps.filter((step) => step.startsWith("report"))).toEqual([
      `report ${REMOVED.eventId}`,
    ]);
    await desk.transport.close();
  });
});

describe("a session whose way back to the relay no move has led", () => {
  const MISSING = "may be missing";
  const told = ({ read }: World): readonly string[] =>
    read.filter((text) => text.includes(MISSING));
  const startsOn = async (
    world: World,
    path: "native" | "legacy",
    place: number | null = null
  ): Promise<Desk> => {
    const desk = new Desk(world);
    desk.path = path;
    desk.place = place;
    await desk.start();
    return desk;
  };
  const wasOnNative = async (): Promise<World> => {
    const world = new World();
    await (await startsOn(world, "native")).transport.close();
    return world;
  };
  const earlier = { session: "old", path: "native", connectedAt: T0, listConfirmedAt: T0 } as const;

  test.each([
    { number: "the number 0", place: 0, now: 1, atTheNextZero: 1 },
    { number: "the number 1", place: 1, now: 0, atTheNextZero: 0 },
    { number: "no number", place: null, now: 0, atTheNextZero: 1 },
  ])(
    "reads $now times at $number that messages may be missing, and $atTheNextZero times after a start with 0",
    async ({ place, now, atTheNextZero }) => {
      const world = await wasOnNative();
      await (await startsOn(world, "legacy", place)).transport.close();
      expect(told(world)).toHaveLength(now);
      await (await startsOn(world, "legacy", 0)).transport.close();
      expect(told(world)).toHaveLength(atTheNextZero);
    }
  );

  test("reads it in a running program too, and once more after the next stay on native", async () => {
    const desk = await startsOn(new World(), "native", 0);
    await desk.moveTo("legacy");
    expect(told(desk.world)).toEqual([
      expect.stringMatching(/^.*Messages to this session since .+ Look up in Dispatch/),
    ]);
    await desk.moveTo("legacy");
    expect(told(desk.world)).toHaveLength(1);
    await desk.moveTo("native");
    await desk.moveTo("legacy");
    expect(told(desk.world)).toHaveLength(2);
    await desk.transport.close();
  });

  test.each([
    { stood: "native", to: "legacy", place: 0, lines: 1 },
    { stood: "native", to: "legacy", place: 1, lines: 1 },
    { stood: "native", to: "legacy", place: 2, lines: 0 },
    { stood: "native", to: "legacy", place: 3, lines: 0 },
    { stood: "relay", to: "native", place: 1, lines: 1 },
    { stood: "relay", to: "native", place: 3, lines: 0 },
    { stood: "relay", to: "legacy", place: 1, lines: 0 },
    { stood: "relay", to: "legacy", place: 0, lines: 0 },
    { stood: "native", to: "native", place: 1, lines: 0 },
  ] as const)(
    "reads $lines times that messages may be missing, where it stood on $stood with the number 2 and $to comes with $place",
    async ({ stood, to, place, lines }) => {
      const world = await wasOnNative();
      world.seed(named({ pathAnswer: { path: stood, place: 2 } }));
      await (await startsOn(world, to, place)).transport.close();
      expect((await world.view()).native.pathAnswer).toEqual({
        path: to === "native" ? "native" : "relay",
        place,
      });
      await (await startsOn(world, to, place)).transport.close();
      expect(told(world)).toHaveLength(lines);
    }
  );

  test("reads it without a time on native with a lower number, where it only ever stood on the relay", async () => {
    const world = new World();
    await (await startsOn(world, "legacy", 2)).transport.close();
    expect(told(world)).toEqual([]);
    await (await startsOn(world, "native", 1)).transport.close();
    expect(told(world)).toEqual([
      expect.stringContaining("Messages to this session may be missing. Look up in Dispatch"),
    ]);
  });

  test.each([0, null])(
    "hears nothing at the next start on the relay, and hears of the next loss after native has opened with the number %p",
    async (place) => {
      const world = await wasOnNative();
      for (const [path, number, lines] of [
        ["legacy", 0, 1],
        ["legacy", 0, 1],
        ["native", place, 1],
        ["legacy", 0, 2],
      ] as const) {
        await (await startsOn(world, path, number)).transport.close();
        expect(told(world)).toHaveLength(lines);
      }
    }
  );

  test("reads it once the number comes, where the relay stands already", async () => {
    const world = await wasOnNative();
    const desk = await startsOn(world, "legacy");
    expect(told(world)).toEqual([]);
    desk.place = 0;
    await desk.moveTo("legacy");
    expect(told(world)).toHaveLength(1);
    await desk.transport.close();
  });

  test.each([
    { row: "on native", entry: earlier, lines: 1 },
    { row: "on native once", entry: { ...earlier, path: "relay" }, lines: 1 },
    {
      row: "on no known path",
      entry: { ...earlier, path: "relay", connectedAt: "not-known" },
      lines: 1,
    },
    { row: "only on the relay", entry: { session: "old", path: "relay" }, lines: 0 },
    {
      row: "on native, and its mail came here",
      entry: { ...earlier, answer: { answer: "taken" } },
      lines: 0,
    },
    { row: "on native, and its agent was told", entry: { ...earlier, owesNoLoss: true }, lines: 0 },
  ] as const)(
    "reads $lines times of the mail of a session that it replaced and that was $row",
    async ({ entry, lines }) => {
      const world = new World(named({ replaces: [entry] }));
      await (await startsOn(world, "legacy", 0)).transport.close();
      const words = expect.stringContaining(
        "Messages to session old, which this one replaced, may be"
      );
      expect(told(world)).toEqual(Array(lines).fill(words));
    }
  );

  test.each([
    { stood: "native", to: "legacy", place: 1, lines: 1 },
    { stood: "native", to: "legacy", place: 3, lines: 0 },
    { stood: "relay", to: "legacy", place: 1, lines: 0 },
    { stood: "relay", to: "native", place: 1, lines: 0 },
  ] as const)(
    "reads $lines times of the mail of a session that it replaced, where it stood on $stood with the number 2 and $to comes with $place",
    async ({ stood, to, place, lines }) => {
      const world = new World(
        named({ pathAnswer: { path: stood, place: 2 }, replaces: [earlier] })
      );
      await (await startsOn(world, to, place)).transport.close();
      const ofEarlier = told(world).filter((text) =>
        text.includes("Messages to session old, which this one replaced, may be")
      );
      expect(ofEarlier).toHaveLength(lines);
    }
  );

  const relayTold = { session: "old", path: "relay", owesNoLoss: true } as const;
  test.each([
    {
      row: "told its agent of a loss at first, and was on native later",
      left: [relayTold, earlier],
      lines: 1,
    },
    {
      row: "was on native at first, and told its agent of a loss later",
      left: [earlier, relayTold],
      lines: 0,
    },
  ] as const)(
    "reads $lines times of the mail of a session that a person went back to, and that $row",
    async ({ left: [first, later], lines }) => {
      const world = new World(named({ replaces: [{ ...first, leftId: "first" }] }));
      world.seed(named({ returned: ["old"] }));
      world.seed(named({ replaces: [{ ...later, leftId: "later" }] }));
      await (await startsOn(world, "legacy", 0)).transport.close();
      expect(told(world)).toHaveLength(lines);
    }
  );

  test.each([
    { row: "has no record", read: { kind: "absent" }, lines: 0 },
    { row: "has one that cannot be read", read: { kind: "unavailable", reason: "no" }, lines: 1 },
  ] as const)(
    "reads $lines times of the mail of an ended session that it replaced and that $row",
    async ({ read, lines }) => {
      const world = new World();
      const process = world.launch();
      const { binding, records } = world.openRecord();
      const recordOf = async () => ({ binding, records: { ...records, read: async () => read } });
      const desk = new Desk(world, {
        mail: async () => ({ ...process.setup(), recordOf }),
        replacedBefore: async () => ["old"],
      });
      desk.path = "legacy";
      desk.place = 0;
      await desk.start();
      await desk.transport.close();
      expect(told(world)).toHaveLength(lines);
    }
  );

  test("reads it without a time where its record was lost and names none", async () => {
    const world = new World(named({ recordLostAt: T0 }));
    await (await startsOn(world, "legacy", 0)).transport.close();
    expect(told(world)).toEqual([
      expect.stringContaining("Messages to this session may be missing. Look up in Dispatch"),
    ]);
  });

  test("reads it on native once the number is saved, also where native opened before that", async () => {
    const isOpen = Promise.withResolvers<void>();
    const world = new World();
    const desk = new Desk(world, {
      async save(payload) {
        if (payload.pathAnswer?.path === "native") await isOpen.promise;
        world.seed(named(payload));
      },
    });
    desk.path = "legacy";
    desk.place = 2;
    await desk.start();
    desk.place = 1;
    await desk.moveTo("native");
    expect(desk.libraries).toHaveLength(1);
    expect(told(world)).toEqual([]);
    isOpen.resolve();
    await world.settle();
    expect(told(world)).toHaveLength(1);
    await desk.transport.close();
  });

  test("reads it where only a saved list says that it was on native", async () => {
    const saved = {
      topics: ["alerts"],
      leavesOut: [],
      at: { logId: "log-a", listSeq: "5", write: "a" },
    };
    const world = new World(named({ list: saved }));
    await (await startsOn(world, "legacy", 0)).transport.close();
    expect(told(world)).toHaveLength(1);
  });

  test("hears nothing of a session that it replaced where it stood on the relay before", async () => {
    const pathAnswer = { path: "relay", place: 3 } as const;
    const world = new World(named({ pathAnswer, replaces: [earlier] }));
    await (await startsOn(world, "legacy", 0)).transport.close();
    expect(told(world)).toEqual([]);
  });

  test("leaves the word to the session that replaces it, where it ends before the line shows", async () => {
    const world = await wasOnNative();
    expect(replacedChain(await world.view(), "relay")[0]?.owesNoLoss).toBeUndefined();
    world.seed(
      named({
        pathAnswer: { path: "relay", place: 0 },
        notices: [{ id: `${PATH_LOSS}a`, text: MISSING }],
      })
    );
    expect(replacedChain(await world.view(), "relay")[0]?.owesNoLoss).toBeUndefined();
    await (await startsOn(world, "legacy", 0)).transport.close();
    expect(told(world)).toHaveLength(1);
    expect(replacedChain(await world.view(), "relay")[0]?.owesNoLoss).toBe(true);
  });
});
