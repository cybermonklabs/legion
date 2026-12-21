/** @stack real the server decides what each view lists (the asks, decision blocks and approval
 *  requests it indexes from the seeded writes, and the threads its Inbox read answers) and the
 *  order in which its reads answer; a cold load paints as its reads answer, so a recording cannot
 *  answer a cold load's paints */

/**
 * Cold loads of each Inbox view. Each load records the page's elements and its reads. Every
 * element of the page that holds text of its own is marked for Element Timing as it is added, and
 * each add, removal and paint is kept with the element's tag, its parent's tag, its text length, a
 * hash of its text, the row it is drawn in and whether it is in the empty state. Each read the
 * page sends under `/api/` or `/auth/` is kept when it is sent and when it is answered, with the
 * answer's status.
 *
 * A load fails on either of two rules. An element that has painted is removed while the page
 * draws another element of the same tag with the same text (`redrawsOf`). Or the page paints its
 * empty state and then a row (`emptyThenRow`). Every second load holds the Inbox's read (the one
 * Inbox read, asks and threads together) `HOLD_MS` before it lets it go, and fails if no Inbox
 * read reached the hold. Nothing writes while the loads run, so no row's data changes under them.
 *
 * It is a measurement, not a row of the browser lane: twenty loads of eight views, eight seconds
 * each, are about twenty minutes. So it runs only when `DISPATCH_E2E_COLD_LOADS` names how many
 * loads each view makes, alone and in Chromium:
 *
 *   DISPATCH_E2E_COLD_LOADS=20 bunx playwright test --config e2e/playwright.config.ts \
 *     --project=chromium --workers=1 e2e/inbox-cold-loads.e2e.ts
 *
 * Each view's records are written to `<view>.jsonl` under the row's output directory, one line a
 * load. `DISPATCH_E2E_COLD_LOAD_CLONE=1` is the recorder's negative control: the page clones the
 * first row that paints, takes the row out and puts the clone in its place, and every load of
 * that run must fail.
 */
import { appendFileSync } from "node:fs";

import type { InboxThreadType } from "@legion/contracts";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getInbox, requestApproval } from "./api";
import { type ColdLoadRecord, type Paint, recordColdLoad } from "./inbox-cold-load-recorder";
import { decisionBlock } from "./inbox-reading-pane";
import { asSession, seedAgentThread, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { inboxRead } from "./pick-writes";
import { type BrowserContext, expect, test } from "./test";
import { asUser } from "./users";

/** How many cold loads each view makes: `DISPATCH_E2E_COLD_LOADS`, a whole number above 0 written
 *  in decimal digits alone, or 0 where it is unset or empty, which skips the rows. Any other text
 *  is refused as this module loads, rather than read as `NaN` or as a fraction. */
function coldLoadCount(): number {
  const requested = process.env.DISPATCH_E2E_COLD_LOADS;
  if (requested === undefined || requested === "") return 0;
  if (/^[1-9][0-9]*$/.test(requested)) return Number(requested);
  throw new Error(
    "DISPATCH_E2E_COLD_LOADS must be a whole number above 0 written in digits alone, such as 20, " +
      `or unset, not ${JSON.stringify(requested)}. Leave it unset to skip the cold loads, or set ` +
      "it to the number of cold loads each view makes."
  );
}

const LOADS = coldLoadCount();
const CLONE = process.env.DISPATCH_E2E_COLD_LOAD_CLONE === "1";
/** How long each load is recorded for, from the navigation's start. */
const RECORD_MS = 8_000;
/** How long every second load holds the Inbox's read before it lets it go: the order a slow
 *  server gives, where the list answers after the shell's other reads. The page starts it only
 *  once the sign-in read has answered (`Inbox.tsx`, `useInboxThreadRows.ts`). */
const HOLD_MS = 200;
/** The reading column stands beside the list from 1280 px: the expert's desktop. */
const VIEWPORT = { height: 950, width: 1440 };

/** The Inbox's views: the Inbox, each type's filter but Message, a saved address that still names
 *  `reply`, which reads as Comment and Message, and the old Replies address, which goes to
 *  `/?type=comment,message`. Each one lands on the Inbox's own address, `/`, with `query` as its
 *  `type` - the reading column rebuilds the address from the parsed filter as it picks the first
 *  row (`buildInboxPath`), so `reply` lands as `comment,message` - or with no type for `/`, and
 *  draws rows of `types` alone. */
const VIEWS: readonly {
  path: string;
  query: string | null;
  types: readonly InboxThreadType[] | undefined;
}[] = [
  { path: "/", query: null, types: undefined },
  { path: "/?type=reply", query: "comment,message", types: ["comment", "message"] },
  { path: "/?type=question", query: "question", types: ["question"] },
  { path: "/?type=decision", query: "decision", types: ["decision"] },
  { path: "/?type=approval", query: "approval", types: ["approval"] },
  { path: "/?type=comment", query: "comment", types: ["comment"] },
  { path: "/?type=agent", query: "agent", types: ["agent"] },
  { path: "/replies", query: "comment,message", types: ["comment", "message"] },
];

/** One redraw: the painted element that went, and the element of the same tag and text the page
 *  drew instead, or the same element put back (`moved`). */
interface Redraw {
  readonly old: Paint;
  readonly removedAt: number;
  readonly drawn: Paint | "moved";
}

/** The paints of one load whose element holds text: every paint record with a `len` above 0. */
function paintsOf(records: readonly ColdLoadRecord[]): Paint[] {
  return records.flatMap((record) => (record.kind === "paint" && record.len > 0 ? [record] : []));
}

/**
 * Each painted element of one load that was removed while the page drew an element of the same
 * tag with the same text: a later paint of another element, added after the first one painted, or
 * the same element put back after its removal.
 */
function redrawsOf(records: readonly ColdLoadRecord[]): Redraw[] {
  const paints = paintsOf(records);
  const firstPaint = new Map<number, Paint>();
  for (const paint of paints) if (!firstPaint.has(paint.n)) firstPaint.set(paint.n, paint);
  const adds = new Map<number, number[]>();
  for (const record of records) {
    if (record.kind === "add") adds.set(record.n, [...(adds.get(record.n) ?? []), record.at]);
  }
  const redraws: Redraw[] = [];
  for (const removal of records) {
    if (removal.kind !== "remove") continue;
    const old = firstPaint.get(removal.n);
    if (old === undefined || old.rt > removal.at) continue;
    if ((adds.get(removal.n) ?? []).some((at) => at >= removal.at)) {
      redraws.push({ drawn: "moved", old, removedAt: removal.at });
      continue;
    }
    const drawn = paints.find(
      (paint) =>
        paint.n !== old.n &&
        paint.rt >= removal.at &&
        paint.tag === old.tag &&
        paint.len === old.len &&
        paint.hash === old.hash &&
        (adds.get(paint.n) ?? []).some((at) => at >= old.rt)
    );
    if (drawn !== undefined) redraws.push({ drawn, old, removedAt: removal.at });
  }
  return redraws;
}

/**
 * The first paint of the Inbox's empty state in one load, and the first row the page paints after
 * it, when it paints one: the page said that nothing needs the reader, and then listed something
 * that does.
 */
function emptyThenRow(
  records: readonly ColdLoadRecord[]
): { empty: Paint; row: Paint } | undefined {
  const paints = paintsOf(records);
  const empty = paints.find((paint) => paint.empty);
  if (empty === undefined) return undefined;
  const row = paints.find((paint) => paint.row !== null && paint.rt > empty.rt);
  return row === undefined ? undefined : { empty, row };
}

/** One word for each seeded row of a type, ten of them: the server refuses an issue whose title
 *  and text are a near copy of one it holds (409 POSSIBLE_DUPLICATE), so a number alone does not
 *  tell two issues apart. */
const WORDS = [
  "Harbor",
  "Lantern",
  "Quarry",
  "Meadow",
  "Falcon",
  "Copper",
  "Juniper",
  "Basalt",
  "Orchid",
  "Tundra",
] as const;

/** Ten rows of each of five of the Inbox's six types for alice (`WORDS`) - every type but Message,
 *  which no view narrows to alone - each written as a person and a session write them, and every
 *  one of them listed before the loads begin. */
async function seedEveryType(): Promise<void> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  for (const word of WORDS) {
    const issue = await createIssue({ project: "CORE", title: `${word} lease rule` });
    await createAsk(issue.key, { question: `Which ${word} lease rule holds?` }, asSession());
  }
  const decisions = WORDS.flatMap((word) =>
    decisionBlock(`order-${word.toLowerCase()}`, `Which ${word} service moves first?`, [
      "Ledger first",
      "Mirror first",
    ])
  );
  await createIssue({
    project: "CORE",
    spec: ["# Rollout order", "", ...decisions].join("\n"),
    title: "Rollout order",
  });
  for (const word of WORDS) {
    const issue = await createIssue({
      project: "CORE",
      spec: `# ${word}\n\nThe ${word} draft.\n`,
      title: `${word} runbook`,
    });
    await requestApproval(
      issue.primary_artifact_id,
      { summary: `The ${word} draft.` },
      asSession()
    );
  }
  for (const word of WORDS) {
    const issue = await createIssue({ project: "CORE", title: `${word} audit clock` });
    await seedCommentThread(
      issue.key,
      `Please fix the flaky ${word} clock test.`,
      `Done: the ${word} clock test is green.`
    );
  }
  for (const word of WORDS) {
    await seedAgentThread({ body: `What is the ${word} rollout's status?`, replies: ["Green."] });
  }
  // Every write above has answered; the asks and the decision blocks are listed once the server
  // has indexed them, so the loads wait for that rather than reading a list still filling.
  await expect
    .poll(async () => {
      const asks = await getInbox();
      return {
        approvals: asks.filter((ask) => ask.kind === "approval").length >= WORDS.length,
        decisions: asks.filter((ask) => ask.block_id != null).length >= WORDS.length,
      };
    })
    .toEqual({ approvals: true, decisions: true });
}

/** One cold load: a new context with the HTTP cache off, recorded for `RECORD_MS`. A held load
 *  (`hold`) holds each of the Inbox's reads `HOLD_MS` before it lets it go, and `held` counts the
 *  reads it held. */
async function coldLoad(
  context: BrowserContext,
  path: string,
  hold: boolean
): Promise<{ held: number; landed: URL; records: ColdLoadRecord[] }> {
  await context.addInitScript(recordColdLoad, { clone: CLONE });
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
  let held = 0;
  if (hold) {
    // The Inbox's own read, the one Inbox read in its list form (`readMyInbox`).
    await page.route(inboxRead, async (route) => {
      held += 1;
      // The hold is the measured condition: the Inbox read answers `HOLD_MS` late, as a slow
      // server answers it.
      await page.waitForTimeout(HOLD_MS);
      await route.continue();
    });
  }
  const started = Date.now();
  await page.goto(path, { waitUntil: "commit" });
  // The recording window is the measurement: every add, removal, paint and read in the
  // `RECORD_MS` after the navigation starts is kept.
  await page.waitForTimeout(Math.max(0, RECORD_MS - (Date.now() - started)));
  const records = await page.evaluate(() => window.__inboxColdLoad ?? []);
  // A thread read still held as the load ends is let go with its page.
  await page.unrouteAll({ behavior: "ignoreErrors" });
  return { held, landed: new URL(page.url()), records };
}

// A run that names no count skips the rows here, before any fixture of theirs runs.
test.skip(LOADS < 1, "Set DISPATCH_E2E_COLD_LOADS to the number of cold loads of each view");

for (const view of VIEWS) {
  // SLOW(>=2s): the seed of fifty rows, then DISPATCH_E2E_COLD_LOADS cold loads of eight seconds
  // each.
  test(`a cold load of ${view.path} draws each painted element once`, async ({
    browser,
  }, testInfo) => {
    test.skip(testInfo.project.name !== "chromium", "Element Timing is Chromium's alone");
    test.setTimeout(120_000 + LOADS * (RECORD_MS + 5_000));
    await seedEveryType();
    const file = testInfo.outputPath(`${view.path.replace(/[^a-z]+/g, "-")}.jsonl`);
    const failures: string[] = [];
    for (let load = 1; load <= LOADS; load++) {
      const context = await asUser(browser, "alice", { viewport: VIEWPORT });
      try {
        const hold = load % 2 === 0;
        const { held, landed, records } = await coldLoad(context, view.path, hold);
        const address = `${landed.pathname}${landed.search}`;
        const painted = paintsOf(records).filter((paint) => paint.row !== null);
        const types = [...new Set(painted.map((record) => record.type))];
        const redraws = redrawsOf(records);
        const emptyFirst = emptyThenRow(records);
        const line = {
          address,
          emptyThenRow: emptyFirst?.empty ?? null,
          held,
          hold,
          load,
          records,
          redraws,
        };
        appendFileSync(file, `${JSON.stringify(line)}\n`);
        // The page applies the filter its address names, and paints a row of that type and of
        // no other. It writes the selected row into the address too (`?item=`), so only the path
        // and the type are read.
        if (landed.pathname !== "/" || landed.searchParams.get("type") !== view.query) {
          failures.push(`load ${load}: landed on ${address}`);
        }
        if (hold && held === 0) failures.push(`load ${load}: held no Inbox read`);
        if (painted.length === 0) failures.push(`load ${load}: painted no row`);
        const allowed: readonly (string | null)[] | undefined = view.types;
        if (allowed !== undefined && types.some((type) => !allowed.includes(type))) {
          failures.push(`load ${load}: painted rows of ${types.join(", ")}`);
        }
        if (redraws.length > 0) {
          failures.push(`load ${load}: ${redraws.length} redrawn, ${JSON.stringify(redraws[0])}`);
        }
        if (emptyFirst !== undefined) {
          const { empty, row } = emptyFirst;
          failures.push(
            `load ${load}: painted the empty state at ${empty.rt} and then a row at ${row.rt}`
          );
        }
      } finally {
        await context.close();
      }
    }
    await testInfo.attach("records", { contentType: "application/x-ndjson", path: file });
    expect(failures).toEqual([]);
  });
}
