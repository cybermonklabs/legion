import type { ReactNode } from "react";

import { pageComposer, pageComposerControl } from "../../theme/classes";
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
    <button
      aria-pressed={kind === choice.kind}
      className={`${pageComposer.chip} ${pageComposerControl} ${
        kind === choice.kind ? pageComposer.chipOn[choice.kind] : pageComposer.chipOff[choice.kind]
      }`}
      data-composer-kind={choice.kind}
      key={choice.kind}
      onClick={() => onKindChange?.(choice.kind)}
      type="button"
    >
      {choice.label}
    </button>
  ));
}
