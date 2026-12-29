import { Radio as BaseRadio } from "@base-ui/react/radio";
import { RadioGroup as BaseRadioGroup } from "@base-ui/react/radio-group";
import { type ReactNode, useId } from "react";
import { CHOICE, CONTROL_ROW } from "./control-size";
import { usePaletteMark } from "./PaletteScope";
import { passSendKey } from "./send-key";

export type RadioGroupProps<Value = string> = Omit<
  BaseRadioGroup.Props<Value>,
  "aria-label" | "aria-labelledby" | "children" | "className" | "render" | "style"
> & {
  readonly label: string;
  readonly children: ReactNode;
};

export function RadioGroup<Value = string>({ label, children, ...props }: RadioGroupProps<Value>) {
  const labelId = useId();
  return (
    <div className="flex flex-col gap-1">
      <span {...usePaletteMark()} className="text-xs font-semibold text-text-muted" id={labelId}>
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

export function Radio<Value = string>({ label, id, onKeyDown, ...props }: RadioProps<Value>) {
  const ownId = useId();
  const controlId = id ?? ownId;
  const palette = usePaletteMark();
  return (
    <label {...palette} className={CHOICE} htmlFor={controlId}>
      <BaseRadio.Root<Value>
        {...props}
        {...palette}
        className="relative inline-flex size-4 shrink-0 items-center justify-center rounded-full border border-border-choice bg-bg text-primary data-[checked]:border-primary"
        data-design-focus=""
        id={controlId}
        nativeButton
        onKeyDown={passSendKey(onKeyDown)}
        render={<button type="button" />}
      >
        <BaseRadio.Indicator
          {...palette}
          className="size-2 rounded-full bg-primary forced-colors:bg-[CanvasText]"
        />
      </BaseRadio.Root>
      {label}
    </label>
  );
}
