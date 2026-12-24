export const PRESS_BOUND_MS = 200;
export const ENTRY_FLOOR_MS = 16;

export interface Arrival {
  readonly at: number;
  readonly editorFocused: boolean;
  readonly key?: string;
  readonly target: string;
  readonly trusted: boolean;
  readonly ts: number;
  readonly type: string;
}

export interface TimingEntry {
  readonly dur: number;
  readonly iid: number;
  readonly name: string;
  readonly target?: string;
  readonly start: number;
}

export interface InputEntry {
  readonly at: number;
  readonly data: string | null;
  readonly frame: number | null;
  readonly inEditor: boolean;
  readonly inputType: string;
  readonly type: string;
}

export interface CardFrame {
  readonly at: number;
  readonly cards: readonly { readonly card: string; readonly what: readonly string[] }[];
}

export interface LongTask {
  readonly dur: number;
  readonly start: number;
}

export interface SentPress {
  readonly card?: string;
  readonly key?: string;
  readonly kind: "key" | "click" | "refocus";
  readonly n: number;
  readonly scheduled: number;
  readonly sent: number;
}

export interface PageRecord {
  readonly arrivals: readonly Arrival[];
  readonly cardFrames: readonly CardFrame[];
  readonly events: readonly TimingEntry[];
  readonly inputs: readonly InputEntry[];
  readonly longtasks: readonly LongTask[];
  readonly origin: number;
}

export interface PressRun {
  readonly page: PageRecord;
  readonly sent: readonly SentPress[];
  readonly window: { readonly end: number; readonly start: number };
}

export interface PressAnswer {
  readonly answerMs: number;
  readonly arrived: boolean;
  readonly card?: string;
  readonly drawMs: number | null;
  readonly entry: boolean;
  readonly kind: SentPress["kind"];
  readonly n: number;
  readonly sendMs: number;
  readonly work: boolean | null;
}

export interface WindowTasks {
  readonly longestTaskMs: number;
  readonly sumTasksOver50Ms: number;
  readonly tasksOver50: number;
  readonly windowMs: number;
}

const near = (a: number, b: number) => Math.abs(a - b) <= 0.6;

function interaction(
  events: readonly TimingEntry[],
  stamps: readonly number[],
  names: Readonly<Record<string, true>>
): number | null {
  const matched = events.filter(
    (entry) => names[entry.name] === true && stamps.some((stamp) => near(entry.start, stamp))
  );
  const ids = new Set(matched.map((entry) => entry.iid).filter((id) => id > 0));
  const entries = ids.size === 0 ? matched : events.filter((entry) => ids.has(entry.iid));
  return entries.length === 0 ? null : Math.max(...entries.map((entry) => entry.dur));
}

const KEY_EVENTS: Readonly<Record<string, true>> = {
  beforeinput: true,
  input: true,
  keydown: true,
  keypress: true,
  keyup: true,
};
const POINTER_EVENTS: Readonly<Record<string, true>> = {
  click: true,
  mousedown: true,
  mouseup: true,
  pointerdown: true,
  pointerup: true,
};

export function pressAnswers(run: PressRun): { rows: PressAnswer[]; tasks: WindowTasks } {
  const { page, sent, window } = run;
  const arrivals = page.arrivals.filter((arrival) => arrival.trusted);
  const downs = arrivals.filter((arrival) => arrival.type === "keydown");
  const ups = arrivals.filter((arrival) => arrival.type === "keyup");
  const pointerDowns = arrivals.filter((arrival) => arrival.type === "pointerdown");
  const clicks = arrivals.filter((arrival) => arrival.type === "click");
  const rows: PressAnswer[] = [];
  const keys = sent.filter((press) => press.kind === "key");
  for (const [index, press] of keys.entries()) {
    const sendPage = press.sent - page.origin;
    const down = downs[index];
    const up = ups[index];
    const stamps = [down, up].flatMap((arrival) => (arrival === undefined ? [] : [arrival.ts]));
    const answer = interaction(page.events, stamps, KEY_EVENTS);
    const until = downs[index + 1]?.at ?? Number.POSITIVE_INFINITY;
    const taken = page.inputs.filter(
      (input) =>
        down !== undefined &&
        down.at <= input.at &&
        input.at < until &&
        input.inEditor &&
        input.data === press.key &&
        input.inputType.startsWith("insert")
    );
    const inserted = taken.find((input) => input.type === "input") ?? taken[0];
    const drawn = inserted === undefined ? null : (inserted.frame ?? inserted.at);
    rows.push({
      answerMs: answer ?? ENTRY_FLOOR_MS,
      arrived: down !== undefined,
      drawMs: drawn === null ? null : Math.round((drawn - sendPage) * 10) / 10,
      entry: answer !== null,
      kind: "key",
      n: press.n,
      sendMs: Math.round((press.sent - window.start) * 10) / 10,
      work: inserted !== undefined,
    });
  }
  const pointers = sent
    .filter((press) => press.kind !== "key")
    .toSorted((first, second) => first.sent - second.sent);
  for (const [index, press] of pointers.entries()) {
    const sendPage = press.sent - page.origin;
    const down = pointerDowns[index];
    const click = clicks[index];
    const stamps = [down, click].flatMap((arrival) => (arrival === undefined ? [] : [arrival.ts]));
    const answer = interaction(page.events, stamps, POINTER_EVENTS);
    const opened =
      press.kind === "click" && down !== undefined
        ? page.cardFrames.find(
            (frame) =>
              down.at <= frame.at &&
              frame.at < down.at + 1_000 &&
              frame.cards.some(
                (card) => card.card === press.card && card.what.includes("attr:aria-current=true")
              )
          )
        : undefined;
    rows.push({
      answerMs: answer ?? ENTRY_FLOOR_MS,
      arrived: down !== undefined,
      card: press.card,
      drawMs: opened === undefined ? null : Math.round((opened.at - sendPage) * 10) / 10,
      entry: answer !== null,
      kind: press.kind,
      n: press.n,
      sendMs: Math.round((press.sent - window.start) * 10) / 10,
      work: press.kind === "click" ? opened !== undefined : null,
    });
  }
  const from = window.start - page.origin;
  const to = window.end - page.origin;
  const inWindow = page.longtasks.filter(
    (task) => task.start + task.dur >= from && task.start <= to
  );
  const over = inWindow.filter((task) => task.dur > 50);
  return {
    rows,
    tasks: {
      longestTaskMs: Math.max(0, ...inWindow.map((task) => task.dur)),
      sumTasksOver50Ms: Math.round(over.reduce((sum, task) => sum + task.dur, 0) * 10) / 10,
      tasksOver50: over.length,
      windowMs: Math.round((to - from) * 10) / 10,
    },
  };
}
