import { Radio as BaseRadio } from "@base-ui/react/radio";
import { RadioGroup as BaseRadioGroup } from "@base-ui/react/radio-group";
import { createContext, type KeyboardEvent, type ReactNode, useContext, useId } from "react";
import { CHOICE } from "./control-size";
import { heldEnter } from "./held-enter";
import { isInputMethodKey } from "./layers";
import { usePaletteMark } from "./PaletteScope";
import { passSendKey } from "./send-key";

type RadioLayout = "row" | "list";

const Layout = createContext<RadioLayout>("row");

const GROUP: Readonly<Record<RadioLayout, string>> = {
  row: "flex flex-wrap items-center gap-x-4 gap-y-2 md:any-pointer-coarse:gap-y-4",
  list: "flex flex-col",
};

const LIST_CHOICE =
  "flex min-h-9 w-full cursor-pointer select-none items-center gap-2 rounded-md px-2 text-sm text-text hover:bg-surface-hover has-data-checked:font-medium md:min-h-7 any-pointer-coarse:min-h-11";

function submitForm({ currentTarget }: KeyboardEvent<HTMLElement>): void {
  if (!(currentTarget instanceof HTMLButtonElement)) return;
  const submitter = [...(currentTarget.form?.elements ?? [])].find(
    (control) =>
      (control instanceof HTMLButtonElement || control instanceof HTMLInputElement) &&
      control.type === "submit"
  );
  if (submitter instanceof HTMLElement) submitter.click();
}

export type RadioGroupProps<Value = string> = Omit<
  BaseRadioGroup.Props<Value>,
  "aria-label" | "aria-labelledby" | "children" | "className" | "render" | "style"
> & {
  readonly label: string;
  readonly labelHidden?: boolean;
  readonly layout?: RadioLayout;
  readonly children: ReactNode;
};

export function RadioGroup<Value = string>({
  label,
  labelHidden = false,
  layout = "row",
  children,
  ...props
}: RadioGroupProps<Value>) {
  const labelId = useId();
  const list = layout === "list";
  const palette = usePaletteMark();
  return (
    <div className={`flex flex-col gap-1 ${list ? "py-1" : ""}`}>
      {labelHidden ? null : (
        <span
          {...palette}
          className={`text-xs font-semibold text-text-muted ${list ? "px-2" : ""}`}
          id={labelId}
        >
          {label}
        </span>
      )}
      <BaseRadioGroup<Value>
        {...props}
        aria-label={labelHidden ? label : undefined}
        aria-labelledby={labelHidden ? undefined : labelId}
        className={GROUP[layout]}
      >
        <Layout.Provider value={layout}>{children}</Layout.Provider>
      </BaseRadioGroup>
    </div>
  );
}

export type RadioProps<Value = string> = Omit<
  BaseRadio.Root.Props<Value>,
  "children" | "className" | "nativeButton" | "render" | "style"
> & {
  readonly detail?: ReactNode;
  readonly label: string;
};

export function Radio<Value = string>({
  detail,
  label,
  id,
  onKeyDown,
  ...props
}: RadioProps<Value>) {
  const ownId = useId();
  const controlId = id ?? ownId;
  const palette = usePaletteMark();
  return (
    <label
      {...palette}
      className={useContext(Layout) === "list" ? LIST_CHOICE : CHOICE}
      htmlFor={controlId}
    >
      <BaseRadio.Root<Value>
        {...props}
        {...palette}
        className="relative inline-flex size-4 shrink-0 items-center justify-center rounded-full border border-border-choice bg-bg text-primary aria-disabled:cursor-default aria-disabled:opacity-60 data-[checked]:border-primary"
        data-design-focus=""
        id={controlId}
        nativeButton
        onKeyDown={passSendKey<Parameters<NonNullable<typeof onKeyDown>>[0]>((event) => {
          const composing = isInputMethodKey(event.nativeEvent);
          if (composing) event.preventBaseUIHandler();
          onKeyDown?.(event);
          if (composing || event.key !== "Enter" || event.ctrlKey || event.metaKey) return;
          if (!event.defaultPrevented && !heldEnter(event)) submitForm(event);
        })}
        render={<button type="button" />}
      >
        <BaseRadio.Indicator
          {...palette}
          className="size-2 rounded-full bg-primary forced-colors:bg-[CanvasText]"
        />
      </BaseRadio.Root>
      {label}
      {detail === undefined ? null : <> {detail}</>}
    </label>
  );
}
