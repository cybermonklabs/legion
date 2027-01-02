import { IconButton, PaletteScope } from "@legion/design/ui";
import type { MouseEvent, ReactNode } from "react";

import { pageComposer } from "../../theme/classes";

export function OutlineTargetLine({
  children,
  clearLabel,
  keepFocusOnPress,
  onClear,
}: {
  readonly children: ReactNode;
  readonly clearLabel: string;
  readonly keepFocusOnPress: (event: MouseEvent<HTMLElement>) => void;
  readonly onClear: () => void;
}): ReactNode {
  return (
    <div className={pageComposer.target} data-composer-target="">
      <span className="min-w-0 truncate">{children}</span>
      <PaletteScope name="page">
        <IconButton
          data-acts-at-once=""
          icon="close"
          label={clearLabel}
          onClick={onClear}
          onMouseDown={keepFocusOnPress}
        />
      </PaletteScope>
    </div>
  );
}
