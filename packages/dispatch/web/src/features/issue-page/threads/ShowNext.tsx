import type { ReactNode } from "react";

import { ownRead, useReadButton } from "../../../components/read-button";
import { PageButton } from "../PageButton";
import { authorText } from "../page-structure";
import { DASHBOARD_WORDS } from "../page-words";

export function ShowNext({
  busy,
  error,
  left,
  onShow,
}: {
  readonly busy: boolean;
  readonly error?: unknown;
  readonly left: number;
  readonly onShow: () => void;
}): ReactNode {
  const next = useReadButton({
    reads: [ownRead(busy, error)],
    start: onShow,
    words: { busy: DASHBOARD_WORDS.next_twenty_busy, idle: DASHBOARD_WORDS.next_twenty },
  });
  if (left <= 0) return null;
  return (
    <PageButton
      {...next.props}
      count={{ marks: authorText, unit: DASHBOARD_WORDS.left, value: left }}
      pending={next.out}
      variant="secondary"
    >
      {next.label}
    </PageButton>
  );
}
