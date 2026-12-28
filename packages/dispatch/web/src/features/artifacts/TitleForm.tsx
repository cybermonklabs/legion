import {
  type FormEvent,
  type ReactNode,
  type Ref,
  type RefCallback,
  useEffect,
  useRef,
  useState,
} from "react";

import { heldField } from "../../components/held-press";
import { RefusableButton } from "../../components/RefusableButton";
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import { dangerText, inputClasses, linkHoverText, linkText } from "../../theme/shell-classes";

interface TitleFieldsProps {
  readonly busyLabel: string;
  readonly formLabel: string;
  readonly onCancel: () => void;
  readonly pending: boolean;
  readonly problem?: string;
  readonly refusal: string | null;
  readonly refusalShownBy?: string;
  readonly submitLabel: string;
}

type TitleControl =
  | {
      readonly title: string;
      readonly onSubmit: (event: FormEvent<HTMLFormElement>) => void;
      readonly onTitleChange: (title: string) => void;
      readonly onTitleSubmit?: never;
    }
  | {
      readonly title?: never;
      readonly onSubmit?: never;
      readonly onTitleChange?: (title: string) => void;
      readonly onTitleSubmit: (title: string) => void;
    };

function TitleFields({
  busyLabel,
  formLabel,
  onCancel,
  onSubmit,
  onTitleChange,
  onTitleSubmit,
  pending,
  problem,
  refusal,
  refusalShownBy,
  submitLabel,
  title,
  titleBox,
  formRef,
}: TitleFieldsProps &
  TitleControl & {
    readonly formRef: RefCallback<HTMLElement>;
    readonly titleBox: Ref<HTMLInputElement>;
  }): ReactNode {
  const [draft, setDraft] = useState("");
  return (
    <form
      aria-label={formLabel}
      className="flex w-full min-w-0 flex-wrap items-center gap-2"
      onSubmit={
        onSubmit ??
        ((event) => {
          event.preventDefault();
          onTitleSubmit(draft.trim());
        })
      }
      ref={formRef}
    >
      <label className="block min-w-48 flex-1">
        <span className="sr-only">Title</span>
        <input
          aria-label="Title"
          className={`block min-h-11 w-full rounded-lg border px-3 py-2 text-sm ${inputClasses(true)}`}
          onChange={(event) => {
            const typed = event.target.value;
            if (onTitleSubmit !== undefined) setDraft(typed);
            onTitleChange?.(typed);
          }}
          placeholder="Title"
          ref={titleBox}
          {...heldField(pending)}
          required
          value={title ?? draft}
        />
      </label>
      <RefusableButton
        busy={pending ? busyLabel : undefined}
        className="min-h-11 shrink-0"
        refusal={refusal}
        refusalShownBy={refusalShownBy}
        type="submit"
      >
        {submitLabel}
      </RefusableButton>
      <button
        className={`min-h-11 shrink-0 text-sm font-medium ${linkText} ${linkHoverText}`}
        disabled={pending}
        onClick={onCancel}
        type="button"
      >
        Cancel
      </button>
      {problem === undefined ? null : (
        <p className={`w-full text-sm ${dangerText}`} role="alert">
          {problem}
        </p>
      )}
    </form>
  );
}

export function TitleForm({
  children,
  idle,
  open,
  opener,
  ...fields
}: {
  readonly children?: ReactNode;
  readonly idle: ReactNode;
  readonly open: boolean;
  readonly opener?: () => HTMLElement | null;
} & TitleFieldsProps &
  TitleControl): ReactNode {
  const strip = useRef<HTMLDivElement>(null);
  const titleBox = useRef<HTMLInputElement>(null);
  const formLeft = useFormFocusHandOff(() => opener?.() ?? strip.current?.querySelector("button"));
  const wasOpen = useRef(open);
  useEffect(() => {
    if (open === wasOpen.current) return;
    wasOpen.current = open;
    if (open) titleBox.current?.focus();
  }, [open]);

  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-2 empty:hidden ${open ? "w-full" : "shrink-0"}`}
      ref={strip}
    >
      {open ? <TitleFields {...fields} formRef={formLeft} titleBox={titleBox} /> : idle}
      {children}
    </div>
  );
}
