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
  code: string | undefined;
  error: string | undefined;
  failed: boolean;
  pending: boolean;
  retry: (() => void) | undefined;
  shown: Value;
  stopped: string | undefined;
  submit: (value: Value) => void;
}

interface Refused<Value> {
  readonly method: WriteMethod;
  readonly refusal: Error;
  readonly retryable: boolean;
  readonly value: Value;
  readonly write: Write<IssueFieldPick>;
}

interface Held<Value> {
  readonly issueKey: string;
  readonly value: Value;
}

const FIELD_WORDS: Readonly<Record<IssueField, string>> = {
  assignee: "assignee",
  due_date: "due date",
  priority: "priority",
  repo: "repository",
};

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

function stoppedPickNote(refused: Refused<unknown>, stopped: SendStoppedError): string {
  const { field, issueKey } = refused.write.detail;
  const what = `the ${FIELD_WORDS[field]} of ${issueKey}`;
  return refused.retryable
    ? stoppedWriteNote(what, "saved", { method: refused.method, stopped })
    : stoppedWriteNote(what, "saved", {
        anew: "The newer change shown goes to Dispatch after it, so that one is stored last.",
      });
}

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
  const reported = useRef<Refused<Value> | undefined>(undefined);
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
  const join = (pick: IssueFieldPick, key: string, hold: Held<Value>): void => {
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
    notifyManager.schedule(release);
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
        if (current === undefined || !sameField(current, pick)) {
          writes.unclaim(joined.id);
          return;
        }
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
    setHeld(waitingMoveOf(client, pick) ? undefined : hold);
    report(undefined);
    setOut((count) => count + 1);
    queueMicrotask(() => join(pick, key, hold));
  };
  const submit = (value: Value): void => {
    make({ field, issueKey, value } as IssueFieldPick, value);
  };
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
