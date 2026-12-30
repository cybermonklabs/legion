import { ask } from "./wait";

export interface Naming {
  readonly kind: "mail" | "receipt" | "refuse";
  readonly store: string;
}

interface Elsewhere extends Naming {
  readonly tries: number;
  readonly until: number;
  readonly calls: number;
}

export type Elsewheres = readonly Elsewhere[];

function isOf(naming: Naming | undefined): (one: Naming) => boolean {
  return ({ kind, store }) => kind === naming?.kind && store === naming.store;
}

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

export function answeredHere(state: Elsewheres, naming: Naming): Elsewheres {
  const isIt = isOf(naming);
  return state.filter((one) => !isIt(one));
}

export function reconnect(state: Elsewheres, now: number): Elsewheres {
  return state.map((one) =>
    one.kind === "mail" ? one : { ...one, until: Math.min(one.until, now) }
  );
}
