import {
  type ComponentPropsWithRef,
  createContext,
  type ReactNode,
  type Ref,
  useContext,
  useId,
  useRef,
} from "react";
import { FIELD_LABEL, FIELD_LOOK, FIELD_STACK, INPUT_FRAME, INPUT_LOOK } from "./field-look";

interface FieldControl {
  readonly id: string;
  readonly describedBy: string | undefined;
  readonly invalid: boolean;
}

const FieldContext = createContext<FieldControl | null>(null);

function useFieldControl(): FieldControl {
  const control = useContext(FieldContext);
  if (control === null) throw new Error("an Input or Textarea is drawn inside a Field");
  return control;
}

export function Label({
  htmlFor,
  children,
}: {
  readonly htmlFor: string;
  readonly children: string;
}) {
  return (
    <label className={FIELD_LABEL} htmlFor={htmlFor}>
      {children}
    </label>
  );
}

export function Description({ id, children }: { readonly id: string; readonly children: string }) {
  return (
    <span className="text-xs text-text-muted" id={id}>
      {children}
    </span>
  );
}

export function ErrorText({ id, children }: { readonly id: string; readonly children: string }) {
  return (
    <span className="text-xs text-danger" id={id}>
      {children}
    </span>
  );
}

export function Field({
  label,
  labelHidden = false,
  description,
  error,
  children,
}: {
  readonly label: string;
  readonly labelHidden?: boolean;
  readonly description?: string;
  readonly error?: string;
  readonly children: ReactNode;
}) {
  const id = useId();
  const descriptionId = `${id}-description`;
  const errorId = `${id}-error`;
  const describedBy = [
    description === undefined ? undefined : descriptionId,
    error === undefined ? undefined : errorId,
  ]
    .filter((part) => part !== undefined)
    .join(" ");
  return (
    <div className={`${FIELD_STACK} ${labelHidden ? "relative" : ""}`}>
      {labelHidden ? (
        <label className="sr-only" htmlFor={id}>
          {label}
        </label>
      ) : (
        <Label htmlFor={id}>{label}</Label>
      )}
      <FieldContext.Provider
        value={{
          id,
          describedBy: describedBy === "" ? undefined : describedBy,
          invalid: error !== undefined,
        }}
      >
        {children}
      </FieldContext.Provider>
      {description === undefined ? null : (
        <Description id={descriptionId}>{description}</Description>
      )}
      {error === undefined ? null : <ErrorText id={errorId}>{error}</ErrorText>}
    </div>
  );
}

export type InputProps = Omit<
  ComponentPropsWithRef<"input">,
  "aria-describedby" | "aria-invalid" | "children" | "className" | "id" | "style" | "type"
> & {
  readonly type?: "text" | "search" | "email" | "url" | "number" | "date" | "password";
};

function assign<T>(ref: Ref<T> | undefined, node: T | null): void {
  if (typeof ref === "function") ref(node);
  else if (ref !== null && ref !== undefined) ref.current = node;
}

export function Input({ type = "text", ref, ...props }: InputProps) {
  const { id, describedBy, invalid } = useFieldControl();
  const input = useRef<HTMLInputElement | null>(null);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the frame forwards a press around the input to it; the input itself takes the keys.
    <span
      className={INPUT_FRAME}
      onMouseDown={(event) => {
        if (event.target === input.current) return;
        event.preventDefault();
        input.current?.focus();
      }}
    >
      <input
        {...props}
        aria-describedby={describedBy}
        aria-invalid={invalid || undefined}
        className={INPUT_LOOK}
        id={id}
        ref={(node) => {
          input.current = node;
          assign(ref, node);
        }}
        type={type}
      />
    </span>
  );
}

export type TextareaProps = Omit<
  ComponentPropsWithRef<"textarea">,
  "aria-describedby" | "aria-invalid" | "children" | "className" | "id" | "style"
>;

export function Textarea({ rows = 3, ...props }: TextareaProps) {
  const { id, describedBy, invalid } = useFieldControl();
  return (
    <textarea
      {...props}
      aria-describedby={describedBy}
      aria-invalid={invalid || undefined}
      className={`${FIELD_LOOK} block py-1`}
      id={id}
      rows={rows}
    />
  );
}
