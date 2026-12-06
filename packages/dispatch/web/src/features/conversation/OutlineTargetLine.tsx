import type { MouseEvent, ReactNode } from "react";

import { pageComposer, pageComposerControl } from "../../theme/classes";

/** The line above the box's line on the issue page that names its target - the entry a reply
 *  answers, the statement a comment is on, the comment an edit changes (`OutlineLook.target`) -
 *  cut to the line's width, and the control that ends the target, which `clearLabel` names and
 *  `mark` draws. */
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
        onClick={onClear}
        onMouseDown={keepFocusOnPress}
        type="button"
      >
        <span aria-hidden="true">{mark}</span>
      </button>
    </div>
  );
}
