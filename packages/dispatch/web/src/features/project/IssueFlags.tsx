import type { ReactNode } from "react";

import { AGENT_LIST_REFILLING } from "../../api/client";
import type { FieldMenuChoice, PickOneField } from "../../components/field-menu";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";

const ANY = "any";

const ONLY = "only";

const FLAG_CHOICES: readonly FieldMenuChoice[] = [
  { label: "Any", value: ANY },
  { label: "Only", value: ONLY },
];

export function flagField(
  id: string,
  label: string,
  on: boolean,
  set: (next: boolean) => void
): PickOneField {
  return {
    id,
    kind: "one",
    label,
    name: `Filter by ${label.toLowerCase()}`,
    onChange: (value) => set(value === ONLY),
    options: FLAG_CHOICES,
    value: on ? ONLY : ANY,
  };
}

export function UnclaimedUnchecked({
  reason,
}: {
  reason: "refilling" | "unreachable" | undefined;
}): ReactNode {
  if (reason === undefined) return null;
  return (
    <p
      className={`text-sm ${textSecondaryOnCanvas}`}
      data-testid="unclaimed-unchecked"
      role="status"
    >
      Couldn't check which claims have lapsed, so every claim counts as held:{" "}
      {reason === "refilling" ? AGENT_LIST_REFILLING : "Envoy listener unreachable."}
    </p>
  );
}
