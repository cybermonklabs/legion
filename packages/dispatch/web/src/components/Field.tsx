import type {
  InputHTMLAttributes,
  ReactNode,
  Ref,
  SelectHTMLAttributes,
  TextareaHTMLAttributes,
} from "react";

import { textMutedOnCanvas } from "../theme/classes";
import {
  dangerText,
  focusVisibleRing,
  inputClasses,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import { type ControlSize, controlPadding } from "./control-names";
import { ChevronIcon } from "./DisclosureToggle";

/**
 * The one field (`DESIGN.md`): an input, a select and a textarea in one shape, and `Field`, which
 * labels one. A search box is not a field: it is `SearchBox.tsx`.
 */

/** Where the field sits: on the page (`canvas`, the default), or inside a card (`recessed`),
 *  whose dark fill must read one level below the card's own (`inputClasses`). */
export type FieldSurface = "canvas" | "recessed";

export interface FieldLook {
  /** Monospace, for a value that is an identifier: a repository, a path, a job name. */
  mono?: boolean;
  /** The page's size, as every shared control takes it (`control-names.ts`). */
  size?: ControlSize;
  surface?: FieldSurface;
}

/** The textarea's own sizes: it has no fixed height, only the same inset. */
const AREA_SIZES: Record<ControlSize, string> = {
  comfortable: "min-h-16 px-3 py-2",
  compact: "min-h-14 px-2 py-1",
  toolbar: "min-h-14 px-2 py-1",
};

/** The text, the placeholder, the look while disabled or held (`refused:`, which a held panel
 *  trigger takes through `aria-disabled`), and the rule of a refused value. The focus ring is
 *  drawn apart from the rule, so a field whose rule is the danger colour still shows its focus. */
const STATE = `text-ink-primary placeholder:text-ink-muted refused:cursor-not-allowed refused:bg-surface-muted refused:text-ink-muted aria-invalid:border-danger focus-visible:ring-2 ${focusVisibleRing}`;

/**
 * The field's look without its size: its corners, its rule and its colours in every state. For
 * a control that must read as a field without being one, such as the trigger of a list that
 * opens a panel (`MultiSelect`'s), which takes its room from the page's size itself.
 */
export function fieldLookClassName({
  mono,
  surface,
}: Pick<FieldLook, "mono" | "surface"> = {}): string {
  return `rounded-md border ${mono === true ? "font-mono" : ""} ${inputClasses(surface === "recessed")} ${STATE}`;
}

function look(sizing: string, options: FieldLook): string {
  return `block min-w-0 text-sm outline-none ${sizing} ${fieldLookClassName(options)}`;
}

function sized(size: ControlSize | undefined): string {
  return controlPadding[size ?? "comfortable"];
}

/** The field fills its container unless the caller's placement names a width of its own: two
 *  width utilities on one element are settled by the stylesheet's order, not the attribute's. */
function widthOf(className: string | undefined): string {
  return className !== undefined && /(^|\s)w-/.test(className)
    ? className
    : `w-full ${className ?? ""}`;
}

/** An input's whole class string, for a host that cannot use `Input` (a library's own input).
 *  It fills its container. */
export function inputClassName(options: FieldLook = {}): string {
  return `${look(sized(options.size), options)} w-full`;
}

/** A native select's class string: the input's, with the native arrow replaced by `Select`'s
 *  chevron, so it needs room at its trailing edge. */
export function selectClassName(options: FieldLook = {}): string {
  return `${look(sized(options.size), options)} w-full appearance-none truncate pr-7`;
}

export function textareaClassName(options: FieldLook = {}): string {
  return `${look(AREA_SIZES[options.size ?? "comfortable"], options)} w-full`;
}

type Placement = {
  /** Placement only (a width, a margin, a grid position). The field is `w-full` unless this
   *  names a width (`w-48`). */
  className?: string;
};

export function Input({
  className,
  mono,
  ref,
  size,
  surface,
  ...rest
}: Omit<InputHTMLAttributes<HTMLInputElement>, "className" | "size"> &
  FieldLook &
  Placement & { ref?: Ref<HTMLInputElement> }): ReactNode {
  return (
    <input
      className={`${look(sized(size), { mono, size, surface })} ${widthOf(className)}`}
      ref={ref}
      {...rest}
    />
  );
}

export function Textarea({
  className,
  mono,
  ref,
  size,
  surface,
  ...rest
}: Omit<TextareaHTMLAttributes<HTMLTextAreaElement>, "className"> &
  FieldLook &
  Placement & { ref?: Ref<HTMLTextAreaElement> }): ReactNode {
  return (
    <textarea
      className={`${look(AREA_SIZES[size ?? "comfortable"], { mono, size, surface })} ${widthOf(className)}`}
      ref={ref}
      {...rest}
    />
  );
}

/**
 * A native `<select>` in the field's shape, with the shared chevron (`ChevronIcon`) in place of
 * the platform's arrow. `className` places the wrapper, by the same width rule as `Input`'s; the
 * select fills it.
 */
export function Select({
  children,
  className,
  mono,
  ref,
  size,
  surface,
  ...rest
}: Omit<SelectHTMLAttributes<HTMLSelectElement>, "className" | "size"> &
  FieldLook &
  Placement & { ref?: Ref<HTMLSelectElement> }): ReactNode {
  return (
    <span className={`relative inline-flex min-w-0 ${widthOf(className)}`}>
      <select className={selectClassName({ mono, size, surface })} ref={ref} {...rest}>
        {children}
      </select>
      <span
        className={`pointer-events-none absolute top-1/2 right-2 flex -translate-y-1/2 ${textMutedOnCanvas}`}
      >
        <ChevronIcon expanded={false} />
      </span>
    </span>
  );
}

/** A field's label as a class string, for a host whose label is not `Field`'s (a `legend`). */
export const fieldLabelClassName = `block text-xs font-medium ${textSecondaryOnCanvas}`;

/**
 * One labelled field: the label above its control, and the error under it when the value is
 * refused. The label names the control that carries the id `htmlFor` (`useId()` gives one). The
 * error carries `errorId`, which the control names in its `aria-describedby`, with
 * `aria-invalid`, so a screen reader reads the refusal with the control.
 */
export function Field({
  children,
  className,
  error,
  errorId,
  htmlFor,
  label,
}: {
  children: ReactNode;
  className?: string;
  error?: ReactNode;
  errorId?: string;
  htmlFor: string;
  label: ReactNode;
}): ReactNode {
  return (
    <div className={`flex min-w-0 flex-col gap-2 ${className ?? ""}`}>
      <label className={fieldLabelClassName} htmlFor={htmlFor}>
        {label}
      </label>
      {children}
      {error !== undefined && error !== null && error !== false ? (
        <p className={`text-xs ${dangerText}`} id={errorId} role="alert">
          {error}
        </p>
      ) : null}
    </div>
  );
}
