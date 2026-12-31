import { Button, type ButtonProps, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pageChrome } from "./page-structure";

export type PageButtonProps = Omit<
  Extract<ButtonProps, { readonly children: string }>,
  "icon" | "variant"
> &
  (
    | { readonly variant?: "secondary-small"; readonly wrap?: never }
    | { readonly variant: "primary" | "secondary"; readonly wrap?: boolean }
  );

export function PageButton(props: PageButtonProps): ReactNode {
  return (
    <PaletteScope name="page">
      <Button {...pageChrome} variant="secondary-small" {...props} />
    </PaletteScope>
  );
}
