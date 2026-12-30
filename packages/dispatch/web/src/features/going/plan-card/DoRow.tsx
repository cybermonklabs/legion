import { Kbd } from "@legion/design/ui";
import type { ReactNode } from "react";

import { textPrimaryOnSurface } from "../../../theme/classes";
import { textMutedOnSurface } from "../../../theme/shell-classes";

export function Sparkle(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className={`size-3 shrink-0 ${textMutedOnSurface}`}
      fill="currentColor"
      viewBox="0 0 16 16"
    >
      <path d="M8 0C8.6 4.6 11.4 7.4 16 8C11.4 8.6 8.6 11.4 8 16C7.4 11.4 4.6 8.6 0 8C4.6 7.4 7.4 4.6 8 0Z" />
    </svg>
  );
}

export function StepWords({
  active,
  verb,
  words,
}: {
  readonly active: boolean;
  readonly verb: string;
  readonly words: string;
}): ReactNode {
  return (
    <>
      <Sparkle />
      <span className={`min-w-0 flex-1 truncate text-sm ${textPrimaryOnSurface}`}>
        <span className="font-semibold">{verb}:</span> {words}
      </span>
      {active ? (
        <span className="hidden shrink-0 pointer-fine:inline-flex">
          <Kbd>Enter</Kbd>
        </span>
      ) : null}
    </>
  );
}
