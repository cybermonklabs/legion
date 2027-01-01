import type { ReactNode } from "react";

import { kbdHint, textMutedOnSurface } from "../../theme/shell-classes";
import { keyTokens } from "./keymap";

const kbdClass = `rounded px-1.5 py-0.5 font-mono text-xs font-medium ${kbdHint}`;

export function KeyHints({ keys }: { keys: readonly string[] }): ReactNode {
  const first = keys[0];
  const last = keys[keys.length - 1];
  const consecutive =
    keys.length > 2 &&
    first !== undefined &&
    last !== undefined &&
    keys.every(
      (key, index) => key.length === 1 && key.charCodeAt(0) === first.charCodeAt(0) + index
    );
  if (consecutive) {
    return (
      <span className="flex shrink-0 items-center gap-1">
        <kbd className={kbdClass}>{first}</kbd>
        <span className={`text-xs ${textMutedOnSurface}`}>–</span>
        <kbd className={kbdClass}>{last}</kbd>
      </span>
    );
  }
  return (
    <span className="flex shrink-0 items-center gap-2">
      {keys.map((chord, alternative) => (
        <span className="flex items-center gap-1" key={chord}>
          {alternative === 0 ? null : <span className={`text-xs ${textMutedOnSurface}`}>or</span>}
          {keyTokens(chord).map((token, position) => (
            <kbd
              className={kbdClass}
              // biome-ignore lint/suspicious/noArrayIndexKey: a chord can repeat a key (g g), and its place tells the two apart.
              key={`${position}:${token}`}
            >
              {token}
            </kbd>
          ))}
        </span>
      ))}
    </span>
  );
}
