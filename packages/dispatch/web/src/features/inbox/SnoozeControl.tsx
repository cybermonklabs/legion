import { createContext, type ReactNode, type RefObject, useContext, useRef, useState } from "react";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { badgeLow, textMutedOnCanvas } from "../../theme/classes";
import { secondaryButtonCompact } from "../../theme/shell-classes";
import { badgeSelectBadge, badgeSelectTrigger, badgeSelectWrapper } from "../issue/badge-select";
import { KeptNoteNotice } from "../writes/KeptWriteNotice";
import { RowsLeftContext } from "./rows-left";
import { isIndefinite, SNOOZE_PRESETS } from "./snooze";
import { useAskSnooze } from "./useAskSnooze";

export const BulkSnoozingContext = createContext<ReadonlySet<string>>(new Set());

export type SnoozeFocus = RefObject<HTMLElement | null>;
const snoozeOrigins = new WeakMap<HTMLElement, SnoozeFocus>();

export function openSnooze(control: HTMLElement, origin: SnoozeFocus): void {
  snoozeOrigins.set(control, origin);
  try {
    control.click();
  } finally {
    snoozeOrigins.delete(control);
  }
}

const PRESET_IDS: readonly string[] = SNOOZE_PRESETS.map((preset) => preset.id);

const ROW_SNOOZE_ATTRIBUTE = "data-inbox-snooze";
const ROW_SNOOZE_MARKS: ListMarks = { trigger: { [ROW_SNOOZE_ATTRIBUTE]: "" } };
export const ROW_SNOOZE_SELECTOR = `[${ROW_SNOOZE_ATTRIBUTE}]`;

export function SnoozePick({
  badge,
  held,
  label,
  marks,
  onPick,
  onTriggerFocus,
}: {
  badge: string;
  held: boolean;
  label: string;
  marks: ListMarks;
  onPick: (until: string) => void;
  onTriggerFocus?: (from: Element | null) => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const returnFocus = useRef<SnoozeFocus | undefined>(undefined);
  return (
    <span
      className={badgeSelectWrapper}
      onClickCapture={(event) => {
        if (open) return;
        const trigger = event.target instanceof Element ? event.target.closest("button") : null;
        returnFocus.current = trigger === null ? undefined : snoozeOrigins.get(trigger);
      }}
    >
      <MultiSelect
        ariaDisabled={held}
        chevron={false}
        emptyMessage="No snooze time matches that."
        label={label}
        marks={marks}
        mode="single"
        onOpenChange={(next) => {
          if (!next || held) returnFocus.current = undefined;
          setOpen(next && !held);
        }}
        onPick={(id) => {
          if (held) return;
          const preset = SNOOZE_PRESETS.find((option) => option.id === id);
          if (preset !== undefined) onPick(preset.until(new Date()));
        }}
        onTriggerFocus={onTriggerFocus}
        open={open}
        optionLabel={(id) => SNOOZE_PRESETS.find((preset) => preset.id === id)?.label}
        options={PRESET_IDS}
        returnFocusRef={returnFocus.current}
        searchLabel="Search snooze times"
        triggerClassName={badgeSelectTrigger}
      >
        <span aria-hidden="true" className={`${badgeSelectBadge} ${badgeLow.bg} ${badgeLow.text}`}>
          {badge}
        </span>
      </MultiSelect>
    </span>
  );
}

export function SnoozeControl({
  askId,
  label,
  snoozedUntil,
}: {
  askId: string;
  label: string;
  snoozedUntil: string | null;
}): ReactNode {
  const write = useAskSnooze(askId);
  const bulkSnoozing = useContext(BulkSnoozingContext).has(askId);
  const left = useContext(RowsLeftContext).has(askId);
  const snoozing = typeof write.pendingUntil === "string" || bulkSnoozing;
  const held = useHeldThroughAnswer(write.pending || bulkSnoozing);
  const pickHeld = useHeldThroughAnswer(snoozing);
  const unsnoozeHeld = useHeldThroughAnswer(write.pendingUntil === null);
  if (left) return null;
  const failure = write.failed ? (
    <div className="basis-full">
      <QueryError
        message={write.error ?? `Could not snooze ${label}.`}
        onRetry={write.retry}
        retrying={held}
      />
    </div>
  ) : write.kept === undefined ? null : (
    <KeptNoteNotice className="basis-full" kept={write.kept} />
  );
  const going = write.pendingUntil === null ? "Un-snoozing" : snoozing ? "Snoozing" : undefined;
  const pendingLabel = going === undefined ? undefined : `${going}…`;
  const status = (
    <span className="sr-only" role="status">
      {going === undefined ? null : `${going} ${label}…`}
    </span>
  );

  const returnTime =
    snoozedUntil === null ? null : (
      <span className={`text-xs ${textMutedOnCanvas}`} data-inbox-snoozed-until={snoozedUntil}>
        {isIndefinite(snoozedUntil) ? (
          "Snoozed until you clear it"
        ) : (
          <>
            Back <Timestamp at={snoozedUntil} />
          </>
        )}
      </span>
    );

  if (unsnoozeHeld || (snoozedUntil !== null && !pickHeld)) {
    return (
      <>
        {status}
        {returnTime}
        <button
          aria-label={`${pendingLabel ?? "Un-snooze"} ${label}`}
          className={secondaryButtonCompact}
          {...heldPress(held, () => write.submit(null))}
          type="button"
        >
          {pendingLabel ?? "Un-snooze"}
        </button>
        {failure}
      </>
    );
  }

  return (
    <>
      {status}
      {returnTime}
      <SnoozePick
        badge={pendingLabel ?? "Snooze"}
        held={held}
        label={`Snooze ${label}`}
        marks={ROW_SNOOZE_MARKS}
        onPick={(until) => write.submit(until)}
      />
      {failure}
    </>
  );
}
