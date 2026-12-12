import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { heldField } from "./held-press";
import {
  FIELD_ERROR_INPUT_CLASS,
  FIELD_ERROR_TEXT_CLASS,
  FIELD_INPUT_CLASS,
  FIELD_LABEL_CLASS,
  FOCUS_RING_CLASS,
  FOCUS_RING_INSET_CLASS,
} from "./recipes";

type ControlState = { held?: boolean; error?: string; insetFocus?: boolean };
export type FieldControlProps = ControlState &
  (
    | (ComponentPropsWithRef<"input"> & { as?: "input" | "search" | "date" })
    | (ComponentPropsWithRef<"textarea"> & { as: "textarea" })
  );

/** The one-node editor, also usable inside a host's own labelled field or search composition. */
export function FieldControl(props: FieldControlProps) {
  const { held = false, error, insetFocus = false, className, readOnly, ...control } = props;
  let look = FIELD_INPUT_CLASS;
  if (error) look = look.replace("border-border-strong", FIELD_ERROR_INPUT_CLASS);
  if (insetFocus) look = look.replace(FOCUS_RING_CLASS, FOCUS_RING_INSET_CLASS);
  const shared = {
    ...heldField(held),
    readOnly: held || readOnly,
    "aria-invalid": error ? (true as const) : props["aria-invalid"],
    className: [look, className].filter(Boolean).join(" "),
  };
  if (control.as === "textarea") {
    const { as: _as, ...textarea } = control;
    return <textarea {...textarea} {...shared} />;
  }
  const { as = "input", type, ...input } = control;
  return <input {...input} {...shared} type={as === "input" ? (type ?? "text") : as} />;
}

export type FieldBoxProps = ComponentPropsWithRef<"div">;

/** Stacks the label, value or editor, error word, and status in that order. */
export function FieldBox({ className, ...props }: FieldBoxProps) {
  return (
    <div
      {...props}
      className={["flex min-w-0 flex-col gap-1", className].filter(Boolean).join(" ")}
    />
  );
}

export type FieldProps = FieldControlProps & {
  label: string;
  status?: ReactNode;
  statusText?: string;
};

/** A labelled field; a read-only value is selectable text rather than a disabled editor. */
export function Field({ label, error, status, statusText, readOnly, ...control }: FieldProps) {
  const generatedId = useId();
  const id = control.id ?? generatedId;
  const errorId = `${id}-error`;
  const statusId = `${id}-status`;
  const labelId = `${id}-label`;
  const hasStatus = status !== undefined || statusText !== undefined;
  const describedBy =
    [control["aria-describedby"], error ? errorId : undefined, hasStatus ? statusId : undefined]
      .filter(Boolean)
      .join(" ") || undefined;
  return (
    <FieldBox>
      <label id={labelId} htmlFor={id} className={FIELD_LABEL_CLASS}>
        {label}
      </label>
      {readOnly ? (
        <output
          id={id}
          aria-labelledby={labelId}
          aria-describedby={describedBy}
          className="select-text type-body text-text"
        >
          {control.value ?? control.defaultValue}
        </output>
      ) : (
        <FieldControl {...control} id={id} error={error} aria-describedby={describedBy} />
      )}
      {error && (
        <span id={errorId} className={FIELD_ERROR_TEXT_CLASS}>
          {error}
        </span>
      )}
      {hasStatus && (
        <span id={statusId} role="status" className="type-meta text-text-muted">
          {status ?? statusText}
        </span>
      )}
    </FieldBox>
  );
}
