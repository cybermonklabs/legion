import { PaletteScope, TextButton, type TextButtonProps } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pageInkText, pageQuietText } from "../../theme/shell-classes";

const TONE = {
  inherited: pageQuietText,
  none: `${pageQuietText} hover:text-page-muted`,
  own: pageInkText,
} as const;

export function ValueTextControl({
  children,
  tone,
  ...press
}: Omit<TextButtonProps, "children" | "corner" | "tone" | "wrap"> & {
  readonly children: ReactNode;
  readonly tone: keyof typeof TONE;
}): ReactNode {
  return (
    <span
      className={`relative flex min-h-9 min-w-0 max-w-full md:min-h-7 any-pointer-coarse:min-w-[min(44px,2.75rem)] ${TONE[tone]}`}
    >
      <PaletteScope name="page">
        <TextButton {...press} tone="inherit" wrap>
          {children}
        </TextButton>
      </PaletteScope>
    </span>
  );
}
