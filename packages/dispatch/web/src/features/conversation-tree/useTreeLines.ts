import { type RefObject, useCallback, useEffect, useMemo, useRef, useState } from "react";

import { ApiError, api, type WriteRequest } from "../../api/client";
import type { AssembledTree } from "./assemble";
import {
  afterAddress,
  createRequest,
  editRequest,
  isLineKey,
  keepLines,
  type Line,
  type LineKind,
  needsFailsWhen,
  newLineKey,
  onlyAKind,
  placedFirst,
  readLines,
  refusalWords,
  respondsToAddress,
  type StoredNode,
  storedFrom,
  storedRowId,
  underAddress,
  withOpened,
} from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

export const POST_PAUSE_MS = 10_000;

export const NEW_POST_PAUSE_MS = 120_000;

const RETRY_MS = [2_000, 5_000, 10_000, 30_000] as const;

export interface LinePlace {
  readonly parent: string | null;
  readonly after: string | null;
}

export interface LiftPlace {
  readonly parent: string | null;
  readonly after: string;
}

export interface TreeLines {
  readonly lines: readonly Line[];
  readonly live: string | null;
  readonly sending: ReadonlySet<string>;
  open(place: LinePlace, kind?: LineKind, respondsTo?: string): string;
  reopen(key: string): void;
  type(key: string, text: string): void;
  holdDatePicker(key: string, open: boolean): void;
  setNegative(key: string, text: string): void;
  setKind(key: string, kind: LineKind, text: string, place?: LiftPlace): void;
  move(key: string, place: LinePlace): void;
  leave(key: string): void;
  remove(key: string): void;
  drop(keys: readonly string[]): void;
}

function refusedOutright(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status >= 400 &&
    error.status < 500 &&
    error.status !== 408 &&
    error.status !== 429 &&
    error.code !== "IDEMPOTENCY_KEY_IN_FLIGHT"
  );
}

export function useTreeLines({
  issueKey,
  treeNow,
  readAgain,
  onCreated,
}: {
  readonly issueKey: string;
  readonly treeNow: RefObject<AssembledTree>;
  readonly readAgain: () => void;
  readonly onCreated?: (key: string, stored: StoredNode) => void;
}): TreeLines {
  const [lines, setLines] = useState<readonly Line[]>(() => readLines(issueKey));
  const [live, setLive] = useState<string | null>(() => {
    const unsaved = readLines(issueKey).filter((line) => line.stored === undefined);
    return unsaved.at(-1)?.key ?? null;
  });
  const [sending, setSending] = useState<ReadonlySet<string>>(() => new Set());
  const linesNow = useRef(lines);
  const liveNow = useRef(live);
  liveNow.current = live;
  const flying = useRef(new Set<string>());
  const again = useRef(new Set<string>());
  const pauses = useRef(new Map<string, number>());
  const datePicker = useRef<string | undefined>(undefined);
  const retries = useRef(new Map<string, { timer: number; tries: number }>());

  const commit = useCallback(
    (change: (before: readonly Line[]) => readonly Line[]) => {
      const after = change(linesNow.current);
      if (after === linesNow.current) return;
      linesNow.current = after;
      keepLines(issueKey, after);
      setLines(after);
    },
    [issueKey]
  );

  const patch = useCallback(
    (key: string, change: Partial<Line> | ((line: Line) => Partial<Line>)) => {
      commit((before) =>
        before.map((line) =>
          line.key === key
            ? { ...line, ...(typeof change === "function" ? change(line) : change) }
            : line
        )
      );
    },
    [commit]
  );

  const lineOf = useCallback(
    (key: string): Line | undefined => linesNow.current.find((line) => line.key === key),
    []
  );

  const flight = useCallback((key: string, on: boolean) => {
    if (on) flying.current.add(key);
    else flying.current.delete(key);
    setSending(new Set(flying.current));
  }, []);

  const parentRowOf = useCallback(
    (line: Line): { readonly row: string | null } | undefined => {
      if (line.parent === null || !isLineKey(line.parent)) return { row: line.parent };
      const parent = lineOf(line.parent);
      return parent?.stored === undefined ? undefined : { row: storedRowId(parent.stored) };
    },
    [lineOf]
  );

  const save = useCallback(
    (key: string): void => {
      if (datePicker.current === key) return;
      const line = lineOf(key);
      if (line === undefined || line.text.trim() === "") return;
      if (onlyAKind(line.text) && line.stored === undefined) return;
      if (needsFailsWhen(line)) {
        if (line.tried !== true) patch(key, { tried: true });
        return;
      }
      if (flying.current.has(key)) {
        again.current.add(key);
        return;
      }
      window.clearTimeout(retries.current.get(key)?.timer);
      let request: WriteRequest | undefined;
      let writeKey: string;
      let sentText: string;
      const creating = line.stored === undefined;
      if (creating) {
        let create = line.create;
        if (create === undefined) {
          const parent = parentRowOf(line);
          if (parent === undefined) return;
          const above =
            line.after !== null && isLineKey(line.after) ? lineOf(line.after) : undefined;
          if (above !== undefined && above.stored === undefined) return;
          const under = underAddress(issueKey, parent.row, treeNow.current);
          const built =
            under === undefined
              ? undefined
              : createRequest(
                  issueKey,
                  line,
                  under,
                  afterAddress(issueKey, line, under, treeNow.current, linesNow.current),
                  respondsToAddress(issueKey, line, parent.row, treeNow.current)
                );
          if (built === undefined) {
            patch(key, { failed: TREE_WORDS.notes.nowhere });
            return;
          }
          create = { key: crypto.randomUUID(), request: built, text: line.text };
          const frozen = create;
          patch(key, { create: frozen });
        }
        request = create.request;
        writeKey = create.key;
        sentText = create.text;
      } else {
        if (line.stored === undefined || line.text === line.savedText) return;
        request = editRequest(line.stored, line.text);
        if (request === undefined) return;
        writeKey = crypto.randomUUID();
        sentText = line.text;
      }
      flight(key, true);
      api
        .send(request, { key: writeKey })
        .then(
          (answer) => {
            retries.current.delete(key);
            if (creating) {
              const stored = storedFrom(line.kind, answer);
              patch(key, { failed: undefined, savedText: sentText, stored });
              if (stored !== undefined) onCreated?.(key, stored);
            } else {
              patch(key, { failed: undefined, savedText: sentText });
            }
            readAgain();
          },
          (error: unknown) => {
            const outright = refusedOutright(error);
            patch(key, (held) => ({
              failed: refusalWords(error, TREE_WORDS.notes.unsaved),
              ...(outright && creating ? { create: undefined } : {}),
              text: held.text,
            }));
            if (outright) return;
            const tries = (retries.current.get(key)?.tries ?? 0) + 1;
            const wait = RETRY_MS[Math.min(tries - 1, RETRY_MS.length - 1)] ?? 30_000;
            retries.current.set(key, { timer: window.setTimeout(() => save(key), wait), tries });
          }
        )
        .finally(() => {
          flight(key, false);
          const held = lineOf(key);
          if (held === undefined) return;
          if (again.current.delete(key)) {
            save(key);
            return;
          }
          if (held.stored !== undefined && held.kind === "post" && held.text !== held.savedText) {
            save(key);
          }
          if (held.stored !== undefined) {
            for (const child of linesNow.current) {
              const waits = child.parent === key || child.after === key;
              if (waits && child.key !== liveNow.current && child.stored === undefined) {
                save(child.key);
              }
            }
          }
        });
    },
    [flight, issueKey, lineOf, onCreated, parentRowOf, patch, readAgain, treeNow]
  );

  const saveNow = useRef(save);
  saveNow.current = save;

  useEffect(() => {
    for (const line of linesNow.current) {
      if (line.create !== undefined && line.stored === undefined) saveNow.current(line.key);
    }
  }, []);

  useEffect(() => {
    const held = { pauses: pauses.current, retries: retries.current };
    return () => {
      for (const timer of held.pauses.values()) window.clearTimeout(timer);
      for (const retry of held.retries.values()) window.clearTimeout(retry.timer);
    };
  }, []);

  const open = useCallback(
    (place: LinePlace, kind: LineKind = "post", respondsTo?: string): string => {
      const key = newLineKey();
      const line: Line = {
        ...place,
        key,
        kind,
        text: "",
        ...(respondsTo === undefined ? {} : { respondsTo }),
      };
      commit((before) => withOpened(before, line));
      setLive(key);
      return key;
    },
    [commit]
  );

  const reopen = useCallback((key: string) => {
    setLive(key);
  }, []);

  const resetPostPause = useCallback(
    (key: string) => {
      window.clearTimeout(pauses.current.get(key));
      pauses.current.delete(key);
      const line = lineOf(key);
      if (datePicker.current === key || line?.kind !== "post") return;
      pauses.current.set(
        key,
        window.setTimeout(
          () => {
            pauses.current.delete(key);
            saveNow.current(key);
          },
          line.stored === undefined ? NEW_POST_PAUSE_MS : POST_PAUSE_MS
        )
      );
    },
    [lineOf]
  );

  const type = useCallback(
    (key: string, text: string) => {
      patch(key, { text });
      resetPostPause(key);
    },
    [patch, resetPostPause]
  );

  const holdDatePicker = useCallback(
    (key: string, open: boolean) => {
      if (!open && datePicker.current !== key) return;
      datePicker.current = open ? key : undefined;
      resetPostPause(key);
    },
    [resetPostPause]
  );

  const setNegative = useCallback(
    (key: string, negative: string) => {
      patch(key, { negative });
    },
    [patch]
  );

  const setKind = useCallback(
    (key: string, kind: LineKind, text: string, place?: LiftPlace) => {
      const line = lineOf(key);
      if (line === undefined || line.stored !== undefined) return;
      if (place !== undefined && line.create !== undefined) return;
      window.clearTimeout(pauses.current.get(key));
      if (place === undefined) patch(key, { kind, text });
      else commit((before) => placedFirst(before, key, place, { kind, text }));
    },
    [commit, lineOf, patch]
  );

  const move = useCallback(
    (key: string, place: LinePlace) => {
      const line = lineOf(key);
      if (line === undefined || line.stored !== undefined || line.create !== undefined) return;
      patch(key, place);
    },
    [lineOf, patch]
  );

  const remove = useCallback(
    (key: string) => {
      if (datePicker.current === key) datePicker.current = undefined;
      window.clearTimeout(pauses.current.get(key));
      window.clearTimeout(retries.current.get(key)?.timer);
      commit((before) => {
        const gone = before.find((line) => line.key === key);
        return before
          .filter((line) => line.key !== key)
          .map((line) =>
            line.after === key && gone !== undefined
              ? { ...line, after: gone.after, parent: gone.parent }
              : line
          );
      });
      setLive((now) => (now === key ? null : now));
    },
    [commit]
  );

  const leave = useCallback(
    (key: string) => {
      if (datePicker.current === key) datePicker.current = undefined;
      window.clearTimeout(pauses.current.get(key));
      const line = lineOf(key);
      setLive((now) => (now === key ? null : now));
      if (line === undefined) return;
      const nothing = line.text.trim() === "" || onlyAKind(line.text);
      if (nothing && line.stored === undefined && line.create === undefined) {
        remove(key);
        return;
      }
      saveNow.current(key);
    },
    [lineOf, remove]
  );

  const drop = useCallback(
    (keys: readonly string[]) => {
      if (keys.length === 0) return;
      commit((before) => {
        const moved = new Map<string, string>();
        for (const line of before) {
          if (keys.includes(line.key) && line.stored !== undefined) {
            moved.set(line.key, storedRowId(line.stored));
          }
        }
        const kept = before.filter((line) => !keys.includes(line.key));
        return kept.map((line) => {
          const parent = line.parent === null ? null : (moved.get(line.parent) ?? line.parent);
          const after = line.after === null ? null : (moved.get(line.after) ?? line.after);
          return parent === line.parent && after === line.after ? line : { ...line, after, parent };
        });
      });
    },
    [commit]
  );

  return useMemo(
    () => ({
      drop,
      holdDatePicker,
      leave,
      live,
      lines,
      move,
      open,
      remove,
      reopen,
      sending,
      setKind,
      setNegative,
      type,
    }),
    [
      drop,
      holdDatePicker,
      leave,
      live,
      lines,
      move,
      open,
      remove,
      reopen,
      sending,
      setKind,
      setNegative,
      type,
    ]
  );
}
