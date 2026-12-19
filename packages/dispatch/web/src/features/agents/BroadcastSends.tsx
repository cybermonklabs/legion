import type { DeliveryAttemptState } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { broadcastQuery } from "../../api/queries";
import type { BroadcastCreated } from "../../api/types";
import { RefusableButton } from "../../components/RefusableButton";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  secondaryButtonCompact,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { deliveryOutcomeState } from "../conversation/delivery";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { WHOLE_TEXT } from "../refs/task-comments";
import { SendExpiredError, SendInterruptedError, SendStoppedError } from "../writes/keyed-write";
import { StopTrying } from "../writes/StopTrying";
import { useWriteSelection, useWrites } from "../writes/write-store";
import { DISCARD_LABEL } from "../writes/write-words";
import {
  type BroadcastSend,
  type BroadcastSendRow,
  broadcastRows,
  enqueueBroadcast,
} from "./broadcast-queue";

/**
 * The Agents page's hold on its broadcasts (`broadcast-queue.ts`). Send hands its request off at
 * the press (`enqueue`) - the page clears the draft and the selection with it, so the next
 * broadcast can be written at once - and the writes go one request at a time, in press order,
 * each under its key until Dispatch decides it. A send carries its own request, so a waiting send
 * keeps the draft it was pressed with. The request is all a send orders: Dispatch answers as soon
 * as the broadcast is made and delivers behind that answer, so two broadcasts can reach one agent
 * in either order.
 *
 * `rows` is every send the queue holds, newest press first, each with its own state, so a later
 * send never hides an earlier one's failure. Nothing navigates while a send is queued or on the
 * wire; once the only send the strip lists succeeds, and it was pressed on this visit, the page
 * opens its broadcast as it always has, unless the human has already started another
 * (`composing`). While the strip lists any other send, a failure kept from an earlier visit
 * included, the page stays and each row links its broadcast. A sent row leaves with the page; a
 * failed one stays until Retry or Restore draft takes it; and one still out when the page unmounts
 * is shown with its outcome on the next visit, or after a reload.
 */
export function useBroadcastQueue(composing: boolean): {
  enqueue: (send: BroadcastSend) => void;
  /** Takes a failed send off the list: for Restore draft to hand its draft back, or for Discard
   *  to drop one that ended without Dispatch's verdict. */
  dismiss: (row: BroadcastSendRow) => void;
  /** Sends a failed send's very request again, at the back of the line and in its own row. */
  retry: (row: BroadcastSendRow) => void;
  /** Stops trying a late send once the attempt in flight settles (Stop trying). */
  stop: (row: BroadcastSendRow) => void;
  rows: readonly BroadcastSendRow[];
} {
  const navigate = useNavigate();
  const writes = useWrites();
  const rows = useWriteSelection("broadcasts", broadcastRows);
  const [openedAt] = useState(Date.now);
  // A same-tick double press reaches the handler twice before React re-renders without the
  // composer, so the second would queue the same request; this ref drops it until the next task.
  const press = useSubmitGuard();
  const composingNow = useRef(composing);
  composingNow.current = composing;

  useEffect(() => {
    const [only, ...others] = rows;
    if (
      only === undefined ||
      others.length > 0 ||
      only.status !== "sent" ||
      only.submittedAt < openedAt ||
      composingNow.current
    ) {
      return;
    }
    // The exclusions travel with the navigation: they are a fact about this send, not about the
    // broadcast, so the server stores none and this is the only place they can be shown.
    void navigate(`/agents/broadcasts/${only.created.id}`, {
      state: { excluded: only.created.excluded },
    });
  }, [navigate, openedAt, rows]);

  useEffect(
    () => () => {
      for (const row of broadcastRows(writes.rows())) {
        if (row.status === "sent") writes.letGo(row.id);
      }
    },
    [writes]
  );

  const guarded = (fn: () => void) => {
    press.guard(fn);
    setTimeout(press.release, 0);
  };
  return {
    dismiss: (row) => void writes.discard(row.id),
    enqueue: (send) => guarded(() => enqueueBroadcast(writes, send)),
    retry: (row) => guarded(() => writes.retry(row.id)),
    rows,
    stop: (row) => void writes.stop(row.id),
  };
}

function agentCount(count: number): string {
  return `${count} ${count === 1 ? "agent" : "agents"}`;
}

/** How a made broadcast's deliveries stand, from each recipient's latest attempt (`undefined`
 *  where it has none): delivering while any is pending, then not delivered to the failed ones,
 *  then queued for the ones not running, else delivered. */
function deliveriesText(states: readonly (DeliveryAttemptState | undefined)[]): string {
  const count = (wanted: DeliveryAttemptState) => states.filter((state) => state === wanted).length;
  const delivering = count("pending");
  if (delivering > 0) return ` — delivering to ${agentCount(delivering)}…`;
  const failed = count("failed");
  if (failed > 0) return ` — not delivered to ${agentCount(failed)}`;
  const queued = count("queued");
  if (queued > 0) return ` — queued for ${agentCount(queued)} not running`;
  return " — delivered";
}

/** Why sending to `count` ended, in the reader's words. Both named refusals extend
 *  `SendStoppedError`, so each is read before it. */
function endedReason(error: Error, count: string): string {
  if (error instanceof SendInterruptedError) {
    return error.message;
  }
  if (error instanceof SendExpiredError) {
    return `Sending to ${count} ended: ${error.message}`;
  }
  if (error instanceof SendStoppedError) {
    return `Stopped sending to ${count}: ${error.message}`;
  }
  return `Could not send to ${count}: ${error.message}`;
}

/**
 * The page's sends, one row each, newest press first so the send just pressed is in view: held
 * while the sender's sign-out in another tab is out, saying so; queued, on the wire, still being
 * tried under its key once past its deadline (with Stop trying), sent
 * (linking its broadcast, with the send's exclusions, and how its deliveries stand: delivering
 * while any recipient's is still on its way, from the live feed, then delivered), or refused with
 * the server's reason - or stopped - with Retry and Restore draft. One that ended without
 * Dispatch's verdict (`SendStoppedError`) also offers Discard, since its person can always drop a
 * write nobody refused: one they stopped, in this page or before a reload, or one a reload took up
 * after its request went out, reads `Stopped sending to N agents:` with the error's own words;
 * one a reload interrupted before any request of it went out (`SendInterruptedError`) says so in
 * the error's own words alone; one whose key Dispatch no longer holds (`SendExpiredError`) reads
 * `Sending to N agents ended:` with the error's own words, which say a Retry of it is a new
 * write. A retried send keeps its row's place. Each row shows its text on one line: a sent one
 * the body Dispatch stored, drawn from the tree its answer carries, and any other the draft it
 * holds, since the page holds no answer of a send Dispatch has not made. The strip sits above the
 * composer, outside it, because the composer goes whenever the selection empties - at every
 * press - and a send outlives it. Restore draft refuses, and says why under its row, while the
 * host says putting a draft back would replace one (`restoreRefusal`).
 */
export function BroadcastSends({
  className = "",
  onDiscard,
  onRestore,
  onRetry,
  onStop,
  restoreRefusal,
  rows,
}: {
  /** Placement only, as the host lays the strip out. */
  className?: string;
  onDiscard: (row: BroadcastSendRow) => void;
  onRestore: (row: BroadcastSendRow) => void;
  onRetry: (row: BroadcastSendRow) => void;
  onStop: (row: BroadcastSendRow) => void;
  restoreRefusal: string | null;
  rows: readonly BroadcastSendRow[];
}): ReactNode {
  const reasonId = useId();
  return (
    <section
      aria-label="Sends"
      className={`max-h-28 overflow-y-auto rounded-xl border px-3 py-2 text-sm narrow-or-short:text-xs ${card} ${borderDefault} ${className}`}
    >
      <ul className="space-y-1">
        {rows.map((row) => {
          const count = agentCount(row.send.input.session_ids.length);
          const restoreReasonId = `${reasonId}-${row.id}`;
          return (
            <li className="flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1" key={row.id}>
              <span
                className={row.status === "failed" ? dangerText : textSecondaryOnSurface}
                role="status"
              >
                {row.signingOutElsewhere &&
                (row.status === "queued" || row.status === "sending" || row.status === "late") ? (
                  `Waiting for a sign-out in another tab: to ${count}`
                ) : row.status === "queued" ? (
                  `Queued: to ${count}`
                ) : row.status === "sending" ? (
                  `Sending to ${count}…`
                ) : row.status === "late" ? (
                  `Still sending to ${count} — Dispatch has not confirmed it yet. It keeps trying, and the broadcast is made once.`
                ) : row.status === "failed" ? (
                  endedReason(row.error, count)
                ) : (
                  <SentBroadcast created={row.created} />
                )}
              </span>
              {/* No `source` on either mount: why a broadcast send is no record is the reading
                  list's `broadcast-send-row` (`DISPATCH_READING_SURFACES`). */}
              {row.status === "sent" ? (
                // A made broadcast is drawn from Dispatch's answer: the body it stored and the
                // reading the server made of it (`body_tree`), so the page parses nothing of it.
                <MarkdownPreview
                  taskComments={WHOLE_TEXT}
                  className={`min-w-0 flex-1 ${textMutedOnSurface}`}
                  lines={1}
                  markdown={row.created.body}
                  surface="broadcast-send-row"
                  tree={row.created.body_tree}
                  fullTitle
                  wholeText
                />
              ) : (
                // A send not made yet - queued, on the wire, late or failed - has no stored text,
                // so the row draws the draft it holds, which the page parses, as it parses every
                // write the server has not stored.
                <MarkdownPreview
                  taskComments={WHOLE_TEXT}
                  className={`min-w-0 flex-1 ${textMutedOnSurface}`}
                  lines={1}
                  markdown={row.send.input.body}
                  surface="broadcast-send-row"
                  fullTitle
                  wholeText
                />
              )}
              {row.status === "late" && !row.signingOutElsewhere ? (
                <StopTrying onStop={() => onStop(row)} stopping={row.stopping} />
              ) : null}
              {row.status === "queued" ? (
                // Never sent, so dropping it sends nothing.
                <button
                  className={secondaryButtonCompact}
                  onClick={() => onDiscard(row)}
                  type="button"
                >
                  {DISCARD_LABEL}
                </button>
              ) : null}
              {row.status === "failed" ? (
                <>
                  <button
                    className={secondaryButtonCompact}
                    onClick={() => onRetry(row)}
                    type="button"
                  >
                    Retry
                  </button>
                  <RefusableButton
                    look="secondary-compact"
                    onPress={() => onRestore(row)}
                    refusal={restoreRefusal}
                    refusalShownBy={restoreReasonId}
                  >
                    Restore draft
                  </RefusableButton>
                  {row.error instanceof SendStoppedError ? (
                    <button
                      className={secondaryButtonCompact}
                      onClick={() => onDiscard(row)}
                      type="button"
                    >
                      {DISCARD_LABEL}
                    </button>
                  ) : null}
                  {restoreRefusal === null ? null : (
                    <span
                      className={`basis-full text-xs ${textMutedOnSurface}`}
                      id={restoreReasonId}
                    >
                      {restoreRefusal}
                    </span>
                  )}
                </>
              ) : null}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/**
 * A made broadcast's row: its link, its exclusions, and how its deliveries stand. Dispatch answered
 * once it had made the broadcast and goes on delivering behind that answer, finishing each
 * delivery itself, so the row reads the broadcast again as the live feed reports each delivery
 * (`["broadcast"]`, which every recipient's delivery event refreshes): delivering while any
 * recipient's attempt is still pending, then delivered - or not, to a recipient whose attempt
 * failed, which the broadcast's own page retries, or queued, for a recipient the listener knows
 * and that is not running, which gets the message when it runs again. A queued copy is counted on
 * its own, because a message that waits is not a message delivered. The broadcast is made either
 * way; nothing here is a write still unconfirmed.
 *
 * The row draws Dispatch's answer only until its own read of the broadcast lands, a read it makes
 * once as it mounts, as the compose dialog's outcomes do (`SentOutcomes` in
 * `features/inbox/ComposeDialog.tsx`). The write's landing and every recipient's delivery event
 * can all come before React mounts the row, and a refresh reaches no query that nothing has
 * mounted yet. The answer is not seeded into the query (`initialData`): seeded, it would count as
 * fresh for the page's `staleTime` (`APP_QUERY_DEFAULTS`), the mount would read nothing, and the
 * row would wait for an event that never comes once every delivery has ended.
 */
function SentBroadcast({ created }: { created: BroadcastCreated }): ReactNode {
  const read = useQuery(broadcastQuery(created.id)).data ?? created;
  const states = (read.recipients ?? []).map((recipient) => {
    const state = (recipient.message.deliveries ?? []).at(-1)?.state;
    return state === undefined ? undefined : deliveryOutcomeState(state);
  });
  const excluded = created.excluded ?? [];
  return (
    <>
      <Link
        className={`${linkText} ${linkHoverText}`}
        state={{ excluded: created.excluded }}
        to={`/agents/broadcasts/${created.id}`}
      >
        Sent to {agentCount((created.recipients ?? []).length)}
      </Link>
      {excluded.length === 0 ? null : `, ${excluded.length} excluded`}
      {deliveriesText(states)}
    </>
  );
}
