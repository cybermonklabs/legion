import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { Button, Field, Input } from "@legion/design/ui";
import { type ReactNode, type Ref, type RefObject, useLayoutEffect, useRef, useState } from "react";
import type { BarActionProps } from "../../components/BarAction";
import { PLUS_GLYPH } from "../../components/bar-look";
import { barActionOrMoreIn } from "../../components/control-names";
import { ACTION_BOUND_MS, ARM_ON_PRESS, landWhole } from "../../components/focus-place";
import { refusedFor } from "../../components/held-press";
import { pressClearance } from "../../theme/shell-classes";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { usePriorityWrites } from "./priority-writes";

const NEW_PRIORITY_LABEL = "New priority";

const UNTITLED_REFUSAL = "The new priority needs a title.";

function noLandingPastBound(): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>();
  window.setTimeout(() => resolve(false), ACTION_BOUND_MS);
  return promise;
}

export function newPriorityActionIn(root: Element | null): HTMLElement | null {
  return barActionOrMoreIn(root, NEW_PRIORITY_LABEL);
}

interface NewPriorityFormProps {
  readonly formRef?: Ref<HTMLFormElement>;
  readonly keptTitle: RefObject<string>;
  readonly onAdd: (title: string) => void;
  readonly onClose: () => void;
}

export function NewPriorityForm({
  formRef,
  keptTitle,
  onAdd,
  onClose,
}: NewPriorityFormProps): ReactNode {
  const [title, setTitle] = useState(() => keptTitle.current);
  const refusal = title.trim() === "" ? UNTITLED_REFUSAL : undefined;
  return (
    <form
      {...ARM_ON_PRESS}
      aria-label={NEW_PRIORITY_LABEL}
      className={`flex basis-full flex-wrap items-center gap-2 ${pressClearance}`}
      onSubmit={(event) => {
        event.preventDefault();
        const named = title.trim();
        if (named === "") return;
        onAdd(named);
      }}
      ref={formRef}
    >
      <div className="w-full min-w-0 flex-none sm:w-auto sm:min-w-64 sm:flex-1">
        <Field label="Title of the new priority" labelHidden>
          <Input
            maxLength={ISSUE_TITLE_MAX}
            onChange={(event) => {
              const typed = event.target.value;
              keptTitle.current = typed;
              setTitle(typed);
            }}
            placeholder="What the new priority is"
            value={title}
          />
        </Field>
      </div>
      <Button {...refusedFor(refusal)} title={refusal} type="submit">
        Add priority
      </Button>
      <Button onClick={onClose}>Cancel</Button>
    </form>
  );
}

export function useNewPriority({
  opener,
  formRef,
  onAdd,
}: {
  opener: () => HTMLElement | null;
  formRef?: Ref<HTMLFormElement>;
  onAdd?: (landed: Promise<boolean>) => void;
}): { action?: BarActionProps; form?: NewPriorityFormProps } {
  const { add, canWrite } = usePriorityWrites();
  const [adding, setAdding] = useState(false);
  const keptTitle = useRef("");
  const returning = useRef(false);
  useLayoutEffect(() => {
    if (adding || !returning.current) return;
    returning.current = false;
    const button = opener();
    if (button !== null) landWhole(button);
  });
  if (!canWrite) return {};
  const close = () => {
    keptTitle.current = "";
    returning.current = true;
    setAdding(false);
  };
  return {
    action: {
      icon: PLUS_GLYPH,
      label: NEW_PRIORITY_LABEL,
      onPress: () => setAdding((was) => !was),
    },
    form: adding
      ? {
          formRef,
          keptTitle,
          onAdd: (named) => {
            const landed = add.mutateAsync({ title: named }).then(
              () => true,
              (refusal: unknown) => (endedWithoutVerdict(refusal) ? noLandingPastBound() : false)
            );
            close();
            onAdd?.(landed);
          },
          onClose: close,
        }
      : undefined,
  };
}

export function NewPriority({
  onAdd,
  onGone,
}: {
  onAdd?: (landed: Promise<boolean>) => void;
  onGone?: (heldFocus: boolean) => void;
}): ReactNode {
  const opener = useRef<HTMLButtonElement>(null);
  const formRef = useRef<HTMLFormElement>(null);
  const { action, form } = useNewPriority({ opener: () => opener.current, formRef, onAdd });
  const onGoneRef = useRef(onGone);
  onGoneRef.current = onGone;
  useLayoutEffect(
    () => () => {
      const focused = document.activeElement;
      onGoneRef.current?.(
        focused !== null &&
          (focused === opener.current || formRef.current?.contains(focused) === true)
      );
    },
    []
  );
  if (action === undefined) return null;
  return (
    <>
      <Button onClick={(event) => action.onPress(event.currentTarget)} ref={opener}>
        {action.label}
      </Button>
      {form === undefined ? null : <NewPriorityForm {...form} />}
    </>
  );
}
