import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { flushSync } from "react-dom";

import { ApiError, api, deleteCommentRequest } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import type { IssueAskRow } from "../../api/types";
import { type AssembledTree, isOpenQuestion } from "./assemble";
import { nodeChangedOf } from "./conversation-wire";
import { keptLinesEntry, rowLineKey } from "./kept-lines";
import { refusalWords } from "./refused-by-closing";
import { rowIdOf } from "./row-id";
import { ROW_ATTRIBUTE } from "./row-name";
import { POST_PAUSE_MS, RETRY_MS } from "./tree-line-store";
import {
  isLineKey,
  type Line,
  newLineKey,
  revisionOf,
  rowOfLineKey,
  type StoredNode,
  storedRowId,
} from "./tree-lines";
import type { OptionEdits } from "./tree-option-context";
import {
  type OptionDraft,
  type OptionDrop,
  type OptionStore,
  type OptionWords,
  optionStore,
  rewordOptionsRequest,
  sameOptions,
  sentOptions,
} from "./tree-option-drafts";
import { patchRead } from "./tree-read-patch";
import { landedBefore, refusedOutright } from "./tree-refusals";
import { TREE_WORDS } from "./tree-words";
import type { TreeLines } from "./useTreeLines";
import type { WordsCut } from "./useWordsCut";

export interface OptionGround {
  readonly cut: WordsCut;
  readonly issueKey: string;
  readonly lines: TreeLines;
  readonly reader: string;
  readonly readAgain: () => void;
  readonly treeNow: RefObject<AssembledTree>;
}

export interface OptionEditing {
  readonly edits: OptionEdits;
  readonly gone: ReadonlySet<string>;
}

interface Now extends OptionGround {
  readonly client: QueryClient;
}

interface Taken {
  readonly list: string;
  readonly at: number;
  stored?: StoredNode;
}

interface Hands {
  readonly edits: OptionEdits;
  readonly settle: () => void;
  readonly stop: () => void;
}

const END = Number.MAX_SAFE_INTEGER;

const NODE_CHANGED = "NODE_CHANGED";

function wordsOfAsk(option: NonNullable<IssueAskRow["options"]>[number]): OptionWords {
  const { description, id, label } = option;
  return {
    key: id === undefined || id === "" ? crypto.randomUUID() : id,
    label,
    ...(description === undefined || description === "" ? {} : { description }),
    ...(id === undefined || id === "" ? {} : { id }),
  };
}

function revisionIn(answer: unknown): string | undefined {
  if (typeof answer !== "object" || answer === null) return undefined;
  const revision: unknown = Reflect.get(answer, "words_revision");
  return typeof revision === "string" ? revision : undefined;
}

function without<Each>(list: readonly Each[], at: number): readonly Each[] {
  return list.filter((_, index) => index !== at);
}

function withAt<Each>(list: readonly Each[], at: number, each: Each): readonly Each[] {
  const place = Math.max(0, Math.min(at, list.length));
  return [...list.slice(0, place), each, ...list.slice(place)];
}

function optionHands(
  store: OptionStore,
  now: RefObject<Now>,
  hide: (rows: readonly string[], hidden: boolean) => void
): Hands {
  const pauses = new Map<string, number>();
  const sending = new Set<string>();
  const again = new Set<string>();
  const tries = new Map<string, number>();
  const taken = new Map<string, Taken>();
  const sentWithCreate = new Map<string, readonly OptionWords[]>();
  const answered = new Map<string, string>();
  let leaving: number | undefined;
  let loaded = false;

  const page = () => now.current.cut.page.current;
  const lineOf = (key: string): Line | undefined =>
    now.current.lines.store.snapshot().lines.find((line) => line.key === key);
  const asks = () =>
    now.current.client.getQueryData<IssueAskRow[]>(issueAsksQuery(now.current.issueKey).queryKey);
  const askOf = (id: string) => asks()?.find((ask) => ask.id === id);
  const rowOfAsk = (id: string) => now.current.treeNow.current.rows.get(rowIdOf("ask", id));
  const lineOfAsk = (id: string) =>
    now.current.lines.store
      .snapshot()
      .lines.find(
        (line) => line.kind === "question" && line.stored?.kind === "ask" && line.stored.id === id
      );
  const baseOf = (list: string): readonly OptionWords[] =>
    isLineKey(list) ? [] : (askOf(list)?.options ?? []).map(wordsOfAsk);
  const revisionNow = (list: string): string | undefined => {
    if (isLineKey(list)) return undefined;
    const read = rowOfAsk(list)?.node.words_revision ?? lineOfAsk(list)?.stored?.revision;
    const given = answered.get(list);
    return read === undefined || (given !== undefined && Number(given) > Number(read))
      ? given
      : read;
  };
  const draftOf = (list: string): OptionDraft | undefined => store.snapshot().drafts.get(list);
  const optionsOf = (list: string): readonly OptionWords[] =>
    draftOf(list)?.options ?? baseOf(list);
  const isOpen = (list: string) => store.snapshot().open?.list === list;

  const questionOf = (list: string): string | undefined => {
    const items = page()?.items ?? [];
    const drawn = (id: string) => items.some((item) => item.id === id);
    if (isLineKey(list)) return drawn(list) ? list : undefined;
    const row = rowIdOf("ask", list);
    if (drawn(row)) return row;
    const line = lineOfAsk(list);
    return line !== undefined && drawn(line.key) ? line.key : undefined;
  };

  const listOf = (question: string): string | undefined => {
    if (isLineKey(question)) {
      const line = lineOf(question);
      if (line?.kind !== "question") return undefined;
      return line.stored?.kind === "ask" ? line.stored.id : line.key;
    }
    const row = now.current.treeNow.current.rows.get(question);
    return row?.kind === "question" && row.node.kind === "ask" ? row.node.id : undefined;
  };

  const mayEdit = (list: string): boolean => {
    if (isLineKey(list)) return lineOf(list)?.kind === "question";
    if (askOf(list)?.kind === "approval") return false;
    const row = rowOfAsk(list);
    if (row !== undefined) return isOpenQuestion(row) && page()?.mayEdit(row) === true;
    return lineOfAsk(list) !== undefined;
  };

  const focusRow = (id: string) =>
    document
      .querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`)
      ?.focus({ preventScroll: true });

  const begin = (list: string): OptionDraft => {
    const options = baseOf(list);
    const revision = revisionNow(list);
    return { at: 0, options, over: options, ...(revision === undefined ? {} : { revision }) };
  };

  const write = (
    list: string,
    at: number,
    options: readonly OptionWords[],
    more: Partial<OptionDraft> = {}
  ) =>
    store.change(list, (draft) => {
      const { failed: _failed, ...base } = draft ?? begin(list);
      const revision = base.revision ?? revisionNow(list);
      return { ...base, ...(revision === undefined ? {} : { revision }), at, options, ...more };
    });

  const stopPause = (list: string) => {
    window.clearTimeout(pauses.get(list));
    pauses.delete(list);
  };

  const pause = (list: string) => {
    stopPause(list);
    pauses.set(
      list,
      window.setTimeout(() => {
        pauses.delete(list);
        save(list);
      }, POST_PAUSE_MS)
    );
  };

  const waits = (draft: OptionDraft): boolean => {
    if (draft.waitsFor === undefined) return false;
    const line = lineOf(draft.waitsFor);
    return line !== undefined && line.stored === undefined;
  };

  const dropOf = (stored: StoredNode, fromLine: boolean): OptionDrop => {
    const row = now.current.treeNow.current.rows.get(rowIdOf("comment", stored.id));
    const read = row === undefined ? undefined : revisionOf(row);
    const revision = fromLine ? (stored.revision ?? read) : (read ?? stored.revision);
    return { id: stored.id, ...(revision === undefined ? {} : { revision }) };
  };

  const dropPosts = (drops: readonly OptionDrop[]) => {
    const { readAgain, reader } = now.current;
    for (const { id, revision } of drops) {
      const row = rowIdOf("comment", id);
      const standing = now.current.treeNow.current.rows.get(row);
      const read = standing === undefined ? undefined : revisionOf(standing);
      if (revision !== undefined && read !== undefined && Number(read) > Number(revision)) {
        hide([row], false);
        page()?.acts.say(row, TREE_WORDS.notes.changed);
        continue;
      }
      const send = (tried: number) =>
        api
          .send(deleteCommentRequest(id, revision), { key: crypto.randomUUID(), login: reader })
          .then(
            () => readAgain(),
            (error: unknown) => {
              if (landedBefore(error)) {
                readAgain();
                return;
              }
              if (!refusedOutright(error)) {
                const wait = RETRY_MS[Math.min(tried, RETRY_MS.length - 1)];
                window.setTimeout(() => void send(tried + 1), wait);
                return;
              }
              hide([row], false);
              page()?.acts.say(
                row,
                nodeChangedOf(error) === undefined
                  ? refusalWords(error, TREE_WORDS.notes.refused)
                  : TREE_WORDS.notes.changed
              );
              readAgain();
            }
          );
      void send(0);
    }
  };

  const landed = (
    list: string,
    sent: readonly OptionWords[],
    wrote: boolean,
    revision?: string
  ) => {
    const { client, issueKey } = now.current;
    if (revision !== undefined) {
      answered.set(list, revision);
      patchRead(
        client,
        issueKey,
        new Map([[`dispatch://ask/${list}`, (node) => ({ ...node, words_revision: revision })]])
      );
    }
    if (wrote) {
      client.setQueryData<IssueAskRow[]>(issueAsksQuery(issueKey).queryKey, (held) =>
        held?.map((ask) =>
          ask.id === list ? { ...ask, options: sent.map((each) => ({ ...each })) } : ask
        )
      );
    }
    const drops = draftOf(list)?.drops ?? [];
    if (drops.length > 0)
      hide(
        drops.map(({ id }) => rowIdOf("comment", id)),
        true
      );
    store.change(list, (draft) => {
      if (draft === undefined) return undefined;
      const { drops: _drops, failed: _failed, ...rest } = draft;
      const same = sameOptions(sentOptions(draft.options), sent) && draft.waitsFor === undefined;
      if (same && !isOpen(list)) return undefined;
      return { ...rest, over: sent, ...(revision === undefined ? {} : { revision }) };
    });
    dropPosts(drops);
  };

  const refused = (list: string, error: unknown) => {
    if (!refusedOutright(error) && !landedBefore(error)) {
      const tried = tries.get(list) ?? 0;
      tries.set(list, tried + 1);
      store.change(list, (draft) => draft && { ...draft, failed: TREE_WORDS.notes.unsaved });
      window.setTimeout(() => send(list), RETRY_MS[Math.min(tried, RETRY_MS.length - 1)]);
      return;
    }
    tries.delete(list);
    if (landedBefore(error)) {
      now.current.readAgain();
      return;
    }
    const changed = error instanceof ApiError && error.code === NODE_CHANGED;
    store.change(list, (draft) => {
      if (draft === undefined) return undefined;
      const { revision: _revision, ...rest } = draft;
      const failed = changed
        ? TREE_WORDS.notes.changed
        : refusalWords(error, TREE_WORDS.notes.refused);
      return changed ? { ...rest, failed } : { ...draft, failed };
    });
    if (changed) now.current.readAgain();
  };

  const send = (list: string) => {
    const draft = draftOf(list);
    if (draft === undefined || isLineKey(list) || waits(draft)) return;
    if (sending.has(list)) {
      again.add(list);
      return;
    }
    const options = sentOptions(draft.options);
    if (sameOptions(options, draft.over)) {
      landed(list, options, false);
      return;
    }
    const revision = draft.revision ?? revisionNow(list);
    if (revision === undefined) return;
    const request = rewordOptionsRequest(list, options, revision);
    sending.add(list);
    void api
      .send(request, { key: crypto.randomUUID(), login: now.current.reader })
      .then(
        (answer: unknown) => {
          tries.delete(list);
          landed(list, options, true, revisionIn(answer));
        },
        (error: unknown) => refused(list, error)
      )
      .finally(() => {
        sending.delete(list);
        if (again.delete(list)) save(list);
      });
  };

  const save = (list: string) => {
    stopPause(list);
    const draft = draftOf(list);
    if (draft === undefined || draft.failed !== undefined) return;
    send(list);
  };

  const openAt = (list: string, at: number, caret: number) => {
    window.clearTimeout(leaving);
    store.open({ at, caret, list });
  };

  const close = (list: string) => {
    if (isOpen(list)) store.open(null);
    save(list);
  };

  const toQuestion = (list: string) => {
    const question = questionOf(list);
    const at = page();
    if (question === undefined || at === undefined) {
      close(list);
      return;
    }
    const row = isLineKey(question) ? undefined : now.current.treeNow.current.rows.get(question);
    flushSync(() => {
      if (row !== undefined && at.mayEdit(row)) at.startEdit(row);
      else if (row === undefined) {
        now.current.lines.reopen(question);
        at.select(question);
      } else focusRow(question);
      store.open(null);
    });
    save(list);
  };

  const below = (list: string) => {
    const question = questionOf(list);
    const items = page()?.items ?? [];
    const at = items.findIndex((item) => item.id === question);
    const next = items[at + 1]?.id ?? question;
    if (next !== undefined) focusRow(next);
    close(list);
  };

  const toLine = (list: string, at: number, back?: true): boolean => {
    const option = optionsOf(list)[at];
    const question = questionOf(list);
    const ground = page();
    if (option === undefined || option.description !== undefined || question === undefined) {
      return false;
    }
    if (ground === undefined) return false;
    const parent = ground.items.find((item) => item.id === question)?.parent ?? null;
    if (!ground.kindsAt(parent).includes("post")) return false;
    const line: Line = { after: question, key: newLineKey(), kind: "post", parent, text: "" };
    const { lines } = now.current;
    taken.set(line.key, { at, list });
    flushSync(() => {
      write(list, Math.max(0, at - 1), without(optionsOf(list), at), {
        ...(isLineKey(list) ? {} : { waitsFor: line.key }),
      });
      lines.write(line, option.label);
      if (back === undefined) {
        lines.reopen(line.key);
        ground.select(line.key);
      } else lines.leave(line.key);
      store.open(null);
    });
    if (back === undefined) {
      const box = document.querySelector(
        `[${ROW_ATTRIBUTE}="${CSS.escape(line.key)}"] textarea:not([data-tree-negative])`
      );
      if (box instanceof HTMLTextAreaElement) {
        box.focus({ preventScroll: true });
        box.setSelectionRange(0, 0);
      }
      ground.acts.remember({
        addresses: [],
        back: () => fromLine(line.key),
        kind: "text",
        rows: [question],
      });
    }
    return true;
  };

  const fromLine = (key: string): boolean => {
    const was = taken.get(key);
    if (was === undefined) return false;
    const opened = was.stored === undefined ? undefined : rowLineKey(storedRowId(was.stored));
    const line = lineOf(key) ?? (opened === undefined ? undefined : lineOf(opened));
    if (line !== undefined && line.stored === undefined && line.create !== undefined) return false;
    if (line?.clashed !== undefined) return false;
    const stored = line?.stored ?? was.stored;
    if (stored !== undefined && stored.kind !== "comment") return false;
    const row =
      stored === undefined
        ? undefined
        : now.current.treeNow.current.rows.get(rowIdOf("comment", stored.id));
    const label = line?.text ?? row?.text;
    if (label === undefined) return false;
    if (row !== undefined && page()?.mayDelete(row) !== true) return false;
    const { list } = was;
    const drops = draftOf(list)?.drops ?? [];
    const back = { key: crypto.randomUUID(), label: label.trim() };
    write(list, was.at, withAt(optionsOf(list), was.at, back), {
      drops: stored === undefined ? drops : [...drops, dropOf(stored, line?.text !== undefined)],
      waitsFor: undefined,
    });
    taken.delete(key);
    if (line !== undefined) now.current.lines.remove(line.key);
    save(list);
    return true;
  };

  const targetOf = (key: string): string | undefined => {
    const line = lineOf(key);
    const ground = page();
    if (line === undefined || ground === undefined || line.kind !== "post") return undefined;
    if ((line.negative ?? "").trim() !== "") return undefined;
    if (line.clashed !== undefined) return undefined;
    if (line.create !== undefined && line.stored === undefined) return undefined;
    if (line.stored !== undefined && line.stored.kind !== "comment") return undefined;
    const drawn = rowOfLineKey(key) ?? key;
    const item = ground.items.find((each) => each.id === drawn);
    if (item === undefined || ground.items.some((each) => each.parent === drawn)) return undefined;
    if (line.stored !== undefined) {
      const row = now.current.treeNow.current.rows.get(rowIdOf("comment", line.stored.id));
      if (row === undefined || !ground.mayDelete(row)) return undefined;
    }
    const beside = ground.items.filter((each) => each.parent === item.parent);
    const above = beside[beside.findIndex((each) => each.id === drawn) - 1];
    const list = above === undefined ? undefined : listOf(above.id);
    return list !== undefined && mayEdit(list) ? list : undefined;
  };

  const make = (key: string, words?: string): boolean => {
    const list = targetOf(key);
    const line = lineOf(key);
    const question = list === undefined ? undefined : questionOf(list);
    if (list === undefined || line === undefined || question === undefined) return false;
    const label = (words ?? line.text).trim();
    const options = optionsOf(list);
    const drops = line.stored === undefined ? [] : [dropOf(line.stored, true)];
    const lifted = drops[0]?.id;
    flushSync(() => {
      write(list, options.length, [...options, { key: crypto.randomUUID(), label }], {
        ...(drops.length === 0 ? {} : { drops: [...(draftOf(list)?.drops ?? []), ...drops] }),
      });
      now.current.lines.remove(key);
      openAt(list, options.length, label.length);
    });
    pause(list);
    page()?.acts.remember({
      addresses: [],
      back: () => unmake(list, label, lifted),
      kind: "text",
      rows: [question],
    });
    return true;
  };

  const unmake = (list: string, label: string, dropped: string | undefined): boolean => {
    const options = optionsOf(list);
    const at = options.map((option) => option.label.trim()).lastIndexOf(label);
    if (at === -1) return false;
    const drops = draftOf(list)?.drops ?? [];
    if (dropped !== undefined && drops.some(({ id }) => id === dropped)) {
      write(list, Math.max(0, at - 1), without(options, at), {
        drops: drops.filter(({ id }) => id !== dropped),
      });
      save(list);
      return true;
    }
    return toLine(list, at, true);
  };

  const reachedFrom = (question: string): string | undefined => {
    const list = listOf(question);
    if (list === undefined || !mayEdit(list) || optionsOf(list).length === 0) return undefined;
    return list;
  };

  const edits: OptionEdits = {
    blur: (list) => {
      window.clearTimeout(leaving);
      leaving = window.setTimeout(() => {
        const active = document.activeElement;
        const field = active?.closest("[data-tree-option-field]");
        if (field?.closest("[data-tree-options]")?.getAttribute("data-tree-options") === list) {
          return;
        }
        close(list);
      }, 0);
    },
    into: (question) => {
      const list = reachedFrom(question);
      if (list === undefined) return false;
      flushSync(() => openAt(list, 0, END));
      return true;
    },
    keyDown: (list, at, event) => {
      if (event.defaultPrevented || event.nativeEvent.isComposing) return;
      if (event.ctrlKey || event.metaKey || event.altKey) return;
      const box = event.currentTarget;
      const { selectionEnd: end, selectionStart: start, value } = box;
      const options = optionsOf(list);
      const held = () => event.preventDefault();
      switch (event.key) {
        case "ArrowUp":
          if (event.shiftKey || value.slice(0, start).includes("\n")) return;
          held();
          if (at > 0) openAt(list, at - 1, END);
          else toQuestion(list);
          return;
        case "ArrowDown":
          if (event.shiftKey || value.slice(end).includes("\n")) return;
          held();
          if (at < options.length - 1) openAt(list, at + 1, END);
          else below(list);
          return;
        case "Enter": {
          held();
          const option = options[at];
          if (event.shiftKey || option === undefined || value.trim() === "") return;
          const next = [
            ...options.slice(0, at),
            { ...option, label: value.slice(0, start) },
            { key: crypto.randomUUID(), label: value.slice(end) },
            ...options.slice(at + 1),
          ];
          flushSync(() => {
            write(list, at + 1, next);
            openAt(list, at + 1, 0);
          });
          pause(list);
          return;
        }
        case "Backspace":
          if (event.shiftKey || start !== 0 || end !== 0) return;
          if (value.trim() !== "") {
            held();
            toLine(list, at);
            return;
          }
          held();
          if (at > 0) {
            flushSync(() => {
              write(list, at - 1, without(options, at));
              openAt(list, at - 1, END);
            });
            pause(list);
            return;
          }
          write(list, 0, without(options, at));
          toQuestion(list);
          return;
        case "Escape": {
          held();
          const question = questionOf(list);
          if (question !== undefined) focusRow(question);
          close(list);
          return;
        }
        case "Tab":
          held();
          return;
        default:
      }
    },
    made: (key, stored) => {
      if (stored.kind === "ask" && draftOf(key) !== undefined) {
        const sent = sentWithCreate.get(key) ?? [];
        sentWithCreate.delete(key);
        store.rename(key, stored.id, (draft) => ({
          ...draft,
          over: sent,
          ...(stored.revision === undefined ? {} : { revision: stored.revision }),
        }));
        if (!isOpen(stored.id)) save(stored.id);
      }
      const was = taken.get(key);
      if (was === undefined) return false;
      was.stored = stored;
      return true;
    },
    make,
    mayEdit,
    reaches: (question) => reachedFrom(question) !== undefined,
    press: (target) => {
      const option = target.closest("[data-tree-option]");
      const list = option?.closest("[data-tree-options]")?.getAttribute("data-tree-options");
      if (option == null || list == null) return;
      const at = Number(option.getAttribute("data-tree-option"));
      if (mayEdit(list) || draftOf(list)?.failed !== undefined) openAt(list, at, END);
    },
    sentWith: (key) => {
      const draft = draftOf(key);
      const sent = draft === undefined ? [] : sentOptions(draft.options);
      if (sent.length === 0) return undefined;
      sentWithCreate.set(key, sent);
      return sent.map((option) => option.label);
    },
    store,
    takes: (key) => targetOf(key) !== undefined,
    type: (list, at, text) => {
      const options = optionsOf(list);
      const option = options[at];
      if (option === undefined) return;
      write(list, at, [
        ...options.slice(0, at),
        { ...option, label: text },
        ...options.slice(at + 1),
      ]);
      pause(list);
    },
  };

  return {
    edits,
    settle: () => {
      for (const [list, draft] of store.snapshot().drafts) {
        if (isLineKey(list)) {
          const line = lineOf(list);
          if (line?.stored?.kind === "ask") edits.made(list, line.stored);
          continue;
        }
        if (draft.waitsFor !== undefined && !waits(draft)) {
          store.change(list, (held) => held && { ...held, waitsFor: undefined });
          if (!isOpen(list)) save(list);
          continue;
        }
        if (!loaded && !isOpen(list) && draft.waitsFor === undefined) save(list);
      }
      loaded = true;
    },
    stop: () => {
      for (const list of [...pauses.keys()]) save(list);
    },
  };
}

export function useOptionEdits(ground: OptionGround): OptionEditing {
  const client = useQueryClient();
  const now = useRef<Now>({ ...ground, client });
  now.current = { ...ground, client };
  const [store] = useState(() =>
    optionStore(`${keptLinesEntry(ground.reader, ground.issueKey)}:options`)
  );
  const [deleted, setDeleted] = useState<ReadonlySet<string>>(() => new Set());
  const made = useRef<Hands | null>(null);
  made.current ??= optionHands(store, now, (rows, hidden) =>
    setDeleted((before) => {
      const after = new Set(before);
      for (const row of rows) {
        if (hidden) after.add(row);
        else after.delete(row);
      }
      return after;
    })
  );
  const hands = made.current;
  const shown = useSyncExternalStore(store.subscribe, store.snapshot, store.snapshot);
  useEffect(() => {
    if (ground.lines.lines !== undefined) hands.settle();
  }, [ground.lines.lines, hands]);
  useEffect(() => () => hands.stop(), [hands]);
  const gone = useMemo(() => {
    const drops = [...shown.drafts.values()].flatMap((draft) => draft.drops ?? []);
    return new Set([...deleted, ...drops.map(({ id }) => rowIdOf("comment", id))]);
  }, [deleted, shown.drafts]);
  return useMemo(() => ({ edits: hands.edits, gone }), [gone, hands]);
}
