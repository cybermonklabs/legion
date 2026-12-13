import { Chip } from "@legion/design/components/Chip";
import type { ReactNode } from "react";
import type { TextMarks } from "../ask-body/ask-text";
import type { ComposerKind } from "./composer-model";

export interface OutlineKind {
  readonly kind: Exclude<ComposerKind, "suggestion">;
  readonly label: string;
  readonly mark: string;
  readonly labelMarks?: TextMarks["pageChrome"];
}

export function OutlineKindChips({
  kind,
  kinds,
  onKindChange,
}: {
  readonly kind: ComposerKind;
  readonly kinds: readonly OutlineKind[];
  readonly onKindChange?: (kind: ComposerKind) => void;
}): ReactNode {
  return kinds.map((choice) => (
    <Chip
      hooks={{ "data-composer-kind": choice.kind }}
      key={choice.kind}
      onClick={() => onKindChange?.(choice.kind)}
      selected={kind === choice.kind}
      size="narrow-or-short"
    >
      <span aria-hidden="true">{choice.mark}</span>
      <span {...choice.labelMarks}>{choice.label}</span>
    </Chip>
  ));
}
