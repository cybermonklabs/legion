import type { MouseEvent, ReactNode } from "react";

import { pageComposer, pageComposerControl } from "../../theme/classes";

export function OutlineTargetLine({
  children,
  clearLabel,
  keepFocusOnPress,
  mark,
  onClear,
}: {
  readonly children: ReactNode;
  readonly clearLabel: string;
  readonly keepFocusOnPress: (event: MouseEvent<HTMLElement>) => void;
  readonly mark: string;
  readonly onClear: () => void;
}): ReactNode {
  return (
    <div className={pageComposer.target} data-composer-target="">
      <span className="min-w-0 truncate">{children}</span>
      <button
        aria-label={clearLabel}
        className={`${pageComposer.targetClear} ${pageComposerControl}`}
        data-acts-at-once=""
        onClick={onClear}
        onMouseDown={keepFocusOnPress}
        type="button"
      >
        <span aria-hidden="true">{mark}</span>
      </button>
    </div>
  );
}
