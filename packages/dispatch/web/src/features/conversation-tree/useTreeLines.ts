import { DISPATCH_LOGIN_CHANGED } from "@legion/contracts/dispatch-api-constants";
import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useEffect, useMemo, useRef, useState } from "react";

import { ApiError, api, isKeyInFlight, isUnauthorized, type WriteRequest } from "../../api/client";
import { askSignInAgain } from "../../api/query-client";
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
  setNegative(key: string, text: string): void;
  setKind(key: string, kind: LineKind, text: string, place?: LiftPlace): void;
  move(key: string, place: LinePlace): void;
  leave(key: string): void;
  remove(key: string): void;
  drop(keys: readonly string[]): void;
}

function isNotTheirSignIn(error: unknown): boolean {
  return (
    isUnauthorized(error) ||
    (error instanceof ApiError && error.status === 409 && error.code === DISPATCH_LOGIN_CHANGED)
  );
}

function refusedOutright(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status >= 400 &&
    error.status < 500 &&
    error.status !== 408 &&
    error.status !== 429 &&
    !isKeyInFlight(error)
  );
}

export function useTreeLines({
  issueKey,
  login,
  treeNow,
  readAgain,
  onCreated,
}: {
  readonly issueKey: string;
  readonly login: string | undefined;
  readonly treeNow: RefObject<AssembledTree>;
  readonly readAgain: () => void;
  readonly onCreated?: (key: string, stored: StoredNode) => void;
}): TreeLines {
  const [lines, setLines] = useState<readonly Line[]>(() => readLines(login, issueKey));
  const [live, setLive] = useState<string | null>(() => {
    const unsaved = readLines(login, issueKey).filter((line) => line.stored === undefined);
    return unsaved.at(-1)?.key ?? null;
  });
  const [sending, setSending] = useState<ReadonlySet<string>>(() => new Set());
  const client = useQueryClient();
  const left = useRef(false);
  const linesNow = useRef(lines);
  const liveNow = useRef(live);
  liveNow.current = live;
  const flying = useRef(new Set<string>());
  const again = useRef(new Set<string>());
  const pauses = useRef(new Map<string, number>());
  const retries = useRef(new Map<string, { timer: number; tries: number }>());

  const commit = useCallback(
    (change: (before: readonly Line[]) => readonly Line[]) => {
      const before = left.current ? readLines(login, issueKey) : linesNow.current;
      const after = change(before);
      if (after === before) return;
      linesNow.current = after;
      keepLines(login, issueKey, after);
      setLines(after);
    },
    [issueKey, login]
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
    (key: string, resumed = false): void => {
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
        let edit = line.edit;
        if (edit === undefined || (!resumed && edit.text !== line.text)) {
          if (line.stored === undefined) return;
          if (edit === undefined && line.text === line.savedText) return;
          const built = editRequest(line.stored, line.text);
          if (built === undefined) return;
          edit = { key: crypto.randomUUID(), request: built, text: line.text };
          const frozen = edit;
          patch(key, { edit: frozen });
        }
        request = edit.request;
        writeKey = edit.key;
        sentText = edit.text;
      }
      flight(key, true);
      let ended: "stored" | "failed" | "not theirs" = "failed";
      api
        .send(request, { key: writeKey, login })
        .then(
          (answer) => {
            ended = "stored";
            retries.current.delete(key);
            if (creating) {
              const stored = storedFrom(line.kind, answer);
              patch(key, { failed: undefined, savedText: sentText, stored });
              if (stored !== undefined) onCreated?.(key, stored);
            } else {
              patch(key, { edit: undefined, failed: undefined, savedText: sentText });
            }
            readAgain();
          },
          (error: unknown) => {
            if (isNotTheirSignIn(error)) {
              ended = "not theirs";
              void askSignInAgain(client);
              return;
            }
            const outright = refusedOutright(error);
            patch(key, (held) => ({
              failed: refusalWords(error, TREE_WORDS.notes.unsaved),
              ...(outright ? { [creating ? "create" : "edit"]: undefined } : {}),
              text: held.text,
            }));
            if (outright || left.current) return;
            const tries = (retries.current.get(key)?.tries ?? 0) + 1;
            const wait = RETRY_MS[Math.min(tries - 1, RETRY_MS.length - 1)] ?? 30_000;
            retries.current.set(key, {
              timer: window.setTimeout(() => save(key, true), wait),
              tries,
            });
          }
        )
        .finally(() => {
          flight(key, false);
          const askedAgain = again.current.delete(key);
          const held = lineOf(key);
          if (held === undefined || ended === "not theirs") return;
          if (askedAgain) {
            save(key);
            return;
          }
          if (ended === "failed") return;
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
    [client, flight, issueKey, lineOf, login, onCreated, parentRowOf, patch, readAgain, treeNow]
  );

  const saveNow = useRef(save);
  saveNow.current = save;

  useEffect(() => {
    for (const line of linesNow.current) {
      const waits = line.stored === undefined ? line.create : line.edit;
      if (waits !== undefined) saveNow.current(line.key, true);
    }
  }, []);

  useEffect(() => {
    const held = { pauses: pauses.current, retries: retries.current };
    left.current = false;
    return () => {
      left.current = true;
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

  const type = useCallback(
    (key: string, text: string) => {
      patch(key, { text });
      const line = lineOf(key);
      window.clearTimeout(pauses.current.get(key));
      if (line?.kind !== "post") return;
      pauses.current.set(
        key,
        window.setTimeout(
          () => saveNow.current(key),
          line.stored === undefined ? NEW_POST_PAUSE_MS : POST_PAUSE_MS
        )
      );
    },
    [lineOf, patch]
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
    [drop, leave, live, lines, move, open, remove, reopen, sending, setKind, setNegative, type]
  );
}
