import { type RefObject, useCallback, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { ApiError } from "../../api/client";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { useMarkedKeys } from "../../hooks/useMarkedKeys";
import { doubtedNote } from "../writes/keyed-write";
import type { InboxFilters } from "./grouping";
import { type InboxListRow, rowId } from "./list-row";
import { rangeOf } from "./selection-range";
import { type AskSnoozeFailure, useAskSnoozeMany } from "./useAskSnooze";
import {
  dismissRow,
  type InboxDismiss,
  type InboxDismissRow,
  useInboxDismiss,
} from "./useInboxDismiss";

function snoozeRefusalText(failed: readonly AskSnoozeFailure[], of: number): string | undefined {
  const refused = failed.filter(
    (failure): failure is Extract<AskSnoozeFailure, { stopped: false }> => !failure.stopped
  );
  const unconfirmed = snoozeDoubt(
    failed.flatMap((failure) => (failure.stopped ? [failure.refusal] : [])),
    of
  );
  const first = refused[0];
  if (first === undefined) return unconfirmed;
  const others = otherThanFirst(refused.map(({ reason }) => reason));
  const head = `Could not snooze ${refused.length} of ${of}: ${first.reason}`;
  const said =
    others === 0 ? `${head}.` : `${head}, and ${others} other reason${others === 1 ? "" : "s"}.`;
  return unconfirmed === undefined ? said : `${said} ${unconfirmed}`;
}

function otherThanFirst(said: readonly string[]): number {
  return Math.max(0, new Set(said).size - 1);
}

function snoozeDoubt(refusals: readonly Error[], of: number): string | undefined {
  const answers = refusals.filter((refusal) => refusal instanceof ApiError);
  const others = otherThanFirst(answers.map(({ message }) => message));
  const next =
    refusals.length === 1
      ? "It stays marked, and the next pick snoozes it as a new write."
      : "They stay marked, and the next pick snoozes them as a new write.";
  return doubtedNote(
    answers[0] ?? refusals[0],
    `the snooze of ${refusals.length} of ${of}`,
    "saved",
    others === 0
      ? next
      : `Dispatch gave ${others} other answer${others === 1 ? "" : "s"} too. ${next}`
  );
}

interface RangeStart {
  readonly anchor: string | null;
  readonly atAnchor: ReadonlySet<string>;
  readonly last: readonly string[];
}

const NO_ANCHOR: RangeStart = { anchor: null, atAnchor: new Set(), last: [] };

function pruneRange(start: RangeStart, keep: (id: string) => boolean): RangeStart {
  const { anchor, atAnchor, last } = start;
  if (anchor === null || !keep(anchor)) return NO_ANCHOR;
  let keptAtAnchor: Set<string> | undefined;
  for (const id of atAnchor) {
    if (!keep(id)) {
      keptAtAnchor ??= new Set(atAnchor);
      keptAtAnchor.delete(id);
    }
  }
  const keptLast = last.some((id) => !keep(id)) ? last.filter(keep) : last;
  return keptAtAnchor === undefined && keptLast === last
    ? start
    : { anchor, atAnchor: keptAtAnchor ?? atAnchor, last: keptLast };
}

function withRange(
  marked: ReadonlySet<string>,
  run: readonly string[],
  marking: boolean,
  { atAnchor, last }: RangeStart
): ReadonlySet<string> {
  let next: Set<string> | undefined;
  if (last.length > 0) {
    const inRun = new Set(run);
    for (const id of last) {
      if (inRun.has(id)) continue;
      const restore = atAnchor.has(id);
      if (marked.has(id) === restore) continue;
      next ??= new Set(marked);
      if (restore) next.add(id);
      else next.delete(id);
    }
  }
  for (const id of run) {
    if (marked.has(id) === marking) continue;
    next ??= new Set(marked);
    if (marking) next.add(id);
    else next.delete(id);
  }
  return next ?? marked;
}

export interface InboxSelection {
  readonly allRows: boolean;
  readonly barRef: RefObject<HTMLElement | null>;
  readonly barShown: boolean;
  readonly barByReader: () => boolean;
  readonly clearSelection: () => void;
  readonly dismissedHere: (id: string) => boolean;
  readonly dismissPick: () => void;
  readonly dismissRows: (rows: readonly InboxDismissRow[], mute?: boolean) => void;
  readonly dismissWrite: InboxDismiss;
  readonly forgetDismissed: (drawn: (id: string) => boolean) => void;
  readonly lastMarked: () => string | null;
  readonly marked: ReadonlySet<string>;
  readonly markRange: (id: string, startsAnchor: boolean) => void;
  readonly noteBarShown: () => void;
  readonly onMark: (id: string) => void;
  readonly selectAll: () => void;
  readonly selectedAsks: readonly string[];
  readonly selectedThreads: readonly InboxDismissRow[];
  readonly snoozePick: (until: string) => Promise<void>;
  readonly snoozePress: (id: string) => WritePress;
  readonly snoozeRefusal: string | undefined;
  readonly snoozeRefused: (id: string) => boolean;
  readonly snoozing: ReadonlySet<string>;
}

export function useInboxSelection({
  asOf,
  candidates,
  drawnIds,
  filters,
  order,
  rows,
  showDismissed,
}: {
  readonly asOf: string | undefined;
  readonly candidates: readonly InboxListRow[];
  readonly drawnIds: ReadonlySet<string>;
  readonly filters: InboxFilters;
  readonly order: () => readonly string[];
  readonly rows: ReadonlyMap<string, InboxListRow>;
  readonly showDismissed: boolean;
}): InboxSelection {
  const candidateIds = candidates.map((row) => rowId(row)).join(" ");
  const { marked, onMark: toggleMark, setMarked } = useMarkedKeys(candidateIds);
  const [allRows, setAllRows] = useState(false);
  const bulkWrite = useAskSnoozeMany();
  const [snoozing, setSnoozing] = useState<ReadonlySet<string>>(() => new Set());
  const barRef = useRef<HTMLElement>(null);
  const [snoozeRefusal, setSnoozeRefusal] = useState<string | undefined>(undefined);
  const refusedPick = useRef<ReadonlySet<string>>(new Set());
  const pickTakes = useRef<{ readonly ids: Set<string>; readonly press: WritePress } | null>(null);
  const pressedHere = useRef<Set<string>>(new Set());
  const takenHere = useRef<Set<string>>(new Set());
  const dismissWrite = useInboxDismiss({
    onSettled: (ids, refused) => {
      for (const id of ids) {
        if (refused) pressedHere.current.delete(id);
        else takenHere.current.add(id);
      }
    },
    show: showDismissed ? "done" : "inbox",
  });
  const range = useRef<RangeStart>(NO_ANCHOR);
  useLayoutEffect(() => {
    if (range.current.anchor === null) return;
    const listed = new Set(candidateIds.split(" "));
    range.current = pruneRange(range.current, (id) => listed.has(id));
  }, [candidateIds]);
  const readerBar = useRef<{ pending: boolean; shown: boolean | null }>({
    pending: false,
    shown: null,
  });
  const changedByReader = useCallback(() => {
    readerBar.current.pending = true;
  }, []);
  const clearSelection = useCallback(() => {
    changedByReader();
    range.current = NO_ANCHOR;
    setMarked(new Set());
    setAllRows(false);
    setSnoozeRefusal(undefined);
  }, [changedByReader, setMarked]);
  const markedNow = useRef(marked);
  markedNow.current = marked;
  const orderNow = useRef(order);
  orderNow.current = order;
  const lastMarkedId = useRef<string | null>(null);
  const onMark = useCallback(
    (id: string) => {
      const atAnchor = new Set(markedNow.current);
      if (atAnchor.has(id)) {
        atAnchor.delete(id);
      } else {
        atAnchor.add(id);
        lastMarkedId.current = id;
      }
      range.current = { anchor: id, atAnchor, last: [] };
      changedByReader();
      setAllRows(false);
      toggleMark(id);
    },
    [changedByReader, toggleMark]
  );
  const markRange = useCallback(
    (id: string, startsAnchor: boolean) => {
      const start = range.current;
      const drawn = orderNow.current();
      if (!drawn.includes(id)) return;
      if (start.anchor === null || !drawn.includes(start.anchor)) {
        if (startsAnchor) onMark(id);
        return;
      }
      const run = rangeOf(drawn, start.anchor, id);
      const wasMarked = start.atAnchor.has(id);
      const marking = !startsAnchor && id === start.anchor ? wasMarked : !wasMarked;
      range.current = { ...start, last: run };
      changedByReader();
      setAllRows(false);
      setMarked((current) => withRange(current, run, marking, start));
    },
    [changedByReader, onMark, setMarked]
  );
  const selected = [...marked].filter((id) => drawnIds.has(id));
  const selectedAsks = selected.filter((id) => rows.get(id)?.kind === "ask");
  const selectedThreads: InboxDismissRow[] = [];
  for (const id of allRows ? rows.keys() : selected) {
    const row = rows.get(id);
    const named = row === undefined ? undefined : dismissRow(row);
    if (named !== undefined) selectedThreads.push(named);
  }
  const snoozePick = (until: string): Promise<void> => {
    const ids = [...selectedAsks];
    const press = pressOfWrite();
    const takes = { ids: new Set(ids), press };
    pickTakes.current = takes;
    changedByReader();
    setSnoozeRefusal(undefined);
    refusedPick.current = new Set();
    setSnoozing(new Set(ids));
    return bulkWrite.submit(ids, until).then(({ failed }) => {
      const refused = new Set(failed.map(({ askId }) => askId));
      refusedPick.current = refused;
      for (const failure of failed) {
        if (!failure.stopped) takes.ids.delete(failure.askId);
      }
      flushSync(() => {
        changedByReader();
        setSnoozing(new Set());
        setSnoozeRefusal(snoozeRefusalText(failed, ids.length));
        const taken = new Set(ids.filter((id) => !refused.has(id)));
        if (taken.size > 0) {
          range.current = pruneRange(range.current, (id) => !taken.has(id));
        }
        setMarked((current) => {
          const next = new Set([...current].filter((id) => !taken.has(id)));
          for (const id of refused) next.add(id);
          return next;
        });
      });
    });
  };
  const dismissRows = (named: readonly InboxDismissRow[], mute = false) => {
    if (!dismissWrite.canSubmitRows(named)) return;
    if (!mute || !showDismissed) {
      for (const { id } of named) pressedHere.current.add(id);
    }
    dismissWrite.submit(
      mute
        ? { mute: true, rows: named, fromDismissed: showDismissed }
        : { restore: showDismissed, rows: named }
    );
  };
  const dismissPick = () => {
    if (!dismissWrite.canSubmitRows(selectedThreads)) return;
    if (allRows && showDismissed && asOf !== undefined) {
      for (const { id } of selectedThreads) pressedHere.current.add(id);
      dismissWrite.submit({ filters, restore: true, through: asOf });
    } else {
      dismissRows(selectedThreads);
    }
    clearSelection();
  };

  const barShown = selected.length > 0 || snoozing.size !== 0 || snoozeRefusal !== undefined;

  return {
    allRows,
    barByReader: () => readerBar.current.shown !== null,
    barRef,
    barShown,
    clearSelection,
    dismissedHere: (id) => pressedHere.current.has(id),
    dismissPick,
    dismissRows,
    dismissWrite,
    forgetDismissed: (drawn) => {
      for (const id of takenHere.current) {
        if (drawn(id)) continue;
        takenHere.current.delete(id);
        pressedHere.current.delete(id);
      }
    },
    lastMarked: () => lastMarkedId.current,
    markRange,
    marked,
    noteBarShown: () => {
      const record = readerBar.current;
      if (record.pending) {
        record.pending = false;
        record.shown = barShown;
      } else if (record.shown !== barShown) {
        record.shown = null;
      }
    },
    onMark,
    selectAll: () => {
      changedByReader();
      range.current = NO_ANCHOR;
      setMarked(new Set(rows.keys()));
      setAllRows(true);
    },
    selectedAsks,
    selectedThreads,
    snoozePick,
    snoozePress: (id) => {
      const takes = pickTakes.current;
      return takes?.ids.has(id) === true ? takes.press : null;
    },
    snoozeRefusal,
    snoozeRefused: (id) => refusedPick.current.has(id),
    snoozing,
  };
}
