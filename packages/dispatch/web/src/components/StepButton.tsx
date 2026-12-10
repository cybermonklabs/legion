import type { ReactNode } from "react";

import { surfaceMutedHoverBg } from "../theme/classes";
import { borderDefault } from "../theme/shell-classes";
import { type ControlSize, controlPadding } from "./control-names";
import { heldPress } from "./held-press";

/**
 * One small step a table offers: the pager's ‹ Previous and Next ›, the project List's selection
 * bar actions. A step that cannot be taken now - the last page reached, an action holding the
 * page busy while its write is out - is held (`heldPress`). A step that opens a dialog says so
 * (`aria-haspopup="dialog"`), as WAI-ARIA asks of such a button.
 */
export function StepButton({
  "aria-haspopup": ariaHaspopup,
  ariaDisabled,
  children,
  onClick,
  size = "comfortable",
}: {
  readonly "aria-haspopup"?: "dialog";
  readonly ariaDisabled: boolean;
  readonly children: ReactNode;
  readonly onClick: () => void;
  /** How much room the step takes (`ControlSize`): the size of the page it is drawn on, which
   *  the pager and the project List's selection bar hand on. */
  readonly size?: ControlSize;
}): ReactNode {
  return (
    <button
      aria-haspopup={ariaHaspopup}
      className={`rounded-lg border text-sm refused:opacity-40 ${controlPadding[size]} ${borderDefault} ${surfaceMutedHoverBg}`}
      {...heldPress(ariaDisabled, onClick)}
      type="button"
    >
      {children}
    </button>
  );
}
