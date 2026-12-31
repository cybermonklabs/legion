import { expect } from "bun:test";
import type { Mode, ServiceOrderEvent, ServiceOrderFinding } from "./service-order-events";
import { replayServiceOrder } from "./service-order-search";

interface JudgedOrder {
  readonly events: ServiceOrderEvent[];
  readonly mode?: Mode;
}

interface FaultyOrder extends JudgedOrder {
  readonly check: ServiceOrderFinding["check"];
  readonly plant: () => unknown;
}

export type CleanOrder = JudgedOrder & { readonly name: string };
export type PlantedFault = FaultyOrder & { readonly name: string };

export async function findsNothing({ events, mode = "fanout-events" }: JudgedOrder): Promise<void> {
  expect(await replayServiceOrder(events, mode)).toMatchObject({ findings: [], invalid: false });
}

/** @internal The right service breaks no statement. With the fault the last event of the order breaks this one, and no other. */
export async function findsFault({ check, plant, ...order }: FaultyOrder): Promise<void> {
  await findsNothing(order);
  plant();
  await findsNothing({ ...order, events: order.events.slice(0, -1) });
  const { findings } = await replayServiceOrder(order.events, order.mode ?? "fanout-events");
  expect(findings.map((finding) => finding.check)).toEqual([check]);
}
