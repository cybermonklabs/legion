import type { DeliveryAttemptState } from "@legion/contracts/dispatch-api-constants";
import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { broadcastQuery } from "../../api/queries";
import type { BroadcastCreated } from "../../api/types";
import { armHeldClick } from "../../components/held-press";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  pressClearance,
  pressClearanceStack,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { deliveryOutcomeState } from "../conversation/delivery";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { WHOLE_TEXT } from "../refs/task-comments";
import {
  endedWithoutVerdict,
  retryCanHelp,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  stoppedNote,
  type Unseen,
} from "../writes/keyed-write";
import { StopTrying } from "../writes/StopTrying";
import { EVERY_WRITE } from "../writes/write-groups";
import { useWriteSelection, useWrites } from "../writes/write-store";
import { DISCARD_LABEL, EARLIER_TRY_KEPT_TEXT, SEND_KIND_WORDS } from "../writes/write-words";
import {
  type BroadcastSend,
  type BroadcastSendRow,
  broadcastRows,
  enqueueBroadcast,
} from "./broadcast-queue";

export function useBroadcastQueue(composing: boolean): {
  enqueue: (send: BroadcastSend) => void;
  dismiss: (row: BroadcastSendRow) => void;
  retry: (row: BroadcastSendRow) => boolean;
  stop: (row: BroadcastSendRow) => void;
  rows: readonly BroadcastSendRow[];
} {
  const navigate = useNavigate();
  const writes = useWrites();
  const rows = useWriteSelection("broadcasts", [EVERY_WRITE], broadcastRows);
  const [openedAt] = useState(Date.now);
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
    retry: (row) => {
      let retried = true;
      guarded(() => {
        retried = writes.retry(row.id);
      });
      return retried;
    },
    rows,
    stop: (row) => void writes.stop(row.id),
  };
}

function agentCount(count: number): string {
  return `${count} ${count === 1 ? "agent" : "agents"}`;
}

function deliveriesText(states: readonly (DeliveryAttemptState | undefined)[]): string {
  const count = (wanted: DeliveryAttemptState) => states.filter((state) => state === wanted).length;
  const delivering = count("pending");
  if (delivering > 0) return ` — delivering to ${agentCount(delivering)}…`;
  const failed = count("failed");
  if (failed > 0) return ` — not delivered to ${agentCount(failed)}`;
  const queued = count("queued");
  if (queued > 0) return ` — queued for ${agentCount(queued)} not running`;
  return "";
}

function lateText(unseen: Unseen | undefined, count: string): string {
  const still = `Still sending to ${count} — Dispatch has not confirmed it yet. It keeps trying`;
  return unseen === "elsewhere"
    ? `${still}. The broadcast can be delivered a second time if the first try was.`
    : `${still}, and the broadcast is made once.`;
}

function endedReason(error: Error, count: string): string {
  const { made, what } = SEND_KIND_WORDS.message;
  const doubted = stoppedNote({ error, method: "POST" }, what, made);
  if (doubted === undefined) return `Could not send to ${count}: ${error.message}`;
  if (error instanceof SendInterruptedError) return doubted;
  return error instanceof SendStoppedError && !(error instanceof SendExpiredError)
    ? `Stopped sending to ${count}: ${doubted}`
    : `Sending to ${count} ended: ${doubted}`;
}

export function BroadcastSends({
  className = "",
  onDiscard,
  onRestore,
  onRetry,
  onStop,
  restoreRefusal,
  rows,
}: {
  className?: string;
  onDiscard: (row: BroadcastSendRow) => void;
  onRestore: (row: BroadcastSendRow) => void;
  onRetry: (row: BroadcastSendRow) => boolean;
  onStop: (row: BroadcastSendRow) => void;
  restoreRefusal: string | null;
  rows: readonly BroadcastSendRow[];
}): ReactNode {
  const reasonId = useId();
  const [kept, setKept] = useState<{ readonly id: number; readonly error: unknown }>();
  return (
    <section
      aria-label="Sends"
      className={`max-h-28 overflow-y-auto rounded-lg border px-3 py-2 text-sm narrow-or-short:text-xs ${card} ${borderDefault} ${className}`}
    >
      <ul className={`space-y-1 ${pressClearanceStack}`}>
        {rows.map((row) => {
          const count = agentCount(row.send.input.session_ids.length);
          const restoreReasonId = `${reasonId}-${row.id}`;
          return (
            <li
              className={`flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1 ${pressClearance}`}
              key={row.id}
            >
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
                  lateText(row.unseen, count)
                ) : row.status === "failed" ? (
                  kept?.id === row.id && kept.error === row.error ? (
                    EARLIER_TRY_KEPT_TEXT
                  ) : (
                    endedReason(row.error, count)
                  )
                ) : (
                  <SentBroadcast created={row.created} />
                )}
              </span>
              {}
              {row.status === "sent" ? (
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
                <Button
                  onClick={(event) => {
                    armHeldClick(event);
                    onDiscard(row);
                  }}
                  variant="secondary-compact"
                >
                  {DISCARD_LABEL}
                </Button>
              ) : null}
              {row.status === "failed" ? (
                <>
                  {retryCanHelp(row.error) ? (
                    <Button
                      onClick={(event) => {
                        armHeldClick(event);
                        setKept(onRetry(row) ? undefined : { error: row.error, id: row.id });
                      }}
                      variant="secondary-compact"
                    >
                      Retry
                    </Button>
                  ) : null}
                  <Button
                    onClick={(event) => {
                      armHeldClick(event);
                      onRestore(row);
                    }}
                    refused={
                      restoreRefusal === null
                        ? undefined
                        : { id: restoreReasonId, words: restoreRefusal }
                    }
                    variant="secondary-compact"
                  >
                    Restore draft
                  </Button>
                  {endedWithoutVerdict(row.error) ? (
                    <Button
                      onClick={(event) => {
                        armHeldClick(event);
                        onDiscard(row);
                      }}
                      variant="secondary-compact"
                    >
                      {DISCARD_LABEL}
                    </Button>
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

function SentBroadcast({ created }: { created: BroadcastCreated }): ReactNode {
  const read = useQuery({ ...broadcastQuery(created.id), initialData: created }).data;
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
