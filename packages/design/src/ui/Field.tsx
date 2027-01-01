import {
  type ComponentPropsWithRef,
  createContext,
  type ReactNode,
  type Ref,
  useContext,
  useId,
  useRef,
} from "react";
import {
  FIELD_LABEL,
  FIELD_LOOK,
  FIELD_STACK,
  INPUT_FRAME,
  INPUT_LOOK,
  LIST_ARROW_HIDDEN,
} from "./field-look";
import { usePaletteMark } from "./PaletteScope";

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
    <label {...usePaletteMark()} className={FIELD_LABEL} htmlFor={htmlFor}>
      {children}
    </label>
  );
}

export function Description({ id, children }: { readonly id: string; readonly children: string }) {
  return (
    <span {...usePaletteMark()} className="text-xs text-text-muted" id={id}>
      {children}
    </span>
  );
}

export function ErrorText({ id, children }: { readonly id: string; readonly children: string }) {
  return (
    <span {...usePaletteMark()} className="text-xs text-danger" id={id}>
      {children}
    </span>
  );
}

export function Field({
  label,
  labelHidden = false,
  description,
  error,
  invalid = error !== undefined,
  describedBy,
  children,
}: {
  readonly label: string;
  readonly labelHidden?: boolean;
  readonly description?: string;
  readonly error?: string;
  readonly invalid?: boolean;
  readonly describedBy?: string;
  readonly children: ReactNode;
}) {
  const id = useId();
  const descriptionId = `${id}-description`;
  const errorId = `${id}-error`;
  const describedByIds = [
    description === undefined ? undefined : descriptionId,
    error === undefined ? undefined : errorId,
    describedBy,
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
          describedBy: describedByIds === "" ? undefined : describedByIds,
          invalid,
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
  readonly type?: "text" | "search" | "email" | "url" | "number" | "date" | "time" | "password";
  readonly listArrowHidden?: boolean;
  readonly mono?: boolean;
};

function assign<T>(ref: Ref<T> | undefined, node: T | null): void {
  if (typeof ref === "function") ref(node);
  else if (ref !== null && ref !== undefined) ref.current = node;
}

export function Input({
  type = "text",
  listArrowHidden = false,
  mono = false,
  ref,
  ...props
}: InputProps) {
  const { id, describedBy, invalid } = useFieldControl();
  const input = useRef<HTMLInputElement | null>(null);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the frame forwards a press around the input to it; the input itself takes the keys.
    <span
      className={INPUT_FRAME}
      ref={(node) => {
        // probe: a native listener makes the browser count the frame as a tap target
        if (node !== null && !(node as unknown as { __probeTap?: boolean }).__probeTap) {
          (node as unknown as { __probeTap?: boolean }).__probeTap = true;
          node.addEventListener("mousedown", () => undefined);
        }
      }}
      onMouseDown={(event) => {
        if (event.target === input.current) return;
        event.preventDefault();
        input.current?.focus();
      }}
    >
      <input
        {...props}
        {...usePaletteMark()}
        aria-describedby={describedBy}
        aria-invalid={invalid || undefined}
        className={`${INPUT_LOOK} ${listArrowHidden ? LIST_ARROW_HIDDEN : ""} ${mono ? "font-mono" : ""}`}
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
> & {
  readonly mono?: boolean;
};

export function Textarea({ rows = 3, mono = false, ...props }: TextareaProps) {
  const { id, describedBy, invalid } = useFieldControl();
  return (
    <textarea
      {...props}
      {...usePaletteMark()}
      aria-describedby={describedBy}
      aria-invalid={invalid || undefined}
      className={`${FIELD_LOOK} block py-1 ${mono ? "font-mono" : ""}`}
      id={id}
      rows={rows}
    />
  );
}
