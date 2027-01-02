import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { notifyManager, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { ApiError, type WriteMethod } from "../../api/client";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { newSendKey } from "../../lib/send-key";
import {
  doubtedNote,
  retriesUnderItsKey,
  retryCanHelp,
  stoppedNote,
  unseenUnderANewKey,
} from "../writes/keyed-write";
import { waitingToSend } from "../writes/shown-writes";
import { useWrites } from "../writes/useWrites";
import { ofKind } from "../writes/write-kind";
import type { Write } from "../writes/write-rows";
import type { Writes } from "../writes/write-store";
import {
  fieldWritesOf,
  type IssueField,
  type IssueFieldPick,
  type IssueFieldValues,
  issueFieldWrite,
  newerWriteOf,
  pickLabel,
  pickPresses,
  pickRequest,
  sameField,
  waitingMoveOf,
} from "./issue-field-writes";

export interface IssueFieldWrite<Value> {
  code: string | undefined;
  discard: (() => void) | undefined;
  error: string | undefined;
  failed: boolean;
  pending: boolean;
  retry: (() => void) | undefined;
  shown: Value;
  stopped: Error | undefined;
  submit: (value: Value) => void;
}

interface Refused<Value> {
  readonly method: WriteMethod;
  readonly refusal: Error;
  readonly retryable: boolean;
  readonly value: Value;
  readonly write: Write<IssueFieldPick>;
}

type PickedUnder = Pick<Write, "key" | "unseen">;

interface Held<Value> {
  readonly issueKey: string;
  readonly value: Value;
}

const FIELD_WORDS: Readonly<Record<IssueField, string>> = {
  assignee: "assignee",
  due_date: "due date",
  priority: DISPATCH_NAMES.priority_level.toLowerCase(),
  repo: "repository",
};

function picksOf(writes: Writes, of: Pick<IssueFieldPick, "field" | "issueKey">) {
  return writes.rows().flatMap((row) => {
    const pick = ofKind(row, issueFieldWrite);
    return pick !== undefined && sameField(pick.detail, of) ? [pick] : [];
  });
}

export function pickPressesOf(
  writes: Writes,
  of: Pick<IssueFieldPick, "field" | "issueKey">
): WritePress[] {
  return picksOf(writes, of).map((pick) => pickPresses.get(pick.detail) ?? null);
}

function doubtedPickNote({
  method,
  refusal: error,
  retryable,
  write,
}: Refused<unknown>): string | undefined {
  const { field, issueKey } = write.detail;
  const what = `the ${FIELD_WORDS[field]} of ${issueKey}`;
  return retryable
    ? stoppedNote({ error, method }, what, "saved")
    : doubtedNote(error, what, "saved", "The newer change shown goes to Dispatch after it.");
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
  const join = (pick: IssueFieldPick, { key, unseen }: PickedUnder, hold: Held<Value>): void => {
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
      unseen,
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
  const make = (pick: IssueFieldPick, value: Value): void => {
    pickPresses.set(pick, pressOfWrite());
    const again = reported.current;
    const before =
      again !== undefined &&
      sameField(again.write.detail, pick) &&
      Object.is(again.write.detail.value, pick.value)
        ? again
        : undefined;
    const under =
      before !== undefined && retriesUnderItsKey(before.refusal)
        ? { key: before.write.key, unseen: before.write.unseen }
        : { key: newSendKey(), unseen: unseenUnderANewKey(before?.refusal) };
    const hold: Held<Value> = { issueKey: pick.issueKey, value };
    setHeld(waitingMoveOf(client, pick) ? undefined : hold);
    report(undefined);
    setOut((count) => count + 1);
    queueMicrotask(() => join(pick, under, hold));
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
  const doubted = shownRefusal === undefined ? undefined : doubtedPickNote(shownRefusal);
  return {
    code: shownRefusal?.refusal instanceof ApiError ? shownRefusal.refusal.code : undefined,
    discard: shownRefusal === undefined ? undefined : () => report(undefined),
    error: doubted ?? shownRefusal?.refusal.message,
    failed: shownRefusal !== undefined,
    pending: out > 0,
    retry:
      shownRefusal?.retryable === true && retryCanHelp(shownRefusal.refusal)
        ? () => make(shownRefusal.write.detail, shownRefusal.value)
        : undefined,
    shown: held !== undefined && held.issueKey === issueKey ? held.value : host,
    stopped: doubted === undefined ? undefined : shownRefusal?.refusal,
    submit,
  };
}
