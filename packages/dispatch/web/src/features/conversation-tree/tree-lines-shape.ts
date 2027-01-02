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
  if (before.typed?.left !== after.typed?.left) return false;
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

export function linesShape(snapshot: () => LinesShown, live: string | null): () => LinesShown {
  let shaped: LinesShown | undefined;
  return () => {
    const now = snapshot();
    if (
      shaped === undefined ||
      live === null ||
      now.answered !== shaped.answered ||
      now.sending !== shaped.sending ||
      !onlyWordsOfLive(live, shaped.lines, now.lines)
    ) {
      shaped = now;
    }
    return shaped;
  };
}
