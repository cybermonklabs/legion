import type { ReactNode, Ref } from "react";

import { ownRead, useReadButton } from "../../../components/read-button";
import { PageButton } from "../PageButton";
import { authorText, pressLine } from "../page-structure";
import { DASHBOARD_WORDS } from "../page-words";

export function ShowNext({
  busy,
  error,
  left,
  onShow,
  ref,
}: {
  readonly busy: boolean;
  readonly error?: unknown;
  readonly left: number;
  readonly onShow: () => void;
  readonly ref?: Ref<HTMLButtonElement>;
}): ReactNode {
  const next = useReadButton({
    reads: [ownRead(busy, error)],
    ref,
    start: onShow,
    words: { busy: DASHBOARD_WORDS.next_twenty_busy, idle: DASHBOARD_WORDS.next_twenty },
  });
  if (left <= 0) return null;
  return (
    <div className={`flex ${pressLine}`}>
      <PageButton
        {...next.props}
        count={{ marks: authorText, unit: DASHBOARD_WORDS.left, value: `${left}` }}
        pending={next.out}
        variant="secondary"
        wrap
      >
        {next.label}
      </PageButton>
    </div>
  );
}
