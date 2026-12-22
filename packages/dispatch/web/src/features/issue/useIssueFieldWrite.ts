import { notifyManager, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { ApiError, type WriteMethod } from "../../api/client";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { newSendKey } from "../../lib/send-key";
import { retriesUnderItsKey, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { waitingToSend } from "../writes/shown-writes";
import { ofKind, useWrites, type Write, type Writes } from "../writes/write-store";
import {
  fieldWritesOf,
  type IssueField,
  type IssueFieldPick,
  type IssueFieldValues,
  issueFieldWrite,
  newerWriteOf,
  pickLabel,
  pickRequest,
  sameField,
  waitingMoveOf,
} from "./issue-field-writes";

export interface IssueFieldWrite<Value> {
  /** The code of Dispatch's refusal while `error` reports it (`ApiError.code`), such as
   *  `DUE_DATE_INPUT`, by which a picker with words of its own for a refusal tells it apart;
   *  undefined for a refusal with no code, for a pick the reader stopped and while this picker
   *  shows no refusal. */
  code: string | undefined;
  /** The server's reason for a refused pick, or what a stopped pick may have done (`stopped`),
   *  while this picker shows the refusal. */
  error: string | undefined;
  /** Whether this picker shows a refusal of the issue and field it draws. */
  failed: boolean;
  /** True while a pick made here is in the store, not yet landed, refused or taken out. */
  pending: boolean;
  /** Makes the refused pick again - its issue and its value, from the pick itself - under its own
   *  key where Dispatch never decided it (`retriesUnderItsKey`). Undefined while nothing is
   *  refused, and for a refused pick with a newer live write of its field, which the screen shows
   *  and Dispatch stores last. */
  retry: (() => void) | undefined;
  /** The field as its picker draws it. From a pick here it is that pick, until TanStack Query has
   *  told the observers of the issue's caches of it or the pick is refused, taken out or
   *  discarded; else it is `host`, the value the picker's host reads from those caches. A pick
   *  made while a board move of its field still waits its turn on its board is never drawn: the
   *  move is newer than it (`fieldWritesOf`), and `host` draws the move's lane. Nor is a pick of
   *  another issue than the one the picker is drawn for: a pick whose host draws the picker for
   *  another issue before it is told. */
  shown: Value;
  /** What a save the reader stopped may have done and what pressing the picker does now, while
   *  `error` reports it; undefined after any other end. */
  stopped: string | undefined;
  /** Picks `value`: one write of the page's store on the issue's line, which takes out every
   *  other pick of the field still waiting there unsent, so the newest is the one saved. */
  submit: (value: Value) => void;
}

/** A refused pick as the picker reports it: what ended it, the method of its request, the value
 *  to pick again, the write it was - whose record is the pick, its issue and its value - and
 *  whether Retry may pick it - not while a newer live write of its field is left, whose landing
 *  then ends the report. */
interface Refused<Value> {
  readonly method: WriteMethod;
  readonly refusal: Error;
  readonly retryable: boolean;
  readonly value: Value;
  readonly write: Write<IssueFieldPick>;
}

/** A pick made here, as its picker draws it, with the issue it is of. Each is its own object, so
 *  the end of one pick ends its own hold and never that of a newer pick here. */
interface Held<Value> {
  readonly issueKey: string;
  readonly value: Value;
}

/** The field's name in the sentence a pick the reader stopped says (`stoppedWriteNote`). */
const FIELD_WORDS: Readonly<Record<IssueField, string>> = {
  assignee: "assignee",
  due_date: "due date",
  priority: "priority",
  repo: "repository",
};

/** Every pick in `writes` of `field` of `issueKey`. */
function picksOf(writes: Writes, of: Pick<IssueFieldPick, "field" | "issueKey">) {
  return writes.rows().flatMap((row) => {
    const pick = ofKind(row, issueFieldWrite);
    return pick !== undefined && sameField(pick.detail, of) ? [pick] : [];
  });
}

/** The press the reader made each pick made here under (`pressOfWrite`), by the pick itself:
 *  the store keeps the pick as its write's record (`Write.detail`) whatever becomes of the write,
 *  and a Retry makes the refused pick itself again under the Retry's press (`make`). */
const pickPresses = new WeakMap<IssueFieldPick, WritePress>();

/** The presses the reader made the picks of `of`'s field of its issue under that the store holds,
 *  out or refused (`pickPresses`): null for a pick a reload resumed, which no press here made. */
export function pickPressesOf(
  writes: Writes,
  of: Pick<IssueFieldPick, "field" | "issueKey">
): WritePress[] {
  return picksOf(writes, of).map((pick) => pickPresses.get(pick.detail) ?? null);
}

/** What the picker says of a pick the reader stopped: Dispatch has not confirmed the field of the
 *  pick's own issue, and what pressing the picker does now. With Retry offered, that makes the
 *  very pick again (`retryNote`, by the request's method); with a newer live write of the field
 *  left, no Retry is offered, and the newer write the screen shows goes after it. */
function stoppedPickNote(refused: Refused<unknown>, stopped: SendStoppedError): string {
  const { field, issueKey } = refused.write.detail;
  const what = `the ${FIELD_WORDS[field]} of ${issueKey}`;
  return refused.retryable
    ? stoppedWriteNote(what, "saved", { method: refused.method, stopped })
    : stoppedWriteNote(what, "saved", {
        anew: "The newer change shown goes to Dispatch after it, so that one is stored last.",
      });
}

/**
 * The write engine behind each picker of one field of an issue: its priority, its assignee, its
 * repository or its due date (`useIssuePriority`, `useIssueAssignee`, `useIssueRepo`,
 * `useIssueDueDate`). Each `submit` is one write of the page's store of the kind
 * `issueFieldWrite`, joined to the issue's line (`issue:<KEY>`) within the press, behind every
 * other write of that issue, so the picks go out in the order they were made, are kept across a
 * reload, and are sent although the picker is gone. A pick joins and then takes out every other
 * pick of the same field still waiting in the line unsent, from this picker or another of the
 * same field (an Inbox row and its reading pane): two picks nobody has sent are one request, the
 * newest, and the pick taken out shows no error and puts nothing back. The write, not this hook,
 * shows the pick on the issue, each list of issues (a project's board and table, the Priorities
 * view's tables) and each Inbox row that draws the field, keeps the field shown as its newest
 * live write - whichever control made it - over every answer while the pick is live, and when it
 * ends without landing puts back the newest live write of the field, or else the value Dispatch
 * last answered for it and reads the issue again (`issue-field-writes.ts`).
 *
 * The picker claims a refusal if it is still drawn for that issue and field (`inline`).
 * While the picker holds it, Pending changes does not show it. A new pick of the field or
 * the landing of a newer write settles the report; the picker's Retry makes the pick again
 * in its place. If the picker leaves, it hands the refusal to Pending changes. A refusal
 * received after the picker leaves, or taken up on reload, goes straight to Pending changes,
 * as does a refusal of the shell's Retry.
 *
 * When the refusal arrives, the picker offers Retry only if no newer write of the field is
 * live (`newerWriteOf`): the screen shows the newer write and Retry would go after it.
 * If every newer write ends without landing, Retry is available again. A stopped pick is
 * reported in the words of a write that may have landed (`stoppedPickNote`), never the stop's
 * own, which are a composer's.
 * Picking that same value again while the report stands uses the stopped pick's key, so
 * Dispatch answers with what it did.
 *
 * Every byte a pick sends rides in it: its issue, its field and its value (`IssueFieldPick`),
 * which its request, its line and its label are made from. Retry makes the refused pick
 * itself again.
 *
 * The picker draws `shown`. A pick reaches the issue's caches in a microtask of its press
 * (`join`), and the picker's host hears of it only when TanStack Query tells the caches'
 * observers, in its notify manager's next flush, a timer later, before which a browser can paint:
 * a picker that drew `host` from the press would draw the value its pick replaces in that frame.
 * So the press holds the pick, and the hold ends in the flush after the one that tells the host,
 * whatever the caches show by then - the pick, or a newer write of the field over it - since the
 * host passes that from then on. A pick refused, taken out or discarded ends its hold at once,
 * and the picker draws what the write put back. A newer pick here holds the picker in its place,
 * from its press. A pick made while a board move of its field still waits its turn on its board
 * holds nothing: the move is newer than it, and the caches and the picker keep showing its lane.
 * A hold is drawn only while the picker draws the issue the pick was of. A host that draws
 * another issue before the flush passes `host` from that point on.
 */
export function useIssueFieldWrite<F extends IssueField>(
  issueKey: string,
  field: F,
  host: IssueFieldValues[F]
): IssueFieldWrite<IssueFieldValues[F]> {
  type Value = IssueFieldValues[F];
  const client = useQueryClient();
  const writes = useWrites();
  const [out, setOut] = useState(0);
  const [refused, setRefused] = useState<Refused<Value> | undefined>(undefined);
  const [held, setHeld] = useState<Held<Value> | undefined>(undefined);
  /** The report shown, for the listener of the issue's line below, which outlives a render. */
  const reported = useRef<Refused<Value> | undefined>(undefined);
  /** Notes the writes of the field while a refusal stands; undefined while no picker listens. */
  const noting = useRef<(() => void) | undefined>(undefined);
  const report = useCallback(
    (next: Refused<Value> | undefined): void => {
      const previous = reported.current;
      reported.current = next;
      setRefused(next);
      if (previous !== undefined && previous.write.id !== next?.write.id) {
        writes.settle(previous.write.id);
      }
      noting.current?.();
    },
    [writes]
  );
  // A layout effect tracks the committed picker, including a removal before passive effects run.
  const picker = useRef<Pick<IssueFieldPick, "field" | "issueKey"> | undefined>(undefined);
  useLayoutEffect(() => {
    picker.current = { field, issueKey };
    setRefused(undefined);
    return () => {
      picker.current = undefined;
      const previous = reported.current;
      reported.current = undefined;
      if (previous !== undefined) writes.unclaim(previous.write.id);
    };
  }, [field, issueKey, writes]);
  /** Joins `pick` to its line under `key`, takes out the picks of its field it replaces, and
   *  reports what becomes of it, and of `hold`, which draws it. */
  const join = (pick: IssueFieldPick, key: string, hold: Held<Value>): void => {
    /** Ends `hold`, unless a newer pick here holds the picker. */
    const release = () => setHeld((current) => (current === hold ? undefined : current));
    const request = pickRequest(pick);
    const press = writes.run({
      detail: pick,
      inline: () => {
        const current = picker.current;
        return current !== undefined && sameField(current, pick) ? "claim" : false;
      },
      key,
      kind: issueFieldWrite,
      label: pickLabel(pick),
      presentation: "indicator",
      request,
      target: `issue:${pick.issueKey}`,
    });
    // `run` wrote the pick to the caches, and TanStack Query has queued the flush that tells the
    // host; the release queued now runs in the flush after it.
    notifyManager.schedule(release);
    // `run` joins the write to its line before it answers, so the store holds it now.
    const picks = picksOf(writes, pick);
    const joined = picks.find((row) => row.key === key);
    if (joined === undefined) {
      throw new Error(`${pickLabel(pick)}: the store holds no write under the key it just ran`);
    }
    for (const other of picks) {
      if (other.id !== joined.id && waitingToSend(other)) writes.discard(other.id);
    }
    press.then(
      () => setOut((count) => count - 1),
      () => {
        setOut((count) => count - 1);
        release();
        const claimed = writes.rows().find((row) => row.id === joined.id);
        if (claimed?.status !== "refused" || !claimed.claimed) return;
        const current = picker.current;
        // The store may have claimed it just before the picker left, before this promise ran.
        if (current === undefined || !sameField(current, pick)) {
          writes.unclaim(joined.id);
          return;
        }
        // Where a newer live write of the field is left in the line, the screen shows it, and the
        // refusal is reported with no Retry to join behind it.
        report({
          method: request.method,
          refusal: claimed.refusal,
          retryable: !newerWriteOf(client, joined),
          value: hold.value,
          write: joined,
        });
      }
    );
  };
  /** Makes `pick`, under the key of the pick the reader stopped where it is that pick again, and
   *  notes the press the reader makes it under (`pickPresses`). */
  const make = (pick: IssueFieldPick, value: Value): void => {
    pickPresses.set(pick, pressOfWrite());
    const again = reported.current;
    const key =
      again !== undefined &&
      retriesUnderItsKey(again.refusal) &&
      sameField(again.write.detail, pick) &&
      Object.is(again.write.detail.value, pick.value)
        ? again.write.key
        : newSendKey();
    const hold: Held<Value> = { issueKey: pick.issueKey, value };
    // A board move of the field still waiting its turn is newer than this pick (`waitingMoveOf`):
    // the picker draws `host`, which draws the move's lane, as the caches do.
    setHeld(waitingMoveOf(client, pick) ? undefined : hold);
    report(undefined);
    setOut((count) => count + 1);
    // The pick joins its line in a microtask of the press - before anything else can happen, a
    // reload included - so the picker renders the press as pending before the pick shows: a
    // surface that keeps its control while its write is live (the Inbox's Assign to me, whose row
    // the pick moves out of the Unassigned filter) has said so by then.
    queueMicrotask(() => join(pick, key, hold));
  };
  const submit = (value: Value): void => {
    // `value` is the value of `field`, which the type checker cannot pair across the union of
    // fields: the one pick the two make together.
    make({ field, issueKey, value } as IssueFieldPick, value);
  };
  // Note the field's writes while the store holds them, since their outcomes can arrive after
  // the store lets them go. A new pick ends the report when it joins; a Retry of an existing
  // write ends it only if it lands and is newer because it rejoined at the back.
  useEffect(() => {
    const of = { field, issueKey };
    const standing = new Set<number>();
    let watching: number | undefined;
    const note = () => {
      const current = reported.current;
      const starting = watching !== current?.write.id;
      if (starting) {
        watching = current?.write.id;
        standing.clear();
      }
      if (current === undefined || !sameField(of, current.write.detail)) return;
      const ofIt = fieldWritesOf(client, of);
      if (
        !starting &&
        ofIt.some(
          ({ id, ofPick, rank }) =>
            ofPick && id !== undefined && rank > current.write.joined && !standing.has(id)
        )
      ) {
        report(undefined);
        return;
      }
      for (const { id } of ofIt) {
        if (id !== undefined) standing.add(id);
      }
    };
    noting.current = note;
    note();
    const stopNoting = writes.subscribe(note);
    const stopHearing = writes.onOutcome((outcome) => {
      const current = reported.current;
      if (
        current === undefined ||
        !standing.has(outcome.write.id) ||
        outcome.write.joined <= current.write.joined
      ) {
        return;
      }
      if (outcome.kind === "landed") {
        report(undefined);
      } else if (!current.retryable && !newerWriteOf(client, current.write)) {
        report({ ...current, retryable: true });
      }
    });
    return () => {
      noting.current = undefined;
      stopNoting();
      stopHearing();
    };
  }, [client, field, issueKey, report, writes]);
  const shownRefusal =
    refused !== undefined && sameField(refused.write.detail, { field, issueKey })
      ? refused
      : undefined;
  const stoppedText =
    shownRefusal !== undefined && shownRefusal.refusal instanceof SendStoppedError
      ? stoppedPickNote(shownRefusal, shownRefusal.refusal)
      : undefined;
  return {
    code: shownRefusal?.refusal instanceof ApiError ? shownRefusal.refusal.code : undefined,
    error: stoppedText ?? shownRefusal?.refusal.message,
    failed: shownRefusal !== undefined,
    pending: out > 0,
    retry:
      shownRefusal?.retryable === true
        ? () => make(shownRefusal.write.detail, shownRefusal.value)
        : undefined,
    shown: held !== undefined && held.issueKey === issueKey ? held.value : host,
    stopped: stoppedText,
    submit,
  };
}
