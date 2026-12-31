export type AskCardComponent = typeof import("./AskCard").AskCard;

export type AskCardWait = "loading" | "failed" | "retrying";

export type AskCardCode = AskCardComponent | AskCardWait;

let card: AskCardComponent | undefined;
let wait: AskCardWait = "loading";
const listeners = new Set<() => void>();

function told(): void {
  for (const listener of listeners) listener();
}

export function provideAskCard(loaded: AskCardComponent): void {
  if (card !== undefined) return;
  card = loaded;
  told();
}

export function setAskCardWait(next: AskCardWait): void {
  if (card !== undefined || wait === next) return;
  wait = next;
  told();
}

export function askCardNow(): AskCardCode {
  return card ?? wait;
}

export function heardAskCard(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}
