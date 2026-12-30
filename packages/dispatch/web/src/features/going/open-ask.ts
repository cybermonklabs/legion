const listeners = new Set<() => void>();

let asked: string | undefined;

function told(): void {
  for (const listener of listeners) listener();
}

export function askOpenRun(id: string): void {
  if (asked === id) return;
  asked = id;
  told();
}

export function openRunAsked(): string | undefined {
  return asked;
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
