import { Button, type ButtonProps, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pageChrome } from "./page-structure";

export type PageButtonProps = Omit<
  Extract<ButtonProps, { readonly children: string }>,
  "icon" | "phone" | "size" | "variant"
> & { readonly wrap?: boolean } & (
    | { readonly variant?: "secondary-small" }
    | { readonly variant: "primary" | "secondary" }
  );

export function PageButton(props: PageButtonProps): ReactNode {
  return (
    <PaletteScope name="page">
      <Button {...pageChrome} variant="secondary-small" {...props} />
    </PaletteScope>
  );
}
