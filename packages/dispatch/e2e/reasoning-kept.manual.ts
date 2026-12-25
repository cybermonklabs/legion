/**
 * On a native build worker, run from packages/dispatch with a pinned browser, an isolated
 * PostgreSQL database, DISPATCH_E2E_PROCESSES=2, and DISPATCH_E2E_WEB_DIST and
 * DISPATCH_E2E_WEB_DIST_B pointing at the built head and fixed baseline.
 *
 * For the WebKit fling, set REASONING_KEPT_STEP=8, REASONING_TIMING_FORM=over,
 * REASONING_TIMING_FLING=1 and REASONING_TIMING_BARS=a:8words, then run
 * bunx playwright test --config e2e/reasoning-kept.config.ts --project=webkit --workers=1 --grep "a wheel fling"
 *
 * The paired replays measure first-screen and scroll formatting, earlier-turn landing,
 * fold/open/Send latency, and the same letters before and after formatting at a wheel landing.
 */

import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { AGENT_STREAM_LIMITS, AGENT_STREAM_TRANSCRIPT_SEQ } from "@legion/contracts";

import { markdownWorkerThreshold } from "../web/src/features/refs/markdown-worker-threshold";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  publishAgentStreamFrame,
  publishAgentStreamHistory,
} from "./api";
import {
  entryChunkOf,
  harnessProcessCount,
  processPinCookie,
  webDistOf,
} from "./harness-processes";
import { asSession, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const session: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/maintainer",
  last_seen: Date.now() - 5_000,
  machine_id: "build-host",
  roles: [],
  session_id: "01a0e0c1-0000-7000-8000-00000000b513",
  title: "Maintainer",
};

/** The session of the main test's load `index`, a copy of `session` of its own, so that each load
 *  reads its replay as built: a Send stays in its session, and a later load of the same session
 *  would read every earlier load's. */
function loadSession(index: number): FakeSession {
  return {
    ...session,
    last_seen: Date.now() - 5_000,
    session_id: `01a0e0c1-0000-7000-8000-${(0xc000 + index).toString(16).padStart(12, "0")}`,
  };
}

/** Where set, each press and Send splits the time after its commit into the style and layout the
 *  probe forces there, the page's ResizeObserver callbacks and the rest (`SplitReading`). */
const STYLE_SPLIT = process.env.REASONING_TIMING_STYLE_SPLIT === "1";
/** REASONING_TIMING_SIX_SPLIT=1 splits step (6)'s earlier page from the history read's answer to
 *  the frame with its words: the DOM work of the commit that puts its turns in, its forced layouts
 *  with their stacks, and the frames after it. */
const SIX_SPLIT = process.env.REASONING_TIMING_SIX_SPLIT === "1";
/** REASONING_TIMING_PROSE=lines joins each part's paragraphs with one line break, so its prose
 *  is one paragraph of lines, as the replays were before they had paragraphs. */
const PROSE_LINES = process.env.REASONING_TIMING_PROSE === "lines";
/** REASONING_TIMING_SHORT_TOP=1 gives replay L's 10 oldest answers short parts
 *  (`shortReasoning`), so at the top of the thread whole turns sit above the middle of the
 *  viewport and change height as they format, as in a session of short parts. */
const SHORT_TOP = process.env.REASONING_TIMING_SHORT_TOP === "1";

const FORM =
  process.env.REASONING_TIMING_FORM === "over"
    ? "over"
    : process.env.REASONING_TIMING_FORM === "pages"
      ? "pages"
      : process.env.REASONING_TIMING_FORM === "long-newest"
        ? "long-newest"
        : "under";
const MESSAGES = 200;
const STEP = process.env.REASONING_KEPT_STEP;
const FOLD_BEFORE_SWEEP = "r-290";
const BYTES = AGENT_STREAM_LIMITS.historyBytes;
const LOADS_PER_BUILD = Number(process.env.REASONING_TIMING_LOADS ?? "10");
const CURSOR = "before the replay";
const STARTED_AT = Date.UTC(2026, 11, 18, 9, 0, 0);
const LONG_REASONING = 16_000;
const BAR_MS = 2_500;
/** REASONING_TIMING_VIEWPORT, as `<width>x<height>`: a phone's 390x844 in place of the desktop's. */
const VIEWPORT = (() => {
  const [width, height] = (process.env.REASONING_TIMING_VIEWPORT || "1280x800")
    .split("x")
    .map(Number);
  return { height, width };
})();
/** REASONING_TIMING_FLING=1 runs the wheel fling alone, in place of the timed loads. */
const FLING = process.env.REASONING_TIMING_FLING === "1";
/** REASONING_TIMING_HOME=1 runs the Home press alone: from the middle of the replay, Home. */
const HOME = process.env.REASONING_TIMING_HOME === "1";
/** Where set, the width test runs: after a scroll through the replay, the column narrows and
 *  widens again, and the five stops run after each change. */
const WIDTHS = process.env.REASONING_TIMING_WIDTHS === "1";
/** The narrower viewport width of the width test, as a pane opening beside the live view. */
const NARROW_WIDTH = 960;
/** Where the width test's reader stands when the column changes, as a fraction of the range. */
const WIDTHS_AT = 0.5;
/** The width test's changes of the window's width, from 1280 px: across the page's breakpoint,
 *  where the side pane folds and the column widens (647 to 912 px), and back; to 1100 px, across
 *  it again (column 1,052 px); then within that layout to 960 px, where the column narrows (1,052
 *  to 912 px); and back. */
const WIDTH_CHANGES = [NARROW_WIDTH, VIEWPORT.width, 1100, NARROW_WIDTH, VIEWPORT.width] as const;
/** REASONING_TIMING_SWEEP runs the sweep through a page of earlier turns alone: `wheel`, a reader's
 *  scroll by the wheel, or `scroll`, a scripted one. */
const SWEEP =
  process.env.REASONING_TIMING_SWEEP === "wheel" || process.env.REASONING_TIMING_SWEEP === "scroll"
    ? process.env.REASONING_TIMING_SWEEP
    : null;
/** Whether the main test runs step (7) after a scroll through replay S. */
const STEP_SEVEN_LOOP = FORM === "under" && process.env.REASONING_TIMING_TRACE === "1";
/** REASONING_TIMING_BARS, `<build>:<token>,<token>`: the build held to bars, and the bars it is
 *  held to, by token (each test's bar block names its own). */
const BARS: { build: "a" | "b" | null; tokens: string[] } = (() => {
  const [build, tokens] = (process.env.REASONING_TIMING_BARS ?? "").split(":");
  return {
    build: build === "a" || build === "b" ? build : null,
    tokens: (tokens ?? "").split(",").filter((token) => token !== ""),
  };
})();

/** Whether REASONING_TIMING_BARS holds its build to bar `token`: a token it names, where `7`
 *  names `7loaded` and, where the step (7) loop runs, `7down`, `7oldest` and `7reheld`; in a test
 *  of its own (`own`: the fling, the sweep, the widths and Home), every bar of that test where it
 *  names none. */
function barred(token: string, own = false): boolean {
  if (BARS.build === null) return false;
  if (BARS.tokens.includes(token) || (own && BARS.tokens.length === 0)) return true;
  return (
    BARS.tokens.includes("7") &&
    (token === "7loaded" || (STEP_SEVEN_LOOP && ["7down", "7oldest", "7reheld"].includes(token)))
  );
}

const SUBJECTS = [
  ["the nightly export", "exportTimeoutMs", "upload"],
  ["the search index", "indexBatchSize", "merge"],
  ["the build cache", "cacheMaxBytes", "restore"],
  ["the release notes job", "notesPageSize", "render"],
  ["the retry queue", "retryBackoffMs", "drain"],
  ["the session store", "storeFlushMs", "flush"],
  ["the metrics rollup", "rollupWindowS", "aggregate"],
  ["the schema check", "checkParallelism", "compare"],
  ["the rate limiter", "limiterBurst", "refill"],
  ["the archive sweep", "sweepChunkSize", "delete"],
] as const;

function reasoningStart(index: number): string[] {
  const [subject, key, step] = SUBJECTS[index % SUBJECTS.length];
  const limit = 200 + ((index * 37) % 800);
  return [
    `I need to find why ${subject} got slower in run ${index + 41}.`,
    `The timing log splits it into steps, and the \`${step}\` step is the one that grew.`,
    "",
    "What to check, in order:",
    ...Array.from(
      { length: 3 + (index % 3) },
      (_, item) => `- the \`${step}\` timings of run ${index + 41 - item}: ${limit + item * 13} ms`
    ),
    "",
    ...(index % 10 === 0 || index === MESSAGES + 1 || index === 2 * MESSAGES - 1
      ? [
          "```ts",
          `const limit = config.${key} ?? ${limit};`,
          "if (elapsed > limit) await retry(job, { attempt: attempt + 1 });",
          "```",
        ]
      : []),
  ];
}

/** A line of one to five sentences, about 30 to 300 characters, as runtimes write reasoning, so
 *  a column's width wraps a part's lines at different places. */
function prose(index: number, line: number): string {
  const [subject, key, step] = SUBJECTS[index % SUBJECTS.length];
  const limit = 200 + ((index * 37) % 800);
  const run = index + 41 - (line % 5);
  const sentences = [
    `Run ${run}: \`${key}\` is ${limit + line * 11}.`,
    `The \`${step}\` step took ${limit + line * 29} ms of it.`,
    `That leaves ${(line * 7) % 50} ms before ${subject} crosses the limit, so one slow read would trip the retry.`,
    `Nothing else changed between the two runs, which points at the config, not the data.`,
    `Compare it with run ${run - 1} first.`,
  ];
  return sentences.slice(0, 1 + ((index * 3 + line * 7) % 5)).join(" ");
}

/** Reasoning of `target` characters or fewer, as runtimes write it: the opening, then paragraphs
 *  of two to four lines with a blank line between two. Each line is the first of the next five
 *  `prose` lines, which run through each of its lengths, that still fits, so the text ends less
 *  than two short lines short of `target`. */
function reasoning(index: number, target: number): string {
  const paragraphs = [reasoningStart(index).join("\n")];
  let length = paragraphs[0].length;
  let line = 0;
  const next = (room: number): string | null => {
    for (let tries = 0; tries < 5; tries++) {
      const text = prose(index, line++);
      if (text.length <= room) return text;
    }
    return null;
  };
  let lines: string[] = [];
  for (let paragraph = 0; ; paragraph++) {
    // The first line leaves room for a second of the shortest form, which is under 41 characters.
    const first = next(target - length - 2 - 41);
    if (first === null) break;
    lines = [first];
    length += 2 + first.length;
    while (lines.length < 2 + ((index + paragraph) % 3)) {
      const text = next(target - length - 1);
      if (text === null) break;
      lines.push(text);
      length += 1 + text.length;
    }
    paragraphs.push(lines.join("\n"));
  }
  while (lines.length > 0 && lines.length < 4) {
    const text = next(target - length - 1);
    if (text === null) break;
    lines.push(text);
    length += 1 + text.length;
    paragraphs[paragraphs.length - 1] = lines.join("\n");
  }
  const text = paragraphs.join(PROSE_LINES ? "\n" : "\n\n");
  if (target !== LONG_REASONING || text.length === target) return text;
  const tail = " The earlier runs show the same pattern. Each retry made the delay longer.";
  return text + tail.slice(0, target - text.length);
}

/** A short part, as most runtimes write one: two lines of prose, a list of two and a one-line
 *  fence, the parts of a part that grow as it formats. */
function shortReasoning(index: number): string {
  const [subject, key, step] = SUBJECTS[index % SUBJECTS.length];
  return [
    `I need to find why ${subject} got slower.`,
    `The \`${step}\` step is the one that grew.`,
    "",
    `- the \`${step}\` timings`,
    `- the \`${key}\` limit`,
    "",
    "```ts",
    `const limit = config.${key};`,
    "```",
  ].join("\n");
}

function answer(index: number, chars: number): string {
  const [subject, key] = SUBJECTS[index % SUBJECTS.length];
  const sentence = `The step of ${subject} runs past \`${key}\` and retries, so raise it. `;
  return sentence
    .repeat(Math.ceil(chars / sentence.length))
    .slice(0, chars)
    .trim();
}

type Frame = {
  kind: "message";
  message: {
    at: number;
    id: string;
    parts: { text: string; type: "reasoning" | "text" }[];
    role: "assistant" | "user";
    streaming: false;
  };
  seq: number;
  v: 1;
};

function frame(
  index: number,
  id: string,
  role: Frame["message"]["role"],
  parts: Frame["message"]["parts"],
  seq: number
): Frame {
  return {
    kind: "message",
    message: { at: STARTED_AT + index * 20_000, id, parts, role, streaming: false },
    seq,
    v: 1,
  };
}

/** The under form: a prompt, then assistant messages each with one reasoning part of about 1,900
 *  characters and an answer, the oldest and the newest part `LONG_REASONING` long where `longLast`. */
function underForm(
  prefix: string,
  first: number,
  answerChars: number,
  longLast: boolean,
  seq?: number
): Frame[] {
  return Array.from({ length: MESSAGES }, (_, offset) => {
    const index = first + offset;
    const id = `${prefix}-${index}`;
    if (offset === 0) {
      return frame(
        index,
        id,
        "user",
        [{ text: `Turn ${index}: why did the jobs get slower?`, type: "text" }],
        seq ?? index + 1
      );
    }
    const target =
      longLast && (offset === 1 || offset === MESSAGES - 1)
        ? LONG_REASONING
        : 1_850 + ((index * 7) % 100);
    return frame(
      index,
      id,
      "assistant",
      [
        { text: reasoning(index, target), type: "reasoning" },
        { text: answer(index, answerChars), type: "text" },
      ],
      seq ?? index + 1
    );
  });
}

function fittedAnswerChars(): number {
  let chars = 600;
  while (Buffer.byteLength(JSON.stringify(underForm("r", MESSAGES, chars, true))) > BYTES - 2_048) {
    chars -= 10;
  }
  return chars;
}

/** The long form (replay L): older messages alternate an answer with a reasoning part of 3,000 to
 *  6,300 characters, shortened evenly above 3,000 to stay within the replay's bytes, and a prompt;
 *  where `run`, the newest 20 are one prompt's run of answers whose parts are 6,000 to 6,300
 *  characters, so the never-held newest screenful is all long parts. */
function longForm(prefix: string, first: number, run: boolean, seq?: number): Frame[] {
  const RUN = 20;
  const build = (scale: number): Frame[] =>
    Array.from({ length: MESSAGES }, (_, offset) => {
      const index = first + offset;
      const id = `${prefix}-${index}`;
      const [subject, key, step] = SUBJECTS[index % SUBJECTS.length];
      const inRun = run && offset >= MESSAGES - RUN;
      if (!inRun && offset % 2 === 1) {
        return frame(
          index,
          id,
          "user",
          [{ text: `Turn ${index}: why did ${subject} get slower?`, type: "text" }],
          seq ?? index + 1
        );
      }
      const target = inRun
        ? 6_090 + ((index * 37) % 211)
        : 3_090 + Math.floor(scale * ((index * 37) % 3_211));
      return frame(
        index,
        id,
        "assistant",
        [
          {
            text:
              run && SHORT_TOP && offset < 20 ? shortReasoning(index) : reasoning(index, target),
            type: "reasoning",
          },
          {
            text: `The \`${step}\` step of ${subject} runs past \`${key}\` and retries. Raise \`${key}\` to ${400 + ((index * 37) % 800)}.`,
            type: "text",
          },
        ],
        seq ?? index + 1
      );
    });
  for (let scale = 1; scale > 0; scale -= 0.02) {
    const frames = build(scale);
    if (Buffer.byteLength(JSON.stringify(frames)) <= BYTES - 2_048) return frames;
  }
  throw new Error("the long form does not fit the replay's bytes");
}

/** The long-newest form (replay N), the largest case of the newest screenful: one prompt and a
 *  run of 20 answers that share as many reasoning parts of about `LONG_REASONING` characters as the
 *  replay's bytes hold, several to a message, the newest message first. Its earlier turns are only
 *  on the page that "Load earlier turns" adds, in replay L's form. */
function longNewestForm(prefix: string, first: number): Frame[] {
  const RUN = 20;
  const build = (parts: number): Frame[] =>
    Array.from({ length: RUN + 1 }, (_, offset) => {
      const index = first + offset;
      const id = `${prefix}-${index}`;
      const [subject, key, step] = SUBJECTS[index % SUBJECTS.length];
      if (offset === 0) {
        return frame(
          index,
          id,
          "user",
          [{ text: `Turn ${index}: why did ${subject} get slower?`, type: "text" }],
          index + 1
        );
      }
      const place = RUN - offset;
      const count = Math.floor(parts / RUN) + (place < parts % RUN ? 1 : 0);
      const reasoningParts = Array.from({ length: count }, (_, part) => ({
        text: reasoning(index + part * 1_000, LONG_REASONING),
        type: "reasoning" as const,
      }));
      const answerPart = {
        text: `The \`${step}\` step of ${subject} runs past \`${key}\` and retries. Raise \`${key}\` to ${400 + ((index * 37) % 800)}.`,
        type: "text" as const,
      };
      return frame(index, id, "assistant", [...reasoningParts, answerPart], index + 1);
    });
  for (let parts = 3 * RUN; parts >= RUN; parts--) {
    const frames = build(parts);
    if (Buffer.byteLength(JSON.stringify(frames)) <= BYTES - 2_048) return frames;
  }
  throw new Error("the long-newest form does not fit the replay's bytes");
}

const ANSWER_CHARS = FORM === "under" ? fittedAnswerChars() : 0;
const replayFrames =
  FORM === "under"
    ? underForm("r", MESSAGES, ANSWER_CHARS, STEP === "7")
    : FORM === "long-newest"
      ? longNewestForm("r", MESSAGES)
      : longForm("r", MESSAGES, true);
const historyFrames =
  FORM === "under"
    ? underForm("h", 0, ANSWER_CHARS, false, AGENT_STREAM_TRANSCRIPT_SEQ)
    : longForm("h", 0, false, AGENT_STREAM_TRANSCRIPT_SEQ);
const historyIds = historyFrames.map((each) => each.message.id);
/** How many messages the replay holds: 200, or 21 in replay N. */
const REPLAY_MESSAGES = replayFrames.length;
const NEWEST = replayFrames[replayFrames.length - 1].message.id;
/** The replay's oldest assistant message, whose part step (7) presses at the top. */
const OLDEST = replayFrames.find((each) => each.message.role === "assistant")?.message.id ?? NEWEST;
/** The newest 20 turns, which the view never holds: when each one's reasoning first draws formatted. */
const WATCHED = replayFrames.slice(-20).map((each) => each.message.id);
/** What `installProbe` is given in every test. */
const PROBE = {
  cursor: CURSOR,
  ids: historyIds,
  sixSplit: SIX_SPLIT,
  styleSplit: STYLE_SPLIT,
  watched: WATCHED,
  readLandingWords: STEP === "6",
};

type Sample = {
  at: number;
  painted?: number;
  messages: number;
  reasoningOpen: number;
  held: number;
  pending: number;
  visible: number;
  visiblePending: number;
  firstVisible: string;
  lastVisible: string;
  history: number;
  /** Held blocks that hold none of their words yet (`DeferredWords`). */
  heldEmpty: number;
  landingText?: Record<string, string>;
};

type Press = {
  kind: "fold" | "open";
  start: number;
  frameAt?: number;
  painted?: number;
  split?: SplitReading;
};

/** From a press to the end of the commit it makes (its effects included), the forced layouts of
 *  the page's scripts in that span, and from that commit's end to the painted frame. Where the
 *  probe splits style (`REASONING_TIMING_STYLE_SPLIT`), also the style and the layout it forces at
 *  the commit's end, and in the span after it the page's ResizeObserver callbacks, the entries
 *  they were given, the elements the page's observers watch, and the page's own forced layouts. */
type SplitReading = {
  commitMs: number | null;
  forcedMs: number;
  forcedReads: number;
  paintMs: number | null;
  styleMs: number | null;
  layoutMs: number | null;
  observerMs: number;
  observerCalls: number;
  observerEntries: number;
  observedElements: number;
  paintForcedMs: number;
  /** Each mutation batch on the page after the commit's end (a later commit), with the layout
   *  the probe forced at it, and how many times each counted component rendered before and after
   *  the commit's end (`__countRender`, which only a counting build calls). */
  batches: { at: number; records: number; attributes: string[]; forcedMs: number }[];
  renders: Record<string, { inCommit: number; after: number }>;
  /** After the commit's end: each stretch over 20 ms in which no message of the probe's ping loop
   *  arrived, and whether a frame callback ran just before it (so the stretch is that frame's
   *  style, layout and paint) or not (a script task); and each frame, with the time from its
   *  callback to the first message after it (its rendering). */
  blocks: { at: number; took: number; afterFrame: boolean }[];
  frames: { at: number; rendering: number | null }[];
  /** Each read over 20 ms in the commit or after it to the paint, with its stack. */
  slowReads: { at: number; took: number; stack: string }[];
};

type Probe = {
  samples: Sample[];
  historyResponseEnd: number | null;
  marks: { name: string; context: Record<string, unknown>; at: number }[];
  press: Press | null;
  presses: Press[];
  send: { text: string; start?: number; frameAt?: number; painted?: number } | null;
  /** A scroll stop's landing: the element under the middle of the box and each of its ancestors
   *  up to its turn, each with its top there, and the largest move of the top of the first of them
   *  still on the page, read once a frame until the first frame with no body pending in the box
   *  (`settled`). */
  watch: {
    chain: { element: Element; top: number }[];
    worst: number;
    /** Each element of `chain` described, and the one the worst frame read, by its place. */
    described?: string[];
    worstAt?: number;
    /** Frames in which no element of `chain` was still on the page. */
    lost?: number;
    frames: number;
    formatted?: number;
    settled?: number;
    started?: number;
    /** Where set, the window's first frame is the first with this many turns of the earlier page
     *  in the thread and no held block empty, rather than the stop's formatted frame. */
    until?: number;
    /** The frame count at the first frame, and how many frames the window runs past it and past
     *  its start, at least. */
    formattedFrame?: number;
    afterFirst?: number;
    atLeast?: number;
    /** Where set, the window also waits for a frame with no held block within two viewport
     *  heights of the viewport (the nearness margin), so the swaps of the parts near the reader
     *  are inside it. */
    clearNear?: boolean;
    landingOffset?: number;
    lastOffset?: number;
    offsetSamples?: number;
    pendingNear?: string[];
  } | null;
  /** When each of the newest turns' reasoning first drew formatted, by turn id. */
  formattedAt: Record<string, number>;
  /** When the page posted to a worker, and when a worker answered. */
  workerPosts: number[];
  workerAnswers: number[];
  /** Every long animation frame the browser reports (the Long Animation Frames API). */
  loaf: Loaf[];
  /** The earlier page's split, open from just before the press: each forced layout of the page's
   *  own scripts, and when the commit that put the page's turns in had run its effects. */
  split: {
    reads: { at: number; took: number; stack?: string }[];
    observers: { at: number; took: number; entries: number }[];
    batches?: { at: number; records: number; attributes: string[]; forcedMs: number }[];
    pings?: number[];
    frames?: { at: number; rendered?: number }[];
    renders?: { name: string; at: number }[];
    stopBatches?: () => void;
    commitEnd?: number;
    styleMs?: number;
    layoutMs?: number;
    /** Each DOM call of the page's while the split is open (`REASONING_TIMING_SIX_SPLIT`), and
     *  each `Response.json()` with the time to its answer. */
    dom?: { kind: string; at: number; took: number; connected: boolean }[];
    json?: { at: number; took: number }[];
  } | null;
  /** Where set, forces style and then layout at a split's commit end, each timed. */
  styleSplit: boolean;
  atCommitEnd: (split: NonNullable<Probe["split"]>) => void;
  /** The counting build's hook: each render of a counted component while a split is open. */
  countRender: (name: string) => void;
  /** Closes the split a press or a Send opened and reads it. */
  readSplit: (start: number, painted: number | undefined) => SplitReading | null;
  openSplit?: () => void;
  openPressSplit?: (selector: string) => void;
  /** Frames the probe has read, one a frame. */
  frame: number;
  /** When each frame's read ran, one a frame: the start of that frame's rendering. */
  frameTimes: number[];
  /** The reader's own scroll: open from a wheel until two frames pass with no scroll, the frame
   *  count of its last wheel, and whether this frame has seen a scroll. */
  readers: {
    open: boolean;
    moved: boolean;
    still: number;
    input: { at: number; frame: number } | null;
  };
  /** Called in the frame the reader's own scroll ends (`readers` closes). */
  scrollEnded: (() => void) | null;
  /** Logs each scroll write of the page's own on `box` (its `scrollTop` setter, `scrollTo` and
   *  `scrollBy`) to `record`, as it is made. */
  watchWrites: (box: HTMLElement, record: (write: PageWrite) => void) => void;
  /** Whether a scroll event now follows a write `watchWrites` logged: a write's scroll event fires
   *  in the scroll steps of the frame after it, before the probe reads that frame. */
  pageScrolled: () => boolean;
  /** Where set, the first frame from `since` with turns inside the viewport and no element inside
   *  it carrying `data-markdown-pending`, a held block included: when the probe read it (`at`),
   *  and after its paint (`painted`). */
  clear: { since: number; at?: number; painted?: number } | null;
};

type Loaf = {
  startTime: number;
  duration: number;
  renderStart: number;
  styleAndLayoutStart: number;
  scripts: {
    invoker: string;
    name: string;
    url: string;
    at: number;
    duration: number;
    forced: number;
  }[];
};

/** A scroll write of the page's own: when, by how much, how many frames after the reader's last
 *  wheel, and whether the reader's scroll may still have been moving then (a scroll in that frame
 *  or the one before it, inside the window a wheel opened). */
type PageWrite = {
  at: number;
  by: number;
  sinceWheel: number | null;
  sinceWheelMs?: number;
  inside: boolean;
};

type WordReading = {
  turn: string;
  letters: string;
  start: number;
  end: number | null;
  sampledY: number;
  foundBy: "node" | "letters" | null;
  formatted: {
    part: string;
    position: "turn-above" | "same-turn-above" | "contains-letter" | "below";
    aboveLetterPxAtEnd: number | null;
  }[];
};

type FlingWords = Record<"readingLine" | "middle", WordReading | null>;

type EndOfWheel = {
  at: number;
  held: string[];
  top: number | null;
  destination: { id: string; top: number } | null;
};

/** A fling's split: the page's own scroll writes on the thread, its scroll events (each with
 *  whether it followed such a write), the wheels and each change of an open reasoning block's
 *  height, by `performance.now()`; the held parts at the first wheel, and at each end of the
 *  reader's scroll. */
type FlingLog = {
  writes: PageWrite[];
  scrolls: { at: number; page: boolean }[];
  wheels: number[];
  resizes: { at: number; by: number; held: boolean }[];
  heldAtFirstWheel: string[] | null;
  ends: EndOfWheel[];
  /** Each frame from the first wheel with a part above the reader's turn whose body waits on its
   *  parse (pending and not held), by its turn's id and its place in that turn. */
  pendingAbove: { at: number; parts: string[] }[];
};

/** A sweep's log: the page's own scroll writes on the thread, the state at its last input, and
 *  where that input landed. */
type SweepLog = {
  heightBefore: number;
  heldBefore: number;
  scrollTopBefore: number;
  scripted: boolean;
  writes: PageWrite[];
  last: { at: number; held: number; pendingInView: number; queue: number } | null;
  /** The last input's landing: its last scroll of the reader's own, or the input itself where no
   *  such scroll followed it. */
  landed: number | null;
  mark: () => void;
  /** The probe's frame count at each input. */
  wheelFrames: number[];
};

declare global {
  interface Window {
    __paintedTurn?: { frames: number; middleWorst: number; stop: () => void; worst: number };
    __reasoningTiming: Probe;
    __flingLog?: FlingLog;
    __flingWords?: (end: EndOfWheel) => FlingWords;
    __sweepLog?: SweepLog;
  }
}

/** Installed before the page's own scripts: it keeps each timing mark the page sends (by wrapping
 *  the RUM SDK's `addAction` where the SDK defines its global), each press of the newest
 *  reasoning part's toggle, the response end of the history read of the page before `cursor`,
 *  and the thread's state once a frame. It is serialized into the page, so it names nothing
 *  outside itself. */
function installProbe({
  cursor,
  ids,
  sixSplit,
  styleSplit,
  watched,
  readLandingWords,
}: {
  cursor: string;
  ids: string[];
  sixSplit: boolean;
  styleSplit: boolean;
  watched: string[];
  readLandingWords: boolean;
}): void {
  const probe: Probe = {
    formattedAt: {},
    historyResponseEnd: null,
    marks: [],
    press: null,
    presses: [],
    samples: [],
    send: null,
    frame: 0,
    frameTimes: [],
    readers: { input: null, moved: false, open: false, still: 0 },
    scrollEnded: null,
    watchWrites: () => {},
    pageScrolled: () => false,
    clear: null,
    split: null,
    styleSplit,
    atCommitEnd: () => {},
    countRender: () => {},
    readSplit: () => null,
    watch: null,
    workerAnswers: [],
    loaf: [],
    workerPosts: [],
  };
  window.__reasoningTiming = probe;
  // The reader's own scroll as `readers-scroll.ts` reads it: a wheel opens it, any scroll keeps it
  // moving, and it is over at the second frame with none (counted in `read` below). A page write
  // counts as inside it from the reader's input until that frame.
  window.addEventListener(
    "wheel",
    () => {
      const readers = probe.readers;
      readers.input = { at: performance.now(), frame: probe.frame };
      readers.moved = true;
      if (!readers.open) {
        readers.open = true;
        readers.still = 0;
      }
    },
    { capture: true, passive: true }
  );
  window.addEventListener(
    "scroll",
    () => {
      if (probe.readers.open) probe.readers.moved = true;
    },
    { capture: true, passive: true }
  );
  // The probe's frame count at the page's last scroll write that `watchWrites` logged.
  let wroteFrame = Number.NEGATIVE_INFINITY;
  probe.pageScrolled = () => probe.frame - wroteFrame <= 1;
  probe.watchWrites = (box, record) => {
    const native = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
    if (native?.get === undefined || native.set === undefined) throw new Error("no scrollTop");
    const { get, set } = native;
    const { scrollBy, scrollTo } = Element.prototype;
    const wrote = (by: number) => {
      const readers = probe.readers;
      if (by !== 0) wroteFrame = probe.frame;
      record({
        at: performance.now(),
        by,
        inside: readers.open,
        sinceWheel: readers.input === null ? null : probe.frame - readers.input.frame,
      });
    };
    // `scrollTo` and `scrollBy` take an options object or an x and a y.
    const vertical = ([first, y]: unknown[]): number | undefined => {
      if (typeof first === "object" && first !== null) {
        return "top" in first && typeof first.top === "number" ? first.top : undefined;
      }
      return typeof y === "number" ? y : undefined;
    };
    Object.defineProperty(box, "scrollTop", {
      configurable: true,
      get() {
        return get.call(this);
      },
      set(value: number) {
        wrote(value - (get.call(this) as number));
        set.call(this, value);
      },
    });
    Object.defineProperty(box, "scrollTo", {
      configurable: true,
      value(this: HTMLElement, ...args: unknown[]) {
        const top = vertical(args);
        if (top !== undefined) wrote(top - (get.call(this) as number));
        Reflect.apply(scrollTo, this, args);
      },
    });
    Object.defineProperty(box, "scrollBy", {
      configurable: true,
      value(this: HTMLElement, ...args: unknown[]) {
        const by = vertical(args);
        if (by !== undefined) wrote(by);
        Reflect.apply(scrollBy, this, args);
      },
    });
  };
  const NativeWorker = window.Worker;
  window.Worker = class extends NativeWorker {
    constructor(url: string | URL, options?: WorkerOptions) {
      super(url, options);
      this.addEventListener("message", () => probe.workerAnswers.push(performance.now()));
    }
    override postMessage(
      message: unknown,
      transfer?: Transferable[] | StructuredSerializeOptions
    ): void {
      probe.workerPosts.push(performance.now());
      super.postMessage(message, transfer as Transferable[]);
    }
  };
  // While a split is open, each layout read of the page's own scripts that took over 0.2 ms: a
  // read that took that long laid the page out (a forced layout). The probe's own reads are left
  // out (`probing`).
  let probing = false;
  const timed = (owner: object, name: string, getter: boolean): void => {
    const descriptor = Object.getOwnPropertyDescriptor(owner, name);
    if (descriptor === undefined) return;
    const native = getter ? descriptor.get : descriptor.value;
    if (typeof native !== "function") return;
    const wrapped = function (this: unknown, ...args: unknown[]) {
      if (probe.split === null || probing) return native.apply(this, args);
      const start = performance.now();
      const value = native.apply(this, args);
      const took = performance.now() - start;
      // A read over 20 ms carries its stack, so the log names its caller (the build's hidden
      // source maps place each frame).
      if (took > 0.2)
        probe.split.reads.push({
          at: start,
          took,
          ...(took > (sixSplit ? 5 : 20) ? { stack: new Error().stack } : {}),
        });
      return value;
    };
    Object.defineProperty(
      owner,
      name,
      getter ? { ...descriptor, get: wrapped } : { ...descriptor, value: wrapped }
    );
  };
  for (const name of ["getBoundingClientRect", "getClientRects"])
    timed(Element.prototype, name, false);
  if (sixSplit) {
    // Each DOM call that builds or inserts nodes while the earlier page's split is open, so the
    // split can tell the commit's DOM work from the script before it.
    const counted = (owner: object, name: string, kind: string, setter = false): void => {
      const descriptor = Object.getOwnPropertyDescriptor(owner, name);
      if (descriptor === undefined) return;
      const native = setter ? descriptor.set : descriptor.value;
      if (typeof native !== "function") return;
      const wrapped = function (this: unknown, ...args: unknown[]) {
        const split = probe.split;
        if (split === null || probing) return native.apply(this, args);
        const start = performance.now();
        const value = native.apply(this, args);
        split.dom ??= [];
        split.dom.push({
          at: start,
          connected: this instanceof Node && this.isConnected,
          kind,
          took: performance.now() - start,
        });
        return value;
      };
      Object.defineProperty(
        owner,
        name,
        setter ? { ...descriptor, set: wrapped } : { ...descriptor, value: wrapped }
      );
    };
    counted(Document.prototype, "createElement", "createElement");
    counted(Document.prototype, "createTextNode", "createTextNode");
    counted(Node.prototype, "appendChild", "insert");
    counted(Node.prototype, "insertBefore", "insert");
    counted(Node.prototype, "textContent", "text", true);
    counted(Element.prototype, "setAttribute", "setAttribute");
    const json = Response.prototype.json;
    Response.prototype.json = function (this: Response) {
      const start = performance.now();
      const answer = json.call(this);
      void answer.then(() => {
        const split = probe.split;
        if (split === null) return;
        split.json ??= [];
        split.json.push({ at: start, took: performance.now() - start });
      });
      return answer;
    };
  }
  timed(Document.prototype, "elementFromPoint", false);
  for (const name of ["scrollTop", "scrollHeight", "clientHeight", "clientWidth"])
    timed(Element.prototype, name, true);
  for (const name of ["offsetTop", "offsetHeight", "offsetWidth"])
    timed(HTMLElement.prototype, name, true);
  // Where the probe splits style: each ResizeObserver callback of the page while a split is open,
  // with its entries, and the elements every observer of the page watches.
  const observing = new Set<{ watched: Set<Element> }>();
  const NativeObserver = window.ResizeObserver;
  if (styleSplit)
    window.ResizeObserver = class extends NativeObserver {
      readonly watched = new Set<Element>();
      constructor(callback: ResizeObserverCallback) {
        super((entries, observer) => {
          const start = performance.now();
          try {
            callback(entries, observer);
          } finally {
            probe.split?.observers.push({
              at: start,
              entries: entries.length,
              took: performance.now() - start,
            });
          }
        });
        observing.add(this);
      }
      override observe(target: Element, options?: ResizeObserverOptions): void {
        this.watched.add(target);
        super.observe(target, options);
      }
      override unobserve(target: Element): void {
        this.watched.delete(target);
        super.unobserve(target);
      }
      override disconnect(): void {
        this.watched.clear();
        super.disconnect();
      }
    };
  probe.atCommitEnd = (split) => {
    if (!probe.styleSplit) return;
    probing = true;
    const start = performance.now();
    getComputedStyle(document.documentElement).getPropertyValue("color");
    const styled = performance.now();
    void document.documentElement.offsetHeight;
    split.styleMs = styled - start;
    split.layoutMs = performance.now() - styled;
    probing = false;
    const batches: NonNullable<typeof split.batches> = [];
    split.batches = batches;
    const later = new MutationObserver((records) => {
      const at = performance.now();
      probing = true;
      void document.documentElement.offsetHeight;
      probing = false;
      const attributes = new Set<string>();
      for (const record of records) {
        if (record.type === "attributes" && attributes.size < 6) {
          const target = record.target as Element;
          attributes.add(
            `${target.getAttribute("data-testid") ?? target.tagName.toLowerCase()}[${record.attributeName}]`
          );
        }
      }
      batches.push({
        at,
        attributes: [...attributes],
        forcedMs: performance.now() - at,
        records: records.length,
      });
    });
    later.observe(document.documentElement, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    const pings: number[] = [];
    const frames: { at: number; rendered?: number }[] = [];
    split.pings = pings;
    split.frames = frames;
    let open = true;
    const ping = new MessageChannel();
    ping.port1.onmessage = () => {
      pings.push(performance.now());
      const frame = frames.at(-1);
      if (frame !== undefined && frame.rendered === undefined) frame.rendered = pings.at(-1);
      if (open) ping.port2.postMessage(null);
    };
    ping.port2.postMessage(null);
    const onFrame = () => {
      frames.push({ at: performance.now() });
      if (open) requestAnimationFrame(onFrame);
    };
    requestAnimationFrame(onFrame);
    split.stopBatches = () => {
      later.disconnect();
      open = false;
    };
  };
  (window as unknown as { __countRender: (name: string) => void }).__countRender = (name) => {
    const split = probe.split;
    if (split === null) return;
    split.renders ??= [];
    split.renders.push({ at: performance.now(), name });
  };
  probe.readSplit = (start, painted) => {
    const split = probe.split;
    probe.split = null;
    if (split === null) return null;
    split.stopBatches?.();
    const commitEnd = split.commitEnd ?? null;
    const renders: Record<string, { inCommit: number; after: number }> = {};
    for (const render of split.renders ?? []) {
      renders[render.name] ??= { after: 0, inCommit: 0 };
      const counts = renders[render.name];
      if (commitEnd !== null && render.at >= commitEnd) counts.after++;
      else counts.inCommit++;
    }
    const batches = (split.batches ?? [])
      .filter((batch) => painted === undefined || batch.at < painted)
      .map((batch) => ({ ...batch, at: commitEnd === null ? batch.at : batch.at - commitEnd }));
    const origin = commitEnd ?? 0;
    const until = painted ?? Number.POSITIVE_INFINITY;
    const pings = [origin, ...(split.pings ?? []).filter((at) => at <= until)];
    const frameAts = (split.frames ?? []).filter((frame) => frame.at <= until);
    const blocks: SplitReading["blocks"] = [];
    for (let index = 1; index < pings.length; index++) {
      const took = pings[index] - pings[index - 1];
      if (took <= 20) continue;
      const afterFrame = frameAts.some(
        (frame) => frame.at >= pings[index - 1] && frame.at < pings[index]
      );
      blocks.push({ afterFrame, at: pings[index - 1] - origin, took });
    }
    const frames = frameAts.map((frame) => ({
      at: frame.at - origin,
      rendering: frame.rendered === undefined ? null : frame.rendered - frame.at,
    }));
    const inCommit = split.reads.filter(
      (read) => read.at >= start && (commitEnd === null || read.at < commitEnd)
    );
    const after = commitEnd !== null && painted !== undefined;
    const inPaint = after
      ? split.reads.filter((read) => read.at >= commitEnd && read.at < painted)
      : [];
    const observers = after
      ? split.observers.filter((each) => each.at >= commitEnd && each.at < painted)
      : [];
    let observedElements = 0;
    for (const observer of observing) observedElements += observer.watched.size;
    return {
      commitMs: commitEnd === null ? null : commitEnd - start,
      forcedMs: inCommit.reduce((sum, read) => sum + read.took, 0),
      forcedReads: inCommit.length,
      layoutMs: split.layoutMs ?? null,
      observedElements,
      observerCalls: observers.length,
      observerEntries: observers.reduce((most, each) => Math.max(most, each.entries), 0),
      observerMs: observers.reduce((sum, each) => sum + each.took, 0),
      paintForcedMs: inPaint.reduce((sum, read) => sum + read.took, 0),
      paintMs: commitEnd === null || painted === undefined ? null : painted - commitEnd,
      styleMs: split.styleMs ?? null,
      batches,
      blocks,
      frames,
      renders,
      slowReads: [...inCommit, ...inPaint].flatMap((read) =>
        read.stack === undefined
          ? []
          : [{ at: read.at - start, stack: read.stack, took: read.took }]
      ),
    };
  };
  probe.openPressSplit = (selector) => {
    const toggle = document.querySelector(selector);
    if (toggle === null) return;
    const split: NonNullable<Probe["split"]> = { observers: [], reads: [] };
    probe.split = split;
    const observer = new MutationObserver(() => {
      split.commitEnd = performance.now();
      observer.disconnect();
      probe.atCommitEnd(split);
    });
    observer.observe(toggle, { attributeFilter: ["aria-expanded"], attributes: true });
  };
  probe.openSplit = () => {
    const thread = document.querySelector('[data-testid="agent-thread"]');
    if (thread === null) return;
    const split: NonNullable<Probe["split"]> = { observers: [], reads: [] };
    probe.split = split;
    const observer = new MutationObserver(() => {
      for (const turn of thread.querySelectorAll("[data-message-id]")) {
        if (wanted.has(turn.getAttribute("data-message-id") ?? "")) {
          split.commitEnd = performance.now();
          observer.disconnect();
          if (sixSplit) probe.atCommitEnd(split);
          return;
        }
      }
    });
    observer.observe(thread, { childList: true, subtree: true });
  };
  const newestTurns = new Set(watched);
  // The reasoning part the reader last pressed the toggle of, whose words the frames read.
  let pressedPart: Element | null = null;
  window.addEventListener(
    "pointerdown",
    (event) => {
      const target = event.target as Element | null;
      const button = target?.closest("button");
      if (
        probe.send !== null &&
        probe.send.start === undefined &&
        button?.textContent?.trim() === "Send"
      ) {
        probe.send.start = event.timeStamp;
      }
      const toggle = target?.closest(
        '[data-testid="agent-reasoning"] [data-testid="agent-reasoning-toggle"]'
      );
      if (toggle == null) return;
      pressedPart = toggle.closest('[data-testid="agent-reasoning"]');
      const kind = toggle.getAttribute("aria-expanded") === "true" ? "fold" : "open";
      probe.press = { kind, start: event.timeStamp };
    },
    true
  );
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries() as PerformanceResourceTiming[]) {
      // The view's own probe of the path (`?before=probe`) shares it: the press's read is the one
      // of the page before the replay's cursor.
      const url = new URL(entry.name);
      if (url.pathname.endsWith("/stream/history") && url.searchParams.get("before") === cursor) {
        probe.historyResponseEnd = entry.responseEnd;
      }
    }
  }).observe({ type: "resource" });
  try {
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as unknown as (Omit<Loaf, "scripts"> & {
        scripts: {
          invoker: string;
          sourceFunctionName: string;
          sourceURL: string;
          sourceCharPosition: number;
          duration: number;
          forcedStyleAndLayoutDuration: number;
        }[];
      })[]) {
        probe.loaf.push({
          duration: entry.duration,
          renderStart: entry.renderStart,
          scripts: entry.scripts.map((script) => ({
            at: script.sourceCharPosition,
            duration: script.duration,
            forced: script.forcedStyleAndLayoutDuration,
            invoker: script.invoker,
            name: script.sourceFunctionName,
            url: script.sourceURL.split("/").pop() ?? "",
          })),
          startTime: entry.startTime,
          styleAndLayoutStart: entry.styleAndLayoutStart,
        });
      }
    }).observe({ buffered: true, type: "long-animation-frame" });
  } catch {
    // No Long Animation Frames API: the split below reads none.
  }
  let rum: { addAction: (name: string, context: Record<string, unknown>) => void } | undefined;
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => rum,
    set(api) {
      const add = api.addAction;
      api.addAction = (name: string, context: Record<string, unknown>) => {
        probe.marks.push({ at: performance.now(), context, name });
        return add(name, context);
      };
      rum = api;
    },
  });
  const wanted = new Set(ids);
  const afterPaint = (record: { painted?: number }) => {
    const channel = new MessageChannel();
    channel.port1.onmessage = () => {
      record.painted = performance.now();
    };
    channel.port2.postMessage(null);
  };
  let last = "";
  let recordedLanding = false;
  const read = (): void => {
    probing = true;
    probe.frame += 1;
    probe.frameTimes.push(performance.now());
    const readers = probe.readers;
    if (readers.open) {
      readers.still = readers.moved ? 0 : readers.still + 1;
      readers.moved = false;
      if (readers.still >= 2) {
        readers.open = false;
        probe.scrollEnded?.();
      }
    }
    const sent = probe.send;
    if (sent !== null && sent.start !== undefined && sent.frameAt === undefined) {
      const turns = document.querySelectorAll('[data-testid="agent-thread"] [data-message-id]');
      for (let index = turns.length - 1; index >= Math.max(0, turns.length - 3); index--) {
        if ((turns[index].textContent ?? "").includes(sent.text)) {
          sent.frameAt = performance.now();
          afterPaint(sent);
          break;
        }
      }
    }
    const pressed = probe.press;
    if (pressed !== null) {
      const words = pressedPart?.querySelector(".dispatch-markdown") ?? null;
      const shown = words !== null && (words.textContent ?? "").length > 0;
      if (shown === (pressed.kind === "open")) {
        pressed.frameAt = performance.now();
        probe.presses.push(pressed);
        probe.press = null;
        afterPaint(pressed);
      }
    }
    const thread = document.querySelector('[data-testid="agent-thread"]');
    const sample: Sample = {
      at: performance.now(),
      firstVisible: "",
      held: 0,
      heldEmpty: 0,
      history: 0,
      lastVisible: "",
      messages: 0,
      pending: 0,
      reasoningOpen: 0,
      visible: 0,
      visiblePending: 0,
    };
    if (thread !== null) {
      const box = thread.getBoundingClientRect();
      const turns = thread.querySelectorAll("[data-message-id]");
      sample.messages = turns.length;
      for (const turn of turns) {
        const id = turn.getAttribute("data-message-id") ?? "";
        if (wanted.has(id)) sample.history++;
        if (
          newestTurns.has(id) &&
          probe.formattedAt[id] === undefined &&
          turn.querySelector(
            '[data-testid="agent-reasoning"] .dispatch-markdown:not([data-markdown-pending])'
          ) !== null
        ) {
          probe.formattedAt[id] = performance.now();
        }
      }
      if (readLandingWords && !recordedLanding && sample.history === wanted.size) {
        recordedLanding = true;
        sample.landingText = Object.fromEntries(
          [...turns].map((turn) => [turn.getAttribute("data-message-id"), turn.textContent ?? ""])
        );
      }
      sample.reasoningOpen = thread.querySelectorAll(
        '[data-testid="agent-reasoning"] .dispatch-markdown'
      ).length;
      sample.held = thread.querySelectorAll("[data-markdown-held]").length;
      sample.pending = thread.querySelectorAll("[data-markdown-pending]").length;
      for (const block of thread.querySelectorAll("[data-markdown-held]")) {
        if (!block.hasChildNodes()) sample.heldEmpty++;
      }
      for (let index = turns.length - 1; index >= 0; index--) {
        const rect = turns[index].getBoundingClientRect();
        if (rect.bottom <= box.top) break;
        if (rect.top >= box.bottom) continue;
        const id = turns[index].getAttribute("data-message-id") ?? "";
        sample.visible++;
        if (sample.lastVisible === "") sample.lastVisible = id;
        sample.firstVisible = id;
        for (const body of turns[index].querySelectorAll("[data-markdown-pending]")) {
          const bodyRect = body.getBoundingClientRect();
          if (bodyRect.bottom > box.top && bodyRect.top < box.bottom) sample.visiblePending++;
        }
      }
      const watch = probe.watch;
      if (watch !== null && watch.settled === undefined) {
        const kept = watch.chain.find(({ element }) => element.isConnected);
        if (kept !== undefined) {
          const offset = kept.element.getBoundingClientRect().top - box.top;
          watch.lastOffset = offset;
          watch.offsetSamples = (watch.offsetSamples ?? 0) + 1;
          const moved = Math.abs(offset - kept.top);
          if (moved > watch.worst) watch.worstAt = watch.chain.indexOf(kept);
          watch.worst = Math.max(watch.worst, moved);
        } else {
          // Every element of the line is gone, as when the turn is drawn afresh: the turn found
          // again by its id is read in its place. Only then, since a hold of an element inside
          // the turn rightly moves the turn's own top when a part above that element grows.
          watch.lost = (watch.lost ?? 0) + 1;
          const first = watch.chain.at(-1);
          const id = first?.element.getAttribute("data-message-id");
          const turn = id == null ? null : thread.querySelector(`[data-message-id="${id}"]`);
          if (first !== undefined && turn !== null) {
            const offset = turn.getBoundingClientRect().top - box.top;
            watch.lastOffset = offset;
            watch.offsetSamples = (watch.offsetSamples ?? 0) + 1;
            watch.worst = Math.max(watch.worst, Math.abs(offset - first.top));
          }
        }
        if (watch.until === sample.history && watch.landingOffset === undefined) {
          watch.landingOffset = watch.lastOffset;
        }
        watch.frames++;
        // The window runs to its first frame (the stop's: no body on screen pending; the earlier
        // page's: the page's turns and every held part's words in), and on to the first frame at
        // or after it in which no body of the thread is pending other than a held one: no sooner
        // than `afterFirst` frames after that first frame, nor `atLeast` frames after its start.
        if (watch.formatted === undefined) {
          const first =
            watch.until !== undefined
              ? sample.history === watch.until && sample.heldEmpty === 0
              : sample.visible > 0 && sample.visiblePending === 0;
          if (first) {
            watch.formatted = performance.now();
            watch.formattedFrame = watch.frames;
          }
        }
        if (
          watch.clearNear === true &&
          probe.samples.some((draw) => draw.history === watch.until && draw.painted !== undefined)
        ) {
          watch.pendingNear = [...turns].flatMap((turn) => {
            const rect = turn.getBoundingClientRect();
            if (rect.bottom <= box.top - 2 * box.height || rect.top >= box.bottom + 2 * box.height)
              return [];
            return turn.querySelector("[data-markdown-pending]") === null
              ? []
              : [`${turn.getAttribute("data-message-id")}@${Math.round(rect.top - box.top)}`];
          });
        }
        if (
          watch.formatted !== undefined &&
          watch.frames - (watch.formattedFrame ?? 0) >= (watch.afterFirst ?? 0) &&
          watch.frames >= (watch.atLeast ?? 0) &&
          (watch.clearNear === true
            ? watch.pendingNear?.length === 0
            : thread.querySelectorAll(
                "[data-markdown-pending]:not([data-markdown-held]):not([data-turn-held] *)"
              ).length === 0)
        ) {
          watch.settled = performance.now();
        }
      }
    }
    const clear = probe.clear;
    if (
      clear !== null &&
      clear.at === undefined &&
      sample.visible > 0 &&
      sample.visiblePending === 0
    ) {
      clear.at = sample.at;
      afterPaint(clear);
    }
    const key = [
      sample.messages,
      sample.reasoningOpen,
      sample.held,
      sample.pending,
      sample.visible,
      sample.visiblePending,
      sample.firstVisible,
      sample.lastVisible,
      sample.history,
    ].join(",");
    if (key !== last) {
      last = key;
      probe.samples.push(sample);
      afterPaint(sample);
    }
    probing = false;
    requestAnimationFrame(read);
  };
  requestAnimationFrame(read);
}

type Load = {
  load: number;
  build: "a" | "b";
  firstScreenMarkMs: number | null;
  firstScreenMarkContext: Record<string, unknown> | null;
  visibleSettledMs: number | null;
  foldMs: number | null;
  openMs: number | null;
  responseToInDomMs: number | null;
  responseToVisibleSettledMs: number | null;
  /** The earlier page: from the history read's end to the first frame with the page's turns in the
   *  thread and every held block holding its words. */
  responseToWordsMs: number | null;
  /** The largest move of the reader's turn from the press of "Load earlier turns" to that frame. */
  wordsDriftPx: number | null;
  landingTextOK?: boolean;
  formattedWithin?: number | null;
  linePx?: number;
  landingOffsetPx?: number;
  landedOffsetPx?: number;
  lastOffsetPx?: number;
  pendingNear?: string[];
  /** The longest long animation frame from the page's frame to that frame; 0 where none was long. */
  wordsLongestFrameMs: number | null;
  splitCommitMs: number | null;
  splitForcedMs: number | null;
  splitPaintMs: number | null;
  stopsMs: (number | null)[];
  /** At each stop, the largest move of the top of the turn under the middle of the box, from the
   *  landing frame to the settled one; null where the turn left the page or nothing settled. */
  stopDriftsPx: (number | null)[];
  earlierStopMs: number | null;
  earlierStopDriftPx: number | null;
  sendMs: number | null;
  worstStopMs: number | null;
  worstDriftPx: number | null;
  messages: number;
  reasoningOpen: number;
  held: number;
  pending: number;
};

/** The 9th smallest of ten, or the value at the same rank for another count. */
function ninthOfTen(values: readonly (number | null)[]): number | null {
  const present = values.filter((value): value is number => value !== null).sort((a, b) => a - b);
  if (present.length !== values.length || present.length === 0) return null;
  return present[Math.min(present.length - 1, Math.ceil(present.length * 0.9) - 1)];
}

function median(values: readonly (number | null)[]): number | null {
  const present = values.filter((value): value is number => value !== null).sort((a, b) => a - b);
  if (present.length !== values.length || present.length === 0) return null;
  const middle = Math.floor(present.length / 2);
  return present.length % 2 === 1 ? present[middle] : (present[middle - 1] + present[middle]) / 2;
}

const ms = (value: number | null): string => (value === null ? "none" : `${value.toFixed(1)} ms`);

/** Step (7)'s bar for a press where the other build's same press took `against`: within 200 ms;
 *  in WebKit, where that press is itself over 200 ms, no slower than it. */
function pressBar(against: number | null, engine: string): number {
  return engine === "webkit" && against !== null && against > 200 ? against : 200;
}

/** Where set, a page's own trace lines (`LFTRACE`, which only a tracing build writes) are logged. */
const TRACE_CONSOLE = process.env.REASONING_TIMING_CONSOLE === "1";

function forwardTrace(page: Page): void {
  if (!TRACE_CONSOLE) return;
  page.on("console", (message) => {
    const text = message.text();
    if (text.startsWith("LFTRACE")) console.log(`REASONING-TIMING ${text}`);
  });
}

/** What the style split adds to a press's or a Send's log line, where the probe splits style. */
function afterCommit(split: SplitReading): string {
  if (!STYLE_SPLIT) return "";
  return `; at the commit's end the probe forced style ${ms(split.styleMs)} and layout ${ms(split.layoutMs)}; after it ${split.observerCalls} ResizeObserver callbacks took ${ms(split.observerMs)} (up to ${split.observerEntries} entries; the page's observers watch ${split.observedElements} elements), and the page's own forced layouts ${ms(split.paintForcedMs)}; later mutation batches ${split.batches.map((batch) => `+${batch.at.toFixed(0)} ms ${batch.records} records${batch.attributes.length === 0 ? "" : ` ${batch.attributes.join(" ")}`} layout ${ms(batch.forcedMs)}`).join(", ") || "none"}; renders (in the commit / after it) ${
    Object.entries(split.renders)
      .map(([name, counts]) => `${name} ${counts.inCommit}/${counts.after}`)
      .join(", ") || "none counted"
  }; stretches with no task over 20 ms ${split.blocks.map((block) => `+${block.at.toFixed(0)} ms for ${block.took.toFixed(0)} ms (${block.afterFrame ? "a frame's rendering" : "a script task"})`).join(", ") || "none"}; frames ${split.frames.map((frame) => `+${frame.at.toFixed(0)} ms rendering ${ms(frame.rendering)}`).join(", ") || "none"}`;
}

/** The same, as medians of `splits`, and the most entries any callback was given. */
function afterCommitMedian(splits: readonly SplitReading[]): string {
  if (!STYLE_SPLIT) return "";
  const of = (
    key: Exclude<keyof SplitReading, "batches" | "blocks" | "frames" | "renders" | "slowReads">
  ) => median(splits.map((split) => split[key]));
  return `; at the commit's end the probe forced style ${ms(of("styleMs"))} and layout ${ms(of("layoutMs"))}; after it ${of("observerCalls")} ResizeObserver callbacks took ${ms(of("observerMs"))} (up to ${Math.max(0, ...splits.map((split) => split.observerEntries))} entries; the page's observers watch ${of("observedElements")} elements), and the page's own forced layouts ${ms(of("paintForcedMs"))}`;
}

const KEYS = [
  "firstScreenMarkMs",
  "visibleSettledMs",
  "foldMs",
  "openMs",
  "responseToInDomMs",
  "responseToVisibleSettledMs",
  "responseToWordsMs",
  "wordsLongestFrameMs",
  "splitCommitMs",
  "splitForcedMs",
  "splitPaintMs",
  "worstStopMs",
  "earlierStopMs",
  "sendMs",
] as const;

/** Where the five scroll stops put the top of the thread's box, as fractions of its scroll range:
 *  spread back through the replay from the newest turns. */
const STOPS = [0.8, 0.6, 0.4, 0.2, 0.05];
/** Where the stop in the page of earlier turns puts the top of the box once that page is drawn
 *  above the replay: inside it. */
const EARLIER_STOP = 0.25;

/** Scrolls the thread to `fraction` of its range and answers the time from the scroll to the
 *  first painted frame in which no Markdown body in the box is pending, or null where none came
 *  within 15 s, and the largest move of the top of the turn under the middle of the box from the
 *  landing until that frame. */
async function stopAt(
  page: Page,
  fraction: number | null,
  change?: { label: string; run: () => Promise<void> }
): Promise<{ driftPx: number | null; settledMs: number | null }> {
  const scrolledAt = await page.evaluate((to) => {
    const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
    if (thread === null) throw new Error("no thread");
    const at = performance.now();
    if (to !== null)
      thread.scrollTop = Math.round((thread.scrollHeight - thread.clientHeight) * to);
    // What is under the middle of the box as the scroll lands, and where it stands: the reader's
    // line, which nothing the view draws afterwards may move. A point between two turns walks
    // down to the turn below.
    const box = thread.getBoundingClientRect();
    let under: Element | null = null;
    for (let step = 0; under === null && step <= 50; step++) {
      const hit = document.elementFromPoint(
        box.left + box.width / 2,
        box.top + box.height / 2 + step * 4
      );
      under = hit === null || hit.closest("[data-message-id]") === null ? null : hit;
    }
    const chain: { element: Element; top: number }[] = [];
    for (let node = under; node !== null; node = node.parentElement) {
      chain.push({ element: node, top: node.getBoundingClientRect().top - box.top });
      if (node.hasAttribute("data-message-id")) break;
    }
    const described = chain.map(({ element, top }) => {
      const attributes = [
        "data-testid",
        "data-message-id",
        "data-markdown-held",
        "data-markdown-pending",
      ]
        .filter((name) => element.hasAttribute(name))
        .map((name) => `${name}=${element.getAttribute(name)}`);
      return `${element.tagName.toLowerCase()}${attributes.length === 0 ? "" : `[${attributes.join(" ")}]`}@${top.toFixed(0)}`;
    });
    window.__reasoningTiming.watch =
      under === null ? null : { chain, described, frames: 0, worst: 0 };
    return at;
  }, fraction);
  await change?.run();
  if (STEP === "5") {
    const first = await page
      .waitForFunction(
        (since) => {
          const sample = window.__reasoningTiming.samples.find(
            (sample) =>
              sample.at >= since &&
              sample.visible > 0 &&
              sample.visiblePending === 0 &&
              sample.painted !== undefined
          );
          return sample?.painted === undefined ? false : { ms: sample.painted - since };
        },
        scrolledAt,
        { polling: "raf", timeout: BAR_MS + 750 }
      )
      .then((handle) => handle.jsonValue())
      .catch(() => null);
    await page.evaluate(() => {
      window.__reasoningTiming.watch = null;
    });
    return {
      driftPx: null,
      settledMs: typeof first === "object" && first !== null ? first.ms : null,
    };
  }
  const settledMs = await page
    .waitForFunction(
      (since) => {
        const samples = window.__reasoningTiming.samples;
        const last = samples.at(-1);
        if (last === undefined || last.at < since || last.visiblePending !== 0) return false;
        if (last.painted === undefined || performance.now() - last.at < 500) return false;
        const first = samples.find(
          (sample) => sample.at >= since && sample.visiblePending === 0 && sample.visible > 0
        );
        return first === undefined ? false : (first.painted ?? first.at) - since;
      },
      scrolledAt,
      { polling: 100, timeout: 15_000 }
    )
    .then((handle) => handle.jsonValue() as Promise<number>)
    .catch(() => null);
  await page
    .waitForFunction(() => window.__reasoningTiming.watch?.settled !== undefined, undefined, {
      polling: 100,
      timeout: 15_000,
    })
    .catch(() => undefined);
  const watch = await page.evaluate(() => {
    const taken = window.__reasoningTiming.watch;
    window.__reasoningTiming.watch = null;
    return taken === null
      ? null
      : {
          described: taken.described ?? [],
          formatted: taken.formatted,
          frames: taken.frames,
          settled: taken.settled,
          worst: taken.worst,
          worstAt: taken.worstAt,
        };
  });
  const driftPx =
    watch === null || watch.settled === undefined ? null : Math.round(watch.worst * 10) / 10;
  const since = (at: number | undefined) =>
    at === undefined ? "none" : `+${(at - scrolledAt).toFixed(0)} ms`;
  console.log(
    `REASONING-TIMING window at ${change?.label ?? fraction}: ${watch === null ? "no line" : `${watch.frames} frames, formatted ${since(watch.formatted)}, closed ${since(watch.settled)}`}, moved at most ${driftPx === null ? "none" : `${driftPx} px`}${watch === null || !STYLE_SPLIT ? "" : `; the line ${watch.described.join(" < ")}; the worst frame read element ${watch.worstAt ?? "none"}`}${TRACE_CONSOLE ? `; at ${scrolledAt.toFixed(1)}` : ""}`
  );
  return { driftPx, settledMs };
}

async function scrollStops(
  page: Page
): Promise<{ drifts: (number | null)[]; taken: (number | null)[] }> {
  const taken: (number | null)[] = [];
  const drifts: (number | null)[] = [];
  for (const stop of STOPS) {
    const { driftPx, settledMs } = await stopAt(page, stop);
    taken.push(settledMs);
    drifts.push(driftPx);
  }
  return { drifts, taken };
}

/** Waits until the thread holds `messages` turns, none of the bodies on screen is pending, and
 *  that has held for `quietMs`. */
async function settleOnScreen(page: Page, messages: number, quietMs: number, history = 0) {
  await page.waitForFunction(
    ({ count, quiet, pageTurns }) => {
      const last = window.__reasoningTiming.samples.at(-1);
      return (
        last !== undefined &&
        last.messages >= count &&
        last.history >= pageTurns &&
        last.visible > 0 &&
        last.visiblePending === 0 &&
        last.painted !== undefined &&
        performance.now() - last.at >= quiet
      );
    },
    { count: messages, pageTurns: history, quiet: quietMs },
    { polling: 250, timeout: 120_000 }
  );
}

/** Types `text` into the composer and presses Send, and answers the time from the press to the
 *  painted frame that shows the sent row, or null where none came within 15 s. */
/** Logs each read over 20 ms with its stack's frames, innermost first, one line a read. */
function logSlowReads(
  where: string,
  reads: readonly { at: number; took: number; stack: string }[]
): void {
  for (const read of reads) {
    const frames = read.stack
      .split("\n")
      .map((frame) => frame.trim())
      .filter((frame) => frame !== "" && !frame.startsWith("Error"));
    console.log(
      `REASONING-TIMING slow read ${where}: ${ms(read.took)} at +${ms(read.at)}: ${frames.slice(0, 14).join(" < ")}`
    );
  }
}

/** The split of the last Send `sendPress` timed: from the press to the end of the commit that
 *  draws the sent row (its effects included), the forced layouts in that span, and from that
 *  commit's end to the painted frame. */
let lastSendSplit: SplitReading | null = null;

async function sendPress(page: Page, text: string): Promise<number | null> {
  await page.evaluate((words) => {
    window.__reasoningTiming.send = { text: words };
  }, text);
  await page.getByTestId("agent-composer").locator("textarea").fill(text);
  await expect(page.getByRole("button", { name: "Send" })).toBeEnabled();
  await page.evaluate((words) => {
    const probe = window.__reasoningTiming;
    const thread = document.querySelector('[data-testid="agent-thread"]');
    if (thread === null) return;
    const split: NonNullable<Probe["split"]> = { observers: [], reads: [] };
    probe.split = split;
    const observer = new MutationObserver(() => {
      const turns = thread.querySelectorAll("[data-message-id]");
      for (let index = turns.length - 1; index >= Math.max(0, turns.length - 3); index--) {
        if ((turns[index].textContent ?? "").includes(words)) {
          split.commitEnd = performance.now();
          observer.disconnect();
          probe.atCommitEnd(split);
          return;
        }
      }
    });
    observer.observe(thread, { characterData: true, childList: true, subtree: true });
  }, text);
  await page.getByRole("button", { name: "Send" }).click();
  const took = await page
    .waitForFunction(
      () => {
        const sent = window.__reasoningTiming.send;
        return sent?.painted !== undefined && sent.start !== undefined
          ? sent.painted - sent.start
          : false;
      },
      undefined,
      { polling: 100, timeout: 15_000 }
    )
    .then((handle) => handle.jsonValue() as Promise<number>)
    .catch(() => null);
  lastSendSplit = await page.evaluate(() => {
    const probe = window.__reasoningTiming;
    const sent = probe.send;
    if (sent === null || sent.start === undefined) {
      probe.split = null;
      return null;
    }
    return probe.readSplit(sent.start, sent.painted);
  });
  return took;
}

/** Presses the newest reasoning part's toggle and answers the press as the probe timed it. */
async function press(page: Page, turn: string = NEWEST): Promise<Press> {
  const toggle = `[data-message-id="${turn}"] [data-testid="agent-reasoning"] [data-testid="agent-reasoning-toggle"]`;
  const before = await page.evaluate((selector) => {
    window.__reasoningTiming.openPressSplit?.(selector);
    return window.__reasoningTiming.presses.length;
  }, toggle);
  await page
    .locator(`[data-message-id="${turn}"] [data-testid="agent-reasoning"]`)
    .first()
    .getByTestId("agent-reasoning-toggle")
    .click();
  await page.waitForFunction(
    (count) => {
      const done = window.__reasoningTiming.presses;
      return done.length > count && done[count].painted !== undefined;
    },
    before,
    { polling: 100, timeout: 30_000 }
  );
  return page.evaluate((at) => {
    const probe = window.__reasoningTiming;
    const pressed = probe.presses[at];
    const split = probe.readSplit(pressed.start, pressed.painted);
    return split === null ? pressed : { ...pressed, split };
  }, before);
}

/** Scrolls the thread three quarters of a screen at a time, two frames apart, to its top or to its
 *  end, so every turn on the way comes near the reader. */
async function scrollThrough(
  page: Page,
  direction: "up" | "down",
  foldedId?: string
): Promise<number> {
  return page.evaluate(
    async ({ way, foldedId }) => {
      const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
      if (thread === null) throw new Error("no thread");
      const frames = () =>
        new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
        );
      const step = thread.clientHeight * 0.75;
      let watched = 0;
      const end = () => thread.scrollHeight - thread.clientHeight;
      if (way === "up") {
        while (thread.scrollTop > 0) {
          thread.scrollTop = Math.max(0, thread.scrollTop - step);
          await frames();
          if (foldedId !== undefined) {
            const turn = thread.querySelector(`[data-message-id="${foldedId}"]`);
            const top = turn?.getBoundingClientRect().top;
            const box = thread.getBoundingClientRect();
            if (top !== undefined && top >= box.top && top < box.bottom) {
              const toggle = turn?.querySelector('[data-testid="agent-reasoning-toggle"]');
              watched = toggle?.getAttribute("aria-expanded") === "false" ? 1 : -1;
            }
          }
        }
      } else {
        while (thread.scrollTop < end() - 1) {
          thread.scrollTop = Math.min(end(), thread.scrollTop + step);
          await frames();
        }
      }
      return watched;
    },
    { way: direction, foldedId }
  );
}

/** Waits until no Send of the reader's is still held (`data-send-held`, a row not yet saved) and
 *  the thread has then held still for ten frames: a Send whose write lands takes the view to the
 *  live end (`useLiveFollow`'s own send), so a scroll read before that would be undone by it. */
async function sendLanded(page: Page): Promise<void> {
  await page.waitForFunction(
    () => {
      const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
      const box = window as unknown as { __still?: { frames: number; top: number } };
      if (thread === null || thread.querySelector("[data-send-held]") !== null) {
        box.__still = undefined;
        return false;
      }
      if (box.__still === undefined || box.__still.top !== thread.scrollTop) {
        box.__still = { frames: 0, top: thread.scrollTop };
        return false;
      }
      box.__still.frames += 1;
      return box.__still.frames >= 10;
    },
    undefined,
    { polling: "raf", timeout: 30_000 }
  );
  await page.evaluate(() => {
    (window as unknown as { __still?: unknown }).__still = undefined;
  });
}

/** Scrolls the thread so that the turn `id` is at its top, then waits until that turn's reasoning
 *  part carries no `data-markdown-pending`, a held block included. A Send just before can take the
 *  view back to the live end once its row lands (`useLiveFollow`'s own send), so the scroll is
 *  made again in any frame where the turn has left the screen. */
async function scrollToTurn(page: Page, id: string): Promise<void> {
  await page.waitForFunction(
    (turn) => {
      const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
      const element = thread?.querySelector<HTMLElement>(`[data-message-id="${turn}"]`) ?? null;
      if (thread === null || element === null) throw new Error(`no turn ${turn}`);
      const top = element.getBoundingClientRect().top - thread.getBoundingClientRect().top;
      if (Math.abs(top) >= thread.clientHeight) {
        thread.scrollTop += top;
        return false;
      }
      const part = element.querySelector('[data-testid="agent-reasoning"]');
      return (
        part !== null &&
        !part.matches("[data-markdown-pending]") &&
        part.querySelector("[data-markdown-pending]") === null
      );
    },
    id,
    { polling: "raf", timeout: 30_000 }
  );
}

/** Waits until no element inside the viewport carries `data-markdown-pending`, a held block
 *  included, for a second. Answers how many were left held and pending in the whole thread. */
async function viewportSettled(page: Page): Promise<{ held: number; pending: number }> {
  await page
    .waitForFunction(
      () => {
        const last = window.__reasoningTiming.samples.at(-1);
        return (
          last !== undefined && last.visiblePending === 0 && performance.now() - last.at >= 1_000
        );
      },
      undefined,
      { polling: 250, timeout: 120_000 }
    )
    .catch(() => undefined);
  return threadCounts(page);
}

/** How many bodies the whole thread holds and how many of its elements are pending, as last read. */
async function threadCounts(page: Page): Promise<{ held: number; pending: number }> {
  return page.evaluate(() => {
    const last = window.__reasoningTiming.samples.at(-1);
    return { held: last?.held ?? -1, pending: last?.pending ?? -1 };
  });
}

/** Waits for the view's first-screen mark (`TIMING_MARK.firstScreen`), or answers null where none
 *  came within 60 s. */
async function firstScreenMark(page: Page): Promise<Probe["marks"][number] | null> {
  return page
    .waitForFunction(
      () =>
        window.__reasoningTiming.marks.find((mark) => mark.name === "dispatch.first-screen") ??
        null,
      undefined,
      { polling: 100, timeout: 60_000 }
    )
    .then((handle) => handle.jsonValue())
    .catch(() => null);
}

/** Waits for the first painted frame from now that holds `messages` turns, turns inside the
 *  thread's viewport and no element inside it carrying `data-markdown-pending`, a held block
 *  included: no wait for the parts off the screen or the parse worker's queue. Answers false where
 *  none came within 60 s. */
async function viewportClear(page: Page, messages: number, timeout = 60_000): Promise<boolean> {
  return page
    .waitForFunction(
      (count) => {
        const last = window.__reasoningTiming.samples.at(-1);
        return (
          last !== undefined &&
          last.messages >= count &&
          last.visible > 0 &&
          last.visiblePending === 0 &&
          last.painted !== undefined
        );
      },
      messages,
      { polling: "raf", timeout }
    )
    .then(() => true)
    .catch(() => false);
}

/** Scrolls the thread from where it is to its top, three quarters of a screen at a time, and back
 *  to the newest turn, so every turn of the replay comes near the reader, then waits until no
 *  element inside the viewport carries `data-markdown-pending`, a held block included, for a
 *  second. Answers how many were left held and pending in the whole thread. */
async function formatEverything(page: Page): Promise<{ held: number; pending: number }> {
  await page.evaluate(async () => {
    const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
    if (thread === null) throw new Error("no thread");
    const frames = () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
      );
    const step = Math.round(thread.clientHeight * 0.75);
    while (thread.scrollTop > 0) {
      thread.scrollTop = Math.max(0, thread.scrollTop - step);
      await frames();
    }
    await new Promise((resolve) => setTimeout(resolve, 1_000));
    thread.scrollTop = thread.scrollHeight;
  });
  await page
    .waitForFunction(
      () => {
        const last = window.__reasoningTiming.samples.at(-1);
        return (
          last !== undefined && last.visiblePending === 0 && performance.now() - last.at >= 1_000
        );
      },
      undefined,
      { polling: 250, timeout: 120_000 }
    )
    .catch(() => undefined);
  return threadCounts(page);
}

test(`the first screen of a 200-message replay heavy with reasoning (${FORM} the parse worker's threshold), two builds interleaved, ten loads each`, async ({
  browser,
}, testInfo) => {
  test.skip(FORM === "pages", "step (8) is its own test");
  test.skip(
    FLING || SWEEP !== null || WIDTHS || HOME,
    "the fling, the sweep, the widths and Home are tests of their own"
  );
  test.setTimeout(50 * 60_000);
  expect(harnessProcessCount, "the pair runs under DISPATCH_E2E_PROCESSES=2").toBe(2);
  const outDir = process.env.REASONING_TIMING_DIR || testInfo.outputPath("reasoning-timing");
  mkdirSync(outDir, { recursive: true });
  const builds = {
    a: { dist: webDistOf("a"), label: process.env.REASONING_TIMING_LABEL_A || "a" },
    b: { dist: webDistOf("b"), label: process.env.REASONING_TIMING_LABEL_B || "b" },
  };
  const entries = { a: entryChunkOf(builds.a.dist), b: entryChunkOf(builds.b.dist) };
  for (const build of ["a", "b"] as const) {
    console.log(
      `REASONING-TIMING build ${build} (${builds[build].label}): serves ${builds[build].dist}, entry ${entries[build]}`
    );
  }
  const replayBytes = Buffer.byteLength(
    JSON.stringify({ earlier: CURSOR, frames: replayFrames, session_id: session.session_id, v: 1 })
  );
  const reasoningTexts = replayFrames.flatMap((each) =>
    each.message.parts.flatMap((part) => (part.type === "reasoning" ? [part.text] : []))
  );
  const reasoningBytes = reasoningTexts.reduce(
    (sum, text) => sum + Buffer.byteLength(JSON.stringify(text)),
    0
  );
  const lengths = reasoningTexts.map((text) => text.length);
  console.log(
    `REASONING-TIMING form ${FORM}: ${replayFrames.length} messages, ${replayBytes} bytes (cap ${BYTES}), ${reasoningTexts.length} reasoning parts of ${Math.min(...lengths)} to ${Math.max(...lengths)} characters (worker threshold ${markdownWorkerThreshold}), reasoning ${reasoningBytes} bytes (${((100 * reasoningBytes) / replayBytes).toFixed(1)}%); history page ${historyFrames.length} messages, ${Buffer.byteLength(JSON.stringify(historyFrames))} bytes`
  );
  expect(replayFrames).toHaveLength(FORM === "long-newest" ? 21 : MESSAGES);
  expect(replayBytes).toBeLessThanOrEqual(BYTES);
  if (FORM === "under") {
    const expected = STEP === "7" ? 2 : 0;
    expect(lengths.filter((length) => length === LONG_REASONING)).toHaveLength(expected);
    expect(lengths.filter((length) => length >= markdownWorkerThreshold)).toHaveLength(expected);
  }
  if (FORM === "over") {
    expect(lengths.length).toBeGreaterThanOrEqual(100);
    expect(Math.min(...lengths)).toBeGreaterThan(markdownWorkerThreshold);
    const run = replayFrames
      .slice(-20)
      .flatMap((each) =>
        each.message.parts.flatMap((part) => (part.type === "reasoning" ? [part.text.length] : []))
      );
    console.log(
      `REASONING-TIMING form over: the run's ${run.length} reasoning parts (the newest 20 messages) of ${Math.min(...run)} to ${Math.max(...run)} characters, bar 6,000 to 6,300`
    );
    expect(run, "replay L's run holds one reasoning part in each of its 20 messages").toHaveLength(
      20
    );
    expect(
      Math.min(...run),
      "replay L's run parts are 6,000 characters or more"
    ).toBeGreaterThanOrEqual(6_000);
    expect(
      Math.max(...run),
      "replay L's run parts are 6,300 characters or fewer"
    ).toBeLessThanOrEqual(6_300);
  }

  let opened = 0;
  const open = async (build: "a" | "b") => {
    const own = loadSession(opened++);
    await setLiveSessions([own]);
    await publishAgentStreamFrame(
      own.session_id,
      { earlier: CURSOR, frames: replayFrames, session_id: own.session_id, v: 1 },
      "replay"
    );
    await publishAgentStreamHistory(own.session_id, CURSOR, historyFrames);
    const context = await asUser(browser, "alice", { colorScheme: "light", viewport: VIEWPORT });
    await context.addCookies([{ name: processPinCookie, url: baseUrl, value: build }]);
    const page = await context.newPage();
    forwardTrace(page);
    await page.addInitScript(installProbe, PROBE);
    await page.goto(`/agents/${own.session_id}/live`);
    return { context, page };
  };

  const order = Array.from({ length: LOADS_PER_BUILD }, (_, pair) =>
    pair % 2 === 0 ? (["a", "b"] as const) : (["b", "a"] as const)
  ).flat();
  const loads: Load[] = [];
  const sixSplits: {
    build: "a" | "b";
    script: number;
    forced: number;
    render: number;
    styleLayout: number;
  }[] = [];
  const follows: { build: "a" | "b"; end: number }[] = [];
  for (const [index, build] of (STEP === "7" ? [] : order).entries()) {
    const { context, page } = await open(build);
    try {
      // On S and N step (7) presses right after the load: once nothing inside the viewport is
      // pending, with no wait for the parts off the screen or the parse worker's queue, nor for the
      // first-screen mark, which the app reports only once its telemetry has loaded. The scroll
      // stops start from a settled screen.
      const pressing = false;
      const ready = pressing && (await viewportClear(page, REPLAY_MESSAGES));
      let foldMs: number | null = null;
      let openMs: number | null = null;
      let sendMs: number | null = null;
      if (pressing && ready) {
        // Two presses on the newest message's first part, whichever it starts as: the open first
        // where the build starts it folded, as main does.
        for (let count = 0; count < 2; count++) {
          const pressed = await press(page);
          const took = (pressed.painted ?? pressed.frameAt ?? Number.NaN) - pressed.start;
          if (pressed.kind === "fold") foldMs = took;
          else openMs = took;
          const split = pressed.split;
          if (split !== undefined) {
            console.log(
              `REASONING-TIMING press split load ${index + 1}, build ${build}: ${pressed.kind} ${ms(took)}: to the end of its commit ${ms(split.commitMs)} (forced layouts ${ms(split.forcedMs)} in ${split.forcedReads} reads), to the painted frame ${ms(split.paintMs)} more${afterCommit(split)}`
            );
          }
        }
        sendMs = await sendPress(page, `Try the other branch, load ${index + 1}.`);
        // The scroll stops below are read with no Send in flight.
        await sendLanded(page);
        if (lastSendSplit !== null) {
          console.log(
            `REASONING-TIMING press split load ${index + 1}, build ${build}: send ${ms(sendMs)}: to the end of its commit ${ms(lastSendSplit.commitMs)} (forced layouts ${ms(lastSendSplit.forcedMs)} in ${lastSendSplit.forcedReads} reads), to the painted frame ${ms(lastSendSplit.paintMs)} more${afterCommit(lastSendSplit)}`
          );
        }
      } else if (pressing) {
        console.log(
          `REASONING-TIMING press load ${index + 1}, build ${build}: no frame within 60 s of the load with nothing inside the viewport pending, so no press`
        );
      }
      const firstScreen = await firstScreenMark(page);
      if (!pressing)
        await page.waitForFunction(
          (count) => (window.__reasoningTiming.samples.at(-1)?.messages ?? 0) >= count,
          REPLAY_MESSAGES,
          { polling: "raf", timeout: 15_000 }
        );
      await viewportClear(page, REPLAY_MESSAGES, STEP === "5" ? BAR_MS + 750 : 60_000);
      const before = await page.evaluate(
        ({ count, markAt }) => {
          const samples = window.__reasoningTiming.samples;
          // (5b): from the sample in effect at the mark on, the first with every turn drawn, turns
          // on screen and none of them pending.
          let from = 0;
          while (markAt !== null && from + 1 < samples.length && samples[from + 1].at <= markAt)
            from++;
          const screen =
            markAt === null
              ? undefined
              : samples
                  .slice(from)
                  .find(
                    (sample) =>
                      sample.messages >= count && sample.visible > 0 && sample.visiblePending === 0
                  );
          return {
            entry:
              document.head.querySelector<HTMLScriptElement>('script[type="module"][src]')?.src ??
              null,
            final: samples[samples.length - 1],
            visibleSettledAt:
              screen === undefined || markAt === null
                ? null
                : Math.max(markAt, screen.painted ?? screen.at),
          };
        },
        // The mark's moment is the first screen's draw (`duration_ms` from the navigation, the
        // first visit's start), not when the app reported it: it holds its marks until its
        // telemetry loads, about a second later in WebKit.
        {
          count: REPLAY_MESSAGES,
          markAt:
            typeof firstScreen?.context.duration_ms === "number"
              ? firstScreen.context.duration_ms
              : null,
        }
      );
      expect(
        before.entry === null ? null : new URL(before.entry).pathname,
        `load ${index + 1} ran build ${build}'s page`
      ).toBe(entries[build]);
      if (pressing) await settleOnScreen(page, REPLAY_MESSAGES, 2_000);
      const split = await page.evaluate((watched) => {
        const probe = window.__reasoningTiming;
        const fixed = (value: number) => Math.round(value);
        return {
          answers: probe.workerAnswers.map(fixed),
          formatted: watched.map((id) => [
            id,
            probe.formattedAt[id] === undefined ? null : fixed(probe.formattedAt[id]),
          ]),
          posts: probe.workerPosts.map(fixed),
        };
      }, WATCHED);
      console.log(
        `REASONING-TIMING split load ${index + 1}, build ${build}: on screen ${before.final.firstVisible}..${before.final.lastVisible}; newest parts formatted at (ms from navigation, oldest first) ${split.formatted.map(([id, at]) => `${id}@${at ?? "none"}`).join(" ")}; worker posts ${split.posts.length} [${split.posts.join(",")}], answers ${split.answers.length} [${split.answers.join(",")}]`
      );
      const duration = firstScreen?.context.duration_ms;
      const row: Load = {
        build,
        firstScreenMarkContext: firstScreen?.context ?? null,
        firstScreenMarkMs: typeof duration === "number" ? duration : null,
        foldMs,
        held: before.final.held,
        load: index + 1,
        messages: before.final.messages,
        openMs,
        pending: before.final.pending,
        reasoningOpen: before.final.reasoningOpen,
        responseToInDomMs: null,
        responseToVisibleSettledMs: null,
        responseToWordsMs: null,
        wordsDriftPx: null,
        wordsLongestFrameMs: null,
        splitCommitMs: null,
        splitForcedMs: null,
        splitPaintMs: null,
        earlierStopDriftPx: null,
        earlierStopMs: null,
        sendMs,
        stopDriftsPx: [],
        stopsMs: [],
        visibleSettledMs: before.visibleSettledAt,
        worstDriftPx: null,
        worstStopMs: null,
      };
      if (STEP === "5") {
        ({ drifts: row.stopDriftsPx, taken: row.stopsMs } = await scrollStops(page));
        row.worstStopMs = row.stopsMs.some((stop) => stop === null)
          ? null
          : Math.max(...(row.stopsMs as number[]));
        loads.push(row);
        console.log(
          `REASONING-KEPT 5 load ${index + 1} ${build} ${JSON.stringify({ firstScreen: row.firstScreenMarkMs, formatted: row.visibleSettledMs, stops: row.stopsMs })}`
        );
        continue;
      }
      const load = page.getByRole("button", { exact: true, name: "Load earlier turns" });
      await expect(load).toBeVisible();
      await load.scrollIntoViewIfNeeded();
      await viewportClear(page, REPLAY_MESSAGES, BAR_MS + 750);
      const topLine = await page.evaluate((count) => {
        const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        if (thread === null) throw new Error("no thread");
        const box = thread.getBoundingClientRect();
        const turn = [...thread.querySelectorAll("[data-message-id]")].find((row) => {
          const rect = row.getBoundingClientRect();
          return rect.bottom > box.top && rect.top < box.bottom;
        });
        if (turn === undefined) throw new Error("no turn at the top of the viewport");
        const offset = turn.getBoundingClientRect().top - box.top;
        const linePx = parseFloat(getComputedStyle(turn).lineHeight);
        window.__reasoningTiming.watch = {
          chain: [{ element: turn, top: offset }],
          clearNear: true,
          frames: 0,
          started: performance.now(),
          until: count,
          worst: 0,
        };
        return { id: turn.getAttribute("data-message-id"), linePx, offset };
      }, historyIds.length);
      await load.click();
      await page
        .waitForFunction(
          (count) => window.__reasoningTiming.samples.some((sample) => sample.history === count),
          historyIds.length,
          { polling: "raf", timeout: 15_000 }
        )
        .catch(() => undefined);
      await page
        .waitForFunction(() => window.__reasoningTiming.watch?.settled !== undefined, undefined, {
          polling: 100,
          timeout: 15_000,
        })
        .catch(() => undefined);
      const wordsWatch = await page.evaluate(() => {
        const taken = window.__reasoningTiming.watch;
        window.__reasoningTiming.watch = null;
        return taken === null
          ? null
          : {
              formatted: taken.formatted,
              frames: taken.frames,
              lost: taken.lost ?? 0,
              settled: taken.settled,
              started: taken.started,
              worst: taken.worst,
              landingOffset: taken.landingOffset,
              lastOffset: taken.lastOffset,
              offsetSamples: taken.offsetSamples ?? 0,
              pendingNear: taken.pendingNear ?? [],
            };
      });
      {
        const since = (at: number | undefined) =>
          wordsWatch === null || at === undefined || wordsWatch.started === undefined
            ? "none"
            : `+${(at - wordsWatch.started).toFixed(0)} ms`;
        console.log(
          `REASONING-TIMING words window load ${index + 1}, build ${build}: ${wordsWatch === null ? "no line" : `${wordsWatch.frames} frames (${wordsWatch.lost} with the line's elements gone), words in ${since(wordsWatch.formatted)}, closed ${since(wordsWatch.settled)} from the press's script`}, moved at most ${wordsWatch === null ? "none" : `${Math.round(wordsWatch.worst * 10) / 10} px`}`
        );
      }
      const after = await page.evaluate((count) => {
        const probe = window.__reasoningTiming;
        const inDomAt = probe.samples.findIndex((sample) => sample.history === count);
        const inDom = probe.samples[inDomAt];
        const settled = probe.samples
          .slice(inDomAt)
          .find((sample) => sample.visible > 0 && sample.visiblePending === 0);
        const words = probe.samples
          .slice(inDomAt)
          .find((sample) => sample.history === count && sample.heldEmpty === 0);
        const from = probe.historyResponseEnd ?? 0;
        const to = inDom === undefined ? from : (inDom.painted ?? inDom.at);
        // The two frames after the one that painted the page: the starts of the three frames
        // after it, and the page's own layout reads in them where the split is open.
        const next =
          inDom === undefined ? [] : probe.frameTimes.filter((at) => at > to).slice(0, 3);
        const followReads = (probe.split?.reads ?? []).filter(
          (read) => next.length === 3 && read.at >= to && read.at < next[2]
        );
        return {
          follow: next,
          followForced: {
            count: followReads.length,
            took: followReads.reduce((sum, read) => sum + read.took, 0),
          },
          frameAt: inDom === undefined ? null : inDom.at,
          inDom: inDom === undefined ? null : (inDom.painted ?? inDom.at),
          landingText: inDom?.landingText ?? null,
          words: words === undefined ? null : (words.painted ?? words.at),
          wordsLoaf: probe.loaf
            .filter(
              (frame) =>
                inDom !== undefined &&
                words !== undefined &&
                frame.startTime + frame.duration > (inDom.painted ?? inDom.at) &&
                frame.startTime < (words.painted ?? words.at)
            )
            .map((frame) => frame.duration),
          loaf: probe.loaf.filter(
            (frame) => frame.startTime + frame.duration > from && frame.startTime < to
          ),
          responseEnd: probe.historyResponseEnd,
          settled: settled === undefined ? null : (settled.painted ?? settled.at),
        };
      }, historyIds.length);
      {
        const since = (at: number | null) =>
          at === null || after.responseEnd === null
            ? "none"
            : `+${(at - after.responseEnd).toFixed(1)} ms`;
        const invokers = new Map<string, number>();
        let script = 0;
        let forced = 0;
        let render = 0;
        let styleLayout = 0;
        for (const frame of after.loaf) {
          const end = frame.startTime + frame.duration;
          if (frame.renderStart > 0) render += end - frame.renderStart;
          if (frame.styleAndLayoutStart > 0) styleLayout += end - frame.styleAndLayoutStart;
          for (const entry of frame.scripts) {
            script += entry.duration;
            forced += entry.forced;
            const key = `${entry.invoker} ${entry.name || "?"} ${entry.url}@${entry.at}`;
            invokers.set(key, (invokers.get(key) ?? 0) + entry.duration);
          }
        }
        sixSplits.push({ build, forced, render, script, styleLayout });
        if (after.follow.length === 3 && after.inDom !== null && after.responseEnd !== null) {
          const [first, second, third] = after.follow;
          follows.push({ build, end: third - after.responseEnd });
          console.log(
            `REASONING-TIMING six follow load ${index + 1}, build ${build}: painted ${since(after.inDom)}; the next frames start ${since(first)}, ${since(second)}, ${since(third)}, so the two after it take ${(second - first).toFixed(1)} and ${(third - second).toFixed(1)} ms; the page's frame and those two end ${since(third)}; the page's layout reads in them ${after.followForced.took.toFixed(1)} ms in ${after.followForced.count}`
          );
        } else {
          console.log(
            `REASONING-TIMING six follow load ${index + 1}, build ${build}: no three frames read after the page's`
          );
        }
        console.log(
          `REASONING-TIMING six load ${index + 1}, build ${build}: frame with the page at ${since(after.frameAt)}, painted ${since(after.inDom)}; long frames ${after.loaf.length} (${after.loaf.map((frame) => `${frame.duration.toFixed(0)} ms at ${since(frame.startTime)}`).join(", ")}): script ${script.toFixed(1)} ms (forced style/layout ${forced.toFixed(1)}), render ${render.toFixed(1)} ms (style and layout ${styleLayout.toFixed(1)}); scripts ${[
            ...invokers.entries(),
          ]
            .sort((x, y) => y[1] - x[1])
            .slice(0, 8)
            .map(([key, took]) => `${key} ${took.toFixed(1)}`)
            .join(" | ")}`
        );
      }
      if (SIX_SPLIT) {
        const six = await page.evaluate(
          ({ from, ids, to }) => {
            const probe = window.__reasoningTiming;
            const dom = probe.split?.dom ?? [];
            const json = probe.split?.json ?? [];
            const reading = from === null || to === null ? null : probe.readSplit(from, to);
            const commitEnd =
              reading?.commitMs == null || from === null ? null : from + reading.commitMs;
            if (from === null || commitEnd === null || reading === null) return null;
            const answered =
              json
                .map((each) => each.at + each.took)
                .filter((end) => end >= from && end <= commitEnd)
                .sort((x, y) => y - x)[0] ?? from;
            const commitStart =
              dom.find((each) => each.kind === "insert" && each.connected && each.at >= answered)
                ?.at ?? commitEnd;
            const tally = (kind: string, start: number, end: number) => {
              const rows = dom.filter(
                (each) => each.kind === kind && each.at >= start && each.at < end
              );
              return { count: rows.length, took: rows.reduce((sum, each) => sum + each.took, 0) };
            };
            const wanted = new Set(ids);
            let chars = 0;
            let blocks = 0;
            // Where the page's elements are: in its turns, in their reasoning parts, and by tag.
            let inTurns = 0;
            let inParts = 0;
            const tags = new Map<string, number>();
            for (const turn of document.querySelectorAll("[data-message-id]")) {
              if (!wanted.has(turn.getAttribute("data-message-id") ?? "")) continue;
              for (const element of turn.querySelectorAll("*")) {
                inTurns += 1;
                const tag = element.tagName.toLowerCase();
                tags.set(tag, (tags.get(tag) ?? 0) + 1);
              }
              for (const part of turn.querySelectorAll('[data-testid="agent-reasoning"]'))
                inParts += part.querySelectorAll("*").length + 1;
              for (const block of turn.querySelectorAll("[data-markdown-held]")) {
                blocks += 1;
                chars += block.textContent?.length ?? 0;
              }
            }
            return {
              answeredMs: answered - from,
              blocks,
              chars,
              commitMs: commitEnd - commitStart,
              create: tally("createElement", answered, commitStart),
              elements: document.getElementsByTagName("*").length,
              census: `${inTurns} in the page's turns, ${inParts} in their reasoning parts; ${[
                ...tags.entries(),
              ]
                .sort((x, y) => y[1] - x[1])
                .slice(0, 8)
                .map(([tag, count]) => `${tag} ${count}`)
                .join(", ")}`,
              forcedMs: reading.forcedMs,
              forcedReads: reading.forcedReads,
              inserts: tally("insert", commitStart, commitEnd + 0.001),
              layoutMs: reading.layoutMs,
              paintMs: reading.paintMs,
              renderMs: commitStart - answered,
              setAttribute: tally("setAttribute", answered, commitStart),
              slowReads: reading.slowReads,
              styleMs: reading.styleMs,
              text: tally("text", answered, commitStart),
              textNodes: tally("createTextNode", answered, commitStart),
              blocksAfter: reading.blocks,
            };
          },
          { from: after.responseEnd, ids: historyIds, to: after.words }
        );
        const n = (value: number | null) => (value === null ? "none" : value.toFixed(1));
        console.log(
          six === null
            ? `REASONING-TIMING six split load ${index + 1}, build ${build}: none`
            : `REASONING-TIMING six split load ${index + 1}, build ${build}: json answered +${n(six.answeredMs)} ms; render ${n(six.renderMs)} ms (createElement ${six.create.count} in ${n(six.create.took)} ms, createTextNode ${six.textNodes.count} in ${n(six.textNodes.took)} ms, text set ${six.text.count} in ${n(six.text.took)} ms, setAttribute ${six.setAttribute.count} in ${n(six.setAttribute.took)} ms); commit ${n(six.commitMs)} ms (inserts ${six.inserts.count} in ${n(six.inserts.took)} ms, forced layouts ${n(six.forcedMs)} ms in ${six.forcedReads} reads); at its end style ${n(six.styleMs)} ms, layout ${n(six.layoutMs)} ms; to the words painted ${n(six.paintMs)} ms more (blocks over 20 ms after the commit: ${six.blocksAfter.map((block) => `${block.took.toFixed(0)} ms at +${block.at.toFixed(0)}${block.afterFrame ? " after a frame" : ""}`).join(", ") || "none"}); the page's held blocks ${six.blocks} holding ${six.chars} characters, ${six.elements} elements (${six.census}); reads over 5 ms: ${
                six.slowReads
                  .map(
                    (read) =>
                      `${read.took.toFixed(1)} ms at +${read.at.toFixed(0)} [${read.stack
                        .split("\n")
                        .slice(1, 6)
                        .map((line) => line.trim())
                        .join(" < ")}]`
                  )
                  .join(" | ") || "none"
              }`
        );
      }
      const minus = (end: number | null, start: number | null) =>
        end === null || start === null ? null : end - start;
      row.responseToInDomMs = minus(after.inDom, after.responseEnd);
      row.responseToVisibleSettledMs = minus(after.settled, after.responseEnd);
      row.responseToWordsMs = minus(after.words, after.responseEnd);
      row.linePx = topLine.linePx;
      row.landingOffsetPx = topLine.offset;
      row.formattedWithin = minus(wordsWatch?.settled ?? null, after.inDom);
      const wordsOnly = (text: string) =>
        text.replace(/^```[\w-]*$/gm, "").replace(/[^\p{L}\p{N}]/gu, "");
      const lost = [...historyFrames, ...replayFrames].flatMap(({ message }) => {
        const actual = wordsOnly(after.landingText?.[message.id] ?? "");
        const missing = message.parts
          .filter((part) => !actual.includes(wordsOnly(part.text)))
          .map((part) => part.type);
        return missing.length === 0 ? [] : [{ turn: message.id, missing }];
      });
      row.landingTextOK = lost.length === 0;
      console.log(
        `REASONING-KEPT 6 load ${index + 1} ${build} ${JSON.stringify({ turns: Object.keys(after.landingText ?? {}).length, lost: lost.length, firstMissing: lost.slice(0, 3), topLine, inDom: row.responseToInDomMs, nearFormatted: row.formattedWithin })}`
      );
      row.wordsDriftPx =
        wordsWatch === null ||
        wordsWatch.offsetSamples === 0 ||
        wordsWatch.landingOffset === undefined
          ? null
          : wordsWatch.worst;
      row.landedOffsetPx = wordsWatch?.landingOffset;
      row.lastOffsetPx = wordsWatch?.lastOffset;
      row.pendingNear = wordsWatch?.pendingNear;
      console.log(
        `REASONING-KEPT 6-offset load ${index + 1} ${build} ${JSON.stringify({ before: topLine.offset, atLanding: row.landedOffsetPx, atEnd: row.lastOffsetPx, max: row.wordsDriftPx, pendingNear: row.pendingNear, line: row.linePx })}`
      );
      row.wordsLongestFrameMs = after.words === null ? null : Math.max(0, ...after.wordsLoaf);
      {
        // Script up to the end of the commit that put the page's turns in (its effects included),
        // the forced layouts inside it, and the frame's own rendering after it to its paint.
        const split = await page.evaluate(() => {
          const taken = window.__reasoningTiming.split;
          window.__reasoningTiming.split = null;
          return taken;
        });
        const commitEnd = split?.commitEnd ?? null;
        const inScript = (split?.reads ?? []).filter(
          (read) =>
            after.responseEnd !== null &&
            commitEnd !== null &&
            read.at >= after.responseEnd &&
            read.at < commitEnd
        );
        const afterCommit = (split?.reads ?? []).filter(
          (read) =>
            commitEnd !== null &&
            after.inDom !== null &&
            read.at >= commitEnd &&
            read.at < after.inDom
        );
        const sum = (reads: { took: number }[]) =>
          reads.reduce((total, read) => total + read.took, 0);
        row.splitCommitMs = minus(commitEnd, after.responseEnd);
        row.splitForcedMs = commitEnd === null ? null : sum(inScript);
        row.splitPaintMs = minus(after.inDom, commitEnd);
        logSlowReads(
          `words load ${index + 1}, build ${build}`,
          [...inScript, ...afterCommit].flatMap((read) =>
            read.stack === undefined
              ? []
              : [{ at: read.at - (after.responseEnd ?? 0), stack: read.stack, took: read.took }]
          )
        );
        console.log(
          `REASONING-TIMING words split load ${index + 1}, build ${build}: history answer to the end of the commit with the page's turns ${ms(row.splitCommitMs)} (forced layouts in it ${ms(row.splitForcedMs)} in ${inScript.length} reads, the longest ${ms(inScript.length === 0 ? null : Math.max(...inScript.map((read) => read.took)))}); that commit's end to the page's painted frame ${ms(row.splitPaintMs)} (forced layouts ${ms(sum(afterCommit))} in ${afterCommit.length} reads)`
        );
      }
      loads.push(row);
      console.log(
        `REASONING-TIMING load ${row.load}/${order.length}, build ${build} (${builds[build].label}): first-screen mark ${ms(row.firstScreenMarkMs)}, on-screen bodies settled (5b) ${ms(row.visibleSettledMs)}, ${row.messages} messages, ${row.reasoningOpen} reasoning open, ${row.held} held, ${row.pending} pending; fold ${ms(row.foldMs)}, open ${ms(row.openMs)}; send ${ms(row.sendMs)}; scroll stops settled ${row.stopsMs.map(ms).join(", ")}, the middle turn moved at most ${row.stopDriftsPx.map((drift) => (drift === null ? "none" : `${drift} px`)).join(", ")}; earlier page: response to in DOM ${ms(row.responseToInDomMs)}, response to the page's words ${ms(row.responseToWordsMs)} (the reader's turn moved at most ${row.wordsDriftPx === null ? "none" : `${row.wordsDriftPx} px`} from the press, longest frame between ${ms(row.wordsLongestFrameMs)}), response to on-screen settled ${ms(row.responseToVisibleSettledMs)}, its stop settled ${ms(row.earlierStopMs)}, the middle turn moved at most ${row.earlierStopDriftPx === null ? "none" : `${row.earlierStopDriftPx} px`}; mark context ${JSON.stringify(row.firstScreenMarkContext)}`
      );
    } finally {
      await context.close();
    }
  }

  for (const build of ["a", "b"] as const) {
    const rows = loads.filter((row) => row.build === build);
    const moved = rows.some((row) => row.wordsDriftPx === null)
      ? null
      : Math.max(...rows.map((row) => row.wordsDriftPx as number));
    console.log(
      `REASONING-TIMING words build ${build} (${builds[build].label}), form ${FORM}: the reader's turn moved at most ${moved === null ? "none" : `${moved} px`} from the press of Load earlier turns to the frame with the page's words in, over ${rows.length} loads`
    );
  }
  for (const build of ["a", "b"] as const) {
    const followEnds = follows.filter((each) => each.build === build).map((each) => each.end);
    console.log(
      `REASONING-TIMING six follow build ${build} (${builds[build].label}), form ${FORM}: the page's frame and the two after it, from the history answer, 9th smallest ${ms(ninthOfTen(followEnds))} / median ${ms(median(followEnds))} over ${followEnds.length} loads`
    );
    const mine = sixSplits.filter((split) => split.build === build);
    const middle = (key: "script" | "forced" | "render" | "styleLayout") =>
      ms(median(mine.map((split) => split[key])));
    console.log(
      `REASONING-TIMING six build ${build} (${builds[build].label}), form ${FORM}, median of ${mine.length} loads: script ${middle("script")} (forced style/layout ${middle("forced")}), render ${middle("render")} (style and layout ${middle("styleLayout")})`
    );
  }
  const drifted = (rows: readonly Load[]): number | null =>
    rows.some((row) => row.worstDriftPx === null)
      ? null
      : Math.max(...rows.map((row) => row.worstDriftPx as number));
  const summary = Object.fromEntries(
    (["a", "b"] as const).map((build) => {
      const rows = loads.filter((row) => row.build === build);
      const ninth = Object.fromEntries(
        KEYS.map((key) => [key, ninthOfTen(rows.map((row) => row[key]))])
      );
      const medians = Object.fromEntries(
        KEYS.map((key) => [key, median(rows.map((row) => row[key]))])
      );
      const stops = STOPS.map((stop, at) => ({
        drift: rows.some((row) => row.stopDriftsPx[at] === null)
          ? null
          : Math.max(...rows.map((row) => row.stopDriftsPx[at] as number)),
        ninth: ninthOfTen(rows.map((row) => row.stopsMs[at] ?? null)),
        stop,
      }));
      const earlierDrift = rows.some((row) => row.earlierStopDriftPx === null)
        ? null
        : Math.max(...rows.map((row) => row.earlierStopDriftPx as number));
      console.log(
        `REASONING-TIMING build ${build} (${builds[build].label}), form ${FORM}, ${rows.length} loads: 9th smallest / median: ${KEYS.map((key) => `${key} ${ms(ninth[key])} / ${ms(medians[key])}`).join(", ")}`
      );
      console.log(
        `REASONING-TIMING stops build ${build} (${builds[build].label}), form ${FORM}: ${stops.map(({ drift, ninth: settle, stop }) => `${stop}: settled ${ms(settle)} (9th of ten), moved at most ${drift === null ? "none" : `${drift} px`}`).join("; ")}; earlier page at ${EARLIER_STOP}: settled ${ms(ninth.earlierStopMs)}, moved at most ${earlierDrift === null ? "none" : `${earlierDrift} px`}`
      );
      return [
        build,
        {
          ...builds[build],
          entry: entries[build],
          loads: rows,
          medians,
          ninth,
          stops,
          worstDriftPx: drifted(rows),
        },
      ];
    })
  ) as unknown as Record<
    "a" | "b",
    { ninth: Record<(typeof KEYS)[number], number | null>; worstDriftPx: number | null }
  >;

  // One trace of step (6) per build: a fresh load, settled, then the press of "Load earlier
  // turns" and the draw of the page it brings, with the CPU profile.
  if (process.env.REASONING_TIMING_TRACE_EARLIER === "1") {
    for (const build of ["a", "b"] as const) {
      const { context, page } = await open(build);
      try {
        await settleOnScreen(page, REPLAY_MESSAGES, 2_000);
        const load = page.getByRole("button", { exact: true, name: "Load earlier turns" });
        await load.scrollIntoViewIfNeeded();
        await page.waitForTimeout(1_000);
        const path = join(outDir, `earlier-trace-${build}.json`);
        await browser.startTracing(page, {
          categories: [
            "devtools.timeline",
            "disabled-by-default-devtools.timeline",
            "disabled-by-default-devtools.timeline.frame",
            "disabled-by-default-devtools.timeline.stack",
            "disabled-by-default-v8.cpu_profiler",
            "v8.execute",
            "blink.user_timing",
            "latencyInfo",
          ],
          path,
        });
        await load.click();
        await settleOnScreen(
          page,
          REPLAY_MESSAGES + historyIds.length,
          1_000,
          historyIds.length
        ).catch(() => undefined);
        const after = await page.evaluate((count) => {
          const probe = window.__reasoningTiming;
          const inDom = probe.samples.find((sample) => sample.history === count);
          return {
            inDom: inDom === undefined ? null : (inDom.painted ?? inDom.at),
            responseEnd: probe.historyResponseEnd,
          };
        }, historyIds.length);
        await browser.stopTracing();
        console.log(
          `REASONING-TIMING earlier trace build ${build} (${builds[build].label}): response to in DOM ${ms(after.inDom === null || after.responseEnd === null ? null : after.inDom - after.responseEnd)}, written to ${path}`
        );
      } finally {
        await context.close();
      }
    }
  }

  // Step (7) after a scroll through the replay, ten loads per build interleaved as the timed ones
  // are, after the timed loads so it costs them nothing. In each load: after the first-screen mark,
  // once nothing inside the viewport is pending, the newest part's fold, open and Send; then a
  // scroll up three quarters of a screen at a time to the top, so every turn comes near, and the
  // same scroll back down to the newest turn; once nothing inside the viewport is pending again,
  // the newest part's fold, open and Send again; then a scroll to the oldest assistant message,
  // and once its part, held again on the way down, carries no pending mark, that part's first fold
  // and open. A viewport that never comes clear fails that load's presses of the phase.
  type Phase = {
    folds: (number | null)[];
    opens: (number | null)[];
    sends: (number | null)[];
    foldSplits: SplitReading[];
    openSplits: SplitReading[];
    sendSplits: SplitReading[];
  };
  const phase = (): Phase => ({
    foldSplits: [],
    folds: [],
    openSplits: [],
    opens: [],
    sendSplits: [],
    sends: [],
  });
  const PHASES = ["loaded", "down", "oldest"] as const;
  const LABELS: Record<(typeof PHASES)[number], string> = {
    down: "the newest part after the scroll back down",
    loaded: "the newest part right after the load",
    oldest: "the oldest part after the scroll back down, drawn again",
  };
  // The oldest part as the scroll back down leaves it: held again, with its part's whole text.
  type Reheld = {
    outside: number;
    newestOutside: number;
    missing: string[];
    folded: boolean;
    hadFold: boolean;
    noSelection: boolean;
    noFocus: boolean;
    distance: number;
    cameNear: number;
  };
  const formatted: Record<
    "a" | "b",
    Record<(typeof PHASES)[number], Phase> & { left: unknown[]; reheld: Reheld[] }
  > = {
    a: { down: phase(), left: [], loaded: phase(), oldest: phase(), reheld: [] },
    b: { down: phase(), left: [], loaded: phase(), oldest: phase(), reheld: [] },
  };
  const worst: Record<string, unknown> = {};
  if (STEP_SEVEN_LOOP) {
    const reheld = (page: Page, distance: number, cameNear: number): Promise<Reheld> =>
      page.evaluate(
        ({ messages, watched, foldedId, distance, cameNear }) => {
          const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
          if (thread === null) throw new Error("no thread");
          const box = thread.getBoundingClientRect();
          const words = (text: string) =>
            text.replace(/^```[\w-]*$/gm, "").replace(/[^\p{L}\p{N}]/gu, "");
          const probe = window.__reasoningTiming;
          const result: Reheld = {
            outside: 0,
            newestOutside: 0,
            missing: [],
            folded: false,
            hadFold: false,
            distance,
            cameNear,
            noSelection: getSelection()?.rangeCount === 0,
            noFocus: document.activeElement?.closest('[data-testid="agent-reasoning"]') == null,
          };
          for (const { id, text } of messages) {
            const turn = thread.querySelector(`[data-message-id="${id}"]`);
            if (turn === null) {
              result.missing.push(`${id}:missing turn`);
              continue;
            }
            const tile = turn.getBoundingClientRect();
            const part = turn.querySelector('[data-testid="agent-reasoning"]');
            if (id === foldedId) {
              result.hadFold = part !== null;
              result.folded =
                part?.querySelector('[aria-expanded="false"]') !== null &&
                part?.querySelector(".dispatch-markdown") === null;
              continue;
            }
            if (Math.max(box.top - tile.bottom, tile.top - box.bottom) <= 4 * thread.clientHeight)
              continue;
            result.outside++;
            if (watched.includes(id) && probe.formattedAt[id] !== undefined) result.newestOutside++;
            const held = part?.querySelector("[data-markdown-held]");
            if (held == null || words(held.textContent ?? "") !== words(text)) {
              result.missing.push(
                `${id}:${held == null ? "full" : `held ${held.textContent?.length ?? 0}/${text.length}`}`
              );
            }
          }
          return result;
        },
        {
          messages: replayFrames.flatMap(({ message }) =>
            message.parts
              .filter((part) => part.type === "reasoning")
              .map((part) => ({ id: message.id, text: part.text }))
          ),
          watched: WATCHED,
          foldedId: FOLD_BEFORE_SWEEP,
          distance,
          cameNear,
        }
      );
    const presses = async (
      page: Page,
      build: "a" | "b",
      index: number,
      name: (typeof PHASES)[number],
      turn: string,
      send: boolean
    ) => {
      for (let count = 0; count < 2; count++) {
        // What the page holds at the press: the open reasoning parts that show a formatted body,
        // those held at their block, and every element, which a forced layout walks.
        const holds = await page.evaluate(() => {
          const parts = [...document.querySelectorAll('[data-testid="agent-reasoning"]')];
          const open = parts.filter(
            (part) =>
              part
                .querySelector('[data-testid="agent-reasoning-toggle"]')
                ?.getAttribute("aria-expanded") === "true"
          );
          const held = open.filter(
            (part) => part.querySelector("[data-markdown-held]") !== null
          ).length;
          return {
            elements: document.getElementsByTagName("*").length,
            formatted: open.length - held,
            held,
          };
        });
        const pressed = await press(page, turn);
        const took = (pressed.painted ?? pressed.frameAt ?? Number.NaN) - pressed.start;
        const into = formatted[build][name];
        (pressed.kind === "fold" ? into.folds : into.opens).push(took);
        if (pressed.split !== undefined) {
          (pressed.kind === "fold" ? into.foldSplits : into.openSplits).push(pressed.split);
          console.log(
            `REASONING-TIMING formatted press split load ${index + 1}, build ${build}, ${LABELS[name]}: ${pressed.kind} ${ms(took)}: to the end of its commit ${ms(pressed.split.commitMs)} (forced layouts ${ms(pressed.split.forcedMs)} in ${pressed.split.forcedReads} reads), to the painted frame ${ms(pressed.split.paintMs)} more; at the press ${holds.formatted} formatted reasoning bodies, ${holds.held} held, ${holds.elements} elements`
          );
          logSlowReads(
            `formatted ${pressed.kind} load ${index + 1}, build ${build}, ${name}`,
            pressed.split.slowReads
          );
          if (STYLE_SPLIT) {
            console.log(
              `REASONING-TIMING formatted press load ${index + 1}, build ${build}, ${name}: ${pressed.kind} ${ms(took)}: commit ${ms(pressed.split.commitMs)}, after it ${ms(pressed.split.paintMs)}${afterCommit(pressed.split)}`
            );
          }
        }
      }
      if (!send) return;
      const into = formatted[build][name];
      into.sends.push(await sendPress(page, `Try the other branch, ${name} load ${index + 1}.`));
      await sendLanded(page);
      if (lastSendSplit !== null) {
        into.sendSplits.push(lastSendSplit);
        if (STYLE_SPLIT) {
          console.log(
            `REASONING-TIMING formatted press load ${index + 1}, build ${build}, ${name}: send ${ms(into.sends.at(-1) ?? null)}: commit ${ms(lastSendSplit.commitMs)}, after it ${ms(lastSendSplit.paintMs)}${afterCommit(lastSendSplit)}`
          );
        }
      }
    };
    const missed = (build: "a" | "b", index: number, name: (typeof PHASES)[number]) => {
      const into = formatted[build][name];
      into.folds.push(null);
      into.opens.push(null);
      into.sends.push(null);
      console.log(
        `REASONING-TIMING formatted press load ${index + 1}, build ${build}, ${LABELS[name]}: no frame within 60 s with nothing inside the viewport pending, so no press`
      );
    };
    for (const [index, build] of order.entries()) {
      const { context, page } = await open(build);
      try {
        if (await viewportClear(page, REPLAY_MESSAGES))
          await presses(page, build, index, "loaded", NEWEST, true);
        else missed(build, index, "loaded");
        let distance = 0;
        await page.evaluate((id) => {
          const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
          const turn = thread?.querySelector(`[data-message-id="${id}"]`);
          if (thread == null || turn == null) throw new Error("fold target is missing");
          const top = turn.getBoundingClientRect().top - thread.getBoundingClientRect().top;
          (window as Window & { __foldDistance?: number }).__foldDistance =
            -top / thread.clientHeight;
          thread.scrollTop += top;
        }, FOLD_BEFORE_SWEEP);
        distance = await page.evaluate(
          () => (window as Window & { __foldDistance?: number }).__foldDistance ?? -1
        );
        await scrollToTurn(page, FOLD_BEFORE_SWEEP);
        const foldToggle = page.locator(
          `[data-message-id="${FOLD_BEFORE_SWEEP}"] [data-testid="agent-reasoning-toggle"]`
        );
        if ((await foldToggle.getAttribute("aria-expanded")) === "false")
          await press(page, FOLD_BEFORE_SWEEP);
        await press(page, FOLD_BEFORE_SWEEP);
        await page.evaluate(() => {
          (document.activeElement as HTMLElement | null)?.blur();
          getSelection()?.removeAllRanges();
          const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
          if (thread === null) throw new Error("no thread");
          thread.scrollTop = thread.scrollHeight;
        });
        await sendLanded(page);
        const cameNear = await scrollThrough(page, "up", FOLD_BEFORE_SWEEP);
        formatted[build].left.push(await viewportSettled(page));
        await scrollThrough(page, "down");
        const down = await viewportClear(page, REPLAY_MESSAGES);
        formatted[build].left.push(await threadCounts(page));
        const census = await reheld(page, distance, cameNear);
        formatted[build].reheld.push(census);
        console.log(`REASONING-KEPT 7 census load ${index + 1} ${build} ${JSON.stringify(census)}`);
        if (down) await presses(page, build, index, "down", NEWEST, true);
        else missed(build, index, "down");
        await scrollToTurn(page, OLDEST);
        await presses(page, build, index, "oldest", OLDEST, false);
      } finally {
        await context.close();
      }
    }
    const stat = (values: readonly (number | null)[]) =>
      `9th smallest ${ms(ninthOfTen(values))}, median ${ms(median(values))}, largest ${ms(values.some((value) => value === null) ? null : Math.max(...(values as number[])))}`;
    for (const build of ["a", "b"] as const) {
      for (const name of PHASES) {
        const { folds, opens, sends } = formatted[build][name];
        console.log(
          `REASONING-TIMING formatted build ${build} (${builds[build].label}), ${LABELS[name]}, ${folds.length} loads: first fold ${stat(folds)}; first open ${stat(opens)}${name === "oldest" ? "" : `; first send ${stat(sends)}`}`
        );
        for (const [kind, splits] of [
          ["fold", formatted[build][name].foldSplits],
          ["open", formatted[build][name].openSplits],
          ["send", formatted[build][name].sendSplits],
        ] as const) {
          if (splits.length === 0) continue;
          const middle = (key: "commitMs" | "forcedMs" | "paintMs") =>
            ms(median(splits.map((split) => split[key])));
          console.log(
            `REASONING-TIMING formatted split build ${build} (${builds[build].label}), ${LABELS[name]}, ${kind}, median of ${splits.length}: press to the end of its commit ${middle("commitMs")} (forced layouts in it ${middle("forcedMs")}, ${median(splits.map((split) => split.forcedReads))} reads), that commit's end to the painted frame ${middle("paintMs")}${afterCommitMedian(splits)}`
          );
        }
      }
      worst[build] = formatted[build];
    }
  }

  writeFileSync(
    join(outDir, `timing-${FORM}.json`),
    `${JSON.stringify({ builds: summary, form: FORM, order, replay: { answerChars: ANSWER_CHARS, messages: REPLAY_MESSAGES, reasoningBytes, replayBytes }, worst }, null, 2)}\n`
  );
  // REASONING_TIMING_BARS holds build a or b to the bars it names, each a 9th smallest of ten
  // within 2.5 s unless said: `5`, the first-screen mark; `5b`, the first frame at or after it that
  // draws every turn with none on screen pending; `stops`, each load's slowest stop; `earlier`, the
  // stop in the earlier page; `drift`, the largest move of the middle turn over every stop of every
  // load, within 2 px; `6`, from the answer of the press's history read to the first frame with the
  // earlier page's turns in and every held block holding its words, within 200 ms or, where the
  // other build's is over 200 ms, no more than 100 ms over it; `6drift`, the reader's turn from
  // that press to the first frame with no held block near, within 2 px in every load. Step (7)'s
  // first fold, first open and first Send, each against the other build's (`pressBar`): `7loaded`
  // right after the load (the timed loads' on S and N, and the step (7) loop's on S), `7down`
  // after the scroll back down, `7oldest` the oldest part's fold and open, and `7reheld`, the
  // oldest part held again with its whole text in every load; `7` names the four.
  const held = BARS.build;
  if (held !== null) {
    const other = held === "a" ? "b" : "a";
    const engine = browser.browserType().name();
    for (const [token, key] of [
      ["5", "firstScreenMarkMs"],
      ["5b", "visibleSettledMs"],
      ["stops", "worstStopMs"],
      ["earlier", "earlierStopMs"],
    ] as const) {
      if (!barred(token)) continue;
      const value = summary[held].ninth[key];
      console.log(
        `REASONING-TIMING bar (${token}): build ${held}, form ${FORM}, 9th smallest ${ms(value)}, bar ${BAR_MS} ms`
      );
      expect
        .soft(value ?? Number.POSITIVE_INFINITY, `(${token}) build ${held}, 9th smallest of ten`)
        .toBeLessThanOrEqual(BAR_MS);
    }
    if (barred("drift")) {
      const value = summary[held].worstDriftPx;
      console.log(
        `REASONING-TIMING bar (drift): build ${held}, form ${FORM}, largest ${value === null ? "none" : `${value} px`}, bar 2 px`
      );
      expect
        .soft(value ?? Number.POSITIVE_INFINITY, `(drift) build ${held}, every stop of every load`)
        .toBeLessThanOrEqual(2);
    }
    if (barred("6")) {
      const value = summary[held].ninth.responseToWordsMs;
      const against = summary[other].ninth.responseToWordsMs;
      const over = value === null || against === null ? null : value - against;
      // Where main's page is over 200 ms: 100 ms over it in Chromium, 25 % over it in desktop
      // WebKit (Verification v4).
      const bar = against === null ? Number.NEGATIVE_INFINITY : Math.min(200, against * 0.6);
      const ratio = value === null || against === null || against === 0 ? null : value / against;
      const page = summary[held].ninth.responseToInDomMs;
      const pageAgainst = summary[other].ninth.responseToInDomMs;
      console.log(
        `REASONING-TIMING bar (6): build ${held}, form ${FORM}, to the page's words 9th smallest ${ms(value)} against build ${other}'s ${ms(against)}, over by ${ms(over)}, ratio ${ratio === null ? "none" : ratio.toFixed(3)}, bar ${ms(bar)}; to the page's frame ${ms(page)} against ${ms(pageAgainst)}, over by ${ms(page === null || pageAgainst === null ? null : page - pageAgainst)}`
      );
      expect
        .soft(
          value ?? Number.POSITIVE_INFINITY,
          `(6) build ${held}, 9th smallest of ten, against build ${other}'s ${ms(against)}`
        )
        .toBeLessThanOrEqual(bar);
    }
    if (barred("6words")) {
      for (const row of loads.filter((row) => row.build === held)) {
        expect
          .soft(
            row.landingTextOK,
            `(6words) build ${held}, load ${row.load}, every turn keeps its words`
          )
          .toBe(true);
      }
    }
    if (barred("6format")) {
      for (const row of loads.filter((row) => row.build === held)) {
        expect
          .soft(
            row.formattedWithin ?? Infinity,
            `(6format) build ${held}, load ${row.load}, near reasoning formats`
          )
          .toBeLessThanOrEqual(2500);
      }
    }
    if (barred("6drift")) {
      const rows = loads.filter((row) => row.build === held);
      const value = rows.some((row) => row.wordsDriftPx === null)
        ? null
        : Math.max(...rows.map((row) => row.wordsDriftPx as number));
      console.log(
        `REASONING-TIMING bar (6drift): build ${held}, form ${FORM}, largest ${value === null ? "none" : `${value} px`} from the press of Load earlier turns to the frame with the page's words in, bar 2 px`
      );
      for (const row of rows) {
        expect
          .soft(
            row.wordsDriftPx ?? Infinity,
            `(6drift) build ${held}, load ${row.load}, the top turn keeps its offset`
          )
          .toBeLessThanOrEqual(row.linePx ?? 0);
      }
    }
    const pressBars = (
      token: string,
      readings: { what: string; value: number | null; against: number | null }[]
    ) => {
      const barredReadings = readings.map((reading) => ({
        ...reading,
        bar: pressBar(reading.against, engine),
      }));
      console.log(
        `REASONING-TIMING bar (${token}): build ${held}, form ${FORM}, 9th smallest of ten against build ${other}'s: ${barredReadings.map(({ against, bar, value, what }) => `${what} ${ms(value)} against ${ms(against)}, bar ${ms(bar)}`).join("; ")}`
      );
      for (const { bar, value, what } of barredReadings) {
        expect
          .soft(
            value ?? Number.POSITIVE_INFINITY,
            `(${token}) build ${held}, ${what}, 9th smallest of ten`
          )
          .toBeLessThanOrEqual(bar);
      }
    };
    const loopPresses = (name: (typeof PHASES)[number]) =>
      (
        [
          ["folds", "fold"],
          ["opens", "open"],
          ["sends", "Send"],
        ] as const
      )
        .filter(([kind]) => name !== "oldest" || kind !== "sends")
        .map(([kind, what]) => ({
          against: ninthOfTen(formatted[other][name][kind]),
          value: ninthOfTen(formatted[held][name][kind]),
          what: `the step (7) loop's first ${what}`,
        }));
    if (barred("7loaded")) pressBars("7loaded", loopPresses("loaded"));
    if (barred("7down")) pressBars("7down", loopPresses("down"));
    if (barred("7oldest")) pressBars("7oldest", loopPresses("oldest"));
    if (barred("7reheld")) {
      const census = formatted[held].reheld;
      expect.soft(census, "(7reheld) census for every load").toHaveLength(LOADS_PER_BUILD);
      for (const [load, row] of census.entries()) {
        expect
          .soft(
            row.missing,
            `(7reheld) build ${held}, load ${load + 1}, every reasoning part outside the band is held with its whole text`
          )
          .toEqual([]);
        expect
          .soft(
            row.newestOutside,
            `(7reheld) build ${held}, load ${load + 1}, an initially formatted part is outside the band`
          )
          .toBeGreaterThan(0);
        expect
          .soft(
            row.noSelection && row.noFocus,
            `(7reheld) build ${held}, load ${load + 1}, no selection or focus inside a part`
          )
          .toBe(true);
      }
    }
    if (barred("7folded")) {
      for (const [load, row] of formatted[held].reheld.entries()) {
        expect
          .soft(
            row.distance,
            `(7folded) build ${held}, load ${load + 1}, the folded turn starts ten screens back`
          )
          .toBeGreaterThanOrEqual(10);
        expect
          .soft(
            row.cameNear === 1 && row.hadFold && row.folded,
            `(7folded) build ${held}, load ${load + 1}, the part remained folded when seen again`
          )
          .toBe(true);
      }
    }
  }
});

/** The wheel steps of one fling, and the pause between two of them, as a reader's fling sends
 *  its wheel events while the engine's scroll animation from the last one still runs. */
test(`the column narrowed and widened again after a scroll through replay ${FORM}, two builds interleaved`, async ({
  browser,
}) => {
  test.skip(!WIDTHS, "the timed loads are the other test");
  test.setTimeout(30 * 60_000);
  expect(harnessProcessCount, "the pair runs under DISPATCH_E2E_PROCESSES=2").toBe(2);
  const labels = {
    a: process.env.REASONING_TIMING_LABEL_A || "a",
    b: process.env.REASONING_TIMING_LABEL_B || "b",
  };
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    session.session_id,
    { earlier: CURSOR, frames: replayFrames, session_id: session.session_id, v: 1 },
    "replay"
  );
  await publishAgentStreamHistory(session.session_id, CURSOR, historyFrames);
  const loads = Number(process.env.REASONING_TIMING_LOADS || "10");
  const order = Array.from({ length: loads }, (_, pair) =>
    pair % 2 === 0 ? (["a", "b"] as const) : (["b", "a"] as const)
  ).flat();
  const results: {
    build: "a" | "b";
    changes: {
      width: number;
      column: number | null;
      lineMovedPx: number | null;
      middleMovedPx: number | null;
      turnMovedPx: number | null;
      frames: number;
    }[];
    stops: (number | null)[];
  }[] = [];
  for (const [index, build] of order.entries()) {
    const context = await asUser(browser, "alice", { colorScheme: "light", viewport: VIEWPORT });
    try {
      await context.addCookies([{ name: processPinCookie, url: baseUrl, value: build }]);
      const page = await context.newPage();
      forwardTrace(page);
      await page.addInitScript(installProbe, PROBE);
      await page.goto(`/agents/${session.session_id}/live`);
      await settleOnScreen(page, REPLAY_MESSAGES, 2_000);
      await formatEverything(page);
      const changes: (typeof results)[number]["changes"] = [];
      const stops: (number | null)[] = [];
      for (const width of WIDTH_CHANGES) {
        // A reader at the live end follows it across any resize, so each change is read where the
        // reader has scrolled back to: halfway up the transcript.
        await stopAt(page, WIDTHS_AT);
        await watchPaintedTurn(page);
        const { driftPx } = await stopAt(page, null, {
          label: `${width} px wide`,
          run: () => page.setViewportSize({ height: VIEWPORT.height, width }),
        });
        const painted = await page.evaluate(() => {
          const watch = window.__paintedTurn;
          watch?.stop();
          window.__paintedTurn = undefined;
          const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
          // A change in which the probe read no frame has no reading, not a move of 0 px.
          const read = watch !== undefined && watch.frames > 0;
          return {
            column: thread?.clientWidth ?? null,
            frames: watch?.frames ?? 0,
            middle: read ? watch.middleWorst : null,
            worst: read ? watch.worst : null,
          };
        });
        changes.push({
          column: painted.column,
          frames: painted.frames,
          lineMovedPx: driftPx,
          middleMovedPx: painted.middle,
          turnMovedPx: painted.worst,
          width,
        });
        stops.push(...(await scrollStops(page)).drifts);
      }
      results.push({ build, changes, stops });
      console.log(
        `REASONING-TIMING widths ${index + 1}/${order.length}, build ${build} (${labels[build]}), form ${FORM}: ${changes.map((change) => `to ${change.width} px (column ${change.column ?? "none"} px): the reader's turn moved at most ${change.turnMovedPx ?? "none"} px in ${change.frames} painted frames (the turn under the middle ${change.middleMovedPx ?? "none"} px), the line read before each frame's corrections ${change.lineMovedPx ?? "none"} px`).join("; ")}; at the stops after each change ${stops.map((drift) => (drift === null ? "none" : `${drift} px`)).join(", ")}`
      );
    } finally {
      await context.close();
    }
  }
  // REASONING_TIMING_BARS holds build a or b to the width bars it names, or, where it names none,
  // to both: `widthturn`, with the reader halfway up, the top of their turn, the place the follow
  // hook keeps, moves at most 2 px in any painted frame across each change of the window's width,
  // a change in which the probe read no frame failing; `widthstops`, after each change every stop
  // moves the line at most 2 px. The line's move read in each frame's animation callback, before
  // the frame's corrections, is logged alone.
  const held = BARS.build;
  if (held !== null) {
    const mine = results.filter((result) => result.build === held);
    if (barred("widthturn", true)) {
      const changes = mine.flatMap((result) => result.changes);
      const turn = Math.max(
        ...changes.map((change) => change.turnMovedPx ?? Number.POSITIVE_INFINITY)
      );
      console.log(
        `REASONING-TIMING bar (widthturn): build ${held}, the top of the reader's turn moved at most ${Number.isFinite(turn) ? `${turn} px` : "none"} in a painted frame across each width change, the probe reading ${changes.map((change) => change.frames).join(", ")} frames, bar 2 px with a frame read in each change`
      );
      expect
        .soft(turn, `(widthturn) build ${held}, the reader's turn across each width change`)
        .toBeLessThanOrEqual(2);
    }
    if (barred("widthstops", true)) {
      const worst = Math.max(
        ...mine.flatMap((result) => result.stops.map((drift) => drift ?? Number.POSITIVE_INFINITY))
      );
      console.log(
        `REASONING-TIMING bar (widthstops): build ${held}, largest ${Number.isFinite(worst) ? `${worst} px` : "none"}, bar 2 px`
      );
      expect
        .soft(worst, `(widthstops) build ${held}, every stop after each width change`)
        .toBeLessThanOrEqual(2);
    }
  }
});

/**
 * Watches the top of the topmost turn the viewport shows, the place the follow hook keeps across
 * a resize (`rememberTurn`), as each frame paints it: a ResizeObserver the probe adds after the
 * hook's runs after the hook's correction of that frame and before its paint, and a sentinel the
 * probe resizes every frame makes it run in every frame. It reads until `stop`.
 */
async function watchPaintedTurn(page: Page): Promise<void> {
  await page.evaluate(() => {
    const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
    if (thread === null) throw new Error("no thread");
    const box = thread.getBoundingClientRect();
    // The turn at `y` or, where `y` falls between two turns, one at most 40 px below it; at the
    // top, the transcript's first turn where there is none, as the follow hook remembers the
    // topmost turn (`rememberTurn`).
    const turnAt = (y: number) => {
      for (let step = 0; step <= 5; step++) {
        const turn = document
          .elementFromPoint(box.left + box.width / 2, y + step * 8)
          ?.closest("[data-message-id]");
        if (turn != null) return turn;
      }
      return null;
    };
    const turn = turnAt(box.top + 1) ?? thread.querySelector("[data-message-id]");
    if (turn == null) throw new Error("no turn in the thread");
    const id = turn.getAttribute("data-message-id");
    const start = turn.getBoundingClientRect().top - box.top;
    // The turn under the middle of the viewport, read beside it.
    const middle = turnAt(box.top + box.height / 2) ?? turn;
    const middleId = middle.getAttribute("data-message-id");
    const middleStart = middle.getBoundingClientRect().top - box.top;
    const sentinel = document.createElement("div");
    sentinel.style.cssText =
      "position:fixed;left:0;top:0;width:1px;height:1px;pointer-events:none;visibility:hidden";
    document.body.append(sentinel);
    const watch = { frames: 0, middleWorst: 0, stop: () => {}, worst: 0 };
    const moved = (at: string | null, from: number) => {
      const now = thread.querySelector(`[data-message-id="${at}"]`);
      return now === null
        ? null
        : Math.round(
            Math.abs(now.getBoundingClientRect().top - thread.getBoundingClientRect().top - from) *
              10
          ) / 10;
    };
    const painted = new ResizeObserver(() => {
      const top = moved(id, start);
      if (top === null) return;
      watch.frames++;
      watch.worst = Math.max(watch.worst, top);
      watch.middleWorst = Math.max(watch.middleWorst, moved(middleId, middleStart) ?? 0);
    });
    painted.observe(sentinel);
    let frame = requestAnimationFrame(function grow() {
      sentinel.style.height = sentinel.style.height === "1px" ? "2px" : "1px";
      frame = requestAnimationFrame(grow);
    });
    watch.stop = () => {
      cancelAnimationFrame(frame);
      painted.disconnect();
      sentinel.remove();
    };
    window.__paintedTurn = watch;
  });
}

const FLING_STEPS = 8;
const FLING_DELTA = 500;
const FLING_GAP_MS = 30;

/** Where the box stands, its height, and the top and bottom of "Load earlier turns" from its top
 *  edge. */
type HomeFrame = { top: number; height: number; button: { top: number; bottom: number } | null };
/** Each painted frame after Home, and the page as it stands now. */
type HomeWatch = {
  frames: HomeFrame[];
  now: () => HomeFrame;
  stop: () => void;
  /** Each change of a reasoning part's height after the press, with where it stood against the
   *  middle of the box, and each scroll write of the page's own. */
  resizes: { at: number; by: number; top: number; above: boolean }[];
  writes: { at: number; by: number }[];
};
declare global {
  interface Window {
    __homeWatch?: HomeWatch;
  }
}

test(`Home from the middle of replay ${FORM}, two builds interleaved`, async ({ browser }) => {
  test.skip(!HOME, "the timed loads are the other test");
  if (SHORT_TOP) {
    const oldest = replayFrames
      .filter((each) => each.message.role === "assistant")
      .slice(0, 10)
      .map(
        (each) => each.message.parts.find((part) => part.type === "reasoning")?.text.length ?? 0
      );
    console.log(
      `REASONING-TIMING home form: the 10 oldest answers' reasoning parts of ${Math.min(...oldest)} to ${Math.max(...oldest)} characters`
    );
  }
  test.setTimeout(30 * 60_000);
  expect(harnessProcessCount, "the pair runs under DISPATCH_E2E_PROCESSES=2").toBe(2);
  const labels = {
    a: process.env.REASONING_TIMING_LABEL_A || "a",
    b: process.env.REASONING_TIMING_LABEL_B || "b",
  };
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    session.session_id,
    { earlier: CURSOR, frames: replayFrames, session_id: session.session_id, v: 1 },
    "replay"
  );
  await publishAgentStreamHistory(session.session_id, CURSOR, historyFrames);
  const loads = Number(process.env.REASONING_TIMING_LOADS || "5");
  const order = Array.from({ length: loads }, (_, pair) =>
    pair % 2 === 0 ? (["a", "b"] as const) : (["b", "a"] as const)
  ).flat();
  const results: {
    build: "a" | "b";
    reached: boolean;
    top: number;
    onScreen: boolean;
    largest: number | null;
  }[] = [];
  for (const [index, build] of order.entries()) {
    const context = await asUser(browser, "alice", { colorScheme: "light", viewport: VIEWPORT });
    try {
      await context.addCookies([{ name: processPinCookie, url: baseUrl, value: build }]);
      const page = await context.newPage();
      forwardTrace(page);
      await page.addInitScript(installProbe, PROBE);
      await page.goto(`/agents/${session.session_id}/live`);
      await settleOnScreen(page, REPLAY_MESSAGES, 2_000);
      // The reader halfway up the replay, every part on screen there formatted, the parts near
      // the top far and held; the key goes to a control on screen, as a reader's focus would be.
      await stopAt(page, WIDTHS_AT);
      const focused = await page.evaluate(() => {
        const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        if (thread === null) throw new Error("no thread");
        const box = thread.getBoundingClientRect();
        // The toggle nearest the middle of the box: a part taller than the screen can leave none
        // wholly on it, and a Home key scrolls the box that holds the focus wherever it sits.
        const middle = box.top + box.height / 2;
        const toggle = [
          ...thread.querySelectorAll<HTMLElement>('[data-testid="agent-reasoning-toggle"]'),
        ]
          .map((each) => ({ each, off: Math.abs(each.getBoundingClientRect().top - middle) }))
          .sort((x, y) => x.off - y.off)[0]?.each;
        toggle?.focus({ preventScroll: true });
        return {
          from: thread.scrollTop,
          toggle: toggle !== undefined && document.activeElement === toggle,
        };
      });
      expect(
        focused.toggle,
        "the reasoning toggle nearest the middle of the box takes the focus"
      ).toBe(true);
      await page.evaluate(() => {
        const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        if (thread === null) throw new Error("no thread");
        const now = (): HomeFrame => {
          const box = thread.getBoundingClientRect();
          const button = [...thread.querySelectorAll("button")].find((each) =>
            each.textContent?.includes("Load earlier turns")
          );
          const rect = button?.getBoundingClientRect();
          return {
            button:
              rect === undefined
                ? null
                : { bottom: rect.bottom - box.top, top: rect.top - box.top },
            height: thread.clientHeight,
            top: thread.scrollTop,
          };
        };
        let running = true;
        const resizes: HomeWatch["resizes"] = [];
        const writes: HomeWatch["writes"] = [];
        const sizes = new Map<Element, number>();
        const parts = new ResizeObserver((entries) => {
          const box = thread.getBoundingClientRect();
          for (const entry of entries) {
            const height = entry.borderBoxSize[0]?.blockSize ?? entry.contentRect.height;
            const before = sizes.get(entry.target);
            sizes.set(entry.target, height);
            if (before === undefined || Math.abs(height - before) < 0.5) continue;
            const rect = entry.target.getBoundingClientRect();
            resizes.push({
              above: rect.bottom <= box.top + box.height / 2,
              at: performance.now(),
              by: height - before,
              top: rect.top - box.top,
            });
          }
        });
        for (const part of thread.querySelectorAll('[data-testid="agent-reasoning"]'))
          parts.observe(part);
        window.__reasoningTiming.watchWrites(thread, (write) =>
          writes.push({ at: write.at, by: write.by })
        );
        const watch: HomeWatch = {
          frames: [],
          now,
          resizes,
          stop: () => {
            running = false;
            parts.disconnect();
          },
          writes,
        };
        const next = () => {
          if (!running) return;
          watch.frames.push(now());
          requestAnimationFrame(next);
        };
        window.__homeWatch = watch;
        requestAnimationFrame(next);
      });
      const pressedAt = await page.evaluate(() => performance.now());
      await page.keyboard.press("Home");
      const reached = await page
        .waitForFunction(
          () => window.__homeWatch?.frames.some((frame) => frame.top <= 0) === true,
          undefined,
          {
            polling: "raf",
            timeout: 5_000,
          }
        )
        .then(() => true)
        .catch(() => false);
      const left = reached ? await viewportSettled(page) : null;
      // The watch reads on through the third frame after that, so a move the settling makes is read.
      await page.evaluate(
        () =>
          new Promise<void>((done) => {
            let frames = 0;
            const next = () => (++frames >= 3 ? done() : requestAnimationFrame(next));
            requestAnimationFrame(next);
          })
      );
      const settledAt = await page.evaluate(() => performance.now());
      const { end, resizes, watched, writes } = await page.evaluate(() => {
        const watch = window.__homeWatch;
        if (watch === undefined) throw new Error("no Home watch");
        watch.stop();
        window.__homeWatch = undefined;
        return {
          end: watch.now(),
          resizes: watch.resizes,
          watched: watch.frames,
          writes: watch.writes,
        };
      });
      const at = watched.findIndex((frame) => frame.top <= 0);
      const after = at === -1 ? [] : watched.slice(at);
      const largest = after.length === 0 ? null : Math.max(...after.map((frame) => frame.top));
      const onScreen =
        end.button !== null && end.button.top >= 0 && end.button.bottom <= end.height;
      results.push({ build, largest, onScreen, reached, top: end.top });
      {
        const rel = (at: number) => `+${(at - pressedAt).toFixed(0)}`;
        const above = resizes.filter((resize) => resize.above);
        console.log(
          `REASONING-TIMING home split ${index + 1}/${order.length}, build ${build}: ${resizes.length} reasoning parts changed height after the press, ${above.length} of them wholly above the middle of the box (${above.map((resize) => `${rel(resize.at)} ms ${resize.by > 0 ? "+" : ""}${resize.by.toFixed(0)} px at ${resize.top.toFixed(0)}`).join(", ") || "none"}); the others ${
            resizes
              .filter((resize) => !resize.above)
              .map(
                (resize) =>
                  `${rel(resize.at)} ms ${resize.by > 0 ? "+" : ""}${resize.by.toFixed(0)} px at ${resize.top.toFixed(0)}`
              )
              .slice(0, 12)
              .join(", ") || "none"
          }; page writes ${writes.map((write) => `${rel(write.at)} ms by ${write.by.toFixed(1)} px`).join(", ") || "none"}`
        );
      }
      console.log(
        `REASONING-TIMING home ${index + 1}/${order.length}, build ${build} (${labels[build]}), form ${FORM}, viewport ${VIEWPORT.width}x${VIEWPORT.height}: from scrollTop ${Math.round(focused.from)}, Home ${reached ? `reached the top in frame ${at + 1}` : "never reached the top"}; from then the box stood at most ${largest === null ? "none" : `${Math.round(largest)} px`} down over ${after.length} painted frames; once nothing in the viewport was pending (${Math.round(settledAt - pressedAt)} ms after the press${left === null ? "" : `, ${left.held} held and ${left.pending} pending in the thread`}) the box stood at ${Math.round(end.top)} px and "Load earlier turns" ${end.button === null ? "was not drawn" : `stood from ${Math.round(end.button.top)} to ${Math.round(end.button.bottom)} px, ${onScreen ? "on screen" : "off screen"}`}`
      );
    } finally {
      await context.close();
    }
  }
  // REASONING_TIMING_BARS holds build a or b to Home's bar, `home`, where it names it or names none:
  // in every load Home reaches the top, and once nothing in the viewport is pending, "Load earlier
  // turns" is wholly on screen.
  const held = BARS.build;
  if (held !== null && barred("home", true)) {
    const mine = results.filter((result) => result.build === held);
    // The fix's own statement: from the frame Home reached the top, the box stays at the top in
    // every painted frame, and "Load earlier turns" is on screen once the viewport settles.
    const kept = mine.filter(
      (result) => result.reached && result.onScreen && result.largest !== null && result.largest < 1
    ).length;
    console.log(
      `REASONING-TIMING bar (home): build ${held}, form ${FORM}, the box at the top in every frame from Home reaching it and "Load earlier turns" on screen once the viewport settled in ${kept} of ${mine.length} loads, the box at most ${mine.map((result) => (result.largest === null ? "none" : `${Math.round(result.largest)} px`)).join(", ")} down, at the end ${mine.map((result) => `${Math.round(result.top)} px`).join(", ")}; bar every load`
    );
    expect.soft(kept, `(home) build ${held}, every load`).toBe(mine.length);
  }
});

test(`a wheel fling up through replay ${FORM}, two builds interleaved`, async ({ browser }) => {
  test.skip(!FLING, "the timed loads are the other test");
  test.setTimeout(30 * 60_000);
  expect(harnessProcessCount, "the pair runs under DISPATCH_E2E_PROCESSES=2").toBe(2);
  const labels = {
    a: process.env.REASONING_TIMING_LABEL_A || "a",
    b: process.env.REASONING_TIMING_LABEL_B || "b",
  };
  const entries = { a: entryChunkOf(webDistOf("a")), b: entryChunkOf(webDistOf("b")) };
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    session.session_id,
    { earlier: CURSOR, frames: replayFrames, session_id: session.session_id, v: 1 },
    "replay"
  );
  await publishAgentStreamHistory(session.session_id, CURSOR, historyFrames);
  const flings = Number(process.env.REASONING_TIMING_FLINGS || "10");
  const order = Array.from({ length: flings }, (_, pair) =>
    pair % 2 === 0 ? (["a", "b"] as const) : (["b", "a"] as const)
  ).flat();
  const results: {
    build: "a" | "b";
    fling: number;
    moved: number;
    scrolled: number;
    swapped: number | null;
    pending: number;
    allowance: number | null;
    formattedMs: number | null;
    driftPx: number | null;
    settledMove: number;
    destinationDrift: number | null;
    linePx: number;
    swappedAboveAfterSettle: string[];
    words: FlingWords;
    writesInside: number;
  }[] = [];
  for (const [index, build] of order.entries()) {
    const context = await asUser(browser, "alice", { colorScheme: "light", viewport: VIEWPORT });
    try {
      await context.addCookies([{ name: processPinCookie, url: baseUrl, value: build }]);
      const page = await context.newPage();
      forwardTrace(page);
      await page.addInitScript(installProbe, PROBE);
      await page.goto(`/agents/${session.session_id}/live`);
      await settleOnScreen(page, REPLAY_MESSAGES, 2_000);
      const entry = await page.evaluate(
        () =>
          document.head.querySelector<HTMLScriptElement>('script[type="module"][src]')?.src ?? null
      );
      expect(
        entry === null ? null : new URL(entry).pathname,
        `fling ${index + 1} ran build ${build}'s page`
      ).toBe(entries[build]);
      // The fling starts with the oldest of the newest screenful at the top of the box, so the held
      // parts above it come near, and swap, while the wheel moves.
      await page.evaluate((id) => {
        const element = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        const turn = element?.querySelector(`[data-message-id="${id}"]`);
        if (element == null || turn == null) throw new Error("no start turn");
        element.scrollTop += turn.getBoundingClientRect().top - element.getBoundingClientRect().top;
      }, WATCHED[0]);
      await settleOnScreen(page, REPLAY_MESSAGES, 1_000);
      const thread = page.getByTestId("agent-thread");
      const box = await thread.boundingBox();
      if (box === null) throw new Error("no thread box");
      // The reader's turn: the one under the middle of the box, read by its own top, so a
      // correction that keeps it in place is not counted as the reader's scroll.
      const before = await page.evaluate(() => {
        const element = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        if (element === null) throw new Error("no thread");
        const frame = element.getBoundingClientRect();
        const turns = [...element.querySelectorAll<HTMLElement>("[data-message-id]")];
        const under = turns.find((turn) => {
          const rect = turn.getBoundingClientRect();
          return rect.bottom > frame.top + frame.height / 2 && rect.top < frame.bottom;
        });
        const last = window.__reasoningTiming.samples.at(-1);
        return {
          held: last?.held ?? -1,
          linePx: under === undefined ? NaN : parseFloat(getComputedStyle(under).lineHeight),
          id: under?.getAttribute("data-message-id") ?? null,
          scrollTop: element.scrollTop,
          top: under === undefined ? null : under.getBoundingClientRect().top,
        };
      });
      // The fling's split: each scroll write of the page's own on the thread, each scroll event,
      // each wheel, and each change of an open reasoning block's height, timed; the held parts at
      // the first wheel and at each end of the reader's scroll. Each wheel, and each scroll of the
      // reader's own after it, takes the line afresh (what is under the middle of the box, and each
      // of its ancestors up to its turn), its formatted time counted from the last wheel: the
      // engine's scroll from a wheel runs on for frames after it, which a line taken at the wheel
      // alone would read as a move. A scroll that follows a write of the page's own takes no line
      // and keeps the window open to the third frame after it, so a move before or by the follow
      // hook's correction at the scroll's end is read.
      await page.evaluate((id) => {
        const element = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        if (element === null) throw new Error("no thread");
        const probe = window.__reasoningTiming;
        const log: FlingLog = {
          ends: [],
          heldAtFirstWheel: null,
          pendingAbove: [],
          resizes: [],
          scrolls: [],
          wheels: [],
          writes: [],
        };
        window.__flingLog = log;
        probe.watchWrites(element, (write) => log.writes.push(write));
        const turnSelector = "[data-message-id]";
        const reasoningSelector = '[data-testid="agent-reasoning"]';
        type Letter = { node: Text; offset: number; value: string };
        type Anchor = {
          turn: string;
          letter: Letter;
          index: number;
          lead: string;
          letters: string;
          top: number;
          sampledY: number;
        };
        const anchors = new WeakMap<EndOfWheel, Record<keyof FlingWords, Anchor | null>>();
        const lettersIn = (turn: Element): Letter[] => {
          const walker = document.createTreeWalker(turn, NodeFilter.SHOW_TEXT);
          const letters: Letter[] = [];
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            if (!(node instanceof Text) || node.parentElement?.closest("[hidden]") != null)
              continue;
            for (const match of node.data.matchAll(/[\p{L}\p{N}]/gu)) {
              letters.push({ node, offset: match.index, value: match[0] });
            }
          }
          return letters;
        };
        const glyphBox = ({ node, offset, value }: Letter): DOMRect | null => {
          if (node.data.slice(offset, offset + value.length) !== value) return null;
          const range = document.createRange();
          range.setStart(node, offset);
          range.setEnd(node, offset + value.length);
          return range.getClientRects()[0] ?? null;
        };
        const capture = (box: DOMRect, fraction: number): Anchor | null => {
          const x = box.left + box.width / 2;
          const y = box.top + box.height * fraction;
          for (const dy of [0, 8, -8, 16, -16, 24, 32, 40]) {
            for (const dx of [0, -16, 16, -40, 40, -80, 80]) {
              const caret = document.caretRangeFromPoint(x + dx, y + dy);
              if (caret === null) continue;
              const node = caret.startContainer;
              if (!(node instanceof Text)) continue;
              const turn = node.parentElement?.closest(turnSelector);
              const key = turn?.getAttribute("data-message-id");
              if (turn == null || key == null || !element.contains(turn)) continue;
              const letters = lettersIn(turn);
              const index = letters.findIndex(
                (letter) => letter.node === node && letter.offset >= caret.startOffset
              );
              const letter = letters[index];
              const rect = letter === undefined ? null : glyphBox(letter);
              if (rect == null || y + dy < rect.top - 1 || y + dy > rect.bottom + 1) continue;
              return {
                turn: key,
                letter,
                index,
                lead: letters
                  .slice(Math.max(0, index - 24), index)
                  .map((each) => each.value)
                  .join(""),
                letters: letters
                  .slice(index, index + 24)
                  .map((each) => each.value)
                  .join(""),
                top: rect.top - box.top,
                sampledY: y + dy - box.top,
              };
            }
          }
          return null;
        };
        const locate = (
          turn: Element,
          anchor: Anchor
        ): { letter: Letter; foundBy: "node" | "letters" } | null => {
          const letters = lettersIn(turn);
          const former = letters.findIndex(
            (letter) => letter.node === anchor.letter.node && letter.offset === anchor.letter.offset
          );
          const runAt = (index: number) =>
            letters
              .slice(index, index + anchor.letters.length)
              .map((letter) => letter.value)
              .join("");
          if (former >= 0 && runAt(former) === anchor.letters) {
            return { letter: letters[former], foundBy: "node" };
          }
          const all = letters.map((letter) => letter.value).join("");
          const positions: number[] = [];
          for (
            let at = all.indexOf(anchor.letters);
            at !== -1;
            at = all.indexOf(anchor.letters, at + 1)
          ) {
            positions.push(at);
          }
          const leadMatches = (at: number) =>
            all.slice(Math.max(0, at - anchor.lead.length), at) === anchor.lead;
          const candidates = positions.filter(leadMatches);
          const supported = candidates.length === 0 ? positions : candidates;
          const index = supported.sort(
            (a, b) => Math.abs(a - anchor.index) - Math.abs(b - anchor.index)
          )[0];
          if (index === undefined) return null;
          if (
            supported.length > 1 &&
            Math.abs(index - anchor.index) === Math.abs(supported[1] - anchor.index)
          )
            return null;
          return { letter: letters[index], foundBy: "letters" };
        };
        const inspect = (anchor: Anchor | null, held: string[]): WordReading | null => {
          if (anchor === null) return null;
          const turn = element.querySelector(`[data-message-id="${CSS.escape(anchor.turn)}"]`);
          const located = turn === null ? null : locate(turn, anchor);
          const rect = located === null ? null : glyphBox(located.letter);
          const formatted: WordReading["formatted"] = [];
          if (turn !== null && rect !== null && located !== null) {
            for (const key of held) {
              const [id, index] = key.split(":");
              const changed = element.querySelector(`[data-message-id="${CSS.escape(id)}"]`);
              const part = changed?.querySelectorAll(reasoningSelector)[Number(index)];
              if (part?.querySelector(".dispatch-markdown:not([data-markdown-pending])") == null)
                continue;
              const box = part.getBoundingClientRect();
              const contains = part.contains(located.letter.node);
              const position = contains
                ? "contains-letter"
                : box.bottom <= rect.top
                  ? id === anchor.turn
                    ? "same-turn-above"
                    : "turn-above"
                  : "below";
              formatted.push({
                part: key,
                position,
                aboveLetterPxAtEnd: contains ? rect.top - box.top : null,
              });
            }
          }
          return {
            turn: anchor.turn,
            letters: anchor.letters,
            start: anchor.top,
            end: rect === null ? null : rect.top - element.getBoundingClientRect().top,
            sampledY: anchor.sampledY,
            foundBy: located?.foundBy ?? null,
            formatted,
          };
        };
        window.__flingWords = (end) => {
          const saved = log.ends.find((each) => each.at === end.at);
          const points = saved === undefined ? undefined : anchors.get(saved);
          return {
            readingLine: inspect(points?.readingLine ?? null, end.held),
            middle: inspect(points?.middle ?? null, end.held),
          };
        };
        // The held reasoning parts, each by its turn's id and its place in that turn.
        const heldParts = () =>
          [...element.querySelectorAll("[data-message-id]")].flatMap((turn) => {
            const key = turn.getAttribute("data-message-id");
            if (turn.hasAttribute("data-turn-held")) {
              return [...turn.querySelectorAll("[data-markdown-held]")].map(
                (_, part) => `${key}:${part}`
              );
            }
            return [...turn.querySelectorAll('[data-testid="agent-reasoning"]')].flatMap(
              (part, index) =>
                part.querySelector("[data-markdown-held]") === null ? [] : [`${key}:${index}`]
            );
          });
        // The reader's turn where the end of their scroll leaves it, before a part the band let
        // wait for that end swaps in below the line the follow hook keeps.
        const turnTop = () =>
          id === null
            ? null
            : (element.querySelector(`[data-message-id="${id}"]`)?.getBoundingClientRect().top ??
              null);
        probe.scrollEnded = () => {
          const box = element.getBoundingClientRect();
          const middle = box.top + box.height / 2;
          let destination: { id: string; top: number } | null = null;
          for (const turn of element.querySelectorAll("[data-message-id]")) {
            const bounds = turn.getBoundingClientRect();
            const key = turn.getAttribute("data-message-id");
            if (key !== null && bounds.bottom > middle && bounds.top < box.bottom) {
              destination = { id: key, top: bounds.top - box.top };
              break;
            }
          }
          const end = { at: performance.now(), destination, held: heldParts(), top: turnTop() };
          anchors.set(end, { readingLine: capture(box, 1 / 3), middle: capture(box, 1 / 2) });
          log.ends.push(end);
        };
        const readersTurn = id === null ? null : element.querySelector(`[data-message-id="${id}"]`);
        const pendingAbove = () =>
          readersTurn === null
            ? []
            : [...element.querySelectorAll("[data-message-id]")]
                .filter(
                  (turn) =>
                    (turn.compareDocumentPosition(readersTurn) &
                      Node.DOCUMENT_POSITION_FOLLOWING) !==
                    0
                )
                .flatMap((turn) =>
                  [...turn.querySelectorAll('[data-testid="agent-reasoning"]')].flatMap(
                    (part, index) =>
                      part.querySelector("[data-markdown-pending]:not([data-markdown-held])") ===
                      null
                        ? []
                        : [`${turn.getAttribute("data-message-id")}:${index}`]
                  )
                );
        const watchPending = () => {
          if (window.__flingLog !== log) return;
          if (log.wheels.length > 0) {
            const parts = pendingAbove();
            if (parts.length > 0) log.pendingAbove.push({ at: performance.now(), parts });
          }
          requestAnimationFrame(watchPending);
        };
        requestAnimationFrame(watchPending);
        const takeLine = (started: number) => {
          const box = element.getBoundingClientRect();
          let under: Element | null = null;
          for (let step = 0; under === null && step <= 50; step++) {
            const hit = document.elementFromPoint(
              box.left + box.width / 2,
              box.top + box.height / 2 + step * 4
            );
            under = hit === null || hit.closest("[data-message-id]") === null ? null : hit;
          }
          const chain: { element: Element; top: number }[] = [];
          for (let node = under; node !== null; node = node.parentElement) {
            chain.push({ element: node, top: node.getBoundingClientRect().top - box.top });
            if (node.hasAttribute("data-message-id")) break;
          }
          const prior = probe.watch;
          const worst = prior !== null && prior.started === started ? prior.worst : 0;
          probe.watch = under === null ? null : { atLeast: 3, chain, frames: 0, started, worst };
        };
        element.addEventListener(
          "wheel",
          () => {
            const at = performance.now();
            if (log.wheels.length === 0) log.heldAtFirstWheel = heldParts();
            log.wheels.push(at);
            takeLine(at);
          },
          { capture: true, passive: true }
        );
        element.addEventListener(
          "scroll",
          () => {
            const followsWrite = probe.pageScrolled();
            log.scrolls.push({ at: performance.now(), page: followsWrite });
            const wheel = log.wheels.at(-1);
            const watch = probe.watch;
            if (!followsWrite) {
              if (wheel !== undefined) takeLine(wheel);
            } else if (watch !== null) {
              watch.atLeast = watch.frames + 3;
              watch.settled = undefined;
            }
          },
          { passive: true }
        );
        const heights = new Map<Element, number>();
        const observer = new ResizeObserver((entries) => {
          for (const entry of entries) {
            const was = heights.get(entry.target);
            heights.set(entry.target, entry.contentRect.height);
            if (was !== undefined && was !== entry.contentRect.height) {
              log.resizes.push({
                at: performance.now(),
                by: entry.contentRect.height - was,
                held: entry.target.hasAttribute("data-markdown-held"),
              });
            }
          }
        });
        for (const block of element.querySelectorAll(
          '[data-testid="agent-reasoning"] .dispatch-markdown'
        ))
          observer.observe(block);
      }, before.id);
      // Each fling starts once no body in the thread waits on its parse, so no parse begun before
      // it lands inside its window.
      await page.waitForFunction(
        () =>
          document.querySelectorAll(
            '[data-testid="agent-thread"] [data-markdown-pending]:not([data-markdown-held]):not([data-turn-held] *)'
          ).length === 0,
        undefined,
        { polling: "raf", timeout: 30_000 }
      );
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
      for (let step = 0; step < FLING_STEPS; step++) {
        await page.mouse.wheel(0, -FLING_DELTA);
        await page.waitForTimeout(FLING_GAP_MS);
      }
      // The fling has ended once the thread has held still for half a second.
      await page.waitForFunction(
        () => {
          const element = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
          const probe = window as unknown as { __flingLast?: { top: number; at: number } };
          if (element === null) return false;
          const now = performance.now();
          if (probe.__flingLast === undefined || probe.__flingLast.top !== element.scrollTop) {
            probe.__flingLast = { at: now, top: element.scrollTop };
            return false;
          }
          return now - probe.__flingLast.at >= 500;
        },
        undefined,
        { polling: 50, timeout: 15_000 }
      );
      const after = await page.evaluate((id) => {
        const element = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        if (element === null) throw new Error("no thread");
        const turn =
          id === null ? null : element.querySelector<HTMLElement>(`[data-message-id="${id}"]`);
        const last = window.__reasoningTiming.samples.at(-1);
        return {
          held: last?.held ?? -1,
          scrollTop: element.scrollTop,
          top: turn === null ? null : turn.getBoundingClientRect().top,
        };
      }, before.id);
      const settledMove =
        before.top === null || after.top === null ? Number.NaN : Math.round(after.top - before.top);
      const scrolled = Math.round(before.scrollTop - after.scrollTop);
      await page
        .waitForFunction(() => window.__reasoningTiming.watch?.settled !== undefined, undefined, {
          polling: 100,
          timeout: 15_000,
        })
        .catch(() => undefined);
      const watch = await page.evaluate(() => {
        const taken = window.__reasoningTiming.watch;
        window.__reasoningTiming.watch = null;
        return taken === null
          ? null
          : {
              formatted: taken.formatted,
              settled: taken.settled,
              started: taken.started,
              worst: taken.worst,
            };
      });
      const formattedMs =
        watch?.formatted === undefined || watch.started === undefined
          ? null
          : watch.formatted - watch.started;
      const driftPx =
        watch === null || watch.settled === undefined ? null : Math.round(watch.worst * 10) / 10;
      const log = await page.evaluate(() => window.__flingLog);
      if (log === undefined) throw new Error("no fling log");
      // The parts held at the first wheel that the end of the reader's scroll after the last wheel
      // finds swapped to their body, whose growth the overshoot bar allows for; a part the band
      // held again by then is not one of them.
      const lastWheel = log.wheels.at(-1);
      const end =
        lastWheel === undefined ? undefined : log.ends.find((each) => each.at >= lastWheel);
      const first = log.heldAtFirstWheel ?? [];
      const swappedParts =
        end === undefined ? null : first.filter((part) => !end.held.includes(part));
      const swapped = swappedParts === null ? null : swappedParts.length;
      const heldAgain =
        end === undefined ? null : end.held.filter((part) => !first.includes(part)).length;
      // The overshoot's allowance: each part that swapped by the scroll's end, and each part above
      // the reader whose body waited on its parse at any frame of the fling, once.
      const firstWheel = log.wheels[0];
      const pendingParts = new Set(
        end === undefined || firstWheel === undefined
          ? []
          : log.pendingAbove
              .filter((frame) => frame.at >= firstWheel && frame.at <= end.at)
              .flatMap((frame) => frame.parts)
      );
      const allowance =
        swappedParts === null ? null : new Set([...swappedParts, ...pendingParts]).size;
      const writesInside = log.writes.filter((write) => write.inside).length;
      // The scroll's own reach: where the reader's turn stood at the end of their scroll.
      const moved =
        before.top === null || end?.top == null ? Number.NaN : Math.round(end.top - before.top);
      const swappedAboveAfterSettle = await page.evaluate(
        ({ reference, firstHeld }) => {
          const thread = document.querySelector('[data-testid="agent-thread"]');
          const anchor = thread?.querySelector(`[data-message-id="${reference}"]`);
          if (thread == null || anchor == null) return [];
          return firstHeld.filter((key) => {
            const [id, part] = key.split(":");
            const turn = thread.querySelector(`[data-message-id="${id}"]`);
            const body = turn?.querySelectorAll('[data-testid="agent-reasoning"]')[Number(part)];
            return (
              turn != null &&
              body != null &&
              (turn.compareDocumentPosition(anchor) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0 &&
              !turn.hasAttribute("data-turn-held") &&
              body.querySelector("[data-markdown-held]") === null &&
              body.querySelector(".dispatch-markdown:not([data-markdown-pending])") !== null
            );
          });
        },
        { reference: before.id, firstHeld: first }
      );
      const destinationDrift = await page.evaluate((destination) => {
        if (destination == null) return null;
        const thread = document.querySelector('[data-testid="agent-thread"]');
        const row = thread?.querySelector(`[data-message-id="${destination.id}"]`);
        return thread == null || row == null
          ? null
          : row.getBoundingClientRect().top - thread.getBoundingClientRect().top - destination.top;
      }, end?.destination ?? null);
      const words = await page.evaluate(
        (end) =>
          end === undefined
            ? { readingLine: null, middle: null }
            : (window.__flingWords?.(end) ?? { readingLine: null, middle: null }),
        end
      );
      results.push({
        allowance,
        build,
        destinationDrift,
        driftPx,
        fling: index + 1,
        formattedMs,
        moved,
        pending: pendingParts.size,
        scrolled,
        settledMove,
        linePx: before.linePx,
        swapped,
        swappedAboveAfterSettle,
        words,
        writesInside,
      });
      console.log(
        `REASONING-KEPT 8 ${index + 1} ${build} ${JSON.stringify({ moved, destination: end?.destination, destinationDrift, settledMove, linePx: before.linePx, swappedAboveAfterSettle, words, writesInside })}`
      );
      console.log(
        `REASONING-TIMING fling settle ${index + 1}, build ${build}: from the last wheel, the viewport formatted ${ms(formattedMs)}, the thread settled ${ms(watch?.settled === undefined || watch.started === undefined ? null : watch.settled - watch.started)}, the line moved at most ${driftPx === null ? "none" : `${driftPx} px`}`
      );
      const start = log.wheels[0] ?? 0;
      const lastScroll = log.scrolls.at(-1);
      const rel = (at: number) => `+${(at - start).toFixed(0)}`;
      console.log(
        `REASONING-TIMING fling ${index + 1}/${order.length}, build ${build} (${labels[build]}), form ${FORM}, viewport ${VIEWPORT.width}x${VIEWPORT.height}: asked ${FLING_STEPS * FLING_DELTA} px up in ${FLING_STEPS} wheels; the reader's turn moved down ${moved} px by the end of the reader's scroll (${settledMove} px once the thread stood still); scrollTop moved ${scrolled} px; ${swapped ?? "none"} parts held at the first wheel swapped to their body by the scroll's end, ${heldAgain ?? "none"} held again (held ${before.held} to ${after.held})`
      );
      console.log(
        `REASONING-TIMING fling split ${index + 1}, build ${build}: wheels at ${log.wheels.map(rel).join(" ")} ms; ${log.scrolls.length} scroll events (${log.scrolls.filter((scroll) => scroll.page).length} after a page write), the last at ${lastScroll === undefined ? "none" : rel(lastScroll.at)} ms; the reader's scroll ended at ${end === undefined ? "none" : rel(end.at)} ms; page writes ${log.writes.map((write) => `${rel(write.at)} ms by ${write.by.toFixed(1)} px, ${write.sinceWheel ?? "?"} frames after the last wheel${write.inside ? " INSIDE the reader's scroll" : ""}`).join(", ") || "none"}; block resizes ${log.resizes.map((resize) => `${rel(resize.at)} ms ${resize.by > 0 ? "+" : ""}${resize.by.toFixed(0)} px${resize.held ? " held" : ""}`).join(", ") || "none"}`
      );
    } finally {
      await context.close();
    }
  }
  for (const build of ["a", "b"] as const) {
    const mine = results.filter((result) => result.build === build);
    console.log(
      `REASONING-TIMING fling build ${build} (${labels[build]}), form ${FORM}: asked ${FLING_STEPS * FLING_DELTA} px each; the reader's turn moved ${mine.map((result) => result.moved).join(", ")} px; scrollTop moved ${mine.map((result) => result.scrolled).join(", ")} px; parts swapped ${mine.map((result) => result.swapped ?? "none").join(", ")}; formatted ${mine.map((result) => ms(result.formattedMs)).join(", ")} after the last wheel; the line moved at most ${mine.map((result) => (result.driftPx === null ? "none" : `${result.driftPx} px`)).join(", ")}; page writes inside the reader's scroll ${mine.map((result) => result.writesInside).join(", ")}; overshoot per swapped part ${mine.map((result) => (result.swapped === null ? "none" : result.swapped === 0 ? `${result.moved - FLING_STEPS * FLING_DELTA} px, none swapped` : `${((result.moved - FLING_STEPS * FLING_DELTA) / result.swapped).toFixed(1)} px`)).join(", ")}`
    );
  }
  const out = process.env.REASONING_TIMING_DIR || "/work/out";
  writeFileSync(join(out, "fling.json"), JSON.stringify({ results }, null, 2));
  // REASONING_TIMING_BARS holds build a or b to the fling's bars it names, or, where it names
  // none, to all five, in every fling: `reach`, the reader's turn moves at least 98% of the asked
  // distance, so no scroll is cut short; `overshoot`, at most 120 px further for each part held at
  // the first wheel that swapped to its body by the end of the reader's scroll (the growth above
  // the reader during the scroll, which a held block's estimate leaves); `flingformatted`, the
  // viewport formats within 2.5 s of the last wheel; `flingline`, the line moves at most 2 px from
  // there to its window's end; `flingwrites`, the page writes no scroll inside the reader's scroll.
  const held = BARS.build;
  if (held !== null) {
    const asked = FLING_STEPS * FLING_DELTA;
    const mine = results.filter((each) => each.build === held);
    const view = `form ${FORM}, viewport ${VIEWPORT.width}x${VIEWPORT.height}`;
    if (barred("8")) {
      for (const result of mine) {
        if (BARS.build === "a")
          expect
            .soft(
              result.swappedAboveAfterSettle.length,
              `(8) build ${held}, fling ${result.fling}, a held part above the reader formats`
            )
            .toBeGreaterThan(0);
        expect
          .soft(
            Math.abs(result.moved - asked),
            `(8) build ${held}, fling ${result.fling}, reader movement`
          )
          .toBeLessThanOrEqual(result.linePx);
        const destination =
          result.destinationDrift === null ? Infinity : result.moved + result.destinationDrift;
        expect
          .soft(
            Math.abs(destination - asked),
            `(8) build ${held}, fling ${result.fling}, settled destination`
          )
          .toBeLessThanOrEqual(result.linePx);
      }
    }
    if (barred("8words")) {
      for (const result of mine) {
        const where = `build ${held}, fling ${result.fling}`;
        expect
          .soft(Math.abs(result.moved - asked), `(8motion) ${where}, reader movement`)
          .toBeLessThanOrEqual(result.linePx);
        if (process.env.REASONING_WORD_CONTROL === "during-wheel") {
          expect
            .soft(result.writesInside, `(8control) ${where}, correction writes during wheel motion`)
            .toBeGreaterThan(0);
        }
        const { readingLine, middle } = result.words;
        expect
          .soft(
            readingLine?.end != null && middle?.end != null,
            `(8anchors) ${where}, both points found their original letters`
          )
          .toBe(true);
        if (readingLine?.end != null) {
          expect
            .soft(
              Math.abs(readingLine.end - readingLine.start),
              `(8words) ${where}, reading-line drift`
            )
            .toBeLessThanOrEqual(result.linePx);
        }
        if (BARS.build === "a") {
          expect
            .soft(
              result.swappedAboveAfterSettle.length,
              `(8swaps) ${where}, a held part above the reader formats`
            )
            .toBeGreaterThan(0);
        }
      }
    }
    if (barred("reach", true)) {
      console.log(
        `REASONING-TIMING bar (reach): build ${held}, ${view}, the reader's turn moved ${mine.map((each) => each.moved).join(", ")} of ${asked} px, bar ${asked * 0.98} px`
      );
      for (const result of mine) {
        expect
          .soft(
            result.moved,
            `(reach) build ${held}, fling ${result.fling}, the reader's turn moved ${result.moved} of ${asked} px`
          )
          .toBeGreaterThanOrEqual(asked * 0.98);
      }
    }
    if (barred("overshoot", true)) {
      console.log(
        `REASONING-TIMING bar (overshoot): build ${held}, ${view}, ${mine.map((each) => `${each.moved - asked} px past ${asked} px with ${each.swapped ?? "none"} parts swapped and ${each.pending} above the reader pending (${each.allowance ?? "none"} in all)`).join(", ")}, bar 120 px a part`
      );
      for (const result of mine) {
        expect
          .soft(
            result.moved - asked,
            `(overshoot) build ${held}, fling ${result.fling}, with ${result.allowance ?? "no reading of the"} parts allowed`
          )
          .toBeLessThanOrEqual(
            result.allowance === null ? Number.NEGATIVE_INFINITY : 120 * result.allowance
          );
      }
    }
    if (barred("flingformatted", true)) {
      console.log(
        `REASONING-TIMING bar (flingformatted): build ${held}, ${view}, formatted ${mine.map((each) => ms(each.formattedMs)).join(", ")} after the last wheel, bar ${BAR_MS} ms`
      );
      for (const result of mine) {
        expect
          .soft(
            result.formattedMs ?? Number.POSITIVE_INFINITY,
            `(flingformatted) build ${held}, fling ${result.fling}, formatted after the last wheel`
          )
          .toBeLessThanOrEqual(BAR_MS);
      }
    }
    if (barred("flingline", true)) {
      console.log(
        `REASONING-TIMING bar (flingline): build ${held}, ${view}, the line moved at most ${mine.map((each) => (each.driftPx === null ? "none" : `${each.driftPx} px`)).join(", ")} from the last wheel, bar 2 px`
      );
      for (const result of mine) {
        expect
          .soft(
            result.driftPx ?? Number.POSITIVE_INFINITY,
            `(flingline) build ${held}, fling ${result.fling}, the line from the last wheel`
          )
          .toBeLessThanOrEqual(2);
      }
    }
    if (barred("flingwrites", true)) {
      console.log(
        `REASONING-TIMING bar (flingwrites): build ${held}, ${view}, page writes inside the reader's scroll ${mine.map((each) => each.writesInside).join(", ")}, bar 0`
      );
      for (const result of mine) {
        expect
          .soft(
            result.writesInside,
            `(flingwrites) build ${held}, fling ${result.fling}, page writes inside the reader's scroll`
          )
          .toBe(0);
      }
    }
  }
});

test(`a sweep up through replay ${FORM} and one page of earlier turns, two builds interleaved`, async ({
  browser,
}) => {
  test.skip(SWEEP === null, "the timed loads are the other test");
  test.setTimeout(40 * 60_000);
  expect(harnessProcessCount, "the pair runs under DISPATCH_E2E_PROCESSES=2").toBe(2);
  const labels = {
    a: process.env.REASONING_TIMING_LABEL_A || "a",
    b: process.env.REASONING_TIMING_LABEL_B || "b",
  };
  const entries = { a: entryChunkOf(webDistOf("a")), b: entryChunkOf(webDistOf("b")) };
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    session.session_id,
    { earlier: CURSOR, frames: replayFrames, session_id: session.session_id, v: 1 },
    "replay"
  );
  await publishAgentStreamHistory(session.session_id, CURSOR, historyFrames);
  const order = Array.from({ length: LOADS_PER_BUILD }, (_, pair) =>
    pair % 2 === 0 ? (["a", "b"] as const) : (["b", "a"] as const)
  ).flat();
  const results: {
    build: "a" | "b";
    reached: boolean;
    settledMs: number | null;
    sweep: number;
    writesInside: number;
  }[] = [];
  for (const [index, build] of order.entries()) {
    const context = await asUser(browser, "alice", { colorScheme: "light", viewport: VIEWPORT });
    try {
      await context.addCookies([{ name: processPinCookie, url: baseUrl, value: build }]);
      const page = await context.newPage();
      forwardTrace(page);
      await page.addInitScript(installProbe, PROBE);
      await page.goto(`/agents/${session.session_id}/live`);
      await settleOnScreen(page, REPLAY_MESSAGES, 2_000);
      const entry = await page.evaluate(
        () =>
          document.head.querySelector<HTMLScriptElement>('script[type="module"][src]')?.src ?? null
      );
      expect(
        entry === null ? null : new URL(entry).pathname,
        `sweep ${index + 1} ran build ${build}'s page`
      ).toBe(entries[build]);
      const load = page.getByRole("button", { exact: true, name: "Load earlier turns" });
      await load.scrollIntoViewIfNeeded();
      await load.click();
      await settleOnScreen(page, REPLAY_MESSAGES + historyIds.length, 1_000, historyIds.length);
      await page.evaluate(() => {
        const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        if (thread === null) throw new Error("no thread");
        thread.scrollTop = thread.scrollHeight;
      });
      await settleOnScreen(page, REPLAY_MESSAGES + historyIds.length, 1_000, historyIds.length);
      // The sweep's log: the page's own scroll writes on the thread, and the state at each input
      // (each wheel, or each write of the scripted sweep). Each input, and each scroll of the
      // reader's own after a wheel, is where the last input landed so far, and starts the probe's
      // wait for the first frame with nothing inside the viewport pending (`clear`). A scroll that
      // follows a write of the page's own is no landing.
      await page.evaluate((wheel) => {
        const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        if (thread === null) throw new Error("no thread");
        const probe = window.__reasoningTiming;
        const landed = (at: number) => {
          log.landed = at;
          probe.clear = { since: at };
        };
        const log: SweepLog = {
          heightBefore: thread.scrollHeight,
          heldBefore: thread.querySelectorAll("[data-markdown-held]").length,
          landed: null,
          last: null,
          mark: () => {
            const box = thread.getBoundingClientRect();
            const pending = [...thread.querySelectorAll("[data-markdown-pending]")].filter(
              (body) => {
                const rect = body.getBoundingClientRect();
                return rect.bottom > box.top && rect.top < box.bottom;
              }
            );
            log.wheelFrames.push(probe.frame);
            log.last = {
              at: performance.now(),
              held: thread.querySelectorAll("[data-markdown-held]").length,
              pendingInView: pending.length,
              queue: probe.workerPosts.length - probe.workerAnswers.length,
            };
            landed(log.last.at);
          },
          scripted: false,
          scrollTopBefore: thread.scrollTop,
          wheelFrames: [],
          writes: [],
        };
        window.__sweepLog = log;
        probe.watchWrites(thread, (write) => {
          if (!log.scripted)
            log.writes.push({
              ...write,
              sinceWheelMs: log.last === null ? undefined : write.at - log.last.at,
            });
        });
        thread.addEventListener("wheel", () => log.mark(), { capture: true, passive: true });
        if (wheel) {
          thread.addEventListener(
            "scroll",
            () => {
              if (log.last !== null && !probe.pageScrolled()) landed(performance.now());
            },
            { passive: true }
          );
        }
      }, SWEEP === "wheel");
      const reached = () =>
        page.evaluate((oldest) => {
          const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
          const turn = thread?.querySelector(`[data-message-id="${oldest}"]`);
          if (thread == null || turn == null) throw new Error("no oldest turn of the page");
          return turn.getBoundingClientRect().top >= thread.getBoundingClientRect().top - 1;
        }, historyIds[0]);
      const step = await page.evaluate(() =>
        Math.round(
          (document.querySelector<HTMLElement>('[data-testid="agent-thread"]')?.clientHeight ?? 0) *
            0.75
        )
      );
      let frames = 0;
      let reachedOldest = await reached();
      if (SWEEP === "wheel") {
        // A reader's scroll: one wheel of three quarters of the viewport a frame.
        const box = await page.getByTestId("agent-thread").boundingBox();
        if (box === null) throw new Error("no thread box");
        await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
        while (!reachedOldest && frames < 2_000) {
          await page.mouse.wheel(0, -step);
          await page.evaluate(
            () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()))
          );
          frames++;
          reachedOldest = await reached();
        }
        // The last step has landed once the reader's scroll is over.
        await page
          .waitForFunction(() => !window.__reasoningTiming.readers.open, undefined, {
            polling: "raf",
            timeout: 15_000,
          })
          .catch(() => undefined);
      } else {
        // A scripted scroll, which is no input of the reader's: the hold corrects it, as it should.
        frames = await page.evaluate(
          async ({ oldest, by }) => {
            const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
            const log = window.__sweepLog;
            if (thread === null || log === undefined) throw new Error("no thread");
            let count = 0;
            for (;;) {
              const turn = thread.querySelector(`[data-message-id="${oldest}"]`);
              if (turn === null) throw new Error("no oldest turn of the page");
              const target =
                thread.scrollTop +
                (turn.getBoundingClientRect().top - thread.getBoundingClientRect().top);
              if (thread.scrollTop <= target + 1) break;
              log.scripted = true;
              thread.scrollTop = Math.max(target, thread.scrollTop - by);
              log.scripted = false;
              log.mark();
              count++;
              await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
            }
            return count;
          },
          { by: step, oldest: historyIds[0] }
        );
        reachedOldest = await reached();
      }
      const sweep = await page.evaluate(() => {
        const log = window.__sweepLog;
        if (log === undefined || log.last === null) throw new Error("no sweep input");
        return {
          cameNear: log.heldBefore - log.last.held,
          lastInput: log.last.at,
          landed: log.landed,
          pageWrites: log.writes.length,
          pageWritten: log.writes.reduce((sum, write) => sum + write.by, 0),
          writesInside: log.writes.filter((write) => write.inside).length,
          writeFrames: log.writes.map((write) => write.sinceWheel),
          // Each write: its size, and its frames and time after the wheel step before it.
          eachWrite: log.writes.map((write) => ({
            by: write.by,
            frames: write.sinceWheel,
            ms: write.sinceWheelMs ?? null,
          })),
          wheelFrames: log.wheelFrames,
          pendingInView: log.last.pendingInView,
          queue: log.last.queue,
        };
      });
      const settledMs = await page
        .waitForFunction(
          () => {
            const clear = window.__reasoningTiming.clear;
            // An object, since a reading of 0 ms is falsy and would read as not yet.
            return clear?.painted === undefined ? false : { ms: clear.painted - clear.since };
          },
          undefined,
          { polling: 100, timeout: 15_000 }
        )
        .then(async (handle) => ((await handle.jsonValue()) as { ms: number }).ms)
        .catch(() => null);
      results.push({
        build,
        reached: reachedOldest,
        settledMs,
        sweep: index + 1,
        writesInside: sweep.writesInside,
      });
      const swept = await page.evaluate(() => {
        const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
        return (window.__sweepLog?.scrollTopBefore ?? 0) - (thread?.scrollTop ?? 0);
      });
      const gaps = sweep.wheelFrames.slice(1).map((frame, at) => frame - sweep.wheelFrames[at]);
      const pacing =
        gaps.length === 0
          ? "none"
          : `${Math.min(...gaps)} to ${Math.max(...gaps)} (median ${median(gaps)})`;
      const after = sweep.writeFrames.filter((frame): frame is number => frame !== null);
      console.log(
        `REASONING-TIMING sweep ${SWEEP} ${index + 1}/${order.length}, build ${build} (${labels[build]}), form ${FORM}, viewport ${VIEWPORT.width}x${VIEWPORT.height}: ${frames} inputs, ${pacing} frames apart, ${Math.round(swept)} px swept; the page wrote the scroll ${sweep.pageWrites} times, by ${Math.round(sweep.pageWritten)} px in all, ${sweep.writesInside} of them inside the reader's scroll, ${after.length === 0 ? "none" : `${Math.min(...after)} to ${Math.max(...after)}`} frames after the last wheel (each write against the wheel step before it: ${sweep.eachWrite.map((write) => `${Math.abs(write.by).toFixed(0)} px, ${write.frames ?? "?"} frames, ${write.ms === null ? "?" : write.ms.toFixed(1)} ms`).join("; ") || "none"}); at the last input ${sweep.cameNear} parts had come near, ${sweep.pendingInView} bodies in the viewport pending, worker queue ${sweep.queue}; it landed ${sweep.landed === null ? "never" : `${(sweep.landed - sweep.lastInput).toFixed(0)} ms after it`}, and no body in the viewport was pending ${ms(settledMs)} after its landing; the page's oldest turn ${reachedOldest ? "reached" : "not reached"}`
      );
    } finally {
      await context.close();
    }
  }
  for (const build of ["a", "b"] as const) {
    const mine = results
      .filter((result) => result.build === build)
      .map((result) => result.settledMs);
    console.log(
      `REASONING-TIMING sweep ${SWEEP} build ${build} (${labels[build]}), form ${FORM}: 9th smallest ${ms(ninthOfTen(mine))}, median ${ms(median(mine))}, largest ${mine.some((value) => value === null) ? "none" : ms(Math.max(...(mine as number[])))}, bar ${BAR_MS} ms`
    );
  }
  // REASONING_TIMING_BARS holds build a or b to the wheel sweep's bars it names, or, where it names
  // none, to all three: `sweepformatted`, in every sweep the first frame with nothing inside the
  // viewport pending comes within 2.5 s of its last wheel step's landing; `sweepreach`, every
  // sweep reaches the page's oldest turn; `sweepwrites`, the page writes no scroll inside the
  // reader's scroll in any sweep.
  const held = BARS.build;
  if (SWEEP === "wheel" && held !== null) {
    const mine = results.filter((result) => result.build === held);
    const view = `form ${FORM}, viewport ${VIEWPORT.width}x${VIEWPORT.height}`;
    if (barred("sweepformatted", true)) {
      console.log(
        `REASONING-TIMING bar (sweepformatted): build ${held}, ${view}, formatted ${mine.map((result) => ms(result.settledMs)).join(", ")} after each sweep's last step landed, bar ${BAR_MS} ms`
      );
      for (const result of mine) {
        expect
          .soft(
            result.settledMs ?? Number.POSITIVE_INFINITY,
            `(sweepformatted) build ${held}, sweep ${result.sweep}, formatted after its last step landed`
          )
          .toBeLessThanOrEqual(BAR_MS);
      }
    }
    if (barred("sweepreach", true)) {
      const reached = mine.filter((result) => result.reached).length;
      console.log(
        `REASONING-TIMING bar (sweepreach): build ${held}, ${view}, the page's oldest turn reached in ${reached} of ${mine.length} sweeps, bar every sweep`
      );
      for (const result of mine) {
        expect
          .soft(
            result.reached,
            `(sweepreach) build ${held}, sweep ${result.sweep}, reached the page's oldest turn`
          )
          .toBe(true);
      }
    }
    if (barred("sweepwrites", true)) {
      const inside = mine.reduce((sum, result) => sum + result.writesInside, 0);
      console.log(
        `REASONING-TIMING bar (sweepwrites): build ${held}, ${inside} page writes inside the reader's scroll over ${mine.length} sweeps, bar 0`
      );
      expect
        .soft(inside, `(sweepwrites) build ${held}, page writes inside the reader's scroll`)
        .toBe(0);
    }
  }
});

type PageProbe = {
  marks: { name: string; context: Record<string, unknown>; at: number }[];
  samples: { at: number; painted?: number; pending: number }[];
};

declare global {
  interface Window {
    __pageTiming: PageProbe;
  }
}

/** Installed before the page's own scripts: each timing mark the page sends, and once a frame how
 *  many Markdown bodies in the window's viewport still owe their formatting. */
function installPageProbe(): void {
  const probe: PageProbe = { marks: [], samples: [] };
  window.__pageTiming = probe;
  let rum: { addAction: (name: string, context: Record<string, unknown>) => void } | undefined;
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => rum,
    set(api) {
      const add = api.addAction;
      api.addAction = (name: string, context: Record<string, unknown>) => {
        probe.marks.push({ at: performance.now(), context, name });
        return add(name, context);
      };
      rum = api;
    },
  });
  let last = -1;
  const read = (): void => {
    let pending = 0;
    for (const body of document.querySelectorAll("[data-markdown-pending]")) {
      const box = body.getBoundingClientRect();
      if (box.bottom > 0 && box.top < window.innerHeight && box.height > 0) pending++;
    }
    if (pending !== last) {
      last = pending;
      const sample: { at: number; painted?: number; pending: number } = {
        at: performance.now(),
        pending,
      };
      probe.samples.push(sample);
      const channel = new MessageChannel();
      channel.port1.onmessage = () => {
        sample.painted = performance.now();
      };
      channel.port2.postMessage(null);
    }
    requestAnimationFrame(read);
  };
  requestAnimationFrame(read);
}

/** A body of the replays' prose form, `target` characters or fewer. */
function longComment(index: number): string {
  return reasoning(index, 3_000 + ((index * 977) % 3_001));
}

test("step (8): the issue page and the Inbox with long bodies, two builds interleaved, ten loads each", async ({
  browser,
}, testInfo) => {
  test.skip(FORM !== "pages", "the replays' rows are the other test");
  test.setTimeout(50 * 60_000);
  expect(harnessProcessCount, "the pair runs under DISPATCH_E2E_PROCESSES=2").toBe(2);
  const outDir = process.env.REASONING_TIMING_DIR || testInfo.outputPath("reasoning-timing");
  mkdirSync(outDir, { recursive: true });
  const labels = {
    a: process.env.REASONING_TIMING_LABEL_A || "a",
    b: process.env.REASONING_TIMING_LABEL_B || "b",
  };
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "LONGB", name: "Long bodies" });
  const { key: issueKey } = await createIssue({
    project: "LONGB",
    title: "A conversation of long comments",
  });
  for (let index = 0; index < 100; index++) {
    await createComment(issueKey, { body: longComment(index) }, index % 2 === 0 ? {} : asSession());
  }
  const { key: inboxKey } = await createIssue({
    project: "LONGB",
    title: "Threads the reader wrote in",
  });
  for (let index = 0; index < 50; index++) {
    await seedCommentThread(
      inboxKey,
      `Which way does part ${index + 1} go?`,
      longComment(index + 100)
    );
  }
  console.log(
    `REASONING-TIMING pages: issue ${issueKey} with 100 comments, Inbox issue ${inboxKey} with 50 threads; bodies of 3,000 to 6,000 characters`
  );

  const surfaces = [
    { name: "issue", path: `/issues/${issueKey}/conversation` },
    { name: "inbox", path: "/" },
  ] as const;
  const order = Array.from({ length: LOADS_PER_BUILD }, (_, pair) =>
    pair % 2 === 0 ? (["a", "b"] as const) : (["b", "a"] as const)
  ).flat();
  const rows: {
    surface: string;
    build: "a" | "b";
    markMs: number | null;
    formattedMs: number | null;
  }[] = [];
  for (const surface of surfaces) {
    for (const build of order) {
      const context = await asUser(browser, "alice", {
        colorScheme: "light",
        viewport: { height: 800, width: 1280 },
      });
      await context.addCookies([{ name: processPinCookie, url: baseUrl, value: build }]);
      const page = await context.newPage();
      forwardTrace(page);
      await page.addInitScript(installPageProbe);
      try {
        await page.goto(surface.path);
        const mark = await page
          .waitForFunction(
            () =>
              window.__pageTiming.marks.find((each) => each.name === "dispatch.first-screen") ??
              null,
            undefined,
            { polling: 100, timeout: 60_000 }
          )
          .then((handle) => handle.jsonValue())
          .catch(() => null);
        const formattedMs =
          mark === null
            ? null
            : await page
                .waitForFunction(
                  (since) => {
                    const samples = window.__pageTiming.samples;
                    const last = samples.at(-1);
                    if (
                      last === undefined ||
                      last.pending !== 0 ||
                      performance.now() - last.at < 1_000
                    )
                      return false;
                    let at = samples.length - 1;
                    while (at > 0 && samples[at - 1].pending === 0) at--;
                    const first = samples[at];
                    return Math.max(since, first.painted ?? first.at);
                  },
                  mark.at,
                  { polling: 100, timeout: 30_000 }
                )
                .then((handle) => handle.jsonValue() as Promise<number>)
                .catch(() => null);
        const duration = mark?.context.duration_ms;
        const row = {
          build,
          formattedMs,
          markMs: typeof duration === "number" ? duration : null,
          surface: surface.name,
        };
        rows.push(row);
        console.log(
          `REASONING-TIMING page ${surface.name} load, build ${build} (${labels[build]}): first-screen mark ${ms(row.markMs)}, bodies in the viewport formatted ${ms(row.formattedMs)}`
        );
      } finally {
        await context.close();
      }
    }
  }
  const summary: Record<string, unknown> = {};
  for (const surface of surfaces) {
    for (const build of ["a", "b"] as const) {
      const mine = rows.filter((row) => row.surface === surface.name && row.build === build);
      const marks = mine.map((row) => row.markMs);
      const formattedTimes = mine.map((row) => row.formattedMs);
      summary[`${surface.name}-${build}`] = {
        formatted: ninthOfTen(formattedTimes),
        mark: ninthOfTen(marks),
      };
      console.log(
        `REASONING-TIMING page ${surface.name}, build ${build} (${labels[build]}), ${mine.length} loads: 9th smallest / median: first-screen mark ${ms(ninthOfTen(marks))} / ${ms(median(marks))}, bodies in the viewport formatted ${ms(ninthOfTen(formattedTimes))} / ${ms(median(formattedTimes))}`
      );
      if (build === "a") {
        expect
          .soft(
            ninthOfTen(formattedTimes) ?? Number.POSITIVE_INFINITY,
            `(8) ${surface.name}, build a, 9th smallest of ten`
          )
          .toBeLessThanOrEqual(BAR_MS);
      }
    }
  }
  writeFileSync(
    join(outDir, "timing-pages.json"),
    `${JSON.stringify({ rows, summary }, null, 2)}\n`
  );
});
