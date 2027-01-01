import { Chip, CONTROL_WRAP, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { CONTROL } from "../../../components/control-names";
import { pageChrome } from "../page-structure";
import { THREADS_WORDS } from "../page-words";

export type ThreadChoice = keyof typeof THREADS_WORDS.choices;

const CHOICE_ORDER: readonly ThreadChoice[] = ["mine", "waiting", "all", "agents"];

export const FIRST_CHOICE: ThreadChoice = "all";

export function ThreadChoices({
  choice,
  onChoose,
}: {
  readonly choice: ThreadChoice;
  readonly onChoose: (next: ThreadChoice) => void;
}): ReactNode {
  return (
    <PaletteScope name="page">
      <div className={`${CONTROL_WRAP} min-w-0`} data-thread-choices="">
        {CHOICE_ORDER.map((one) => (
          <Chip
            {...pageChrome}
            data-control={CONTROL.chip}
            key={one}
            label={THREADS_WORDS.choices[one]}
            onClick={() => onChoose(one)}
            selected={one === choice}
            size="page"
          />
        ))}
      </div>
    </PaletteScope>
  );
}
