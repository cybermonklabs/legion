import { ALL, EVENTS, type Event, ONWARD } from "./mailbox-order-events";
import type { MailboxHost } from "./mailbox-order-host";
import type { MailboxLibrary } from "./mailbox-order-library";
import type { Statement } from "./mailbox-order-statements";
import { MailboxOrder } from "./mailbox-orders";
import { scatteredFrom } from "./random";
import { shorterOrder } from "./shorter-order";

const SHORTENED_MAX = 2;

const STARTS: readonly (readonly Event[])[] = [
  ["a message is stored", "the mailboxes are restored"],
  [
    "a message is stored",
    "a message is stored",
    "the read is asked",
    "the read is judged",
    "the read is answered",
  ],
];

interface Find {
  readonly seed: number;
  readonly fault: string;
  readonly order: readonly Event[];
}

export interface Draw {
  readonly seed: number;
  readonly count: number;
  readonly steps: number;
}

export interface Trial {
  readonly library?: () => MailboxLibrary;
  readonly skips?: ReadonlySet<Statement>;
  readonly host?: () => MailboxHost;
}

export function statementOf(fault: string): string {
  return fault.slice(0, fault.indexOf(":"));
}

function happens(one: MailboxOrder, event: Event): boolean {
  const isPossible = EVENTS[event](one);
  if (isPossible) one.passes(1);
  return isPossible || one.faults.length > 0;
}

export function played(
  order: readonly Event[],
  { library, skips, host }: Trial = {}
): readonly string[] | undefined {
  const one = new MailboxOrder(library?.(), skips, host?.());
  for (const event of order) {
    if (!happens(one, event)) return undefined;
    if (one.faults.length > 0) return one.faults;
  }
  one.heals();
  return one.faults;
}

export function faultsOf(order: readonly Event[], trial?: Trial): readonly string[] {
  return played(order, trial) ?? [];
}

export function reduced(order: readonly Event[], fault: string, trial?: Trial): readonly Event[] {
  const statement = statementOf(fault);
  return shorterOrder(order, (events) =>
    faultsOf(events, trial).some((other) => statementOf(other) === statement) ? events : undefined
  );
}

function drawn(seed: number, steps: number, { library, skips, host }: Trial) {
  const pick = scatteredFrom(seed);
  const share = pick() < 0.5 ? 0.12 : 0.3;
  const trouble = ALL.filter(() => pick() < share);
  const isSlow = trouble.includes("the host is slow from now on");
  const onward = ONWARD.filter((event) => !isSlow || !event.startsWith("the host handles"));
  const one = new MailboxOrder(library?.(), skips, host?.());
  const order: Event[] = [...(STARTS[Math.floor(pick() * STARTS.length * 3)] ?? [])];
  for (const event of order) happens(one, event);
  while (order.length < steps && one.faults.length === 0) {
    const events = trouble.length === 0 || pick() < 0.6 ? onward : trouble;
    const event = events[Math.floor(pick() * events.length)];
    if (event !== undefined && happens(one, event)) order.push(event);
  }
  if (one.faults.length === 0) one.heals();
  return { order, fault: one.faults[0] };
}

export function* findMailbox({ seed, count, steps }: Draw, trial: Trial = {}): Generator<Find> {
  for (let at = seed; at < seed + count; at += 1) {
    const { order, fault } = drawn(at, steps, trial);
    if (fault !== undefined) yield { seed: at, fault, order };
  }
}

export function searchMailbox(draw: Draw, trial?: Trial): ReadonlyMap<string, readonly Event[]> {
  const found = new Map<string, Find[]>();
  for (const find of findMailbox(draw, trial)) {
    const statement = statementOf(find.fault);
    const finds = found.get(statement) ?? [];
    if (finds.length < SHORTENED_MAX)
      found.set(statement, [...finds, { ...find, order: reduced(find.order, find.fault, trial) }]);
  }
  return new Map(
    [...found.values()].map((finds) => {
      const { seed, fault, order } = finds.reduce((best, find) =>
        find.order.length < best.order.length ? find : best
      );
      return [`${fault} [${seed}]`, order];
    })
  );
}
