import { textPrimaryOnSurface } from "@legion/design/theme/classes";
import { dismissButtonText } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";

/** Only the composer floating over a quote needs a Close button and a title above the field. */
export function ComposerHeader({
  onClose,
  title,
}: {
  readonly onClose: () => void;
  readonly title: string;
}): ReactNode {
  return (
    <div className="flex items-center justify-between gap-3">
      <p className={`text-sm font-semibold ${textPrimaryOnSurface}`}>{title}</p>
      <button className={`text-sm ${dismissButtonText}`} onClick={onClose} type="button">
        Close
      </button>
    </div>
  );
}
