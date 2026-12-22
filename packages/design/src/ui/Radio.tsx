import { Radio as BaseRadio } from "@base-ui/react/radio";
import { RadioGroup as BaseRadioGroup } from "@base-ui/react/radio-group";
import { type ReactNode, useId } from "react";
import { CHOICE, CONTROL_ROW } from "./control-size";
import { passSendKey } from "./send-key";

export type RadioGroupProps<Value = string> = Omit<
  BaseRadioGroup.Props<Value>,
  "aria-label" | "aria-labelledby" | "children" | "className" | "render" | "style"
> & {
  /** The group's name, drawn above its radios as a field's label is. */
  readonly label: string;
  readonly children: ReactNode;
};

/** Its label above one Tab stop for its radios, which the arrow keys move between, in one row. */
export function RadioGroup<Value = string>({ label, children, ...props }: RadioGroupProps<Value>) {
  const labelId = useId();
  return (
    <div className="flex flex-col gap-1">
      <span className="text-xs font-semibold text-text-muted" id={labelId}>
        {label}
      </span>
      <BaseRadioGroup<Value> {...props} aria-labelledby={labelId} className={CONTROL_ROW}>
        {children}
      </BaseRadioGroup>
    </div>
  );
}

export type RadioProps<Value = string> = Omit<
  BaseRadio.Root.Props<Value>,
  "children" | "className" | "nativeButton" | "render" | "style"
> & {
  readonly label: string;
};

/** Under forced colours the checked dot is drawn in the text's colour, as its background is
 *  dropped. */
export function Radio<Value = string>({ label, id, onKeyDown, ...props }: RadioProps<Value>) {
  const ownId = useId();
  const controlId = id ?? ownId;
  return (
    <label className={CHOICE} htmlFor={controlId}>
      <BaseRadio.Root<Value>
        {...props}
        className="inline-flex size-4 shrink-0 items-center justify-center rounded-full border border-border-choice bg-bg text-primary data-[checked]:border-primary"
        data-design-focus=""
        id={controlId}
        nativeButton
        onKeyDown={passSendKey(onKeyDown)}
        render={<button type="button" />}
      >
        <BaseRadio.Indicator className="size-2 rounded-full bg-primary forced-colors:bg-[CanvasText]" />
      </BaseRadio.Root>
      {label}
    </label>
  );
}
