import { useQueryClient } from "@tanstack/react-query";
import {
  type RefObject,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import type { AssembledTree } from "./assemble";
import type { AnsweredWords } from "./kept-lines";
import {
  type LiftPlace,
  type LinePlace,
  type LinesPage,
  type TreeLineStore,
  treeLineStore,
} from "./tree-line-store";
import {
  type FrozenEdit,
  type Line,
  type LineKind,
  newLineKey,
  type StoredNode,
  saysMore,
  unsaved,
} from "./tree-lines";
import { linesShape } from "./tree-lines-shape";

export {
  type LiftPlace,
  type LinePlace,
  NEW_POST_PAUSE_MS,
  POST_PAUSE_MS,
} from "./tree-line-store";

export interface TreeLines {
  readonly answered: ReadonlyMap<string, AnsweredWords>;
  readonly lines: readonly Line[];
  readonly live: string | null;
  readonly sending: ReadonlySet<string>;
  readonly store: Pick<TreeLineStore, "lineOf" | "snapshot" | "subscribe" | "sync">;
  open(place: LinePlace, kind?: LineKind, respondsTo?: string): string;
  paste(lines: readonly Line[], over?: string): void;
  takeOut(keys: readonly string[]): void;
  reopen(key: string): void;
  type(key: string, text: string): void;
  write(line: Line, text: string): void;
  holdDatePicker(key: string, open: boolean): void;
  setNegative(key: string, text: string): void;
  setKind(key: string, kind: LineKind, text: string, place?: LiftPlace): void;
  move(key: string, place: LinePlace): void;
  leave(key: string): void;
  remove(key: string): void;
  drop(keys: readonly string[]): void;
}

export function useTreeLines({
  issueKey,
  login,
  treeNow,
  readAt,
  readAgain,
  onCreated,
  onEdited,
  optionsOf,
}: {
  readonly issueKey: string;
  readonly login: string;
  readonly treeNow: RefObject<AssembledTree>;
  readonly readAt: number;
  readonly readAgain: () => void;
  readonly onCreated?: (key: string, stored: StoredNode) => void;
  readonly onEdited?: (line: Line, edit: FrozenEdit, answer: unknown) => void;
  readonly optionsOf?: (key: string) => readonly string[] | undefined;
}): TreeLines {
  const client = useQueryClient();
  const store = treeLineStore(login, issueKey);
  const [live, setLive] = useState<string | null>(() => {
    const waiting = store
      .snapshot()
      .lines.filter((line) =>
        line.stored === undefined
          ? line.pasted === undefined && (line.create === undefined || saysMore(line, line.create))
          : line.savedText !== undefined &&
            line.edit === undefined &&
            line.failed === undefined &&
            unsaved(line)
      );
    const neverSent = waiting.filter(
      (line) => line.stored === undefined && line.create === undefined && line.failed === undefined
    );
    return (neverSent.at(-1) ?? waiting.at(-1))?.key ?? null;
  });
  const datePicker = useRef<string | null>(null);
  const now: LinesPage = {
    client,
    datePicker,
    live,
    onCreated,
    onEdited,
    optionsOf,
    readAgain,
    readAt,
    treeNow,
  };
  const page = useRef(now);
  page.current = now;
  const shape = useMemo(() => linesShape(store.snapshot, live), [live, store]);
  const shown = useSyncExternalStore(store.subscribe, shape, shape);

  useEffect(() => store.attach(page), [store]);

  useEffect(() => {
    store.treeRead(readAt);
  }, [readAt, store]);

  const showLive = useCallback((change: (now: string | null) => string | null) => {
    page.current = { ...page.current, live: change(page.current.live) };
    setLive(change);
  }, []);

  const open = useCallback(
    (place: LinePlace, kind: LineKind = "post", respondsTo?: string): string => {
      const key = newLineKey();
      store.open({
        ...place,
        key,
        kind,
        text: "",
        ...(respondsTo === undefined ? {} : { respondsTo }),
      });
      showLive(() => key);
      return key;
    },
    [showLive, store]
  );

  const paste = useCallback(
    (lines: readonly Line[], over?: string) => {
      showLive((now) => (now === over ? null : now));
      store.paste(lines, over);
    },
    [showLive, store]
  );

  const reopen = useCallback((key: string) => showLive(() => key), [showLive]);

  const holdDatePicker = useCallback(
    (key: string, open: boolean) => {
      if (!open && datePicker.current !== key) return;
      datePicker.current = open ? key : null;
      store.restartPause(key);
    },
    [store]
  );

  const leave = useCallback(
    (key: string) => {
      if (datePicker.current === key) datePicker.current = null;
      showLive((now) => (now === key ? null : now));
      store.leave(key);
    },
    [showLive, store]
  );

  const remove = useCallback(
    (key: string) => {
      if (datePicker.current === key) datePicker.current = null;
      store.remove(key);
      showLive((now) => (now === key ? null : now));
    },
    [showLive, store]
  );

  const write = useCallback(
    (line: Line, text: string) => {
      store.open(line);
      store.type(line.key, text);
    },
    [store]
  );

  return useMemo(
    () => ({
      answered: shown.answered,
      drop: store.drop,
      holdDatePicker,
      leave,
      live,
      lines: shown.lines,
      move: store.move,
      open,
      paste,
      remove,
      reopen,
      sending: shown.sending,
      setKind: store.setKind,
      setNegative: store.setNegative,
      store,
      takeOut: store.takeOut,
      type: store.type,
      write,
    }),
    [holdDatePicker, leave, live, open, paste, remove, reopen, shown, store, write]
  );
}
