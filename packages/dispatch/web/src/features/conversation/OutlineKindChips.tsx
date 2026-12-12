import { Chip } from "@legion/design/components/Chip";
import type { ReactNode } from "react";
import { pageComposer } from "../../theme/classes";
import type { ComposerKind } from "./composer-model";

export function OutlineKindChips({
  kind,
  kinds,
  onKindChange,
}: {
  readonly kind: ComposerKind;
  readonly kinds: readonly {
    readonly kind: Exclude<ComposerKind, "suggestion">;
    readonly label: ReactNode;
  }[];
  readonly onKindChange?: (kind: ComposerKind) => void;
}): ReactNode {
  return kinds.map((choice) => (
    <Chip
      hooks={{ "data-composer-kind": choice.kind }}
      key={choice.kind}
      onClick={() => onKindChange?.(choice.kind)}
      pageShape={{
        composerColours: {
          off: pageComposer.chipOff[choice.kind],
          on: pageComposer.chipOn[choice.kind],
        },
      }}
      selected={kind === choice.kind}
    >
      {choice.label}
    </Chip>
  ));
}
