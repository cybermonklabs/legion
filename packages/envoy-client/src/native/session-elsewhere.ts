import { ask } from "./wait";

/** A call that names a mailbox, by its kind. */
export interface Naming {
  readonly kind: "mail" | "receipt" | "refuse";
  readonly store: string;
}

/** The pause of the calls that name one mailbox, after the service has answered one of them with another mailbox. */
interface Elsewhere extends Naming {
  readonly tries: number;
  readonly until: number;
  /** How many calls had gone out when the pause last grew. */
  readonly calls: number;
}

export type Elsewheres = readonly Elsewhere[];

function isOf(naming: Naming | undefined): (one: Naming) => boolean {
  return ({ kind, store }) => kind === naming?.kind && store === naming.store;
}

/** Calls that were out together make the pause grow once. */
export function heardElsewhere(
  state: Elsewheres,
  { kind, store }: Naming,
  call: number,
  calls: number,
  now: number,
  random: () => number
): Elsewheres {
  const before = state.find(isOf({ kind, store }));
  const isAgain = before !== undefined && call <= before.calls;
  const tries = (before?.tries ?? 0) - (isAgain ? 1 : 0);
  const wait = ask(call, now, random, { since: now, missingSince: now, tries, until: now }, 30_000);
  const next: Elsewhere = {
    kind,
    store,
    tries: wait.tries,
    until: wait.until,
    calls: isAgain ? before.calls : calls,
  };
  return [...state.filter((one) => one !== before), next];
}

export function elsewhereUntil(state: Elsewheres, naming: Naming | undefined): number {
  return state.find(isOf(naming))?.until ?? -Infinity;
}

/** A call that names this mailbox has an answer that says how it went. */
export function answeredHere(state: Elsewheres, naming: Naming): Elsewheres {
  const isIt = isOf(naming);
  return state.filter((one) => !isIt(one));
}

/**
 * After a new connection a receipt and a refusal go at once, one time, and their pauses go on growing. The first read
 * goes at once without a name, so the pause of the reads that name a mailbox runs on.
 */
export function reconnect(state: Elsewheres, now: number): Elsewheres {
  return state.map((one) =>
    one.kind === "mail" ? one : { ...one, until: Math.min(one.until, now) }
  );
}
