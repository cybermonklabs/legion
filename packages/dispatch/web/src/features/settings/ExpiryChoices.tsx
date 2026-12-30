import type { ReactNode } from "react";

import { armHeldClick } from "../../components/held-press";
import { usePanelParts } from "../../components/panel-parts-store";
import { EXPIRY_CHOICES, type ExpiryChoice } from "./agent-token-expiry";

export function ExpiryChoices({
  choice,
  held,
  onChoose,
}: {
  choice: ExpiryChoice;
  held: boolean;
  onChoose: (choice: ExpiryChoice) => void;
}): ReactNode {
  const parts = usePanelParts();
  if (parts === undefined) throw new Error("the expiry choices are drawn before their script");
  const { Radio, RadioGroup } = parts;
  return (
    <RadioGroup<ExpiryChoice>
      label="Expires"
      onValueChange={onChoose}
      readOnly={held}
      value={choice}
    >
      {EXPIRY_CHOICES.map(({ id, label }) => (
        <Radio
          aria-disabled={held || undefined}
          key={id}
          label={label}
          onClick={held ? undefined : armHeldClick}
          value={id}
        />
      ))}
    </RadioGroup>
  );
}
