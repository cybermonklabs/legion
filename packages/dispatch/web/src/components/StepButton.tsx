import type { ReactNode } from "react";

import { surfaceMutedHoverBg } from "../theme/classes";
import { borderDefault } from "../theme/shell-classes";
import { type ControlSize, controlPadding } from "./control-names";
import { heldPress } from "./held-press";

export function stepButtonClass(size: ControlSize = "comfortable"): string {
  return `rounded-lg border text-sm refused:opacity-40 ${controlPadding[size]} ${borderDefault} ${surfaceMutedHoverBg}`;
}

export function StepButton({
  ariaDisabled,
  children,
  onClick,
  size,
}: {
  readonly ariaDisabled: boolean;
  readonly children: ReactNode;
  readonly onClick: () => void;
  readonly size?: ControlSize;
}): ReactNode {
  return (
    // biome-ignore lint/plugin/native-control: main's native control; the design Button takes no className, so it cannot draw this control unchanged
    <button className={stepButtonClass(size)} {...heldPress(ariaDisabled, onClick)} type="button">
      {children}
    </button>
  );
}
