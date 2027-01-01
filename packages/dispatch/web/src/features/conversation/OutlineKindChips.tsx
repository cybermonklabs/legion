import { Sign } from "@legion/design/forms";
import type { ReactNode } from "react";

import { Chip } from "../../components/Chip";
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
  return kinds.map((choice) => (
    <Chip
      hooks={{ "data-composer-kind": choice.kind }}
      key={choice.kind}
      onClick={() => onKindChange?.(choice.kind)}
      pageShape={{ composerKind: choice.kind }}
      selected={kind === choice.kind}
    >
      <Sign sign={choice.label.sign} />
      <span {...page?.pageChrome}>{choice.label.words}</span>
    </Chip>
  ));
}
