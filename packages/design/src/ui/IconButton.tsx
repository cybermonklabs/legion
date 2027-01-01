import { PressButton, type PressProps, type SquareLook } from "./Button";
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
} & SquareLook &
  ({ readonly count: IconCount; readonly "aria-description"?: never } | { readonly count?: never });

export function IconButton({
  label,
  icon,
  count,
  variant = "ghost",
  fill,
  "aria-description": description,
  ...props
}: IconButtonProps) {
  const shown = count !== undefined && count.value > 0 ? count : undefined;
  const drawn = <Icon filled={props["aria-pressed"] === true} name={icon} />;
  return (
    <PressButton
      {...props}
      aria-description={shown === undefined ? description : `${shown.value} ${shown.unit}`}
      aria-label={shown === undefined ? label : undefined}
      fill={fill}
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
