import { type IconButtonVariant, PressButton, type PressProps } from "./Button";
import { CountMark } from "./Count";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

interface IconCount {
  readonly value: number;
  readonly unit: string;
}

export type IconButtonProps = Omit<PressProps, "aria-label" | "aria-labelledby"> & {
  readonly label: string;
  readonly icon: IconName;
  readonly variant?: IconButtonVariant;
  readonly fill?: boolean;
} & (
    | { readonly count: IconCount; readonly "aria-description"?: never }
    | { readonly count?: never }
  );

export function IconButton({
  label,
  icon,
  count,
  variant = "ghost",
  "aria-description": description,
  ...props
}: IconButtonProps) {
  const shown = count !== undefined && count.value > 0 ? count : undefined;
  const drawn =
    variant === "secondary-small" ? (
      <span className="*:inline-block *:size-[1em]">
        <Icon name={icon} />
      </span>
    ) : (
      <Icon name={icon} />
    );
  return (
    <PressButton
      {...props}
      aria-description={shown === undefined ? description : `${shown.value} ${shown.unit}`}
      aria-label={shown === undefined ? label : undefined}
      square
      variant={variant}
    >
      {shown === undefined ? (
        drawn
      ) : (
        <>
          <span className="sr-only">{label}</span>
          <span className="relative inline-flex">
            {drawn}
            <CountMark value={shown.value} />
          </span>
        </>
      )}
    </PressButton>
  );
}
