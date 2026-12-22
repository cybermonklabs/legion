import {
  type ComponentPropsWithRef,
  createContext,
  type ReactNode,
  type Ref,
  useContext,
  useId,
  useRef,
} from "react";
import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";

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

/** A field's control: the rule is its border, and its focus is the theme's outline beside it, so
 *  an invalid field's danger rule never hides the focus. */
const CONTROL_LOOK =
  "w-full rounded-md border border-border-strong bg-bg px-2 text-sm text-text placeholder:text-text-muted aria-invalid:border-danger focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus";

export function Label({
  htmlFor,
  children,
}: {
  readonly htmlFor: string;
  readonly children: string;
}) {
  return (
    <label className="text-xs font-semibold text-text-muted" htmlFor={htmlFor}>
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

/** The label, the control, its description and its error, stacked in that order. The control
 *  takes its id, its description and its invalid state from the field. */
export function Field({
  label,
  description,
  error,
  children,
}: {
  readonly label: string;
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
    <div className="flex min-w-0 flex-col gap-1">
      <Label htmlFor={id}>{label}</Label>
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

/** A one-line field. Its frame holds the coarse pointer's target, and a press on the frame
 *  outside the input puts the focus in the input. The input is positioned, so it paints above
 *  the target and a press on it places the caret. */
export function Input({ type = "text", ref, ...props }: InputProps) {
  const { id, describedBy, invalid } = useFieldControl();
  const input = useRef<HTMLInputElement | null>(null);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the frame forwards a press around the input to it; the input itself takes the keys.
    <span
      className={`${CONTROL_TARGET} block`}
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
        className={`relative ${CONTROL_FACE} ${CONTROL_LOOK}`}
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
      className={`${CONTROL_LOOK} block py-1`}
      id={id}
      rows={rows}
    />
  );
}
