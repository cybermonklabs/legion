import { Button, type ButtonProps, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pageChrome } from "./page-structure";

export type PageButtonProps = Omit<ButtonProps, "icon" | "variant"> & {
  readonly variant?: "primary" | "secondary" | "secondary-small";
};

export function PageButton({ variant = "secondary-small", ...props }: PageButtonProps): ReactNode {
  return (
    <PaletteScope name="page">
      <Button {...pageChrome} {...props} variant={variant} />
    </PaletteScope>
  );
}
