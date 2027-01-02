import { type ComponentPropsWithRef, cloneElement, type ReactElement } from "react";
import { buttonLook, type StandardButtonVariant } from "./button-look";
import { usePaletteMark } from "./PaletteScope";

export type ButtonLinkProps = Omit<
  ComponentPropsWithRef<"a">,
  "children" | "className" | "style"
> & {
  readonly children: string;
  readonly render?: ReactElement<ComponentPropsWithRef<"a">>;
  readonly variant?: StandardButtonVariant;
};

export function ButtonLink({ children, render, variant = "secondary", ...props }: ButtonLinkProps) {
  const look = {
    ...props,
    ...usePaletteMark(),
    className: buttonLook(variant, false),
    "data-design-focus": "",
  };
  return render === undefined ? <a {...look}>{children}</a> : cloneElement(render, look, children);
}
