import {
  aboveByLowerBound,
  exactBoundObservation,
  inboxJudged,
  inboxProvenance,
  leftBeforeTarget,
  summarizeInbox,
} from "./expert-path-inbox-open";
import {
  assetPattern,
  commitPattern,
  DAY,
  fail,
  inWindow,
  parseJSON,
  record,
  stamp,
} from "./expert-path-inputs";
import { projectMissedPaint, projectMovedIntoView } from "./expert-path-paint-records";
import {
  COHORTS,
  type Cohort,
  type InboxEvent,
  type InboxRepair,
  type InboxReport,
  MINIMUM,
  OVER_BOUND,
  PER_BUILD_LABEL,
  PRIMARY,
  type ReportRow,
  STEPS,
  UNATTRIBUTED_BUILD,
} from "./expert-path-schema";

const HEADING = "## Inbox open production verdict";
const FENCE = "```inbox-open-evidence";
const figure = (value: unknown) =>
  value === undefined
    ? "not available"
    : value === OVER_BOUND
      ? "over 15 s"
      : value === "unbounded"
        ? "unknown or over bound"
        : typeof value === "object" && value !== null && "atLeast" in value
          ? `at least ${value.atLeast} ms`
          : `${value} ms`;

function inboxSpeed(report: InboxReport): "pass" | "miss" | "unknown" | "pending" {
  const speeds = COHORTS.map((cohort) => report.cohorts[cohort].speed);
  if (speeds.includes("miss")) return "miss";
  if (speeds.includes("unknown")) return "unknown";
  if (speeds.includes("pending")) return "pending";
  return "pass";
}

const TARGET = STEPS["inbox-open"].target;

const BEFORE_PAINT = "before Chromium painted an element in view out of view";

/** A missing observation's page record, in one line: the check that kept its open from a native
 *  paint, the entries by the check each stopped at, its lower bound, the reader's scroll and
 *  resize, and a scroll the page could not tell from its own, each said to be no cause where it
 *  came before the out-of-view paint, whether its reader left it, and what the verdict does with
 *  it. */
function missedPaintLine(event: InboxEvent, md: (text: string) => string): string[] {
  const missed = event.missedPaint;
  if (missed === undefined) return [];
  const checks = Object.entries(missed.checks)
    .map(([check, count]) => `${check} ${count}`)
    .join(", ");
  const unpainted = missed.unpainted.length + (missed.unpainted_more ?? 0);
  const moved =
    missed.moved_unpainted === undefined
      ? ""
      : `, ${missed.moved_unpainted.length + (missed.moved_unpainted_more ?? 0)} of them moved into view by the page's layout in a frame that painted no entry of the open`;
  const changes = missed.changes.length + (missed.changes_more ?? 0);
  const { ms, hold, kept_view } = missed.lower_bound;
  const { ambiguous_scroll, reader_resize, reader_scroll } = missed;
  const scroll =
    reader_scroll === undefined
      ? ""
      : reader_scroll.before_paint === true
        ? ` The reader scrolled ${reader_scroll.at_ms} ms after the press, ${BEFORE_PAINT}, so that scroll is no cause.`
        : ` The reader scrolled before completion, ${reader_scroll.at_ms} ms after the press.`;
  const resize =
    reader_resize === undefined
      ? ""
      : reader_resize.before_paint === true
        ? ` The reader resized the window ${reader_resize.at_ms} ms after the press, ${BEFORE_PAINT}, so that resize is no cause.`
        : ` The reader resized the window before completion, ${reader_resize.at_ms} ms after the press.`;
  const ambiguous =
    ambiguous_scroll === undefined
      ? ""
      : ambiguous_scroll.before_paint === true
        ? ` A scroll ${ambiguous_scroll.at_ms} ms after the press could not be told from the page's own (${ambiguous_scroll.limit}); it came ${BEFORE_PAINT}, so it is no cause.`
        : ` A scroll before completion, ${ambiguous_scroll.at_ms} ms after the press, could not be told from the page's own (${ambiguous_scroll.limit}).`;
  const left =
    missed.left === undefined
      ? ""
      : `Its reader left it ${missed.left.holding ? `while ${hold} still held` : "once its result was complete"}`;
  const counted = leftBeforeTarget(event, TARGET)
    ? `${left}, at or before the ${TARGET} ms target, so it is out of the population.`
    : `${left === "" ? "" : `${left}. `}${
        event.provenance === "pre-repair"
          ? "It is a known pre-repair open, so neither its lower bound nor its time decides anything."
          : !aboveByLowerBound(event, TARGET)
            ? "Its time is unknown."
            : event.provenance === "unknown"
              ? `Its provenance is uncertain, so its lower bound counts it above the ${TARGET} ms target only in the miss-favouring p90; its time is unknown.`
              : `Its lower bound counts it above the ${TARGET} ms target in the p90 verdict only; its time is unknown.`
      }`;
  return [
    `Inbox missing observation ${md(event.id)}: the watch's last pass, ${missed.checked_ms} ms after the press, stopped at ${missed.incomplete}, with ${missed.targets} visible timed targets, ${unpainted} unpainted${moved}. Entries by check: ${checks || "none"}. Lower bound: ${ms} ms, at the release of ${hold}, which ${kept_view ? "kept that part of the view from being shown" : "only delayed the mark"}.${scroll}${resize}${ambiguous} Target changes: ${changes}. ${counted}`,
  ];
}

function inboxVerdictLines(report: InboxReport): string[] {
  return COHORTS.map((cohort) => {
    const row = report.cohorts[cohort];
    return `Inbox open ${cohort} verdict: ${row.verdict}. Judged: ${row.judged}; native: ${row.native}; bound: ${row.bound}; measured p90: ${figure(row.measuredP90)}; pass-favouring p90: ${figure(row.favourableP90)}; miss-favouring p90: ${figure(row.unfavourableP90)}; speed condition: ${row.speed}.`;
  });
}

function lowerBoundLines(report: InboxReport): string[] {
  return COHORTS.map((cohort) => {
    const row = report.cohorts[cohort];
    const eligible = row.total - row.preRepair;
    return `Inbox open ${cohort} lower bounds and view changes: ${row.byLowerBound} missing observations over ${TARGET} ms by their lower bound, counted above the target in the p90 verdict only; ${row.readerScroll} of ${eligible} eligible opens scrolled by the reader before completion, ${row.readerResize} of ${eligible} resized by the reader before completion and ${row.ambiguousScroll} of ${eligible} scrolled in a way the page could not tell from its own, each with unknown time.`;
  });
}

function creditedLine(report: InboxReport, cohort: Cohort): string {
  const row = report.cohorts[cohort];
  return `Inbox open ${cohort} credited ends: ${row.credited} of ${row.native} native ends took their time from the frame whose layout moved an element painted out of view into view, and each counts as a native end.`;
}

function leftLine(report: InboxReport, cohort: Cohort): string {
  return `Inbox open ${cohort} opens left before the target: ${report.cohorts[cohort].leftBeforeTarget} missing observations their reader left while a hold still held, at or before ${TARGET} ms after the press, each out of the population.`;
}

export function renderInboxReport(report: InboxReport, md: (text: string) => string): string[] {
  const { repair, window } = report;
  return [
    HEADING,
    "",
    ...inboxVerdictLines(report),
    ...lowerBoundLines(report),
    ...COHORTS.map((cohort) => creditedLine(report, cohort)),
    ...COHORTS.map((cohort) => leftLine(report, cohort)),
    `Inbox open speed condition: ${inboxSpeed(report)}.`,
    "",
    `Repair ${repair.commit}; first serving throughout at ${stamp(repair.since)}. [Serving metadata](<${repair.proof}>). Fixed UTC window: ${stamp(window.from)} to ${stamp(window.to)}.`,
    `Repair of ${md(repair.cause.cause)}. [Earlier failed or unknown record](<${repair.cause.record}>). [Cause evidence](<${repair.cause.evidence}>).`,
    ...repair.previous.map(
      (prior) =>
        `Earlier Inbox window ${stamp(prior.from)} to ${stamp(prior.to)}; repair ${prior.repair}; verdict ${md(prior.verdict)}. [Original record](<${prior.record}>).`
    ),
    ...repair.assets.map(
      (asset) =>
        `Client asset ${md(asset.browser)}: ${asset.containsRepair === true ? "repair ancestry proved" : asset.containsRepair === false ? "known pre-repair" : "incomplete provenance"}; commit ${asset.commit ?? "unknown"}; build-record SHA-256 ${asset.buildRecordSha256 ?? "unknown"}.${asset.buildEvidence === undefined ? "" : ` [Independent build evidence](<${asset.buildEvidence}>).`}`
    ),
    "Client build-record digests, exact asset membership and commit ancestry qualify assets independently of server serving intervals. Release-proof URLs alone qualify no client asset. Tabs loaded before an unrelated roll remain in the fixed window.",
    ...COHORTS.map((cohort) => {
      const row = report.cohorts[cohort];
      return `Inbox open ${cohort} accounting: total ${row.total}; known pre-repair ${row.preRepair}; uncertain provenance: ${row.uncertain}; unknown time ${row.unknownTime}; missing observations ${row.missing}; unsupported-browser estimates ${row.unsupported}; unusable own timing ${row.unusable}; server split unknown ${row.withoutServer}; unexplained bounds ${row.unexplainedBounds}; owner-list comment reads ${row.ownerListReads}. Uncertainty categories can overlap; each event is assigned once in the joint computation.`;
    }),
    ...report.assets.flatMap((asset) =>
      COHORTS.map(
        (cohort) =>
          `Inbox client asset ${md(asset.browser)}, ${cohort}: ${asset.cohorts[cohort].count} judged; median ${figure(asset.cohorts[cohort].median)}; p90 ${figure(asset.cohorts[cohort].p90)}; maximum ${figure(asset.cohorts[cohort].max)}.`
      )
    ),
    ...report.browsers.map(
      (browser) =>
        `Inbox forwarding client ${md(browser.browser)}, page-measured Element Timing support ${browser.support}: ${browser.count} opens.`
    ),
    ...repair.bounds.map(
      (bound) =>
        `Inbox bound ${md(bound.event)}: ${md(bound.classification)}. [Exact event evidence](<${bound.evidence}>).`
    ),
    ...report.events.flatMap((event) => missedPaintLine(event, md)),
    ...repair.external.map(
      (cause) =>
        `Inbox external alternative, ${md(cause.cohort)}: ${md(cause.cause)}; owner ${md(cause.owner)}; why this tree cannot change it: ${md(cause.whyUnchangeable)}. [Latency evidence](<${cause.evidence}>). [Ownership and unchangeability evidence](<${cause.unchangeableEvidence}>). This is an alternative for that cohort's numeric miss, not a met target.`
    ),
    "Native paints, credited ends among them, and actual bounds are judged. Missing observations and valid unsupported-browser estimates have unknown result time; a missing observation's lower bound, whatever its page's support, places it above the 200 ms target only where its hold kept the view from being shown past it. A missing observation its reader left while a hold still held, at or before 200 ms after the press, is no open of the population and counts only on its own line. Unknown eligibility and timing are assigned jointly, once per event. The two p90 assignments bracket the 200 ms pass/fail decision, not the numerical extrema of every optional subset. Fewer than 20 judged events or no native draw leaves the result pending. RUM browser/version fields describe the forwarding client; they cannot identify a person's browser or platform or establish browser shares. The page's support field is independent of whether this open supplied a paint; absent or invalid support is unknown, not loss of a valid native time. Measurement limitations are never external latency causes. Press-to-request-start and frame-estimate diagnostics decide nothing. Unjoined whole-press timing stays counted, with no invented server sample. Other expert-path steps retain their own rules; they are not this production verdict.",
    "",
    FENCE,
    JSON.stringify({ repair, window, events: report.events }),
    "```",
    "",
  ];
}

export function readInboxRecord(
  markdown: string,
  validEvidence: (url: string) => boolean
): InboxReport | undefined {
  const blocks = [...markdown.matchAll(/```inbox-open-evidence\s*\n([\s\S]*?)\n```/g)];
  if (!markdown.includes(HEADING) && blocks.length === 0) return;
  if (blocks.length !== 1) fail("Inbox open record needs exactly one event evidence block.");
  const raw = record(parseJSON(blocks[0]?.[1] ?? "", "Inbox open record evidence"));
  const repair = record(raw?.repair);
  const window = record(raw?.window);
  if (
    !repair ||
    !window ||
    !Array.isArray(raw?.events) ||
    !Array.isArray(repair.assets) ||
    !Array.isArray(repair.bounds) ||
    !Array.isArray(repair.previous) ||
    !Array.isArray(repair.external)
  )
    fail("Inbox open record has invalid repair or event evidence.");
  const validURL = (value: unknown) => typeof value === "string" && validEvidence(value);
  const cause = record(repair.cause);
  if (!validURL(repair.proof) || !validURL(cause?.record) || !validURL(cause?.evidence))
    fail("Inbox open record lacks repair cause or serving evidence.");
  for (const proof of repair.bounds) {
    const entry = record(proof);
    if (
      !validURL(entry?.evidence) ||
      !["late-content", "missing-observation", "unknown"].includes(String(entry?.classification))
    )
      fail("Inbox open bound lacks exact evidence.");
  }
  const assetIds = new Set<string>();
  for (const value of repair.assets) {
    const asset = record(value);
    if (
      !asset ||
      typeof asset.browser !== "string" ||
      !assetPattern.test(asset.browser) ||
      assetIds.has(asset.browser)
    )
      fail("Inbox open record has invalid client asset evidence.");
    assetIds.add(asset.browser);
    if (
      asset.containsRepair !== undefined &&
      (typeof asset.containsRepair !== "boolean" ||
        typeof asset.commit !== "string" ||
        !commitPattern.test(asset.commit) ||
        !validURL(asset.buildEvidence) ||
        typeof asset.buildRecordSha256 !== "string" ||
        !/^[0-9a-f]{64}$/.test(asset.buildRecordSha256))
    )
      fail("Inbox open record declares proven provenance without independent build evidence.");
  }
  for (const proof of repair.external) {
    const entry = record(proof);
    if (
      entry?.kind !== "external-latency" ||
      !validURL(entry.evidence) ||
      !validURL(entry.unchangeableEvidence) ||
      typeof entry.owner !== "string" ||
      entry.owner.trim() === "" ||
      typeof entry.whyUnchangeable !== "string" ||
      entry.whyUnchangeable.trim() === ""
    )
      fail("Inbox open external alternative lacks external latency or unchangeability evidence.");
  }
  if (typeof window.from !== "number" || typeof window.to !== "number" || window.to <= window.from)
    fail("Inbox open record has an invalid UTC window.");
  if (
    typeof repair.since !== "number" ||
    !Number.isSafeInteger(repair.since) ||
    window.from !== Math.ceil(repair.since / DAY) * DAY ||
    window.to % DAY !== 0 ||
    window.to - window.from > 7 * DAY
  )
    fail("Inbox open record resets the repair's fixed UTC window.");
  const resolvedRepair = repair as unknown as InboxRepair;
  const ids = new Set<string>();
  const events: InboxEvent[] = [];
  for (const value of raw.events) {
    const event = record(value);
    if (
      !event ||
      typeof event.id !== "string" ||
      ids.has(event.id) ||
      typeof event.at !== "number" ||
      !inWindow(event.at, { from: window.from, to: window.to }) ||
      typeof event.configured !== "boolean" ||
      typeof event.asset !== "string" ||
      typeof event.hasServer !== "boolean" ||
      !["repaired", "pre-repair", "unknown"].includes(String(event.provenance)) ||
      !["native", "bound", "missing", "unsupported", "unusable", "visible-before-bound"].includes(
        String(event.observation)
      ) ||
      (event.observation === "native" &&
        (typeof event.ms !== "number" || !Number.isFinite(event.ms) || event.ms <= 0)) ||
      !["supported", "unsupported", "unknown"].includes(String(event.support))
    )
      fail("Inbox open record has invalid or duplicated event evidence.");
    if (
      (event.observation === "unsupported" && event.support !== "unsupported") ||
      (event.observation === "missing" && event.support === "unsupported")
    )
      fail("Inbox open event's Element Timing support contradicts its observation.");
    if (inboxProvenance(resolvedRepair, event.asset) !== event.provenance)
      fail("Inbox open event eligibility contradicts its asset provenance.");
    if (
      event.observation === "visible-before-bound" &&
      !exactBoundObservation(resolvedRepair.bounds.find((proof) => proof.event === event.id))
    )
      fail("Inbox open bound exception lacks exact visible-before-bound evidence.");
    const { missedPaint: recorded, movedIntoView: credit, ...fields } = event;
    const missedPaint = projectMissedPaint(recorded);
    if (recorded !== undefined && (event.observation !== "missing" || missedPaint === undefined))
      fail("Inbox open event has an invalid missed-paint record.");
    const movedIntoView = projectMovedIntoView(record(credit) ?? {});
    if (credit !== undefined && (event.observation !== "native" || movedIntoView === undefined))
      fail("Inbox open event has an invalid credit record.");
    events.push({
      ...(fields as unknown as InboxEvent),
      ...(missedPaint === undefined ? {} : { missedPaint }),
      ...(movedIntoView === undefined ? {} : { movedIntoView }),
    });
    ids.add(event.id);
  }
  const report = summarizeInbox(
    events,
    repair as unknown as InboxRepair,
    { from: window.from, to: window.to },
    MINIMUM,
    STEPS["inbox-open"].target
  );
  const lines = markdown.split(/\r?\n/).map((line) => line.trim());
  for (const line of inboxVerdictLines(report)) {
    const prefix = line.split(" verdict:")[0];
    if (
      lines.filter((each) => each.startsWith(`${prefix} verdict:`)).length !== 1 ||
      !lines.includes(line)
    )
      fail("Inbox open verdict disagrees with its joint event evidence.");
  }
  for (const line of lowerBoundLines(report)) {
    const prefix = `${line.split(":")[0]}:`;
    const stated = lines.filter((each) => each.startsWith(prefix));
    // A format 7 record can lack the line: its verdict lines carry the decision.
    if (stated.length > 1 || (stated.length === 1 && stated[0] !== line))
      fail("Inbox open lower bounds and view changes disagree with their joint event evidence.");
  }
  for (const cohort of COHORTS) {
    const row = report.cohorts[cohort];
    // A record written before one of these lines lacks it, and has none of what it counts.
    for (const [line, count, what] of [
      [creditedLine(report, cohort), row.credited, "credited ends"],
      [leftLine(report, cohort), row.leftBeforeTarget, "opens left before the target"],
    ] as const) {
      const stated = lines.filter((each) => each.startsWith(`${line.split(":")[0]}:`));
      if (stated.length > 1 || (stated.length === 1 ? stated[0] !== line : count > 0))
        fail(`Inbox open ${what} disagree with their joint event evidence.`);
    }
  }
  if (!lines.includes(`Inbox open speed condition: ${inboxSpeed(report)}.`))
    fail("Inbox open speed condition disagrees with its cohort evidence.");
  return report;
}

export function validateInboxRows(
  rows: readonly Pick<
    ReportRow,
    "step" | "part" | "cohort" | "count" | "p90" | "build" | "window"
  >[],
  report: InboxReport
): void {
  for (const row of rows) {
    if (
      row.step !== "inbox-open" ||
      row.build === UNATTRIBUTED_BUILD ||
      PER_BUILD_LABEL.test(row.build)
    )
      continue;
    const events = report.events.filter((event) => row.cohort === "all" || event.configured);
    if (row.window.from !== report.window.from || row.window.to !== report.window.to)
      fail("Inbox open row uses another window than its evidence.");
    if (row.part === PRIMARY) {
      const judged = events.filter(inboxJudged);
      if (row.count !== judged.length || row.p90 !== report.cohorts[row.cohort].measuredP90)
        fail("Inbox open whole-step row drops or changes judged events.");
    }
    if (row.part.startsWith("Server GET ")) {
      const count = events.filter(
        (event) =>
          event.provenance === "repaired" &&
          event.hasServer &&
          event.serverPart === row.part &&
          event.observation !== "unusable"
      ).length;
      if (row.count !== count) fail("Inbox open server split invents or drops joined evidence.");
    }
  }
}
