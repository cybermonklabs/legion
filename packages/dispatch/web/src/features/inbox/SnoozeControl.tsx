import { Button } from "@legion/design/ui";
import { createContext, type ReactNode, useContext, useState } from "react";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { type ListMarks, MultiSelect, type MultiSelectProps } from "../../components/MultiSelect";
import { badgeLow, textMutedOnCanvas } from "../../theme/classes";
import { badgeSelectBadge, badgeSelectWrapper } from "../issue/badge-select";
import { KeptNoteNotice, KeptWriteNotice } from "../writes/KeptWriteNotice";
import { RowsLeftContext } from "./rows-left";
import { isIndefinite, SNOOZE_PRESETS } from "./snooze";
import { useAskSnooze } from "./useAskSnooze";

const NO_BULK_SNOOZING: ReadonlySet<string> = new Set();

export const BulkSnoozingContext = createContext<ReadonlySet<string>>(NO_BULK_SNOOZING);

const PRESET_IDS: readonly string[] = SNOOZE_PRESETS.map((preset) => preset.id);

const ROW_SNOOZE_ATTRIBUTE = "data-inbox-snooze";
export const ROW_SNOOZE_MARKS: ListMarks = { trigger: { [ROW_SNOOZE_ATTRIBUTE]: "" } };
export const ROW_SNOOZE_SELECTOR = `[${ROW_SNOOZE_ATTRIBUTE}]`;

interface SnoozePicking {
  readonly drawn?: boolean;
  readonly held: boolean;
  readonly label: string;
  readonly marks: ListMarks;
  readonly onPick: (until: string) => void;
  readonly onTriggerFocus?: (from: Element | null) => void;
}

export function useSnoozePick({
  drawn = true,
  held,
  label,
  marks,
  onPick,
  onTriggerFocus,
}: SnoozePicking) {
  const [open, setOpen] = useState(false);
  if (open && !drawn) setOpen(false);
  return {
    ariaDisabled: held,
    emptyMessage: "No snooze time matches that.",
    label,
    marks,
    mode: "single",
    onOpenChange: (next: boolean) => setOpen(next && !held),
    onPick: (id: string) => {
      if (held) return;
      const preset = SNOOZE_PRESETS.find((option) => option.id === id);
      if (preset !== undefined) onPick(preset.until(new Date()));
    },
    onTriggerFocus,
    open,
    optionLabel: (id: string) => SNOOZE_PRESETS.find((preset) => preset.id === id)?.label,
    options: PRESET_IDS,
    searchLabel: "Search snooze times",
  } satisfies MultiSelectProps;
}

export function SnoozePick({ badge, ...picking }: SnoozePicking & { badge: string }): ReactNode {
  const list = useSnoozePick(picking);
  return (
    <span className={`${badgeSelectWrapper} xl:any-pointer-coarse:min-h-11`}>
      <MultiSelect {...list} triggerLook="bare">
        <span aria-hidden="true" className={`${badgeSelectBadge} ${badgeLow.bg} ${badgeLow.text}`}>
          {badge}
        </span>
      </MultiSelect>
    </span>
  );
}

export function useSnoozeWrite(askId: string | undefined, snoozedUntil: string | null) {
  const write = useAskSnooze(askId);
  const bulkSnoozing = useContext(BulkSnoozingContext);
  const rowsLeft = useContext(RowsLeftContext);
  const inBulk = askId !== undefined && bulkSnoozing.has(askId);
  const snoozing = typeof write.pendingUntil === "string" || inBulk;
  const held = useHeldThroughAnswer(write.pending || inBulk);
  const pickHeld = useHeldThroughAnswer(snoozing);
  const unsnoozeHeld = useHeldThroughAnswer(write.pendingUntil === null);
  const going = write.pendingUntil === null ? "Un-snoozing" : snoozing ? "Snoozing" : undefined;
  return {
    going,
    held,
    left: askId === undefined || rowsLeft.has(askId),
    unsnoozes: unsnoozeHeld || (snoozedUntil !== null && !pickHeld),
    write,
  };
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
  const { going, held, left, unsnoozes, write } = useSnoozeWrite(askId, snoozedUntil);
  if (left) return null;
  const failure = write.failed ? (
    <div className="basis-full">
      <KeptWriteNotice
        alert
        message={write.error ?? `Could not snooze ${label}.`}
        onDiscard={write.discard}
        onRetry={write.retry}
        retrying={held}
      />
    </div>
  ) : write.kept === undefined ? null : (
    <KeptNoteNotice className="basis-full" kept={write.kept} />
  );
  const pendingLabel = going === undefined ? undefined : `${going}…`;
  return (
    <>
      <span className="sr-only" role="status">
        {going === undefined ? null : `${going} ${label}…`}
      </span>
      {snoozedUntil === null ? null : (
        <span className={`text-xs ${textMutedOnCanvas}`} data-inbox-snoozed-until={snoozedUntil}>
          {isIndefinite(snoozedUntil) ? (
            "Snoozed until you clear it"
          ) : (
            <>
              Back <Timestamp at={snoozedUntil} />
            </>
          )}
        </span>
      )}
      {unsnoozes ? (
        <span className="inline-flex xl:any-pointer-coarse:my-2">
          <Button
            aria-label={`${pendingLabel ?? "Un-snooze"} ${label}`}
            data-inbox-unsnooze=""
            {...heldPress(held, () => write.submit(null))}
            pending={held}
            variant="secondary-compact"
          >
            {pendingLabel ?? "Un-snooze"}
          </Button>
        </span>
      ) : (
        <SnoozePick
          badge={pendingLabel ?? "Snooze"}
          held={held}
          label={`Snooze ${label}`}
          marks={ROW_SNOOZE_MARKS}
          onPick={(until) => write.submit(until)}
        />
      )}
      {failure}
    </>
  );
}
