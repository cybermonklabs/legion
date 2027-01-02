import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import { bounded, NEW_BOUND, settle } from "./call-bound";
import {
  change,
  heartbeat as followsBeat,
  isHostAsked,
  isListWithHost,
  isMailHeld,
  newFollows,
  reconnect as reconnectFollows,
  type SessionMailOptions,
  signedInAgain,
  signIn,
  standUnder,
} from "./follows";
import { failGiven, hearGiven, isOfGiven, knowGiven, leaveGiven, NONE_GIVEN } from "./given-again";
import type { MailStatus } from "./host";
import { wholeList } from "./list-answer";
import { NO_LIST_ROW, rowTried, withOwnStart } from "./list-row";
import { askEndFailed, endAsk, saveNews } from "./list-save";
import { bring, cut, newMailbox, saveGap } from "./mailbox";
import { hearNewest, inEach, MOST_OTHERS, NO_OTHERS } from "./other-mailboxes";
import { EMPTY_ROW, HOST_CALLS_MAX, hostSince, markFailed, PUT_OFF_MS } from "./row";
import { allEntries } from "./session-again";
import { answer, hearRead, malformed } from "./session-answers";
import {
  callList,
  callRead,
  callReceipt,
  callRefusals,
  isReadOwed,
  restLanes,
} from "./session-calls";
import { hearLookup, NO_LOOKUPS } from "./session-ci";
import { confirm } from "./session-confirmation";
import {
  dropToldGaps,
  give,
  live,
  liveUnreadable,
  takeCapabilities,
  word,
} from "./session-delivery";
import { reconnect as reconnectElsewhere } from "./session-elsewhere";
import { callEnds, hasEnded, isEndOpen, takeEnd } from "./session-ends";
import { followLosses, recordSaved, signInForWords } from "./session-lost";
import { forgetMail, restore } from "./session-moves";
import { numbered, paced, reconnect as reconnectRefusals } from "./session-refusals";
import {
  type HeartbeatFence,
  later,
  type Session,
  type SessionAct,
  type SessionEvent,
  type Turn,
  update,
} from "./session-state";
import { unanswered, unansweredChanges, waitsSince } from "./session-unanswered";
import { notBefore, reconnect, regular } from "./session-waits";
import { observe } from "./session-watch";
import type { Standstill } from "./standstill";
import { pause, type Wait } from "./wait";

export type {
  HeartbeatFence,
  Session,
  SessionAct,
  SessionAnswer,
  SessionEvent,
  SessionItem,
  SessionMailNotice,
  SessionRequest,
} from "./session-state";
export { hasEnded };

export function newSession(inputs: {
  readonly session: string;
  readonly options: SessionMailOptions;
  readonly limits?: { readonly hostCalls: number };
}): Session {
  const { handledBefore = [] } = inputs.options;
  const isPending = handledBefore instanceof Promise;
  const handled = isPending ? [] : handledBefore;
  return {
    name: inputs.session,
    capabilities: [],
    limits: { hostCalls: inputs.limits?.hostCalls ?? HOST_CALLS_MAX },
    up: false,
    barred: false,
    version: 0,
    follows: newFollows(inputs.session, inputs.options),
    mailbox: bring(
      newMailbox(inputs.session),
      handled.filter((id) => !isOfGiven(id))
    ),
    others: NO_OTHERS,
    ...(isPending ? { awaitsHandled: true } : {}),
    row: { ...EMPTY_ROW, pause: "from-first-held" },
    again: knowGiven(NONE_GIVEN, handled.filter(isOfGiven)),
    refusals: { pending: new Map(), reasons: new Map(), closed: new Map() },
    calls: 0,
    bound: NEW_BOUND,
    attempts: [],
    past: new Map(),
    lanes: { list: {}, mail: {}, receipt: {}, end: {} },
    ci: NO_LOOKUPS,
    elsewhere: [],
    handledAnswered: null,
    putAside: new Map(),
    furthest: new Map(),
    full: {},
    receipts: 0,
    lastHandledTold: false,
    atHost: new Map(),
    counters: { live: 0, page: 0, dropped: 0, reads: {} },
    changeSince: new Map(inputs.options.changes.map(({ id }) => [id, undefined])),
    nothingMissingAt: new Map(),
    watched: { mail: undefined, changes: new Map() },
    quietBeats: 0,
    unfit: new Set(),
    changedTries: 0,
    wholeTries: 0,
    lost: { tries: 0 },
    listRow: NO_LIST_ROW,
    ready: false,
  };
}

export function heartbeatFence(state: Session, sentAt: number): HeartbeatFence {
  const { answeredCall, changedCall, savedNews } = state.follows;
  return {
    connection: state.version,
    list: { answeredCall, changedCall, savedNews },
    receipts: state.receipts,
    pages: state.mailbox.pages,
    words: state.others.words,
    sentAt,
  };
}

export function heartbeatMail(state: Session): {
  readonly mailbox_id?: string;
  readonly at_host?: ReadonlyMap<string, bigint>;
} {
  const { atHost, mailbox, name } = state;
  if (mailbox.store === undefined || atHost.size === 0) return {};
  const own = [...atHost].filter(([session]) => session === name);
  const others = [...atHost].filter(([session]) => session !== name);
  return {
    mailbox_id: mailbox.store,
    at_host: new Map([...own, ...others.slice(0, MOST_OTHERS)]),
  };
}

export function openCalls(state: Session): ReadonlySet<number> {
  return new Set([
    ...state.attempts.map(({ call }) => call),
    ...state.past.keys(),
    ...state.ci.open.keys(),
  ]);
}

/** @internal An end passes on the ids that another program has handled before, so it waits for those that are still on their way. */
export const owesHandled = ({ awaitsHandled, end }: Session): boolean =>
  awaitsHandled === true && end?.forever === true;

export function status(state: Session): MailStatus {
  return {
    number: state.mailbox.number,
    reach: state.mailbox.reach,
    answered: state.mailbox.answered,
    movedAt: state.movedAt,
    oldestOpen: hostSince(allEntries(state)),
    handledAbove: [...state.mailbox.identities.values()].filter(
      ({ completed, numbers }) =>
        completed !== undefined &&
        (numbers.get(state.mailbox.store ?? "") ?? 0n) > (state.mailbox.answered?.seq ?? 0n)
    ).length,
    listConfirmedAt: state.listConfirmedAt,
    nothingMissingAt: state.nothingMissingAt,
    ...state.counters,
  };
}

/** @internal The connection has sent presence and subscribed before `up`; calls and gives wait for `time` so synchronous host words take effect first. */
export function step(
  state: Session,
  event: SessionEvent,
  now: number,
  random: () => number
): { readonly state: Session; readonly acts: readonly SessionAct[]; readonly at?: number } {
  const turn: Turn = { state, now, random, acts: [], due: [] };
  take(turn, event);
  followLosses(turn, state);
  settle(turn, state, event);
  stamp(turn, event);
  if (event.kind === "time" && !hasEnded(turn.state, now)) {
    dropToldGaps(turn);
    save(turn);
    callEnds(turn);
    signInForWords(turn);
    if (turn.state.up && !turn.state.end?.sent) {
      bounded(turn, "list", callList);
      bounded(turn, "mail", callRead);
      bounded(turn, "refuse", callRefusals);
      bounded(turn, "receipt", callReceipt);
    }
    restLanes(turn);
    watch(turn);
    if (turn.acts.length === 0 && !event.isStarting) give(turn);
  }
  if (event.kind === "time" && hasEnded(turn.state, now) && isEndOpen(turn.state, now))
    callEnds(turn);
  if (event.kind !== "time" || turn.acts.length > 0) turn.due.push(now);
  if (turn.state.end !== undefined && !hasEnded(turn.state, now)) {
    later(turn, turn.state.end.sendAt);
    later(turn, turn.state.end.last);
  }
  return {
    state: turn.state,
    acts: turn.acts,
    ...(turn.due.length === 0 ? {} : { at: Math.min(...turn.due) }),
  };
}

function reset(turn: Turn, rights: boolean): void {
  const state = turn.state;
  update(turn, {
    version: state.version + 1,
    ...inEach(state, cut),
    follows: rights ? signIn(state.follows, "rights") : reconnectFollows(state.follows),
    ...(rights ? { listRow: { ...NO_LIST_ROW, parts: state.listRow.parts } } : {}),
    row: forgetMail(state.row),
    again: leaveGiven(state.again, state.calls),
    attempts: [],
    past: new Map(),
    lanes: {
      list: reconnect(state.lanes.list, turn.now),
      mail: reconnect(state.lanes.mail, turn.now),
      receipt: reconnect(state.lanes.receipt, turn.now),
      end: reconnect(state.lanes.end, turn.now),
    },
    ci: { ...state.ci, open: new Map(), pace: reconnect(state.ci.pace, turn.now) },
    elsewhere: reconnectElsewhere(state.elsewhere),
    refusals: reconnectRefusals(state.refusals, turn.now),
    full: {},
    hasSignedIn: undefined,
  });
}

function bar(turn: Turn): void {
  reset(turn, false);
  update(turn, { up: false, barred: true, offSince: undefined, unknownSince: undefined });
}

function regularBeat(turn: Turn): void {
  const state = turn.state;
  update(turn, {
    lanes: {
      list: regular(state.lanes.list, turn.now),
      mail: regular(state.lanes.mail, turn.now),
      receipt: regular(state.lanes.receipt, turn.now),
      end: regular(state.lanes.end, turn.now),
    },
    ci: { ...state.ci, pace: regular(state.ci.pace, turn.now) },
    refusals: paced(state.refusals, (pace) => regular(pace, turn.now)),
  });
}

function heartbeat(turn: Turn, event: Extract<SessionEvent, { kind: "heartbeat" }>): void {
  if (event.fence.connection !== turn.state.version || turn.state.end?.sent) return;
  if (event.mail === undefined || event.mail.state === "unknown") {
    update(turn, { unknownSince: turn.state.unknownSince ?? turn.now });
    if (event.mail !== undefined)
      turn.acts.push({
        kind: "beat-by",
        at: pause(event.mail.retry_after_ms, turn.now, turn.random).until,
      });
    return;
  }
  const mail: Extract<HeartbeatMail, { state: "known" }> = event.mail;
  const before = turn.state.follows;
  const follows = followsBeat(before, event.fence.list, mail, turn.state.end?.forever);
  update(turn, {
    unknownSince: undefined,
    follows,
    listRow: withOwnStart(turn.state.listRow, before.debts, follows.debts),
  });
  restore(turn, mail.mailbox_id, event.fence.pages);
  if (turn.state.mailbox.store === mail.mailbox_id) {
    hearRead(turn, mail.newest.keys(), event.fence.words);
    update(turn, hearNewest(turn.state, mail.newest));
  }
  if (
    mail.gaps &&
    event.fence.receipts === turn.state.receipts &&
    !turn.state.row.entries.some(({ item }) => "gap" in item) &&
    !turn.state.follows.news.some(({ news }) => news.gap !== undefined) &&
    turn.state.mailbox.savedGaps.length === 0
  )
    update(turn, { gapDemand: turn.state.gapDemand ?? turn.state.calls });
  if (mail.given_again && event.fence.receipts === turn.state.receipts)
    update(turn, { again: hearGiven(turn.state.again, turn.state.calls) });
  if (!isMailHeld(turn.state.follows) && !isReadOwed(turn.state))
    update(turn, { quietBeats: turn.state.quietBeats + 1 });
  confirm(turn, event.fence, mail);
}

function take(turn: Turn, event: SessionEvent): void {
  switch (event.kind) {
    case "up":
      reset(turn, false);
      update(turn, { up: true, barred: false, offSince: undefined });
      update(turn, { follows: standUnder(turn.state.follows, event.under) });
      return;
    case "down":
      reset(turn, false);
      update(turn, { up: false, offSince: turn.state.offSince ?? turn.now });
      return;
    case "no-rights":
      bar(turn);
      return;
    case "path-unknown":
      turn.acts.push({ kind: "tell", notice: { kind: "path-unknown", reason: event.reason } });
      return;
    case "old-path":
      bar(turn);
      turn.acts.push({
        kind: "tell",
        notice: { kind: "old-path", changes: unansweredChanges(turn.state) },
      });
      if (!turn.state.ready) turn.acts.push({ kind: "ready" });
      update(turn, { ready: true });
      return;
    case "rights-ended":
    case "rights":
      reset(turn, true);
      update(turn, { up: false, barred: false, offSince: turn.state.offSince ?? turn.now });
      if (event.kind === "rights")
        update(turn, { follows: standUnder(turn.state.follows, event.under) });
      return;
    case "signed-in-again":
      update(turn, { follows: signedInAgain(turn.state.follows) });
      return;
    case "sign-in-refused":
      turn.acts.push({ kind: "tell", notice: event });
      return;
    case "presence-ended":
      if (turn.state.end?.sent) update(turn, { end: { ...turn.state.end, presence: true } });
      return;
    case "roles-ended":
      if (turn.state.end !== undefined)
        update(turn, { end: { ...turn.state.end, awaitsRoles: false } });
      return;
    case "beat":
      regularBeat(turn);
      return;
    case "live":
      live(turn, event.live, event.own, event.connection);
      return;
    case "live-unreadable":
      liveUnreadable(turn, event);
      return;
    case "answer":
      if (!hearLookup(turn, event.call, event.answer)) answer(turn, event.call, event.answer);
      return;
    case "malformed":
      malformed(turn, event.call);
      return;
    case "handled-before":
      update(turn, {
        awaitsHandled: undefined,
        mailbox: bring(
          turn.state.mailbox,
          event.ids.filter((id) => !isOfGiven(id))
        ),
        again: knowGiven(turn.state.again, event.ids.filter(isOfGiven)),
      });
      return;
    case "word":
      word(turn, event.call, event.word);
      return;
    case "failure": {
      const failed = markFailed(turn.state.row, event.call);
      const again = failGiven(turn.state.again, event.call);
      update(turn, { row: failed.row, again: again.state });
      if (failed.isNews && again.isNews) turn.acts.push({ kind: "failed", error: event.error });
      word(turn, event.call, "not-now");
      return;
    }
    case "capabilities":
      takeCapabilities(turn, event.capabilities);
      return;
    case "changes":
      update(turn, { follows: change(turn.state.follows, event.changes) });
      return;
    case "whole": {
      const follows = wholeList(turn.state.follows, event.words);
      const given =
        follows.lostList === undefined || event.words === "not-known" ? [] : event.words;
      const listRow = rowTried(turn.state.listRow, given);
      update(turn, { follows, listRow, whole: undefined });
      return;
    }
    case "whole-failed":
      update(turn, { whole: { until: turn.now + PUT_OFF_MS } });
      return;
    case "saved":
      if (turn.state.saving?.id === event.id) {
        const { follows, mailbox } = turn.state;
        const { gap, projectRecord } = follows.news.find(({ id }) => id === event.id)?.news ?? {};
        update(turn, {
          follows: saveNews(follows, event.id),
          saving: undefined,
          ...(gap === undefined ? {} : { mailbox: saveGap(mailbox, gap) }),
        });
        recordSaved(turn, projectRecord);
      }
      return;
    case "save-failed":
      if (turn.state.saving?.id === event.id) {
        const follows = askEndFailed(turn.state.follows);
        const isOver = follows !== turn.state.follows;
        const again = { id: event.id, until: turn.now + PUT_OFF_MS };
        update(turn, { follows, saving: isOver ? undefined : again });
      }
      return;
    case "heartbeat":
      heartbeat(turn, event);
      return;
    case "close":
    case "end":
      takeEnd(turn, event);
      return;
    case "time":
      return;
  }
}

function stamp(turn: Turn, event: SessionEvent): void {
  const { follows, mailHeldSince = turn.now } = turn.state;
  update(turn, {
    changeSince: waitsSince(turn.state, event, turn.now),
    mailHeldSince: isMailHeld(follows) ? mailHeldSince : undefined,
  });
}

function save(turn: Turn): void {
  if (!turn.state.row.entries.some(({ item }) => "gap" in item))
    update(turn, { follows: endAsk(turn.state.follows) });
  const first = turn.state.follows.news[0];
  const saving = turn.state.saving;
  if (
    first !== undefined &&
    (saving === undefined || (saving.until !== undefined && turn.now >= saving.until))
  ) {
    update(turn, { saving: { id: first.id } });
    turn.acts.push({ kind: "save", id: first.id, news: first.news });
  } else later(turn, saving?.until);
  if (!isHostAsked(turn.state.follows) || turn.state.end !== undefined) return;
  if (
    turn.state.whole === undefined ||
    (turn.state.whole.until !== undefined && turn.now >= turn.state.whole.until)
  ) {
    update(turn, { whole: {} });
    turn.acts.push({ kind: "whole" });
  } else later(turn, turn.state.whole.until);
}

type Waiting = { readonly wait?: Wait };

function standing(
  waits: readonly Waiting[],
  told: Standstill | undefined,
  [answer, pause]: readonly [string, string]
): readonly Standstill[] {
  const since = (time: (wait: Wait) => number): number =>
    Math.min(Infinity, ...waits.flatMap(({ wait }) => (wait === undefined ? [] : [time(wait)])));
  return [
    { what: answer, since: since(({ missingSince }) => missingSince) },
    { what: told?.what === answer ? answer : pause, since: since(({ since }) => since) },
  ];
}

function watch(turn: Turn): void {
  if (turn.state.end !== undefined || turn.state.barred) return;
  const { changeSince, follows, lanes, mailbox, mailHeldSince = Infinity, watched } = turn.state;
  const topics = [...follows.changes.values()].map((word) => ({
    topic: word.topic,
    since: Math.min(...unanswered(follows, word).map((id) => changeSince.get(id) ?? turn.now)),
  }));
  const isRunning = ({ since }: Standstill): boolean => Number.isFinite(since);
  const result = observe(
    watched,
    {
      mail: [
        {
          what: "sign-in",
          since: Math.max(follows.under.signingIn?.since ?? Infinity, mailHeldSince),
        },
        { what: "host-list", since: isListWithHost(follows) ? mailHeldSince : Infinity },
        ...standing([notBefore(lanes.list, mailHeldSince), lanes.mail], watched.mail, [
          "answer",
          "pause",
        ]),
        { what: "handled-before", since: turn.state.awaitsHandled ? mailHeldSince : Infinity },
        { what: "unknown", since: turn.state.unknownSince ?? Infinity },
        { what: "connection", since: turn.state.offSince ?? Infinity },
        { what: "answer", since: mailHeldSince },
        { what: "host", since: hostSince(allEntries(turn.state)) ?? Infinity },
      ].filter(isRunning),
      progress: mailbox.pagedFrom + turn.state.quietBeats,
      receipts: standing(
        [
          ...(lanes.receipt.hold === "repair" ? [] : [lanes.receipt]),
          ...numbered(turn.state.refusals, turn.state).values(),
        ],
        watched.receipts,
        ["receipt-answer", "receipt-pause"]
      ).filter(isRunning),
      topics,
    },
    turn.now
  );
  update(turn, { watched: result.state });
  for (const notice of result.notices) turn.acts.push({ kind: "tell", notice });
  for (const line of result.lines) turn.acts.push({ kind: "line", ...line });
  later(turn, result.at);
}
