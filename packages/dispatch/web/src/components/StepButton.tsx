import type { ReactNode } from "react";

import { surfaceMutedHoverBg } from "../theme/classes";
import { borderDefault } from "../theme/shell-classes";
import { type ControlSize, controlPadding } from "./control-names";
import { heldPress } from "./held-press";

/**
 * One small step a table offers: the pager's ‹ Previous and Next ›, the project List's selection
 * bar actions. A step that cannot be taken now - the last page reached, an action holding the
 * page busy while its write is out - is held (`heldPress`).
 */
export function StepButton({
  ariaDisabled,
  children,
  className,
  onClick,
  size = "comfortable",
}: {
  readonly ariaDisabled: boolean;
  readonly children: ReactNode;
  /** A caller-specific presentation, replacing the standard step style without changing its
   *  held-press behavior, as the issue row's Start next uses. */
  readonly className?: string;
  readonly onClick: () => void;
  /** How much room the step takes (`ControlSize`): the size of the page it is drawn on, which
   *  the pager and the project List's selection bar hand on. */
  readonly size?: ControlSize;
}): ReactNode {
  return (
    <button
      className={
        className ??
        `rounded-lg border text-sm refused:opacity-40 ${controlPadding[size]} ${borderDefault} ${surfaceMutedHoverBg}`
      }
      {...heldPress(ariaDisabled, onClick)}
      type="button"
    >
      {children}
    </button>
  );
}
