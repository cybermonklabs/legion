import { PaletteScope, TextButton, type TextButtonProps } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pressLine } from "./page-structure";

export function LineAct({
  line = "",
  ...props
}: Omit<Extract<TextButtonProps, { readonly wrap: true }>, "onMouseDown" | "tone" | "wrap"> & {
  readonly line?: string;
}): ReactNode {
  return (
    <PaletteScope name="page">
      <span className={`flex min-w-0 ${pressLine} ${line}`}>
        <TextButton
          {...props}
          onMouseDown={(event) => event.preventDefault()}
          tone="inherit"
          wrap
        />
      </span>
    </PaletteScope>
  );
}
