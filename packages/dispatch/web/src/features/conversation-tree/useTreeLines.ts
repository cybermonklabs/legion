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
import {
  type LiftPlace,
  type LinePlace,
  type LinesPage,
  type TreeLineStore,
  treeLineStore,
} from "./tree-line-store";
import { type Line, type LineKind, newLineKey, type StoredNode, unsaved } from "./tree-lines";

export { type LiftPlace, type LinePlace, POST_PAUSE_MS } from "./tree-line-store";

export interface TreeLines {
  readonly lines: readonly Line[];
  readonly live: string | null;
  readonly sending: ReadonlySet<string>;
  open(place: LinePlace, kind?: LineKind, respondsTo?: string): string;
  reopen(key: string): void;
  type(key: string, text: string): void;
  setNegative(key: string, text: string): void;
  setKind(key: string, kind: LineKind, text: string, place?: LiftPlace): void;
  move(key: string, place: LinePlace): void;
  leave(key: string): void;
  remove(key: string): void;
  drop(keys: readonly string[]): void;
}

function useLineStore(login: string | undefined, issueKey: string): TreeLineStore {
  const unkept = useRef<{ readonly issueKey: string; readonly store: TreeLineStore } | null>(null);
  if (login !== undefined) return treeLineStore(login, issueKey);
  if (unkept.current?.issueKey !== issueKey) {
    unkept.current = { issueKey, store: treeLineStore(undefined, issueKey) };
  }
  return unkept.current.store;
}

export function useTreeLines({
  issueKey,
  login,
  treeNow,
  readAt,
  readAgain,
  onCreated,
  onChangedMeanwhile,
}: {
  readonly issueKey: string;
  readonly login: string | undefined;
  readonly treeNow: RefObject<AssembledTree>;
  readonly readAt: number;
  readonly readAgain: () => void;
  readonly onCreated?: (key: string, stored: StoredNode) => void;
  readonly onChangedMeanwhile?: (row: string, words: string) => boolean;
}): TreeLines {
  const client = useQueryClient();
  const store = useLineStore(login, issueKey);
  const shown = useSyncExternalStore(store.subscribe, store.snapshot, store.snapshot);
  const [live, setLive] = useState<string | null>(() => {
    const waiting = store
      .snapshot()
      .lines.filter(
        (line) =>
          line.stored === undefined ||
          (line.edit === undefined && line.failed === undefined && unsaved(line))
      );
    return waiting.at(-1)?.key ?? null;
  });
  const now: LinesPage = {
    client,
    live,
    onChangedMeanwhile,
    onCreated,
    readAgain,
    readAt,
    treeNow,
  };
  const page = useRef(now);
  page.current = now;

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

  const reopen = useCallback((key: string) => showLive(() => key), [showLive]);

  const leave = useCallback(
    (key: string) => {
      showLive((now) => (now === key ? null : now));
      store.leave(key);
    },
    [showLive, store]
  );

  const remove = useCallback(
    (key: string) => {
      store.remove(key);
      showLive((now) => (now === key ? null : now));
    },
    [showLive, store]
  );

  return useMemo(
    () => ({
      drop: store.drop,
      leave,
      live,
      lines: shown.lines,
      move: store.move,
      open,
      remove,
      reopen,
      sending: shown.sending,
      setKind: store.setKind,
      setNegative: store.setNegative,
      type: store.type,
    }),
    [leave, live, open, remove, reopen, shown, store]
  );
}
