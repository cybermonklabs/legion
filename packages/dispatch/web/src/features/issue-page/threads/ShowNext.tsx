import type { ReactNode, Ref } from "react";

import { PageButton } from "../PageButton";
import { authorText, pressLine } from "../page-structure";
import { DASHBOARD_WORDS } from "../page-words";

export function ShowNext({
  busy,
  left,
  onShow,
  ref,
}: {
  readonly busy: boolean;
  readonly left: number;
  readonly onShow: () => void;
  readonly ref?: Ref<HTMLButtonElement>;
}): ReactNode {
  if (left <= 0) return null;
  return (
    <div className={`flex ${pressLine}`}>
      <PageButton
        count={{ marks: authorText, unit: DASHBOARD_WORDS.left, value: `${left}` }}
        onClick={onShow}
        pending={busy}
        ref={ref}
        variant="secondary"
        wrap
      >
        {DASHBOARD_WORDS.next_twenty}
      </PageButton>
    </div>
  );
}
