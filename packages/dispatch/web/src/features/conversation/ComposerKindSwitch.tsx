import { SegmentedControl, type SegmentedControlProps } from "@legion/design/ui";
import type { ReactNode } from "react";

import { dangerText } from "../../theme/shell-classes";
import type { ComposerAnchor, ComposerKind, ComposerOwner } from "./composer-model";

export type KindRefusal = { markId: string | undefined; text: string };

export function ComposerKindSwitch({
  anchor,
  closed,
  editing,
  kind,
  kindRefusal,
  onKindChange,
  owner,
  setKindRefusal,
}: {
  readonly anchor: ComposerAnchor | undefined;
  readonly closed: boolean;
  readonly editing: boolean;
  readonly kind: ComposerKind;
  readonly kindRefusal: KindRefusal | undefined;
  readonly onKindChange: ((kind: ComposerKind) => string | undefined) | undefined;
  readonly owner: ComposerOwner;
  readonly setKindRefusal: (refusal: KindRefusal | undefined) => void;
}): ReactNode {
  if (onKindChange === undefined || editing || owner.kind === "session" || closed) return null;
  return (
    <>
      <SegmentedControl
        label="Kind"
        onChange={(next) => {
          const refused = onKindChange(next);
          setKindRefusal(
            refused === undefined || anchor === undefined
              ? undefined
              : { markId: anchor.mark_id, text: refused }
          );
        }}
        parts={KIND_PARTS}
        size="page"
        value={kind}
      />
      {}
      {kindRefusal === undefined || kindRefusal.markId !== anchor?.mark_id ? null : (
        <p className={`text-sm ${dangerText}`} role="status">
          {}
          {kindRefusal.text}
        </p>
      )}
    </>
  );
}

const KIND_PARTS: SegmentedControlProps<ComposerKind>["parts"] = [
  { label: "Comment", value: "comment" },
  { label: "Suggest", value: "suggestion" },
  { label: "Ask", value: "ask" },
];
