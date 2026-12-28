import { Kbd } from "@legion/design/ui";
import type { ReactNode } from "react";

import { textPrimaryOnSurface } from "../../../theme/classes";

export function DoRowWords({
  active,
  words,
}: {
  readonly active: boolean;
  readonly words: string;
}): ReactNode {
  return (
    <>
      <span className={`min-w-0 truncate text-sm ${textPrimaryOnSurface}`}>
        <span className="font-semibold">Do:</span> {words}
      </span>
      {active ? (
        <span className="hidden shrink-0 pointer-fine:inline-flex">
          <Kbd>Enter</Kbd>
        </span>
      ) : null}
    </>
  );
}
