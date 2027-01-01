import { afterEach, expect, jest, test } from "bun:test";

import { onBrowserLocks } from "../../__tests__/browser-locks";
import { NEW_POST_PAUSE_MS, POST_PAUSE_MS, resetTreeLineStores } from "./tree-line-store";
import { type Line, type LineKind, unsaved } from "./tree-lines";
import {
  beginOf,
  issueServer,
  KINDS,
  locksByTab,
  OLD,
  onLaggingStorage,
  openTab,
  type Server,
  saveRow,
  seeStorage,
  timersByTab,
} from "./tree-tab-fixtures";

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
  "late",
  "arrive",
  "overtake",
] as const;

type Step = `${(typeof IN_A_TAB)[number]} ${(typeof TABS)[number]}` | (typeof OUTSIDE)[number];

const STEPS: readonly Step[] = [
  ...TABS.flatMap((tab) => IN_A_TAB.map((step) => `${step} ${tab}` as const)),
  "type A",
  "type B",
  ...OUTSIDE,
];

type Outcome = "answer" | "cut" | "lose" | "late" | "arrive" | "overtake";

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
  return onBrowserLocks(() => onLaggingStorage(() => walk(kind, isNew, steps)), locksByTab());
}

async function walk(kind: LineKind, isNew: boolean, steps: readonly Step[]) {
  const server = issueServer();
  const timers = timersByTab();
  server.state.network = "hold";
  if (!isNew) saveRow(server, kind);
  let half: { readonly at: number; readonly by: string; readonly words: string } | undefined;
  let sentHalf = false;
  const sentKeys = new Set<string>();
  const ownPauseMs =
    kind !== "post" ? Number.POSITIVE_INFINITY : isNew ? NEW_POST_PAUSE_MS : POST_PAUSE_MS;
  server.state.watch = ({ by, key, words }) => {
    const isFirst = !sentKeys.has(key);
    sentKeys.add(key);
    if (half === undefined || words !== half.words || by === half.by || !isFirst) return;
    if (Date.now() < half.at + ownPauseMs) sentHalf = true;
  };
  const arriving: Server["held"] = [];
  const settle = async (outcome: Outcome) => {
    seeStorage();
    if (outcome === "arrive") arriving.shift()?.arrive();
    else if (outcome === "overtake") server.held.pop()?.land();
    else {
      const flight = server.held.shift();
      if (outcome === "answer") flight?.land();
      else if (outcome === "cut") flight?.lose();
      else if (outcome === "lose") flight?.landUnheard();
      else if (flight !== undefined) {
        flight.lose();
        arriving.push(flight);
      }
    }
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
  let overNewer: string | undefined;
  const typedInOrder: string[] = [];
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
    const held = line.stored === undefined ? undefined : server.rows.get(line.stored.id)?.text;
    overNewer = held !== undefined && next === line.savedText && held !== next ? held : undefined;
    typedInOrder.push(next);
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
      while (arriving.length > 0) await settle("arrive");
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
    // Typing back to the tab's base over newer stored words sends nothing; the newer words stand.
    if (overNewer !== undefined && stored.includes(overNewer)) return undefined;
    const isNoted = lines.some(({ failed, text }) => text === last && failed !== undefined);
    const older = new Set(typedInOrder.slice(0, typedInOrder.lastIndexOf(last)));
    if (!isNoted && stored.some((text) => text !== last && older.has(text))) {
      return "older words are stored over the last words typed, and no note says so";
    }
    if (!shown.includes(last)) return "the last words typed are gone";
    return isNoted ? undefined : "the last words typed are not saved, and no note says so";
  } finally {
    for (const { close } of both()) close();
    timers();
    server.restore();
  }
}

const WALKS = Number(process.env.TREE_WALKS ?? 300);
const FIRST_SEED = Number(process.env.TREE_WALK_SEED ?? 1);

test("a new post whose next words wait at a pause for a read, since no revision is known, is not sent by the other tab while its row stays open in the tab that typed them", async () => {
  jest.useFakeTimers();
  try {
    const steps: readonly Step[] = ["leave A", "answer", "type A", "pause", "read B", "pause"];
    expect(await play("post", true, steps)).toBeUndefined();
  } finally {
    jest.useRealTimers();
  }
});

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
