export const NOTHING_KEPT: readonly string[] = [];

export interface SentText {
  readonly text: string;
  readonly state: "out" | "landed" | "unknown";
}

export type WriteAnswer = "landed" | "refused" | "unknown";

export interface FieldStand {
  readonly base: string;
  readonly sent: readonly SentText[];
  readonly kept: readonly string[];
  readonly made: string;
}

export interface Arrival extends FieldStand {
  readonly take: boolean;
}

function without(kept: readonly string[], text: string): readonly string[] {
  return kept.includes(text) ? kept.filter((one) => one !== text) : kept;
}

export function arrival(server: string, held: string, stand: FieldStand): Arrival {
  const kept = without(stand.kept, server);
  const own = stand.sent.findIndex((one) => one.text === server);
  if (own !== -1) {
    const sent = stand.sent.slice(own + 1);
    const base = sent.at(-1)?.text ?? (held === stand.base ? stand.base : server);
    return { base, kept, made: held === base ? base : stand.made, sent, take: false };
  }
  if (server === held) return { base: server, kept, made: server, sent: [], take: false };
  if (server === stand.base) return { ...stand, kept, take: false };
  const holding = held !== stand.base || stand.sent.some((one) => one.state === "out");
  return {
    base: server,
    kept: holding ? [held, ...without(kept, held)] : kept,
    made: server,
    sent: [],
    take: true,
  };
}

export function answered(
  sent: readonly SentText[],
  entry: SentText,
  answer: WriteAnswer
): readonly SentText[] {
  const at = sent.indexOf(entry);
  if (at === -1) return sent;
  if (answer === "refused") return [...sent.slice(0, at), ...sent.slice(at + 1)];
  return sent.map((one, place) => (place === at ? { ...one, state: answer } : one));
}

export function usedOn(
  text: string,
  kept: readonly string[],
  madeOn: (text: string) => string | undefined
): string | undefined {
  const passed = new Set([text]);
  let on = madeOn(text);
  while (on !== undefined && kept.includes(on) && !passed.has(on)) {
    passed.add(on);
    const below = madeOn(on);
    if (below === undefined) break;
    on = below;
  }
  return on;
}
