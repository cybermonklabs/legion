import type { SessionGapId, SessionMailPage } from "@legion/contracts/envoy-native";
import { isRecoveryOpen } from "./follows";
import { confirmGaps, type Mailbox, type ReceiptCall, takePage } from "./mailbox";
import { shownToReceipt } from "./other-mailboxes";
import { queueGaps } from "./session-delivery";
import { defer, fit, hearHere, settleRead } from "./session-settle";
import {
  type Attempt,
  type FullRecord,
  type ReceiptRequest,
  type Session,
  type SessionAnswer,
  type Turn,
  update,
} from "./session-state";

/** @internal A refusal says that the record has no room for a gap. One read goes for that, until a later read has any answer. */
export function hearRoom(turn: Turn, call: number, answer: SessionAnswer): void {
  const { attempts, calls, full } = turn.state;
  const { readAfter, ...rest } = full;
  if ("refusal" in answer && answer.refusal.gaps_full)
    update(turn, { full: { ...rest, readAfter: calls } });
  else if (
    readAfter !== undefined &&
    call > readAfter &&
    attempts.some((open) => open.call === call && open.kind === "mail")
  )
    update(turn, { full: rest });
}

/** @internal An end takes no more gaps in, so it asks for none. */
export const isRoomWanted = ({ end, full }: Session): boolean =>
  end === undefined && full.readAfter !== undefined;

/** @internal The page of a full record brings its gaps alone: it moves no number and no place, and is no first page. */
export function fullPageAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "mail" }>,
  page: SessionMailPage
): void {
  const { read } = attempt;
  const { follows, full, hasSignedIn, lanes, mailbox, name, row } = turn.state;
  const { kind, state, gaps } = takePage(mailbox, read, page, new Set(), turn.now, turn.random);
  if (kind !== "page") {
    defer(turn, attempt, lanes.mail);
    return;
  }
  const bare = { ...page, through: new Map(), copies: [] };
  const isNews = gaps.some(({ gap_id }) => !row.entries.some(({ key }) => key === gap_id));
  if (read.mailbox_id === page.mailbox_id) hearHere(turn, { kind: "mail", store: page.mailbox_id });
  if (isNews || page.retry_after_ms !== undefined) settleRead(turn, attempt, false);
  else defer(turn, attempt, lanes.mail);
  update(turn, {
    mailbox: state,
    attempts: turn.state.attempts.map((open) =>
      open.kind === "receipt"
        ? { ...open, request: shownToReceipt(turn.state, open.request, read, bare) }
        : open
    ),
    full: {
      ...turn.state.full,
      page: {
        mailbox_id: page.mailbox_id,
        log_id: page.log_id,
        gaps: new Set([...(full.page?.gaps ?? []), ...page.gaps.map(({ gap_id }) => gap_id)]),
      },
    },
  });
  fit(turn, "mail");
  const isAbsence = isRecoveryOpen(follows) || !hasSignedIn;
  queueGaps(
    turn,
    gaps.map((gap) => ({
      gap,
      ...(isAbsence && gap.kind === "lost" && gap.session === name
        ? { followsSlept: true as const }
        : {}),
    }))
  );
}

/** @internal An ordinary page shows itself which gaps are left, so from then on they go with the receipts for it. */
export const withoutFullPage = ({ page: _page, ...full }: FullRecord): FullRecord => full;

/** @internal The receipt that makes room names these gaps and nothing beside them, also before the first page of a connection. */
export function receiptForRoom(
  { full: { page } }: Session,
  saved: readonly SessionGapId[]
): ReceiptRequest | undefined {
  const gaps = saved.filter(({ gap_id }) => page?.gaps.has(gap_id));
  if (page === undefined || gaps.length === 0) return undefined;
  const { mailbox_id, log_id } = page;
  return { mailbox_id, log_id, places: new Map(), handled: null, gaps, given_again: [] };
}

/** @internal Such a receipt has made room also where its mailbox is not known yet, or another one is the present one. */
export const confirmRoom = (
  { full: { page }, mailbox }: Session,
  receipt: ReceiptCall
): Mailbox =>
  receipt.mailbox_id === page?.mailbox_id ? confirmGaps(mailbox, receipt) : mailbox;
