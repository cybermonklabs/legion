import type { ReactNode, Ref } from "react";

import { PageButton } from "./PageButton";
import { authorText, pressLine } from "./page-structure";
import { DASHBOARD_WORDS } from "./page-words";

export function ShowNext({
  busy = false,
  label,
  left,
  onShow,
  ref,
  variant,
}: {
  readonly busy?: boolean;
  readonly label: string;
  readonly left: number;
  readonly onShow: () => void;
  readonly ref?: Ref<HTMLButtonElement>;
  readonly variant: "secondary" | "secondary-small";
}): ReactNode {
  if (left <= 0) return null;
  return (
    <div className={`flex ${pressLine}`}>
      <PageButton
        count={{ marks: authorText, unit: DASHBOARD_WORDS.left, value: `${left}` }}
        onClick={onShow}
        pending={busy}
        ref={ref}
        variant={variant}
        wrap
      >
        {label}
      </PageButton>
    </div>
  );
}
