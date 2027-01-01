import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { ApiError, api, type WriteRequest } from "../../api/client";
import { SendStoppedError } from "../writes/keyed-write";
import { assembleTree } from "./assemble";
import { keptLinesEntry } from "./kept-lines";
import { IDS, KEY, nodeId, treeNode } from "./tree-fixtures";
import {
  forgetTreeLineStores,
  type LinesPage,
  resetTreeLineStores,
  treeLineStore,
} from "./tree-line-store";
import {
  type Line,
  type LineKind,
  rowLine,
  type StoredNode,
  storedRowId,
  unsaved,
} from "./tree-lines";

const STORED = {
  check: "check",
  post: "comment",
  question: "ask",
  requirement: "requirement",
} as const satisfies Record<LineKind, StoredNode["kind"]>;
const KINDS = Object.keys(STORED) as LineKind[];
const FIRST_ROW = nodeId(0);

const IN_A_TAB = [
  "type",
  "retype",
  "restore",
  "leave",
  "reopen",
  "delete",
  "hear",
  "read",
  "load",
] as const;
const TABS = ["A", "B"] as const;
const OUTSIDE = ["answer", "answer", "answer", "cut", "lose", "wait"] as const;

type Step = `${(typeof IN_A_TAB)[number]} ${(typeof TABS)[number]}` | (typeof OUTSIDE)[number];

const STEPS: readonly Step[] = [
  ...TABS.flatMap((tab) => IN_A_TAB.map((step) => `${step} ${tab}` as const)),
  "type A",
  "type B",
  ...OUTSIDE,
];

interface Op {
  readonly op: string;
  readonly revision?: string;
  readonly text?: string;
}

interface SentBody {
  readonly body?: string;
  readonly ops?: readonly Op[];
  readonly question?: string;
}

interface Flight {
  readonly key: string;
  readonly request: WriteRequest;
  readonly settle: {
    readonly reject: (error: Error) => void;
    readonly resolve: (answer: unknown) => void;
  };
}

type Outcome = "answer" | "cut" | "lose";

const STORED_WORDS = "Stored";

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

function dice(seed: number): (sides: number) => number {
  let state = seed;
  return (sides) => {
    state = (Math.imul(state, 1_103_515_245) + 12_345) >>> 0;
    return (state >>> 8) % sides;
  };
}

async function turns(): Promise<void> {
  for (let turn = 0; turn < 12; turn += 1) await Promise.resolve();
}

async function pass(ms: number): Promise<void> {
  for (let left = ms; left > 0; left -= 500) {
    jest.advanceTimersByTime(Math.min(500, left));
    await turns();
  }
}

function heardBy<Made>(make: () => Made): { readonly hear: () => void; readonly made: Made } {
  const heard: ((event: StorageEvent) => void)[] = [];
  const listen = spyOn(window, "addEventListener").mockImplementation(((
    type: string,
    listener: (event: StorageEvent) => void
  ) => {
    if (type === "storage") heard.push(listener);
  }) as never);
  const made = make();
  listen.mockRestore();
  if (heard.length !== 1) throw new Error("the store must listen to the storage once");
  const event = () => new StorageEvent("storage", { key: keptLinesEntry("alice", KEY) });
  return { hear: () => heard[0]?.(event()), made };
}

async function play(kind: LineKind, isNew: boolean, steps: readonly Step[]) {
  resetTreeLineStores();
  window.localStorage.clear();
  const isNode = kind === "check" || kind === "requirement";
  const parent = treeNode({ id: IDS.r1, kind: "requirement", text: "The log keeps its order." });
  const rows = new Map<string, { revision: number; text: string; was: string[] }>();
  if (!isNew) rows.set(FIRST_ROW, { revision: 1, text: STORED_WORDS, was: [] });
  const applied = new Map<string, unknown>();
  const flights: Flight[] = [];
  let sends = 0;
  let half: string | undefined;
  let sentHalf = false;
  const wordsOf = ({ body, ops = [], question }: SentBody) =>
    body ?? question ?? ops.find((op) => op.text !== undefined)?.text ?? "";
  const send = spyOn(api, "send").mockImplementation(((
    request: WriteRequest,
    { key }: { readonly key: string }
  ) => {
    const settle = Promise.withResolvers<unknown>();
    sends += 1;
    if (wordsOf(request.body as SentBody) === half) sentHalf = true;
    flights.push({ key, request, settle });
    return settle.promise;
  }) as never);

  const store = ({ key, request }: Flight): unknown => {
    if (applied.has(key)) return applied.get(key);
    const { ops = [] } = request.body as SentBody;
    const text = wordsOf(request.body as SentBody);
    const isCreate = request.method === "POST" && (!isNode || ops[0]?.op === "create");
    const id = isCreate ? nodeId(rows.size) : FIRST_ROW;
    const row = rows.get(isCreate ? id : ([...rows.keys()][0] ?? ""));
    if (!isCreate && isNode && ops.some((op) => op.revision !== String(row?.revision))) {
      const current_revision = String(row?.revision);
      throw new ApiError(409, {
        code: "NODE_CHANGED",
        current_revision,
        error: "It changed.",
      } as never);
    }
    const revision = (row?.revision ?? 0) + 1;
    rows.set(id, { revision, text, was: [...(row?.was ?? []), text] });
    const address = `dispatch://${STORED[kind]}/${id}`;
    const answer = isNode ? { nodes: [{ address, revision: String(revision) }] } : { id };
    applied.set(key, answer);
    return answer;
  };
  const settle = async (outcome: Outcome) => {
    const flight = flights.shift();
    if (flight === undefined) return;
    if (outcome === "cut") flight.settle.reject(new SendStoppedError());
    else {
      try {
        const answer = store(flight);
        if (outcome === "lose") flight.settle.reject(new SendStoppedError());
        else flight.settle.resolve(answer);
      } catch (error) {
        flight.settle.reject(error as Error);
      }
    }
    await turns();
  };
  const tree = () =>
    assembleTree([
      parent,
      ...[...rows].map(([id, { revision, text }]) =>
        treeNode(
          {
            attributes: kind === "check" ? { negative_control: "N0" } : {},
            id,
            kind: STORED[kind],
            text,
            ...(isNode ? { revision: String(revision) } : {}),
          },
          parent
        )
      ),
    ]);
  const begun: Line = {
    after: null,
    key: "line:begun",
    kind,
    parent: `requirement/${IDS.r1}`,
    text: "",
    ...(kind === "check" ? { negative: "N0" } : {}),
  };
  const savedRow = storedRowId({ id: FIRST_ROW, kind: STORED[kind] });

  const openTab = () => {
    const page: { current: LinesPage } = {
      current: {
        client: new QueryClient(),
        datePicker: { current: null },
        live: null,
        readAgain: () => undefined,
        readAt: 1,
        treeNow: { current: tree() },
      },
    };
    const { hear, made: kept } = heardBy(() => treeLineStore("alice", KEY));
    forgetTreeLineStores();
    const drawn = () => {
      const row = page.current.treeNow.current.rows.get(savedRow);
      return row === undefined ? undefined : rowLine(row);
    };
    const key = () => (isNew ? begun.key : drawn()?.key);
    const show = (live: string | null) => {
      page.current = { ...page.current, live };
    };
    return {
      close: kept.attach(page),
      drawn,
      hear,
      kept,
      key,
      line: () => kept.snapshot().lines.find((line) => line.key === key()),
      page,
      read: () => {
        const readAt = page.current.readAt + 1;
        page.current = { ...page.current, readAt, treeNow: { current: tree() } };
        kept.treeRead(readAt);
        const isDrawn = ({ key: each, stored }: Line) =>
          stored !== undefined && each !== page.current.live && rows.has(stored.id);
        kept.drop(
          kept
            .snapshot()
            .lines.filter(isDrawn)
            .map((line) => line.key)
        );
      },
      show,
    };
  };
  type Tab = ReturnType<typeof openTab>;

  const tabs = { A: openTab(), B: openTab() };
  const both = () => [tabs.A, tabs.B];
  let typings = 0;
  let last: string | undefined = "";
  let sendsAtDelete: number | undefined;
  const typedAgain = new Set<string>();
  const openedOver = new Set<string>();

  const type = (tab: Tab, words?: string) => {
    const drawn = isNew ? undefined : tab.drawn();
    if (tab.line() === undefined && drawn !== undefined) {
      tab.kept.open(drawn);
      openedOver.add(drawn.text);
    }
    const line = tab.line();
    if (line === undefined) return;
    tab.show(line.key);
    typings += 1;
    const next = words ?? `${line.text}.${typings}`;
    const shownNow = tab.page.current.treeNow.current.rows.get(savedRow)?.text;
    last = next === shownNow || openedOver.has(next) ? undefined : next;
    half = words === undefined ? next : undefined;
    sendsAtDelete = undefined;
    tab.kept.type(line.key, next);
  };
  const leave = (tab: Tab) => {
    const { live } = tab.page.current;
    if (live === null) return;
    tab.show(null);
    half = undefined;
    tab.kept.leave(live);
  };
  const remove = (tab: Tab) => {
    const line = tab.line();
    if (line === undefined || line.stored !== undefined) return;
    typedAgain.add(line.text);
    tab.kept.type(line.key, "");
    tab.kept.remove(line.key);
    tab.show(null);
    sendsAtDelete = sends;
  };
  const act = async (step: Step) => {
    const [what, where] = step.split(" ") as [string, keyof typeof tabs | undefined];
    if (where === undefined) {
      if (what === "wait") await pass(2_500);
      else await settle(what as Outcome);
      return;
    }
    const tab = tabs[where];
    if (what === "type") type(tab);
    else if (what === "retype") {
      const words = tab.line()?.text;
      if (words === undefined || words === "") return;
      typedAgain.add(words);
      type(tab, "");
      type(tab, words);
    } else if (what === "restore") type(tab, isNew ? undefined : STORED_WORDS);
    else if (what === "load") {
      half = undefined;
      tab.close();
      tabs[where] = openTab();
      const line = tabs[where].line();
      const isWaiting = line?.edit === undefined && line?.failed === undefined;
      if (line !== undefined && (line.stored === undefined || (isWaiting && unsaved(line)))) {
        tabs[where].show(line.key);
      }
    } else if (what === "leave") leave(tab);
    else if (what === "delete") remove(tab);
    else if (what === "hear") tab.hear();
    else if (what === "read") tab.read();
    else if (tab.line() !== undefined) tab.show(tab.line()?.key ?? null);
  };

  try {
    if (isNew) {
      tabs.A.kept.open(begun);
      tabs.A.show(begun.key);
    }
    type(tabs.A);
    for (const step of steps) {
      await act(step);
      await turns();
      const isGone = ({ page, line }: Tab) => page.current.live !== null && line() === undefined;
      if (both().some(isGone)) return "a row that is open is gone";
    }
    for (let round = 0; round < 6; round += 1) {
      for (const tab of both()) tab.hear();
      for (const tab of both()) leave(tab);
      while (flights.length > 0) await settle("answer");
      await pass(31_000);
      while (flights.length > 0) await settle("answer");
      for (const tab of both()) tab.read();
      await turns();
    }
    if (sentHalf) return "words still being typed were sent";
    const lines = both().flatMap((tab) => tab.kept.snapshot().lines);
    const shown = lines.map(({ text }) => text);
    const stored = [...rows.values()].map(({ text }) => text);
    if (sendsAtDelete !== undefined) {
      if (sends > sendsAtDelete) return "a deleted row was sent again";
      return shown.length > 0 ? "a deleted row is still shown" : undefined;
    }
    const madeOnce = stored.filter((text) => !typedAgain.has(text));
    if (new Set(madeOnce).size < madeOnce.length)
      return "the same words were written as a second row";
    const over = [...rows.values()].flatMap(({ was }) =>
      was.filter((text) => text !== STORED_WORDS && !typedAgain.has(text))
    );
    if (new Set(over).size < over.length) return "words written over were written again";
    if (last === undefined || stored.includes(last)) return undefined;
    if (!shown.includes(last)) return "the last words typed are gone";
    const isNoted = lines.some(({ failed, text }) => text === last && failed !== undefined);
    return isNoted ? undefined : "the last words typed are not saved, and no note says so";
  } finally {
    for (const { close } of both()) close();
    send.mockRestore();
  }
}

const WALKS = Number(process.env.TREE_WALKS ?? 300);
const FIRST_SEED = Number(process.env.TREE_WALK_SEED ?? 1);

for (const kind of KINDS) {
  for (const isNew of [true, false]) {
    test(`two tabs of one person, in whatever order they type, leave, delete, hear of each other and get answers, neither lose the last words of a ${isNew ? "new" : "saved"} ${kind} nor send a deleted row again`, async () => {
      jest.useFakeTimers();
      try {
        const shortest = new Map<
          string,
          { readonly seed: number; readonly steps: readonly Step[] }
        >();
        for (let seed = FIRST_SEED; seed < FIRST_SEED + WALKS; seed += 1) {
          const roll = dice(seed * 7_919);
          let steps = Array.from({ length: 4 + roll(14) }, () => STEPS[roll(STEPS.length)] as Step);
          const fault = await play(kind, isNew, steps);
          if (fault === undefined) continue;
          for (let at = 0; at < steps.length; ) {
            const fewer = steps.filter((_, each) => each !== at);
            if ((await play(kind, isNew, fewer)) === fault) steps = fewer;
            else at += 1;
          }
          const held = shortest.get(fault);
          if (held === undefined || steps.length < held.steps.length) {
            shortest.set(fault, { seed, steps });
          }
        }
        const found = [...shortest].map(
          ([fault, { seed, steps }]) => `seed ${seed}, ${fault}: ${steps.join(", ")}`
        );
        expect(found).toEqual([]);
      } finally {
        jest.useRealTimers();
      }
    });
  }
}
