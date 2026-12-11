import type { ReactNode } from "react";
import { Button } from "./Button";
import { type ControlSize, controlPadding } from "./control-names";

/**
 * One small step a table offers: the pager's ‹ Previous and Next ›, the project List's selection
 * bar actions. A step that cannot be taken now - the last page reached, an action holding the
 * page busy while its write is out - is held (`Button`'s `held`, by `heldPress`'s rule).
 */
export function StepButton({
  ariaDisabled,
  children,
  onClick,
  size = "comfortable",
}: {
  readonly ariaDisabled: boolean;
  readonly children: ReactNode;
  readonly onClick: () => void;
  /** How much room the step takes (`ControlSize`): the size of the page it is drawn on, which
   *  the pager and the project List's selection bar hand on. */
  readonly size?: ControlSize;
}): ReactNode {
  return (
    <Button
      className={controlPadding[size]}
      held={ariaDisabled}
      onPress={onClick}
      variant="secondary"
    >
      {children}
    </Button>
  );
}
