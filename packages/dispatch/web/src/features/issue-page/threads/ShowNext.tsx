import type { ReactNode } from "react";

import { heldPress } from "../../../components/held-press";
import { PageButton } from "../PageButton";
import { authorText } from "../page-structure";
import { DASHBOARD_WORDS } from "../page-words";

export function ShowNext({
  busy,
  left,
  onShow,
}: {
  readonly busy: boolean;
  readonly left: number;
  readonly onShow: () => void;
}): ReactNode {
  if (left <= 0) return null;
  return (
    <PageButton
      count={{ marks: authorText, unit: DASHBOARD_WORDS.left, value: left }}
      onClick={heldPress(busy, onShow).onClick}
      pending={busy}
      variant="secondary"
    >
      {DASHBOARD_WORDS.next_twenty}
    </PageButton>
  );
}
