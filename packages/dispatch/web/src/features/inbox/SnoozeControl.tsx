import { createContext, type ReactNode, useContext, useState } from "react";
import {
  ChevronDownIcon,
  ClockIcon,
  dsGhostControl,
  dsGhostTrigger,
  dsGhostTriggerFace,
} from "../../components/design-controls";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { badgeLow, dsLinkText, textMutedOnCanvas } from "../../theme/classes";
import { secondaryButtonCompact } from "../../theme/shell-classes";
import { ASK_SNOOZE_WORDS } from "../ask-body/ask-body-words";
import {
  badgeSelectBadge,
  badgeSelectDesignTrigger,
  badgeSelectDesignWrapper,
} from "../issue/badge-select";
import { Timestamp } from "../refs/Timestamp";
import { KeptNoteNotice } from "../writes/KeptWriteNotice";
import { isIndefinite, SNOOZE_PRESETS } from "./snooze";
import { useAskSnooze } from "./useAskSnooze";

/** No ask: a control drawn outside an Inbox has no selection bar over it. */
const NO_BULK_SNOOZING: ReadonlySet<string> = new Set();

/**
 * The asks the selection bar's own Snooze write is over while that write is out
 * (`useInboxSelection`'s `snoozing`), which the bar empties once the write settles - refused or
 * stopped included. The Inbox provides it over every control it draws, a row's and the reading
 * column's head alike. It is a context, as `AskHandOnWritesContext` is, so that neither the row
 * nor the column's bodies and head pass down one more prop of the list's. With no provider no
 * ask is under the bar.
 */
export const BulkSnoozingContext = createContext<ReadonlySet<string>>(NO_BULK_SNOOZING);

/** The presets' ids, in the order the list offers them. */
const PRESET_IDS: readonly string[] = SNOOZE_PRESETS.map((preset) => preset.id);

const ROW_SNOOZE_ATTRIBUTE = "data-inbox-snooze";
const ROW_SNOOZE_MARKS: ListMarks = { trigger: { [ROW_SNOOZE_ATTRIBUTE]: "" } };
/** The trigger of each Snooze list this control draws, which the Inbox's `h` finds by it and
 *  focuses - the row's own, or, with the reading column on, the column head's: the shared list
 *  hands out no element of its own. */
export const ROW_SNOOZE_SELECTOR = `[${ROW_SNOOZE_ATTRIBUTE}]`;

/**
 * The Snooze badge and the list it opens: the badge is the trigger of the shared list's single
 * pick (`MultiSelect`) of `snooze.ts`'s presets, and the list's text box narrows them as the
 * reader types. A row's own Snooze, the reading column head's and the short row's (each a
 * `SnoozeControl`), and the selection bar's (`Inbox.tsx`) are this control. The badge shows
 * `badge` for the eye alone (`aria-hidden`), so the trigger's name is `label` alone, whatever the
 * badge says. A pick hands `onPick` the moment its preset names, computed at the pick, not when
 * the page rendered. While `held` - a write is out that the pick
 * would race - the trigger is `aria-disabled`, never `disabled`, so it keeps the reader's focus:
 * a press of it opens no list, and a pick from a list that stood open as the hold began writes
 * nothing.
 *
 * `look` is what the trigger draws (dispatch://INFRA-6758): `badge`, the Inbox row's and the
 * pane head's tinted badge, or `design`, the ask card's head - a ghost control of the design
 * language's one height with the clock, whose word gives way to the clock alone below
 * `layout-md` (the width of the frame the card stands in on the new issue page, the window's
 * elsewhere), the list's name staying the trigger's.
 */
export function SnoozePick({
  badge,
  held,
  label,
  look = "badge",
  marks,
  onPick,
  onTriggerFocus,
}: {
  badge: string;
  held: boolean;
  label: string;
  /** What the trigger draws, above. */
  look?: "badge" | "design";
  /** The marks the host's keys find the trigger by. */
  marks: ListMarks;
  onPick: (until: string) => void;
  /** The focus arriving on the trigger from outside the list (`MultiSelect`'s). */
  onTriggerFocus?: (from: Element | null) => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  // Inside `NoTooltips` (the new issue page, which draws the card on its rows) the control sets
  // no `title`: the trigger carries the same words as its name.
  const tooltips = useTooltips();
  const page = usePageWords();
  const design = look === "design";
  return (
    <span
      className={design ? "inline-flex min-w-0" : badgeSelectDesignWrapper}
      title={design && tooltips ? label : undefined}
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
        triggerClassName={design ? dsGhostTrigger : badgeSelectDesignTrigger}
        triggerTextClassName={design ? dsGhostTriggerFace : undefined}
      >
        {design ? (
          // One inline row: the shared trigger draws the words it is given inside a box of its
          // own, which lays them out as a block, so the clock, the word and the chevron stood
          // one under another and the control's content reached 24 px past its 28 px box, over
          // the issue on the head's next line (the row that no badge of the head overlaps the
          // title). That box lays the row out itself (`dsGhostTriggerFace`), so the word stands
          // on the head's one baseline.
          <span className="inline-flex items-center gap-1">
            <ClockIcon />
            {/* Inside `NoTooltips` the control's word is the page's own (R21). */}
            <span
              aria-hidden="true"
              className="sr-only layout-md:not-sr-only"
              {...page?.pageChrome}
            >
              {badge}
            </span>
            <ChevronDownIcon className="hidden layout-md:block" />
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

/**
 * The per-row defer control. On an ordinary row it is the "Snooze" badge and the list of
 * `snooze.ts`'s presets it opens (`SnoozePick`), whose text box narrows them as the reader types.
 * On a row already inside its window it is the return time and the one button that ends the
 * snooze early - nothing else does, which is the point: an agent answering a deferred ask leaves
 * it deferred.
 *
 * A snooze moves its row into Later, which starts folded, and an un-snooze moves it out, either
 * of which would unmount this control. So the write is not this control's: the Inbox holds it,
 * by ask (`useAskSnoozeWrites`), and keeps the row in the band the reader saw it in while the
 * write is out (`heldRow`). Every control drawn for the ask shows that one write - its
 * `Snoozing…`, its refusal and its Retry - whichever of them the reader pressed: the row's own,
 * the reading column's head, the same head in the reading view below 1280 px, and the short row
 * beside the column while the column shows another question. The column's head goes whenever the
 * reader moves the selection, and the write, the held row and a refusal stay. Under the Blocked
 * on you narrowing, which lists no snoozed ask, the row leaves the list at the pick instead: a
 * row a press names as leaving is never kept for the reader's hand in it (`Inbox.tsx`'s
 * `leavingNow`). The move is the feedback for a snooze that lands, made in the commit in which
 * the Inbox lets go of the row. A snooze the server
 * refuses, or one the reader stops, rolls the row's moment back and holds the row no longer, so
 * the next read of the Inbox places it; the reason stays with the ask, shown wherever the row is
 * drawn. A snooze of this ask a reload ended without Dispatch's verdict is said wherever the row
 * is drawn too, while a control is drawn for it (`useAskSnooze`'s `kept`), with Retry and
 * Discard, beside its row in Pending changes. The Snooze list and Un-snooze are held from the
 * press until the commit after their write's answer (`useHeldThroughAnswer`): the list's
 * trigger by `aria-disabled`, with a pick then writing nothing, and Un-snooze by `heldPress`. The
 * Inbox lets go of the row in the answer's own commit, so a row that moves takes its control
 * away while that control is still held.
 * The optimistic moment puts the row inside its window at once, where Un-snooze would be drawn in
 * the list's place; the list stays drawn instead, held, with the return time being saved before
 * it, while its pick's write is out and through the commit after its answer. An un-snooze takes
 * the row out of its window at once the same way, where the list would be drawn in Un-snooze's
 * place, so Un-snooze stays drawn, held, while its write is out and through the commit after its
 * answer. The press is the reader's, and its control - for a pick, the trigger of the list it was
 * made in - stays in the page and held until the row goes with it after the answer, so the focus
 * stays on that control until then, and a second press on it does nothing. That is a row's own
 * Snooze. In the reading column's head
 * (`ReadingPaneHead`) the control goes with the question the column shows, and the Inbox's own
 * hand-off sends the focus to the column's focus stop instead (`Inbox.tsx`). A control taken away
 * at the press would leave the row's going to drop the focus onto the page.
 *
 * The selection bar's Snooze over the rows the reader marked holds the control the same way while
 * that write is out over this ask (`BulkSnoozingContext`): the optimistic moment would draw
 * Un-snooze there too, and a press on it would send a write racing the bar's. The list stays
 * drawn instead, held, with the return time being saved before it, through the commit in which
 * the bar lets go of the row, which is the commit the Inbox moves the row in; a refused or
 * stopped bar write leaves the row where it was, with the reason on the bar, and its ordinary
 * control back in the commit after. One hold covers both writes, so no pick and no press of
 * Snooze or Un-snooze writes while either is out.
 *
 * The badge's `Snoozing…` is drawn for the eye alone (`aria-hidden`) and the list's trigger keeps
 * its name, so the write is said to a screen reader by a polite status of its own while it is
 * out, and that status says nothing once the write is decided.
 *
 * `label` names the row for assistive tech; the Inbox passes the issue key or the document.
 */
export function SnoozeControl({
  askId,
  label,
  look = "badge",
  snoozedUntil,
}: {
  askId: string;
  label: string;
  /** `badge`, the Inbox row's and the pane head's; `design`, the ask card's head
   *  (dispatch://INFRA-6758): the design language's ghost controls with the clock, whose words
   *  give way to the clock alone below `layout-md`. */
  look?: "badge" | "design";
  /** The row's own snooze while its moment is still ahead; null on an ordinary row. */
  snoozedUntil: string | null;
}): ReactNode {
  const write = useAskSnooze(askId);
  const bulkSnoozing = useContext(BulkSnoozingContext).has(askId);
  // A snooze out over this row: its own pick's write, whose variable is a moment where an
  // un-snooze's is null, or the bar's.
  const snoozing = typeof write.pendingUntil === "string" || bulkSnoozing;
  const held = useHeldThroughAnswer(write.pending || bulkSnoozing);
  const pickHeld = useHeldThroughAnswer(snoozing);
  const unsnoozeHeld = useHeldThroughAnswer(write.pendingUntil === null);
  const design = look === "design";
  // `basis-full` inside the header's wrapping row: a refusal is wider than the badge it
  // replaces, so it takes a line of its own rather than drawing over the issue key. Its Retry is
  // held while either write is out, the bar's included, so a Retry cannot race the bar's snooze.
  // A snooze of this ask a reload kept says so in the same place, with Retry and Discard.
  const failure = write.failed ? (
    <div className="basis-full">
      <QueryError
        message={
          write.error ??
          `${ASK_SNOOZE_WORDS.refusal.before} ${label}${ASK_SNOOZE_WORDS.refusal.after}`
        }
        onRetry={write.retry}
        retrying={held}
      />
    </div>
  ) : write.kept === undefined ? null : (
    <KeptNoteNotice className="basis-full" kept={write.kept} />
  );
  // Outside the Blocked on you narrowing the row stays in the band the reader saw it in while
  // the write is out, and a snooze in flight already shows the return time it is saving. What
  // the row cannot say is which way the reader is going, so the in-flight words come from the
  // write that is out - its own, by its variable (a moment is a snooze, null is an un-snooze), or
  // the bar's, which is a snooze - and never from `snoozedUntil`, which by then describes the
  // destination. `pendingUntil` is undefined once the row's own write settles, and the bar's set
  // lets go of the ask once its write does, so a settled row says nothing of the last thing done
  // to it. The word on the control is the page's own (`ASK_SNOOZE_WORDS`), and `spoken` is the
  // same act said before the row it is over.
  const going =
    write.pendingUntil === null
      ? { label: ASK_SNOOZE_WORDS.ending, spoken: "Un-snoozing" }
      : snoozing
        ? { label: ASK_SNOOZE_WORDS.starting, spoken: "Snoozing" }
        : undefined;
  const pendingLabel = going?.label;
  // Drawn first in both branches below and empty while no write is out, so the row keeps its own
  // one status, the same node, across a press: a screen reader reads a status already there when
  // its words change.
  const status = (
    <span className="sr-only" role="status">
      {going === undefined ? null : `${going.spoken} ${label}…`}
    </span>
  );

  // The row's return time, which a snooze in flight already shows: it is the moment being saved.
  // In the design language's look it is the clock and its words, which give way to the clock
  // alone below `layout-md`, with the whole sentence as the control's title where one is drawn.
  const returnTime =
    snoozedUntil === null ? null : design ? (
      <span
        className={`inline-flex h-9 min-w-0 items-center gap-1 text-sm layout-md:h-7 ${dsLinkText}`}
        data-inbox-snoozed-until={snoozedUntil}
        title={isIndefinite(snoozedUntil) ? ASK_SNOOZE_WORDS.until_cleared : undefined}
      >
        <ClockIcon paused={isIndefinite(snoozedUntil)} />
        <span className="sr-only layout-md:not-sr-only">
          {isIndefinite(snoozedUntil) ? (
            ASK_SNOOZE_WORDS.until_cleared
          ) : (
            <>
              {ASK_SNOOZE_WORDS.back} <Timestamp at={snoozedUntil} />
            </>
          )}
        </span>
      </span>
    ) : (
      <span className={`text-xs ${textMutedOnCanvas}`} data-inbox-snoozed-until={snoozedUntil}>
        {isIndefinite(snoozedUntil) ? (
          ASK_SNOOZE_WORDS.until_cleared
        ) : (
          <>
            {ASK_SNOOZE_WORDS.back} <Timestamp at={snoozedUntil} />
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
          aria-label={`${ASK_SNOOZE_WORDS.un_snooze} ${label}`}
          className={design ? dsGhostControl : secondaryButtonCompact}
          {...heldPress(held, () => write.submit(null))}
          type="button"
        >
          {pendingLabel ?? ASK_SNOOZE_WORDS.un_snooze}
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
        badge={pendingLabel ?? ASK_SNOOZE_WORDS.snooze}
        held={held}
        label={`${ASK_SNOOZE_WORDS.snooze} ${label}`}
        look={look}
        marks={ROW_SNOOZE_MARKS}
        onPick={(until) => write.submit(until)}
      />
      {failure}
    </>
  );
}
