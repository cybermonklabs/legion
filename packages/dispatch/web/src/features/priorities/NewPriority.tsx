import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, type Ref, type RefObject, useLayoutEffect, useRef, useState } from "react";
import type { BarActionProps } from "../../components/BarAction";
import { PLUS_GLYPH } from "../../components/bar-look";
import { barActionOrMoreIn, controlPadding } from "../../components/control-names";
import { ACTION_BOUND_MS, ARM_ON_PRESS, landWhole } from "../../components/focus-place";
import { surfaceMutedHoverBg } from "../../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  surfaceBg,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { usePriorityWrites } from "./priority-writes";

const NEW_PRIORITY_LABEL = "New priority";

function noLandingPastBound(): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>();
  window.setTimeout(() => resolve(false), ACTION_BOUND_MS);
  return promise;
}

const BUTTON = `rounded-lg border text-sm ${controlPadding.toolbar} ${borderDefault} ${surfaceMutedHoverBg}`;

export function newPriorityActionIn(root: Element | null): HTMLElement | null {
  return barActionOrMoreIn(root, NEW_PRIORITY_LABEL);
}

function NewPriorityForm({
  formRef,
  keptTitle,
  onAdd,
  onClose,
}: {
  formRef?: Ref<HTMLFormElement>;
  keptTitle: RefObject<string>;
  onAdd: (title: string) => void;
  onClose: () => void;
}): ReactNode {
  const [title, setTitle] = useState(() => keptTitle.current);
  return (
    <form
      {...ARM_ON_PRESS}
      aria-label={NEW_PRIORITY_LABEL}
      className="flex basis-full flex-wrap items-center gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        const named = title.trim();
        if (named === "") return;
        onAdd(named);
      }}
      ref={formRef}
    >
      <input
        aria-label="Title of the new priority"
        className={`w-full min-w-0 flex-none rounded-lg border text-sm sm:w-auto sm:min-w-64 sm:flex-1 ${controlPadding.toolbar} ${borderDefault} ${surfaceBg} ${textPrimaryOnCanvas}`}
        maxLength={ISSUE_TITLE_MAX}
        onChange={(event) => {
          const typed = event.target.value;
          keptTitle.current = typed;
          setTitle(typed);
        }}
        placeholder="What the new priority is"
        value={title}
      />
      <button
        className={`${BUTTON} disabled:opacity-40 ${focusVisibleRing}`}
        disabled={title.trim() === ""}
        type="submit"
      >
        Add priority
      </button>
      <button className={BUTTON} onClick={onClose} type="button">
        Cancel
      </button>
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
}): { action?: BarActionProps; form: ReactNode } {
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
  if (!canWrite) return { form: null };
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
    form: adding ? (
      <NewPriorityForm
        formRef={formRef}
        keptTitle={keptTitle}
        onAdd={(named) => {
          const landed = add.mutateAsync({ title: named }).then(
            () => true,
            (refusal: unknown) => (endedWithoutVerdict(refusal) ? noLandingPastBound() : false)
          );
          close();
          onAdd?.(landed);
        }}
        onClose={close}
      />
    ) : null,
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
      {/* biome-ignore lint/plugin/native-control: main's own New priority control; the design Button takes no className, so it cannot draw this one unchanged */}
      <button
        className={BUTTON}
        onClick={(event) => action.onPress(event.currentTarget)}
        ref={opener}
        type="button"
      >
        {action.label}
      </button>
      {form}
    </>
  );
}
