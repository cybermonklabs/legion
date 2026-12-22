import { PressButton, type PressProps } from "./Button";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

export type IconButtonProps = Omit<PressProps, "aria-label" | "aria-labelledby"> & {
  /** The button's accessible name, which an icon alone does not give. */
  readonly label: string;
  readonly icon: IconName;
};

export function IconButton({ label, icon, variant = "ghost", ...props }: IconButtonProps) {
  return (
    <PressButton {...props} aria-label={label} square variant={variant}>
      <Icon name={icon} />
    </PressButton>
  );
}
