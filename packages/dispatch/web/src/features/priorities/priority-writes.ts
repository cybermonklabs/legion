import { JSON_REQUEST_MAX_BYTES } from "@legion/contracts/dispatch-api-constants";
import { utf8Bytes } from "@legion/contracts/dispatch-text-rules";
import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ApiError, api, priorityPatchRequest } from "../../api/client";
import { prioritiesQuery } from "../../api/queries";
import type { CreatePriorityInput, PatchPriorityInput } from "../../api/types";
import { useIsHuman } from "../../hooks/useIsHuman";
import { isConflict } from "../writes/conflicts";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { EVERY_WRITE } from "../writes/write-groups";
import {
  defineWriteKind,
  ofKind,
  useWriteSelection,
  useWrites,
  type Write,
} from "../writes/write-store";
import { NOTHING_KEPT, type WriteAnswer } from "./field-arrival";

export interface PriorityPatch {
  readonly id: string;
  readonly input: PatchPriorityInput;
  readonly label: string;
}

const EDITED_TEXTS = ["description", "title"] as const;

export type EditedText = (typeof EDITED_TEXTS)[number];

export interface ChainedWrite {
  readonly press: number;
  readonly text: string;
  readonly over: string;
  readonly landed: number | undefined;
}

export type TextChain = readonly ChainedWrite[];

const NO_WRITES: TextChain = [];

export function aheadOf(chain: TextChain | undefined, from: string, drawn: number): TextChain {
  if (chain === undefined) return NO_WRITES;
  let read = 0;
  chain.forEach((write, at) => {
    if (write.landed !== undefined && write.landed < drawn) read = at + 1;
  });
  const left = chain.slice(read);
  return left.some((write) => write.over === from || write.text === from) ? left : NO_WRITES;
}

export function expectedText(chain: TextChain, from: string): string {
  return chain.at(-1)?.text ?? from;
}

export function pressedText(
  chain: TextChain,
  press: number,
  text: string,
  over: string
): TextChain {
  return [...chain, { landed: undefined, over, press, text }];
}

export function settledText(chain: TextChain, press: number, landed?: number): TextChain {
  if (landed === undefined) return chain.filter((write) => write.press !== press);
  return chain.map((write) => (write.press === press ? { ...write, landed } : write));
}

export interface PriorityTextWrite {
  readonly id: string;
  readonly attribute: EditedText;
  readonly text: string;
  readonly expected: string;
  readonly also?: readonly string[];
  readonly made?: {
    readonly on: string;
    readonly at: number;
  };
}

const keptTextWrite = shape.record({
  also: shape.optional(shape.array(shape.string)),
  attribute: shape.oneOf(...EDITED_TEXTS),
  expected: shape.string,
  id: shape.string,
  made: shape.optional(shape.record({ at: shape.number, on: shape.string })),
  text: shape.string,
}) satisfies Shape<PriorityTextWrite>;

function textRequest(write: PriorityTextWrite) {
  const over = write.also === undefined ? write.expected : [write.expected, ...write.also];
  return priorityPatchRequest(
    write.id,
    write.attribute === "title"
      ? { expected: { title: over }, title: write.text }
      : { description: write.text, expected: { description: over } }
  );
}

/**
 * The texts besides `write.expected` a write of the field may go over (`PriorityTextWrite.also`):
 * among `own`, the field's own texts the server may hold as its turn comes - its start, the texts
 * of its chain, and its writes whose end is unknown (`unknownTexts`) - each once, in that order,
 * while the write's body stays within `JSON_REQUEST_MAX_BYTES`; a text past that is left out. The
 * body holds the text written and the one it goes over already, so where the texts are about a
 * quarter of that size it names one more of them, and where they are a third of it, none. A text
 * left out may be the one the server holds, which then refuses the write as it refuses a write
 * naming one text, where a body past the bound would be refused `413 REQUEST_TOO_LARGE` every
 * time, since a Retry sends the same body again. Absent where the field has no such text. Empty
 * where the body holds none of them: the write still names its one text as a list
 * (`textRequest`), as every write with texts of its own to go over does.
 */
function ownTexts(
  write: Omit<PriorityTextWrite, "also">,
  own: readonly string[]
): readonly string[] | undefined {
  const texts = [...new Set(own)].filter((text) => text !== write.expected);
  if (texts.length === 0) return undefined;
  let bytes = utf8Bytes(JSON.stringify(textRequest(write).body)) + 2;
  const also: string[] = [];
  for (const text of texts) {
    const more = utf8Bytes(JSON.stringify(text)) + 1;
    if (bytes + more > JSON_REQUEST_MAX_BYTES) continue;
    bytes += more;
    also.push(text);
  }
  return also;
}

function unknownTexts(rows: readonly Write[], { attribute, id }: KeptAt): readonly string[] {
  const texts: string[] = [];
  for (const row of rows) {
    const write = ofKind(row, priorityTextWrite);
    if (write === undefined || write.status === "made") continue;
    if (write.status === "refused" && !endedWithoutVerdict(write.refusal)) continue;
    if (write.detail.id === id && write.detail.attribute === attribute)
      texts.push(write.detail.text);
  }
  return texts;
}

export function textWriteLabel(attribute: EditedText, title: string, text: string): string {
  return attribute === "title"
    ? `Rename the priority “${title}” to “${text}”`
    : `Description of the priority “${title}”`;
}

const CHANGED_MEANWHILE = new ApiError(409, {
  code: "PRIORITY_CHANGED",
  error: "Another person changed this text while you wrote.",
});

interface TextPress {
  readonly write: PriorityTextWrite;
  readonly label: string;
  readonly press: number;
}

const NOT_LANDED = Promise.resolve<WriteAnswer>("refused");

interface MountedPage {
  readonly client: QueryClient;
  readonly takes: (write: Write<PriorityTextWrite>) => boolean;
}

const mountedPages = new Set<MountedPage>();

export const priorityTextWrite = defineWriteKind<PriorityTextWrite>({
  claims: (client, write) =>
    [...mountedPages].some((page) => page.client === client && page.takes(write)),
  draft: (write) => write.detail.text,
  kept: keptTextWrite,
  name: "priority-text",
  outdates: ({ detail: carrier }, { detail: earlier }) =>
    carrier.made !== undefined &&
    earlier.made !== undefined &&
    earlier.made.at < carrier.made.at &&
    carrier.id === earlier.id &&
    carrier.attribute === earlier.attribute &&
    (carrier.made.on === earlier.text || carrier.text === earlier.text),
  supersedes: (refused, unsent) =>
    refused.detail.id === unsent.detail.id &&
    refused.detail.attribute === unsent.detail.attribute &&
    refused.detail.text === unsent.detail.text,
});

export const newPriorityWrite = defineWriteKind<string>({
  draft: (write) => write.detail,
  kept: shape.string,
  name: "priority-new",
});

export interface KeptAt {
  readonly id: string;
  readonly attribute: EditedText;
}

type ClaimMarks = ReadonlyMap<number, number | null>;

const NOTHING_CLAIMED: ClaimMarks = new Map();

type RefusedTextWrite = Extract<Write<PriorityTextWrite>, { readonly status: "refused" }>;

function textConflicts(rows: readonly Write[]): readonly RefusedTextWrite[] {
  const conflicts: RefusedTextWrite[] = [];
  for (const row of rows) {
    const write = ofKind(row, priorityTextWrite);
    if (write?.status === "refused" && isConflict(write.refusal)) conflicts.push(write);
  }
  return conflicts;
}

function newestStamp(rows: readonly Write[]): number {
  let newest = 0;
  for (const row of rows) {
    const at = ofKind(row, priorityTextWrite)?.detail.made?.at;
    if (at !== undefined && at > newest) newest = at;
  }
  return newest;
}

function heldHere(write: RefusedTextWrite, claimMarks: ClaimMarks): boolean {
  return write.claimed && claimMarks.has(write.id);
}

function heldAt(
  conflicts: readonly RefusedTextWrite[],
  claimMarks: ClaimMarks,
  { attribute, id }: KeptAt
): readonly RefusedTextWrite[] {
  const held: RefusedTextWrite[] = [];
  for (let at = conflicts.length - 1; at >= 0; at -= 1) {
    const write = conflicts[at];
    if (write === undefined || !heldHere(write, claimMarks)) continue;
    if (write.detail.id === id && write.detail.attribute === attribute) held.push(write);
  }
  return held;
}

function offeredOf(
  holding: readonly RefusedTextWrite[],
  claimMarks: ClaimMarks
): readonly RefusedTextWrite[] {
  const waiting = new Set(
    holding.filter((write) => claimMarks.get(write.id) !== null).map((write) => write.detail.text)
  );
  return holding.filter((write) => !waiting.has(write.detail.text));
}

function textKey(attribute: EditedText, id: string): string {
  return `${attribute}:${id}`;
}

interface TextWrites {
  readonly chains: Map<string, TextChain>;
  readonly presses: WeakMap<NonNullable<PriorityTextWrite["made"]>, number>;
  made: number;
  stamp: number;
}

const textWrites = new WeakMap<QueryClient, TextWrites>();

function textWritesOf(client: QueryClient): TextWrites {
  let known = textWrites.get(client);
  if (known === undefined) {
    known = { chains: new Map(), made: 0, presses: new WeakMap(), stamp: 0 };
    textWrites.set(client, known);
  }
  return known;
}

function chosenAgain(own: TextWrites, refused: PriorityTextWrite): boolean {
  const press = refused.made === undefined ? undefined : own.presses.get(refused.made);
  if (press === undefined) return false;
  const chain = own.chains.get(textKey(refused.attribute, refused.id)) ?? NO_WRITES;
  return chain.some((write) => write.press > press && write.text === refused.text);
}

const NO_PRIORITIES: readonly string[] = [];

export function usePriorityWrites(
  shown: readonly string[] = NO_PRIORITIES,
  texts: readonly EditedText[] = EDITED_TEXTS
) {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const canWrite = useIsHuman();
  const own = textWritesOf(queryClient);
  const marks = useRef(0);
  const [claimMarks, setClaimMarks] = useState(NOTHING_CLAIMED);
  const claimedIds = useRef(new Set<number>());
  const gone = useRef(false);
  const conflicts = useWriteSelection("priority-text-conflicts", [EVERY_WRITE], textConflicts);
  const read = useQuery({ ...prioritiesQuery(), enabled: false });
  const stored = read.data?.priorities;
  const reads = queryClient.getQueryState(prioritiesQuery().queryKey)?.dataUpdateCount ?? 0;
  const drawn = useRef({ data: read.data, reads });
  useEffect(() => {
    drawn.current = { data: read.data, reads };
  }, [read.data, reads]);
  const refresh = useCallback(
    () => queryClient.invalidateQueries({ queryKey: ["priorities"] }),
    [queryClient]
  );
  const add = useKeyedWrite({
    detail: (input: CreatePriorityInput) => input.title,
    kind: newPriorityWrite,
    label: (input) => `New priority “${input.title}”`,
    method: "POST",
    write: (input, bounds) => api.createPriority(input, bounds),
    onSettled: () => void refresh(),
  });
  const patch = useKeyedWrite({
    label: (patch_: PriorityPatch) => patch_.label,
    target: (patch_) => `priority:${patch_.id}`,
    request: (patch_) => priorityPatchRequest(patch_.id, patch_.input),
    onSettled: () => void refresh(),
  });
  const text = useKeyedWrite({
    detail: (press: TextPress) => press.write,
    kind: priorityTextWrite,
    label: (press) => press.label,
    target: (press) => `priority:${press.write.id}`,
    request: ({ write }) => textRequest(write),
    onSettled: (_data, error, press) => {
      const key = textKey(press.write.attribute, press.write.id);
      const chain = own.chains.get(key);
      const landed = error === null;
      if (chain !== undefined) {
        const now = queryClient.getQueryState(prioritiesQuery().queryKey);
        const past =
          now === undefined ? 0 : now.dataUpdateCount + (now.fetchStatus === "idle" ? 0 : 1);
        own.chains.set(key, settledText(chain, press.press, landed ? past : undefined));
      }
      if (isConflict(error)) return;
      if (endedWithoutVerdict(error)) return;
      const refreshed = refresh();
      if (!landed) return;
      void refreshed.then(() => {
        const now = queryClient.getQueryState(prioritiesQuery().queryKey);
        if (now !== undefined && now.data === drawn.current.data) {
          drawn.current = { data: now.data, reads: now.dataUpdateCount };
        }
      });
    },
  });
  const takeWrites = useCallback((ids: readonly number[], settled: Promise<void>) => {
    marks.current += 1;
    const mark = marks.current;
    for (const id of ids) claimedIds.current.add(id);
    setClaimMarks((current) => {
      const next = new Map(current);
      for (const id of ids) next.set(id, mark);
      return next;
    });
    const answered = () =>
      setClaimMarks((current) => {
        const mine = ids.filter((id) => current.get(id) === mark);
        if (mine.length === 0) return current;
        const next = new Map(current);
        for (const id of mine) next.set(id, null);
        return next;
      });
    void settled.then(answered, answered);
  }, []);
  const letGo = useCallback(
    (ids: readonly number[]) => {
      if (ids.length === 0) return;
      for (const id of ids) {
        writes.settle(id);
        claimedIds.current.delete(id);
      }
      setClaimMarks((current) => {
        const next = new Map(current);
        for (const id of ids) next.delete(id);
        return next;
      });
    },
    [writes]
  );
  const holdText = useCallback(
    (
      write: PriorityTextWrite,
      label: string,
      holding: readonly RefusedTextWrite[],
      settled?: Promise<void>
    ) => {
      const same = holding.filter((one) => one.detail.text === write.text).map((one) => one.id);
      if (gone.current) {
        for (const id of same) writes.supersede(id);
      } else {
        letGo(same);
      }
      const heldId = writes.claimUnsent({
        detail: write,
        kind: priorityTextWrite,
        label,
        refusal: CHANGED_MEANWHILE,
        request: textRequest(write),
        target: `priority:${write.id}`,
      });
      if (gone.current) {
        writes.unclaim(heldId);
        return;
      }
      if (settled !== undefined) {
        takeWrites([heldId], settled);
        return;
      }
      claimedIds.current.add(heldId);
      setClaimMarks((current) => new Map(current).set(heldId, null));
    },
    [letGo, takeWrites, writes]
  );
  useEffect(() => {
    if (shown.length === 0) return;
    const page: MountedPage = {
      client: queryClient,
      takes: (write) => {
        if (!shown.includes(write.detail.id) || !texts.includes(write.detail.attribute))
          return false;
        if (chosenAgain(own, write.detail)) queueMicrotask(() => writes.settle(write.id));
        else takeWrites([write.id], refresh());
        return true;
      },
    };
    mountedPages.add(page);
    return () => {
      mountedPages.delete(page);
    };
  }, [own, queryClient, refresh, shown, takeWrites, texts, writes]);
  useEffect(() => {
    const claimed: number[] = [];
    for (const write of conflicts) {
      const { attribute, id } = write.detail;
      if (!shown.includes(id) || !texts.includes(attribute) || !writes.claim(write.id)) continue;
      if (chosenAgain(own, write.detail)) writes.settle(write.id);
      else claimed.push(write.id);
    }
    if (claimed.length > 0) takeWrites(claimed, refresh());
  }, [conflicts, own, refresh, shown, takeWrites, texts, writes]);
  useEffect(() => {
    const held = claimedIds.current;
    gone.current = false;
    return () => {
      gone.current = true;
      for (const id of held) writes.unclaim(id);
      held.clear();
    };
  }, [writes]);
  useEffect(() => {
    if (!stored) return;
    const landed = conflicts.filter((write) => {
      if (!heldHere(write, claimMarks) || claimMarks.get(write.id) !== null) return false;
      const { attribute, id, text: written } = write.detail;
      return stored.find((row) => row.id === id)?.[attribute] === written;
    });
    letGo(landed.map((write) => write.id));
  }, [claimMarks, conflicts, letGo, stored]);
  const { mutateAsync } = text;
  const writeText = useCallback(
    (
      id: string,
      attribute: EditedText,
      written: string,
      from: string,
      on: string,
      label: string
    ): Promise<WriteAnswer> => {
      const key = textKey(attribute, id);
      const chain = aheadOf(own.chains.get(key), from, drawn.current.reads);
      const expected = expectedText(chain, from);
      if (written === expected) return NOT_LANDED;
      own.stamp = Math.max(Date.now(), own.stamp + 1, newestStamp(writes.rows()) + 1);
      const detail = { attribute, expected, id, made: { at: own.stamp, on }, text: written };
      const holding = heldAt(conflicts, claimMarks, { attribute, id });
      if (holding.some((write) => claimMarks.get(write.id) !== null)) {
        holdText(detail, label, holding, refresh());
        return NOT_LANDED;
      }
      const also = ownTexts(detail, [
        from,
        ...chain.map((write) => write.text),
        ...unknownTexts(writes.rows(), { attribute, id }),
      ]);
      own.made += 1;
      const press = own.made;
      own.presses.set(detail.made, press);
      own.chains.set(key, pressedText(chain, press, written, expected));
      const write = also === undefined ? detail : { ...detail, also };
      return mutateAsync({ label, press, write }).then(
        () => "landed",
        (error: unknown) => (endedWithoutVerdict(error) ? "unknown" : "refused")
      );
    },
    [claimMarks, conflicts, holdText, mutateAsync, own, refresh, writes]
  );
  const rename = useCallback(
    (id: string, title: string, from: string, on: string, label: string) =>
      title === "" ? NOT_LANDED : writeText(id, "title", title, from, on, label),
    [writeText]
  );
  const describe = useCallback(
    (id: string, description: string, from: string, on: string, label: string) =>
      writeText(id, "description", description, from, on, label),
    [writeText]
  );
  const kept = useCallback(
    (id: string, attribute: EditedText, held: string): readonly string[] => {
      if (claimMarks.size === 0) return NOTHING_KEPT;
      const offered = offeredOf(heldAt(conflicts, claimMarks, { attribute, id }), claimMarks);
      const texts = [...new Set(offered.map((write) => write.detail.text))].filter(
        (one) => one !== held
      );
      return texts.length === 0 ? NOTHING_KEPT : texts;
    },
    [claimMarks, conflicts]
  );
  const keptMadeOn = useCallback(
    (id: string, attribute: EditedText, text: string): string | undefined =>
      heldAt(conflicts, claimMarks, { attribute, id }).find((write) => write.detail.text === text)
        ?.detail.made?.on,
    [claimMarks, conflicts]
  );
  const keeping = useMemo((): readonly KeptAt[] => {
    const at = new Map<string, KeptAt>();
    for (const write of conflicts) {
      if (!heldHere(write, claimMarks)) continue;
      const { attribute, id } = write.detail;
      at.set(textKey(attribute, id), { attribute, id });
    }
    return [...at.values()];
  }, [claimMarks, conflicts]);
  const keep = useCallback(
    (id: string, attribute: EditedText, texts: readonly string[]) => {
      const holding = heldAt(conflicts, claimMarks, { attribute, id });
      const offered = offeredOf(holding, claimMarks);
      letGo(offered.filter((write) => !texts.includes(write.detail.text)).map((write) => write.id));
      const newest = new Map<string, number>();
      for (const write of holding) {
        if (!newest.has(write.detail.text)) newest.set(write.detail.text, write.id);
      }
      const row = stored?.find((one) => one.id === id);
      const over = row?.[attribute] ?? "";
      let floor = 0;
      for (let place = texts.length - 1; place >= 0; place -= 1) {
        const text = texts[place];
        if (text === undefined) continue;
        const carried = newest.get(text) ?? 0;
        if (carried > floor) {
          floor = carried;
          continue;
        }
        const label = textWriteLabel(attribute, row?.title ?? id, text);
        holdText({ attribute, expected: over, id, text }, label, holding);
        floor = Number.POSITIVE_INFINITY;
      }
    },
    [claimMarks, conflicts, holdText, letGo, stored]
  );
  return { add, canWrite, describe, keep, keeping, kept, keptMadeOn, patch, rename };
}
