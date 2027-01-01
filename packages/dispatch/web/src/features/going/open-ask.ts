export type OpenPlace = "bar" | "panel";

const listeners = new Set<() => void>();

let asked: { readonly asNew: boolean; readonly id: string; readonly place: OpenPlace } | undefined;

function told(): void {
  for (const listener of listeners) listener();
}

export function askOpenRun(id: string, place: OpenPlace, asNew = false): void {
  if (asked?.id === id && asked.place === place && asked.asNew === asNew) return;
  asked = { asNew, id, place };
  told();
}

export function openRunAsked(place: OpenPlace): string | undefined {
  return asked?.place === place ? asked.id : undefined;
}

export function openAskedAsNew(): boolean {
  return asked?.asNew === true;
}

export function forgetOpenAsk(): void {
  if (asked === undefined) return;
  asked = undefined;
  told();
}

export function subscribeOpenAsk(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

let going: string | undefined;

let handBack: (() => string | undefined) | undefined;

export function runGoingOn(id: string | undefined): void {
  going = id;
}

export function panelHandsBack(give: (() => string | undefined) | undefined): void {
  handBack = give;
}

export function openGoingRun(): void {
  const back = handBack?.() ?? going;
  if (back !== undefined) askOpenRun(back, "bar");
}
