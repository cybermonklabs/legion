import type { ComponentPropsWithRef } from "react";
import { buttonLook, PressButton, type PressProps } from "./Button";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

type IconFace = {
  readonly label: string;
  readonly icon: IconName;
};
type IconPress = Omit<PressProps, "aria-label" | "aria-labelledby"> & { readonly href?: never };
type IconNavigation = Omit<
  ComponentPropsWithRef<"a">,
  "aria-label" | "aria-labelledby" | "children" | "className" | "href" | "style"
> & {
  readonly href: string;
  readonly variant?: PressProps["variant"];
};

export type IconButtonProps = IconFace & (IconPress | IconNavigation);

export function IconButton(props: IconButtonProps) {
  if (props.href !== undefined) {
    const { href, label, icon, variant = "ghost", ...anchor } = props;
    return (
      <a
        {...anchor}
        href={href}
        aria-label={label}
        className={buttonLook(variant, true)}
        data-design-focus=""
      >
        <Icon name={icon} />
      </a>
    );
  }
  const { label, icon, variant = "ghost", ...action } = props;
  return (
    <PressButton {...action} aria-label={label} square variant={variant}>
      <Icon name={icon} />
    </PressButton>
  );
}
