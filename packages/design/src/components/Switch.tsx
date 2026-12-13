import { Switch as BaseSwitch } from "@base-ui/react/switch";
import { type ReactNode, useId } from "react";
import { SWITCH_THUMB_CLASS, SWITCH_TRACK_CLASS } from "./recipes";

export type SwitchProps = Omit<
  BaseSwitch.Root.Props,
  "children" | "className" | "render" | "nativeButton"
> & {
  label: ReactNode;
  className?: string;
};

/** The switch track and its label share one coarse-pointer target. */
export function Switch({
  label,
  className,
  id: idProp,
  "aria-labelledby": labelledBy,
  ...props
}: SwitchProps) {
  const generatedId = useId();
  const controlId = idProp ?? generatedId;
  const labelId = `${controlId}-label`;
  return (
    <span className="inline-flex items-center gap-2 type-body text-text [@media(any-pointer:coarse)]:min-h-[var(--size-checkbox-touch-row)]">
      <BaseSwitch.Root
        {...props}
        render={<button type="button" />}
        nativeButton
        id={controlId}
        aria-labelledby={[labelledBy, labelId].filter(Boolean).join(" ")}
        className={[SWITCH_TRACK_CLASS, className].filter(Boolean).join(" ")}
      >
        <BaseSwitch.Thumb className={SWITCH_THUMB_CLASS} />
      </BaseSwitch.Root>
      <label id={labelId} htmlFor={controlId} className="cursor-pointer select-none">
        {label}
      </label>
    </span>
  );
}
