import { Button, type ButtonProps, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pageChrome } from "./page-structure";

export function PageButton(
  props: Omit<Extract<ButtonProps, { readonly children: string }>, "icon" | "size" | "variant">
): ReactNode {
  return (
    <PaletteScope name="page">
      <Button {...pageChrome} {...props} variant="secondary-small" />
    </PaletteScope>
  );
}
