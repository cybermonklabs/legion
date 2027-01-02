import { Chip, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { CONTROL } from "../../components/control-names";
import { usePageWords } from "../../components/tooltips";
import type { ComposerKind } from "./composer-model";
import type { OutlineKind } from "./MentionComposer";

export function OutlineKindChips({
  kind,
  kinds,
  onKindChange,
}: {
  readonly kind: ComposerKind;
  readonly kinds: readonly OutlineKind[];
  readonly onKindChange?: (kind: ComposerKind) => void;
}): ReactNode {
  const page = usePageWords();
  return (
    <PaletteScope name={page === null ? null : "page"}>
      {kinds.map((choice) => (
        <span
          className="flex max-[761px]:hidden max-[761px]:group-focus-within:flex"
          key={choice.kind}
          {...page?.pageChrome}
        >
          <Chip
            aria-label={choice.label.words}
            data-composer-kind={choice.kind}
            data-control={CONTROL.chip}
            label={`${choice.label.mark} ${choice.label.words}`}
            onClick={() => onKindChange?.(choice.kind)}
            selected={kind === choice.kind}
            size="page"
            tone={choice.kind === "ask" ? "question" : "neutral"}
          />
        </span>
      ))}
    </PaletteScope>
  );
}
