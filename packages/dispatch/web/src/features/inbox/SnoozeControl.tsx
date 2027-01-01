import { Button } from "@legion/design/ui";
import { createContext, type ReactNode, type Ref, useContext, useRef, useState } from "react";
import { createPortal } from "react-dom";
import {
  ChevronDownIcon,
  ClockIcon,
  dsGhostControlOn,
  dsGhostTrigger,
  dsGhostTriggerFace,
} from "../../components/design-controls";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { Timestamp, timeTitle } from "../../components/list/age";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
import { RefusalHost } from "../../components/refusal-host";
import { useTooltips } from "../../components/tooltips";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { badgeLow, pageHairBorder, pagePaperBg, textMutedOnCanvas } from "../../theme/classes";
import { badgeSelectBadge, badgeSelectTrigger, badgeSelectWrapper } from "../issue/badge-select";
import { KeptNoteNotice, KeptWriteNotice } from "../writes/KeptWriteNotice";
import { RowsLeftContext } from "./rows-left";
import { isIndefinite, SNOOZE_PRESETS } from "./snooze";
import { useAskSnooze } from "./useAskSnooze";

const NO_BULK_SNOOZING: ReadonlySet<string> = new Set();

export const BulkSnoozingContext = createContext<ReadonlySet<string>>(NO_BULK_SNOOZING);

const PRESET_IDS: readonly string[] = SNOOZE_PRESETS.map((preset) => preset.id);

const ROW_SNOOZE_ATTRIBUTE = "data-inbox-snooze";
const ROW_SNOOZE_MARKS: ListMarks = { trigger: { [ROW_SNOOZE_ATTRIBUTE]: "" } };
export const ROW_SNOOZE_SELECTOR = `[${ROW_SNOOZE_ATTRIBUTE}]`;
const CONTROL_SELECTOR = `${ROW_SNOOZE_SELECTOR}, [data-inbox-unsnooze]`;

function SnoozedUntil({ until }: { until: string }): ReactNode {
  return (
    <span className="@max-card-head-snooze-date/askhead:sr-only">
      {isIndefinite(until) ? (
        "Snoozed until you clear it"
      ) : (
        <>
          Back <Timestamp at={until} />
        </>
      )}
    </span>
  );
}

export function SnoozePick({
  badge,
  held,
  label,
  look = "badge",
  marks,
  onPick,
  onTriggerFocus,
  ref,
}: {
  badge: string;
  held: boolean;
  label: string;
  look?: "badge" | "design";
  marks: ListMarks;
  onPick: (until: string) => void;
  onTriggerFocus?: (from: Element | null) => void;
  ref?: Ref<HTMLSpanElement>;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const tooltips = useTooltips();
  return (
    <span
      className={
        look === "design"
          ? "inline-flex min-w-0"
          : `${badgeSelectWrapper} xl:any-pointer-coarse:min-h-11`
      }
      ref={ref}
      title={look === "design" && tooltips ? label : undefined}
    >
      <MultiSelect
        ariaDisabled={held}
        chevron={false}
        emptyMessage="No snooze time matches that."
        label={label}
        marks={marks}
        mode="single"
        onOpenChange={(next) => setOpen(next && !held)}
        onPick={(id) => {
          if (held) return;
          const preset = SNOOZE_PRESETS.find((option) => option.id === id);
          if (preset !== undefined) onPick(preset.until(new Date()));
        }}
        onTriggerFocus={onTriggerFocus}
        open={open}
        optionLabel={(id) => SNOOZE_PRESETS.find((preset) => preset.id === id)?.label}
        options={PRESET_IDS}
        searchLabel="Search snooze times"
        triggerClassName={
          look === "design"
            ? `${dsGhostTrigger} ask-tight:min-w-7 ask-tight:justify-center ask-tight:px-1`
            : badgeSelectTrigger
        }
        triggerTextClassName={look === "design" ? dsGhostTriggerFace : undefined}
      >
        {look === "design" ? (
          <span className="inline-flex items-center gap-1">
            <ClockIcon />
            <span
              aria-hidden="true"
              className="max-md:sr-only @max-card-head-snooze-word/askhead:sr-only"
            >
              {badge}
            </span>
            <ChevronDownIcon className="max-md:hidden ask-tight:hidden" />
          </span>
        ) : (
          <span
            aria-hidden="true"
            className={`${badgeSelectBadge} ${badgeLow.bg} ${badgeLow.text}`}
          >
            {badge}
          </span>
        )}
      </MultiSelect>
    </span>
  );
}

export function SnoozeControl({
  askId,
  label,
  look = "badge",
  snoozedUntil,
}: {
  askId: string;
  label: string;
  look?: "badge" | "design";
  snoozedUntil: string | null;
}): ReactNode {
  const tooltips = useTooltips();
  const write = useAskSnooze(askId);
  const bulkSnoozing = useContext(BulkSnoozingContext).has(askId);
  const left = useContext(RowsLeftContext).has(askId);
  const snoozing = typeof write.pendingUntil === "string" || bulkSnoozing;
  const held = useHeldThroughAnswer(write.pending || bulkSnoozing);
  const refusalHost = useContext(RefusalHost);
  const pickHeld = useHeldThroughAnswer(snoozing);
  const unsnoozeHeld = useHeldThroughAnswer(write.pendingUntil === null);
  const statusRef = useRef<HTMLSpanElement>(null);
  const pressed = useRef(false);
  const controlLeft = useFocusHandOff(
    () => statusRef.current?.parentElement?.querySelector<HTMLElement>(CONTROL_SELECTOR),
    pressed
  );
  if (left) return null;
  const submit = (until: string | null) => {
    pressed.current = true;
    write.submit(until);
  };
  const inHostRow = look === "design" && refusalHost !== null;
  const failureClass = inHostRow
    ? undefined
    : look === "design"
      ? `absolute top-full right-0 z-30 min-w-64 rounded-md border p-2 ${pageHairBorder} ${pagePaperBg}`
      : "basis-full";
  const notice = write.failed ? (
    <div className={failureClass}>
      <KeptWriteNotice
        alert
        compact={inHostRow}
        message={write.error ?? `Could not snooze ${label}.`}
        onDiscard={write.discard}
        onRetry={write.retry}
        retrying={held}
      />
    </div>
  ) : write.kept === undefined ? null : (
    <KeptNoteNotice className={failureClass} compact={inHostRow} kept={write.kept} />
  );
  const failure =
    notice === null || !inHostRow || refusalHost === null
      ? notice
      : createPortal(notice, refusalHost);
  const going = write.pendingUntil === null ? "Un-snoozing" : snoozing ? "Snoozing" : undefined;
  const pendingLabel = going === undefined ? undefined : `${going}…`;
  const status = (
    <span className="sr-only" ref={statusRef} role="status">
      {going === undefined ? null : `${going} ${label}…`}
    </span>
  );
  const snoozedWords =
    snoozedUntil === null
      ? ""
      : isIndefinite(snoozedUntil)
        ? ". Snoozed until you clear it"
        : `. Snoozed until ${timeTitle(new Date(snoozedUntil))}`;

  const returnTime =
    snoozedUntil === null ? null : (
      <span
        className={`${look === "design" ? "whitespace-nowrap max-md:hidden" : ""} text-xs ${textMutedOnCanvas}`}
        data-inbox-snoozed-until={snoozedUntil}
      >
        {look === "design" ? (
          <SnoozedUntil until={snoozedUntil} />
        ) : isIndefinite(snoozedUntil) ? (
          "Snoozed until you clear it"
        ) : (
          <>
            Back <Timestamp at={snoozedUntil} />
          </>
        )}
      </span>
    );

  if (unsnoozeHeld || (snoozedUntil !== null && !pickHeld)) {
    const unsnooze = {
      "aria-label": `${pendingLabel ?? "Un-snooze"} ${label}`,
      "data-inbox-unsnooze": "",
      ...heldPress(held, () => submit(null)),
      ref: controlLeft,
    };
    return (
      <>
        {status}
        {returnTime}
        {look === "design" ? (
          // biome-ignore lint/plugin/native-control: the word gives way to the room in the card's head, and the clock has a second form for a snooze without an end; the design Button always draws its words and has no such clock
          <button
            {...unsnooze}
            className={`${dsGhostControlOn} ask-tight:min-w-7 ask-tight:justify-center ask-tight:px-1`}
            title={tooltips ? `Un-snooze ${label}${snoozedWords}` : undefined}
            type="button"
          >
            <ClockIcon paused={snoozedUntil !== null && isIndefinite(snoozedUntil)} />
            <span className="max-md:sr-only @max-card-head-snooze-word/askhead:sr-only">
              {pendingLabel ?? "Un-snooze"}
            </span>
          </button>
        ) : (
          <span className="inline-flex xl:any-pointer-coarse:my-2">
            <Button {...unsnooze} pending={held} variant="secondary-compact">
              {pendingLabel ?? "Un-snooze"}
            </Button>
          </span>
        )}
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
        look={look}
        marks={ROW_SNOOZE_MARKS}
        onPick={submit}
        ref={controlLeft}
      />
      {failure}
    </>
  );
}
