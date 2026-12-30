import { MailboxOrder } from "./mailbox-orders";

const EVENTS = {
  "a message is stored": (one) => one.sends(one.service.stores()),
  "a message is stored by an older list": (one) =>
    one.service.list > 1n && one.sends(one.service.stores(undefined, one.service.list - 1n)),
  "the last message is copied again": (one) => one.sends(one.service.storesAgain("last")),
  "the first message is copied again": (one) => one.sends(one.service.storesAgain("first")),
  "a lost message is copied again": (one) => one.sends(one.service.storesLost()),
  "fan-out stores a gap": (one) => one.sends(one.service.storesGap()),
  "a copy is hidden": (one) => one.service.hides(true),
  "a hidden copy comes to light": (one) => one.service.hides(false),
  "another program confirms one": (one) => one.service.confirmsElsewhere("one"),
  "another program confirms all": (one) => one.service.confirmsElsewhere("all"),
  "another program confirms the gaps": (one) => one.service.confirmsGapsElsewhere(),
  "the records are restored": (one) => one.service.restoresRecords(),
  "the mailboxes are restored": (one) => one.service.restoresMailboxes(),
  "the log is restored": (one) => one.service.restoresLog(),
  "a copy of the mailbox before comes late": (one) => one.sends(one.service.late),
  "a live copy arrives": (one) => one.arrives(),
  "a live copy is lost": (one) => one.loses(),
  "the read is asked": (one) => one.openReads === 0 && one.asks(),
  "the read is asked once more": (one) =>
    one.openReads === 1 && one.passes(30_000) && (one.asks() || true),
  "the read is judged": (one) => one.judges("whole"),
  "the read is judged as far as a copy": (one) => one.judges("waits before a copy"),
  "the read is judged with a wait of thirty days": (one) => one.judges("waits long before a copy"),
  "the read is judged by a server that is behind": (one) => one.judges("behind"),
  "the read is answered": (one) => one.answers(0),
  "the newer read is answered": (one) => one.openReads > 1 && one.answers(1),
  "the host handles the first": (one) => one.says("handled", 0),
  "the host handles the last": (one) => one.says("handled", -1),
  "the host puts off the first": (one) => one.says("not now", 0),
  "the host puts off the last": (one) => one.says("not now", -1),
  "the host can never take the first": (one) => one.says("never", 0),
  "the host is slow from now on": (one) => one.host.slows(),
  "the refusal is answered": (one) => one.refusalIsAnswered(),
  "the receipt is asked": (one) => one.sendsReceipt(),
  "the receipt reaches the service": (one) => one.receiptReaches(false),
  "the receipt reaches a service that holds the place back": (one) => one.receiptReaches(true),
  "the receipt is answered": (one) => one.receiptIsAnswered(),
  "the receipt is lost": (one) => one.receiptIsLost(),
  "a heartbeat is answered": (one) => one.beats(),
  "the connection breaks": (one) => one.breaks(),
  "the rights change": (one) => one.changesRights(),
  "a lost list is stored again": (one) => one.recoversList(),
  "five seconds pass": (one) => one.passes(5_000),
  "a day passes": (one) => one.passes(24 * 60 * 60_000),
} satisfies Record<string, (one: MailboxOrder) => boolean>;

export type Event = keyof typeof EVENTS;

const ALL = Object.keys(EVENTS) as Event[];

const ONWARD: readonly Event[] = [
  "a message is stored",
  "a live copy arrives",
  "the read is asked",
  "the read is judged",
  "the read is answered",
  "the host handles the first",
  "the host handles the last",
  "the receipt is asked",
  "the receipt reaches the service",
  "the receipt is answered",
];

/** The first order that breaks a statement, and the shortest one within it that does so too. */
export interface Find {
  readonly seed: number;
  readonly fault: string;
  readonly order: readonly Event[];
}

/** Which orders are drawn: `count` of them from `seed` on, each with `steps` events. */
export interface Draw {
  readonly seed: number;
  readonly count: number;
  readonly steps: number;
}

function random(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

/** The part of a fault that names its statement. */
export function statementOf(fault: string): string {
  return fault.slice(0, fault.indexOf(":"));
}

function happens(one: MailboxOrder, event: Event): boolean {
  const isPossible = EVENTS[event](one);
  if (isPossible) one.passes(1);
  return isPossible || one.faults.length > 0;
}

/** The faults of an order that is played and heals, or undefined for one that cannot happen. */
export function played(order: readonly Event[]): readonly string[] | undefined {
  const one = new MailboxOrder();
  for (const event of order) {
    if (!happens(one, event)) return undefined;
    if (one.faults.length > 0) return one.faults;
  }
  one.heals();
  return one.faults;
}

/** As `played`, but an order that cannot happen has no fault. */
export function faultsOf(order: readonly Event[]): readonly string[] {
  return played(order) ?? [];
}

function reduced(order: readonly Event[], fault: string): readonly Event[] {
  const statement = statementOf(fault);
  let best = order;
  for (let at = 0; at < best.length; ) {
    const shorter = best.filter((_event, index) => index !== at);
    if (faultsOf(shorter).some((other) => statementOf(other) === statement)) {
      best = shorter;
      at = 0;
    } else at += 1;
  }
  return best;
}

function drawn(seed: number, steps: number): { order: Event[]; first?: string } {
  const pick = random(seed);
  const trouble = ALL.filter(() => pick() < 0.3);
  const isSlow = trouble.includes("the host is slow from now on");
  const onward = ONWARD.filter((event) => !isSlow || !event.startsWith("the host handles"));
  const one = new MailboxOrder();
  const order: Event[] = pick() < 0.2 ? ["a message is stored", "the mailboxes are restored"] : [];
  for (const event of order) happens(one, event);
  while (order.length < steps && one.faults.length === 0) {
    const events = pick() < 0.6 ? onward : trouble;
    const event = events[Math.floor(pick() * events.length)];
    if (event !== undefined && happens(one, event)) order.push(event);
  }
  if (one.faults.length === 0) one.heals();
  return { order, first: one.faults[0] };
}

/**
 * Each order that breaks a statement, with the first fault that it shows. An order draws a few kinds of trouble and no
 * others, so that rare ones meet. In some the host is slow, so that old copies are still open when a new page comes, and
 * some begin with a mailbox that was restored, so that a late copy names one that the library never read.
 */
export function* findMailbox({ seed, count, steps }: Draw): Generator<Find> {
  for (let offset = 0; offset < count; offset += 1) {
    const { order, first } = drawn(seed + offset, steps);
    if (first === undefined) continue;
    const short = reduced(order, first);
    const fault = faultsOf(short).find((other) => statementOf(other) === statementOf(first));
    yield { seed: seed + offset, fault: fault ?? first, order: short };
  }
}

/** The shortest order for each statement that is broken. */
export function searchMailbox(draw: Draw): ReadonlyMap<string, readonly Event[]> {
  const found = new Map<string, Find>();
  for (const find of findMailbox(draw)) {
    const statement = statementOf(find.fault);
    if (find.order.length < (found.get(statement)?.order.length ?? Infinity))
      found.set(statement, find);
  }
  return new Map(
    [...found.values()].map(({ seed, fault, order }) => [`${fault} [${seed}]`, order])
  );
}
