/** @stack real
 * The driver of the check c-doc-links: an issue page reads the titles of its document's links
 * together, draws its links before their titles come, refreshes a link when an event or a gap in
 * the feed can have changed it, and reads no healthy reference again only because a tab was shown
 * after 30 s. It runs every step of the check, (1) to (8), against the stack the run starts, in
 * Chromium at 1280 by 800, each step in a fresh browser context of alice's where the check asks
 * for one, over the world `e2e/doc-links-seed.ts` seeds.
 *
 * No test target runs it: `e2e_population` in `BUILD.bazel` names it on demand. `chromium` lists
 * its row only where `DOC_LINKS_MODE` is set, and the row fails unless that names a mode;
 * `e2e/README.md` has the two commands.
 *
 * - `base`, at the commit of `main` the change starts from. It records what each link draws - its
 *   text, its title and its target, every seeded id written as its token - what each open-ask card
 *   of the issue margin draws, what the single read of each of the four records with no text
 *   answers, and every request of every step. It holds the check's negative control: the first
 *   load sends a single read for each of the 150 linked comments, a question-map read for each of
 *   the 40 ask blocks, and two single reads of each of their 40 open asks, the reads the margin's
 *   cards send (each card's thread, and the ask its option's `#id` names), so (1) fails, and the
 *   tab shown again after 35 s reads the Conversation's linked comment, ask and message again, so
 *   (5) fails. A base run that sees either step pass fails, as does a failed scope precondition.
 * - `head`, at the pull request's head, with `DOC_LINKS_BASE` naming the ledger a base run wrote.
 *   Every step must pass, and what each link and each margin card draws must be what the base run
 *   recorded.
 *   Current heads must draw native link destinations. The script verifies legacy head commits
 *   from Git history, and the base ledger records whether it observed native destinations.
 *
 * Every load opens with the review margin open, which the run records for each context, holds to
 * at base, and counts as a failure of the step at head.
 *
 * Every step writes what it saw into the ledger, `doc-links-<mode>.json` in `DOC_LINKS_OUT` and
 * in the row's output directory, beside every request of every context in
 * `doc-links-<mode>-network.jsonl`, before any verdict is asserted, so a run that fails still says
 * what it saw. The steps' screenshots are in the row's output directory (`testInfo.outputPath`),
 * and the row's trace is the one Playwright's configuration records.
 *
 * (1) counts every request of a page's load that reads several records, whatever it reads, and
 * every single read of a family the check names - a comment, an ask, a message, a question map,
 * an issue's row, a document or a block (`e2e/doc-links-network.ts`) -
 * whatever record it names and whichever part of the page sends it: the document's links, the
 * asks its ask blocks' `#id`s name, their question maps, the page's own issue and any
 * other, the margin's open-ask cards' reads among them. It leaves out only the graph read of the
 * link written with a shortened id, which the check names, and a graph read of an address no link
 * writes, of no family the check names; the ledger lists each with the reason. Each request that
 * reads several records but the last of its route must be full against every item any later one
 * reads, the whole record behind the shortened id and the `#id`s' asks and maps among them.
 *
 * Each bounded wait runs from the moment its step's cause happened, never from when the driver got
 * round to looking: (4) from the release of the held reads, (6) from each write's own answer, each
 * record on its own bound, (7) from the network's restoration, the feed's reconnection inside the
 * same 10 s, and (8) from the tab showing. `heldBy` times a reading by when it answers, and a
 * reading that holds only after its deadline does not count. For (4)'s four drawings after the
 * release and (6)'s three edits, the page records its own drawings at frame time, from before the
 * release or the writes. In (4), the first drawing by the same deadline that draws what base drew
 * counts, one already there at the release as drawn then; in (6), the first drawing by the same
 * deadline counts only where each required read was sent by then and each title is drawn in other
 * words, and head holds that drawing to the base's too. Either fails where its last drawing no
 * longer passes. The driver records its reading's time beside the page's. A read's send time is
 * the browser's own request start where Playwright gives one, else the driver's, and every
 * comparison of the page's times with the test process's or the browser's assumes one host wall
 * clock.
 * The only fixed waits are the check's own 35 s, 10 s and 20 s: the cut is restored 20 s after it
 * began, whatever its writes are doing, and a cut whose writes did not end inside it, or whose
 * 3,050 comments (written by `e2e/scale-seed.ts`'s SQL writer, `writeCommentsWithEvents`) left fewer than 3,001 events
 * in the log, fails its precondition rather than pass.
 *
 * The server's time for each request of the two first loads that reads several links is not read
 * in the browser: each is sent under a User-Agent of its own (`tagMultiReads`), so the server's
 * access log line (`dispatch: request`) with that `user_agent` names its `elapsed_ms`,
 * `db_ms`, `db_wait_ms` and `bytes`. The ledger's `browser_network_timing_ms` is the browser's own
 * network timing of the request, not the server's time.
 */

import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import {
  baseUrl,
  createComment,
  createMessage,
  editAsk,
  editComment,
  editMessage,
  userHeaders,
} from "./api";
import { isolatedFocusRecovery } from "./doc-links-focus";
import {
  classify,
  type Entry,
  failRequests,
  holdingTexts,
  holdRequests,
  type Ledger,
  type MultiFullness,
  multiFullness,
  QUERY_CHARS_MAX,
  REFERENCE_TARGETS_MAX,
  type Read,
  type ReadFamily,
  readKeys,
  recordLedger,
  singleRead,
  tagMultiReads,
} from "./doc-links-network";
import {
  type DocLink,
  type DrawingRecorder,
  type Drawn,
  type EditorDrawing,
  expectPostsUnmounted,
  type MarginCard,
  marginState,
  normalizerOf,
  openConversation,
  openDocument,
  POST_KINDS,
  type Pointer,
  type PostKind,
  readDocLinks,
  readMarginCards,
  readPointers,
  readPostLinks,
  recordDrawings,
  same,
  setHidden,
  unknownIds,
} from "./doc-links-page";
import {
  type DocLinksWorld,
  eventHead,
  eventsAfter,
  LIVE_REPLAY_MAX,
  NOISE_POSTS,
  type SeededPage,
  seedDocLinks,
  writeNoise,
} from "./doc-links-seed";
import { referenceAgent } from "./reference-surfaces";
import { awaitBlockIndexCursor } from "./scale-seed";
import { type Browser, type BrowserContext, expect, type Page, type TestInfo, test } from "./test";
import { LOAD_QUIET_MS } from "./traffic";
import { asUser } from "./users";

const SCHEMA = "c-doc-links/5";
const NEGATIVE_CONTROLS = ["s1", "s5"] as const;
const MODES = ["base", "head"] as const;
type Mode = (typeof MODES)[number];
const REQUESTED = process.env.DOC_LINKS_MODE ?? "";

const VIEWPORT = { height: 800, width: 1280 };
const MOST_READS = 7;
const HIDDEN_MS = 35_000;
const SHOWN_MS = 10_000;
const CUT_MS = 20_000;
const TITLE_MS = 5_000;
const FEED_RETURN_MS = 10_000;
const RECOVERY_MS = 15_000;
const FEED_WAIT_MS = 60_000;
const BASE_EDIT_MS = 30_000;
const DRAW_MS = 60_000;
const POLL_MS = 100;
const POLL_SLACK_MS = 30_000;

const SERVER_TIME =
  "Not measured in the browser. Each request of the two first loads that reads several links " +
  "was sent under the User-Agent its `user_agent` names; the server's access log line " +
  "(dispatch: request) with that user_agent holds its elapsed_ms, db_ms, db_wait_ms and " +
  "bytes. browser_network_timing_ms is the browser's resource timing of the request.";

const COUNTED_FAMILIES: Partial<Record<ReadFamily, true>> = {
  ask: true,
  block: true,
  comment: true,
  document: true,
  message: true,
  "question-map": true,
  summary: true,
};

const POST_FAMILIES: Partial<Record<ReadFamily, true>> = {
  ask: true,
  comment: true,
  message: true,
};

interface Verdict {
  pass: boolean;
  failures: string[];
}

interface Drawings {
  document: unknown[];
  pointers: Record<string, unknown[]>;
  conversation: Record<string, unknown[]>;
  margin: Record<string, MarginCard>;
  held: unknown[];
  held_margin: Record<string, MarginCard>;
  failing: Record<string, unknown[]>;
  failing_answered: string[];
  edited: Record<string, unknown>;
}

interface Written {
  schema: string;
  mode: Mode;
  commit: string | null;
  base_ledger: string | null;
  started_at: string;
  finished_at: string | null;
  error: string | null;
  native_destinations_required: boolean;
  bounds: Record<string, number>;
  server_time: string;
  seed: Record<string, unknown> | null;
  steps: Record<string, unknown>;
  drawings: Drawings;
  verdicts: Record<string, Verdict>;
  negative_controls: Record<string, Verdict>;
}

interface Inputs {
  readonly mode: Mode;
  readonly out: string;
  readonly base: Written | null;
  readonly basePath: string | null;
}

interface Load {
  readonly ask_map_sources: number;
  readonly by_family: Record<string, number>;
  readonly counted_reads_by_scope: Record<string, number>;
  readonly excluded_reads: readonly unknown[];
  readonly fullness: readonly MultiFullness[];
  readonly issue: string;
  readonly links: number;
  readonly load_ms: number;
  readonly multi: readonly Record<string, unknown>[];
  readonly open_ask_single_reads: number;
  readonly open_asks_read_singly_twice: number;
  readonly reference_reads: number;
  readonly requests: readonly unknown[];
  readonly single_comment_targets: number;
  readonly uncovered: readonly unknown[];
}

interface LoadReading {
  readonly failures: string[];
  readonly json: Load;
  readonly mapKeys: ReadonlySet<string>;
  readonly openAskReads: Readonly<Record<string, number>>;
  readonly singleKeys: ReadonlySet<string>;
}

interface Run {
  readonly mode: Mode;
  readonly browser: Browser;
  readonly testInfo: TestInfo;
  readonly world: DocLinksWorld;
  readonly written: Written;
  readonly network: string[];
  readonly expected: Drawings;
  readonly normalize: (value: unknown) => unknown;
  readonly firstScope: ReadonlySet<string>;
  readonly references: ReadonlySet<string>;
  readonly loads: Record<string, Load>;
  readonly loadFailures: string[];
  readonly marginStates: Record<string, "absent" | "open" | "shut">;
}

interface Opened {
  readonly name: string;
  readonly agent: string;
  readonly context: BrowserContext;
  readonly page: Page;
  readonly ledger: Ledger;
}

interface Observed {
  readonly drawing: unknown;
  readonly titles: readonly (string | null)[];
}

interface Tracked {
  readonly name: string;
  readonly startedAt: number;
  readonly confirmedAt: number;
  readonly keys: readonly string[];
  readonly before: Observed | null;
  readonly now: (() => Promise<Observed>) | null;
  readonly drawn?: (snapshot: EditorDrawing) => Observed;
}

interface TrackedResult {
  readonly held_ms: number | null;
  readonly within_bound: boolean;
  readonly titles_before: readonly (string | null)[] | null;
  readonly titles_now: readonly (string | null)[] | null;
  readonly drawn: unknown;
  readonly reads_since_write: number;
}

function runInputs(): Inputs {
  const mode = MODES.find((one) => one === REQUESTED);
  if (mode === undefined) {
    throw new Error(`DOC_LINKS_MODE is ${JSON.stringify(REQUESTED)}, and it is base or head`);
  }
  const out = process.env.DOC_LINKS_OUT ?? "";
  if (!isAbsolute(out)) {
    throw new Error("DOC_LINKS_OUT names no absolute directory to write the ledger in");
  }
  mkdirSync(out, { recursive: true });
  if (mode === "base") return { base: null, basePath: null, mode, out };
  const basePath = process.env.DOC_LINKS_BASE ?? "";
  if (basePath === "") {
    throw new Error("DOC_LINKS_MODE=head is held to a base run: set DOC_LINKS_BASE to its ledger");
  }
  const base: Written = JSON.parse(readFileSync(basePath, "utf8"));
  if (
    base.schema !== SCHEMA ||
    base.mode !== "base" ||
    base.error !== null ||
    typeof base.native_destinations_required !== "boolean"
  ) {
    throw new Error(
      `${basePath} is no finished base ledger of ${SCHEMA}: schema ${base.schema}, mode ` +
        `${base.mode}, error ${base.error}`
    );
  }
  const controls: Partial<Record<string, Verdict>> = base.negative_controls ?? {};
  const unobserved = [
    ...NEGATIVE_CONTROLS.flatMap((step) => {
      const control = controls[step];
      if (control === undefined) return [`the negative control of ${step} is missing`];
      if (control.pass === true) return [];
      const failures = (control.failures ?? []).join("; ");
      return [`the negative control of ${step} did not observe its failure (${failures})`];
    }),
    ...Object.keys(controls)
      .filter((step) => !NEGATIVE_CONTROLS.some((one) => one === step))
      .map((step) => `it holds a negative control of ${step}, which the check names none of`),
  ];
  if (unobserved.length > 0) {
    const why = unobserved.join("; ");
    throw new Error(`${basePath} is no base ledger a head can be held to: ${why}`);
  }
  return { base, basePath, mode, out };
}

function writeLedger(
  inputs: Inputs,
  testInfo: TestInfo,
  written: Written,
  network: readonly string[]
): void {
  const json = `${JSON.stringify(written, null, 2)}\n`;
  const lines = network.map((line) => `${line}\n`).join("");
  for (const directory of [inputs.out, testInfo.outputPath()]) {
    mkdirSync(directory, { recursive: true });
    writeFileSync(join(directory, `doc-links-${inputs.mode}.json`), json);
    writeFileSync(join(directory, `doc-links-${inputs.mode}-network.jsonl`), lines);
  }
}

function verdict(run: Run, step: string, failures: readonly string[]): void {
  run.written.verdicts[step] = { failures: [...failures], pass: failures.length === 0 };
}

function scoped(run: Run, failures: string[], holds: boolean, fact: string): void {
  if (run.mode === "base") {
    expect(holds, fact).toBe(true);
    return;
  }
  if (!holds) failures.push(`the reading rests on a fact that does not hold: ${fact}`);
}

function tally(values: readonly string[]): Record<string, number> {
  const counts: Record<string, number> = {};
  for (const value of values) counts[value] = (counts[value] ?? 0) + 1;
  return counts;
}

function canonical(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonical);
  if (typeof value !== "object" || value === null) return value;
  return Object.fromEntries(
    Object.entries(value)
      .sort(([left], [right]) => left.localeCompare(right))
      .map(([key, one]) => [key, canonical(one)])
  );
}

function parsed(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

function rowsOf(page: unknown): readonly Record<string, unknown>[] {
  const items = typeof page === "object" && page !== null ? Reflect.get(page, "items") : undefined;
  return Array.isArray(items) ? items : [];
}

function differences(now: readonly unknown[], want: readonly unknown[]): unknown[] {
  const found: unknown[] = [];
  for (let index = 0; index < Math.max(now.length, want.length) && found.length < 12; index += 1) {
    if (same(now[index], want[index])) continue;
    found.push({ index, now: now[index] ?? null, want: want[index] ?? null });
  }
  return found;
}

async function heldBy(deadline: number, holds: () => Promise<boolean>): Promise<number | null> {
  const first: { at: number | null } = { at: null };
  await expect
    .poll(
      async () => {
        if (first.at === null && Date.now() <= deadline && (await holds())) {
          const at = Date.now();
          if (at <= deadline) first.at = at;
        }
        return first.at !== null || Date.now() > deadline;
      },
      {
        intervals: [POLL_MS],
        message: "a bounded wait read past its deadline",
        timeout: Math.max(0, deadline - Date.now()) + POLL_SLACK_MS,
      }
    )
    .toBe(true);
  return first.at;
}

async function heldEach(
  deadline: number,
  readings: Readonly<Record<string, () => Promise<boolean>>>
): Promise<Record<string, number | null>> {
  const at: Record<string, number | null> = {};
  for (const name of Object.keys(readings)) at[name] = null;
  await heldBy(deadline, async () => {
    for (const [name, holds] of Object.entries(readings)) {
      if (at[name] !== null || !(await holds())) continue;
      const now = Date.now();
      if (now <= deadline) at[name] = now;
    }
    return Object.values(at).every((one) => one !== null);
  });
  return at;
}

function brief(run: Run, entry: Entry): unknown {
  return run.normalize({
    outcome: entry.outcome,
    path: entry.path,
    reads: entry.reads.map((read) => `${read.family} ${read.key}`),
    sent_ms: entry.sentAt,
    seq: entry.seq,
    status: entry.status,
  });
}

function entryLine(entry: Entry): Record<string, unknown> {
  const multi = entry.multi;
  return {
    body_bytes: entry.bodyBytes,
    body_sha256: entry.bodySha256,
    browser_network_timing_ms: entry.browserTiming,
    browser_sent_at: entry.browserSentAt,
    context: entry.context,
    ended_at: entry.endedAt,
    failure: entry.failure,
    headers: entry.headers,
    items: entry.items?.map((item) => ({ read: item.read, status: item.status })) ?? null,
    method: entry.method,
    multi: multi && { items: multi.items.length, param: multi.param, query: multi.queryChars },
    outcome: entry.outcome,
    path: entry.path,
    reads: entry.reads.map((read) => `${read.family} ${read.key}`),
    sent_at: entry.sentAt,
    seq: entry.seq,
    status: entry.status,
    user_agent: entry.userAgent,
    wire_body_bytes: entry.wireBodyBytes,
    wire_header_bytes: entry.wireHeaderBytes,
  };
}

async function open(run: Run, name: string): Promise<Opened> {
  const agent = `doc-links/${run.mode}/${name}`;
  const context = await asUser(run.browser, "alice", { userAgent: agent, viewport: VIEWPORT });
  const page = await context.newPage();
  const ledger = recordLedger(page, name, run.world.short.written);
  return { agent, context, ledger, name, page };
}

async function close(run: Run, opened: Opened): Promise<void> {
  await opened.ledger.finished();
  for (const entry of opened.ledger.entries) run.network.push(JSON.stringify(entryLine(entry)));
  await opened.context.close();
}

async function shot(run: Run, opened: Opened, what: string): Promise<void> {
  await opened.page.screenshot({ path: run.testInfo.outputPath(`${opened.name}-${what}.png`) });
}

async function settle(opened: Opened, what: string, read: () => Promise<unknown>): Promise<void> {
  let last = "";
  await expect
    .poll(
      async () => {
        if (!opened.ledger.traffic.quietFor(LOAD_QUIET_MS)) {
          last = "";
          return false;
        }
        const now = JSON.stringify(await read());
        const settled = now === last;
        last = now;
        return settled;
      },
      { intervals: [500], message: `${what} never settled`, timeout: 120_000 }
    )
    .toBe(true);
}

async function liveFrame(opened: Opened, from: number, type: string, what: string): Promise<void> {
  await expect
    .poll(() => opened.ledger.frames.slice(from).map((frame) => frame.type), {
      message: `${opened.name}: ${what}`,
      timeout: FEED_WAIT_MS,
    })
    .toContain(type);
}

function hrefMatches(
  run: Run,
  actual: string | null,
  expected: string | null | undefined,
  legacy: string | null
): boolean {
  return (
    expected != null &&
    (actual === expected || (!run.written.native_destinations_required && actual === legacy))
  );
}

function comparableHref(
  run: Run,
  actual: string | null,
  expected: string | null | undefined,
  legacy: string | null
) {
  return hrefMatches(run, actual, expected, legacy) ? legacy : { actual, expected };
}

function documentDrawing(run: Run, link: DocLink | undefined, index: number): unknown {
  const seed = run.world.first.links[index];
  if (link === undefined || seed === undefined) return run.normalize(link);
  const { anchor, title, written } = link;
  const href = comparableHref(run, anchor.href, seed.destination, "");
  return run.normalize({ anchor: { ...anchor, href }, title, written });
}

async function documentDrawn(run: Run, page: Page): Promise<unknown[]> {
  const links = await readDocLinks(page);
  return links.map((link, index) => documentDrawing(run, link, index));
}

function observedLink(run: Run, links: readonly DocLink[], index: number): Observed {
  const link = links[index];
  return { drawing: documentDrawing(run, link, index), titles: [link?.title?.text ?? null] };
}

async function linkObserved(run: Run, page: Page, index: number): Promise<Observed> {
  return observedLink(run, await readDocLinks(page), index);
}

function observedPointer(run: Run, reading: readonly Pointer[], block: string): Observed {
  const pointers = pointersByBlock(run, reading)[block] ?? [];
  return {
    drawing: pointerDrawings(run, pointers),
    titles: pointers.map((one) => one.text),
  };
}

async function pointerObserved(run: Run, page: Page, block: string): Promise<Observed> {
  return observedPointer(run, await readPointers(page), block);
}

function titlesChanged(before: Observed, now: Observed): boolean {
  return (
    now.titles.length > 0 &&
    now.titles.length === before.titles.length &&
    now.titles.every((title, index) => {
      const previous = before.titles[index];
      return (
        previous !== null &&
        previous !== undefined &&
        previous !== "" &&
        title !== null &&
        title !== "" &&
        title !== previous
      );
    })
  );
}

function citedRecords(run: Run): { readonly id: string; readonly key: string }[] {
  const { deleted, linked } = run.world;
  return [
    { id: linked.comment, key: readKeys.comment(linked.comment) },
    { id: linked.ask, key: readKeys.ask(linked.ask) },
    { id: linked.message, key: readKeys.message(linked.message) },
    { id: deleted.comment.id, key: readKeys.comment(deleted.comment.id) },
  ];
}

async function postLinks(run: Run, page: Page): Promise<Record<PostKind, Drawn[]>> {
  const cited = citedRecords(run);
  const links: Record<PostKind, Drawn[]> = { ask: [], comment: [], message: [] };
  for (const kind of POST_KINDS) {
    const drawn = await readPostLinks(page, kind, run.world.first.posts[kind]);
    links[kind] = drawn.filter((one) => cited.some(({ id }) => one.target?.includes(id) === true));
  }
  return links;
}

function normalizedLists(
  run: Run,
  lists: Readonly<Record<string, readonly unknown[]>>
): Record<string, unknown[]> {
  const written: Record<string, unknown[]> = {};
  for (const [key, list] of Object.entries(lists)) {
    written[key] = list.map((one) => run.normalize(one));
  }
  return written;
}

function pointersByBlock(run: Run, pointers: readonly Pointer[]): Record<string, Pointer[]> {
  const blocks: Record<string, Pointer[]> = {};
  for (const [block, ask] of Object.entries(run.world.first.blockAsks)) {
    blocks[block] = pointers.filter((pointer) => pointer.target?.includes(ask) === true);
  }
  return blocks;
}

function pointerDestination(
  pointer: Pointer,
  pointers: readonly Pointer[]
): string | null | undefined {
  return pointers.find((one) => one.kind === "link" && one.target === pointer.target)?.href;
}

function pointerDrawings(run: Run, pointers: readonly Pointer[]): unknown[] {
  return pointers.map((pointer) => {
    if (pointer.kind === "link") return run.normalize(pointer);
    const href = comparableHref(run, pointer.href, pointerDestination(pointer, pointers), null);
    return run.normalize({ ...pointer, href });
  });
}

function blockDrawings(
  run: Run,
  blocks: Readonly<Record<string, readonly Pointer[]>>
): Record<string, unknown[]> {
  return Object.fromEntries(
    Object.entries(blocks).map(([block, pointers]) => [block, pointerDrawings(run, pointers)])
  );
}

function linkIndex(run: Run, key: string): number {
  const index = run.world.first.links.findIndex((link) => link.key === key);
  if (index === -1) throw new Error(`the first document links nothing that reads ${key}`);
  return index;
}

async function marginOpen(run: Run, opened: Opened): Promise<string[]> {
  let state: "absent" | "open" | "shut";
  try {
    state = await marginState(opened.page);
  } catch {
    state = "absent";
  }
  run.marginStates[opened.name] = state;
  const failures: string[] = [];
  const fact = `the review margin is open as ${opened.name} loads (it is ${state})`;
  scoped(run, failures, state === "open", fact);
  return failures;
}

function openAsks(run: Run): string[] {
  return [...Object.values(run.world.first.blockAsks), run.world.first.posts.ask];
}

async function marginDrawn(run: Run, page: Page): Promise<Record<string, MarginCard>> {
  const cards = await readMarginCards(page);
  return run.normalize(cards) as Record<string, MarginCard>;
}

function marginUnlike(
  now: Readonly<Record<string, MarginCard>>,
  want: Readonly<Record<string, MarginCard>>,
  part: (card: MarginCard) => unknown = (card) => card
): unknown[] {
  const found: unknown[] = [];
  for (const card of new Set([...Object.keys(want), ...Object.keys(now)])) {
    if (found.length >= 12) break;
    const drawn = now[card];
    const wanted = want[card];
    if (drawn !== undefined && wanted !== undefined && same(part(drawn), part(wanted))) continue;
    found.push({
      card,
      now: drawn === undefined ? null : part(drawn),
      want: wanted === undefined ? null : part(wanted),
    });
  }
  return found;
}

function threadOf(card: MarginCard): unknown {
  return card.thread;
}

function repliesDrawn(run: Run, cards: Readonly<Record<string, MarginCard>>): boolean {
  const thread = cards[String(run.normalize(run.world.replied.ask))]?.thread ?? [];
  return run.world.replied.texts.every((text) => thread.some((reply) => reply.includes(text)));
}

function heldMarginProblems(
  now: Readonly<Record<string, MarginCard>>,
  want: Readonly<Record<string, MarginCard>>
): string[] {
  const problems: string[] = [];
  const drawn = Object.keys(now).sort();
  const wanted = Object.keys(want).sort();
  if (!same(drawn, wanted)) {
    problems.push(`the margin draws ${drawn.length} cards, not the ${wanted.length} base drew`);
  }
  for (const [card, base] of Object.entries(want)) {
    const one = now[card];
    if (one === undefined) continue;
    if (one.question === "") problems.push(`the card of ${card} draws no question`);
    if (one.options.length !== base.options.length) {
      const count = `${one.options.length} options, not ${base.options.length}`;
      problems.push(`the card of ${card} draws ${count}`);
    }
  }
  return problems;
}

function releasedHolds(run: Run) {
  return {
    document: ({ links }: Pick<EditorDrawing, "links">) =>
      same(
        links.map((link, index) => documentDrawing(run, link, index)),
        run.expected.document
      ),
    pointers: ({ pointers }: Pick<EditorDrawing, "pointers">) =>
      same(blockDrawings(run, pointersByBlock(run, pointers)), run.expected.pointers),
    margin: ({ margin }: Pick<EditorDrawing, "margin">) => {
      const now = run.normalize(margin ?? {}) as Record<string, MarginCard>;
      const threads = marginUnlike(now, run.expected.margin, threadOf);
      return threads.length === 0 && repliesDrawn(run, now);
    },
    marginOptions: ({ margin }: Pick<EditorDrawing, "margin">) => {
      const now = run.normalize(margin ?? {}) as Record<string, MarginCard>;
      return marginUnlike(now, run.expected.margin, (card) => card.optionTitles).length === 0;
    },
  };
}

async function timed(write: () => Promise<unknown>) {
  const startedAt = Date.now();
  await write();
  return { confirmedAt: Date.now(), startedAt };
}

function readsSince(opened: Opened, record: Tracked, key: string, at = Infinity): Entry[] {
  return opened.ledger.entries.filter((entry) => {
    const sentAt =
      Number.isFinite(at) && entry.browserSentAt !== null ? entry.browserSentAt : entry.sentAt;
    return sentAt >= record.startedAt && sentAt <= at && entry.reads.some((one) => one.key === key);
  });
}

function drawnAnew(run: Run, record: Tracked, observed: Observed | null): boolean {
  if (record.now === null || record.before === null) return true;
  if (observed === null || !titlesChanged(record.before, observed)) return false;
  return run.mode === "base" || same(observed.drawing, run.expected.edited[record.name]);
}

async function readHold(run: Run, opened: Opened, bound: number, record: Tracked) {
  const deadline = record.confirmedAt + bound;
  const first: { at: number | null } = { at: null };
  const readAgain = () => record.keys.every((key) => readsSince(opened, record, key).length > 0);
  const drawingHolds = async () => {
    const observed = record.now === null ? null : await record.now();
    const holds = drawnAnew(run, record, observed);
    if (holds && first.at === null && readAgain()) first.at = Date.now();
    return holds;
  };
  const heldAt = await heldBy(deadline, async () => readAgain() && (await drawingHolds()));
  if (record.drawn !== undefined && first.at === null) {
    const stopAt = deadline + POLL_SLACK_MS;
    const stop = new AbortController();
    try {
      const polled = (async () => {
        while (!stop.signal.aborted && Date.now() < stopAt) {
          await drawingHolds();
          if (first.at !== null) return;
          await sleep(Math.min(POLL_MS, Math.max(0, stopAt - Date.now())));
        }
      })();
      const ended = sleep(Math.max(0, stopAt - Date.now()), undefined, { signal: stop.signal });
      await Promise.race([polled, ended]);
    } finally {
      stop.abort();
    }
  }
  return { heldAt, readAt: first.at };
}

async function trackOne(
  run: Run,
  opened: Opened,
  bound: number,
  record: Tracked,
  timing?: {
    readonly heldAt: number | null;
    readonly readAt: number | null;
    readonly history: readonly EditorDrawing[];
  }
) {
  const failures: string[] = [];
  const { before, drawn, now } = record;
  const want = run.mode === "head" && now !== null ? run.expected.edited[record.name] : undefined;
  if (run.mode === "head" && now !== null && want === undefined) {
    failures.push(`${record.name}: the base ledger holds no drawing of the edit`);
  }
  const reading = timing ?? (await readHold(run, opened, bound, record));
  let heldAt = reading.heldAt;
  if (drawn !== undefined) {
    if (timing === undefined) throw new Error("a page-timed edit has no drawing history");
    heldAt =
      timing.history.find(
        (snapshot) =>
          snapshot.at <= record.confirmedAt + bound &&
          record.keys.every((key) => readsSince(opened, record, key, snapshot.at).length > 0) &&
          drawnAnew(run, record, drawn(snapshot))
      )?.at ?? null;
    const last = timing.history.at(-1);
    if (heldAt !== null && (last === undefined || !drawnAnew(run, record, drawn(last)))) {
      failures.push(`${record.name}: drew the edit and then drew the earlier title`);
    }
  }
  if (run.mode === "base" && now !== null && before !== null) {
    const changedAt = await heldBy(record.confirmedAt + BASE_EDIT_MS, async () =>
      titlesChanged(before, await now())
    );
    const drew = `${record.name}: base draws each title anew within ${BASE_EDIT_MS} ms`;
    scoped(run, failures, changedAt !== null, drew);
    run.written.drawings.edited[record.name] = (await now()).drawing;
  }
  const heldMs = heldAt === null ? null : heldAt - record.confirmedAt;
  if (heldMs === null) {
    failures.push(
      `${record.name}: not read again with each title drawn anew within ${bound} ms of its ` +
        "write's answer"
    );
  }
  const last = now === null ? null : await now();
  const result: TrackedResult = {
    drawn: last?.drawing ?? null,
    held_ms: heldMs,
    reads_since_write: record.keys.flatMap((key) => readsSince(opened, record, key)).length,
    titles_before: before?.titles ?? null,
    titles_now: last?.titles ?? null,
    within_bound: heldMs !== null,
  };
  return { failures, readAt: reading.readAt, result };
}

async function afterWrite(
  run: Run,
  opened: Opened,
  write: () => Promise<unknown>,
  record: Omit<Tracked, "confirmedAt" | "startedAt">
) {
  const times = await timed(write);
  const tracked = await trackOne(run, opened, TITLE_MS, { ...record, ...times });
  return {
    ...tracked,
    name: record.name,
    result: {
      ...tracked.result,
      read_ms: tracked.readAt === null ? null : tracked.readAt - times.confirmedAt,
      timed_by: "reading" as const,
    },
    times,
  };
}

async function waitAfterWrite(
  run: Run,
  opened: Opened,
  write: () => Promise<unknown>,
  record: Omit<Tracked, "confirmedAt" | "startedAt">
) {
  const times = await timed(write);
  const tracked = { ...record, ...times };
  return { ...(await readHold(run, opened, TITLE_MS, tracked)), record: tracked, times };
}

function excludedWhy(read: Read): string {
  if (read.family === "prefix-graph") return "the graph read of the shortened id";
  if (read.family === "graph") return "a graph read of an address no link of the page writes";
  return `a ${read.family} read, of no family the check names`;
}

function scopeOf(read: Read, links: ReadonlySet<string>, scope: ReadonlySet<string>): string {
  if (read.family === "question-map") return "question map";
  if (links.has(read.key)) return "link";
  if (scope.has(read.key)) return "ask named by #id";
  return "other record";
}

function loadOf(
  run: Run,
  page: SeededPage,
  entries: readonly Entry[],
  startedAt: number,
  scope: ReadonlySet<string>,
  openAskKeys: ReadonlySet<string>
): LoadReading {
  const links = new Set(page.links.map((link) => link.key));
  const addresses = new Set(page.links.map((link) => link.written));
  const counts = (read: Read) => {
    if (read.family === "graph") return addresses.has(read.key.slice("graph:".length));
    return COUNTED_FAMILIES[read.family] === true;
  };
  const gets = entries.filter((entry) => entry.method === "GET" && entry.reads.length > 0);
  const counted = gets.filter((entry) => entry.multi !== null || entry.reads.some(counts));
  const excluded = gets.filter((entry) => entry.multi === null && !entry.reads.some(counts));
  const multi = counted.filter((entry) => entry.multi !== null);
  const fullness = multiFullness(multi);
  const read = new Set(counted.flatMap((entry) => entry.reads.map((one) => one.key)));
  const uncovered = page.links.filter((link) => !read.has(link.key));
  const failures: string[] = [];
  if (counted.length > MOST_READS) {
    failures.push(`${page.issue}: ${counted.length} reference reads, more than ${MOST_READS}`);
  }
  for (const entry of multi) {
    if (entry.outcome === "ok") continue;
    const answered = entry.status ?? entry.failure ?? entry.outcome;
    failures.push(`${page.issue}: request ${entry.seq}, which reads several records, ${answered}`);
  }
  for (const one of fullness) {
    if (!one.withinBounds) {
      failures.push(
        `${page.issue}: request ${one.seq} (${one.kind}) passes a bound: ${one.items} links in ` +
          `${one.queryChars} characters`
      );
    }
    if (one.full === false) {
      failures.push(
        `${page.issue}: request ${one.seq} (${one.kind}) is not full: ${one.items} items in ` +
          `${one.queryChars} characters, and a later item of ${one.shortestLaterChars} fits`
      );
    }
  }
  if (uncovered.length > 0) {
    const first = String(run.normalize(uncovered[0]?.written ?? ""));
    failures.push(`${page.issue}: ${uncovered.length} links read by no counted read: ${first}`);
  }
  const singles = counted.filter((entry) => entry.multi === null);
  const singleReads = singles.flatMap((entry) => entry.reads);
  const countedReads = counted.flatMap((entry) =>
    entry.multi === null ? entry.reads.filter(counts) : entry.reads
  );
  const comments = singleReads.filter((one) => one.family === "comment");
  const askMaps = countedReads.filter((one) => one.key.startsWith("map:ask:"));
  const openAskReads = tally(
    singleReads
      .filter((one) => one.family === "ask" && openAskKeys.has(one.key))
      .map((one) => one.key)
  );
  const openAskCounts = Object.values(openAskReads);
  return {
    failures,
    json: {
      ask_map_sources: new Set(askMaps.map((one) => one.key)).size,
      by_family: tally(
        counted.map((entry) => (entry.multi === null ? (entry.reads[0]?.family ?? "") : "multi"))
      ),
      counted_reads_by_scope: tally(countedReads.map((one) => scopeOf(one, links, scope))),
      excluded_reads: excluded.map((entry) => ({
        request: brief(run, entry),
        why: entry.reads.map((one) => excludedWhy(one)),
      })),
      fullness,
      issue: page.issue,
      links: page.links.length,
      load_ms: Date.now() - startedAt,
      multi: multi.map((entry) => ({
        body_bytes: entry.bodyBytes,
        browser_network_timing_ms: entry.browserTiming,
        families: tally(entry.reads.map((one) => one.family)),
        headers: entry.headers,
        item_statuses: tally((entry.items ?? []).map((item) => String(item.status))),
        items: entry.multi?.items.length ?? 0,
        outcome: entry.outcome,
        query_chars: entry.multi?.queryChars ?? 0,
        seq: entry.seq,
        status: entry.status,
        user_agent: entry.userAgent,
        wire_body_bytes: entry.wireBodyBytes,
        wire_header_bytes: entry.wireHeaderBytes,
      })),
      open_ask_single_reads: openAskCounts.reduce((sum, count) => sum + count, 0),
      open_asks_read_singly_twice: openAskCounts.filter((count) => count >= 2).length,
      reference_reads: counted.length,
      requests: counted.map((entry) => brief(run, entry)),
      single_comment_targets: new Set(comments.map((one) => one.key)).size,
      uncovered: uncovered.map((link) => run.normalize(link.written)),
    },
    mapKeys: new Set(askMaps.map((one) => one.key)),
    openAskReads,
    singleKeys: new Set(singleReads.map((one) => one.key)),
  };
}

async function singleAnswers(run: Run) {
  const { world } = run;
  const headers = await userHeaders("alice");
  const answers: { body: unknown; path: string; status: number }[] = [];
  const paths = [world.deleted.comment.read, world.deleted.message.read];
  paths.push(world.missing.askRead, world.missing.issueRead);
  for (const path of paths) {
    const response = await fetch(new URL(path, baseUrl), { headers });
    answers.push({ body: parsed(await response.text()), path, status: response.status });
  }
  return answers;
}

function pageAnswer(run: Run, ledger: Ledger, key: string) {
  for (const entry of ledger.entries) {
    if (entry.multi === null && entry.reads[0]?.key === key && entry.status !== null) {
      const body = parsed(ledger.bodies.get(entry.seq) ?? "");
      return { body, status: entry.status, via: `single request ${entry.seq}` };
    }
    if (entry.multi?.param === "key" && entry.reads.some((one) => one.key === key)) {
      const rows = rowsOf(parsed(ledger.bodies.get(entry.seq) ?? ""));
      const items = rows.filter((row) => readKeys.summary(String(row.key)) === key);
      const body = { items, limit: 1, offset: 0, total: items.length };
      return { body, status: entry.status, via: `request ${entry.seq}, which reads several` };
    }
    for (const item of entry.items ?? []) {
      if (item.read === null || singleRead(item.read, run.world.short.written)?.key !== key) {
        continue;
      }
      const body = typeof item.body === "string" ? parsed(item.body) : item.body;
      return { body, status: item.status, via: `request ${entry.seq}, which reads several` };
    }
  }
  return null;
}

async function noTextLinks(run: Run, opened: Opened): Promise<void> {
  const { world } = run;
  await opened.ledger.finished();
  const singles = await singleAnswers(run);
  const deletedTexts = [world.deleted.comment.text, world.deleted.message.text];
  const holding = holdingTexts(opened.ledger, deletedTexts);
  const failures: string[] = [];
  if (holding.responses.length > 0 || holding.frames > 0) {
    failures.push(
      `the deleted posts' words reached the page in requests ${holding.responses.join(" ")} ` +
        `and ${holding.frames} live frames`
    );
  }
  const answers = singles.map((single) => {
    const key = singleRead(single.path, world.short.written)?.key ?? "";
    const answered = pageAnswer(run, opened.ledger, key);
    const matches =
      answered !== null &&
      answered.status === single.status &&
      same(canonical(answered.body), canonical(single.body));
    if (!matches) {
      const path = String(run.normalize(single.path));
      failures.push(`the page's answer for ${path} is not what its single read answers`);
    }
    return {
      matches_single: matches,
      page: answered === null ? null : run.normalize(answered),
      path: run.normalize(single.path),
    };
  });
  const noText = world.first.links.flatMap((link, index) => (link.readable ? [] : [index]));
  for (const index of noText) {
    const now = run.written.drawings.document[index];
    if (!same(now, run.expected.document[index])) {
      failures.push(`link ${index} draws ${JSON.stringify(now)}, not what base drew`);
    }
  }
  run.written.steps.s2 = {
    deleted_text_in: holding,
    links: noText.map((index) => ({ index, now: run.written.drawings.document[index] })),
    page_answers: answers,
    singles: singles.map((single) => ({
      body: run.normalize(single.body),
      holds_deleted_text: deletedTexts.some((text) => JSON.stringify(single.body).includes(text)),
      path: run.normalize(single.path),
      status: single.status,
    })),
  };
  verdict(run, "2", failures);
}

async function firstLoad(run: Run): Promise<void> {
  const { world } = run;
  const a = await open(run, "load-first");
  try {
    await tagMultiReads(a.page, a.ledger, a.agent, world.short.written);
    const startedAt = Date.now();
    await test.step("(1) the first document view loads", async () => {
      await openDocument(a.page, world.first.issue, world.first.links.length);
      run.loadFailures.push(...(await marginOpen(run, a)));
      await expectPostsUnmounted(a.page, world.first.posts);
      await settle(a, "the first document view's load", async () => [
        await readDocLinks(a.page),
        await readPointers(a.page),
        await readMarginCards(a.page),
      ]);
      await expectPostsUnmounted(a.page, world.first.posts);
    });
    await a.ledger.finished();
    const askScope = new Set(Object.values(world.first.blockAsks).map((id) => readKeys.ask(id)));
    const openAskKeys = new Set(openAsks(run).map((id) => readKeys.ask(id)));
    const entries = [...a.ledger.entries];
    const load = loadOf(run, world.first, entries, startedAt, askScope, openAskKeys);
    run.loads.first = load.json;
    run.loadFailures.push(...load.failures);
    if (run.mode === "base") {
      const missedComments = world.comments.filter(
        (id) => !load.singleKeys.has(readKeys.comment(id))
      );
      const missedMaps = Object.values(world.first.blockAsks).filter(
        (id) => !load.mapKeys.has(readKeys.map("ask", id))
      );
      const readOnce = [...askScope].filter((key) => (load.openAskReads[key] ?? 0) < 2);
      const control: string[] = [];
      if (missedComments.length > 0) {
        control.push(`${missedComments.length} linked comments had no single read of their own`);
      }
      if (missedMaps.length > 0) {
        control.push(`${missedMaps.length} ask blocks had no question-map read of their own`);
      }
      if (readOnce.length > 0) {
        control.push(
          `${readOnce.length} of the 40 open asks of the ask blocks had fewer than two single ` +
            "reads (each margin card's thread, and the ask its option's #id names)"
        );
      }
      if (load.failures.length === 0) control.push("(1) passed on the first document view");
      run.written.negative_controls.s1 = { failures: control, pass: control.length === 0 };
    }
    await shot(run, a, "loaded");

    const links = await readDocLinks(a.page);
    const pointers = await readPointers(a.page);
    expect(
      links.map((link) => link.written),
      "the first document draws a paragraph of each seeded link, in its order"
    ).toEqual(world.first.links.map((link) => link.written));
    const s3Failures: string[] = [];
    run.written.native_destinations_required ||=
      links.some((link) => link.wrappedTitle || Boolean(link.anchor.href)) ||
      pointers.some((pointer) => pointer.kind === "title" && pointer.href !== null);
    const wrongLinks = links.filter(
      (link, index) =>
        !hrefMatches(run, link.anchor.href, world.first.links[index]?.destination, "")
    );
    scoped(
      run,
      s3Failures,
      wrongLinks.length === 0,
      `each document link keeps its destination (${wrongLinks.length} mismatches)`
    );
    const titled = links.filter((link) => link.title !== null).length;
    scoped(run, s3Failures, titled > 0, "the document draws a title over at least one link");
    run.written.drawings.document = links.map((link, index) => documentDrawing(run, link, index));
    const blocks = pointersByBlock(run, pointers);
    const wrongBlocks = Object.entries(blocks).filter(([, drawn]) =>
      drawn.some(
        (pointer) =>
          pointer.kind === "title" &&
          !hrefMatches(run, pointer.href, pointerDestination(pointer, drawn), null)
      )
    );
    scoped(
      run,
      s3Failures,
      wrongBlocks.length === 0,
      `each ask block title keeps the destination of its link (${wrongBlocks.length} mismatches)`
    );
    const unnamed = Object.entries(blocks)
      .filter(([block, drawn]) => !drawn.some((one) => one.text.includes(`block ${block} go`)))
      .map(([block]) => block);
    const named = `each ask block's #id draws the question it names (not ${unnamed.join(" ")})`;
    scoped(run, s3Failures, unnamed.length === 0, named);
    run.written.drawings.pointers = blockDrawings(run, blocks);

    const margin = await marginDrawn(run, a.page);
    run.written.drawings.margin = margin;
    const cardIds = openAsks(run).map((id) => String(run.normalize(id)));
    const drawnIds = Object.keys(margin);
    const everyCard = same([...drawnIds].sort(), [...cardIds].sort());
    const listed =
      `the margin's Needs you list draws a card for each of the ${cardIds.length} open asks and ` +
      `no other (it draws ${drawnIds.length})`;
    scoped(run, s3Failures, everyCard, listed);
    const unasked = Object.entries(world.first.blockAsks)
      .filter(([block, ask]) => {
        const question = margin[String(run.normalize(ask))]?.question ?? "";
        return !question.includes(`block ${block} go`);
      })
      .map(([block]) => block);
    const asked = `each ask block's margin card draws its question (not ${unasked.join(" ")})`;
    scoped(run, s3Failures, unasked.length === 0, asked);
    const replied =
      `the margin card of ${world.replied.block}'s ask draws the words of both its replies in ` +
      "its thread";
    scoped(run, s3Failures, repliesDrawn(run, margin), replied);

    await test.step("(3) the Conversation's posts come on screen", async () => {
      await openConversation(a.page, world.first.posts);
      await settle(a, "the Conversation", () => postLinks(run, a.page));
    });
    await shot(run, a, "conversation");
    const conversation = await postLinks(run, a.page);
    for (const kind of POST_KINDS) {
      const unlinked = citedRecords(run).filter(
        ({ id }) => !conversation[kind].some((one) => one.target?.includes(id) === true)
      );
      const fact = `the Conversation ${kind} links each record it cites (not ${unlinked.length})`;
      scoped(run, s3Failures, unlinked.length === 0, fact);
    }
    run.written.drawings.conversation = normalizedLists(run, conversation);
    const { document, pointers: pointersDrawn } = run.written.drawings;
    const unknown = unknownIds([
      document,
      pointersDrawn,
      run.written.drawings.conversation,
      margin,
    ]);
    const minted = `the drawings hold no id the seed did not mint (${unknown.join(" ")})`;
    scoped(run, s3Failures, unknown.length === 0, minted);

    await noTextLinks(run, a);

    const unlike = {
      conversation: POST_KINDS.flatMap((kind) =>
        differences(
          run.written.drawings.conversation[kind] ?? [],
          run.expected.conversation[kind] ?? []
        )
      ),
      document: differences(document, run.expected.document),
      margin: marginUnlike(margin, run.expected.margin),
      pointers: Object.keys(world.first.blockAsks).flatMap((block) =>
        differences(run.written.drawings.pointers[block] ?? [], run.expected.pointers[block] ?? [])
      ),
    };
    for (const [surface, found] of Object.entries(unlike)) {
      if (found.length === 0) continue;
      const what = surface === "margin" ? "cards" : "links";
      s3Failures.push(`the ${surface} draws ${found.length} or more ${what} unlike base`);
    }
    run.written.steps.s3 = {
      document_links: links.length,
      margin_cards: drawnIds.length,
      navigation: run.normalize({
        links: links.map(({ anchor, title, wrappedTitle, written }) => ({
          href: anchor.href,
          title_href: title?.href ?? null,
          wrapped_title: wrappedTitle,
          written,
        })),
        pointers: blocks,
      }),
      posts_mounted_once_opened: POST_KINDS.length,
      posts_mounted_through_the_load: 0,
      replied_card_thread: margin[String(run.normalize(world.replied.ask))]?.thread ?? null,
      titled_links: titled,
      unknown_ids: unknown,
      unlike,
    };
    verdict(run, "3", s3Failures);
  } finally {
    await close(run, a);
  }
}

async function secondLoad(run: Run): Promise<void> {
  const { world } = run;
  const b = await open(run, "load-second");
  try {
    await tagMultiReads(b.page, b.ledger, b.agent, world.short.written);
    const startedAt = Date.now();
    await test.step("(1) the second document view loads", async () => {
      await openDocument(b.page, world.second.issue, world.second.links.length);
      run.loadFailures.push(...(await marginOpen(run, b)));
      await settle(b, "the second document view's load", () => readDocLinks(b.page));
    });
    await b.ledger.finished();
    const entries = [...b.ledger.entries];
    const load = loadOf(run, world.second, entries, startedAt, new Set(), new Set());
    run.loads.second = load.json;
    run.loadFailures.push(...load.failures);
    await shot(run, b, "loaded");
    verdict(run, "1", run.loadFailures);
  } finally {
    await close(run, b);
  }
}

async function hiddenWindow(run: Run, opened: Opened) {
  const from = opened.ledger.entries.length;
  await setHidden(opened.page, true);
  await sleep(HIDDEN_MS);
  const shownAt = Date.now();
  await setHidden(opened.page, false);
  await sleep(SHOWN_MS);
  await opened.ledger.finished();
  const sent = opened.ledger.entries.slice(from);
  const end = shownAt + SHOWN_MS;
  const shown = sent.filter((entry) => entry.sentAt >= shownAt && entry.sentAt <= end);
  return {
    hidden: sent.filter((entry) => entry.sentAt < shownAt).map((entry) => brief(run, entry)),
    shown,
    shownBrief: shown.map((entry) => brief(run, entry)),
  };
}

async function heldThenHidden(run: Run): Promise<void> {
  const { world } = run;
  const c = await open(run, "held");
  try {
    const prefix = world.short.written;
    const hold = await holdRequests(c.page, (url) => {
      if (!url.pathname.startsWith("/api/")) return false;
      const { multi, reads } = classify(url, prefix);
      return (
        multi !== null ||
        reads.some((one) => one.family === "question-map" || run.firstScope.has(one.key))
      );
    });
    const s4Failures: string[] = [];
    await test.step("(4) the page draws with its reads of several records held", async () => {
      await openDocument(c.page, world.first.issue, world.first.links.length);
      s4Failures.push(...(await marginOpen(run, c)));
      await expectPostsUnmounted(c.page, world.first.posts);
    });
    const held = await readDocLinks(c.page);
    const heldReads = hold.held.map((route) => classify(new URL(route.request().url()), prefix));
    const outstanding = heldReads.filter((one) => one.multi !== null).length;
    if (outstanding < 1) {
      s4Failures.push("no request that reads several records was outstanding while the page drew");
    }
    const undrawn = held.filter((link, index) => {
      const drawn = link.title ?? link.anchor;
      const written = world.first.links[index]?.written;
      return drawn.text === "" || drawn.target === null || link.written !== written;
    });
    if (undrawn.length > 0) s4Failures.push(`${undrawn.length} links drew no text or target`);
    const untitled = held.filter((link) => link.title === null).length;
    scoped(run, s4Failures, untitled > 0, "a link draws no title while its read is held");
    run.written.drawings.held = held.map((link, index) => documentDrawing(run, link, index));
    const marginDrawnAt = await heldBy(
      Date.now() + DRAW_MS,
      async () =>
        heldMarginProblems(await marginDrawn(run, c.page), run.expected.margin).length === 0
    );
    const marginHeld = await marginDrawn(run, c.page);
    run.written.drawings.held_margin = marginHeld;
    const marginHeldProblems = heldMarginProblems(marginHeld, run.expected.margin);
    if (marginDrawnAt === null) {
      s4Failures.push(
        `the margin's cards were not drawn with their questions and options while the reads ` +
          `were held: ${marginHeldProblems.slice(0, 3).join("; ")}`
      );
    }
    await shot(run, c, "held");
    const heldFamilies = tally(
      hold.held.flatMap((route) =>
        classify(new URL(route.request().url()), prefix).reads.map((read) => read.family)
      )
    );
    const stillHeld = hold.held.length;
    const holds = releasedHolds(run);
    let driverAt: Record<string, number | null>;
    let history: EditorDrawing[] = [];
    const drawings = await recordDrawings(c.page, { margin: true });
    const releasedAt = Date.now();
    try {
      await hold.release();
      driverAt = await heldEach(releasedAt + TITLE_MS, {
        document: async () => holds.document({ links: await readDocLinks(c.page) }),
        pointers: async () => holds.pointers({ pointers: await readPointers(c.page) }),
        margin: async () => holds.margin({ margin: await readMarginCards(c.page) }),
        marginOptions: async () => holds.marginOptions({ margin: await readMarginCards(c.page) }),
      });
    } finally {
      history = await drawings();
    }
    const deadline = releasedAt + TITLE_MS;
    const drawnMs = (passes: (drawing: EditorDrawing) => boolean): number | null => {
      const first = history.find((one) => one.at <= deadline && passes(one));
      return first === undefined ? null : Math.max(first.at, releasedAt) - releasedAt;
    };
    const titledMs = drawnMs(holds.document);
    const threadedMs = drawnMs(holds.margin);
    const pointerMs = drawnMs(holds.pointers);
    const optionMs = drawnMs(holds.marginOptions);
    await shot(run, c, "released");
    const unlike = differences(await documentDrawn(run, c.page), run.expected.document);
    const marginAfter = await marginDrawn(run, c.page);
    const threadsUnlike = marginUnlike(marginAfter, run.expected.margin, threadOf);
    if (titledMs === null) {
      s4Failures.push(`${unlike.length} or more links drew no base title within ${TITLE_MS} ms`);
    }
    if (threadedMs === null) {
      s4Failures.push(
        `${threadsUnlike.length} or more margin cards drew no base thread, or the replied card ` +
          `not both replies' words, within ${TITLE_MS} ms`
      );
    }
    if (pointerMs === null) {
      s4Failures.push(`ask-block option links drew no base titles within ${TITLE_MS} ms`);
    }
    if (optionMs === null) {
      s4Failures.push(`margin option links drew no base titles within ${TITLE_MS} ms`);
    }
    const last = history.at(-1);
    const kept: [string, number | null, (drawing: EditorDrawing) => boolean][] = [
      ["link titles", titledMs, holds.document],
      ["margin threads", threadedMs, holds.margin],
      ["ask-block option titles", pointerMs, holds.pointers],
      ["margin option titles", optionMs, holds.marginOptions],
    ];
    for (const [drawing, ms, passes] of kept) {
      if (ms !== null && (last === undefined || !passes(last))) {
        s4Failures.push(`${drawing}: drew the base and then drew something else`);
      }
    }
    run.written.steps.s4 = {
      clocks: drawings.clocks,
      drawing_times_ms: history.map((one) => one.at - releasedAt),
      driver_read_ms: Object.fromEntries(
        Object.entries(driverAt).map(([name, at]) => [name, at === null ? null : at - releasedAt])
      ),
      held_families: heldFamilies,
      held_multi_reads: outstanding,
      held_requests: stillHeld,
      margin_cards_while_held: Object.keys(marginHeld).length,
      margin_held_problems: marginHeldProblems,
      margin_threads_unlike_base_after_release: threadsUnlike,
      outstanding_while_drawn: outstanding,
      replied_card_thread_after_release:
        marginAfter[String(run.normalize(world.replied.ask))]?.thread ?? null,
      threads_within_ms: threadedMs,
      timed_by: "page",
      titled_within_ms: titledMs,
      pointer_titles_within_ms: pointerMs,
      margin_option_titles_within_ms: optionMs,
      unlike_base_after_release: unlike,
      untitled_while_held: untitled,
    };
    verdict(run, "4", s4Failures);

    const s5Failures: string[] = [];
    await test.step("(5) the document view settles before it hides", async () => {
      await settle(c, "the document view's titles", () => readDocLinks(c.page));
      await expectPostsUnmounted(c.page, world.first.posts);
    });
    const documentWindow = await hiddenWindow(run, c);
    const multiShown = documentWindow.shown.filter((entry) => entry.multi !== null);
    if (multiShown.length > 0) {
      s5Failures.push(
        `${multiShown.length} requests read several records once the document showed`
      );
    }
    await test.step("(5) the Conversation's posts come on screen", async () => {
      await openConversation(c.page, world.first.posts);
      await settle(c, "the Conversation", () => postLinks(run, c.page));
    });
    const conversationWindow = await hiddenWindow(run, c);
    const postReads = conversationWindow.shown.filter(
      (entry) =>
        entry.multi === null &&
        entry.reads.some((one) => POST_FAMILIES[one.family] && run.references.has(one.key))
    );
    if (postReads.length > 0) {
      s5Failures.push(`${postReads.length} single ask, comment or message reads after it showed`);
    }
    run.written.steps.s5 = {
      conversation_window: {
        hidden: conversationWindow.hidden,
        shown: conversationWindow.shownBrief,
        single_post_reference_reads: postReads.map((entry) => brief(run, entry)),
      },
      document_window: {
        hidden: documentWindow.hidden,
        multi_reads: multiShown.map((entry) => brief(run, entry)),
        shown: documentWindow.shownBrief,
      },
    };
    verdict(run, "5", s5Failures);
    if (run.mode === "base") {
      const reread = new Set(postReads.flatMap((entry) => entry.reads.map((one) => one.key)));
      const control = citedRecords(run)
        .slice(0, 3)
        .filter(({ key }) => !reread.has(key))
        .map(({ key }) => `the shown tab did not read ${String(run.normalize(key))} again`);
      if (s5Failures.length === 0) control.push("(5) passed");
      run.written.negative_controls.s5 = { failures: control, pass: control.length === 0 };
    }
  } finally {
    await close(run, c);
  }
}

async function failedThenShown(run: Run): Promise<void> {
  const { world } = run;
  const f = await open(run, "failures");
  try {
    const prefix = world.short.written;
    const cited = citedRecords(run);
    const failing: Record<string, string> = {
      ask: readKeys.ask(world.linked.ask),
      comment: readKeys.comment(world.linked.comment),
      message: readKeys.message(world.linked.message),
    };
    const failingKeys = new Set(Object.values(failing));
    const remove = await failRequests(f.page, (url) => {
      if (!url.pathname.startsWith("/api/")) return false;
      const { multi, reads } = classify(url, prefix);
      return multi !== null || reads.some((one) => failingKeys.has(one.key));
    });
    const s8Opened: string[] = [];
    await test.step("(8) the document view loads while reads fail", async () => {
      await openDocument(f.page, world.first.issue, world.first.links.length);
      s8Opened.push(...(await marginOpen(run, f)));
      await expectPostsUnmounted(f.page, world.first.posts);
      await settle(f, "the document view under failures", () => readDocLinks(f.page));
    });
    const documentFailing = await documentDrawn(run, f.page);
    const documentDrawnAt = Date.now();
    await f.ledger.finished();
    const documentAnswered = new Set(
      f.ledger.entries
        .filter(
          (entry) =>
            entry.status !== null && entry.endedAt !== null && entry.endedAt <= documentDrawnAt
        )
        .flatMap((entry) => entry.reads.map((one) => one.key))
    );
    await test.step("(8) the Conversation's posts come on screen", async () => {
      await openConversation(f.page, world.first.posts);
      await settle(f, "the Conversation under failures", () => postLinks(run, f.page));
    });
    await shot(run, f, "failing");
    const conversationRaw = await postLinks(run, f.page);
    const conversationFailing = normalizedLists(run, conversationRaw);
    await f.ledger.finished();
    const sentWhileFailing = [...f.ledger.entries];
    const answered = new Set(
      sentWhileFailing
        .filter((entry) => entry.status !== null)
        .flatMap((entry) => entry.reads.map((one) => one.key))
    );
    run.written.drawings.failing = conversationFailing;
    run.written.drawings.failing_answered = cited
      .filter(({ key }) => answered.has(key))
      .map(({ key }) => String(run.normalize(key)));
    const baseAnswered = new Set(run.expected.failing_answered);

    const ofFamily = (family: string, entry: Entry) =>
      family === "multi"
        ? entry.multi !== null
        : entry.multi === null && entry.reads.some((one) => one.key === failing[family]);
    const families = ["multi", ...Object.keys(failing)];
    const s8Failures: string[] = [...s8Opened];
    const sentByFamily = families.map((family): [string, Entry[]] => [
      family,
      sentWhileFailing.filter((entry) => ofFamily(family, entry)),
    ]);
    const attempts = Object.fromEntries(
      sentByFamily.map(([family, sent]) => [family, tally(sent.map((e) => e.outcome))])
    );
    for (const [family, sent] of sentByFamily) {
      if (!sent.some((entry) => entry.outcome === "failed")) {
        s8Failures.push(`no failed request of the ${family} reads`);
      }
      if (sent.some((entry) => entry.outcome !== "failed")) {
        s8Failures.push(
          `a request of the ${family} reads ended in a state other than failed, or was still out`
        );
      }
    }
    const documentWant = world.first.links.map((link, index) =>
      documentAnswered.has(link.key) ? run.expected.document[index] : run.expected.held[index]
    );
    const documentUnlike = differences(documentFailing, documentWant);
    if (documentUnlike.length > 0) {
      s8Failures.push(`${documentUnlike.length} or more links drew unlike base while failing`);
    }
    const conversationUnlike: unknown[] = [];
    for (const kind of POST_KINDS) {
      const missing = cited.filter(
        ({ id }) => !conversationRaw[kind].some((element) => element.target?.includes(id) === true)
      );
      if (missing.length > 0 || conversationRaw[kind].length !== cited.length) {
        conversationUnlike.push({
          drawn: conversationRaw[kind].length,
          kind,
          missing: missing.map(({ key }) => run.normalize(key)),
          want: cited.length,
        });
      }
      for (const [index, element] of conversationRaw[kind].entries()) {
        const record = cited.find(({ id }) => element.target?.includes(id) === true);
        const key = record?.key ?? "";
        const now = conversationFailing[kind]?.[index];
        if (answered.has(key)) {
          const want = run.expected.conversation[kind]?.[index];
          if (!same(now, want)) conversationUnlike.push({ index, kind, now, want: want ?? null });
        } else if (!baseAnswered.has(String(run.normalize(key)))) {
          const want = run.expected.failing[kind]?.[index];
          if (!same(now, want)) conversationUnlike.push({ index, kind, now, want: want ?? null });
        } else {
          const want = "the drawing of a read base had answered here, which this run had not";
          conversationUnlike.push({ index, kind, now, want });
        }
      }
    }
    if (conversationUnlike.length > 0) {
      s8Failures.push(`${conversationUnlike.length} Conversation links drew unlike base`);
    }

    await remove();
    const shownFrom = f.ledger.entries.length;
    const shownAt = Date.now();
    await test.step("(8) the failures end, and the tab hides and shows", async () => {
      await setHidden(f.page, true);
      await setHidden(f.page, false);
    });
    const readAgainBy = (family: string): "multi" | "single" | null => {
      const entry = f.ledger.entries
        .slice(shownFrom)
        .find(
          (one) =>
            one.outcome === "ok" &&
            (family === "multi"
              ? one.multi !== null
              : one.reads.some((read) => read.key === failing[family]))
        );
      if (entry === undefined) return null;
      return entry.multi === null ? "single" : "multi";
    };
    const readAgain = () => families.every((family) => readAgainBy(family) !== null);
    const recoveredAt = await heldBy(shownAt + RECOVERY_MS, async () => {
      if (!readAgain()) return false;
      const drawnDocument = await documentDrawn(run, f.page);
      const posts = normalizedLists(run, await postLinks(run, f.page));
      return same(drawnDocument, run.expected.document) && same(posts, run.expected.conversation);
    });
    await shot(run, f, "recovered");
    if (recoveredAt === null) {
      s8Failures.push(`the four were not read again and drawn within ${RECOVERY_MS} ms`);
    }
    run.written.steps.s8 = {
      answered_while_failing: run.written.drawings.failing_answered,
      attempts_while_failing: attempts,
      conversation_unlike_base: conversationUnlike,
      document_unlike_base: documentUnlike,
      read_again: readAgain(),
      read_again_by: Object.fromEntries(families.map((family) => [family, readAgainBy(family)])),
      recovered_within_ms: recoveredAt === null ? null : recoveredAt - shownAt,
      requests_after_show: f.ledger.entries.slice(shownFrom).map((entry) => brief(run, entry)),
    };
    verdict(run, "8", s8Failures);
  } finally {
    await close(run, f);
  }
  const isolated =
    await test.step("(8) failed Conversation-only references recover without gathered observers", () =>
      isolatedFocusRecovery(
        run.browser,
        run.world.target,
        run.world.linked,
        run.expected.conversation.comment?.slice(0, 3) ?? [],
        run.normalize,
        (entries) => {
          for (const entry of entries) run.network.push(JSON.stringify(entryLine(entry)));
        }
      ));
  run.written.steps.s8 = {
    ...(run.written.steps.s8 as Record<string, unknown>),
    isolated: isolated.reading,
  };
  verdict(run, "8", [...(run.written.verdicts["8"]?.failures ?? []), ...isolated.failures]);
}

async function editedEvents(run: Run): Promise<void> {
  const { world } = run;
  const d = await open(run, "events");
  let stopDrawings: DrawingRecorder | undefined;
  try {
    const s6Opened: string[] = [];
    await test.step("(6) the document view loads", async () => {
      await openDocument(d.page, world.first.issue, world.first.links.length);
      s6Opened.push(...(await marginOpen(run, d)));
      await expectPostsUnmounted(d.page, world.first.posts);
      await settle(d, "the document view", () => readDocLinks(d.page));
      await liveFrame(d, 0, "events_start", "the live feed never started");
    });
    const drawings = await recordDrawings(d.page);
    stopDrawings = drawings;
    run.written.steps.s6 = { clocks: drawings.clocks };
    const comment = world.comments[1] ?? "";
    const message = world.messages[1] ?? "";
    const ask = world.first.blockAsks.q2 ?? "";
    const commentIndex = linkIndex(run, readKeys.comment(comment));
    const messageIndex = linkIndex(run, readKeys.message(message));
    const commentNow = () => linkObserved(run, d.page, commentIndex);
    const messageNow = () => linkObserved(run, d.page, messageIndex);
    const askNow = () => pointerObserved(run, d.page, "q2");
    const commentBefore = await commentNow();
    const messageBefore = await messageNow();
    const askBefore = await askNow();
    const commentBody = "Linked comment 2 now keeps edited words.";
    const messageBody = "Linked message 2 now keeps edited words.";
    const question = "Which way does block q2 go after its edit?";
    let history: EditorDrawing[] = [];
    const waited = await test.step("(6) a second client edits three linked records", async () => {
      try {
        return await Promise.all([
          waitAfterWrite(
            run,
            d,
            () => editComment(comment, { body: commentBody }, referenceAgent),
            {
              before: commentBefore,
              drawn: (snapshot) => observedLink(run, snapshot.links, commentIndex),
              keys: [readKeys.comment(comment)],
              name: "6-comment",
              now: commentNow,
            }
          ),
          waitAfterWrite(
            run,
            d,
            () => editMessage(message, { body: messageBody }, referenceAgent),
            {
              before: messageBefore,
              drawn: (snapshot) => observedLink(run, snapshot.links, messageIndex),
              keys: [readKeys.message(message)],
              name: "6-message",
              now: messageNow,
            }
          ),
          waitAfterWrite(run, d, () => editAsk(ask, { question }, { login: "bob" }), {
            before: askBefore,
            drawn: (snapshot) => observedPointer(run, snapshot.pointers, "q2"),
            keys: [readKeys.ask(ask)],
            name: "6-ask",
            now: askNow,
          }),
        ]);
      } finally {
        history = await drawings();
      }
    });
    const edits = await Promise.all(
      waited.map(async (one) => {
        const tracked = await trackOne(run, d, TITLE_MS, one.record, { ...one, history });
        return {
          ...tracked,
          name: one.record.name,
          result: {
            ...tracked.result,
            read_ms: one.readAt === null ? null : one.readAt - one.times.confirmedAt,
            timed_by: "page" as const,
          },
          times: one.times,
        };
      })
    );
    await shot(run, d, "edited");

    await test.step("(6) the Conversation's posts come on screen", async () => {
      await openConversation(d.page, world.first.posts);
      await settle(d, "the Conversation", () => postLinks(run, d.page));
    });
    const askReply = { ask_id: world.linked.ask, body: "A comment on the linked question." };
    const messageReply = {
      body: "A reply to the linked message.",
      in_reply_to: world.linked.message,
    };
    const posts = await test.step("(6) a comment on the ask and a reply to the message", () =>
      Promise.all([
        afterWrite(run, d, () => createComment(world.target, askReply, referenceAgent), {
          before: null,
          keys: [readKeys.ask(world.linked.ask)],
          name: "6-ask-comment",
          now: null,
        }),
        afterWrite(run, d, () => createMessage(world.target, messageReply, referenceAgent), {
          before: null,
          keys: [readKeys.message(world.linked.message)],
          name: "6-message-reply",
          now: null,
        }),
      ]));
    await shot(run, d, "posted");
    await d.ledger.finished();
    const record = (done: readonly { name: string; result: TrackedResult; times: unknown }[]) =>
      Object.fromEntries(done.map((one) => [one.name, { ...one.result, write: one.times }]));
    run.written.steps.s6 = { clocks: drawings.clocks, edits: record(edits), posts: record(posts) };
    const writeFailures = [...edits, ...posts].flatMap((one) => one.failures);
    verdict(run, "6", [...s6Opened, ...writeFailures]);
  } finally {
    try {
      const history = await stopDrawings?.();
      if (history !== undefined) {
        run.written.steps.s6 = {
          ...(run.written.steps.s6 as Record<string, unknown>),
          drawings: run.normalize(history),
        };
      }
    } finally {
      await close(run, d);
    }
  }
}

interface CutWrites {
  readonly records: number;
  readonly events: number;
  readonly endedAt: number;
}

async function cut(
  run: Run,
  opened: Opened,
  name: string,
  comment: string,
  complete: boolean,
  leastEvents: number,
  during: () => Promise<number>
) {
  const index = linkIndex(run, readKeys.comment(comment));
  const before = await linkObserved(run, opened.page, index);
  const framesBefore = opened.ledger.frames.length;
  await opened.context.setOffline(true);
  const cutAt = Date.now();
  const restoreAt = cutAt + CUT_MS;
  const landed: { error: unknown; writes: CutWrites | null } = { error: null, writes: null };
  const writing = (async (): Promise<CutWrites> => {
    const closedAt = await heldBy(restoreAt, async () =>
      opened.ledger.frames.slice(framesBefore).some((frame) => frame.type === "closed")
    );
    if (closedAt === null) throw new Error("the page's live socket did not close inside the cut");
    const head = await eventHead();
    const records = await during();
    const events = await eventsAfter(head);
    return { endedAt: Date.now(), events, records };
  })().then(
    (writes) => {
      landed.writes = writes;
    },
    (error: unknown) => {
      landed.error = error;
    }
  );
  const left = restoreAt - Date.now();
  if (left > 0) {
    await sleep(left);
  }
  const framesAtReturn = opened.ledger.frames.length;
  const onlineAt = Date.now();
  await opened.context.setOffline(false);
  const writes = landed.writes;
  if (writes === null || writes.endedAt > restoreAt) {
    await writing;
    const why =
      landed.error !== null
        ? String(landed.error)
        : `they ended ${(landed.writes?.endedAt ?? onlineAt) - cutAt} ms after the cut began`;
    throw new Error(
      `${name}: precondition: the cut's writes did not end inside its ${CUT_MS} ms (${why}), ` +
        "and the cut was restored on its schedule"
    );
  }
  if (writes.events < leastEvents) {
    throw new Error(
      `${name}: precondition: the log took ${writes.events} events inside the cut, fewer than ` +
        `${leastEvents}`
    );
  }
  const deadline = onlineAt + FEED_RETURN_MS;
  const drew = await trackOne(run, opened, FEED_RETURN_MS, {
    before,
    confirmedAt: onlineAt,
    keys: [],
    name,
    now: () => linkObserved(run, opened.page, index),
    startedAt: onlineAt,
  });
  const failures = [...drew.failures];
  await heldBy(deadline, async () =>
    opened.ledger.frames.slice(framesAtReturn).some((frame) => frame.type === "events_start")
  );
  const start = opened.ledger.frames
    .slice(framesAtReturn)
    .find((frame) => frame.type === "events_start" && frame.at <= deadline);
  if (start === undefined) {
    failures.push(`${name}: the live feed did not return within ${FEED_RETURN_MS} ms`);
  } else {
    expect(
      start.replayComplete,
      `${name}: the feed's replay after the cut ${complete ? "is" : "is not"} complete`
    ).toBe(complete);
  }
  const key = readKeys.comment(comment);
  return {
    cut_ms: onlineAt - cutAt,
    drawn: drew.result,
    failures,
    reads_since_online: opened.ledger.entries
      .filter((entry) => entry.sentAt >= onlineAt && entry.reads.some((one) => one.key === key))
      .map((entry) => brief(run, entry)),
    replay_complete: start?.replayComplete ?? null,
    return_ms_after_online: start === undefined ? null : start.at - onlineAt,
    writes: {
      ended_ms_after_cut: writes.endedAt - cutAt,
      events_inside_cut: writes.events,
      records: writes.records,
    },
  };
}

async function feedGaps(run: Run): Promise<void> {
  const { world } = run;
  const e = await open(run, "feed");
  try {
    const s7Opened: string[] = [];
    await test.step("(7) the document view loads", async () => {
      await openDocument(e.page, world.first.issue, world.first.links.length);
      s7Opened.push(...(await marginOpen(run, e)));
      await expectPostsUnmounted(e.page, world.first.posts);
      await settle(e, "the document view", () => readDocLinks(e.page));
      await liveFrame(e, 0, "events_start", "the live feed never started");
      await awaitBlockIndexCursor();
    });
    const third = world.comments[2] ?? "";
    const fourth = world.comments[3] ?? "";
    const complete = await test.step("(7) a cut while a linked comment changes", () =>
      cut(run, e, "7-complete", third, true, 1, async () => {
        await editComment(third, { body: "Linked comment 3 changed offline." }, referenceAgent);
        return 1;
      }));
    await shot(run, e, "after-complete-replay");
    const incomplete = await test.step(`(7) a cut while ${NOISE_POSTS} comments are written`, () =>
      cut(run, e, "7-incomplete", fourth, false, LIVE_REPLAY_MAX + 1, async () => {
        const written = await writeNoise(world, NOISE_POSTS);
        await editComment(fourth, { body: "Linked comment 4 changed offline." }, referenceAgent);
        return written + 1;
      }));
    await shot(run, e, "after-incomplete-replay");
    run.written.steps.s7 = { complete, incomplete };
    verdict(run, "7", [...s7Opened, ...complete.failures, ...incomplete.failures]);
  } finally {
    await close(run, e);
  }
}

function judge(written: Written): void {
  if (written.mode === "base") {
    const controls = Object.keys(written.negative_controls).sort();
    expect(controls, "the negative controls the base run read").toEqual([...NEGATIVE_CONTROLS]);
    for (const [step, control] of Object.entries(written.negative_controls)) {
      expect.soft(control.failures, `base: the negative control of ${step}`).toEqual([]);
    }
    return;
  }
  const steps = Object.keys(written.verdicts).sort();
  expect(steps, "the steps the head run read").toEqual(["1", "2", "3", "4", "5", "6", "7", "8"]);
  for (const [step, one] of Object.entries(written.verdicts)) {
    expect.soft(one.failures, `head: (${step})`).toEqual([]);
  }
}

function summaryOf(written: Written, loads: Readonly<Record<string, Load>>): string {
  const pages = Object.entries(loads).map(([page, load]) => ({
    by_family: load.by_family,
    by_scope: load.counted_reads_by_scope,
    multi: load.multi,
    open_ask_single_reads: load.open_ask_single_reads,
    page,
    reads: load.reference_reads,
  }));
  const { error, mode, negative_controls, verdicts } = written;
  return `c-doc-links ${mode} ${JSON.stringify({ error, negative_controls, pages, verdicts })}`;
}

// SLOW(>=2s): it seeds about 260 records and two documents of 230 and 21 links through the API,
test("c-doc-links: a document's link titles are read together, and a reference again only once it can have changed", async ({
  browser,
}, testInfo) => {
  test.setTimeout(45 * 60_000);
  const inputs = runInputs();
  const loads: Record<string, Load> = {};
  const marginStates: Record<string, "absent" | "open" | "shut"> = {};
  const written: Written = {
    base_ledger: inputs.basePath,
    bounds: {
      query_chars_max: QUERY_CHARS_MAX,
      reference_reads_max: MOST_READS,
      references_max: REFERENCE_TARGETS_MAX,
    },
    commit: process.env.DOC_LINKS_COMMIT ?? null,
    drawings: {
      conversation: {},
      document: [],
      edited: {},
      failing: {},
      failing_answered: [],
      held: [],
      held_margin: {},
      margin: {},
      pointers: {},
    },
    error: null,
    finished_at: null,
    mode: inputs.mode,
    native_destinations_required:
      inputs.base?.native_destinations_required === true ||
      (inputs.mode === "head" && process.env.DOC_LINKS_LEGACY_HEAD !== "1"),
    negative_controls: {},
    schema: SCHEMA,
    seed: null,
    server_time: SERVER_TIME,
    started_at: new Date().toISOString(),
    steps: { margin_open: marginStates, s1: loads },
    verdicts: {},
  };
  const network: string[] = [];
  try {
    const world = await test.step("seed the two documents and their links", () => seedDocLinks());
    const firstScope = new Set(world.first.links.map((link) => link.key));
    for (const ask of Object.values(world.first.blockAsks)) firstScope.add(readKeys.ask(ask));
    const references = new Set(firstScope);
    references.add(readKeys.comment(world.linked.comment));
    references.add(readKeys.ask(world.linked.ask));
    references.add(readKeys.message(world.linked.message));
    written.seed = {
      first_issue: world.first.issue,
      first_links: world.first.links.length,
      noise_issue: world.noise,
      second_issue: world.second.issue,
      second_links: world.second.links.length,
      target_issue: world.target,
      tokens: Object.fromEntries(Object.entries(world.tokens).map(([id, name]) => [name, id])),
    };
    const run: Run = {
      browser,
      expected: inputs.base?.drawings ?? written.drawings,
      firstScope,
      loadFailures: [],
      loads,
      marginStates,
      mode: inputs.mode,
      network,
      normalize: normalizerOf(world.tokens),
      references,
      testInfo,
      world,
      written,
    };
    await firstLoad(run);
    await secondLoad(run);
    await heldThenHidden(run);
    await failedThenShown(run);
    await editedEvents(run);
    await feedGaps(run);
  } catch (error) {
    written.error = error instanceof Error ? (error.stack ?? error.message) : String(error);
    throw error;
  } finally {
    written.finished_at = new Date().toISOString();
    writeLedger(inputs, testInfo, written, network);
    console.log(summaryOf(written, loads));
  }
  judge(written);
});
