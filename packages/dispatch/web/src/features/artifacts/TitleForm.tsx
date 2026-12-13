import { Button, FieldControl } from "@legion/design";
import { RefusableButton } from "@legion/design/components/RefusableButton";
import { useFormFocusHandOff } from "@legion/design/hooks/useFocusHandOff";
import { dangerText, linkHoverText, linkText } from "@legion/design/theme/shell-classes";
import {
  type FormEvent,
  type ReactNode,
  type Ref,
  type RefCallback,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";

interface TitleFieldsProps {
  /** The label the submit carries while a press is in flight. */
  readonly busyLabel: string;
  /** What the form is called, which a reader reaches it by. */
  readonly formLabel: string;
  readonly onCancel: () => void;
  readonly pending: boolean;
  /** What the write answered, or undefined while it has answered nothing. */
  readonly problem?: string;
  readonly refusal: string | null;
  /** The id of the line on screen that already says `refusal`. */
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
      /** The locally held title, trimmed before the host receives it. */
      readonly onTitleSubmit: (title: string) => void;
    };

/** Mounted only while open: a create starts with a fresh draft each time. */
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
    /** The form's own hand-off as it leaves (`TitleForm`'s `useFormFocusHandOff`). */
    readonly formRef: RefCallback<HTMLElement>;
    readonly titleBox: Ref<HTMLInputElement>;
  }): ReactNode {
  const [draft, setDraft] = useState("");
  const titleId = useId();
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
      <label className="block min-w-48 flex-1" htmlFor={titleId}>
        <span className="sr-only">Title</span>
        <FieldControl
          className="block min-h-11"
          id={titleId}
          onChange={(event) => {
            const typed = event.target.value;
            if (onTitleSubmit) setDraft(typed);
            onTitleChange?.(typed);
          }}
          placeholder="Title"
          ref={titleBox}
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
      <Button
        className={`min-h-11 shrink-0 ${linkText} ${linkHoverText}`}
        disabled={pending}
        onClick={onCancel}
        variant="ghost"
      >
        Cancel
      </Button>
      {problem === undefined ? null : (
        <p className={`w-full type-body ${dangerText}`} role="alert">
          {problem}
        </p>
      )}
    </form>
  );
}

/** The strip's closed-state action; its control and refusal are drawn by the foundation. */
export interface TitleFormAction {
  readonly label: string;
  readonly onPress: () => void;
  readonly refusal: string | null;
}

/**
 * The strip one title control holds, in both its states: closed it shows `idleAction`, the single
 * button the host offers; open it takes the line it is on and shows the form that types a title
 * and submits it. The control that makes a document (`CreateDocument`) and the one that corrects
 * a title (`useCorrectTitle`) write the same form, and differ only in what it is called, the words
 * on its submit, and what each does with the title, all of which stay with the host.
 *
 * `problem` is the answer to the press the host has, shown where the person pressed; `refusal` is
 * why no press is taken at all, which the submit says (`RefusableButton`). `children` is what the
 * host holds in the strip beside the control, in either state.
 *
 * Opening the form puts the focus in the Title box, so a keyboard reader types at once; a form
 * drawn open takes no focus. Closing it gives the focus back to the control that opened the
 * form - `opener`'s, where that control stands outside the strip (the Artifacts tab's control
 * bar), else `idleAction`, the strip's first button - where the focus was inside the form as it left,
 * or after a press of the reader's in the form, where Safari's pointer press of Cancel or Save
 * leaves it: on the page's main element or the nearest element above the form with a
 * `tabindex`, or on the page's body where there is none (`useFormFocusHandOff`). The reader's own
 * act closes it: Cancel, a submit the host writes nothing for, or a write of theirs that lands.
 * While that write is out the submit is held (`aria-disabled`) and the Title box stays enabled,
 * so the focus stays where the press left it until it lands unless the reader moves it. A focus
 * that the reader has moved out of the form by then stays where it is: one on another control,
 * and one on the page's body that a live update left there after taking away the control they
 * moved to, which no act of theirs caused.
 */
export function TitleForm({
  children,
  idleAction,
  open,
  opener,
  ...fields
}: {
  readonly children?: ReactNode;
  /** The control the strip holds while the form is closed: none where the control that opens it
   *  stands outside the strip (`opener`). */
  readonly idleAction: TitleFormAction | null;
  readonly open: boolean;
  /** Where the control that opened the form stands outside the strip, the way to find it as the
   *  form closes: the focus goes back to it rather than to `idleAction`. */
  readonly opener?: () => HTMLElement | null;
} & TitleFieldsProps &
  TitleControl): ReactNode {
  const strip = useRef<HTMLDivElement>(null);
  const titleBox = useRef<HTMLInputElement>(null);
  // The control that opened the form is read once the close is drawn, which is when `idleAction` is on
  // the page again.
  const formLeft = useFormFocusHandOff(() => opener?.() ?? strip.current?.querySelector("button"));
  const wasOpen = useRef(open);
  useEffect(() => {
    if (open === wasOpen.current) return;
    wasOpen.current = open;
    if (open) titleBox.current?.focus();
  }, [open]);

  return (
    // A strip with nothing to show - closed, its control drawn elsewhere (`opener`), and nothing
    // the host holds beside it - takes no room, so it adds no gap under the bar it stands under.
    <div
      className={`flex min-w-0 flex-wrap items-center gap-2 empty:hidden ${open ? "w-full" : "shrink-0"}`}
      ref={strip}
    >
      {open ? (
        <TitleFields {...fields} formRef={formLeft} titleBox={titleBox} />
      ) : idleAction === null ? null : (
        <RefusableButton
          look="secondary-compact"
          onPress={idleAction.onPress}
          refusal={idleAction.refusal}
        >
          {idleAction.label}
        </RefusableButton>
      )}
      {children}
    </div>
  );
}
