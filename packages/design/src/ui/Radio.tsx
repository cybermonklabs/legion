import { Radio as BaseRadio } from "@base-ui/react/radio";
import { RadioGroup as BaseRadioGroup } from "@base-ui/react/radio-group";
import { type ReactNode, useId } from "react";
import { CHOICE, CONTROL_ROW } from "./control-size";

export type RadioGroupProps<Value = string> = Omit<
  BaseRadioGroup.Props<Value>,
  "aria-label" | "children" | "className" | "render" | "style"
> & {
  /** The group's accessible name. */
  readonly label: string;
  readonly children: ReactNode;
};

/** One Tab stop for its radios, which the arrow keys move between, in one row. */
export function RadioGroup<Value = string>({ label, children, ...props }: RadioGroupProps<Value>) {
  return (
    <BaseRadioGroup<Value> {...props} aria-label={label} className={CONTROL_ROW}>
      {children}
    </BaseRadioGroup>
  );
}

export type RadioProps<Value = string> = Omit<
  BaseRadio.Root.Props<Value>,
  "children" | "className" | "nativeButton" | "render" | "style"
> & {
  readonly label: string;
};

export function Radio<Value = string>({ label, id, ...props }: RadioProps<Value>) {
  const ownId = useId();
  const controlId = id ?? ownId;
  return (
    <label className={CHOICE} htmlFor={controlId}>
      <BaseRadio.Root<Value>
        {...props}
        className="inline-flex size-4 shrink-0 items-center justify-center rounded-full border border-border-strong bg-bg text-primary data-[checked]:border-primary"
        id={controlId}
        nativeButton
        render={<button type="button" />}
      >
        <BaseRadio.Indicator className="size-2 rounded-full bg-primary" />
      </BaseRadio.Root>
      {label}
    </label>
  );
}
