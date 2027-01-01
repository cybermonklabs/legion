export type OpenPlace = "bar" | "panel";

const listeners = new Set<() => void>();

let asked: { readonly id: string; readonly place: OpenPlace } | undefined;

function told(): void {
  for (const listener of listeners) listener();
}

export function askOpenRun(id: string, place: OpenPlace): void {
  if (asked?.id === id && asked.place === place) return;
  asked = { id, place };
  told();
}

export function openRunAsked(place: OpenPlace): string | undefined {
  return asked?.place === place ? asked.id : undefined;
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

export function runGoingOn(id: string | undefined): void {
  going = id;
}

export function openGoingRun(): void {
  if (going !== undefined) askOpenRun(going, "bar");
}
