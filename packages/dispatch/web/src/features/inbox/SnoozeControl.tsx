import type { ReactNode } from "react";
import {
  ChevronDownIcon,
  ClockIcon,
  dsGhostControl,
  dsGhostSelectBox,
  dsOverlaySelect,
} from "../../components/design-controls";
import { QueryError } from "../../components/QueryError";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { badgeLow, dsLinkText, textMutedOnCanvas } from "../../theme/classes";
import { secondaryButtonCompact } from "../../theme/shell-classes";
import { ASK_SNOOZE_WORDS } from "../ask-body/ask-body-words";
import { badgeSelectBadge, badgeSelectOverlay, badgeSelectWrapper } from "../issue/badge-select";
import { Timestamp } from "../refs/Timestamp";
import { useLiveRegistration } from "../writes/useKeyedWrite";
import { isIndefinite, SNOOZE_PRESETS } from "./snooze";
import { useAskSnooze } from "./useAskSnooze";

/**
 * The per-row defer control. On an ordinary row it is the "Snooze" badge with the same
 * invisible native `<select>` the priority and assignee pickers use, so the menu is one tap on
 * a phone and one keyboard interaction on a desktop; the picks are `snooze.ts`'s presets and
 * the moment is computed when the reader picks, not when the page rendered. On a row already
 * inside its window it is the return time and the one button that ends the snooze early -
 * nothing else does, which is the point: an agent answering a deferred ask leaves it deferred.
 *
 * A snooze folds its row out of the list, which would unmount this control and take its
 * `Snoozing…` and its refusal with it - so, exactly as `AssignToMe` does for the optimistic
 * assignment that can drop a row out of the assignee filter, it tells the Inbox while its write
 * is live and the Inbox keeps the row rendered until it settles. The fold is the feedback for a
 * snooze that lands; a snooze the
 * server refuses rolls the row back with the reason still attached to it.
 *
 * `label` names the row for assistive tech; the Inbox passes the issue key or the document.
 */
export function SnoozeControl({
  askId,
  label,
  look = "badge",
  onLive,
  snoozedUntil,
}: {
  askId: string;
  label: string;
  /** `badge`, the Inbox row's and the pane head's; `design`, the ask card's head
   *  (dispatch://INFRA-6758): a ghost control of the design language's one height with the
   *  clock, whose words give way to the clock alone on a phone, the name staying its label. */
  look?: "badge" | "design";
  /** Registers the row of the ask its write is of while that write is in flight or failed;
   *  unregistered once it settles cleanly or the control unmounts. */
  onLive: (askId: string, live: boolean) => void;
  /** The row's own snooze while its moment is still ahead; null on an ordinary row. */
  snoozedUntil: string | null;
}): ReactNode {
  const write = useAskSnooze(askId);
  // Inside `NoTooltips` (the new issue page, which draws the card on its rows) the control
  // sets no `title`: the select inside it carries the same words as its `aria-label`.
  const tooltips = useTooltips();
  const page = usePageWords();
  // The row held is the one the live snooze is of, which is this row's unless a host has drawn
  // the control for another ask since that press (`useAskSnooze`).
  useLiveRegistration(write.liveAskId, onLive);
  // `basis-full` inside the header's wrapping row: a refusal is wider than the badge it
  // replaces, so it takes a line of its own rather than drawing over the issue key.
  const failure = write.failed ? (
    <div className="basis-full">
      <QueryError
        message={
          write.error ??
          `${ASK_SNOOZE_WORDS.refusal.before} ${label}${ASK_SNOOZE_WORDS.refusal.after}`
        }
        onRetry={write.retry}
        retrying={write.pending}
      />
    </div>
  ) : null;
  // Which band the row sits in is the optimistic update's answer and is right either way -
  // a snooze in flight already shows the return time it is saving. What the row cannot say is
  // which way the reader is going, so the in-flight label comes from the write's own variable
  // (a moment is a snooze, null is an un-snooze) and never from `snoozedUntil`, which by then
  // describes the destination. It is read only while a write is live: `variables` outlives the
  // write, so a settled row would otherwise keep reporting the last thing it did.
  const pendingLabel = !write.pending
    ? undefined
    : write.pendingUntil === null
      ? ASK_SNOOZE_WORDS.ending
      : ASK_SNOOZE_WORDS.starting;

  if (snoozedUntil !== null && look === "design") {
    const indefinite = isIndefinite(snoozedUntil);
    return (
      <>
        <span
          className={`inline-flex h-7 min-w-0 items-center gap-1 text-sm max-md:h-9 ${dsLinkText}`}
          data-inbox-snoozed-until={snoozedUntil}
          title={indefinite ? ASK_SNOOZE_WORDS.until_cleared : undefined}
        >
          <ClockIcon paused={indefinite} />
          <span className="max-md:sr-only">
            {indefinite ? (
              ASK_SNOOZE_WORDS.until_cleared
            ) : (
              <>
                {ASK_SNOOZE_WORDS.back} <Timestamp at={snoozedUntil} />
              </>
            )}
          </span>
        </span>
        <button
          aria-label={`${ASK_SNOOZE_WORDS.un_snooze} ${label}`}
          className={dsGhostControl}
          disabled={write.pending}
          onClick={() => write.submit(null)}
          type="button"
        >
          {pendingLabel ?? ASK_SNOOZE_WORDS.un_snooze}
        </button>
        {failure}
      </>
    );
  }

  if (look === "design") {
    return (
      <>
        <span
          className={dsGhostSelectBox}
          title={tooltips ? `${ASK_SNOOZE_WORDS.snooze} ${label}` : undefined}
        >
          <ClockIcon />
          {/* Inside `NoTooltips` the control's word is the page's own (R21). */}
          <span aria-hidden="true" className="max-md:sr-only" {...page?.pageChrome}>
            {pendingLabel ?? ASK_SNOOZE_WORDS.snooze}
          </span>
          <ChevronDownIcon className="max-md:hidden" />
          <select
            aria-label={`${ASK_SNOOZE_WORDS.snooze} ${label}`}
            className={dsOverlaySelect}
            data-inbox-snooze=""
            onChange={(event) => {
              const preset = SNOOZE_PRESETS.find((option) => option.id === event.target.value);
              if (preset !== undefined) write.submit(preset.until(new Date()));
            }}
            value=""
          >
            <option value="">{ASK_SNOOZE_WORDS.snooze_more}</option>
            {SNOOZE_PRESETS.map((preset) => (
              <option key={preset.id} value={preset.id}>
                {preset.label}
              </option>
            ))}
          </select>
        </span>
        {failure}
      </>
    );
  }

  if (snoozedUntil !== null) {
    return (
      <>
        <span className={`text-xs ${textMutedOnCanvas}`} data-inbox-snoozed-until={snoozedUntil}>
          {isIndefinite(snoozedUntil) ? (
            ASK_SNOOZE_WORDS.until_cleared
          ) : (
            <>
              {ASK_SNOOZE_WORDS.back} <Timestamp at={snoozedUntil} />
            </>
          )}
        </span>
        <button
          aria-label={`${ASK_SNOOZE_WORDS.un_snooze} ${label}`}
          className={secondaryButtonCompact}
          disabled={write.pending}
          onClick={() => write.submit(null)}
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
      <span className={badgeSelectWrapper}>
        <span aria-hidden="true" className={`${badgeSelectBadge} ${badgeLow.bg} ${badgeLow.text}`}>
          {pendingLabel ?? ASK_SNOOZE_WORDS.snooze}
        </span>
        <select
          aria-label={`${ASK_SNOOZE_WORDS.snooze} ${label}`}
          className={badgeSelectOverlay}
          data-inbox-snooze=""
          onChange={(event) => {
            const preset = SNOOZE_PRESETS.find((option) => option.id === event.target.value);
            if (preset !== undefined) write.submit(preset.until(new Date()));
          }}
          value=""
        >
          <option value="">{ASK_SNOOZE_WORDS.snooze_more}</option>
          {SNOOZE_PRESETS.map((preset) => (
            <option key={preset.id} value={preset.id}>
              {preset.label}
            </option>
          ))}
        </select>
      </span>
      {failure}
    </>
  );
}
