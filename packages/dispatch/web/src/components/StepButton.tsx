import type { ReactNode } from "react";

import { surfaceMutedHoverBg } from "../theme/classes";
import { borderDefault } from "../theme/shell-classes";
import { type ControlSize, controlPadding } from "./control-names";
import { heldPress } from "./held-press";

export function StepButton({
  ariaDisabled,
  children,
  onClick,
  size = "comfortable",
}: {
  readonly ariaDisabled: boolean;
  readonly children: ReactNode;
  readonly onClick: () => void;
  readonly size?: ControlSize;
}): ReactNode {
  return (
    <button
      className={`rounded-lg border text-sm refused:opacity-40 ${controlPadding[size]} ${borderDefault} ${surfaceMutedHoverBg}`}
      {...heldPress(ariaDisabled, onClick)}
      type="button"
    >
      {children}
    </button>
  );
}
