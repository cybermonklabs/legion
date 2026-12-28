import { Checkbox as BaseCheckbox } from "@base-ui/react/checkbox";
import { useId } from "react";
import { CHOICE, CONTROL_TARGET } from "./control-size";
import { passSendKey } from "./send-key";

export type CheckboxProps = Omit<
  BaseCheckbox.Root.Props,
  "children" | "className" | "nativeButton" | "render" | "style"
> & {
  readonly label: string;
  readonly weight?: "normal" | "medium";
};

export function Checkbox({ label, id, onKeyDown, weight = "normal", ...props }: CheckboxProps) {
  const ownId = useId();
  const controlId = id ?? ownId;
  return (
    <span className="relative inline-grid shrink-0 items-center" data-checkbox="">
      <label
        className={`${CHOICE} col-start-1 row-start-1 ps-6 ${weight === "medium" ? "font-medium" : ""}`}
        htmlFor={controlId}
      >
        {label}
      </label>
      <BaseCheckbox.Root
        {...props}
        className={`${CONTROL_TARGET} col-start-1 row-start-1 inline-flex size-4 shrink-0 items-center justify-center justify-self-start rounded-xs border border-border-choice bg-bg text-on-primary aria-disabled:cursor-default aria-disabled:opacity-60 data-[checked]:border-primary data-[checked]:bg-primary`}
        data-design-focus=""
        id={controlId}
        nativeButton
        onKeyDown={passSendKey(onKeyDown)}
        render={<button type="button" />}
      >
        <BaseCheckbox.Indicator className="inline-flex">
          <svg
            aria-hidden="true"
            className="size-3"
            fill="none"
            stroke="currentColor"
            strokeLinecap="round"
            strokeLinejoin="round"
            strokeWidth={2}
            viewBox="0 0 16 16"
          >
            <path d="m3 8 3 3 7-7" />
          </svg>
        </BaseCheckbox.Indicator>
      </BaseCheckbox.Root>
    </span>
  );
}
