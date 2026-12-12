import type {
  InputHTMLAttributes,
  ReactNode,
  Ref,
  SelectHTMLAttributes,
  TextareaHTMLAttributes,
} from "react";

import { textMutedOnCanvas } from "../theme/classes";
import { dangerText, inputClasses, textSecondaryOnCanvas } from "../theme/shell-classes";
import { type ControlSize, controlPadding } from "./control-names";

/**
 * The one field (`DESIGN.md`): an input, a select and a textarea in one shape, and `Field`, which
 * labels one. Nothing on `main` draws it yet: a page takes it when it is moved onto the control
 * system. A search box is not a field: it is `SearchBox.tsx`.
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

/** The type at each size: 14 px at the comfortable size, 13 px at the compact ones. */
const TYPE: Record<ControlSize, string> = {
  comfortable: "text-sm",
  compact: "text-[13px]",
  toolbar: "text-[13px]",
};

/** The textarea's own sizes: it has no fixed height, only the same inset and type. */
const AREA_SIZES: Record<ControlSize, string> = {
  comfortable: "min-h-16 px-3 py-2 text-sm",
  compact: "min-h-14 px-2 py-1 text-[13px]",
  toolbar: "min-h-14 px-2 py-1 text-[13px]",
};

/** The text, the placeholder, the look while disabled and the rule of a refused value. Each is
 *  a theme token, and each pair is one `classes.ts` holds to its contrast. */
const STATE =
  "text-ink-primary placeholder:text-ink-muted disabled:cursor-not-allowed disabled:bg-surface-muted disabled:text-ink-muted aria-invalid:border-danger";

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
  return `block min-w-0 outline-none ${sizing} ${fieldLookClassName(options)}`;
}

function sized(size: ControlSize | undefined): string {
  const at = size ?? "comfortable";
  return `${controlPadding[at]} ${TYPE[at]}`;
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
 *  own chevron, so it needs room at its trailing edge. */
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
 * A native `<select>` in the field's shape, with one chevron of its own in place of the
 * platform's arrow. `className` places the wrapper (its width); the select fills it.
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
    <span className={`relative inline-flex min-w-0 ${className ?? "w-full"}`}>
      <select className={selectClassName({ mono, size, surface })} ref={ref} {...rest}>
        {children}
      </select>
      <svg
        aria-hidden="true"
        className={`pointer-events-none absolute top-1/2 right-2 size-4 -translate-y-1/2 ${textMutedOnCanvas}`}
        fill="none"
        viewBox="0 0 16 16"
      >
        <path
          d="M4.5 6.5 8 10l3.5-3.5"
          stroke="currentColor"
          strokeLinecap="round"
          strokeLinejoin="round"
          strokeWidth="1.5"
        />
      </svg>
    </span>
  );
}

/** A field's label as a class string, for a host whose label is not `Field`'s (a `legend`). */
export const fieldLabelClassName = `block text-[13px] font-medium ${textSecondaryOnCanvas}`;
/** The line under a field that says what it is for. */
export const fieldHintClassName = `text-xs ${textMutedOnCanvas}`;

/**
 * One labelled field: the label above its control, a hint under it, and the error in the hint's
 * place. The label names the control that carries the id `htmlFor` (`useId()` gives one). `hint`
 * and `error` are plain lines: a control that should be described by one passes its own
 * `aria-describedby` and the same id as `hintId`.
 */
export function Field({
  children,
  className,
  error,
  hint,
  hintId,
  htmlFor,
  label,
}: {
  children: ReactNode;
  className?: string;
  error?: ReactNode;
  hint?: ReactNode;
  hintId?: string;
  htmlFor: string;
  label: ReactNode;
}): ReactNode {
  const below =
    error !== undefined && error !== null && error !== false ? (
      <p className={`text-xs ${dangerText}`} id={hintId} role="alert">
        {error}
      </p>
    ) : hint === undefined ? null : (
      <p className={fieldHintClassName} id={hintId}>
        {hint}
      </p>
    );
  return (
    <div className={`flex min-w-0 flex-col gap-1.5 ${className ?? ""}`}>
      <label className={fieldLabelClassName} htmlFor={htmlFor}>
        {label}
      </label>
      {children}
      {below}
    </div>
  );
}
