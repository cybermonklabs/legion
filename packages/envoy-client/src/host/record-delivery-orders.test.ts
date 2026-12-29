import { expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { ShortestOrders } from "../../test/shortest-orders";
import type { HandledIdentity } from "./identity";
import { createDeliveryCoordinator } from "./record-delivery";
import type { ConfirmedHostRecords, ConfirmedOutcome, HostRecord } from "./records";
import { BINDING, deterministicStore, EFFECT, PERSON, RECEIPT, T0 } from "./records-test-fixtures";

const STEPS = [
  "mail",
  "question",
  "command",
  "copy",
  "Retry",
  "admitted",
  "ends",
  "first cancelled",
  "last cancelled",
  "store silent",
  "store answers",
  "killed",
] as const;
type Step = (typeof STEPS)[number];
type Order = readonly Step[];

const ARRIVES: Readonly<Partial<Record<Step, true>>> = {
  mail: true,
  question: true,
  command: true,
  copy: true,
  Retry: true,
};

type Gate<T> = ReturnType<typeof Promise.withResolvers<T>>;

interface Delivery {
  readonly step: Step;
  readonly identity: HandledIdentity;
  readonly message: string;
  readonly signal: AbortController;
  readonly admitted: Gate<void>;
  readonly ended: Gate<ConfirmedOutcome>;
  /** Whether it came while its message was already under way, so that it holds no place in the line. */
  readonly isLater: boolean;
  isStarted: boolean;
  isAdmitted: boolean;
  isEnded: boolean;
  isCancelled: boolean;
  isSettled: boolean;
}

const BEGUN: HostRecord = {
  format: 1,
  required: true,
  ...BINDING,
  id: "begun",
  recordedAt: T0 - 1,
  kind: "initialization",
  payload: { firstUpgradedAt: T0 - 1, checkpoint: { sources: [] } },
};

const quiet = async (): Promise<void> => {
  for (let turns = 0; turns < 12; turns += 1) await turn();
};

class Session {
  readonly #store = deterministicStore(false);
  readonly #faults = new Set<string>();
  readonly #effects = new Map<string, number>();
  readonly #messages: { readonly step: Step; readonly identity: HandledIdentity; name: string }[] =
    [];
  #open: Delivery[] = [];
  #answers = Promise.withResolvers<void>();
  #isSilent = false;
  #coordinator = this.#start();

  async begin(): Promise<void> {
    await this.#store.open().append(BINDING, [BEGUN]);
  }

  #start() {
    const store = this.#store.open();
    const silent = { kind: "unavailable" as const, reason: "the store does not answer" };
    const records: ConfirmedHostRecords = {
      ...store,
      read: async (binding) => (this.#isSilent ? silent : store.read(binding)),
      append: async (binding, batch) => (this.#isSilent ? silent : store.append(binding, batch)),
    };
    return createDeliveryCoordinator({
      records,
      now: () => T0 + 1,
      awaitRetry: () => this.#answers.promise,
    });
  }

  #deliver(step: Step, identity: HandledIdentity, name: string): void {
    const delivery: Delivery = {
      step,
      identity,
      message: name,
      signal: new AbortController(),
      admitted: Promise.withResolvers(),
      ended: Promise.withResolvers(),
      isLater: this.#open.some((earlier) => earlier.message === name && this.#isLive(earlier)),
      isStarted: false,
      isAdmitted: false,
      isEnded: false,
      isCancelled: false,
      isSettled: false,
    };
    const deliveries = this.#open;
    const effect = () => {
      delivery.isStarted = true;
      if (deliveries === this.#open) this.#begins(delivery);
      return { admitted: delivery.admitted.promise, effect: delivery.ended.promise };
    };
    const work = this.#coordinator.deliver({
      binding: BINDING,
      identity,
      signal: delivery.signal.signal,
      effect,
      ...(name === "a command" && {
        command: { text: "!once", authoritativeCreatedAt: T0 },
        recoverCommand: () => ({
          admitted: Promise.resolve(),
          effect: Promise.resolve({ kind: "refused", shown: false, reason: "not known" } as const),
        }),
      }),
    });
    deliveries.push(delivery);
    const settle = (): void => {
      delivery.isSettled = true;
    };
    void work.effect.then(settle, settle);
  }

  #isLive({ isCancelled, isSettled }: Delivery): boolean {
    return !isCancelled && !isSettled;
  }

  #waitsForItsFirst({ message }: Delivery, ahead: readonly Delivery[]): boolean {
    return ahead.some((earlier) => earlier.message === message && this.#isLive(earlier));
  }

  #holdsItsPlace(delivery: Delivery): boolean {
    return this.#isLive(delivery) && !delivery.isAdmitted && !delivery.isLater;
  }

  #begins(delivery: Delivery): void {
    const { message } = delivery;
    const effects = (this.#effects.get(message) ?? 0) + 1;
    this.#effects.set(message, effects);
    if (effects > 1 && message === "a command") this.#faults.add("a command runs twice");
    if (delivery.isCancelled) this.#faults.add("a cancelled delivery starts");
    const ahead = this.#open.slice(0, this.#open.indexOf(delivery));
    if (!delivery.isLater && ahead.some((earlier) => this.#holdsItsPlace(earlier)))
      this.#faults.add("a later message starts beside an earlier one that is not in yet");
  }

  #cancel(delivery: Delivery | undefined): void {
    if (delivery === undefined) return;
    delivery.isCancelled = true;
    delivery.signal.abort();
  }

  #arrive(step: Step): void {
    const at = this.#messages.length;
    const first = this.#messages.find(({ step: kind }) => kind === "question" || kind === "command");
    const { person } = PERSON;
    const own: HandledIdentity =
      step === "mail"
        ? { sessionId: BINDING.sessionId, source: "github", eventId: `mail-${at}` }
        : step === "copy" || step === "Retry"
          ? {
              ...PERSON,
              eventId: step === "copy" ? "event-a" : "event-retry",
              person: { ...person, attempt: step === "copy" ? 1 : 2 },
            }
          : PERSON;
    const name = step === "mail" ? `mail ${at}` : first?.name ?? `a ${step}`;
    this.#messages.push({ step, identity: own, name });
    this.#deliver(step, own, name);
  }

  #end(delivery: Delivery | undefined): void {
    if (delivery === undefined) return;
    this.#admit(delivery);
    delivery.isEnded = true;
    const { row } = this.#store.show(delivery.identity);
    const receipt = { ...RECEIPT, journal: row.journal, frontier: row.location };
    delivery.ended.resolve({
      kind: "conversation",
      shown: true,
      effect: { ...EFFECT, row, receipt, seenAt: T0 },
    });
  }

  #admit(delivery: Delivery | undefined): void {
    if (delivery === undefined) return;
    delivery.isAdmitted = true;
    delivery.admitted.resolve();
  }

  #answer(): void {
    this.#isSilent = false;
    this.#answers.resolve();
    this.#answers = Promise.withResolvers();
  }

  async take(step: Step): Promise<void> {
    if (ARRIVES[step] === true) this.#arrive(step);
    const live = this.#open.filter(({ isSettled, isCancelled }) => !isSettled && !isCancelled);
    switch (step) {
      case "admitted":
        this.#admit(live.find(({ isStarted, isAdmitted }) => isStarted && !isAdmitted));
        break;
      case "ends":
        this.#end(live.find(({ isStarted, isEnded }) => isStarted && !isEnded));
        break;
      case "first cancelled":
        this.#cancel(live[0]);
        break;
      case "last cancelled":
        this.#cancel(live.at(-1));
        break;
      case "store silent":
        this.#isSilent = true;
        break;
      case "store answers":
        this.#answer();
        break;
      case "killed":
        this.#restart();
        break;
    }
    await quiet();
    this.#look();
  }

  #restart(): void {
    const again = this.#open.filter(({ isSettled, isCancelled }) => !isSettled && !isCancelled);
    for (const { signal } of this.#open) signal.abort();
    this.#open = [];
    this.#answer();
    this.#coordinator = this.#start();
    for (const { step, identity, message } of again) this.#deliver(step, identity, message);
  }

  #look(): void {
    if (this.#isSilent) return;
    const isHeldUp = this.#open.some((delivery, at) => {
      const ahead = this.#open.slice(0, at);
      return (
        !delivery.isStarted &&
        this.#isLive(delivery) &&
        !this.#waitsForItsFirst(delivery, ahead) &&
        !ahead.some((earlier) => this.#holdsItsPlace(earlier))
      );
    });
    if (isHeldUp) this.#faults.add("a message is held up while nothing before it waits to go in");
  }

  async faults(): Promise<readonly string[]> {
    this.#answer();
    for (let round = 0; round < this.#open.length * 2 + 2; round += 1) {
      await quiet();
      this.#end(
        this.#open.find(({ isStarted, isEnded, isCancelled }) => isStarted && !isEnded && !isCancelled)
      );
    }
    await quiet();
    if (this.#open.some(({ isSettled }) => !isSettled)) this.#faults.add("a delivery never ends");
    return [...this.#faults];
  }
}

function* ordersOf(length: number): Iterable<Order> {
  function* from(order: Order): Iterable<Order> {
    if (order.length === length) {
      yield order;
      return;
    }
    const has = (step: Step): boolean => order.includes(step);
    const isSilent = order.lastIndexOf("store silent") > order.lastIndexOf("store answers");
    const arrived = order.filter((step) => ARRIVES[step] === true).length;
    const isPerson = has("question") || has("command");
    for (const step of STEPS) {
      if (ARRIVES[step] === true && arrived === 4) continue;
      if (ARRIVES[step] !== true && arrived === 0 && step !== "store silent") continue;
      if ((step === "question" || step === "command") && isPerson) continue;
      if ((step === "copy" || step === "Retry") && (!isPerson || has(step))) continue;
      if (step === "store silent" && isSilent) continue;
      if (step === "store answers" && !isSilent) continue;
      yield* from([...order, step]);
    }
  }
  yield* from([]);
}

const steps = Number(process.env.SHARED_ORDER_STEPS ?? "4");
const [part = 0, parts = 1] = (process.env.SHARED_ORDER_PART ?? "0/1").split("/").map(Number);

test("no order of events overtakes, repeats or holds up a delivery, or leaves one open", async () => {
  const found = new ShortestOrders<Step>();
  let at = 0;
  for (let length = 1; length <= steps; length += 1) {
    for (const order of ordersOf(length)) {
      at += 1;
      if (at % parts !== part) continue;
      const session = new Session();
      await session.begin();
      for (const step of order) await session.take(step);
      for (const fault of await session.faults()) found.add(fault, order);
    }
  }
  if (process.env.SHARED_ORDER_STEPS !== undefined)
    console.log(`WALK ${JSON.stringify({ orders: at, faults: found.entries(), unstable: [] })}`);
  expect(found.lines()).toEqual([]);
});
