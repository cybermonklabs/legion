import { ChoiceChips, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { CONTROL } from "../../../components/control-names";
import { pageChrome } from "../page-structure";
import { THREADS_WORDS } from "../page-words";

export type ThreadChoice = keyof typeof THREADS_WORDS.choices;

const CHOICE_ORDER: readonly ThreadChoice[] = ["mine", "waiting", "all", "agents"];

const CHOICES = CHOICE_ORDER.map((value) => ({
  label: THREADS_WORDS.choices[value],
  marks: { ...pageChrome, "data-control": CONTROL.chip },
  value,
}));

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
      <ChoiceChips
        choices={CHOICES}
        marks={{ "data-thread-choices": "" }}
        onChange={onChoose}
        value={choice}
      />
    </PaletteScope>
  );
}
