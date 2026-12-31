import { Radio as BaseRadio } from "@base-ui/react/radio";
import { RadioGroup as BaseRadioGroup } from "@base-ui/react/radio-group";
import { createContext, type ReactNode, useContext, useId, useRef } from "react";
import { CHOICE, CHOICE_ROW } from "./control-size";
import { isHeld } from "./held";
import { isInputMethodKey } from "./layers";
import { usePaletteMark } from "./PaletteScope";
import { passSendKey } from "./send-key";

type RadioLayout = "row" | "list";

const Layout = createContext<RadioLayout>("row");
const GroupHeld = createContext(false);

const GROUP: Readonly<Record<RadioLayout, string>> = {
  row: CHOICE_ROW,
  list: "flex flex-col",
};

const LIST_CHOICE =
  "flex min-h-9 w-full cursor-pointer select-none items-center gap-2 rounded-md px-2 text-sm text-text hover:bg-surface-hover has-data-checked:font-medium md:min-h-7 any-pointer-coarse:min-h-11";

function submitForm(form: HTMLFormElement | null | undefined): void {
  const submitter = [...(form?.elements ?? [])].find(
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
  readOnly = false,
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
        readOnly={readOnly}
      >
        <GroupHeld.Provider value={readOnly}>
          <Layout.Provider value={layout}>{children}</Layout.Provider>
        </GroupHeld.Provider>
      </BaseRadioGroup>
    </div>
  );
}

export type RadioProps<Value = string> = Omit<
  BaseRadio.Root.Props<Value>,
  "children" | "className" | "inputRef" | "nativeButton" | "render" | "style"
> & {
  readonly label: string;
} & (
    | { readonly detail?: ReactNode; readonly labelHidden?: false }
    | { readonly detail?: never; readonly labelHidden: true }
  );

export function Radio<Value = string>({
  detail,
  label,
  labelHidden = false,
  id,
  onClick,
  onKeyDown,
  ...props
}: RadioProps<Value>) {
  const ownId = useId();
  const controlId = id ?? ownId;
  const input = useRef<HTMLInputElement>(null);
  const palette = usePaletteMark();
  const layout = useContext(Layout);
  const groupHeld = useContext(GroupHeld);
  const held = groupHeld || isHeld(props);
  const circle = (
    <BaseRadio.Root<Value>
      {...props}
      {...palette}
      aria-label={labelHidden ? label : props["aria-label"]}
      className="relative inline-flex size-4 shrink-0 items-center justify-center rounded-full border border-border-choice bg-bg text-primary aria-disabled:cursor-default aria-disabled:opacity-60 data-[checked]:border-primary"
      data-design-focus=""
      data-radio-alone={labelHidden ? "" : undefined}
      id={controlId}
      inputRef={input}
      nativeButton
      onClick={held ? undefined : onClick}
      onKeyDown={passSendKey<Parameters<NonNullable<typeof onKeyDown>>[0]>((event) => {
        const composing = isInputMethodKey(event.nativeEvent);
        if (composing) event.preventBaseUIHandler();
        onKeyDown?.(event);
        if (held || composing || event.key !== "Enter" || event.ctrlKey || event.metaKey) return;
        if (!event.defaultPrevented && !event.repeat) submitForm(input.current?.form);
      })}
      readOnly={held}
      render={<button type="button" />}
    >
      <BaseRadio.Indicator
        {...palette}
        className="size-2 rounded-full bg-primary forced-colors:bg-[CanvasText]"
      />
    </BaseRadio.Root>
  );
  if (labelHidden) return circle;
  return (
    <label {...palette} className={layout === "list" ? LIST_CHOICE : CHOICE} htmlFor={controlId}>
      {circle}
      {label}
      {detail === undefined ? null : <> {detail}</>}
    </label>
  );
}
