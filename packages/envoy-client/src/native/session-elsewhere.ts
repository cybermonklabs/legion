import { repeatPause } from "./wait";

export interface Naming {
  readonly kind: "mail" | "receipt" | "refuse";
  readonly store: string;
}

interface Elsewhere extends Naming {
  readonly tries: number;
  readonly until: number;
  readonly calls: number;
  /** One call may go before `until`: the first one after a new connection. */
  readonly isFree?: true;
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
  const tries = (before?.tries ?? 0) + (isAgain ? 0 : 1);
  const next: Elsewhere = {
    kind,
    store,
    tries,
    until: now + repeatPause(tries, random),
    calls: isAgain ? before.calls : calls,
  };
  return [...state.filter((one) => one !== before), next];
}

export function elsewhereUntil(state: Elsewheres, naming: Naming | undefined): number {
  const one = state.find(isOf(naming));
  return one === undefined || one.isFree ? -Infinity : one.until;
}

export function named(state: Elsewheres, naming: Naming): Elsewheres {
  const isIt = isOf(naming);
  return state.map((one) => {
    const { isFree, ...rest } = one;
    return isIt(one) ? rest : one;
  });
}

export function answeredHere(state: Elsewheres, naming: Naming): Elsewheres {
  const isIt = isOf(naming);
  return state.filter((one) => !isIt(one));
}

export function reconnect(state: Elsewheres): Elsewheres {
  return state.map((one) => (one.kind === "mail" ? one : { ...one, isFree: true }));
}
