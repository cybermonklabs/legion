import { Kbd } from "@legion/design/ui";
import type { ReactNode } from "react";
import { keyTokens } from "../../hooks/keymap";
import { textMutedOnSurfaceMuted } from "../../theme/shell-classes";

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
        <Kbd>{first}</Kbd>
        <span className={`text-xs ${textMutedOnSurfaceMuted}`}>–</span>
        <Kbd>{last}</Kbd>
      </span>
    );
  }
  return (
    <span className="flex shrink-0 items-center gap-2">
      {keys.map((chord, alternative) => (
        <span className="flex items-center gap-1" key={chord}>
          {alternative === 0 ? null : (
            <span className={`text-xs ${textMutedOnSurfaceMuted}`}>or</span>
          )}
          {keyTokens(chord).map((token, position) => (
            <Kbd
              // biome-ignore lint/suspicious/noArrayIndexKey: a chord can repeat a key (g g), and its place tells the two apart.
              key={`${position}:${token}`}
            >
              {token}
            </Kbd>
          ))}
        </span>
      ))}
    </span>
  );
}
