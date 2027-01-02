import type { LinesShown } from "./tree-line-store";
import { holdsNoWords, type Line, unsaved } from "./tree-lines";

const WORDS: Readonly<Record<string, true>> = {
  guess: true,
  negative: true,
  text: true,
  typed: true,
};

function sameBesideWords(before: Line, after: Line): boolean {
  if (holdsNoWords(before) !== holdsNoWords(after) || unsaved(before) !== unsaved(after)) {
    return false;
  }
  if ((before.text.trim() === "") !== (after.text.trim() === "")) return false;
  for (const field of new Set([...Object.keys(before), ...Object.keys(after)])) {
    if (Object.hasOwn(WORDS, field)) continue;
    if (Reflect.get(before, field) !== Reflect.get(after, field)) return false;
  }
  return true;
}

function onlyWordsOfLive(live: string, before: readonly Line[], after: readonly Line[]): boolean {
  if (before.length !== after.length) return false;
  let typed = false;
  for (const [at, line] of before.entries()) {
    const now = after[at];
    if (line === now) continue;
    if (now === undefined || line.key !== live || now.key !== live) return false;
    if (!sameBesideWords(line, now)) return false;
    typed = true;
  }
  return typed;
}

const SHAPE_OFF =
  typeof window !== "undefined" && window.localStorage.getItem("typing-time-shape") === "off";

export function linesShape(
  snapshot: () => LinesShown,
  liveNow: () => string | null,
  isHeld: () => boolean
): () => LinesShown {
  let read: LinesShown | undefined;
  let readLive: string | null = null;
  let shaped: LinesShown | undefined;
  return () => {
    if (SHAPE_OFF) return snapshot();
    const now = snapshot();
    const live = liveNow();
    if (shaped !== undefined && now === read && live === readLive) return shaped;
    const holds =
      shaped !== undefined &&
      live !== null &&
      isHeld() &&
      live === readLive &&
      now.answered === shaped.answered &&
      now.sending === shaped.sending &&
      onlyWordsOfLive(live, shaped.lines, now.lines);
    read = now;
    readLive = live;
    if (!holds) shaped = now;
    return shaped ?? now;
  };
}
