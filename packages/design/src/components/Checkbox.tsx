import { Checkbox as BaseCheckbox } from "@base-ui/react/checkbox";
import { type ReactNode, useId } from "react";
import { CHECKBOX_BOX_CLASS } from "./recipes";

export type CheckboxProps = Omit<
  BaseCheckbox.Root.Props,
  "children" | "className" | "render" | "nativeButton"
> & {
  label: ReactNode;
  className?: string;
};

/** The checkbox mark and its label share one coarse-pointer target. */
export function Checkbox({
  label,
  className,
  id: idProp,
  "aria-labelledby": labelledBy,
  ...props
}: CheckboxProps) {
  const generatedId = useId();
  const controlId = idProp ?? generatedId;
  const labelId = `${controlId}-label`;
  return (
    <span className="inline-flex items-center gap-2 type-body text-text [@media(any-pointer:coarse)]:min-h-[var(--size-checkbox-touch-row)]">
      <BaseCheckbox.Root
        {...props}
        render={<button type="button" />}
        nativeButton
        id={controlId}
        aria-labelledby={[labelledBy, labelId].filter(Boolean).join(" ")}
        className={[CHECKBOX_BOX_CLASS, className].filter(Boolean).join(" ")}
        onKeyDown={(event) => {
          if ((event.ctrlKey || event.metaKey) && event.key === "Enter") {
            event.preventBaseUIHandler();
          }
          props.onKeyDown?.(event);
        }}
      >
        <BaseCheckbox.Indicator className="inline-flex items-center justify-center">
          <svg
            aria-hidden="true"
            viewBox="0 0 16 16"
            className="size-3"
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
          >
            <path d="m3 8 3 3 7-7" />
          </svg>
        </BaseCheckbox.Indicator>
      </BaseCheckbox.Root>
      <label id={labelId} htmlFor={controlId} className="cursor-pointer select-none">
        {label}
      </label>
    </span>
  );
}
