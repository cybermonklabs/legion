import type { ReactNode } from "react";

import { Chip } from "../../components/Chip";
import { pageChrome } from "../issue-page/page-structure";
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
  return kinds.map((choice) => (
    <Chip
      hooks={{ "data-composer-kind": choice.kind }}
      key={choice.kind}
      onClick={() => onKindChange?.(choice.kind)}
      pageShape={{ composerKind: choice.kind }}
      selected={kind === choice.kind}
    >
      <span aria-hidden="true">{choice.label.mark}</span>
      <span {...pageChrome}>{choice.label.words}</span>
    </Chip>
  ));
}
