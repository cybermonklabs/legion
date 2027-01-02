import { PressButton, type PressProps, type SquareLook } from "./Button";
import { CountMark } from "./Count";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

interface IconCount {
  readonly value: number;
  readonly unit: string;
}

export type IconButtonProps = Omit<
  PressProps,
  "aria-label" | "aria-labelledby" | "aria-pressed"
> & {
  readonly "aria-pressed"?: never;
  readonly label: string;
  readonly icon: IconName;
  readonly filled?: boolean;
} & SquareLook &
  ({ readonly count: IconCount; readonly "aria-description"?: never } | { readonly count?: never });

export function IconButton({
  label,
  icon,
  count,
  filled = false,
  variant = "ghost",
  fill,
  "aria-description": description,
  ...props
}: IconButtonProps) {
  const shown = count !== undefined && count.value > 0 ? count : undefined;
  const look: SquareLook = variant === "secondary-small" ? { variant } : { fill, variant };
  const drawn =
    variant === "secondary-small" ? (
      <span className="*:inline-block *:size-[1em]">
        <Icon filled={filled} name={icon} />
      </span>
    ) : (
      <Icon filled={filled} name={icon} />
    );
  return (
    <PressButton
      {...props}
      {...look}
      aria-description={shown === undefined ? description : `${shown.value} ${shown.unit}`}
      aria-label={shown === undefined ? label : undefined}
      square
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
