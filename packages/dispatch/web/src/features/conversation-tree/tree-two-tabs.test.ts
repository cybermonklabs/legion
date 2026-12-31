import { afterEach, expect, jest, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { assembleTree } from "./assemble";
import { KEY, supersessionOf, treeNode } from "./tree-fixtures";
import {
  NEW_POST_PAUSE_MS,
  resetTreeLineStores,
  WATCHER_MARGIN_MS,
  WATCHER_SETTLE_MS,
  WATCHER_SPREAD_MS,
} from "./tree-line-store";
import { type Line, type LineKind, unsaved } from "./tree-lines";
import {
  beginOf,
  issueServer,
  KINDS,
  OLD,
  onIssue,
  onLaggingStorage,
  openTab,
  saveRow,
  seeStorage,
  timersByTab,
} from "./tree-tab-fixtures";
import { TREE_WORDS } from "./tree-words";

const WATCHING_MS = WATCHER_MARGIN_MS + WATCHER_SPREAD_MS + WATCHER_SETTLE_MS;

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
const PASSES = { pause: 10_500, rest: 130_000, wait: 2_500 } as const;
const OUTSIDE = [
  "answer",
  "answer",
  "answer",
  "cut",
  "lose",
  "wait",
  "pause",
  "pause",
  "rest",
] as const;

type Step = `${(typeof IN_A_TAB)[number]} ${(typeof TABS)[number]}` | (typeof OUTSIDE)[number];

const STEPS: readonly Step[] = [
  ...TABS.flatMap((tab) => IN_A_TAB.map((step) => `${step} ${tab}` as const)),
  "type A",
  "type B",
  ...OUTSIDE,
];

type Outcome = "answer" | "cut" | "lose";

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
    seeStorage();
  }
}

function play(kind: LineKind, isNew: boolean, steps: readonly Step[]) {
  resetTreeLineStores();
  window.localStorage.clear();
  return onLaggingStorage(() => walk(kind, isNew, steps));
}

async function walk(kind: LineKind, isNew: boolean, steps: readonly Step[]) {
  const server = issueServer();
  const timers = timersByTab();
  server.state.network = "hold";
  if (!isNew) saveRow(server, kind);
  let half: { readonly at: number; readonly by: string; readonly words: string } | undefined;
  let sentHalf = false;
  const sentKeys = new Set<string>();
  server.state.watch = ({ by, key, words }) => {
    const isFirst = !sentKeys.has(key);
    sentKeys.add(key);
    if (half === undefined || words !== half.words || by === half.by || !isFirst) return;
    if (Date.now() < half.at + NEW_POST_PAUSE_MS) sentHalf = true;
  };
  const settle = async (outcome: Outcome) => {
    seeStorage();
    const flight = server.held.shift();
    if (outcome === "answer") flight?.land();
    else if (outcome === "cut") flight?.lose();
    else flight?.landUnheard();
    await turns();
  };
  const begun: Line = { ...(beginOf(kind) as Line), key: "line:begun" };

  const openOne = () => {
    const tab = openTab(server);
    const key = () => (isNew ? begun.key : tab.drawn()?.key);
    return {
      ...tab,
      key,
      line: () => tab.store.snapshot().lines.find((line) => line.key === key()),
      read: () => {
        tab.read();
        const isDrawn = ({ key: each, stored }: Line) =>
          stored !== undefined && each !== tab.page.current.live && server.rows.has(stored.id);
        tab.store.drop(
          tab.store
            .snapshot()
            .lines.filter(isDrawn)
            .map((line) => line.key)
        );
      },
    };
  };
  type Tab = ReturnType<typeof openOne>;

  const tabs = { A: openOne(), B: openOne() };
  const both = () => [tabs.A, tabs.B];
  let typings = 0;
  let last: string | undefined = "";
  let sendsAtDelete: number | undefined;
  const typedAgain = new Set<string>();
  const openedOver = new Set<string>();

  const type = (tab: Tab, words?: string) => {
    const drawn = isNew ? undefined : tab.drawn();
    if (tab.line() === undefined && drawn !== undefined) {
      tab.store.open(drawn);
      openedOver.add(drawn.text);
    }
    const line = tab.line();
    if (line === undefined) return;
    tab.show(line.key);
    typings += 1;
    const next = words ?? `${line.text}.${typings}`;
    last = next === tab.drawn()?.text || openedOver.has(next) ? undefined : next;
    half = words === undefined ? { at: Date.now(), by: tab.name, words: next } : undefined;
    sendsAtDelete = undefined;
    tab.store.type(line.key, next);
  };
  const leave = (tab: Tab) => {
    const { live } = tab.page.current;
    if (live === null) return;
    tab.show(null);
    half = undefined;
    tab.store.leave(live);
  };
  const remove = (tab: Tab) => {
    const line = tab.line();
    if (line === undefined || line.stored !== undefined) return;
    typedAgain.add(line.text);
    tab.store.type(line.key, "");
    tab.store.remove(line.key);
    tab.show(null);
    sendsAtDelete = server.sent.length;
  };
  const act = async (step: Step) => {
    seeStorage();
    const [what, where] = step.split(" ") as [string, keyof typeof tabs | undefined];
    if (where === undefined) {
      const ms = PASSES[what as keyof typeof PASSES] as number | undefined;
      if (ms === undefined) await settle(what as Outcome);
      else await pass(ms);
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
    } else if (what === "restore") type(tab, isNew ? undefined : OLD);
    else if (what === "load") {
      if (half?.by === tab.name) half = undefined;
      tab.close();
      tabs[where] = openOne();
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
      tabs.A.store.open(begun);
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
      for (const tab of both()) {
        seeStorage();
        leave(tab);
      }
      while (server.held.length > 0) await settle("answer");
      await pass(31_000);
      while (server.held.length > 0) await settle("answer");
      for (const tab of both()) {
        seeStorage();
        tab.read();
      }
      await turns();
    }
    if (sentHalf) return "words still being typed in another tab were sent";
    const effects = new Map<string, Set<string>>();
    for (const { key, negative, row, text } of server.landed) {
      if (text === OLD || typedAgain.has(text)) continue;
      const words = JSON.stringify([row, text, negative]);
      effects.set(words, (effects.get(words) ?? new Set()).add(key));
    }
    if ([...effects.values()].some((keys) => keys.size > 1)) {
      return "the same words were stored twice, under two keys";
    }
    const lines = both().flatMap((tab) => tab.store.snapshot().lines);
    const shown = lines.map(({ text }) => text);
    const rows = [...server.rows.values()];
    const stored = rows.map(({ text }) => text);
    if (sendsAtDelete !== undefined) {
      if (server.sent.length > sendsAtDelete) return "a deleted row was sent again";
      return shown.length > 0 ? "a deleted row is still shown" : undefined;
    }
    const madeOnce = stored.filter((text) => !typedAgain.has(text));
    if (new Set(madeOnce).size < madeOnce.length)
      return "the same words were written as a second row";
    const over = rows.flatMap(({ was }) =>
      was.filter((text) => text !== OLD && !typedAgain.has(text))
    );
    if (new Set(over).size < over.length) return "words written over were written again";
    if (last === undefined || stored.includes(last)) return undefined;
    if (!shown.includes(last)) return "the last words typed are gone";
    const isNoted = lines.some(({ failed, text }) => text === last && failed !== undefined);
    return isNoted ? undefined : "the last words typed are not saved, and no note says so";
  } finally {
    for (const { close } of both()) close();
    timers();
    server.restore();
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

test("a row in the place of a head is stored by no tab and after no reload before the head has a stored mark, and once by one tab after the pause of the tab that types in it", () =>
  onIssue(async (server, open) => {
    const head = treeNode({ id: "h", kind: "comment", text: "The backup runs every hour." });
    const mark = supersessionOf({ id: "m1", state: "settled" });
    const bare = assembleTree([head]);
    const marked = assembleTree([
      { ...head, superseded: { by: mark.id, state: mark.state }, supersession: mark },
    ]);
    const key = "line:in-place";
    const first = open();
    const second = open();
    first.read(bare);
    second.read(bare);
    first.store.open({
      after: null,
      before: "comment/h",
      key,
      kind: "post",
      parent: null,
      text: "",
    });
    first.write(key, "The backup runs once a day.");
    second.hear();
    first.read(bare);
    second.read(bare);
    await tick(WATCHING_MS + 1_000, 1_000);
    expect(server.sent, "the head has no mark").toEqual([]);
    expect(second.line(key)?.failed).toBe(TREE_WORDS.notes.unmarked);
    first.close();
    second.close();
    const again = open();
    again.read(bare);
    await tick(WATCHING_MS + 1_000, 1_000);
    expect(server.sent, "after a reload").toEqual([]);

    again.type(key, "The backup runs once a day, at night.");
    const watching = open();
    watching.hear();
    watching.read(marked);
    again.read(marked);
    await tick(NEW_POST_PAUSE_MS - 1_000, 10_000);
    watching.read(marked);
    expect(server.sent, "the row is still being written").toEqual([]);
    await tick(1_000 + WATCHING_MS, 1_000);
    expect(server.sent.map(({ request }) => request.body)).toEqual([
      {
        after: `dispatch://${KEY}`,
        body: "The backup runs once a day, at night.",
        under: `dispatch://${KEY}`,
      },
    ]);
    again.leave(key);
    again.read(marked);
    watching.read(marked);
    await tick(WATCHING_MS + 1_000, 1_000);
    expect(server.sent).toHaveLength(1);
  }));

test("a row in the place of a head that a tab left half typed when it closed is stored by a tab that reads the tree every two seconds", () =>
  onIssue(async (server, open) => {
    const head = treeNode({ id: "h", kind: "comment", text: "The backup runs every hour." });
    const mark = supersessionOf({ id: "m1", state: "settled" });
    const marked = assembleTree([
      { ...head, superseded: { by: mark.id, state: mark.state }, supersession: mark },
    ]);
    const key = "line:in-place";
    const writing = open();
    const watching = open();
    writing.read(marked);
    watching.read(marked);
    writing.store.open({
      after: null,
      before: "comment/h",
      key,
      kind: "post",
      parent: null,
      text: "",
    });
    writing.type(key, "Written before the tab closed.");
    const closing = writing.store;
    if (!("end" in closing) || typeof closing.end !== "function") {
      throw new Error("the tab's store cannot end");
    }
    closing.end();
    watching.hear();
    for (let at = 0; at < NEW_POST_PAUSE_MS + 2 * WATCHING_MS; at += 2_000) {
      watching.read(marked);
      await tick(2_000, 2_000);
    }
    expect(server.sent.map(({ words }) => words)).toEqual(["Written before the tab closed."]);
  }));
