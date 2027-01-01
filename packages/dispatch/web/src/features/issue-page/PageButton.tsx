import { Button, type ButtonProps, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pageChrome } from "./page-structure";

export type PageButtonProps = Omit<
  Extract<ButtonProps, { readonly children: string }>,
  "icon" | "size" | "variant"
> & { readonly wrap?: boolean } & (
    | { readonly variant?: "primary" | "secondary" | "ghost" }
    | { readonly variant: "link" }
  );

export function PageButton(props: PageButtonProps): ReactNode {
  return (
    <PaletteScope name="page">
      <Button {...pageChrome} {...props} />
    </PaletteScope>
  );
}
