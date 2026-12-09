import type { ReactNode } from "react";

import { surfaceMutedHoverBg } from "../theme/classes";
import { borderDefault } from "../theme/shell-classes";
import { type PageControlSize, paddingOf } from "./control-names";
import { heldPress } from "./held-press";

/**
 * One small step a table offers: the pager's ‹ Previous and Next ›, the project List's selection
 * bar actions. A step that cannot be taken now - the last page reached, an action holding the
 * page busy while its write is out - is held (`heldPress`). A step whose host is reading what it
 * steps to says so (`busy`).
 */
export function StepButton({
  ariaDisabled,
  busy = false,
  children,
  onClick,
  size = "comfortable",
}: {
  readonly ariaDisabled: boolean;
  /** The host is reading the page the step goes to (`aria-busy`): Threads' pager while the
   *  server answers a step (dispatch://INFRA-6935, content PG-3). None by default. */
  readonly busy?: boolean;
  readonly children: ReactNode;
  readonly onClick: () => void;
  /** How much room the step takes (`ControlSize`): the size of the page it is drawn on, which
   *  the pager and the project List's selection bar hand on, or the new issue page's control
   *  height (`page`, `PageControlSize`), which Threads' pager hands on. */
  readonly size?: PageControlSize;
}): ReactNode {
  return (
    <button
      aria-busy={busy || undefined}
      className={`rounded-lg border text-sm refused:opacity-40 ${paddingOf(size)} ${borderDefault} ${surfaceMutedHoverBg}`}
      {...heldPress(ariaDisabled, onClick)}
      type="button"
    >
      {children}
    </button>
  );
}
