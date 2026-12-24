import type { ReactNode } from "react";

import { Chip } from "../../../components/Chip";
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
    <div className="flex min-w-0 flex-wrap gap-1.5" data-thread-choices="">
      {CHOICE_ORDER.map((one) => (
        <Chip key={one} onClick={() => onChoose(one)} pageShape="pill" selected={one === choice}>
          <span {...pageChrome}>{THREADS_WORDS.choices[one]}</span>
        </Chip>
      ))}
    </div>
  );
}
