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
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import { dangerText, pressClearance } from "../../theme/shell-classes";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";

interface TitleFieldsProps {
  readonly busyLabel: string;
  readonly checking?: boolean;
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

let keptDraft = "";

function TitleFields({
  busyLabel,
  checking = false,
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
  const [draft, setDraft] = useState(keptDraft);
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
      <div className="min-w-48 flex-1">
        <Field label="Title" labelHidden>
          <Input
            onChange={(event) => {
              const typed = event.target.value;
              if (onTitleSubmit !== undefined) {
                keptDraft = typed;
                setDraft(typed);
              }
              onTitleChange?.(typed);
            }}
            placeholder="Title"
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
