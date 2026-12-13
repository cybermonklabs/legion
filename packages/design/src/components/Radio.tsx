import { Radio as BaseRadio } from "@base-ui/react/radio";
import { RadioGroup as BaseRadioGroup } from "@base-ui/react/radio-group";
import { type ReactNode, useId } from "react";
import { RADIO_RING_CLASS } from "./recipes";

export const RadioGroup = BaseRadioGroup;
export type RadioGroupProps<Value = string> = BaseRadioGroup.Props<Value>;
export type RadioProps<Value = string> = Omit<
  BaseRadio.Root.Props<Value>,
  "children" | "className" | "render" | "nativeButton"
> & {
  label: ReactNode;
  className?: string;
};

/** The radio mark and its label share one target; RadioGroup owns arrow selection. */
export function Radio<Value = string>({
  label,
  className,
  id: idProp,
  "aria-labelledby": labelledBy,
  ...props
}: RadioProps<Value>) {
  const generatedId = useId();
  const controlId = idProp ?? generatedId;
  const labelId = `${controlId}-label`;
  return (
    <span className="inline-flex items-center gap-2 type-body text-text [@media(any-pointer:coarse)]:min-h-[var(--size-checkbox-touch-row)]">
      <BaseRadio.Root
        {...props}
        render={<button type="button" />}
        nativeButton
        id={controlId}
        aria-labelledby={[labelledBy, labelId].filter(Boolean).join(" ")}
        className={[RADIO_RING_CLASS, className].filter(Boolean).join(" ")}
        onKeyDown={(event) => {
          if ((event.ctrlKey || event.metaKey) && event.key === "Enter") {
            event.preventBaseUIHandler();
          }
          props.onKeyDown?.(event);
        }}
      >
        <BaseRadio.Indicator className="inline-flex items-center justify-center">
          <svg aria-hidden="true" viewBox="0 0 16 16" className="size-3" fill="currentColor">
            <circle cx="8" cy="8" r="4" />
          </svg>
        </BaseRadio.Indicator>
      </BaseRadio.Root>
      <label id={labelId} htmlFor={controlId} className="cursor-pointer select-none">
        {label}
      </label>
    </span>
  );
}
