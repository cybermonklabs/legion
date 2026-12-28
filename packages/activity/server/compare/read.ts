import {
  type Comparison,
  type ComparisonRequest,
  checkRequest,
  compare,
  type Design,
  design,
  type MeasureResult,
  type Method,
  notFinite,
  periods,
  type RouteNumber,
  reasonOf,
  type Selection,
  type SelectionRequest,
  type WindowNumbers,
} from "./method";

/**
 * One source of the item answer (API design, `sources`): when the server read the store for it,
 * the newest publication it read for the window, the instant of that publication, and why it is
 * behind.
 */
export interface ItemSource {
  observed_at: string | null;
  version: string | null;
  published_at: string | null;
  reason: string | null;
}

/**
 * The item answer's sources: the five of its contract, and any other it sends. The comparison reads
 * the session records, the model calls and the merge facts, and passes each source on as it came.
 */
export interface ItemSources {
  sessions: ItemSource;
  calls: ItemSource;
  merges: ItemSource;
  grades: ItemSource;
  record: ItemSource;
  [source: string]: ItemSource;
}

export interface PartReason {
  part: string;
  reason: string;
}

/**
 * The parts of a time split as the item route gives them, in ms. `work` is always there, null when
 * it is unknown, with its reason in the `parts_unknown` beside these parts.
 */
export interface ItemParts {
  work: number | null;
  [part: string]: number | null;
}

/**
 * One tool class: `ms` is the open time of its calls; `work_ms` is its share of the tool work, null
 * with `tools_work_unknown` when the session hours do not give it.
 */
export interface ToolTime {
  class: string;
  ms: number;
  work_ms: number | null;
  starts: number;
}

/**
 * The members of the experiment item route's answer that the comparison reads (API design, "The
 * experiment routes: the agreed contract" and "The comparison").
 */
export interface ItemNumbers {
  delivered: { proofs: number | null; reason: string | null };
  total: {
    open_ms: number | null;
    open_ms_unknown: string | null;
    parts: ItemParts;
    parts_unknown: PartReason[];
    parts_may_include: PartReason[];
    /** `tools_unknown` says when the list misses some sessions' calls. */
    tools: ToolTime[];
    tools_unknown: string | null;
    tools_work_unknown: string | null;
  };
  roles: { role: string; parts: ItemParts; parts_unknown: PartReason[] }[];
  cost: { usd: number | null; usd_unknown: string | null };
  sources: ItemSources;
}

/** Reads the item route for one experiment value (`<KEY>/experiment:<id>` or `<id>`) and window. */
export type ReadItem = (ref: string, from: number, to: number) => Promise<ItemNumbers>;

/**
 * One role's work in a window, from the item route's `roles[]` (API design, "The comparison"):
 * `work_ms` is the role's part `work`, and `work_ms_reason` names why it is unknown or was read
 * short, as `work_ms_reason` does for the window's work.
 */
export interface RoleAnswer {
  role: string;
  work_ms: number | null;
  work_ms_reason: string | null;
}

/**
 * One window's numbers and the inputs of its shares, as the item route gives them for the same
 * experiment and hours, with the window's own sources (API design, "The comparison"). Each
 * `*_reason` beside a number is null when its number is known and its source was read through the
 * window's end; otherwise it holds each reason: first the source's short read, then the item
 * route's reason when the number is null. `open_ms_reason`, `parts_reason` and `tools_reason` name
 * only a source read to an earlier time: the reason of a null agent time, a null part or an unknown
 * tool list stays in `open_ms_unknown`, `parts_unknown` and `tools_unknown`, as the item route gives
 * it. `parts_unknown` gives each null part of `parts` with its reason, and `roles` each role's work.
 */
export interface WindowAnswer {
  from: string;
  to: string;
  proofs: number | null;
  proofs_reason: string | null;
  work_ms: number | null;
  work_ms_reason: string | null;
  usd: number | null;
  usd_reason: string | null;
  open_ms: number | null;
  open_ms_unknown: string | null;
  open_ms_reason: string | null;
  parts: ItemParts;
  parts_unknown: PartReason[];
  parts_reason: string | null;
  parts_may_include: PartReason[];
  tools: ToolTime[];
  tools_unknown: string | null;
  tools_work_unknown: string | null;
  tools_reason: string | null;
  roles: RoleAnswer[];
  sources: ItemSources;
}

/** A period has the members of its selection's whole window. */
export type PeriodAnswer = WindowAnswer;

export interface SelectionAnswer extends WindowAnswer {
  experiment: string;
  periods: PeriodAnswer[];
}

export interface ComparisonAnswer {
  method: Method;
  form: Comparison["form"];
  change_at: string | null;
  selections: [SelectionAnswer, SelectionAnswer];
  measures: MeasureResult[];
}

const iso = (ms: number) => new Date(ms).toISOString().replace(".000Z", "Z");

/**
 * A reason as the item route gives it: empty text, text of spaces only, and anything other than text
 * are no reason (framework, "The verdict").
 */
const given = (reason: unknown): string | null =>
  typeof reason === "string" && reason.trim() !== "" ? reason : null;

/**
 * Why a source does not cover a window: it was never read, its time of reading is missing or is not
 * a time, or it was read before the window's end. A source read at or after the window's end covers
 * it, however old.
 */
function behind(source: ItemSource | undefined, to: number, what: string): string | null {
  const at = source?.observed_at;
  const read = typeof at === "string" ? Date.parse(at) : Number.NaN;
  if (read >= to) return null;
  const state =
    at === null
      ? "are never read"
      : at === undefined
        ? "come with no time of reading"
        : Number.isNaN(read)
          ? `come with a time of reading that is not a time, ${JSON.stringify(at)}`
          : `are read only through ${at}`;
  const note = given(source?.reason);
  return `The ${what} ${state}${note === null ? "" : `: ${note}`}.`;
}

/**
 * A number as the item route gives it, for `what`: known when it is a finite number; else null.
 * Given as null or left out, its reason is the route's reason, or a fixed text when the route gives
 * none; given as any other value, such as Infinity, a text or true, its reason is `notFinite`
 * (framework, "The verdict").
 */
function routeNumber(
  n: number | null | undefined,
  reason: string | null | undefined,
  what: string
): RouteNumber {
  if (typeof n === "number" && Number.isFinite(n)) return { value: n, unknown: null };
  if (n !== null && n !== undefined)
    return {
      value: null,
      unknown: notFinite(what, n),
    };
  return {
    value: null,
    unknown: given(reason) ?? `The item route gives no ${what} and no reason.`,
  };
}

/** A tool flag of the item route: null, its reason, or `fixed` when it is set with no reason. */
const flag = (reason: string | null | undefined, fixed: string) =>
  reason === null || reason === undefined ? null : (given(reason) ?? fixed);

/**
 * One window of the item answer, read once: its numbers for the measures and its numbers as the
 * answer shows them. Each number stays as read when it is a finite number, else it is null, with
 * the reason the item route gives (a fixed text when the route gives none, or an empty one, so that
 * no null number goes without a reason), and with the short read of its source: the session records
 * give the agent time open, the parts, the tools and each role's work; the model calls the cost;
 * and the merge facts the delivered proofs. A note of the item route beside a known number is not
 * its reason; the answer still shows the agent time's note in `open_ms_unknown`, as the route sends
 * it. A tool item whose `work_ms` is not a finite number is unknown, never 0, and a class's unknown
 * tool work with no reason leaves the classes' sum unknown, so no tool share is known. A tool flag
 * that the route sets with an empty reason gets a fixed text.
 */
function windowOf(answer: ItemNumbers, from: number, to: number) {
  const { delivered, total, cost, sources } = answer;
  const sessions = behind(sources.sessions, to, "session records");
  const calls = behind(sources.calls, to, "model calls");
  const merges = behind(sources.merges, to, "merge facts");
  const partReason = (part: string) => total.parts_unknown.find((u) => u.part === part)?.reason;
  const work = routeNumber(total.parts.work, partReason("work"), "agent work");
  const parts = Object.entries(total.parts).map(([part, ms]): [string, RouteNumber] => [
    part,
    part === "work" ? work : routeNumber(ms, partReason(part), `time for the part ${part}`),
  ]);
  const roles = answer.roles.map((r): [string, RouteNumber] => [
    r.role,
    routeNumber(
      r.parts.work,
      r.parts_unknown.find((u) => u.part === "work")?.reason,
      `work for the role ${r.role}`
    ),
  ]);
  const toolWork = (t: ToolTime) =>
    routeNumber(t.work_ms, null, `tool work for the class ${t.class}`);
  const nullWork = total.tools.find((t) => toolWork(t).value === null);
  const toolsUnknown = flag(
    total.tools_unknown,
    "The item route gives no complete tool list and no reason."
  );
  const workUnknown = flag(
    total.tools_work_unknown,
    "The item route gives no tool work by class and no reason."
  );
  const toolWorkUnknown =
    workUnknown ?? (nullWork === undefined ? null : toolWork(nullWork).unknown);
  const measured: WindowNumbers = {
    from,
    to,
    proofs: {
      ...routeNumber(delivered.proofs, delivered.reason, "delivered proofs"),
      short: merges,
    },
    usd: { ...routeNumber(cost.usd, cost.usd_unknown, "model cost"), short: calls },
    openMs: {
      ...routeNumber(total.open_ms, total.open_ms_unknown, "agent time"),
      short: sessions,
    },
    parts: { ms: new Map(parts), short: sessions },
    tools: {
      ms: new Map(total.tools.map((t) => [t.class, toolWork(t).value ?? 0])),
      unknown: toolsUnknown ?? toolWorkUnknown,
      short: sessions,
    },
    roleWork: { ms: new Map(roles), short: sessions },
  };
  const shown: WindowAnswer = {
    from: iso(from),
    to: iso(to),
    proofs: measured.proofs.value,
    proofs_reason: reasonOf(measured.proofs, "delivered proofs"),
    work_ms: work.value,
    work_ms_reason: reasonOf({ ...work, short: sessions }, "agent work"),
    usd: measured.usd.value,
    usd_reason: reasonOf(measured.usd, "model cost"),
    open_ms: measured.openMs.value,
    open_ms_unknown:
      measured.openMs.value === null ? measured.openMs.unknown : given(total.open_ms_unknown),
    open_ms_reason: sessions,
    parts: { ...total.parts, ...Object.fromEntries(parts.map(([part, n]) => [part, n.value])) },
    parts_unknown: parts.flatMap(([part, n]) =>
      n.unknown === null ? [] : [{ part, reason: n.unknown }]
    ),
    parts_reason: sessions,
    parts_may_include: total.parts_may_include,
    tools: total.tools.map((t) => (toolWork(t).value === t.work_ms ? t : { ...t, work_ms: null })),
    tools_unknown: toolsUnknown,
    tools_work_unknown: toolsUnknown === null ? toolWorkUnknown : workUnknown,
    tools_reason: sessions,
    roles: roles.map(([role, n]) => ({
      role,
      work_ms: n.value,
      work_ms_reason: reasonOf({ ...n, short: sessions }, `work for the role ${role}`),
    })),
    sources,
  };
  return { measured, shown };
}

/**
 * Reads both selections from the item route, the whole window and each of its 4 periods (10
 * reads), and compares them under the design `d`. Every number of a selection or a period is the
 * item route's number for the same experiment and window. A request that `checkRequest` refuses is
 * refused before any read.
 */
export async function readComparison(
  readItem: ReadItem,
  request: ComparisonRequest,
  d: Design = design
): Promise<ComparisonAnswer> {
  checkRequest(request);
  const read = async (s: SelectionRequest) => {
    const step = (s.to - s.from) / periods;
    const window = async (from: number, to: number) =>
      windowOf(await readItem(s.ref, from, to), from, to);
    const [whole, parts] = await Promise.all([
      window(s.from, s.to),
      Promise.all(
        Array.from({ length: periods }, (_, i) =>
          window(s.from + i * step, s.from + (i + 1) * step)
        )
      ),
    ]);
    const selection: Selection = {
      ref: s.ref,
      whole: whole.measured,
      periods: parts.map((p) => p.measured),
    };
    const { sources, ...shownWhole } = whole.shown;
    const answer: SelectionAnswer = {
      experiment: s.ref,
      ...shownWhole,
      periods: parts.map((p) => p.shown),
      sources,
    };
    return { selection, answer };
  };
  const [a, b] = await Promise.all([read(request.baseline), read(request.compared)]);
  const result = compare(
    { baseline: a.selection, compared: b.selection, changeAt: request.changeAt },
    d
  );
  return {
    method: result.method,
    form: result.form,
    change_at: request.changeAt === null ? null : iso(request.changeAt),
    selections: [a.answer, b.answer],
    measures: result.measures,
  };
}
