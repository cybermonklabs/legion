import type { SessionMailCopy, SessionMailPage } from "@legion/contracts/envoy-native";
import { isRecoveryOpen } from "./follows";
import { bringsNew, takeGiven } from "./given-again";
import { pastGaps } from "./list-save";
import { hasMoreToRead, isBelowRead, leavePassedNumbers, type ReadCall, takePage } from "./mailbox";
import {
  beginAnew,
  inEach,
  nowRead,
  shownToReceipt,
  storeOf,
  takeOthersPage,
} from "./other-mailboxes";
import { type Entry, isInMemory, leaveOut } from "./row";
import { countAtHost, ingestPage, queueGaps } from "./session-delivery";
import { fullPageAnswered } from "./session-full-record";
import { hearEarly, hearRemovals } from "./session-lost";
import { forgetOwnMail, leaveMailboxes, movedStore } from "./session-moves";
import { defer, fit, hearHere, settleRead } from "./session-settle";
import {
  type Attempt,
  type Queued,
  type Session,
  type Turn,
  update,
  withoutFullPage,
} from "./session-state";

const MOST_STORES = 16;

/** @internal The page goes on in the mailbox of a replaced session: one that is read, that the host has named, or whose mail it brings. */
function goesFurtherElsewhere(
  { follows, others }: Session,
  { after }: ReadCall,
  { copies, through }: SessionMailPage
): boolean {
  const known = new Set([
    ...others.read.keys(),
    ...follows.names.sessions.map(({ session }) => session),
    ...copies.map(({ session }) => session),
  ]);
  return [...through].some(([of, { seq }]) => known.has(of) && seq > (after.get(of) ?? -1n));
}

export function pageAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "mail" }>,
  page: SessionMailPage
): void {
  if (page.gaps_full) {
    fullPageAnswered(turn, attempt, page);
    return;
  }
  const { call, read, words } = attempt;
  const { follows, lanes, mailbox, name } = turn.state;
  const old = mailbox.store;
  const isMoved = old !== page.mailbox_id;
  const isShown = (id: string): boolean => page.copies.some(({ message_id }) => message_id === id);
  const isKept = (entry: Entry<Queued>): boolean =>
    isInMemory(entry) && !(entry.place.kind === "gone" && isShown(entry.key));
  const keep = new Set([
    ...turn.state.row.entries
      .filter((entry) => (isMoved ? entry.place.kind === "open" : isKept(entry)))
      .flatMap(({ item }) => ("mail" in item ? [item.mail.message_id] : [])),
    ...(isMoved ? [] : turn.state.refusals.pending.keys()),
    ...turn.state.row.entries.flatMap(({ item }) => ("gap" in item ? [item.gap.gap_id] : [])),
    ...follows.news.flatMap(({ news }) => (news.gap === undefined ? [] : [news.gap.gap_id])),
  ]);
  const own = { ...page, copies: page.copies.filter(({ session }) => session === name) };
  const isFurtherElsewhere = goesFurtherElsewhere(turn.state, read, page);
  const next = takePage(mailbox, read, own, keep, turn.now, turn.random, isFurtherElsewhere);
  if (next.kind === "unreadable") {
    defer(turn, attempt, lanes.mail);
    return;
  }
  const isMoving = old !== next.state.store;
  const before = { mailbox: next.state, others: turn.state.others };
  const named = nowRead(isMoving ? beginAnew(before, read.moment - 1) : before, {
    sessions: page.through.keys(),
    words: next.kind === "page" ? words : -1,
    isWhole: (page.more_mailboxes ?? 0n) === 0n,
    readsFrom: read.moment - 1,
  });
  const taken =
    next.state.store === page.mailbox_id
      ? takeOthersPage(named, read, page, { ...turn, keep, tries: mailbox.tries })
      : { state: named, copies: [] };
  const copies = firstOfEach(page.copies, [...taken.copies, ...next.copies]);
  for (const { message_id: messageId } of page.copies.filter((copy) => isBelowRead(read, copy)))
    turn.acts.push({ kind: "line", what: "copy-below-read", messageId, since: turn.now });
  if (read.mailbox_id === page.mailbox_id) hearHere(turn, { kind: "mail", store: page.mailbox_id });
  const { putAside, row: asked } = turn.state;
  const isUnasked = ({ message_id: id }: SessionMailCopy): boolean =>
    !putAside.has(id) && !asked.entries.some(({ key, since }) => key === id && since !== undefined);
  const isWaitNamed = page.retry_after_ms !== undefined;
  const isRead = (session: string): boolean => session === name || named.others.read.has(session);
  const givenAgain = page.given_again.filter((one) => isRead(one.session));
  const furthest = turn.state.furthest.get(page.mailbox_id) ?? new Map<string, bigint>();
  const further = [...page.through].flatMap(([of, { seq }]) =>
    seq > (furthest.get(of) ?? 0n) ? [[of, seq] as const] : []
  );
  const isFurther = further.some(([of, seq]) => seq > (read.after.get(of) ?? seq));
  const isProgress =
    isFurther ||
    copies.some(isUnasked) ||
    bringsNew(turn.state.again, givenAgain) ||
    (isWaitNamed && !hasMoreToRead(next.state));
  settleRead(turn, attempt, next.kind === "page" && isProgress);
  const attempts = turn.state.attempts.map((open) =>
    open.kind === "receipt"
      ? { ...open, request: shownToReceipt(turn.state, open.request, read, page) }
      : open
  );
  const isPending = (id: string): boolean => turn.state.refusals.pending.has(id);
  update(turn, { ...inEach(taken.state, (one) => leavePassedNumbers(one, isPending)), attempts });
  leaveMailboxes(turn, named.gone);
  if (next.kind !== "page") {
    if (next.kind === "doubted" || copies.length > 0) ingestPage(turn, page, copies);
    hearRemovals(turn, page.copies, false);
    return;
  }
  const others = [...turn.state.furthest].filter(([store]) => store !== page.mailbox_id);
  const reached = [page.mailbox_id, new Map([...furthest, ...further])] as const;
  update(turn, {
    furthest: new Map([...others.slice(1 - MOST_STORES), reached]),
    gapDemand:
      next.gaps.length > 0 || call > (turn.state.gapDemand ?? Infinity)
        ? undefined
        : turn.state.gapDemand,
    full: withoutFullPage(turn.state.full),
    hostPause: undefined,
  });
  if (isMoving) movedStore(turn);
  update(turn, { again: takeGiven(turn.state.again, call, givenAgain) });
  countAtHost(turn, page.copies);
  const isNamed = page.through.size > 0;
  if (isNamed && !page.through.has(name)) forgetOwnMail(turn);
  if (isNamed && read.after.size === 0)
    update(turn, { handledAnswered: page.host_handled ?? null });
  update(turn, { row: leaveOut(turn.state.row, (entry) => isGoneOver(entry, page)) });
  fit(turn, "mail");
  if (isNamed && !turn.state.lastHandledTold) {
    update(turn, { lastHandledTold: true });
    if (page.host_handled !== undefined)
      turn.acts.push({
        kind: "tell",
        notice: { kind: "last-handled", messageId: page.host_handled.message_id },
      });
  }
  if (next.isPastGaps) update(turn, { follows: pastGaps(turn.state.follows) });
  ingestPage(turn, page, copies);
  hearEarly(turn);
  queueGaps(
    turn,
    next.gaps.map((gap) => ({
      gap,
      ...(isRecoveryOpen(turn.state.follows) && gap.kind === "lost" && gap.session === name
        ? { followsSlept: true as const }
        : {}),
    }))
  );
  update(turn, {
    counters: { ...turn.state.counters, page: turn.state.counters.page + copies.length },
  });
}

/** @internal The copies of a page that go to the host, in its order. A message that lies in two mailboxes goes once. */
function firstOfEach(
  all: readonly SessionMailCopy[],
  taken: readonly SessionMailCopy[]
): readonly SessionMailCopy[] {
  const rest = new Set(taken.map(({ message_id }) => message_id));
  return all.filter((copy) => taken.includes(copy) && rest.delete(copy.message_id));
}

function isGoneOver({ item }: Entry<Queued>, page: SessionMailPage): boolean {
  if (!("mail" in item)) return false;
  if (page.copies.some(({ message_id }) => message_id === item.mail.message_id)) return false;
  if (storeOf(item.store) !== page.mailbox_id) return true;
  const through = page.through.get(item.mail.session)?.seq;
  return through !== undefined && item.mail.seq <= through;
}
