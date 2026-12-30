import {
  checked,
  choose,
  type Mode,
  opening,
  random,
  reduceEvents,
  type ServiceOrderEvent,
  type ServiceOrderFinding,
  type ServiceOrderOptions,
  type ServiceOrderResult,
  text,
} from "./service-order-events";
import { Order } from "./service-order-play";

export async function replayServiceOrder(
  events: readonly ServiceOrderEvent[],
  mode: Mode = "public",
  check?: ServiceOrderFinding["check"]
): Promise<ServiceOrderResult & { readonly undecided: boolean }> {
  const order = new Order(mode);
  for (const event of events) {
    const result = await order.step(event);
    const findings =
      check === undefined
        ? result.findings
        : result.findings.filter((finding) => finding.check === check);
    if (result.invalid || findings.length > 0) return { ...result, findings, undecided: false };
  }
  return { findings: [], invalid: false, undecided: order.lists.isOpen(order.moment) };
}

export async function reduceServiceOrder(
  events: readonly ServiceOrderEvent[],
  mode: Mode,
  check: ServiceOrderFinding["check"]
) {
  return reduceEvents(events, async (candidate) => {
    const result = await replayServiceOrder(candidate, mode, check);
    return !result.invalid && result.findings.some((finding) => finding.check === check);
  });
}

/** @internal Throws on the first order that breaks a statement, with its seed. An order is undecided where the log, the records and
 * fan-out's store have all lost a confirmed list under their own identities: nobody can tell that. */
export async function searchServiceOrders(
  options: ServiceOrderOptions
): Promise<{ readonly played: number; readonly undecided: number }> {
  const { seed, count, steps, mode } = checked(options);
  let undecided = 0;
  for (let offset = 0; offset < count; offset += 1) {
    const current = (seed + offset) >>> 0;
    const pick = random(current);
    const order = new Order(mode);
    const events: ServiceOrderEvent[] = [];
    let ending: ServiceOrderEvent[] = [];
    for (let index = 0; index < steps + ending.length; index += 1) {
      const state = {
        mode,
        programs: order.callers.length,
        behind: order.behind,
        checkpoints: [...order.checkpoints.keys()],
        last: events.at(-1),
      };
      const event =
        index < steps ? (opening[index] ?? choose(state, pick, index + 2)) : ending[index - steps];
      if (event === undefined) break;
      events.push(event);
      const { invalid, findings } = await order.step(event);
      if (invalid) throw new Error(`impossible event: ${text(event)}`);
      const eligible =
        options.check === undefined
          ? findings
          : findings.filter(({ check }) => check === options.check);
      const first = eligible.find(({ check }) => check !== "execution") ?? eligible[0];
      if (first !== undefined) {
        const reduced = await reduceServiceOrder(events, mode, first.check);
        const failure = await replayServiceOrder(reduced, mode, first.check);
        throw new Error(
          `service order seed=${current} mode=${mode}\n${text(failure.findings)}\nevents=${text(events)}\nreduced=${text(reduced)}`
        );
      }
      if (index === steps - 1) ending = order.ending(steps + 2);
    }
    if (order.lists.isOpen(order.moment)) undecided += 1;
  }
  return { played: count, undecided };
}
