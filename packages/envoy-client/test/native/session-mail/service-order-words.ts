import { HOUR } from "./bench";
import type { ServiceOrderEvent, Store } from "./service-order-events";

export const list = (program = 0): ServiceOrderEvent => ({ kind: "list", program });
export const beat = (program = 0): ServiceOrderEvent => ({ kind: "heartbeat", program });
export const mail = (program = 0): ServiceOrderEvent => ({ kind: "mail", program });
export const checkpoint = (id: number): ServiceOrderEvent => ({ kind: "checkpoint", id });
export const grow = (by: number): ServiceOrderEvent => ({ kind: "grow-log", by });
export const message = (id: number): ServiceOrderEvent => ({ kind: "stored-message", id });
export const time = (hours: number): ServiceOrderEvent => ({ kind: "pass-time", ms: hours * HOUR });
export const second: ServiceOrderEvent = { kind: "second-program" };
export const add = (topic: string, program = 0): ServiceOrderEvent => ({
  kind: "add-topic",
  topic,
  program,
});
export const remove = (topic: string, program = 0): ServiceOrderEvent => ({
  kind: "remove-topic",
  topic,
  program,
});
export const deny = (topic: string): ServiceOrderEvent => ({ kind: "deny-topic", topic });
export const restore = (
  checkpoint: number,
  stores: Store[],
  fresh: Store[] = [],
  id = 100
): ServiceOrderEvent => ({ kind: "restore", checkpoint, stores, fresh, id });

/** @internal The store comes back empty under each of these new identities, and each time a heartbeat finds it. */
export const recoveries = (store: Store, from: number, to: number): ServiceOrderEvent[] =>
  Array.from({ length: to - from + 1 }, (_, index) => [
    restore(0, [store], [store], from + index),
    beat(),
  ]).flat();
