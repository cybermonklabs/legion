import { Button, Field, Icon, Input, TextButton } from "@legion/design/ui";
import {
  type FormEvent,
  type ReactNode,
  type Ref,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { armHeldClick } from "../../components/held-press";
import { PeoplePicker, peopleWith } from "../../components/PeoplePicker";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, textSecondaryOnCanvas } from "../../theme/shell-classes";

export const SHORT_PAGES = { pageSize: 5, pageSizes: [5, 25, 50] } as const;

export function ListSection({
  add,
  children,
  count,
  headingRef,
  note,
  title,
}: {
  readonly add?: ReactNode;
  readonly children: ReactNode;
  readonly count: number | undefined;
  readonly headingRef?: Ref<HTMLHeadingElement>;
  readonly note?: string | undefined;
  readonly title: string;
}): ReactNode {
  return (
    <div className="min-w-0">
      <div className="flex min-h-9 items-center justify-between gap-2 md:min-h-7 any-pointer-coarse:min-h-11">
        <div className={`flex items-center gap-2 text-xs ${textSecondaryOnCanvas}`}>
          <h2 className="font-semibold" ref={headingRef} tabIndex={-1}>
            {title}
          </h2>
          {count === undefined ? null : <span className="tabular-nums">{count}</span>}
        </div>
        {add}
      </div>
      {note === undefined ? null : <p className={`pb-1 text-xs ${textMutedOnCanvas}`}>{note}</p>}
      <div className="mt-1">{children}</div>
    </div>
  );
}

export function SettingNote({ children }: { readonly children: string }): ReactNode {
  return <p className={`text-xs ${textMutedOnCanvas}`}>{children}</p>;
}

export function SettingProblems({ problems }: { readonly problems: readonly string[] }): ReactNode {
  return problems.length === 0 ? null : (
    <div className={`space-y-1 text-sm wrap-anywhere ${dangerText}`} role="alert">
      {problems.map((problem) => (
        <p key={problem}>{problem}</p>
      ))}
    </div>
  );
}

export function Unread({ children }: { readonly children: string }): ReactNode {
  return <span className={textMutedOnCanvas}>{children}</span>;
}

export function PersonSetting({
  held = false,
  label,
  onPick,
  person,
  without,
}: {
  readonly held?: boolean;
  readonly label: string;
  readonly onPick: (person: string) => void;
  readonly person: string;
  readonly without?: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [wanted, setWanted] = useState(false);
  const onReach = () => setWanted(true);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handlers only start the people list's read when a reader reaches for the list's trigger, which is the button inside, so the wrapper needs no role of its own.
    <div
      className="-ml-2 grid grid-cols-[minmax(0,max-content)] not-any-pointer-coarse:-my-1 any-pointer-coarse:min-h-11 any-pointer-coarse:items-center"
      onFocus={onReach}
      onPointerEnter={onReach}
      onTouchStart={onReach}
    >
      <PeoplePicker
        ariaDisabled={held}
        label={label}
        mode="single"
        onOpenChange={(next) => setOpen(next && !held)}
        onPick={(picked) => {
          if (picked !== person) onPick(picked);
        }}
        open={open}
        rows={(logins) => (without === undefined ? peopleWith(person, logins) : logins)}
        triggerLook="plain"
        value={person === "" ? undefined : person}
        wanted={wanted}
        without={without}
      >
        <span className="flex min-w-0 items-center gap-1 font-normal">
          <span className="truncate" title={person === "" ? undefined : person}>
            {person === "" ? "None" : person}
          </span>
          <Icon name="chevron-down" />
        </span>
      </PeoplePicker>
    </div>
  );
}

export function TextSetting({
  label,
  mayEdit = true,
  onSave,
  pending,
  placeholder,
  refuse,
  value,
}: {
  readonly label: string;
  readonly mayEdit?: boolean;
  readonly onSave: (value: string) => void;
  readonly pending: boolean;
  readonly placeholder: string;
  readonly refuse: (value: string) => string | undefined;
  readonly value: string;
}): ReactNode {
  const [editing, setEditing] = useState(false);
  const edit = useRef<HTMLButtonElement>(null);
  const formRef = useFormFocusHandOff(() => edit.current);
  if (editing) {
    return (
      <TextSettingForm
        formRef={formRef}
        label={label}
        onCancel={() => setEditing(false)}
        onSave={(typed) => {
          setEditing(false);
          if (typed !== value) onSave(typed);
        }}
        placeholder={placeholder}
        refuse={refuse}
        value={value}
      />
    );
  }
  return (
    <div className="flex min-w-0 flex-wrap items-baseline gap-x-3 any-pointer-coarse:min-h-11 any-pointer-coarse:content-center">
      <span className={value === "" ? textMutedOnCanvas : undefined}>
        {value === "" ? "None" : value}
      </span>
      {mayEdit ? (
        <TextButton
          aria-label={`Edit ${label}`}
          onClick={(event) => {
            armHeldClick(event);
            setEditing(true);
          }}
          pending={pending}
          ref={edit}
          tone="muted"
        >
          Edit
        </TextButton>
      ) : null}
    </div>
  );
}

function TextSettingForm({
  formRef,
  label,
  onCancel,
  onSave,
  placeholder,
  refuse,
  value,
}: {
  readonly formRef: Ref<HTMLFormElement>;
  readonly label: string;
  readonly onCancel: () => void;
  readonly onSave: (value: string) => void;
  readonly placeholder: string;
  readonly refuse: (value: string) => string | undefined;
  readonly value: string;
}): ReactNode {
  const [draft, setDraft] = useState(value);
  const [refusal, setRefusal] = useState<string>();
  const refusalId = useId();
  const field = useRef<HTMLInputElement>(null);
  useEffect(() => {
    field.current?.focus();
    field.current?.select();
  }, []);
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const typed = draft.trim();
    const refused = typed === "" ? undefined : refuse(typed);
    if (refused === undefined) onSave(typed);
    else setRefusal(refused);
  };
  return (
    <form
      className="flex min-w-0 flex-wrap items-center gap-2 any-pointer-coarse:gap-y-4"
      onSubmit={save}
      ref={formRef}
    >
      <div className="min-w-48 flex-1">
        <Field
          describedBy={refusal === undefined ? undefined : refusalId}
          invalid={refusal !== undefined}
          label={label}
          labelHidden
        >
          <Input
            autoComplete="off"
            onChange={(event) => {
              setDraft(event.target.value);
              setRefusal(undefined);
            }}
            onKeyDown={(event) => {
              if (event.key !== "Escape" || inputMethodKey(event)) return;
              event.stopPropagation();
              onCancel();
            }}
            placeholder={placeholder}
            ref={field}
            spellCheck={false}
            title={draft === "" ? undefined : draft}
            value={draft}
          />
        </Field>
      </div>
      <Button type="submit" variant="primary">
        Save
      </Button>
      <Button onClick={onCancel}>Cancel</Button>
      {refusal === undefined ? null : (
        <p className={`w-full text-sm ${dangerText}`} id={refusalId} role="alert">
          {refusal}
        </p>
      )}
    </form>
  );
}
