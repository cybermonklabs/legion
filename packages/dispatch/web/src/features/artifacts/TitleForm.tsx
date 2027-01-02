import { Button, Field, Input } from "@legion/design/ui";
import {
  type FormEvent,
  type ReactNode,
  type Ref,
  type RefCallback,
  useEffect,
  useRef,
  useState,
} from "react";

import { armHeldClick } from "../../components/held-press";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import { dangerText, pressClearance } from "../../theme/shell-classes";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";

interface TitleFieldsProps {
  readonly busyLabel: string;
  readonly cancelOnEscape?: boolean;
  readonly checking?: boolean;
  readonly fieldLabel?: string;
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
  cancelOnEscape = false,
  checking = false,
  fieldLabel = "Title",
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
  const busy = pending || checking;
  return (
    <form
      aria-label={formLabel}
      className={`flex w-full min-w-0 flex-wrap items-center gap-2 ${pressClearance}`}
      onSubmit={
        onSubmit ??
        ((event) => {
          event.preventDefault();
          onTitleSubmit(draft.trim());
        })
      }
      ref={formRef}
    >
      <div className="min-w-0 flex-1 basis-48">
        <Field label={fieldLabel} labelHidden>
          <Input
            onChange={(event) => {
              const typed = event.target.value;
              if (onTitleSubmit !== undefined) setDraft(typed);
              onTitleChange?.(typed);
            }}
            onKeyDown={(event) => {
              if (!cancelOnEscape || event.key !== "Escape" || inputMethodKey(event)) return;
              event.preventDefault();
              event.stopPropagation();
              onCancel();
            }}
            placeholder={fieldLabel}
            ref={titleBox}
            required
            value={title ?? draft}
          />
        </Field>
      </div>
      <Button
        onClick={armHeldClick}
        pending={busy}
        refused={
          refusal !== null && refusalShownBy !== undefined
            ? { id: refusalShownBy, words: refusal }
            : (refusal ?? undefined)
        }
        type="submit"
        variant="primary"
      >
        {busy ? busyLabel : submitLabel}
      </Button>
      <Button onClick={onCancel} pending={pending} variant="link">
        Cancel
      </Button>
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
  open,
  opener,
  unanswered,
  ...fields
}: {
  readonly children?: ReactNode;
  readonly open: boolean;
  readonly opener?: () => HTMLElement | null;
  readonly unanswered?: string;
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
      className={`flex min-w-0 flex-wrap items-center gap-2 empty:hidden ${open || children === undefined ? "w-full" : "shrink-0"}`}
      ref={strip}
    >
      {open ? <TitleFields {...fields} formRef={formLeft} titleBox={titleBox} /> : children}
      {unanswered === undefined ? null : (
        <div className="w-full">
          <LandedWithoutAnswer what={unanswered} />
        </div>
      )}
    </div>
  );
}
