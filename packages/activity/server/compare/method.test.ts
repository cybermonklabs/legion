import { describe, expect, test } from "bun:test";
import {
  type Comparison,
  type ComparisonInput,
  compare,
  type Design,
  design,
  type MeasureResult,
  type RouteNumber,
  type Selection,
  type SourceNumber,
  type Split,
  type WindowNumbers,
} from "./method";

// Every expected value here is worked by hand from the method in the framework (section "The
// comparison") and the API design ("The comparison"): proofs per agent hour = delivered proofs /
// hours of agent work; proofs per dollar = delivered proofs / model cost; a part's share and a tool
// class's share = its time / the agent time open in the window; a role's share = its working time
// / the whole working time; the spread = the largest period value less the smallest, over the 4
// periods of the before selection (or the larger of the two selections' ranges with no change
// time); real only when |compared - baseline| > margin x spread (a margin of 1 unless a test says
// otherwise); a comparison period that starts before the change, or a before selection that ends
// after it, blocks every measure; the proof rates need at least 20 delivered proofs per selection
// before and after a change, 40 with two selections; each time-split measure needs its own
// smallest agent time open in each selection, and with none it is not verifiable; a
// null input, or one whose source was read only to a time before the window's end, is not
// verifiable with its reasons, the short read first, never 0; a spread of 0, the same value in
// each period of each selection that gives the spread, is not verifiable.

const hour = 3_600_000;
const t0 = Date.parse("2026-12-27T00:00:00Z");

/**
 * A window's numbers in these tests, each as the item route gives it: a null number comes with its
 * reason in `*Reason`, and a known one with none. `proofsShort`, `usdShort` and `sessionsShort` give
 * the short read of the merge facts, the model calls and the session records (the agent time, the
 * parts, the tools and the roles' work). `work` (ms) is the part `work`, the one number for the
 * whole working time; a fixture gives it there or in `parts`, never both. `tools` gives each tool
 * class's tool work, and `toolsReason` why it is not known.
 */
type Numbers = {
  proofs?: number | null;
  proofsReason?: string | null;
  proofsShort?: string;
  usd?: number | null;
  usdReason?: string | null;
  usdShort?: string;
  openMs?: number | null;
  openReason?: string | null;
  sessionsShort?: string;
  work?: number;
  parts?: Split;
  tools?: Record<string, number>;
  toolsReason?: string;
  roleWork?: Split;
};

/** A number as the route gives it: a null takes its reason, and a known number takes none. */
function given(value: number | null, reason: string | null | undefined): RouteNumber {
  if (value === null) {
    if (typeof reason !== "string") throw new Error("A fixture gives a null with its reason.");
    return { value, unknown: reason };
  }
  if (typeof reason === "string") throw new Error("A fixture gives a known number no reason.");
  return { value, unknown: null };
}

function sourced(
  value: number | null,
  reason: string | null | undefined,
  short?: string
): SourceNumber {
  return { ...given(value, reason), short: short ?? null };
}

function split(ms: Record<string, number | null>, reasons: Record<string, string> = {}): Split {
  return {
    ms: new Map(
      Object.entries(ms).map(([name, n]): [string, RouteNumber] => [name, given(n, reasons[name])])
    ),
    short: null,
  };
}

/**
 * A window of `hours` hours. Unless the test says otherwise, each hour holds 5 delivered proofs,
 * $250, 12.5 h of agent time open, 10 h of work and 2.5 h of waiting, and the implementer's 6.25 h
 * and the reviewer's 3.75 h of the work. So a 4-hour whole holds 20 proofs, $1,000, 50 h open, 40 h
 * of work, 10 h of waiting, and 25 h and 15 h by role.
 */
function window(from: number, hours: number, n: Numbers = {}): WindowNumbers {
  if (n.work !== undefined && n.parts !== undefined)
    throw new Error("A fixture gives the work in `work` or in `parts`, not in both.");
  const short = n.sessionsShort ?? null;
  const parts =
    n.parts ?? split({ work: n.work ?? 10 * hour * hours, waiting: 2.5 * hour * hours });
  const roleWork =
    n.roleWork ?? split({ implementer: 6.25 * hour * hours, reviewer: 3.75 * hour * hours });
  return {
    from,
    to: from + hours * hour,
    proofs: sourced(n.proofs === undefined ? 5 * hours : n.proofs, n.proofsReason, n.proofsShort),
    usd: sourced(n.usd === undefined ? 250 * hours : n.usd, n.usdReason, n.usdShort),
    openMs: sourced(
      n.openMs === undefined ? 12.5 * hour * hours : n.openMs,
      n.openReason,
      n.sessionsShort
    ),
    parts: { ...parts, short },
    tools: { ms: new Map(Object.entries(n.tools ?? {})), unknown: n.toolsReason ?? null, short },
    roleWork: { ...roleWork, short },
  };
}

/** A 4-hour selection starting at `from`, with its whole window and its four 1-hour periods. */
function selection(from: number, whole: Numbers, periods: Numbers[]): Selection {
  return {
    ref: "EXP/experiment:exp-alpha-02",
    whole: window(from, 4, whole),
    periods: periods.map((p, i) => window(from + i * hour, 1, p)),
  };
}

// 0.4, 0.490, 0.510, 0.6 delivered proofs for each agent hour: the four-period range is 0.2, and the
// range of the middle two periods alone is 0.02 (so a spread from two periods cannot pass for it).
const steadyPeriods: Numbers[] = [
  { proofs: 4, work: 10 * hour },
  { proofs: 5, work: 10.2 * hour },
  { proofs: 5, work: 9.8 * hour },
  { proofs: 6, work: 10 * hour },
];

function measure(result: Comparison, name: string) {
  const found = result.measures.find((m) => m.measure === name);
  if (found === undefined) throw new Error(`no measure ${name}`);
  return found;
}

/** The message of the error that `run` throws; a test fails when it throws none. */
function thrown(run: () => unknown): string {
  try {
    run();
  } catch (error) {
    return (error as Error).message;
  }
  throw new Error("The call threw no error.");
}

/**
 * The 20 parts of the item route's `parts`, in the order of the API design ("The experiment
 * routes: the agreed contract", member `parts`). Tests name them here, apart from any fixture and
 * from the comparison's own list.
 */
const apiParts = [
  "work",
  "model_work",
  "failed_request_in_model",
  "waiting",
  "stalled",
  "interrupted",
  "outside_classifier",
  "residual_gap",
  "unknown",
  "build_wait",
  "ci_wait",
  "merge_queue_wait",
  "person_wait",
  "refused_model_call",
  "failed_model_request",
  "agent_wait",
  "command_wait",
  "idle",
  "interrupted_other",
  "cause_unknown",
];

/** The reason of a part that a window's parts leave out, with no reason of the item route. */
const noPart = (part: string) => `The item route gives no time for the part ${part} and no reason.`;

// The shipped design has an hours minimum only for the share of waiting with two selections, so a
// test that expects a time-split verdict passes `met`: a minimum of 40 h for each time-split measure
// of these tests, in both forms, which each selection here meets (its whole window holds 50 h of
// agent time open unless the test says otherwise). Each of the 20 parts has its share, whether a
// window gives the part or not.
const timeSplit = [
  ...apiParts.map((part) => `part_share:${part}`),
  "tool_share:bash",
  "tool_share:edit",
  "tool_share:read",
  "role_share:implementer",
  "role_share:reviewer",
];
const forty = Object.fromEntries(timeSplit.map((name) => [name, 40]));
const met: Design = {
  ...design,
  smallestOpenHours: { before_after: forty, two_selections: forty },
};

/**
 * The words of a reason, without commas and a final full stop, so that a number, a time or a
 * measure name is one word.
 */
const words = (reason: string | null) =>
  (reason ?? "").split(/[\s,]+/).map((word) => word.replace(/\.$/, ""));

type FormName = "before and after" | "two-selection";

/**
 * A time-split measure with no hours minimum: not verifiable, naming the measure and the form, and
 * saying, in the framework's words (section "The comparison", case 3), that it has no smallest
 * agent time open.
 */
function expectNoMinimum(m: MeasureResult, form: FormName) {
  expect(m.verdict).toBe("not_verifiable");
  expect(words(m.reason)).toContain(m.measure);
  expect(m.reason).toContain(form);
  expect(m.reason).toContain("no smallest agent time open");
}

/**
 * A selection under a measure's minimum: not verifiable, naming that selection and not the other,
 * its number (hours rounded down to 2 places, or proofs), "fewer than" the minimum, and the form.
 */
function expectUnder(
  m: MeasureResult,
  selection: "baseline" | "compared",
  has: string,
  smallest: string,
  form: FormName
) {
  expect(m.verdict).toBe("not_verifiable");
  const named = words(m.reason);
  expect(named).toContain(selection);
  expect(named).not.toContain(selection === "baseline" ? "compared" : "baseline");
  expect(named).toContain(has);
  expect(named).toContain(smallest);
  expect(m.reason).toContain(`fewer than ${smallest}`);
  expect(m.reason).toContain(form);
}

/**
 * Each part of the API design that no window of `result` gives (each but `given`) has its share,
 * unknown in both selections with the fixed reason, and not verifiable. Gives those shares' names.
 */
function expectLeftOut(result: Comparison, given: readonly string[] = ["work", "waiting"]) {
  const left = apiParts.filter((part) => !given.includes(part));
  for (const part of left)
    expect([part, measure(result, `part_share:${part}`)]).toMatchObject([
      part,
      {
        baseline: null,
        baseline_reason: noPart(part),
        compared: null,
        compared_reason: noPart(part),
        verdict: "not_verifiable",
      },
    ]);
  return left.map((part) => `part_share:${part}`);
}

// steadyPeriods with agent time open that varies: 12.4, 12.5, 12.6 and 12.5 h. With the work of
// steadyPeriods (10, 10.2, 9.8 and 10 h) and 2.5 h of waiting in each period, the work share is
// 0.806, 0.816, 0.778 and 0.8, and the waiting share 0.202, 0.2, 0.198 and 0.2. The whole selection
// keeps 40 h of work and 10 h of waiting of 50 h (0.8 and 0.2), so with the same whole in both
// selections each part share is too small to tell when it has a verdict. The role shares vary by
// period because the work does, and are 25/40 and 15/40 in both wholes. The proof rates are those
// of steadyPeriods.
const varyingSplit: Numbers[] = steadyPeriods.map((p, i) => ({
  ...p,
  openMs: ([12.4, 12.5, 12.6, 12.5][i] as number) * hour,
}));

describe("proofs per agent hour", () => {
  test("a difference inside the before selection's range is too small to tell", () => {
    // Periods: 0.4, 0.5, 0.5, 0.6 proofs per agent hour, so the spread is 0.2.
    // Before: 20 / 40 h = 0.5. After: 22 / 40 h = 0.55. |0.05| <= 0.2. From the middle two periods
    // alone the range would be 0.02, smaller than the difference, and the steady pair would read
    // real (the verification's negative control for c-compare).
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 22 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.baseline).toBeCloseTo(0.5, 12);
    expect(m.compared).toBeCloseTo(0.55, 12);
    expect(m.difference).toBeCloseTo(0.05, 12);
    expect(m.spread).toBeCloseTo(0.2, 12);
    expect(m.verdict).toBe("too_small_to_tell");
    expect(m.reason).toBeNull();
  });

  test("a difference larger than the spread is real, and its size is the difference", () => {
    // After: 32 / 40 h = 0.8. Difference 0.3 > spread 0.2.
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 32 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.difference).toBeCloseTo(0.3, 12);
    expect(m.verdict).toBe("real");
  });

  test("a fall larger than the spread is real too", () => {
    // Before periods: 8, 9, 7, 8 proofs in 10 h = 0.8, 0.9, 0.7, 0.8: spread 0.2.
    // Before: 32 / 40 h = 0.8. After: 20 / 40 h = 0.5. Difference -0.3, |-0.3| > 0.2: real.
    const falling = [8, 9, 7, 8].map((proofs) => ({ proofs, work: 10 * hour }));
    const result = compare({
      baseline: selection(t0, { proofs: 32 }, falling),
      compared: selection(t0 + 5 * hour, { proofs: 20 }, falling),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.difference).toBeCloseTo(-0.3, 12);
    expect(m.verdict).toBe("real");
  });

  test("a difference equal to the spread is too small to tell: real needs larger", () => {
    // After: 28 / 40 h = 0.7. Difference 0.2 = spread 0.2.
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 28 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    expect(measure(result, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
  });

  test("a measure with the same value in each before period is not verifiable", () => {
    // 5 proofs in 10 h in every period: 0.5 each, spread 0. After: 32 / 40 h = 0.8. Equal periods
    // give no size for chance (case 5), however large the difference.
    const even = [5, 5, 5, 5].map((proofs) => ({ proofs, work: 10 * hour }));
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, even),
      compared: selection(t0 + 5 * hour, { proofs: 32 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.verdict).toBe("not_verifiable");
    expect(m.reason).toContain("same value");
  });

  test("two selections each flat at a different level are not verifiable, and the reason says that each selection's periods are equal", () => {
    // The framework, case 5: "The spread is 0: in each selection that gives the spread, the measure
    // has the same value in each of its periods." The baseline's periods each hold 10 proofs for
    // each agent hour and the compared selection's 20: the values differ between the selections.
    const flat = (proofs: number) => [0, 1, 2, 3].map(() => ({ proofs, work: hour }));
    const m = measure(
      compare({
        baseline: selection(t0, { proofs: 40, work: 4 * hour }, flat(10)),
        compared: selection(t0 + 5 * hour, { proofs: 80, work: 4 * hour }, flat(20)),
        changeAt: null,
      }),
      "proofs_per_agent_hour"
    );
    expect(m).toEqual({
      measure: "proofs_per_agent_hour",
      baseline: 10,
      baseline_reason: null,
      compared: 20,
      compared_reason: null,
      difference: 10,
      spread: 0,
      spread_reason: null,
      verdict: "not_verifiable",
      reason:
        "The spread is 0: in each selection that gives the spread, the measure has the same value in each of its periods, so the periods give no size for chance.",
    });
  });

  test("no agent work in a window leaves each measure that divides by it not verifiable, because the number it divides by is 0", () => {
    // The proof rate per agent hour and each role's share divide by the agent work, which is 0
    // (case 4): the reason names the work and says that the measure divides by it, which is 0, not
    // that the work is unknown. The roles' own work stays as given (25 h and 15 h).
    const result = compare({
      baseline: selection(t0, { proofs: 20, work: 0 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 22 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    const noWork = "The agent work in the window is 0, and the measure divides by it.";
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.verdict).toBe("not_verifiable");
    expect(m.baseline).toBeNull();
    for (const reason of [m.reason, m.baseline_reason]) expect(reason).toBe(noWork);
    for (const name of ["role_share:implementer", "role_share:reviewer"]) {
      const role = measure(result, name);
      expect([role.baseline, role.baseline_reason]).toEqual([null, noWork]);
    }
  });

  test("no agent time or no model cost in a window leaves each measure that divides by it not verifiable, and says so", () => {
    // The baseline's whole holds 0 ms of agent time open and $0: each part share and tool share
    // divides by the agent time and the proof rate per dollar by the cost, so each of those values
    // is null (case 4). A role share divides by the work, which is known here.
    const result = compare(
      {
        baseline: selection(t0, { openMs: 0, usd: 0, tools: { bash: 4 * hour } }, steadyPeriods),
        compared: selection(t0 + 5 * hour, { tools: { bash: 4 * hour } }, steadyPeriods),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    const cost = "The model cost in the window is 0, and the measure divides by it.";
    expect(measure(result, "proofs_per_dollar")).toMatchObject({
      baseline: null,
      baseline_reason: cost,
      verdict: "not_verifiable",
      reason: cost,
    });
    for (const name of ["part_share:work", "tool_share:bash"])
      expect(measure(result, name)).toMatchObject({
        baseline: null,
        baseline_reason: "The agent time in the window is 0, and the measure divides by it.",
        verdict: "not_verifiable",
      });
    // The role share divides by the work (40 h), not by the agent time: 25 h of 40 h.
    expect(measure(result, "role_share:implementer").baseline).toBe(25 / 40);
  });
});

describe("the change time", () => {
  test("a compared selection that starts before the change is not verifiable, with that reason", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 4 * hour, { proofs: 32 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    for (const m of result.measures) {
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toContain("starts before the change");
    }
    expect(result.form).toBe("before_after");
  });

  test("a before selection that ends after the change is not verifiable, with that reason", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 32 }, steadyPeriods),
      changeAt: t0 + 3.5 * hour,
    });
    for (const m of result.measures) {
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toContain("ends after the change");
    }
  });

  test("when both change checks fail, the compared selection's reason comes first", () => {
    // Baseline 00:00Z to 04:00Z ends after the change at 03:00Z; compared 02:00Z to 06:00Z starts
    // before it. Case 1 comes before case 2.
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 2 * hour, { proofs: 32 }, steadyPeriods),
      changeAt: t0 + 3 * hour,
    });
    expect(measure(result, "proofs_per_agent_hour").reason).toContain("starts before the change");
  });

  test("a compared selection that starts exactly at the change, after a baseline that ends exactly at it, gets a verdict", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 4 * hour, { proofs: 32 }, steadyPeriods),
      changeAt: t0 + 4 * hour,
    });
    expect(measure(result, "proofs_per_agent_hour").verdict).toBe("real");
  });

  // varyingSplit with 1 h of bash tool work in each period (1 h of 12.4, 12.5, 12.6 and 12.5 h open,
  // so the tool share varies by period), and 4 h of 50 h in each whole.
  const withTool = varyingSplit.map((p) => ({ ...p, tools: { bash: hour } }));

  test("a comparison period that starts before the change blocks every measure, whatever the samples", () => {
    // With `met`, each selection meets the proof minimum and each hours minimum. The control: the
    // same pair after the change gives every measure a verdict.
    const pair = (comparedFrom: number) =>
      compare(
        {
          baseline: selection(t0, { proofs: 20, tools: { bash: 4 * hour } }, withTool),
          compared: selection(comparedFrom, { proofs: 32, tools: { bash: 4 * hour } }, withTool),
          changeAt: t0 + 4.5 * hour,
        },
        met
      );
    const control = pair(t0 + 5 * hour);
    // The parts that these selections leave out have unknown shares (case 4); each other measure
    // of the control has a verdict.
    const unknownShares = expectLeftOut(control);
    for (const m of control.measures)
      if (!unknownShares.includes(m.measure)) expect(m.verdict).not.toBe("not_verifiable");
    const crossing = pair(t0 + 4 * hour);
    // The control's measures, in any order: the 2 proof rates, the shares of the 20 parts, and of
    // the tool class and of the 2 roles that these selections give.
    const names = (measures: MeasureResult[]) => measures.map((m) => m.measure).sort();
    expect(names(crossing.measures)).toEqual(names(control.measures));
    expect(crossing.measures).toHaveLength(25);
    expect(names(crossing.measures)).toContain("tool_share:bash");
    for (const m of crossing.measures) {
      expect(m.verdict).toBe("not_verifiable");
      // The compared selection, its start and the change time are named.
      expect(m.reason).toContain("starts before the change");
      expect(words(m.reason)).toEqual(
        expect.arrayContaining(["compared", "2026-12-27T04:00:00Z", "2026-12-27T04:30:00Z"])
      );
    }
  });

  test("a before selection that ends after the change blocks every measure, whatever the samples", () => {
    const result = compare(
      {
        baseline: selection(t0, { proofs: 20, tools: { bash: 4 * hour } }, withTool),
        compared: selection(t0 + 5 * hour, { proofs: 32, tools: { bash: 4 * hour } }, withTool),
        changeAt: t0 + 3.5 * hour,
      },
      met
    );
    expect(result.measures).toHaveLength(25);
    expect(result.measures.map((m) => m.measure)).toContain("tool_share:bash");
    for (const m of result.measures) {
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toContain("ends after the change");
      expect(words(m.reason)).toEqual(
        expect.arrayContaining(["before", "2026-12-27T04:00:00Z", "2026-12-27T03:30:00Z"])
      );
    }
  });
});

describe("before and after: only the baseline's periods give the spread", () => {
  // Before: 20 delivered proofs, after: 32, each over 40 h of work, so 0.5 and 0.8; the before
  // periods run from 0.4 to 0.6, a spread of 0.2, so the difference of 0.3 is real.
  const pair = (after: Numbers, afterPeriods: Numbers[]) =>
    measure(
      compare({
        baseline: selection(t0, { proofs: 20 }, steadyPeriods),
        compared: selection(t0 + 5 * hour, { proofs: 32, ...after }, afterPeriods),
        changeAt: t0 + 4.5 * hour,
      }),
      "proofs_per_agent_hour"
    );
  const nullWork = (reason: string): Numbers => ({
    parts: split({ work: null, waiting: 10 * hour }, { work: reason }),
  });

  test("a null in an after period decides no verdict, and its reason is in no member of the measure", () => {
    const clean = pair({}, steadyPeriods);
    expect(clean.verdict).toBe("real");
    const withNull = pair(
      {},
      steadyPeriods.map((p, i) =>
        i === 2 ? { proofs: p.proofs, ...nullWork("AFTER-PERIOD-W") } : p
      )
    );
    expect(withNull).toEqual(clean);
    expect(JSON.stringify(withNull)).not.toContain("AFTER-PERIOD-W");
  });

  test("a null in the after selection's whole decides the verdict, with its reason in compared_reason", () => {
    const m = pair(nullWork("AFTER-WHOLE-W"), steadyPeriods);
    expect(m.verdict).toBe("not_verifiable");
    expect([m.compared, m.difference]).toEqual([null, null]);
    expect(m.compared_reason).toContain("AFTER-WHOLE-W");
    expect(m.reason).toContain("AFTER-WHOLE-W");
    expect([m.baseline_reason, m.spread_reason]).toEqual([null, null]);
  });
});

describe("the smallest number of delivered proofs", () => {
  test("19 delivered proofs in a selection makes each proof rate not verifiable, and no other measure", () => {
    // The proof minimum blocks only the two proof rates (API design: eligibility is per
    // measure); each time-split measure, whose hours minimum (40 h in `met`) each selection meets,
    // keeps its verdict. varyingSplit makes the time split vary by period; the proof rates' periods
    // are the same.
    const result = compare(
      {
        baseline: selection(t0, { proofs: 20 }, varyingSplit),
        compared: selection(t0 + 5 * hour, { proofs: 19 }, varyingSplit),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    for (const name of ["proofs_per_agent_hour", "proofs_per_dollar"]) {
      expectUnder(measure(result, name), "compared", "19", "20", "before and after");
    }
    // Work: 40 h of 50 h = 0.8 in both selections, against periods 0.778 to 0.816: too small to tell.
    expect(measure(result, "part_share:work").verdict).toBe("too_small_to_tell");
    const unknownShares = expectLeftOut(result);
    const others = result.measures.filter(
      (m) => !m.measure.startsWith("proofs_") && !unknownShares.includes(m.measure)
    );
    // The shares of the work, the waiting and the 2 roles.
    expect(others).toHaveLength(4);
    for (const m of others) {
      expect(m.verdict).toBe("too_small_to_tell");
      expect(m.reason).toBeNull();
    }
  });

  test("the proof minimum is the design's: with 24 before and after, 20 delivered proofs give no verdict", () => {
    // The proof minimum comes from the design passed, not the shipped one: this design sets 24 and
    // 48, and the selections hold 20 each.
    const input = {
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 20 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    };
    const result = compare(input, {
      ...design,
      smallestProofs: { before_after: 24, two_selections: 48 },
    });
    for (const name of ["proofs_per_agent_hour", "proofs_per_dollar"]) {
      expectUnder(measure(result, name), "baseline", "20", "24", "before and after");
    }
    // The control: under the shipped design, 20 is enough.
    expect(measure(compare(input), "proofs_per_agent_hour").verdict).not.toBe("not_verifiable");
  });

  test("20 delivered proofs in each selection gets a verdict", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 20 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    // Both proof rates are the same in both selections (0.5 per agent hour, 0.02 per dollar).
    for (const rate of ["proofs_per_agent_hour", "proofs_per_dollar"])
      expect(measure(result, rate).verdict).toBe("too_small_to_tell");
  });

  test("the number applies to the baseline too", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 19 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 30 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.verdict).toBe("not_verifiable");
    expect(m.reason).toContain("baseline");
    expect(m.reason).toContain("19 delivered proofs");
  });

  test("with two selections, 39 delivered proofs is not verifiable and 40 gets a verdict", () => {
    // Two selections need 40 each. Periods 9, 10, 10, 11 proofs in 10 h: 0.9 to 1.1. The work share
    // varies with the agent time open, as in varyingSplit: 10 h of 12.4, 12.5, 12.6 and 12.5 h by
    // period, 40 h of 50 h in each whole.
    const narrow = [9, 10, 10, 11].map((proofs, i) => ({
      proofs,
      work: 10 * hour,
      openMs: ([12.4, 12.5, 12.6, 12.5][i] as number) * hour,
    }));
    const under = compare(
      {
        baseline: selection(t0, { proofs: 40 }, narrow),
        compared: selection(t0 + 5 * hour, { proofs: 39 }, narrow),
        changeAt: null,
      },
      met
    );
    const m = measure(under, "proofs_per_agent_hour");
    expect(m.verdict).toBe("not_verifiable");
    expect(m.reason).toContain("39 delivered proofs");
    expect(m.reason).toContain("40");
    expect(measure(under, "proofs_per_dollar").verdict).toBe("not_verifiable");
    // The proof minimum blocks only the proof rates: the work share, whose hours minimum each
    // selection meets, keeps its verdict (0.8 in both, against the range 0.0128).
    expect(measure(under, "part_share:work").verdict).toBe("too_small_to_tell");
    const at = compare({
      baseline: selection(t0, { proofs: 40 }, narrow),
      compared: selection(t0 + 5 * hour, { proofs: 40 }, narrow),
      changeAt: null,
    });
    for (const rate of ["proofs_per_agent_hour", "proofs_per_dollar"])
      expect(measure(at, rate).verdict).toBe("too_small_to_tell");
  });

  test("the change time comes before the number of proofs in the reasons", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 10 }, steadyPeriods),
      compared: selection(t0 + 4 * hour, { proofs: 12 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    expect(measure(result, "proofs_per_agent_hour").reason).toContain("starts before the change");
  });

  test("the baseline comes before the compared selection in the reasons", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 10 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 12 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.reason).toContain("baseline");
    expect(m.reason).toContain("10 delivered proofs");
  });

  test("unknown delivered proofs make each proof rate not verifiable, with the read's own reason", () => {
    // An unknown proof count blocks only the two proof rates (API design: eligibility is per
    // measure); each time-split measure, whose hours minimum (40 h in `met`) each selection meets,
    // keeps its verdict. varyingSplit makes the time split vary by period.
    const reason = "the merge facts are not in the store yet";
    const result = compare(
      {
        baseline: selection(t0, { proofs: null, proofsReason: reason }, varyingSplit),
        compared: selection(t0 + 5 * hour, { proofs: 22 }, varyingSplit),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    for (const name of ["proofs_per_agent_hour", "proofs_per_dollar"]) {
      expect(measure(result, name).verdict).toBe("not_verifiable");
      expect(measure(result, name).reason).toBe(
        `The baseline selection's delivered proofs are unknown: ${reason}`
      );
    }
    expect(measure(result, "part_share:work").verdict).toBe("too_small_to_tell");
    expect(measure(result, "part_share:work").reason).toBeNull();
  });

  test("an unknown period leaves the spread unknown, with that period's reason, and the difference stays compared less baseline", () => {
    // Before: 20 / 40 h = 0.5. After: 22 / 40 h = 0.55. The difference, 0.05, needs no spread: it
    // is null only when the baseline or the compared value is.
    const periods = steadyPeriods.slice();
    periods[2] = { proofs: null, proofsReason: "a merge's evidence is not complete" };
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, periods),
      compared: selection(t0 + 5 * hour, { proofs: 22 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_agent_hour");
    const spread =
      "The spread is unknown: the period from 2026-12-27T02:00:00Z to 2026-12-27T03:00:00Z has no value (a merge's evidence is not complete).";
    expect(m).toEqual({
      measure: "proofs_per_agent_hour",
      baseline: 0.5,
      baseline_reason: null,
      compared: 0.55,
      compared_reason: null,
      difference: expect.closeTo(0.05, 12),
      spread: null,
      spread_reason: spread,
      verdict: "not_verifiable",
      reason: spread,
    });
  });

  test("with two unknown periods, the reason names the first in time", () => {
    // The second and the fourth before periods are unknown, each with its own reason.
    const periods = steadyPeriods.slice();
    periods[1] = { proofs: null, proofsReason: "SECOND-PERIOD-UNKNOWN" };
    periods[3] = { proofs: null, proofsReason: "FOURTH-PERIOD-UNKNOWN" };
    const m = measure(
      compare({
        baseline: selection(t0, { proofs: 20 }, periods),
        compared: selection(t0 + 5 * hour, { proofs: 22 }, steadyPeriods),
        changeAt: t0 + 4.5 * hour,
      }),
      "proofs_per_agent_hour"
    );
    expect(m.verdict).toBe("not_verifiable");
    expect(m.reason).toContain("SECOND-PERIOD-UNKNOWN");
    expect(m.reason).not.toContain("FOURTH-PERIOD-UNKNOWN");
    // The period named is the second: 01:00Z to 02:00Z.
    expect(words(m.reason)).toEqual(
      expect.arrayContaining(["2026-12-27T01:00:00Z", "2026-12-27T02:00:00Z"])
    );
  });
});

describe("two selections with no change time", () => {
  // Narrow: 9, 10, 10, 11 proofs in 10 h = 0.9, 1.0, 1.0, 1.1 (range 0.2).
  // Wide: 6, 18, 10, 10 proofs in 10 h = 0.6, 1.8, 1.0, 1.0 (range 1.2).
  // Baseline 40 / 40 h = 1.0; compared 64 / 40 h = 1.6; difference 0.6: real against 0.2, too small
  // against 1.2. Both selections hold at least 40, the number for two selections.
  const narrow = [9, 10, 10, 11].map((proofs) => ({ proofs, work: 10 * hour }));
  const wide = [6, 18, 10, 10].map((proofs) => ({ proofs, work: 10 * hour }));

  test("the spread is the larger range when the compared selection's is larger", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 40 }, narrow),
      compared: selection(t0 + 5 * hour, { proofs: 64 }, wide),
      changeAt: null,
    });
    expect(result.form).toBe("two_selections");
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.spread).toBeCloseTo(1.2, 12);
    expect(m.verdict).toBe("too_small_to_tell");
  });

  test("the spread is the larger range when the baseline's is larger", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 40 }, wide),
      compared: selection(t0 + 5 * hour, { proofs: 64 }, narrow),
      changeAt: null,
    });
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.spread).toBeCloseTo(1.2, 12);
    expect(m.verdict).toBe("too_small_to_tell");
  });

  test("with a change time, the compared selection's range is not used", () => {
    // Before and after: the spread is the before selection's range alone, 0.2. Steady before
    // (20 / 40 h = 0.5) against 32 / 40 h = 0.8: difference 0.3 > 0.2, real, although the
    // compared periods (wide) range over 1.2.
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 32 }, wide),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_agent_hour");
    expect(m.spread).toBeCloseTo(0.2, 12);
    expect(m.verdict).toBe("real");
  });

  test("an unknown baseline period is named before an unknown compared period, whichever selection is earlier in time", () => {
    // With two selections both give the spread, the baseline's periods first, also when the
    // compared selection runs before the baseline: the third baseline period is named.
    const before = narrow.map((p, i) =>
      i === 2 ? { proofs: null, proofsReason: "BASELINE-P" } : p
    );
    const after = narrow.map((p, i) =>
      i === 0 ? { proofs: null, proofsReason: "COMPARED-P" } : p
    );
    for (const [baselineFrom, comparedFrom, third] of [
      [t0, t0 + 5 * hour, "2026-12-27T02:00:00Z to 2026-12-27T03:00:00Z"],
      [t0 + 5 * hour, t0, "2026-12-27T07:00:00Z to 2026-12-27T08:00:00Z"],
    ] as const) {
      const m = measure(
        compare({
          baseline: selection(baselineFrom, { proofs: 40 }, before),
          compared: selection(comparedFrom, { proofs: 40 }, after),
          changeAt: null,
        }),
        "proofs_per_agent_hour"
      );
      const spread = `The spread is unknown: the period from ${third} has no value (BASELINE-P).`;
      expect([m.verdict, m.spread, m.spread_reason, m.reason]).toEqual([
        "not_verifiable",
        null,
        spread,
        spread,
      ]);
    }
  });

  test("one flat selection leaves the spread to the other's range, in either order", () => {
    // Flat is 10 proofs in 10 h in each period (1.0, range 0), narrow ranges over
    // 0.2. The spread is the larger range, 0.2, never 0, so case 5 does not apply. Baseline 40 /
    // 40 h = 1.0, compared 44 / 40 h = 1.1: 0.1 is not larger than 0.2.
    const flat = [10, 10, 10, 10].map((proofs) => ({ proofs, work: 10 * hour }));
    for (const [before, after] of [
      [flat, narrow],
      [narrow, flat],
    ]) {
      const m = measure(
        compare({
          baseline: selection(t0, { proofs: 40 }, before as Numbers[]),
          compared: selection(t0 + 5 * hour, { proofs: 44 }, after as Numbers[]),
          changeAt: null,
        }),
        "proofs_per_agent_hour"
      );
      expect(m.spread).toBeCloseTo(0.2, 12);
      expect(m.verdict).toBe("too_small_to_tell");
    }
  });
});

describe("proofs per dollar", () => {
  test("proofs over model cost, with its own spread", () => {
    // Periods: 4/250, 5/250, 5/250, 6/250 = 0.016, 0.020, 0.020, 0.024: spread 0.008.
    // Before 20 / $1,000 = 0.020. After 30 / $1,000 = 0.030. Difference 0.010 > 0.008.
    const periods = steadyPeriods.map((p) => ({ ...p, usd: 250 }));
    const result = compare({
      baseline: selection(t0, { proofs: 20, usd: 1000 }, periods),
      compared: selection(t0 + 5 * hour, { proofs: 30, usd: 1000 }, periods),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_dollar");
    expect(m.baseline).toBeCloseTo(0.02, 12);
    expect(m.compared).toBeCloseTo(0.03, 12);
    expect(m.spread).toBeCloseTo(0.008, 12);
    expect(m.verdict).toBe("real");
  });

  test("a fall larger than the spread is real, and the difference keeps its sign", () => {
    // Before periods: 8, 9, 7, 8 proofs for $250 each = 0.032, 0.036, 0.028, 0.032: spread 0.008.
    // Before: 32 / $1,000 = 0.032. After: 20 / $1,000 = 0.02. Difference -0.012, |-0.012| > 0.008.
    const falling = [8, 9, 7, 8].map((proofs) => ({ proofs, usd: 250 }));
    const m = measure(
      compare({
        baseline: selection(t0, { proofs: 32 }, falling),
        compared: selection(t0 + 5 * hour, { proofs: 20 }, steadyPeriods),
        changeAt: t0 + 4.5 * hour,
      }),
      "proofs_per_dollar"
    );
    expect([m.baseline, m.compared, m.difference, m.spread, m.verdict]).toEqual([
      0.032,
      0.02,
      -0.012,
      0.008,
      "real",
    ]);
  });

  test("unknown cost is not verifiable, with the read's reason, and is never read as zero", () => {
    const reason = "a session that made tool calls has no model call";
    const result = compare({
      baseline: selection(t0, { proofs: 20, usd: null, usdReason: reason }, steadyPeriods),
      compared: selection(t0 + 5 * hour, { proofs: 30 }, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    const m = measure(result, "proofs_per_dollar");
    expect(m.baseline).toBeNull();
    expect(m.verdict).toBe("not_verifiable");
    expect(m.reason).toContain(reason);
    expect(measure(result, "proofs_per_agent_hour").verdict).not.toBe("not_verifiable");
  });
});

describe("the working time", () => {
  test("the proof rate per agent hour and each role share divide by the part work", () => {
    // One number for the whole working time: the part work. Each whole: 20 delivered proofs, 40 h
    // open, 32 h of work and 8 h of waiting; the implementer works 24 h and the reviewer 8 h. So
    // 20 / 32 h = 0.625 delivered proofs for each agent hour, and the implementer's share of the
    // work is 24 / 32 = 0.75.
    const whole = {
      proofs: 20,
      openMs: 40 * hour,
      parts: split({ work: 32 * hour, waiting: 8 * hour }),
      roleWork: split({ implementer: 24 * hour, reviewer: 8 * hour }),
    };
    const result = compare({
      baseline: selection(t0, whole, steadyPeriods),
      compared: selection(t0 + 5 * hour, whole, steadyPeriods),
      changeAt: t0 + 4.5 * hour,
    });
    expect(measure(result, "proofs_per_agent_hour").baseline).toBeCloseTo(0.625, 12);
    expect(measure(result, "role_share:implementer").baseline).toBeCloseTo(0.75, 12);
  });
});

describe("the time split", () => {
  // Each test here that expects a time-split verdict, or the reason of case 4 or 5, passes `met`:
  // the shipped design gives an hours minimum only to the share of waiting with two selections
  // (4,096 h, which no selection in this block holds), so without `met` that reason of case 3
  // comes first.
  test("each part's share of the agent time open, and each role's share of the working time", () => {
    // Each 1-hour period holds 10 h of agent time. Before: work 30 h of 40 h = 0.75; after: 36 h
    // of 40 h = 0.9. Before periods: 7, 8, 7.5, 7.5 h of 10 h = 0.7, 0.8, 0.75, 0.75 (spread
    // 0.1). Difference 0.15 > 0.1: real. Waiting after: 4 h of 40 h = 0.1.
    // Roles: the implementer's share of each before period's work is 0.7, 0.8, 0.75, 0.75 (spread
    // 0.1); of the whole, 22.5 h of 30 h = 0.75 before and 27 h of 36 h = 0.75 after: difference
    // 0, too small to tell.
    const period = (work: number, implementer: number) => ({
      openMs: 10 * hour,
      parts: split({ work: work * hour, waiting: (10 - work) * hour }),
      roleWork: split({
        implementer: implementer * work * hour,
        reviewer: (1 - implementer) * work * hour,
      }),
    });
    const periods = [period(7, 0.7), period(8, 0.8), period(7.5, 0.75), period(7.5, 0.75)];
    const result = compare(
      {
        baseline: selection(
          t0,
          {
            openMs: 40 * hour,
            parts: split({ work: 30 * hour, waiting: 10 * hour }),
            roleWork: split({ implementer: 22.5 * hour, reviewer: 7.5 * hour }),
          },
          periods
        ),
        compared: selection(
          t0 + 5 * hour,
          {
            openMs: 40 * hour,
            parts: split({ work: 36 * hour, waiting: 4 * hour }),
            roleWork: split({ implementer: 27 * hour, reviewer: 9 * hour }),
          },
          periods
        ),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    const work = measure(result, "part_share:work");
    expect(work.baseline).toBeCloseTo(0.75, 12);
    expect(work.compared).toBeCloseTo(0.9, 12);
    expect(work.spread).toBeCloseTo(0.1, 12);
    expect(work.verdict).toBe("real");
    expect(measure(result, "part_share:waiting").compared).toBeCloseTo(0.1, 12);
    const implementer = measure(result, "role_share:implementer");
    expect(implementer.baseline).toBeCloseTo(0.75, 12);
    expect(implementer.difference).toBeCloseTo(0, 12);
    expect(implementer.verdict).toBe("too_small_to_tell");
  });

  test("a role that has no time in one selection has a share of 0 there, not unknown", () => {
    const result = compare({
      baseline: selection(t0, {}, steadyPeriods),
      compared: selection(
        t0 + 5 * hour,
        { roleWork: split({ implementer: 40 * hour }) },
        steadyPeriods
      ),
      changeAt: t0 + 4.5 * hour,
    });
    const reviewer = measure(result, "role_share:reviewer");
    expect(reviewer.compared).toBe(0);
    // 15 h of the 40 h of work.
    expect(reviewer.baseline).toBeCloseTo(15 / 40, 12);
  });

  test("a part whose time is null is not verifiable with its reason, never 0", () => {
    const reason = "The build waits are not in the store yet.";
    const parts = split(
      { work: 30 * hour, model_work: 12 * hour, waiting: 10 * hour, build_wait: null },
      { build_wait: reason }
    );
    // Each period: 10 h open; work 7.4, 7.6, 7.5, 7.5 h = 0.74, 0.76, 0.75, 0.75 (spread 0.02).
    const periods = [7.4, 7.6, 7.5, 7.5].map((work) => ({
      proofs: 4,
      openMs: 10 * hour,
      parts: split(
        { work: work * hour, model_work: 3 * hour, waiting: (10 - work) * hour, build_wait: null },
        { build_wait: reason }
      ),
    }));
    const result = compare(
      {
        baseline: selection(t0, { openMs: 40 * hour, parts }, periods),
        compared: selection(t0 + 5 * hour, { openMs: 40 * hour, parts }, periods),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    const buildWait = measure(result, "part_share:build_wait");
    expect(buildWait.verdict).toBe("not_verifiable");
    expect(buildWait.baseline).toBeNull();
    expect(buildWait.reason).toContain(reason);
    // Model work is its own part: 12 h of the 40 h open = 0.3. Work stays the whole working time:
    // 30 h of 40 h = 0.75 both, difference 0 against the spread 0.02.
    expect(measure(result, "part_share:model_work").baseline).toBeCloseTo(0.3, 12);
    expect(measure(result, "part_share:work").baseline).toBeCloseTo(0.75, 12);
    expect(measure(result, "part_share:work").verdict).toBe("too_small_to_tell");
  });

  test("a part, a tool class and a role that only one period lists each have a share; a window that leaves out the part gives a reason that names it, and one that leaves out the class or the role has 0", () => {
    // API design, "The comparison": a share for each part, each tool class and each role. The
    // baseline's second period (01:00Z to 02:00Z) alone lists the part extra_wait (1 h), a name
    // outside the 20 parts of the API design, the class grep (1 h) and the role architect (1 h). A
    // class not listed has 0 ms while the tool list is complete, and a role not listed has none; a
    // part has no such rule, so a part left out is unknown. The documents give no words for that
    // reason: it names the part and says that the item route gave no time for it.
    const periods = steadyPeriods.map((p, i) =>
      i === 1
        ? {
            proofs: p.proofs,
            parts: split({ work: 10.2 * hour, waiting: 2.5 * hour, extra_wait: hour }),
            tools: { grep: hour },
            roleWork: split({ implementer: 6 * hour, reviewer: 3.2 * hour, architect: hour }),
          }
        : p
    );
    const result = compare(
      {
        baseline: selection(t0, {}, periods),
        compared: selection(t0 + 5 * hour, {}, steadyPeriods),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    const names = result.measures.map((m) => m.measure);
    for (const name of ["part_share:extra_wait", "tool_share:grep", "role_share:architect"])
      expect(names).toContain(name);
    const part = measure(result, "part_share:extra_wait");
    expect([part.baseline, part.compared]).toEqual([null, null]);
    for (const reason of [part.baseline_reason, part.compared_reason]) {
      expect(words(reason)).toContain("extra_wait");
      expect(reason).toContain("gives no time for the part");
    }
    expect([
      measure(result, "tool_share:grep").baseline,
      measure(result, "role_share:architect").baseline,
    ]).toEqual([0, 0]);
  });

  test("with no part in any window, each of the 20 parts has its share, unknown in each selection with its reason", () => {
    // API design, `parts`: each of the 20 parts is a member of every window, so its share stays
    // when every window's parts are empty. The work keeps the reason of the agent work, which the
    // proof rate per agent hour reads too.
    const noWork = "The item route gives no agent work and no reason.";
    const reasonOf = (part: string) => (part === "work" ? noWork : noPart(part));
    const empty = steadyPeriods.map((p) => ({ proofs: p.proofs, parts: split({}) }));
    const result = compare(
      {
        baseline: selection(t0, { parts: split({}) }, empty),
        compared: selection(t0 + 5 * hour, { parts: split({}) }, empty),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    const shares = apiParts.map((part) => `part_share:${part}`).sort();
    const named = (names: string[]) => names.filter((name) => name.startsWith("part_share:"));
    expect(named(result.measures.map((m) => m.measure))).toEqual(shares);
    expect(named(Object.keys(result.method.smallest_open_hours)).sort()).toEqual(shares);
    for (const part of apiParts)
      expect([part, measure(result, `part_share:${part}`)]).toMatchObject([
        part,
        {
          baseline: null,
          baseline_reason: reasonOf(part),
          compared: null,
          compared_reason: reasonOf(part),
          verdict: "not_verifiable",
          reason: reasonOf(part),
        },
      ]);
    expect(measure(result, "proofs_per_agent_hour").baseline_reason).toBe(noWork);
  });

  test("a part that one period leaves out makes only the spread unknown; a part that a whole leaves out makes only that selection's value unknown", () => {
    // Each window gives the idle time and the CI waits, 0.5 h and 0.25 h in each hour of 12.5 h
    // open, but the baseline's second period (01:00Z to 02:00Z) leaves out the idle time, and the
    // baseline's whole leaves out the CI waits. Idle: 2 h of 50 h = 0.04 in each whole; CI waits:
    // 1 h of 50 h = 0.02 after, and 0.02 in each period.
    const parts = (hours: number, work: number, left: string | null) => {
      const all = {
        work,
        waiting: 2.5 * hour * hours,
        idle: 0.5 * hour * hours,
        ci_wait: 0.25 * hour * hours,
      };
      return split(Object.fromEntries(Object.entries(all).filter(([name]) => name !== left)));
    };
    const periods = (left: string | null) =>
      steadyPeriods.map((p, i) => ({
        proofs: p.proofs,
        parts: parts(1, p.work as number, i === 1 ? left : null),
      }));
    const result = compare(
      {
        baseline: selection(t0, { parts: parts(4, 40 * hour, "ci_wait") }, periods("idle")),
        compared: selection(t0 + 5 * hour, { parts: parts(4, 40 * hour, null) }, periods(null)),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    expect(measure(result, "part_share:idle")).toMatchObject({
      baseline: 0.04,
      baseline_reason: null,
      compared: 0.04,
      compared_reason: null,
      spread: null,
      spread_reason: `The spread is unknown: the period from 2026-12-27T01:00:00Z to 2026-12-27T02:00:00Z has no value (${noPart("idle")}).`,
      verdict: "not_verifiable",
    });
    expect(measure(result, "part_share:ci_wait")).toMatchObject({
      baseline: null,
      baseline_reason: noPart("ci_wait"),
      compared: 0.02,
      compared_reason: null,
      spread_reason: null,
      verdict: "not_verifiable",
      reason: noPart("ci_wait"),
    });
  });

  test("a window with no part `work` has unknown work, never 0: each measure that divides by it is not verifiable", () => {
    const pair = (baseline: Numbers) =>
      compare(
        {
          baseline: selection(t0, baseline, steadyPeriods),
          compared: selection(t0 + 5 * hour, {}, steadyPeriods),
          changeAt: t0 + 4.5 * hour,
        },
        met
      );
    const noWork = pair({ parts: split({ waiting: 10 * hour }) });
    const withWork = pair({});
    for (const name of ["proofs_per_agent_hour", "role_share:implementer"]) {
      const m = measure(noWork, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.baseline).toBeNull();
      // The documents give no words for this reason: it names the agent work and says that the
      // route gave none.
      expect(m.baseline_reason).toContain("agent work");
      expect(m.baseline_reason).toContain("gives no");
      // The control: the same window with its work gives the number.
      expect(measure(withWork, name).baseline).not.toBeNull();
    }
  });

  test("a rare part with the same time in each before period is not verifiable", () => {
    // No build wait in any before period (0 of 10 h each, spread 0) and none before; 2 h of 40 h =
    // 0.05 after. Equal periods give no size for chance (case 5).
    const periods = [7.4, 7.6, 7.5, 7.5].map((work) => ({
      proofs: 4,
      openMs: 10 * hour,
      parts: split({ work: work * hour, waiting: (10 - work) * hour, build_wait: 0 }),
    }));
    const result = compare(
      {
        baseline: selection(
          t0,
          {
            openMs: 40 * hour,
            parts: split({ work: 30 * hour, waiting: 10 * hour, build_wait: 0 }),
          },
          periods
        ),
        compared: selection(
          t0 + 5 * hour,
          {
            openMs: 40 * hour,
            parts: split({ work: 30 * hour, waiting: 8 * hour, build_wait: 2 * hour }),
          },
          periods
        ),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    const buildWait = measure(result, "part_share:build_wait");
    expect(buildWait.baseline).toBe(0);
    expect(buildWait.compared).toBeCloseTo(0.05, 12);
    expect(buildWait.verdict).toBe("not_verifiable");
    expect(buildWait.reason).toContain("same value");
  });

  test("unknown agent time makes each part and tool share not verifiable, with its reason", () => {
    // With `met`, the hours minimum gives the reason first: the baseline selection's agent time is
    // unknown, with the read's reason.
    const reason = "The open time of 3 sessions is unknown.";
    const tools = { bash: 4 * hour };
    const result = compare(
      {
        baseline: selection(t0, { openMs: null, openReason: reason, tools }, steadyPeriods),
        compared: selection(t0 + 5 * hour, { tools }, steadyPeriods),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    for (const name of [
      "part_share:work",
      "part_share:waiting",
      "tool_share:bash",
      "role_share:implementer",
    ]) {
      const m = measure(result, name);
      // A role share divides by the work, so the agent time does not touch its value.
      if (name.startsWith("role_share:")) {
        expect(m.baseline).toBe(25 / 40);
        continue;
      }
      expect([m.baseline, m.baseline_reason, m.verdict]).toEqual([null, reason, "not_verifiable"]);
      expect(m.reason).toBe(`The baseline selection's agent time is unknown: ${reason}`);
    }
  });
});

describe("the tool use", () => {
  // Each test here passes `met` (see "the time split").
  // Each 1-hour before period holds 10 h of agent time. Its work is 7.4, 7.6, 7.5, 7.5 h, half of
  // it model work with no tool running; bash runs 2.4, 2.6, 2.5, 2.5 h and edit 1.3, 1.2, 1.25,
  // 1.25 h. The whole 4 hours: 40 h open, 30 h of work, 15 h of model work. Before: bash 10 h and
  // edit 5 h; after: bash 2 h and edit 13 h. The tools' total (15 h), the work and the model work
  // do not change.
  const before = [
    { work: 7.4, bash: 2.4, edit: 1.3 },
    { work: 7.6, bash: 2.6, edit: 1.2 },
    { work: 7.5, bash: 2.5, edit: 1.25 },
    { work: 7.5, bash: 2.5, edit: 1.25 },
  ].map(({ work, bash, edit }) => ({
    openMs: 10 * hour,
    parts: split({ work: work * hour, model_work: (work / 2) * hour, waiting: (10 - work) * hour }),
    tools: { bash: bash * hour, edit: edit * hour },
  }));
  const whole = split({ work: 30 * hour, model_work: 15 * hour, waiting: 10 * hour });
  const baseline = (periods: Numbers[] = before) =>
    selection(
      t0,
      { openMs: 40 * hour, parts: whole, tools: { bash: 10 * hour, edit: 5 * hour } },
      periods
    );
  const compared = (n: Numbers = {}) =>
    selection(
      t0 + 5 * hour,
      { openMs: 40 * hour, parts: whole, tools: { bash: 2 * hour, edit: 13 * hour }, ...n },
      before
    );

  test("the same total work with a different tool use shows in tool_share, not in part_share:work", () => {
    const result = compare(
      {
        baseline: baseline(),
        compared: compared(),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    // Work: 30 h of 40 h = 0.75 both; periods 0.74, 0.76, 0.75, 0.75 (spread 0.02): difference 0.
    expect(measure(result, "part_share:work").difference).toBeCloseTo(0, 12);
    expect(measure(result, "part_share:work").verdict).toBe("too_small_to_tell");
    // Model work: 15 h of 40 h = 0.375 both; periods 0.37, 0.38, 0.375, 0.375: too small.
    expect(measure(result, "part_share:model_work").verdict).toBe("too_small_to_tell");
    // bash: 10 of 40 = 0.25 before, 2 of 40 = 0.05 after: -0.2. Periods 0.24, 0.26, 0.25, 0.25:
    // spread 0.02. Real.
    const bash = measure(result, "tool_share:bash");
    expect(bash.baseline).toBeCloseTo(0.25, 12);
    expect(bash.compared).toBeCloseTo(0.05, 12);
    expect(bash.difference).toBeCloseTo(-0.2, 12);
    expect(bash.spread).toBeCloseTo(0.02, 12);
    expect(bash.verdict).toBe("real");
    // edit: 5 of 40 = 0.125 before, 13 of 40 = 0.325 after: +0.2. Periods 0.13, 0.12, 0.125,
    // 0.125: spread 0.01. Real.
    const edit = measure(result, "tool_share:edit");
    expect(edit.baseline).toBeCloseTo(0.125, 12);
    expect(edit.compared).toBeCloseTo(0.325, 12);
    expect(edit.difference).toBeCloseTo(0.2, 12);
    expect(edit.spread).toBeCloseTo(0.01, 12);
    expect(edit.verdict).toBe("real");
  });

  test("the same pair with the tool list of one period not complete is not verifiable", () => {
    const reason = "1 of 8 sessions has no hour row in the window.";
    const periods = before.map((p, i) => (i === 2 ? { ...p, toolsReason: reason } : p));
    const result = compare(
      {
        baseline: baseline(periods),
        compared: compared(),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    for (const name of ["tool_share:bash", "tool_share:edit"]) {
      const m = measure(result, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.spread).toBeNull();
      expect(m.reason).toContain(reason);
    }
    // The parts do not come from the tool list, so they keep their verdicts.
    expect(measure(result, "part_share:work").verdict).toBe("too_small_to_tell");
  });

  test("the same pair with the compared selection's tool list not complete is not verifiable", () => {
    const reason = "2 of 8 sessions have no hour row in the window.";
    const result = compare(
      {
        baseline: baseline(),
        compared: compared({ toolsReason: reason }),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    for (const name of ["tool_share:bash", "tool_share:edit"]) {
      const m = measure(result, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(m.compared).toBeNull();
      expect(m.reason).toContain(reason);
    }
  });

  test("a class that only the compared selection uses is 0 before, and not verifiable", () => {
    const result = compare(
      {
        baseline: baseline(),
        compared: compared({ tools: { bash: 2 * hour, edit: 9 * hour, read: 4 * hour } }),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );
    // read: not in a complete list, so 0 before and in each before period; 4 of 40 = 0.1 after.
    // The before periods are all 0, so case 5 applies.
    const read = measure(result, "tool_share:read");
    expect(read.baseline).toBe(0);
    expect(read.compared).toBeCloseTo(0.1, 12);
    expect(read.verdict).toBe("not_verifiable");
    expect(read.reason).toContain("same value");
  });
});

describe("the selections", () => {
  /** An 8-hour selection starting at `from`, with its whole window and its four 2-hour periods. */
  const eightHours = (from: number): Selection => ({
    ref: "EXP/experiment:exp-alpha-02",
    whole: window(from, 8),
    periods: [0, 1, 2, 3].map((i) => window(from + 2 * i * hour, 2)),
  });
  const fourHours = (from: number) => selection(from, {}, steadyPeriods);
  /**
   * Two selections of `ms` ms each, 200 hours apart, each cut into its 4 exact quarters, each
   * window with the numbers of 1 hour: with no change time, or with `changeAt`.
   */
  const twoOf =
    (ms: number, changeAt: number | null = null) =>
    () => {
      const of = (from: number): Selection => ({
        ref: "EXP/experiment:exp-alpha-02",
        whole: { ...window(from, 1), from, to: from + ms },
        periods: [0, 1, 2, 3].map((i) => ({
          ...window(from, 1),
          from: from + (i * ms) / 4,
          to: from + ((i + 1) * ms) / 4,
        })),
      });
      return compare({ baseline: of(t0), compared: of(t0 + 200 * hour), changeAt });
    };
  /**
   * A selection whose whole and 4 periods have the 5 `bounds`, in ms, each window with the numbers
   * of 1 hour and the period `i` with `numbers[i]`.
   */
  const bounded = (bounds: readonly number[], numbers: Numbers[] = []): Selection => ({
    ref: "EXP/experiment:exp-alpha-02",
    whole: { ...window(t0, 1), from: bounds[0] as number, to: bounds[4] as number },
    periods: [0, 1, 2, 3].map((i) => ({
      ...window(t0, 1, numbers[i]),
      from: bounds[i] as number,
      to: bounds[i + 1] as number,
    })),
  });
  /** The first and the last millisecond of the four-digit years of RFC 3339. */
  const earliest = -62_167_219_200_000;
  const latest = 253_402_300_799_999;
  const boundRule =
    "A selection must start and end at whole milliseconds from 0000-01-01T00:00:00Z to 9999-12-31T23:59:59.999Z, and end after it starts.";
  const changeRule =
    "The change time must be a whole millisecond from 0000-01-01T00:00:00Z to 9999-12-31T23:59:59.999Z.";

  test("two valid selections of unequal length are refused: 4 hours against 8, 1 ms against 2, and 21,600,000 ms against 21,600,001", () => {
    // The control: each selection is valid, so each pair of equal length gets an answer.
    const pair = (baseline: Selection, compared: Selection) => () =>
      compare({ baseline, compared, changeAt: null });
    expect(pair(fourHours(t0), fourHours(t0 + 8 * hour))().measures.length).toBeGreaterThan(0);
    expect(pair(eightHours(t0), eightHours(t0 + 8 * hour))().measures.length).toBeGreaterThan(0);
    // The refusal names its rule (API design, "The comparison").
    expect(pair(fourHours(t0), eightHours(t0 + 8 * hour))).toThrow(/equal length/);
    expect(pair(eightHours(t0), fourHours(t0 + 8 * hour))).toThrow(/equal length/);
    const quarters = (from: number, ms: number) =>
      bounded([0, 1, 2, 3, 4].map((k) => from + (k * ms) / 4));
    for (const [a, b] of [
      [1, 2],
      [2, 1],
      [21_600_000, 21_600_001],
      [21_600_001, 21_600_000],
    ] as const)
      expect([a, b, thrown(pair(quarters(t0, a), quarters(t0 + 8 * hour, b)))]).toEqual([
        a,
        b,
        "The two selections must be of equal length.",
      ]);
    expect(pair(quarters(t0, 21_600_001), quarters(t0 + 8 * hour, 21_600_001))().form).toBe(
      "two_selections"
    );
  });

  test("a selection or a change time 1 ms outside the four-digit years is refused, and the first and the last millisecond are answered", () => {
    // API design, "The comparison": a bound or a change time is an RFC 3339 UTC time, from
    // 0000-01-01T00:00:00Z to 9999-12-31T23:59:59.999Z. Each selection here is otherwise valid.
    const before = fourHours(earliest - 1);
    const after = fourHours(latest + 1 - 4 * hour);
    for (const [baseline, compared] of [
      [before, fourHours(t0)],
      [fourHours(t0), before],
      [after, fourHours(t0)],
      [fourHours(t0), after],
    ] as const)
      expect(thrown(() => compare({ baseline, compared, changeAt: null }))).toBe(boundRule);
    // A change time past either end, not a number, or inside a millisecond is refused as a change
    // time.
    for (const changeAt of [latest + 1, earliest - 1, Number.NaN, t0 + 4.5 * hour + 0.5])
      expect([
        changeAt,
        thrown(() =>
          compare({ baseline: fourHours(t0), compared: fourHours(t0 + 5 * hour), changeAt })
        ),
      ]).toEqual([changeAt, changeRule]);
    // The controls: a selection from the first millisecond, one to the last, and a change time at
    // either, are answered.
    expect(
      compare({
        baseline: fourHours(earliest),
        compared: fourHours(latest - 4 * hour),
        changeAt: null,
      }).form
    ).toBe("two_selections");
    for (const changeAt of [earliest, latest])
      expect(
        compare({ baseline: fourHours(t0), compared: fourHours(t0 + 5 * hour), changeAt }).form
      ).toBe("before_after");
  });

  test("before and after compares one experiment: with a change time, another experiment is refused", () => {
    // API design and framework, "The comparison": before and after
    // is one experiment before and after a change. Experiment values compare as written, so a
    // project's label and a top-level ID with the same name are two experiments.
    const of = (ref: string, from: number): Selection => ({ ...fourHours(from), ref });
    const pair = (compared: Selection, changeAt: number | null) => () =>
      compare({ baseline: fourHours(t0), compared, changeAt });
    for (const ref of ["EXP/experiment:exp-alpha-01", "exp-alpha-02"]) {
      expect(pair(of(ref, t0 + 4 * hour), t0 + 4 * hour)).toThrow(RangeError);
      expect(thrown(pair(of(ref, t0 + 4 * hour), t0 + 4 * hour))).toBe(
        "Before and after compares one experiment: with a change time, the compared selection's experiment must be the baseline's."
      );
    }
    // The controls: one experiment before and after, and two experiments with no change time.
    expect(pair(fourHours(t0 + 4 * hour), t0 + 4 * hour)().form).toBe("before_after");
    expect(pair(of("exp-alpha-02", t0 + 4 * hour), null)().form).toBe("two_selections");
  });

  test("a selection longer than 168 hours (7 days) is refused, and one of 168 hours is answered, in each form", () => {
    // The framework, "The comparison": a window is up to 7 days (168 hours); a longer one, such as
    // 172 hours or 168 hours and 1 ms, is refused. The change time sits between the two selections.
    for (const [changeAt, form] of [
      [null, "two_selections"],
      [t0 + 200 * hour, "before_after"],
    ] as const) {
      expect(twoOf(168 * hour, changeAt)().form).toBe(form);
      for (const ms of [172 * hour, 168 * hour + 1]) {
        expect(twoOf(ms, changeAt)).toThrow(RangeError);
        expect([ms, thrown(twoOf(ms, changeAt))]).toEqual([
          ms,
          "A selection must be at most 168 hours (7 days) long.",
        ]);
      }
    }
  });

  test("a selection of zero or negative length is refused, and one of positive length is answered", () => {
    // A window's start is before its end (API design, the item route's windows), and the
    // refusal names that rule.
    expect(twoOf(4 * hour)().form).toBe("two_selections");
    for (const ms of [0, -1, -4 * hour]) expect(twoOf(ms)).toThrow(/end after it starts/);
  });

  test("a selection of any whole number of milliseconds from 1 to 168 hours is answered, cut into its exact quarters", () => {
    // API design, "The comparison": a length needs only to be positive and at most 168 hours; it
    // need not be a whole number of hours, nor a multiple of 4 hours or of 4 ms.
    for (const ms of [8 * hour, 6 * hour, 5 * hour, 3 * hour, 7 * 60_000, 1_001, 3, 2, 1])
      expect([ms, twoOf(ms)().form]).toEqual([ms, "two_selections"]);
  });

  test("selections that start at 19:09Z are answered with periods of 90 minutes, or with period bounds inside a millisecond, in both forms", () => {
    // 2026-01-01T19:09:00Z is 1767294540000 ms. Each bound below is worked by hand: 2 selections
    // of 21,600,000 ms (6 hours, 4 periods of 90 minutes); 2 of 21,600,001 ms, whose quarters fall
    // a quarter, a half and three quarters of a millisecond past the minute; 2 of 1 ms; and 2 of
    // 1 ms on each side of 1970.
    for (const [baseline, compared] of [
      [
        [1767294540000, 1767299940000, 1767305340000, 1767310740000, 1767316140000],
        [1767316140000, 1767321540000, 1767326940000, 1767332340000, 1767337740000],
      ],
      [
        [1767294540000, 1767299940000.25, 1767305340000.5, 1767310740000.75, 1767316140001],
        [1767316140001, 1767321540001.25, 1767326940001.5, 1767332340001.75, 1767337740002],
      ],
      [
        [1767294540000, 1767294540000.25, 1767294540000.5, 1767294540000.75, 1767294540001],
        [1767294540001, 1767294540001.25, 1767294540001.5, 1767294540001.75, 1767294540002],
      ],
      [
        [-1, -0.75, -0.5, -0.25, 0],
        [0, 0.25, 0.5, 0.75, 1],
      ],
    ] as const)
      for (const [changeAt, form] of [
        [compared[0], "before_after"],
        [null, "two_selections"],
      ] as const) {
        const result = compare({
          baseline: bounded(baseline),
          compared: bounded(compared),
          changeAt,
        });
        expect([baseline, changeAt, result.form]).toEqual([baseline, changeAt, form]);
      }
  });

  /**
   * The 5 bounds of each of 2 selections of 21,600,001 ms from 2026-01-01T19:09:00Z
   * (1767294540000 ms), worked by hand.
   */
  const odd = {
    baseline: [1767294540000, 1767299940000.25, 1767305340000.5, 1767310740000.75, 1767316140001],
    compared: [1767316140001, 1767321540001.25, 1767326940001.5, 1767332340001.75, 1767337740002],
  };
  const notCovered =
    "The baseline selection must come with 4 equal periods, in order, that cover it.";

  test("periods inside a millisecond must be the selection's exact quarters: a rounded or a shifted quarter is refused", () => {
    // The baseline's periods are cut wrong in each row.
    const compared = bounded(odd.compared);
    const pair = (baseline: Selection) => () => compare({ baseline, compared, changeAt: null });
    for (const bounds of [
      // The first quarter rounded down, the second rounded up, the third rounded to the nearest.
      [1767294540000, 1767299940000, 1767305340000.5, 1767310740000.75, 1767316140001],
      [1767294540000, 1767299940000.25, 1767305340001, 1767310740000.75, 1767316140001],
      [1767294540000, 1767299940000.25, 1767305340000.5, 1767310740001, 1767316140001],
      // Each inner bound shifted a quarter of a millisecond later.
      [1767294540000, 1767299940000.5, 1767305340000.75, 1767310740001, 1767316140001],
    ])
      expect([bounds, thrown(pair(bounded(bounds)))]).toEqual([bounds, notCovered]);
    // Each period a quarter of a millisecond late, so that they do not cover the selection.
    const exact = bounded(odd.baseline);
    const late = exact.periods.map((p) => ({ ...p, from: p.from + 0.25, to: p.to + 0.25 }));
    expect(thrown(pair({ ...exact, periods: late }))).toBe(notCovered);
    // The control: the exact quarters are answered.
    expect(pair(exact)().form).toBe("two_selections");
  });

  test("a spread reason names a period bound inside a millisecond", () => {
    // The baseline's second period gives its delivered proofs as null.
    const result = compare({
      baseline: bounded(odd.baseline, [{}, { proofs: null, proofsReason: "PROOFS-NOT-READ" }]),
      compared: bounded(odd.compared),
      changeAt: null,
    });
    for (const name of ["proofs_per_agent_hour", "proofs_per_dollar"])
      expect([name, measure(result, name).spread_reason]).toEqual([
        name,
        "The spread is unknown: the period from 2026-01-01T20:39:00.00025Z to 2026-01-01T22:09:00.0005Z has no value (PROOFS-NOT-READ).",
      ]);
  });

  test("a selection without exactly four equal periods covering it is refused, naming that selection, and four that cover it are answered", () => {
    // The refusal says: 4 equal periods, in order, that cover the selection.
    const compared = selection(t0 + 5 * hour, {}, steadyPeriods);
    const withPeriods = (periods: Selection["periods"]) => () =>
      compare({
        baseline: { ...compared, whole: window(t0, 4), periods },
        compared,
        changeAt: null,
      });
    const covering = [0, 1, 2, 3].map((i) => window(t0 + i * hour, 1));
    expect(withPeriods(covering)().form).toBe("two_selections");
    // Three periods; four that start an hour late; four whose last ends an hour late; the four
    // that cover it and a fifth after them. Each in either selection.
    const wrong = (from: number) => {
      const at = (start: number, hours = 1) => window(from + start * hour, hours);
      const cover = [at(0), at(1), at(2), at(3)];
      return [
        cover.slice(0, 3),
        [at(1), at(2), at(3), at(4)],
        [...cover.slice(0, 3), at(3, 2)],
        [...cover, at(4)],
      ];
    };
    for (const periods of wrong(t0))
      expect(thrown(withPeriods(periods))).toBe(
        "The baseline selection must come with 4 equal periods, in order, that cover it."
      );
    for (const periods of wrong(t0 + 5 * hour))
      expect(
        thrown(() =>
          compare({
            baseline: selection(t0, {}, steadyPeriods),
            compared: { ...compared, periods },
            changeAt: null,
          })
        )
      ).toBe("The compared selection must come with 4 equal periods, in order, that cover it.");
    // In either selection the first and last periods are right. A middle period can move, have
    // only its end or start wrong, or trade places with the other. The refusal names the selection.
    const middles = (from: number) => {
      const at = (start: number, hours = 1) => window(from + start * hour, hours);
      return [
        [at(0), at(2), at(2), at(3)],
        [at(0), at(1, 2), at(2), at(3)],
        [at(0), at(1), at(1), at(3)],
        [at(0), at(2), at(1), at(3)],
        [at(0), { ...at(1), from: from + hour + 1 }, at(2), at(3)],
        [at(0), at(1), { ...at(2), from: from + 2 * hour - 1 }, at(3)],
      ];
    };
    const baseline = selection(t0, {}, steadyPeriods);
    for (const periods of middles(t0)) {
      const pair = () => compare({ baseline: { ...baseline, periods }, compared, changeAt: null });
      expect(thrown(pair)).toBe(
        "The baseline selection must come with 4 equal periods, in order, that cover it."
      );
    }
    for (const periods of middles(t0 + 5 * hour)) {
      const pair = () => compare({ baseline, compared: { ...compared, periods }, changeAt: null });
      expect(thrown(pair)).toBe(
        "The compared selection must come with 4 equal periods, in order, that cover it."
      );
    }
  });

  test("periods with a hole are refused with the four-period rule, in either selection, and the period in its place is answered", () => {
    // Four places, the second empty: an array of length 4 that lacks its second period.
    const holed = (from: number): Selection => {
      const periods = [window(from, 1)];
      periods[2] = window(from + 2 * hour, 1);
      periods[3] = window(from + 3 * hour, 1);
      return { ...fourHours(from), periods };
    };
    expect(holed(t0).periods).toHaveLength(4);
    expect(1 in holed(t0).periods).toBe(false);
    const pair = (baseline: Selection, compared: Selection) => () =>
      compare({ baseline, compared, changeAt: null });
    for (const [baseline, compared, name] of [
      [holed(t0), fourHours(t0 + 5 * hour), "baseline"],
      [fourHours(t0), holed(t0 + 5 * hour), "compared"],
    ] as const) {
      expect(pair(baseline, compared)).toThrow(RangeError);
      expect(pair(baseline, compared)).toThrow(/cover it/);
      expect(pair(baseline, compared)).toThrow(name);
    }
    // The remedy: the second period in its place.
    expect(pair(fourHours(t0), fourHours(t0 + 5 * hour))().form).toBe("two_selections");
  });

  test("a 2-hour selection cut into four periods of 30 minutes is answered", () => {
    // The framework, "The spread": 4 periods of equal length, each a quarter of the selection.
    const half = (from: number): Selection => ({
      ref: "EXP/experiment:exp-alpha-02",
      whole: window(from, 2),
      periods: [0, 1, 2, 3].map((i) => window(from + i * 0.5 * hour, 0.5)),
    });
    const answer = compare({ baseline: half(t0), compared: half(t0 + 5 * hour), changeAt: null });
    expect(answer.form).toBe("two_selections");
  });

  test("a selection whose bounds are off the whole hour is answered, in either selection", () => {
    // Four equal 1-hour periods that cover the selection, from 00:09Z.
    const offset = selection(t0 + 9 * 60_000, {}, steadyPeriods);
    const onHour = selection(t0 + 5 * hour, {}, steadyPeriods);
    for (const [baseline, compared] of [
      [offset, onHour],
      [onHour, offset],
    ] as const)
      expect(compare({ baseline, compared, changeAt: null }).form).toBe("two_selections");
  });

  test("each request rule refuses each bound of each selection, with the rule's words", () => {
    // The API design, "The comparison": a request that breaks a rule is refused with the text that
    // names it. Each row breaks one rule at one place. The periods do not matter here: the request
    // rules come first.
    const w = (from: number, to: number, ref = "EXP/experiment:exp-alpha-02"): Selection => ({
      ref,
      whole: { ...window(from, 1), from, to },
      periods: [0, 1, 2, 3].map((i) => window(from + i * hour, 1)),
    });
    const four = 4 * hour;
    const at8 = t0 + 8 * hour;
    const rows: [string, ComparisonInput, string][] = [
      [
        "baseline start inside a millisecond",
        { baseline: w(t0 + 0.5, t0 + four), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "baseline end inside a millisecond",
        { baseline: w(t0, t0 + four + 0.25), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "compared start inside a millisecond",
        { baseline: w(t0, t0 + four), compared: w(at8 + 0.75, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "compared end inside a millisecond",
        { baseline: w(t0, t0 + four), compared: w(at8, at8 + four + 0.5), changeAt: null },
        boundRule,
      ],
      [
        "baseline start not a number",
        { baseline: w(Number.NaN, t0 + four), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "baseline end infinite",
        {
          baseline: w(t0, Number.POSITIVE_INFINITY),
          compared: w(at8, at8 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "compared start infinite",
        {
          baseline: w(t0, t0 + four),
          compared: w(Number.NEGATIVE_INFINITY, at8 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "compared end not a number",
        { baseline: w(t0, t0 + four), compared: w(at8, Number.NaN), changeAt: null },
        boundRule,
      ],
      [
        "baseline start 1 ms before 0000",
        {
          baseline: w(earliest - 1, earliest - 1 + four),
          compared: w(at8, at8 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "baseline end 1 ms after 9999",
        {
          baseline: w(latest + 1 - four, latest + 1),
          compared: w(at8, at8 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "compared start 1 ms before 0000",
        {
          baseline: w(t0, t0 + four),
          compared: w(earliest - 1, earliest - 1 + four),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "compared end 1 ms after 9999",
        {
          baseline: w(t0, t0 + four),
          compared: w(latest + 1 - four, latest + 1),
          changeAt: null,
        },
        boundRule,
      ],
      [
        "baseline of zero length",
        { baseline: w(t0, t0), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "compared of zero length",
        { baseline: w(t0, t0 + four), compared: w(at8, at8), changeAt: null },
        boundRule,
      ],
      [
        "baseline that ends 1 ms before it starts",
        { baseline: w(t0 + 1, t0), compared: w(at8, at8 + four), changeAt: null },
        boundRule,
      ],
      [
        "compared that ends 4 hours before it starts",
        { baseline: w(t0, t0 + four), compared: w(at8 + four, at8), changeAt: null },
        boundRule,
      ],
      [
        "baseline of 168 hours and 1 ms",
        {
          baseline: w(t0, t0 + 168 * hour + 1),
          compared: w(t0 + 200 * hour, t0 + 368 * hour + 1),
          changeAt: null,
        },
        "A selection must be at most 168 hours (7 days) long.",
      ],
      [
        "compared of 168 hours and 1 ms",
        {
          baseline: w(t0, t0 + four),
          compared: w(t0 + 200 * hour, t0 + 368 * hour + 1),
          changeAt: null,
        },
        "A selection must be at most 168 hours (7 days) long.",
      ],
      [
        "21,600,000 ms against 21,600,001 ms",
        {
          baseline: w(t0, t0 + 21_600_000),
          compared: w(at8, at8 + 21_600_001),
          changeAt: null,
        },
        "The two selections must be of equal length.",
      ],
      [
        "another experiment with a change time",
        {
          baseline: w(t0, t0 + four),
          compared: w(t0 + four, at8, "EXP/experiment:exp-beta-01"),
          changeAt: t0 + four,
        },
        "Before and after compares one experiment: with a change time, the compared selection's experiment must be the baseline's.",
      ],
      [
        "a change time inside a millisecond",
        { baseline: w(t0, t0 + four), compared: w(t0 + four, at8), changeAt: t0 + four + 0.5 },
        changeRule,
      ],
      [
        "a change time not a number",
        { baseline: w(t0, t0 + four), compared: w(t0 + four, at8), changeAt: Number.NaN },
        changeRule,
      ],
      [
        "a change time 1 ms after 9999",
        { baseline: w(t0, t0 + four), compared: w(t0 + four, at8), changeAt: latest + 1 },
        changeRule,
      ],
      [
        "a change time 1 ms before 0000",
        { baseline: w(t0, t0 + four), compared: w(t0 + four, at8), changeAt: earliest - 1 },
        changeRule,
      ],
    ];
    for (const [name, input, text] of rows)
      expect([name, thrown(() => compare(input))]).toEqual([name, text]);
    // The controls: equal selections off the whole hour, with their periods, and a change time at
    // a millisecond off the hour, are answered.
    const offHour = compare({
      baseline: fourHours(t0 + 1),
      compared: fourHours(at8 + 7),
      changeAt: null,
    });
    expect(offHour.form).toBe("two_selections");
    const changed = compare({
      baseline: fourHours(t0),
      compared: fourHours(t0 + four + 1),
      changeAt: t0 + four + 1,
    });
    expect(changed.form).toBe("before_after");
  });
});

describe("the smallest agent time open for a time-split measure", () => {
  // A test design with an hours minimum for part_share:work alone: 100 h before and after, 200 h
  // with two selections. part_share:waiting and the role shares have no entry.
  const hours: Design = {
    ...design,
    smallestOpenHours: {
      before_after: { "part_share:work": 100 },
      two_selections: { "part_share:work": 200 },
    },
  };
  // Each 1-hour period: the proofs of steadyPeriods (4, 5, 5, 6), 10 h open, and 7.4, 7.6, 7.5, 7.5 h
  // of work (0.74 to 0.76, range 0.02). The whole selection holds 75 h of work and 25 h of waiting
  // in the agent time open that the test gives it, the same in both selections: a difference of 0,
  // too small to tell when the work share has a verdict.
  const periods = [7.4, 7.6, 7.5, 7.5].map((work, i) => ({
    proofs: [4, 5, 5, 6][i],
    openMs: 10 * hour,
    parts: split({ work: work * hour, waiting: (10 - work) * hour }),
  }));
  /** A selection with `openMs` of agent time open; `why` gives a null's reason or a short read. */
  const side = (
    from: number,
    openMs: number | null,
    why: Pick<Numbers, "openReason" | "sessionsShort"> = {}
  ) =>
    selection(
      from,
      { openMs, ...why, parts: split({ work: 75 * hour, waiting: 25 * hour }) },
      periods
    );
  const changeAt = t0 + 4.5 * hour;

  test("before and after: 100 hours gives the measure a verdict, and 1 ms less does not", () => {
    const at = compare(
      { baseline: side(t0, 100 * hour), compared: side(t0 + 5 * hour, 100 * hour), changeAt },
      hours
    );
    // 75 h of 100 h = 0.75 in both selections, against the range 0.02: too small to tell.
    expect(measure(at, "part_share:work").verdict).toBe("too_small_to_tell");
    expect(measure(at, "part_share:work").reason).toBeNull();
    // In the same comparison, each time-split measure with no entry is not verifiable.
    for (const name of ["part_share:waiting", "role_share:implementer", "role_share:reviewer"])
      expectNoMinimum(measure(at, name), "before and after");
    const under = compare(
      { baseline: side(t0, 100 * hour), compared: side(t0 + 5 * hour, 100 * hour - 1), changeAt },
      hours
    );
    // 1 ms under 100 h shows as 99.99 h, rounded down, never as 100.
    const work = measure(under, "part_share:work");
    expectUnder(work, "compared", "99.99", "100", "before and after");
    expect(words(work.reason)).toContain("part_share:work");
    // An hours minimum never blocks a proof rate: 20 / 75 h and 20 / $1,000 = 0.02 in both
    // selections, against periods that vary.
    expect(measure(under, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
    expect(measure(under, "proofs_per_dollar").verdict).toBe("too_small_to_tell");
  });

  test("a minimum written as a decimal is met at exactly that time: 1.1 hours is 3,960,000 ms, and 1 ms less is under it", () => {
    // As a double, 1.1 x 3,600,000 is 3,960,000.0000000005, more than the 3,960,000 ms of exactly
    // 1.1 hours. The framework, case 3: under the number blocks.
    const tenths: Design = {
      ...design,
      smallestOpenHours: { before_after: { "part_share:work": 1.1 }, two_selections: {} },
    };
    const work = (comparedOpen: number) =>
      measure(
        compare(
          { baseline: side(t0, 3_960_000), compared: side(t0 + 5 * hour, comparedOpen), changeAt },
          tenths
        ),
        "part_share:work"
      );
    expect(work(3_960_000).verdict).not.toBe("not_verifiable");
    expect(work(3_960_000).reason).toBeNull();
    expectUnder(work(3_959_999), "compared", "1.09", "1.1", "before and after");
  });

  test("an agent time of an exact hundredth of an hour shows as that hundredth: 0.29 h, 1.13 h and 2.01 h", () => {
    // 0.29 h is 1,044,000 ms, 1.13 h is 4,068,000 ms and 2.01 h is 7,236,000 ms; each is under the
    // minimum of 3 hours, and the reason gives it rounded down to 2 places, which is itself. A time
    // half a millisecond under 0.3 h shows as 0.29.
    const three: Design = {
      ...design,
      smallestOpenHours: { before_after: { "part_share:work": 3 }, two_selections: {} },
    };
    const work = (comparedOpen: number) =>
      measure(
        compare(
          { baseline: side(t0, 3 * hour), compared: side(t0 + 5 * hour, comparedOpen), changeAt },
          three
        ),
        "part_share:work"
      );
    for (const [ms, shown] of [
      [1_044_000, "0.29"],
      [4_068_000, "1.13"],
      [7_236_000, "2.01"],
      [1_079_999.5, "0.29"],
    ] as const)
      expectUnder(work(ms), "compared", shown, "3", "before and after");
  });

  test("two selections: 200 hours gives the measure a verdict, 1 ms less does not, and 100 is not enough", () => {
    const at = compare(
      { baseline: side(t0, 200 * hour), compared: side(t0 + 5 * hour, 200 * hour), changeAt: null },
      hours
    );
    // 75 h of 200 h = 0.375 in both selections, against the range 0.02: too small to tell.
    expect(measure(at, "part_share:work").verdict).toBe("too_small_to_tell");
    expectNoMinimum(measure(at, "part_share:waiting"), "two-selection");
    const under = compare(
      {
        baseline: side(t0, 200 * hour - 1),
        compared: side(t0 + 5 * hour, 200 * hour),
        changeAt: null,
      },
      hours
    );
    expectUnder(measure(under, "part_share:work"), "baseline", "199.99", "200", "two-selection");
    expect(words(measure(under, "part_share:work").reason)).toContain("part_share:work");
    // 100 hours is enough before and after, not with two selections.
    const short = compare(
      { baseline: side(t0, 100 * hour), compared: side(t0 + 5 * hour, 100 * hour), changeAt: null },
      hours
    );
    expectUnder(measure(short, "part_share:work"), "baseline", "100", "200", "two-selection");
  });

  test("the baseline is named before the compared selection", () => {
    const result = compare(
      { baseline: side(t0, 50 * hour), compared: side(t0 + 5 * hour, 60 * hour), changeAt },
      hours
    );
    expectUnder(measure(result, "part_share:work"), "baseline", "50", "100", "before and after");
  });

  test("unknown agent time gives its reason, never 0", () => {
    const unknown = compare(
      {
        baseline: side(t0, null, { openReason: "2 sessions have no hours" }),
        compared: side(t0 + 5 * hour, 100 * hour),
        changeAt,
      },
      hours
    );
    const work = measure(unknown, "part_share:work");
    expect(work.verdict).toBe("not_verifiable");
    expect(work.baseline).toBeNull();
    expect(words(work.reason)).toContain("baseline");
    expect(work.reason).toContain("2 sessions have no hours");
    const later = compare(
      {
        baseline: side(t0, 100 * hour),
        compared: side(t0 + 5 * hour, null, { openReason: "COMPARED-OPEN-UNKNOWN" }),
        changeAt,
      },
      hours
    );
    const unknownLater = measure(later, "part_share:work");
    expect(unknownLater.verdict).toBe("not_verifiable");
    expect(unknownLater.compared).toBeNull();
    expect(words(unknownLater.reason)).toContain("compared");
    // No number of hours stands in for the unknown time.
    expect(unknownLater.reason).not.toMatch(/\d+(\.\d+)? hours/);
  });

  test("agent time read short counts as read for the minimum, and its reason blocks the share at case 4", () => {
    // The compared selection's agent time is known, and its session records were read short. With
    // 60 h, under 100 h, case 3 names the 60 h; with 100 h, the short read decides at case 4.
    const short = "SESSIONS-SHORT";
    const at = (comparedOpen: number) =>
      measure(
        compare(
          {
            baseline: side(t0, 100 * hour),
            compared: side(t0 + 5 * hour, comparedOpen, { sessionsShort: short }),
            changeAt,
          },
          hours
        ),
        "part_share:work"
      );
    const under = at(60 * hour);
    expectUnder(under, "compared", "60", "100", "before and after");
    expect(under.reason).not.toContain(short);
    expect(under.compared_reason).toContain(short);
    const atMinimum = at(100 * hour);
    expect(atMinimum.verdict).toBe("not_verifiable");
    expect(atMinimum.compared).toBeNull();
    expect(atMinimum.reason).toBe(short);
  });

  test("a minimum of 0 hours is met by a known agent time, and an unknown agent time still gives the minimum's reason", () => {
    // The framework, case 3: the agent time open, as read, is unknown or under the number. An unknown
    // agent time is not a time at or over 0 hours, so it decides at case 3, not at case 4.
    const none: Design = {
      ...design,
      smallestOpenHours: { before_after: { "part_share:work": 0 }, two_selections: {} },
    };
    const work = (baseline: Selection) =>
      measure(
        compare({ baseline, compared: side(t0 + 5 * hour, 100 * hour), changeAt }, none),
        "part_share:work"
      );
    const met = work(side(t0, 100 * hour));
    expect(met.verdict).toBe("too_small_to_tell");
    expect(met.reason).toBeNull();
    // The method shows the minimum of 0 hours as 0, a number, not as null (no minimum).
    const shown = compare(
      { baseline: side(t0, 100 * hour), compared: side(t0 + 5 * hour, 100 * hour), changeAt },
      none
    ).method.smallest_open_hours;
    expect([shown["part_share:work"], shown["part_share:waiting"]]).toEqual([0, null]);
    const unknown = work(side(t0, null, { openReason: "OPEN-UNKNOWN" }));
    expect(unknown.verdict).toBe("not_verifiable");
    expect(unknown.reason).toBe("The baseline selection's agent time is unknown: OPEN-UNKNOWN");
    expect(unknown.baseline_reason).toBe("OPEN-UNKNOWN");
  });

  test("an agent time that is not a finite number is unknown at the minimum, in either selection, and no number of hours stands in for it", () => {
    // The comparison takes a number that is not finite as unknown; at case 3 the agent time open, as
    // read, is then unknown, the baseline's first. The detail after the colon has no document words:
    // it names the number.
    for (const open of [Number.POSITIVE_INFINITY, Number.NaN])
      for (const name of ["baseline", "compared"] as const) {
        const bad = side(name === "baseline" ? t0 : t0 + 5 * hour, open);
        const good = side(name === "baseline" ? t0 + 5 * hour : t0, 100 * hour);
        const work = measure(
          compare(
            name === "baseline"
              ? { baseline: bad, compared: good, changeAt }
              : { baseline: good, compared: bad, changeAt },
            hours
          ),
          "part_share:work"
        );
        expect(work.verdict).toBe("not_verifiable");
        expect(work.reason).toStartWith(`The ${name} selection's agent time is unknown: `);
        expect(words(work.reason)).toContain(String(open));
        expect(work.reason).not.toContain("hours");
        expect(work[name]).toBeNull();
        expect(words(work[`${name}_reason`])).toContain(String(open));
        expect(work.difference).toBeNull();
      }
  });

  test("a minimum written with an exponent is read at its power of ten: 1 hour meets 1e-7 hours, and 100 hours is under 1e+21 hours", () => {
    const at = (smallest: number, open: number) =>
      measure(
        compare(
          { baseline: side(t0, open), compared: side(t0 + 5 * hour, open), changeAt },
          {
            ...design,
            smallestOpenHours: {
              before_after: { "part_share:work": smallest },
              two_selections: {},
            },
          }
        ),
        "part_share:work"
      );
    // JavaScript writes each of these numbers with an exponent.
    expect([String(1e-7), String(1e21)]).toEqual(["1e-7", "1e+21"]);
    // 75 h of work in 1 h open in both selections: a difference of 0, too small to tell.
    const met = at(1e-7, hour);
    expect(met.verdict).toBe("too_small_to_tell");
    expect(met.reason).toBeNull();
    const under = at(1e21, 100 * hour);
    expect(under.verdict).toBe("not_verifiable");
    expect(words(under.reason)).toContain("baseline");
    expect(under.reason).toContain("fewer than");
  });
});

describe("the shipped design", () => {
  test("before and after, no time-split measure has an hours minimum, so each is not verifiable, and the proof rates keep their verdicts", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 20 }, varyingSplit),
      compared: selection(t0 + 5 * hour, { proofs: 32 }, varyingSplit),
      changeAt: t0 + 4.5 * hour,
    });
    // 20 / 40 h = 0.5 before and 32 / 40 h = 0.8 after: 0.3 > 0.2, real. 20 / $1,000 = 0.02 before
    // and 0.032 after, against periods 0.016 to 0.024: 0.012 > 0.008, real.
    expect(measure(result, "proofs_per_agent_hour").verdict).toBe("real");
    expect(measure(result, "proofs_per_dollar").verdict).toBe("real");
    const shares = result.measures.filter((m) => !m.measure.startsWith("proofs_"));
    // The API design gives the measures as a set: compared as a set, in any order. Each of the 20
    // parts has its share, whether these selections give it or not, and each share decides at
    // case 3, before its unknown input.
    expect(new Set(shares.map((m) => m.measure))).toEqual(
      new Set([
        ...apiParts.map((part) => `part_share:${part}`),
        "role_share:implementer",
        "role_share:reviewer",
      ])
    );
    expect(shares).toHaveLength(22);
    for (const m of shares) expectNoMinimum(m, "before and after");
  });

  test("with two selections, the reason names that form", () => {
    const result = compare({
      baseline: selection(t0, { proofs: 40 }, varyingSplit),
      compared: selection(t0 + 5 * hour, { proofs: 40 }, varyingSplit),
      changeAt: null,
    });
    expectNoMinimum(measure(result, "part_share:work"), "two-selection");
    // 40 / 40 h = 1 in both selections: too small to tell.
    expect(measure(result, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
  });

  // The calibration's one entry: the share of waiting with two selections, 4,096 h of agent time
  // open in each selection. Each whole window here holds 4,096 h open (or 1 ms less), 40 h of work
  // and 40 proofs; the periods are those of varyingSplit, whose waiting shares are 2.5 h of 12.4,
  // 12.5, 12.6 and 12.5 h. The comparison reads whole windows and periods as the route gives
  // them, so it does not check that the periods add up to the whole.
  const openWhole = (openMs: number, waitingHours: number): Numbers => ({
    proofs: 40,
    openMs,
    parts: split({ work: 40 * hour, waiting: waitingHours * hour }),
  });
  const twoSelections = (baselineOpen: number, comparedOpen: number) =>
    compare({
      baseline: selection(t0, openWhole(baselineOpen, 819.2), varyingSplit),
      compared: selection(t0 + 5 * hour, openWhole(comparedOpen, 1228.8), varyingSplit),
      changeAt: null,
    });

  test("with two selections, the share of waiting gets a verdict from 4,096 hours of agent time open in each selection", () => {
    // 819.2 h / 4,096 h = 0.2 and 1,228.8 h / 4,096 h = 0.3: the difference 0.1 is larger than
    // the spread, the larger range of the periods' waiting shares (2.5/12.4 - 2.5/12.6 = 0.0032).
    const m = measure(twoSelections(4096 * hour, 4096 * hour), "part_share:waiting");
    expect(m.verdict).toBe("real");
    expect(m.baseline).toBe(0.2);
    expect(m.compared).toBe(0.3);
  });

  test("1 ms under 4,096 hours in either selection makes the share of waiting not verifiable, naming that selection", () => {
    expectUnder(
      measure(twoSelections(4096 * hour - 1, 4096 * hour), "part_share:waiting"),
      "baseline",
      "4095.99",
      "4096",
      "two-selection"
    );
    expectUnder(
      measure(twoSelections(4096 * hour, 4096 * hour - 1), "part_share:waiting"),
      "compared",
      "4095.99",
      "4096",
      "two-selection"
    );
  });

  test("the share of waiting has no hours minimum before and after, and no other share has one with two selections", () => {
    const before = compare({
      baseline: selection(t0, openWhole(4096 * hour, 819.2), varyingSplit),
      compared: selection(t0 + 5 * hour, openWhole(4096 * hour, 1228.8), varyingSplit),
      changeAt: t0 + 4.5 * hour,
    });
    expectNoMinimum(measure(before, "part_share:waiting"), "before and after");
    expectNoMinimum(
      measure(twoSelections(4096 * hour, 4096 * hour), "part_share:work"),
      "two-selection"
    );
  });

  test("in each form, each part, tool and role share has a null hours minimum and the no-minimum reason, but the share of waiting with two selections", () => {
    // The framework, "The smallest agent time open": in this version only the share of the part
    // waiting has a number, 4,096 hours, for the two-selection form only; a measure with no number
    // for the form answers "not verifiable" (case 3). Each whole holds 4,096 h open, three parts,
    // two tool classes and two roles.
    const whole = (waitingHours: number): Numbers => ({
      ...openWhole(4096 * hour, waitingHours),
      parts: split({ work: 40 * hour, model_work: 20 * hour, waiting: waitingHours * hour }),
      tools: { bash: 8 * hour, edit: 4 * hour },
    });
    const periods = varyingSplit.map((p) => ({ ...p, tools: { bash: 2 * hour, edit: hour } }));
    const names = [
      ...apiParts.map((part) => `part_share:${part}`),
      "role_share:implementer",
      "role_share:reviewer",
      "tool_share:bash",
      "tool_share:edit",
    ];
    const forms: [number | null, FormName, Record<string, number>][] = [
      [t0 + 4.5 * hour, "before and after", {}],
      [null, "two-selection", { "part_share:waiting": 4096 }],
    ];
    for (const [changeAt, form, entries] of forms) {
      const result = compare({
        baseline: selection(t0, whole(819.2), periods),
        compared: selection(t0 + 5 * hour, whole(1228.8), periods),
        changeAt,
      });
      expect(result.method.smallest_open_hours).toEqual(
        Object.fromEntries(names.map((name) => [name, entries[name] ?? null]))
      );
      for (const name of names.filter((n) => !(n in entries)))
        expect([name, measure(result, name).verdict, measure(result, name).reason]).toEqual([
          name,
          "not_verifiable",
          `The measure ${name} has no smallest agent time open for the ${form} form in the design that this comparison applies.`,
        ]);
    }
    // The control: with two selections, the share of waiting meets its minimum and gets a verdict.
    expect(measure(twoSelections(4096 * hour, 4096 * hour), "part_share:waiting").verdict).toBe(
      "real"
    );
  });
});

describe("each number of a measure comes with its own reason", () => {
  test("a measure gives each number with its reason, then the verdict with its reason", () => {
    // Every number is known, so each reason beside a number is null; the verdict is real (0.3 >
    // 0.2), so its reason is null too.
    const m = measure(
      compare({
        baseline: selection(t0, { proofs: 20 }, steadyPeriods),
        compared: selection(t0 + 5 * hour, { proofs: 32 }, steadyPeriods),
        changeAt: t0 + 4.5 * hour,
      }),
      "proofs_per_agent_hour"
    );
    expect(m.verdict).toBe("real");
    expect([m.baseline_reason, m.compared_reason, m.spread_reason, m.reason]).toEqual([
      null,
      null,
      null,
      null,
    ]);
  });

  test("a null baseline keeps its own reason when the change time decides the verdict", () => {
    // The compared selection starts at 04:00Z, before the change at 04:30Z, and the baseline's
    // agent time is unknown.
    const why = "OPEN-REASON-A: 2 sessions have no hours";
    const m = measure(
      compare(
        {
          baseline: selection(t0, { openMs: null, openReason: why }, steadyPeriods),
          compared: selection(t0 + 4 * hour, {}, steadyPeriods),
          changeAt: t0 + 4.5 * hour,
        },
        met
      ),
      "part_share:work"
    );
    expect(m.verdict).toBe("not_verifiable");
    expect(m.baseline).toBeNull();
    expect(m.baseline_reason).toContain(why);
    expect(m.reason).not.toContain(why);
    // 40 h of 50 h open.
    expect(m.compared).toBeCloseTo(0.8, 12);
    expect(m.compared_reason).toBeNull();
    expect(m.difference).toBeNull();
  });

  test("two null wholes each give their own reason, and the baseline's decides", () => {
    // Both wholes' agent time is unknown, with different reasons.
    const before = "OPEN-REASON-BASE";
    const after = "OPEN-REASON-COMPARED";
    const m = measure(
      compare(
        {
          baseline: selection(t0, { openMs: null, openReason: before }, steadyPeriods),
          compared: selection(t0 + 5 * hour, { openMs: null, openReason: after }, steadyPeriods),
          changeAt: t0 + 4.5 * hour,
        },
        met
      ),
      "part_share:work"
    );
    expect(m.baseline_reason).toBe(before);
    expect(m.compared_reason).toBe(after);
    expect(m.difference).toBeNull();
    expect(m.reason).toBe(`The baseline selection's agent time is unknown: ${before}`);
  });

  test("an unknown spread gives its own reason, also when an unknown whole decides", () => {
    // The baseline's whole build wait is unknown, and so is its second period's,
    // with another reason. Each other period has 0 h of build wait.
    const wholeWhy = "WHOLE-BW";
    const periodWhy = "PERIOD-BW";
    const periods = [0, 1, 2, 3].map((i) => ({
      parts: split(
        { work: 10 * hour, waiting: 2.5 * hour, build_wait: i === 1 ? null : 0 },
        i === 1 ? { build_wait: periodWhy } : {}
      ),
    }));
    const whole = split(
      { work: 40 * hour, waiting: 10 * hour, build_wait: null },
      { build_wait: wholeWhy }
    );
    const m = measure(
      compare(
        {
          baseline: selection(t0, { parts: whole }, periods),
          compared: selection(t0 + 5 * hour, {}, steadyPeriods),
          changeAt: t0 + 4.5 * hour,
        },
        met
      ),
      "part_share:build_wait"
    );
    expect(m.spread).toBeNull();
    expect(m.spread_reason).toContain(periodWhy);
    expect(m.baseline_reason).toContain(wholeWhy);
    expect(m.reason).toBe(m.baseline_reason);
  });
});

describe("when a case decides the verdict, each null number keeps its own reason", () => {
  // API design, "The comparison": "Every other null keeps its own reason in baseline_reason,
  // compared_reason or spread_reason". In each test the baseline's period from 01:00Z to 02:00Z
  // has a null input, so the spread is unknown, while an earlier case decides the verdict.
  const reasons = (m: MeasureResult) => ({
    baseline_reason: m.baseline_reason,
    compared_reason: m.compared_reason,
    spread_reason: m.spread_reason,
    reason: m.reason,
  });
  const spread = (why: string) =>
    `The spread is unknown: the period from 2026-12-27T01:00:00Z to 2026-12-27T02:00:00Z has no value (${why}).`;
  const withNull = (input: Numbers) =>
    steadyPeriods.map((p, i) => (i === 1 ? { ...p, ...input } : p));

  test("a change case: the baseline's, the compared selection's and the spread's reasons stay", () => {
    const cases = [
      [
        t0 + 4 * hour,
        t0 + 4.5 * hour,
        "The compared selection starts before the change: it starts at 2026-12-27T04:00:00Z, and the change is at 2026-12-27T04:30:00Z.",
      ],
      [
        t0 + 4 * hour,
        t0 + 4 * hour + 1,
        "The compared selection starts before the change: it starts at 2026-12-27T04:00:00Z, and the change is at 2026-12-27T04:00:00.001Z.",
      ],
      [
        t0 + 5 * hour,
        t0 + 3.5 * hour,
        "The before selection ends after the change: it ends at 2026-12-27T04:00:00Z, and the change is at 2026-12-27T03:30:00Z.",
      ],
      [
        t0 + 5 * hour,
        t0 + 4 * hour - 1,
        "The before selection ends after the change: it ends at 2026-12-27T04:00:00Z, and the change is at 2026-12-27T03:59:59.999Z.",
      ],
    ] as const;
    for (const [comparedFrom, changeAt, decides] of cases) {
      const m = measure(
        compare({
          baseline: selection(
            t0,
            { usd: null, usdReason: "BASE-COST" },
            withNull({ usd: null, usdReason: "PERIOD-COST" })
          ),
          compared: selection(comparedFrom, { usd: null, usdReason: "COMP-COST" }, steadyPeriods),
          changeAt,
        }),
        "proofs_per_dollar"
      );
      expect(reasons(m)).toEqual({
        baseline_reason: "BASE-COST",
        compared_reason: "COMP-COST",
        spread_reason: spread("PERIOD-COST"),
        reason: decides,
      });
    }
  });

  test("the compared selection's proofs under the minimum: the spread's reason stays", () => {
    const m = measure(
      compare({
        baseline: selection(t0, {}, withNull({ usd: null, usdReason: "PERIOD-COST" })),
        compared: selection(t0 + 5 * hour, { proofs: 19 }, steadyPeriods),
        changeAt: t0 + 4.5 * hour,
      }),
      "proofs_per_dollar"
    );
    expect(reasons(m)).toEqual({
      baseline_reason: null,
      compared_reason: null,
      spread_reason: spread("PERIOD-COST"),
      reason:
        "The compared selection has 19 delivered proofs, fewer than 20, the smallest number for the before and after form.",
    });
  });

  test("the compared selection's agent time under the minimum: the spread's reason stays", () => {
    const m = measure(
      compare(
        {
          baseline: selection(
            t0,
            {},
            steadyPeriods.map((p, i) =>
              i === 1
                ? {
                    proofs: p.proofs,
                    parts: split({ work: 10 * hour, waiting: null }, { waiting: "PERIOD-WAIT" }),
                  }
                : p
            )
          ),
          compared: selection(t0 + 5 * hour, { openMs: 39 * hour }, steadyPeriods),
          changeAt: t0 + 4.5 * hour,
        },
        met
      ),
      "part_share:waiting"
    );
    expect(reasons(m)).toEqual({
      baseline_reason: null,
      compared_reason: null,
      spread_reason: spread("PERIOD-WAIT"),
      reason:
        "The compared selection has 39 hours of agent time, fewer than 40, the smallest number for part_share:waiting in the before and after form.",
    });
  });
});

describe("a share whose agent time open is null keeps every reason", () => {
  // API design, the comparison: when `open_ms` is null, each part and tool share is null with
  // `open_ms_unknown` as its reason; when the share's own input is null too, its reason names both,
  // the input's own reason first and then `open_ms_unknown`. When the session records are not read
  // through the window's end, each role share is null with the window's reason for its work.
  const changeAt = t0 + 4.5 * hour;
  const shares = (baseline: Numbers) =>
    compare(
      {
        baseline: selection(t0, baseline, steadyPeriods),
        compared: selection(t0 + 5 * hour, { tools: { bash: 4 * hour } }, steadyPeriods),
        changeAt,
      },
      met
    );
  const reasons = (result: Comparison, names: string[]) =>
    names.map((name) => measure(result, name).baseline_reason);

  test("a null input and a null agent time give both reasons, the input's first", () => {
    const result = shares({
      openMs: null,
      openReason: "OPEN-NULL",
      parts: split({ work: 40 * hour, waiting: null }, { waiting: "PART-NULL" }),
      toolsReason: "TOOLS-NULL",
    });
    expect(reasons(result, ["part_share:waiting", "tool_share:bash"])).toEqual([
      "PART-NULL OPEN-NULL",
      "TOOLS-NULL OPEN-NULL",
    ]);
  });

  test("a known input and a null agent time give the agent time's reason", () => {
    const result = shares({ openMs: null, openReason: "OPEN-NULL", tools: { bash: 4 * hour } });
    expect(reasons(result, ["part_share:waiting", "tool_share:bash"])).toEqual([
      "OPEN-NULL",
      "OPEN-NULL",
    ]);
  });

  test("with the session records read short, a known input and a null agent time give the short read and the agent time's reason", () => {
    const result = shares({
      openMs: null,
      openReason: "OPEN-NULL",
      tools: { bash: 4 * hour },
      sessionsShort: "SESSIONS-SHORT",
    });
    expect(reasons(result, ["part_share:waiting", "tool_share:bash"])).toEqual([
      "SESSIONS-SHORT OPEN-NULL",
      "SESSIONS-SHORT OPEN-NULL",
    ]);
  });

  test("with the session records read short, a null input and a null agent time name the short read once, then the input's reason, then the agent time's", () => {
    const result = shares({
      openMs: null,
      openReason: "OPEN-NULL",
      parts: split({ work: 40 * hour, waiting: null }, { waiting: "PART-NULL" }),
      toolsReason: "TOOLS-NULL",
      sessionsShort: "SESSIONS-SHORT",
    });
    expect(reasons(result, ["part_share:waiting", "tool_share:bash"])).toEqual([
      "SESSIONS-SHORT PART-NULL OPEN-NULL",
      "SESSIONS-SHORT TOOLS-NULL OPEN-NULL",
    ]);
  });

  test("with the session records read short, a null input and a known agent time give the input's reason, which holds the short read once", () => {
    const result = shares({
      parts: split({ work: 40 * hour, waiting: null }, { waiting: "PART-NULL" }),
      toolsReason: "TOOLS-NULL",
      sessionsShort: "SESSIONS-SHORT",
    });
    expect(reasons(result, ["part_share:waiting", "tool_share:bash"])).toEqual([
      "SESSIONS-SHORT PART-NULL",
      "SESSIONS-SHORT TOOLS-NULL",
    ]);
  });

  test("a window with no roles gives each role share exactly the reason of the window's work", () => {
    for (const short of [{}, { sessionsShort: "SESSIONS-SHORT" }]) {
      const result = shares({
        parts: split({ work: null, waiting: 10 * hour }, { work: "WORK-NULL" }),
        roleWork: split({}),
        ...short,
      });
      const work = "sessionsShort" in short ? "SESSIONS-SHORT WORK-NULL" : "WORK-NULL";
      expect(reasons(result, ["role_share:implementer", "role_share:reviewer"])).toEqual([
        work,
        work,
      ]);
    }
  });
});

describe("a measure whose input and divisor are both null keeps both reasons, each text once", () => {
  // API design v66, "The comparison": a share whose own input and `open_ms` are both null names both
  // reasons, "the input's own reason first and then `open_ms_unknown`, so that no reason is lost";
  // the framework, "The verdict": each null keeps its own reason. The same holds for each proof rate
  // (the count, and the work or the cost) and each role share (the role's work and the work). The
  // reasons compare as whole texts: a text equal to one already given appears once, and a text that
  // holds another, or is held in it, is a text of its own. Before and after, with `met`; only the
  // baseline's whole has nulls.
  const changeAt = t0 + 4.5 * hour;
  /** The baseline's whole with the measure's input null for `input` and its divisor for `divisor`. */
  const nulls = {
    proofs_per_agent_hour: (input: string, divisor: string): Numbers => ({
      proofs: null,
      proofsReason: input,
      parts: split({ work: null, waiting: 10 * hour }, { work: divisor }),
    }),
    proofs_per_dollar: (input: string, divisor: string): Numbers => ({
      proofs: null,
      proofsReason: input,
      usd: null,
      usdReason: divisor,
    }),
    "part_share:waiting": (input: string, divisor: string): Numbers => ({
      openMs: null,
      openReason: divisor,
      parts: split({ work: 40 * hour, waiting: null }, { waiting: input }),
    }),
    "tool_share:bash": (input: string, divisor: string): Numbers => ({
      openMs: null,
      openReason: divisor,
      toolsReason: input,
    }),
    "role_share:implementer": (input: string, divisor: string): Numbers => ({
      parts: split({ work: null, waiting: 10 * hour }, { work: divisor }),
      roleWork: split({ implementer: null, reviewer: 15 * hour }, { implementer: input }),
    }),
  };
  const result = (baseline: Numbers) =>
    compare(
      {
        baseline: selection(t0, baseline, steadyPeriods),
        compared: selection(t0 + 5 * hour, { tools: { bash: 4 * hour } }, steadyPeriods),
        changeAt,
      },
      met
    );
  // The input's reason, the divisor's reason, and the value's reason that names both.
  const texts: [string, string, string][] = [
    ["INPUT-NULL", "DIVISOR-NULL", "INPUT-NULL DIVISOR-NULL"],
    [
      "Waiting source missing.",
      "Cannot count open time. Waiting source missing.",
      "Waiting source missing. Cannot count open time. Waiting source missing.",
    ],
    ["unknown", "The agent time is unknown.", "unknown The agent time is unknown."],
    [
      "Store refused.",
      "Store refused. Open time unknown.",
      "Store refused. Store refused. Open time unknown.",
    ],
    ["No waiting: Store refused.", "Store refused.", "No waiting: Store refused. Store refused."],
    ["Store refused.", "Store refused.", "Store refused."],
  ];

  for (const [name, of] of Object.entries(nulls))
    test(`${name}: the input's reason, then the divisor's, each a whole text, once`, () => {
      const given = texts.map(([input, divisor]) => {
        const m = measure(result(of(input, divisor)), name);
        expect([m.baseline, m.verdict]).toEqual([null, "not_verifiable"]);
        return m.baseline_reason;
      });
      expect(given).toEqual(texts.map(([, , both]) => both));
    });

  test("with each source read short, each short read appears once, before the reason of its own number", () => {
    const input = "INPUT-NULL";
    const divisor = "DIVISOR-NULL";
    const rows: [string, Numbers, string][] = [
      [
        "proofs_per_agent_hour",
        {
          ...nulls.proofs_per_agent_hour(input, divisor),
          proofsShort: "MERGES-SHORT",
          sessionsShort: "SESSIONS-SHORT",
        },
        "MERGES-SHORT INPUT-NULL SESSIONS-SHORT DIVISOR-NULL",
      ],
      [
        "proofs_per_dollar",
        {
          ...nulls.proofs_per_dollar(input, divisor),
          proofsShort: "MERGES-SHORT",
          usdShort: "CALLS-SHORT",
        },
        "MERGES-SHORT INPUT-NULL CALLS-SHORT DIVISOR-NULL",
      ],
      [
        "part_share:waiting",
        { ...nulls["part_share:waiting"](input, divisor), sessionsShort: "SESSIONS-SHORT" },
        "SESSIONS-SHORT INPUT-NULL DIVISOR-NULL",
      ],
      [
        "tool_share:bash",
        { ...nulls["tool_share:bash"](input, divisor), sessionsShort: "SESSIONS-SHORT" },
        "SESSIONS-SHORT INPUT-NULL DIVISOR-NULL",
      ],
      [
        "role_share:implementer",
        { ...nulls["role_share:implementer"](input, divisor), sessionsShort: "SESSIONS-SHORT" },
        "SESSIONS-SHORT INPUT-NULL DIVISOR-NULL",
      ],
    ];
    expect(rows.map(([name, baseline]) => measure(result(baseline), name).baseline_reason)).toEqual(
      rows.map(([, , both]) => both)
    );
  });

  test("a null input over a divisor of 0 keeps the input's own reason", () => {
    // The divisor is known (0), so only the input's reason is the reason of a null number.
    const rows: [string, Numbers][] = [
      ["proofs_per_agent_hour", { proofs: null, proofsReason: "INPUT-NULL", work: 0 }],
      ["proofs_per_dollar", { proofs: null, proofsReason: "INPUT-NULL", usd: 0 }],
      [
        "part_share:waiting",
        { openMs: 0, parts: split({ work: 40 * hour, waiting: null }, { waiting: "INPUT-NULL" }) },
      ],
      ["tool_share:bash", { openMs: 0, toolsReason: "INPUT-NULL" }],
      [
        "role_share:implementer",
        {
          work: 0,
          roleWork: split({ implementer: null, reviewer: 0 }, { implementer: "INPUT-NULL" }),
        },
      ],
    ];
    for (const [name, baseline] of rows) {
      const m = measure(result(baseline), name);
      expect([name, m.baseline, m.baseline_reason, m.verdict]).toEqual([
        name,
        null,
        "INPUT-NULL",
        "not_verifiable",
      ]);
    }
  });
});

describe("a number that is not finite is unknown, with a reason that names it", () => {
  // The comparison reads a number that is not finite as unknown, never as a value: at case 3 for the
  // delivered proofs and the agent time open, as for a null, and at case 4 for every input. The
  // documents give no words for the reason, so each test checks it by its parts: it names the
  // number and the value as given, and says that the value is not a finite number.
  // JSON carries no such number: only a caller of `compare` itself gives one. Before and after, with
  // `met`.
  const changeAt = t0 + 4.5 * hour;
  const run = (baseline: Numbers, compared: Numbers = {}) =>
    compare(
      {
        baseline: selection(t0, baseline, steadyPeriods),
        compared: selection(
          t0 + 5 * hour,
          { tools: { bash: 4 * hour }, ...compared },
          steadyPeriods
        ),
        changeAt,
      },
      met
    );

  test("a delivered-proof count that is not finite is unknown at the proof minimum, in either selection, the baseline's first", () => {
    for (const bad of [Number.NaN, Number.POSITIVE_INFINITY]) {
      // The baseline's count beside a compared selection under the minimum, and the compared
      // selection's count beside a baseline that meets it.
      for (const [name, result] of [
        ["baseline", run({ proofs: bad }, { proofs: 10 })],
        ["compared", run({}, { proofs: bad })],
      ] as const)
        for (const rate of ["proofs_per_agent_hour", "proofs_per_dollar"]) {
          const m = measure(result, rate);
          expect(m.verdict).toBe("not_verifiable");
          expect(m.reason).toStartWith(`The ${name} selection's delivered proofs are unknown: `);
          expect(words(m.reason)).toContain(String(bad));
          expect(m[name]).toBeNull();
          expect(words(m[`${name}_reason`])).toContain(String(bad));
        }
    }
  });

  test("each number that a measure reads leaves the measure unknown when it is not finite, with a reason, never a value", () => {
    // Each row: the kind, its numbers, the measures it feeds, and the words that name the number.
    const rows: [string, Numbers, string[], string[]][] = [
      [
        "the delivered proofs",
        { proofs: Number.NaN },
        ["proofs_per_agent_hour", "proofs_per_dollar"],
        ["delivered", "proofs"],
      ],
      ["the model cost", { usd: Number.NaN }, ["proofs_per_dollar"], ["model", "cost"]],
      [
        "the agent time open",
        { openMs: Number.NaN },
        ["part_share:work", "part_share:waiting", "tool_share:bash"],
        ["agent", "time"],
      ],
      [
        "a part",
        { parts: split({ work: 40 * hour, waiting: Number.NaN }) },
        ["part_share:waiting"],
        ["part", "waiting"],
      ],
      [
        "the work",
        { work: Number.NaN },
        [
          "proofs_per_agent_hour",
          "part_share:work",
          "role_share:implementer",
          "role_share:reviewer",
        ],
        ["agent", "work"],
      ],
      [
        "a tool class's work",
        { tools: { bash: Number.NaN } },
        ["tool_share:bash"],
        ["tool", "work", "bash"],
      ],
      [
        "a role's work",
        { roleWork: split({ implementer: Number.NaN, reviewer: 15 * hour }) },
        ["role_share:implementer"],
        ["role", "implementer"],
      ],
    ];
    for (const [kind, baseline, names, named] of rows) {
      const result = run(baseline);
      for (const name of names) {
        const m = measure(result, name);
        expect([kind, name, m.baseline, m.difference, m.verdict]).toEqual([
          kind,
          name,
          null,
          null,
          "not_verifiable",
        ]);
        for (const word of [...named, "NaN"]) {
          expect(words(m.baseline_reason)).toContain(word);
          expect(words(m.reason)).toContain(word);
        }
        expect(m.baseline_reason).toContain("not a finite number");
      }
      // The control: the same measures with the numbers known have a value.
      for (const name of names) expect(measure(run({}), name).baseline).not.toBeNull();
    }
  });

  test("a number that is not finite from a source read short keeps both reasons, the short read first", () => {
    const proofs = run({ proofs: Number.NaN, proofsShort: "MERGES-SHORT" });
    const perDollar = measure(proofs, "proofs_per_dollar");
    expect(perDollar.baseline_reason).toStartWith("MERGES-SHORT ");
    expect(words(perDollar.baseline_reason)).toContain("NaN");
    expect(perDollar.reason).toStartWith(
      "The baseline selection's delivered proofs are unknown: MERGES-SHORT "
    );
    expect(words(perDollar.reason)).toContain("NaN");
    const cost = measure(
      run({ usd: Number.POSITIVE_INFINITY, usdShort: "CALLS-SHORT" }),
      "proofs_per_dollar"
    );
    expect(cost.baseline_reason).toStartWith("CALLS-SHORT ");
    expect(words(cost.baseline_reason)).toContain("Infinity");
    expect(cost.reason).toBe(cost.baseline_reason);
    const open = measure(
      run({ openMs: Number.NaN, sessionsShort: "SESSIONS-SHORT" }),
      "part_share:work"
    );
    expect(open.baseline_reason).toStartWith("SESSIONS-SHORT ");
    expect(words(open.baseline_reason)).toContain("NaN");
    expect(open.reason).toStartWith(
      "The baseline selection's agent time is unknown: SESSIONS-SHORT "
    );
    expect(words(open.reason)).toContain("NaN");
  });
});

describe("the order of the reasons of case 4 for one measure", () => {
  // Each selection meets the hours minimum of `met`, so no case before case 4 decides. Each window
  // holds the work and the waiting of `window`; each period has 0 h of build wait unless the test
  // says otherwise.
  const changeAt = t0 + 4.5 * hour;
  const parts = (hours: number, buildWait: number | null, why?: string) =>
    split(
      { work: 10 * hour * hours, waiting: 2.5 * hour * hours, build_wait: buildWait },
      why === undefined ? {} : { build_wait: why }
    );
  const zeroPeriods = [0, 1, 2, 3].map(() => ({ parts: parts(1, 0) }));
  const buildWait = (baseline: Selection, compared: Selection) =>
    measure(compare({ baseline, compared, changeAt }, met), "part_share:build_wait");

  test("the baseline whole's reason comes before the compared whole's", () => {
    // Both wholes' build wait is unknown, each with its own reason.
    const m = buildWait(
      selection(t0, { parts: parts(4, null, "BASELINE-WHOLE") }, zeroPeriods),
      selection(t0 + 5 * hour, { parts: parts(4, null, "COMPARED-WHOLE") }, zeroPeriods)
    );
    expect(m.verdict).toBe("not_verifiable");
    expect(m.reason).toContain("BASELINE-WHOLE");
    expect(m.reason).not.toContain("COMPARED-WHOLE");
  });

  test("each whole's reason comes before a period's", () => {
    // A before period's build wait is unknown, and so is one whole's, with
    // another reason; in either selection, the whole's reason decides.
    const periods = zeroPeriods.map((p, i) =>
      i === 2 ? { parts: parts(1, null, "PERIOD-REASON") } : p
    );
    const known = { parts: parts(4, 0) };
    for (const [before, after, why] of [
      [{ parts: parts(4, null, "BASELINE-WHOLE") }, known, "BASELINE-WHOLE"],
      [known, { parts: parts(4, null, "COMPARED-WHOLE") }, "COMPARED-WHOLE"],
    ] as const) {
      const m = buildWait(
        selection(t0, before, periods),
        selection(t0 + 5 * hour, after, zeroPeriods)
      );
      expect(m.verdict).toBe("not_verifiable");
      expect(m.reason).toContain(why);
      expect(m.reason).not.toContain("PERIOD-REASON");
    }
  });
});

describe("the boundaries of a verdict are exact, not rounded", () => {
  const changeAt = t0 + 4.5 * hour;
  const pair = (name: string, before: Numbers, after: Numbers, periods: Numbers[]) =>
    measure(
      compare({
        baseline: selection(t0, before, periods),
        compared: selection(t0 + 5 * hour, after, periods),
        changeAt,
      }),
      name
    );

  /** A measure whose numbers are all known: no reason beside any of them. */
  const known = (
    name: string,
    [baseline, compared, difference, spread]: [number, number, number, number],
    verdict: MeasureResult["verdict"]
  ): MeasureResult => ({
    measure: name,
    baseline,
    baseline_reason: null,
    compared,
    compared_reason: null,
    difference,
    spread,
    spread_reason: null,
    verdict,
    reason: null,
  });

  test("a difference of exactly the spread is too small to tell, however the doubles round", () => {
    // Before periods: 4, 4, 5 and 7 delivered proofs in 10 h each, 0.4 to 0.7: a spread of 3/10.
    // Before: 20 / 40 h = 1/2. After: 32 / 40 h = 4/5. The difference is 3/10, the spread exactly;
    // in doubles 0.8 - 0.5 rounds above 0.7 - 0.4.
    const periods = [4, 4, 5, 7].map((proofs) => ({ proofs, work: 10 * hour }));
    const m = pair("proofs_per_agent_hour", { proofs: 20 }, { proofs: 32 }, periods);
    expect(m).toEqual(
      known("proofs_per_agent_hour", [1 / 2, 4 / 5, 3 / 10, 3 / 10], "too_small_to_tell")
    );
  });

  test("for the share of waiting at the shipped 4,096 hours, a difference of exactly the spread is too small to tell", () => {
    // Two selections, each with 4,096 h of agent time open, 1,024 h in each period. The baseline
    // periods wait 4/10, 4/10, 5/10 and 7/10 of their time (2,048 h of 4,096 in the whole, 1/2),
    // the compared periods 8/10 each (8/10 in the whole). The spread is the baseline's 3/10, and the
    // difference is 3/10, the spread exactly; in doubles 0.8 - 0.5 rounds above 0.7 - 0.4.
    const waiting = (from: number, tenths: number[]): Selection => {
      const of = (waits: number) => ({ work: 512 * hour, waiting: waits });
      const whole = tenths.reduce((sum, k) => sum + (1024 * hour * k) / 10, 0);
      return {
        ref: "EXP/experiment:exp-alpha-02",
        whole: window(from, 4, { openMs: 4096 * hour, parts: split(of(whole)) }),
        periods: tenths.map((k, i) =>
          window(from + i * hour, 1, {
            openMs: 1024 * hour,
            parts: split(of((1024 * hour * k) / 10)),
          })
        ),
      };
    };
    const m = measure(
      compare({
        baseline: waiting(t0, [4, 4, 5, 7]),
        compared: waiting(t0 + 5 * hour, [8, 8, 8, 8]),
        changeAt: null,
      }),
      "part_share:waiting"
    );
    expect(m).toEqual(
      known("part_share:waiting", [1 / 2, 8 / 10, 3 / 10, 3 / 10], "too_small_to_tell")
    );
  });

  test("for a tool share and a role share, a difference of exactly the spread is too small to tell", () => {
    // The tool share: each period holds 10 h of agent time open, and its bash tool work is 4/10,
    // 4/10, 5/10 and 7/10 of it in the baseline (20 h of 40 h in the whole, 1/2) and 8/10 in each
    // compared period (32 h of 40 h, 8/10). The role share: each period holds 10 h of work, and the
    // implementer's is the same tenths of it. The spread is the baseline's 3/10 and the difference
    // 3/10, the spread exactly; in doubles 0.8 - 0.5 rounds above 0.7 - 0.4.
    const of = (from: number, tenths: number[]): Selection => {
      const numbers = (hours: number, k: number): Numbers => ({
        openMs: 10 * hour * hours,
        work: 10 * hour * hours,
        tools: { bash: k * hour },
        roleWork: split({ implementer: k * hour, reviewer: (10 * hours - k) * hour }),
      });
      const whole = tenths.reduce((sum, k) => sum + k, 0);
      return {
        ref: "EXP/experiment:exp-alpha-02",
        whole: window(from, 4, numbers(4, whole)),
        periods: tenths.map((k, i) => window(from + i * hour, 1, numbers(1, k))),
      };
    };
    const result = compare(
      { baseline: of(t0, [4, 4, 5, 7]), compared: of(t0 + 5 * hour, [8, 8, 8, 8]), changeAt: null },
      met
    );
    for (const name of ["tool_share:bash", "role_share:implementer"])
      expect(measure(result, name)).toEqual(
        known(name, [1 / 2, 8 / 10, 3 / 10, 3 / 10], "too_small_to_tell")
      );
  });

  test("four periods at one rate give a spread of 0, however the doubles round", () => {
    // 1 delivered proof in 3,600,001 ms of work and 3 in 10,800,003 ms are one rate, 3,600,000 /
    // 3,600,001 for each agent hour; the two quotients differ by about 1e-16 in doubles. The spread
    // of 0 leaves the measure not verifiable (case 5), however large the difference.
    const oneRate = [1, 3, 1, 3].map((proofs) => ({ proofs, work: proofs * 3_600_001 }));
    const m = pair("proofs_per_agent_hour", { proofs: 20 }, { proofs: 32 }, oneRate);
    expect(m.spread).toBe(0);
    expect(m.verdict).toBe("not_verifiable");
  });

  test("a difference larger than the spread by less than a double step is real", () => {
    // Before periods: 4, 4 and 5 delivered proofs in 10 h each (0.4, 0.4, 0.5), and 972,222,222
    // in 4,999,999,998,857,143 ms (about 2e-17 under 0.7): a spread about 2e-17 under 3/10. Before:
    // 20 / 40 h = 1/2; after: 32 / 40 h = 4/5. The difference of 3/10 is larger than the spread,
    // though each shows as the double 0.3.
    const periods = [
      ...[4, 4, 5].map((proofs) => ({ proofs, work: 10 * hour })),
      { proofs: 972_222_222, work: 4_999_999_998_857_143 },
    ];
    const m = pair("proofs_per_agent_hour", { proofs: 20 }, { proofs: 32 }, periods);
    expect(m.difference).toBe(0.3);
    expect(m.spread).toBe(0.3);
    expect(m.verdict).toBe("real");
  });

  test("for the proofs per dollar, a difference of exactly the spread is too small to tell", () => {
    // The cost is in dollars with 6 decimal places. Before periods: 4, 4, 5 and 7 proofs for $1.10
    // each: a spread of 3 / 1.1. Before: 20 / $4.40; after: 32 / $4.40. The difference is
    // 12 / 4.4 = 3 / 1.1, the spread exactly; in doubles it rounds above the spread.
    const periods = [4, 4, 5, 7].map((proofs) => ({ proofs, usd: 1.1 }));
    const m = pair(
      "proofs_per_dollar",
      { proofs: 20, usd: 4.4 },
      { proofs: 32, usd: 4.4 },
      periods
    );
    expect(m).toEqual(
      known("proofs_per_dollar", [50 / 11, 80 / 11, 30 / 11, 30 / 11], "too_small_to_tell")
    );
  });

  test("for the proofs per dollar, a tie with costs that a double holds a little under is too small to tell", () => {
    // A difference equal to the spread is too small to tell, also for costs that a double holds a
    // little under. Before periods: 4, 4, 5 and 7 proofs for $0.000104 each: a spread of
    // 3 / 0.000104. Before: 20 / $0.000416 = 5 / 0.000104; after: 312 / $0.004056 = 8 / 0.000104.
    // The difference is 3 / 0.000104, the spread exactly. In doubles $0.004056 is a little under
    // 4,056 micro-dollars, so reading it as 4,055 would make the difference larger.
    const periods = [4, 4, 5, 7].map((proofs) => ({ proofs, usd: 0.000104 }));
    const m = pair(
      "proofs_per_dollar",
      { proofs: 20, usd: 0.000416 },
      { proofs: 312, usd: 0.004056 },
      periods
    );
    expect(m).toEqual(
      known(
        "proofs_per_dollar",
        [5_000_000 / 104, 8_000_000 / 104, 3_000_000 / 104, 3_000_000 / 104],
        "too_small_to_tell"
      )
    );
  });

  test("for the proofs per dollar, four periods at one rate give a spread of 0", () => {
    // 1 proof for $0.02 and 7 for $0.14 are one rate, 50 proofs for each dollar; in doubles 7 / 0.14
    // is 49.99999999999999.
    const oneRate = [1, 7, 1, 7].map((proofs) => ({ proofs, usd: proofs === 1 ? 0.02 : 0.14 }));
    const m = pair("proofs_per_dollar", { proofs: 20 }, { proofs: 32 }, oneRate);
    expect(m.spread).toBe(0);
    expect(m.verdict).toBe("not_verifiable");
  });
});

describe("the margin", () => {
  // Periods: 4, 5, 6, 5 proofs in 8 h each = 0.5, 0.625, 0.75, 0.625 (spread 0.25). Before: 20 /
  // 32 h = 0.625. These numbers are exact in binary, so each boundary is exact.
  const eighths = [4, 5, 6, 5].map((proofs) => ({ proofs, work: 8 * hour }));
  const pair = (after: number, d?: Design) =>
    compare(
      {
        baseline: selection(t0, { proofs: 20, work: 32 * hour }, eighths),
        compared: selection(t0 + 5 * hour, { proofs: after, work: 32 * hour }, eighths),
        changeAt: t0 + 4.5 * hour,
      },
      d
    );
  const wider: Design = { ...design, margin: 1.5 };

  test("with a margin of 1.5, a difference of exactly 1.5 times the spread is too small to tell", () => {
    // After: 32 / 32 h = 1. Difference 0.375 = 1.5 x 0.25.
    const m = measure(pair(32, wider), "proofs_per_agent_hour");
    expect(m.difference).toBe(0.375);
    // The answer's spread stays the plain spread.
    expect(m.spread).toBe(0.25);
    expect(m.verdict).toBe("too_small_to_tell");
    // With the shipped margin of 1, the same difference is real: 0.375 > 0.25.
    expect(measure(pair(32), "proofs_per_agent_hour").verdict).toBe("real");
  });

  test("with a margin of 1.5, a larger difference is real", () => {
    // After: 33 / 32 h = 1.03125. Difference 0.40625 > 0.375.
    const m = measure(pair(33, wider), "proofs_per_agent_hour");
    expect(m.difference).toBe(0.40625);
    expect(m.verdict).toBe("real");
  });

  test("a margin such as 1.1 or 1.2 is read as that decimal, so a difference of exactly that many spreads is too small to tell", () => {
    // As a double, 1.1 is a little more than 11/10 and 1.2 a little less than 6/5. Before: 20 / 32 h
    // = 0.625, spread 0.25. After over 40 h: 36 / 40 h = 0.9, a difference of 0.275 = 1.1 x 0.25;
    // 37 / 40 h = 0.925, a difference of 0.3 = 1.2 x 0.25; 38 / 40 h = 0.95, 0.325 > 0.3.
    const over40 = (after: number, margin: number) =>
      measure(
        compare(
          {
            baseline: selection(t0, { proofs: 20, work: 32 * hour }, eighths),
            compared: selection(t0 + 5 * hour, { proofs: after, work: 40 * hour }, eighths),
            changeAt: t0 + 4.5 * hour,
          },
          { ...design, margin }
        ),
        "proofs_per_agent_hour"
      ).verdict;
    expect(over40(36, 1.1)).toBe("too_small_to_tell");
    expect(over40(37, 1.2)).toBe("too_small_to_tell");
    expect(over40(38, 1.2)).toBe("real");
    // The control: just under each margin, the same differences are real.
    expect(over40(36, 1.09)).toBe("real");
    expect(over40(37, 1.19)).toBe("real");
  });

  test("a margin of two decimal places, 1.25, is read as that decimal: exactly 1.25 spreads is too small to tell, and more is real", () => {
    // After: 30 / 32 h = 0.9375, a difference of 0.3125 = 1.25 x 0.25; 31 / 32 h = 0.96875, a
    // difference of 0.34375 > 0.3125. The control: with a margin of 1.24, 0.3125 > 0.31 is real.
    const quarter: Design = { ...design, margin: 1.25 };
    const tie = measure(pair(30, quarter), "proofs_per_agent_hour");
    expect(tie.difference).toBe(0.3125);
    expect(tie.spread).toBe(0.25);
    expect(tie.verdict).toBe("too_small_to_tell");
    expect(measure(pair(31, quarter), "proofs_per_agent_hour").verdict).toBe("real");
    expect(measure(pair(30, { ...design, margin: 1.24 }), "proofs_per_agent_hour").verdict).toBe(
      "real"
    );
  });

  test("a margin of three decimal places, 1.125, is read whole: exactly 1.125 spreads is too small to tell, and 1.13 spreads is real", () => {
    // Before: 20 / 32 h = 0.625, spread 0.25, and 1.125 x 0.25 = 0.28125. After: 29 / 32 h = 0.90625,
    // a difference of exactly 0.28125; 363 / 400 h = 0.9075, a difference of 0.2825 = 1.13 x 0.25,
    // larger than 0.28125.
    const eighth: Design = { ...design, margin: 1.125 };
    const tie = measure(pair(29, eighth), "proofs_per_agent_hour");
    expect(tie.difference).toBe(0.28125);
    expect(tie.verdict).toBe("too_small_to_tell");
    const over = measure(
      compare(
        {
          baseline: selection(t0, { proofs: 20, work: 32 * hour }, eighths),
          compared: selection(t0 + 5 * hour, { proofs: 363, work: 400 * hour }, eighths),
          changeAt: t0 + 4.5 * hour,
        },
        eighth
      ),
      "proofs_per_agent_hour"
    );
    expect(over.difference).toBeCloseTo(0.2825, 12);
    expect(over.verdict).toBe("real");
  });

  test("a design whose margin or hours minimum is not a number of 0 or more is refused, never read as 0", () => {
    // The rule compares a difference with the margin times the spread, and agent time with a number
    // of hours: a negative number or one that is not finite has no place in it.
    for (const margin of [-1, Number.NaN, Number.POSITIVE_INFINITY])
      expect(() => pair(32, { ...design, margin })).toThrow(RangeError);
    const negative: Design = {
      ...design,
      smallestOpenHours: { before_after: { "part_share:work": -1 }, two_selections: {} },
    };
    expect(() => pair(32, negative)).toThrow(RangeError);
    // The control: the same comparison under the shipped design gives a verdict.
    expect(measure(pair(32), "proofs_per_agent_hour").verdict).toBe("real");
  });
});

/** A reason that holds `first`, and after it `second`: no reason of one number is lost. */
function expectBoth(reason: string | null, first: string, second: string) {
  const text = reason ?? "";
  expect(text).toContain(first);
  expect(text).toContain(second);
  expect(text.indexOf(first)).toBeLessThan(text.indexOf(second));
}

describe("a number whose source was read short", () => {
  // The framework, "The verdict": a number whose source was read only to a time before the end of
  // a window stays as read for case 3, and each measure that needs it is not verifiable at case
  // 4, with the short read before the route's reason. Before and after, with every minimum met:
  // 20 / 40 h = 0.5 and 20 / $1,000 = 0.02 before; 32 / 40 h = 0.8 and 0.032 after; the periods
  // range over 0.2 and 0.008, so each proof rate is real when its numbers count.
  const pair = (baseline: Numbers) =>
    compare(
      {
        baseline: selection(t0, { proofs: 20, ...baseline }, steadyPeriods),
        compared: selection(t0 + 5 * hour, { proofs: 32 }, steadyPeriods),
        changeAt: t0 + 4.5 * hour,
      },
      met
    );

  test("a known cost whose model calls were read short gives no proof per dollar, at case 4 with that reason", () => {
    const result = pair({ usdShort: "CALLS-SHORT" });
    const dollar = measure(result, "proofs_per_dollar");
    expect(dollar.verdict).toBe("not_verifiable");
    expect(dollar.baseline).toBeNull();
    expect(dollar.baseline_reason).toBe("CALLS-SHORT");
    expect(dollar.reason).toBe("CALLS-SHORT");
    expect(dollar.compared).toBe(0.032);
    // The cost feeds only the proofs per dollar.
    expect(measure(result, "proofs_per_agent_hour").verdict).toBe("real");
    // The control: read through the window's end, the same cost gives a verdict.
    expect(measure(pair({}), "proofs_per_dollar").verdict).toBe("real");
  });

  test("a null count whose merge facts were read short gives both reasons, the short read first", () => {
    const result = pair({ proofs: null, proofsReason: "ROUTE-NULL", proofsShort: "MERGES-SHORT" });
    for (const name of ["proofs_per_agent_hour", "proofs_per_dollar"]) {
      const m = measure(result, name);
      expect(m.verdict).toBe("not_verifiable");
      expect(words(m.reason)).toContain("baseline");
      expectBoth(m.reason, "MERGES-SHORT", "ROUTE-NULL");
      expectBoth(m.baseline_reason, "MERGES-SHORT", "ROUTE-NULL");
    }
  });

  test("a null part whose session records were read short gives both reasons, and a known part the short read alone", () => {
    const result = pair({
      parts: split(
        { work: 40 * hour, waiting: 10 * hour, build_wait: null },
        { build_wait: "ROUTE-NULL" }
      ),
      sessionsShort: "SESSIONS-SHORT",
    });
    const buildWait = measure(result, "part_share:build_wait");
    expectBoth(buildWait.baseline_reason, "SESSIONS-SHORT", "ROUTE-NULL");
    expect(measure(result, "part_share:work").baseline_reason).toBe("SESSIONS-SHORT");
  });

  test("the agent time or the tools read short alone block each share that needs them, and a null agent time gives both reasons", () => {
    // The agent time, the parts and the tools each carry their own short read. A share needs its
    // part or tool class and the agent time, so the short read of either blocks it at case 4.
    const shares = (edit: (w: WindowNumbers) => void) => {
      const baseline = selection(t0, { tools: { bash: 8 * hour } }, steadyPeriods);
      edit(baseline.whole);
      return compare(
        {
          baseline,
          compared: selection(t0 + 5 * hour, { tools: { bash: 8 * hour } }, steadyPeriods),
          changeAt: t0 + 4.5 * hour,
        },
        met
      );
    };
    const outcome = (result: Comparison, name: string) => {
      const m = measure(result, name);
      return [m.verdict, m.baseline, m.baseline_reason];
    };
    const shortOpen = shares((w) => {
      w.openMs = { value: 50 * hour, unknown: null, short: "OPEN-SHORT" };
    });
    for (const name of ["part_share:work", "tool_share:bash"])
      expect(outcome(shortOpen, name)).toEqual(["not_verifiable", null, "OPEN-SHORT"]);
    const nullOpen = measure(
      shares((w) => {
        w.openMs = { value: null, unknown: "OPEN-NULL", short: "OPEN-SHORT" };
      }),
      "part_share:work"
    );
    expectBoth(nullOpen.baseline_reason, "OPEN-SHORT", "OPEN-NULL");
    expectBoth(nullOpen.reason, "OPEN-SHORT", "OPEN-NULL");
    const shortTools = shares((w) => {
      w.tools = { ...w.tools, short: "TOOLS-SHORT" };
    });
    expect(outcome(shortTools, "tool_share:bash")).toEqual(["not_verifiable", null, "TOOLS-SHORT"]);
    // The control: with nothing read short, each share has its number.
    const control = shares(() => {});
    for (const name of ["part_share:work", "tool_share:bash"])
      expect(measure(control, name).baseline).not.toBeNull();
  });
});

describe("the method", () => {
  // The framework, "The verdict": the cases of "not verifiable" in order, each in the framework's
  // words. Cases 1 and 2 apply only to the before and after form, and case 3 includes unknown
  // proofs and unknown agent time.
  const cases = [
    "the compared selection starts before the change",
    "the before selection ends after the change",
    "delivered proofs, as read, are unknown or fewer than",
    "no smallest agent time open",
    "agent time open, as read, is unknown or under",
    "its source was read only to a time before the end of the window or never read",
    "the number that it divides by is 0",
    "the same value in each",
  ];
  /** The framework's case numbers, which the rule keeps in each form. */
  const numbered = ["(1)", "(2)", "(3)", "(4)", "(5)"];
  const ruleOf = (changeAt: number | null) =>
    compare({
      baseline: selection(t0, {}, steadyPeriods),
      compared: selection(t0 + 5 * hour, {}, steadyPeriods),
      changeAt,
    }).method.rule.toLowerCase();
  /** Each case that `rule` leaves out, and whether those it gives come in their order. */
  const placed = (rule: string, given: string[]) => {
    const at = given.map((c) => rule.indexOf(c));
    return {
      missing: given.filter((_, i) => at[i] === -1),
      inOrder: at.every((x, i) => at.slice(0, i).every((before) => before < x)),
    };
  };

  test("before and after, the rule gives each case of the verdict in the framework's order", () => {
    const rule = ruleOf(t0 + 4.5 * hour);
    expect(placed(rule, cases)).toEqual({ missing: [], inOrder: true });
    expect(placed(rule, numbered)).toEqual({ missing: [], inOrder: true });
  });

  test("with two selections, the rule gives cases 3 to 5 in order, and says that cases 1 and 2 apply only before and after", () => {
    const rule = ruleOf(null);
    expect(placed(rule, cases.slice(2))).toEqual({ missing: [], inOrder: true });
    for (const change of cases.slice(0, 2)) expect(rule).not.toContain(change);
    // The two cases of the change time name the form they apply to.
    expect(placed(rule, numbered)).toEqual({ missing: [], inOrder: true });
    expect(rule).toContain("before and after");
  });

  test("under the shipped design, the rule of each form gives each case in full, in the framework's words", () => {
    // The framework v87, "The spread", "The design" and "The verdict", with the shipped margin of 1
    // and the proof minimums 20 and 40. Cases 1 and 2 apply only to the before and after form; case
    // 4 is the framework's "A number that the measure needs is unknown, or its source was read only
    // to a time before the end of the window or never read, or the number that it divides by is 0",
    // and looks at the baseline's periods before the compared selection's; case 5 holds in each
    // selection that gives the spread.
    const rule = (changeAt: number | null) =>
      compare({
        baseline: selection(t0, {}, steadyPeriods),
        compared: selection(t0 + 5 * hour, {}, steadyPeriods),
        changeAt,
      }).method.rule;
    const opening =
      "Each selection is cut into 4 equal periods, each an exact quarter of its length, so a period bound can fall inside a millisecond.";
    const real =
      "A difference is real only when its absolute value is larger than the spread; otherwise it is too small to tell. Not verifiable, with the reason of the first case that applies:";
    const three = (smallest: number) =>
      `(3) for a proof rate, the baseline selection's delivered proofs, as read, are unknown or fewer than ${smallest}, then the same for the compared selection; for a time-split measure, the measure has no smallest agent time open in smallest_open_hours, else the baseline selection's agent time open, as read, is unknown or under that number, then the same for the compared selection;`;
    const four = (periods: string) =>
      `(4) a number that the measure needs is unknown, or its source was read only to a time before the end of the window or never read, or the number that it divides by is 0, looked at in the baseline, then the compared selection, then ${periods}, each in time order;`;
    const five =
      "(5) the spread is 0: in each selection that gives the spread, the measure has the same value in each of its periods.";
    expect(rule(t0 + 4.5 * hour)).toBe(
      [
        opening,
        "The spread of a measure is the largest value of the before selection's periods less the smallest.",
        real,
        "(1) the compared selection starts before the change; (2) the before selection ends after the change;",
        three(20),
        four("the before selection's periods"),
        five,
      ].join(" ")
    );
    expect(rule(null)).toBe(
      [
        opening,
        "The spread of a measure is the larger of the two selections' spreads, each the largest value of that selection's periods less the smallest.",
        real,
        "(1) and (2), the two cases of the change time, apply only to the before and after form;",
        three(40),
        four("the baseline's periods, then the compared selection's"),
        five,
      ].join(" ")
    );
  });

  test("an hours minimum is keyed by a time-split measure; a proof rate has none, and a key for one is not shown", () => {
    const hours: Design["smallestOpenHours"]["before_after"] = {
      "part_share:work": 40,
      // @ts-expect-error: a proof rate is not a time-split measure, so it has no hours minimum.
      proofs_per_dollar: 1,
    };
    const { method } = compare(
      {
        baseline: selection(t0, {}, steadyPeriods),
        compared: selection(t0 + 5 * hour, {}, steadyPeriods),
        changeAt: t0 + 4.5 * hour,
      },
      { ...design, smallestOpenHours: { before_after: hours, two_selections: {} } }
    );
    expect(method.smallest_open_hours["part_share:work"]).toBe(40);
    expect(Object.hasOwn(method.smallest_open_hours, "proofs_per_dollar")).toBe(false);
    // @ts-expect-error: the answer's hours minimums are keyed by time-split measures only.
    expect(method.smallest_open_hours.proofs_per_dollar).toBeUndefined();
  });
});

describe("the reasons kept under each deciding case", () => {
  // The framework, "The verdict": when the baseline value, the compared value or the spread is null,
  // its reason is in `baseline_reason`, `compared_reason` or `spread_reason`, also when another reason
  // decides the verdict; `reason` is the first case that applies. Before: 00:00Z to 04:00Z; after:
  // 05:00Z to 09:00Z. In each row the baseline's whole, the compared selection's whole and the
  // baseline's second period (01:00Z to 02:00Z) each have a null input with its own reason.
  const changeAt = t0 + 4.5 * hour;
  const at = (h: number) => t0 + h * hour;
  const spreadUnknown = (reason: string) =>
    `The spread is unknown: the period from 2026-12-27T01:00:00Z to 2026-12-27T02:00:00Z has no value (${reason}).`;
  const nullInSecond = (p: Numbers): Numbers[] =>
    steadyPeriods.map((q, i) => (i === 1 ? { proofs: q.proofs, ...p } : q));
  const waiting = (reason: string) =>
    split({ work: 40 * hour, waiting: null }, { waiting: reason });
  const rows: {
    name: string;
    measure: string;
    baseline: Numbers;
    compared: Numbers;
    period: Numbers;
    changeAt: number | null;
    design: Design;
    reason: string;
    /** The baseline's and the compared selection's reasons when not `${own}-B` and `${own}-C`. */
    kept?: [string, string];
  }[] = [
    {
      name: "1: the compared selection starts before the change",
      measure: "proofs_per_dollar",
      baseline: { usd: null, usdReason: "USD-B" },
      compared: { usd: null, usdReason: "USD-C" },
      period: { usd: null, usdReason: "USD-P" },
      changeAt: at(5.5),
      design,
      reason:
        "The compared selection starts before the change: it starts at 2026-12-27T05:00:00Z, and the change is at 2026-12-27T05:30:00Z.",
    },
    {
      name: "2: the before selection ends after the change",
      measure: "proofs_per_dollar",
      baseline: { usd: null, usdReason: "USD-B" },
      compared: { usd: null, usdReason: "USD-C" },
      period: { usd: null, usdReason: "USD-P" },
      changeAt: at(3.5),
      design,
      reason:
        "The before selection ends after the change: it ends at 2026-12-27T04:00:00Z, and the change is at 2026-12-27T03:30:00Z.",
    },
    {
      name: "3: the baseline's delivered proofs are fewer than the minimum",
      measure: "proofs_per_dollar",
      baseline: { proofs: 19, usd: null, usdReason: "USD-B" },
      compared: { usd: null, usdReason: "USD-C" },
      period: { usd: null, usdReason: "USD-P" },
      changeAt,
      design,
      reason:
        "The baseline selection has 19 delivered proofs, fewer than 20, the smallest number for the before and after form.",
    },
    {
      name: "3: the compared selection's delivered proofs are fewer than the minimum",
      measure: "proofs_per_dollar",
      baseline: { usd: null, usdReason: "USD-B" },
      compared: { proofs: 19, usd: null, usdReason: "USD-C" },
      period: { usd: null, usdReason: "USD-P" },
      changeAt,
      design,
      reason:
        "The compared selection has 19 delivered proofs, fewer than 20, the smallest number for the before and after form.",
    },
    {
      name: "3: the measure has no smallest agent time open",
      measure: "part_share:waiting",
      baseline: { parts: waiting("WAIT-B") },
      compared: { parts: waiting("WAIT-C") },
      period: { parts: split({ work: 10.2 * hour, waiting: null }, { waiting: "WAIT-P" }) },
      changeAt,
      design,
      reason:
        "The measure part_share:waiting has no smallest agent time open for the before and after form in the design that this comparison applies.",
    },
    {
      name: "3: the baseline's agent time is under the minimum",
      measure: "part_share:waiting",
      baseline: { parts: waiting("WAIT-B") },
      compared: { openMs: 60 * hour, parts: waiting("WAIT-C") },
      period: { parts: split({ work: 10.2 * hour, waiting: null }, { waiting: "WAIT-P" }) },
      changeAt,
      design: {
        ...design,
        smallestOpenHours: { before_after: { "part_share:waiting": 60 }, two_selections: {} },
      },
      reason:
        "The baseline selection has 50 hours of agent time, fewer than 60, the smallest number for part_share:waiting in the before and after form.",
    },
    {
      name: "3: the compared selection's agent time is under the minimum",
      measure: "part_share:waiting",
      baseline: { openMs: 60 * hour, parts: waiting("WAIT-B") },
      compared: { parts: waiting("WAIT-C") },
      period: { parts: split({ work: 10.2 * hour, waiting: null }, { waiting: "WAIT-P" }) },
      changeAt,
      design: {
        ...design,
        smallestOpenHours: { before_after: { "part_share:waiting": 60 }, two_selections: {} },
      },
      reason:
        "The compared selection has 50 hours of agent time, fewer than 60, the smallest number for part_share:waiting in the before and after form.",
    },
    {
      name: "3: the baseline's delivered proofs are unknown",
      measure: "proofs_per_dollar",
      baseline: { proofs: null, proofsReason: "PROOFS-B", usd: null, usdReason: "USD-B" },
      compared: { usd: null, usdReason: "USD-C" },
      period: { usd: null, usdReason: "USD-P" },
      changeAt,
      design,
      reason: "The baseline selection's delivered proofs are unknown: PROOFS-B",
      kept: ["PROOFS-B USD-B", "USD-C"],
    },
    {
      name: "3: the compared selection's delivered proofs are unknown",
      measure: "proofs_per_dollar",
      baseline: { usd: null, usdReason: "USD-B" },
      compared: { proofs: null, proofsReason: "PROOFS-C", usd: null, usdReason: "USD-C" },
      period: { usd: null, usdReason: "USD-P" },
      changeAt,
      design,
      reason: "The compared selection's delivered proofs are unknown: PROOFS-C",
      kept: ["USD-B", "PROOFS-C USD-C"],
    },
    {
      name: "3: the baseline's agent time is unknown",
      measure: "part_share:waiting",
      baseline: { openMs: null, openReason: "OPEN-B", parts: waiting("WAIT-B") },
      compared: { parts: waiting("WAIT-C") },
      period: { parts: split({ work: 10.2 * hour, waiting: null }, { waiting: "WAIT-P" }) },
      changeAt,
      design: met,
      reason: "The baseline selection's agent time is unknown: OPEN-B",
      kept: ["WAIT-B OPEN-B", "WAIT-C"],
    },
    {
      name: "3: the compared selection's agent time is unknown",
      measure: "part_share:waiting",
      baseline: { parts: waiting("WAIT-B") },
      compared: { openMs: null, openReason: "OPEN-C", parts: waiting("WAIT-C") },
      period: { parts: split({ work: 10.2 * hour, waiting: null }, { waiting: "WAIT-P" }) },
      changeAt,
      design: met,
      reason: "The compared selection's agent time is unknown: OPEN-C",
      kept: ["WAIT-B", "WAIT-C OPEN-C"],
    },
    {
      name: "4: a number that the measure needs is unknown, the baseline's first",
      measure: "part_share:waiting",
      baseline: { parts: waiting("WAIT-B") },
      compared: { parts: waiting("WAIT-C") },
      period: { parts: split({ work: 10.2 * hour, waiting: null }, { waiting: "WAIT-P" }) },
      changeAt,
      design: met,
      reason: "WAIT-B",
    },
  ];
  for (const row of rows)
    test(`case ${row.name}: each null keeps its own reason`, () => {
      const m = measure(
        compare(
          {
            baseline: selection(t0, row.baseline, nullInSecond(row.period)),
            compared: selection(at(5), row.compared, steadyPeriods),
            changeAt: row.changeAt,
          },
          row.design
        ),
        row.measure
      );
      const own = row.measure === "proofs_per_dollar" ? "USD" : "WAIT";
      const [baseline, compared] = row.kept ?? [`${own}-B`, `${own}-C`];
      expect([m.baseline, m.compared, m.difference, m.spread]).toEqual([null, null, null, null]);
      expect([m.baseline_reason, m.compared_reason, m.spread_reason, m.verdict, m.reason]).toEqual([
        baseline,
        compared,
        spreadUnknown(`${own}-P`),
        "not_verifiable",
        row.reason,
      ]);
    });

  test("when case 1, 2 or 3 decides, the measure still gives each known number: both values, the signed difference and the spread", () => {
    // The framework, "The verdict": the answer gives the baseline value, the compared value, the
    // difference and the spread, and the difference is null only when the baseline value or the
    // compared value is null. The proof rate per agent hour: 20 / 40 h = 0.5 before and 16 / 40 h =
    // 0.4 after, a difference of -0.1; its before periods run from 0.4 to 0.6, a spread of 0.2. The
    // share of work: 40 h / 50 h = 0.8 before and 30 h / 50 h = 0.6 after, a difference of -0.2; its
    // before periods hold 7, 8, 7.5 and 7.5 h of work in 10 h, a spread of 0.1.
    const workPeriods = [7, 8, 7.5, 7.5].map((work) => ({
      openMs: 10 * hour,
      parts: split({ work: work * hour, waiting: (10 - work) * hour }),
    }));
    const sixty: Design = {
      ...design,
      smallestOpenHours: { before_after: { "part_share:work": 60 }, two_selections: {} },
    };
    const rows: [string, string, Numbers, Numbers[], number, Design, string][] = [
      [
        "1",
        "proofs_per_agent_hour",
        { proofs: 16 },
        steadyPeriods,
        at(5.5),
        design,
        "The compared selection starts before the change: it starts at 2026-12-27T05:00:00Z, and the change is at 2026-12-27T05:30:00Z.",
      ],
      [
        "2",
        "proofs_per_agent_hour",
        { proofs: 16 },
        steadyPeriods,
        at(3.5),
        design,
        "The before selection ends after the change: it ends at 2026-12-27T04:00:00Z, and the change is at 2026-12-27T03:30:00Z.",
      ],
      [
        "3, the proofs",
        "proofs_per_agent_hour",
        { proofs: 16 },
        steadyPeriods,
        changeAt,
        design,
        "The compared selection has 16 delivered proofs, fewer than 20, the smallest number for the before and after form.",
      ],
      [
        "3, the agent time",
        "part_share:work",
        { work: 30 * hour },
        workPeriods,
        changeAt,
        sixty,
        "The baseline selection has 50 hours of agent time, fewer than 60, the smallest number for part_share:work in the before and after form.",
      ],
    ];
    const numbers: Record<string, [number, number, number, number]> = {
      proofs_per_agent_hour: [0.5, 0.4, -0.1, 0.2],
      "part_share:work": [0.8, 0.6, -0.2, 0.1],
    };
    for (const [name, measureName, compared, periods, change, d, reason] of rows) {
      const m = measure(
        compare(
          {
            baseline: selection(t0, {}, periods),
            compared: selection(at(5), compared, steadyPeriods),
            changeAt: change,
          },
          d
        ),
        measureName
      );
      expect([name, m.baseline, m.compared, m.difference, m.spread]).toEqual([
        name,
        ...(numbers[measureName] ?? []),
      ]);
      expect([m.baseline_reason, m.compared_reason, m.spread_reason, m.verdict, m.reason]).toEqual([
        null,
        null,
        null,
        "not_verifiable",
        reason,
      ]);
    }
  });

  test("when case 3 or 4 decides, the measure gives every number it knows, and a reason beside each null", () => {
    // The framework, "The verdict", and the API design: each value, the difference (compared less
    // baseline, null only when a value is null) and the spread, with a reason beside each null
    // number. Proofs per agent hour: 20 / 40 h = 0.5 by default, periods 0.4 to 0.6 (spread 0.2).
    // The share of work: 40 h of 50 h = 0.8 by default, before periods 7, 8, 7.5 and 7.5 h of work
    // in 10 h (spread 0.1).
    const workPeriods = [7, 8, 7.5, 7.5].map((work) => ({
      openMs: 10 * hour,
      parts: split({ work: work * hour, waiting: (10 - work) * hour }),
    }));
    const least = (hours: number): Design => ({
      ...design,
      smallestOpenHours: { before_after: { "part_share:work": hours }, two_selections: {} },
    });
    type Row = [
      string,
      string,
      Numbers,
      Numbers,
      Design,
      (number | null)[],
      (string | null)[],
      string,
    ];
    const rows: Row[] = [
      [
        "3, the baseline's proofs: a rise",
        "proofs_per_agent_hour",
        { proofs: 16 },
        { proofs: 20 },
        design,
        [0.4, 0.5, 0.1, 0.2],
        [null, null, null],
        "The baseline selection has 16 delivered proofs, fewer than 20, the smallest number for the before and after form.",
      ],
      [
        "3, the baseline's proofs unknown",
        "proofs_per_agent_hour",
        { proofs: null, proofsReason: "PROOFS-B" },
        { proofs: 16 },
        design,
        [null, 0.4, null, 0.2],
        ["PROOFS-B", null, null],
        "The baseline selection's delivered proofs are unknown: PROOFS-B",
      ],
      [
        "3, the compared proofs unknown",
        "proofs_per_agent_hour",
        {},
        { proofs: null, proofsReason: "PROOFS-C" },
        design,
        [0.5, null, null, 0.2],
        [null, "PROOFS-C", null],
        "The compared selection's delivered proofs are unknown: PROOFS-C",
      ],
      [
        "3, the baseline agent time unknown",
        "part_share:work",
        { openMs: null, openReason: "OPEN-B" },
        { work: 30 * hour },
        least(40),
        [null, 0.6, null, 0.1],
        ["OPEN-B", null, null],
        "The baseline selection's agent time is unknown: OPEN-B",
      ],
      [
        "4, the baseline session records read short",
        "part_share:work",
        { sessionsShort: "SESSIONS-B" },
        { work: 30 * hour },
        least(40),
        [null, 0.6, null, 0.1],
        ["SESSIONS-B", null, null],
        "SESSIONS-B",
      ],
      [
        "3, no hours minimum",
        "part_share:work",
        {},
        { work: 30 * hour },
        design,
        [0.8, 0.6, -0.2, 0.1],
        [null, null, null],
        "The measure part_share:work has no smallest agent time open for the before and after form in the design that this comparison applies.",
      ],
      [
        "3, the compared agent time under the minimum",
        "part_share:work",
        {},
        { work: 30 * hour, openMs: 40 * hour },
        least(45),
        [0.8, 0.75, -0.05, 0.1],
        [null, null, null],
        "The compared selection has 40 hours of agent time, fewer than 45, the smallest number for part_share:work in the before and after form.",
      ],
      [
        "3, the compared agent time unknown",
        "part_share:work",
        {},
        { work: 30 * hour, openMs: null, openReason: "OPEN-C" },
        least(40),
        [0.8, null, null, 0.1],
        [null, "OPEN-C", null],
        "The compared selection's agent time is unknown: OPEN-C",
      ],
      [
        "4, the compared session records read short",
        "part_share:work",
        {},
        { work: 30 * hour, sessionsShort: "SESSIONS-C" },
        least(40),
        [0.8, null, null, 0.1],
        [null, "SESSIONS-C", null],
        "SESSIONS-C",
      ],
    ];
    for (const [name, measureName, baseline, compared, d, numbers, reasons, reason] of rows) {
      const periods = measureName === "part_share:work" ? workPeriods : steadyPeriods;
      const m = measure(
        compare(
          {
            baseline: selection(t0, baseline, periods),
            compared: selection(at(5), compared, steadyPeriods),
            changeAt,
          },
          d
        ),
        measureName
      );
      expect([name, m.baseline, m.compared, m.difference, m.spread]).toEqual([name, ...numbers]);
      expect([name, m.baseline_reason, m.compared_reason, m.spread_reason]).toEqual([
        name,
        ...reasons,
      ]);
      expect([m.verdict, m.reason]).toEqual(["not_verifiable", reason]);
    }
  });

  test("case 3 names an unknown baseline sample before a compared selection under the minimum", () => {
    // The framework, case 3: "the baseline selection's delivered proofs, as read, are unknown or
    // fewer than the form's number; then the same for the compared selection", and the same for
    // the agent time open. Two selections with `met`: 40 delivered proofs, and 40 h for each share.
    const reason = (baseline: Numbers, compared: Numbers, name: string) =>
      measure(
        compare(
          {
            baseline: selection(t0, baseline, steadyPeriods),
            compared: selection(at(5), compared, steadyPeriods),
            changeAt: null,
          },
          met
        ),
        name
      ).reason;
    for (const rate of ["proofs_per_agent_hour", "proofs_per_dollar"]) {
      expect(reason({ proofs: null, proofsReason: "PROOFS-B" }, { proofs: 39 }, rate)).toBe(
        "The baseline selection's delivered proofs are unknown: PROOFS-B"
      );
      // The control: a known baseline that meets the minimum leaves the compared selection's 39.
      // A baseline under the minimum is named before an unknown compared count.
      expect(reason({ proofs: 39 }, { proofs: null, proofsReason: "PROOFS-C" }, rate)).toBe(
        "The baseline selection has 39 delivered proofs, fewer than 40, the smallest number for the two-selection form."
      );
      expect(reason({ proofs: 40 }, { proofs: 39 }, rate)).toBe(
        "The compared selection has 39 delivered proofs, fewer than 40, the smallest number for the two-selection form."
      );
    }
    for (const share of ["part_share:work", "tool_share:bash", "role_share:implementer"]) {
      const tools = { bash: 4 * hour };
      expect(
        reason({ openMs: null, openReason: "OPEN-B", tools }, { openMs: 30 * hour, tools }, share)
      ).toBe("The baseline selection's agent time is unknown: OPEN-B");
      expect(
        reason({ openMs: 30 * hour, tools }, { openMs: null, openReason: "OPEN-C", tools }, share)
      ).toBe(
        `The baseline selection has 30 hours of agent time, fewer than 40, the smallest number for ${share} in the two-selection form.`
      );
      expect(reason({ tools }, { openMs: 30 * hour, tools }, share)).toBe(
        `The compared selection has 30 hours of agent time, fewer than 40, the smallest number for ${share} in the two-selection form.`
      );
    }
  });

  test("cases 3 and 4 name the baseline first also when the compared selection is earlier in time", () => {
    // Two selections: the compared one from 00:00Z, the baseline from 05:00Z; both under each
    // minimum (40 proofs, and 40 h for part_share:work in `met`), or both with a null cost.
    const pair = (baseline: Numbers, compared: Numbers, name: string) =>
      measure(
        compare(
          {
            baseline: selection(at(5), baseline, steadyPeriods),
            compared: selection(t0, compared, steadyPeriods),
            changeAt: null,
          },
          met
        ),
        name
      ).reason;
    expect(pair({ proofs: 39 }, { proofs: 38 }, "proofs_per_agent_hour")).toBe(
      "The baseline selection has 39 delivered proofs, fewer than 40, the smallest number for the two-selection form."
    );
    expect(pair({ openMs: 30 * hour }, { openMs: 20 * hour }, "part_share:work")).toBe(
      "The baseline selection has 30 hours of agent time, fewer than 40, the smallest number for part_share:work in the two-selection form."
    );
    const cost = (reason: string): Numbers => ({ proofs: 40, usd: null, usdReason: reason });
    expect(pair(cost("USD-B"), cost("USD-C"), "proofs_per_dollar")).toBe("USD-B");
  });

  test("case 5: the spread is 0, and no number is null, so no reason stands beside a number", () => {
    // Each period: 5 proofs for $250, 0.02 proofs for each dollar.
    const m = measure(
      compare({
        baseline: selection(t0, {}, [{}, {}, {}, {}]),
        compared: selection(at(5), { proofs: 24 }, [{}, {}, {}, {}]),
        changeAt,
      }),
      "proofs_per_dollar"
    );
    expect([m.baseline, m.compared, m.spread]).toEqual([0.02, 0.024, 0]);
    expect([m.baseline_reason, m.compared_reason, m.spread_reason, m.verdict, m.reason]).toEqual([
      null,
      null,
      null,
      "not_verifiable",
      "The spread is 0: in each selection that gives the spread, the measure has the same value in each of its periods, so the periods give no size for chance.",
    ]);
  });

  // The framework, case 4: a number that the measure needs is unknown, or its source was read short,
  // or the number that it divides by is 0; for one number the short read comes first, and the API
  // design keeps both reasons when both inputs are null. Baseline whole only; compared and periods
  // known.
  const inputs: {
    name: string;
    measure: string;
    baseline: Numbers;
    kept: string;
    reason: string;
  }[] = [
    {
      name: "a null count",
      measure: "proofs_per_dollar",
      baseline: { proofs: null, proofsReason: "PROOFS-NULL" },
      kept: "PROOFS-NULL",
      reason: "The baseline selection's delivered proofs are unknown: PROOFS-NULL",
    },
    {
      name: "a null divisor",
      measure: "proofs_per_dollar",
      baseline: { usd: null, usdReason: "USD-NULL" },
      kept: "USD-NULL",
      reason: "USD-NULL",
    },
    {
      name: "a null count and a null divisor",
      measure: "proofs_per_dollar",
      baseline: { proofs: null, proofsReason: "PROOFS-NULL", usd: null, usdReason: "USD-NULL" },
      kept: "PROOFS-NULL USD-NULL",
      reason: "The baseline selection's delivered proofs are unknown: PROOFS-NULL",
    },
    {
      name: "a divisor of 0",
      measure: "proofs_per_dollar",
      baseline: { usd: 0 },
      kept: "The model cost in the window is 0, and the measure divides by it.",
      reason: "The model cost in the window is 0, and the measure divides by it.",
    },
    {
      name: "a count read short",
      measure: "proofs_per_dollar",
      baseline: { proofsShort: "MERGES-SHORT" },
      kept: "MERGES-SHORT",
      reason: "MERGES-SHORT",
    },
    {
      name: "a divisor read short",
      measure: "proofs_per_dollar",
      baseline: { usdShort: "CALLS-SHORT" },
      kept: "CALLS-SHORT",
      reason: "CALLS-SHORT",
    },
    {
      name: "a null count read short",
      measure: "proofs_per_dollar",
      baseline: { proofs: null, proofsReason: "PROOFS-NULL", proofsShort: "MERGES-SHORT" },
      kept: "MERGES-SHORT PROOFS-NULL",
      reason: "The baseline selection's delivered proofs are unknown: MERGES-SHORT PROOFS-NULL",
    },
    {
      name: "a work of 0",
      measure: "proofs_per_agent_hour",
      baseline: { work: 0 },
      kept: "The agent work in the window is 0, and the measure divides by it.",
      reason: "The agent work in the window is 0, and the measure divides by it.",
    },
    {
      name: "a null agent time and a null part",
      measure: "part_share:waiting",
      baseline: {
        openMs: null,
        openReason: "OPEN-NULL",
        parts: waiting("WAIT-NULL"),
      },
      kept: "WAIT-NULL OPEN-NULL",
      reason: "The baseline selection's agent time is unknown: OPEN-NULL",
    },
    {
      name: "an agent time of 0",
      measure: "part_share:waiting",
      baseline: { openMs: 0 },
      kept: "The agent time in the window is 0, and the measure divides by it.",
      reason:
        "The baseline selection has 0 hours of agent time, fewer than 40, the smallest number for part_share:waiting in the before and after form.",
    },
    {
      name: "a null count and a null work",
      measure: "proofs_per_agent_hour",
      baseline: {
        proofs: null,
        proofsReason: "PROOFS-NULL",
        parts: split({ work: null, waiting: 10 * hour }, { work: "WORK-NULL" }),
      },
      kept: "PROOFS-NULL WORK-NULL",
      reason: "The baseline selection's delivered proofs are unknown: PROOFS-NULL",
    },
    {
      name: "a null tool list and a null agent time",
      measure: "tool_share:bash",
      baseline: { openMs: null, openReason: "OPEN-NULL", toolsReason: "TOOLS-NULL" },
      kept: "TOOLS-NULL OPEN-NULL",
      reason: "The baseline selection's agent time is unknown: OPEN-NULL",
    },
    {
      name: "a null role work and a null work",
      measure: "role_share:implementer",
      baseline: {
        parts: split({ work: null, waiting: 10 * hour }, { work: "WORK-NULL" }),
        roleWork: split({ implementer: null, reviewer: 15 * hour }, { implementer: "ROLE-NULL" }),
      },
      kept: "ROLE-NULL WORK-NULL",
      reason: "ROLE-NULL WORK-NULL",
    },
    {
      name: "a null part and an agent time of 0",
      measure: "part_share:waiting",
      baseline: { openMs: 0, parts: waiting("WAIT-NULL") },
      kept: "WAIT-NULL",
      reason:
        "The baseline selection has 0 hours of agent time, fewer than 40, the smallest number for part_share:waiting in the before and after form.",
    },
  ];
  for (const row of inputs)
    test(`${row.name} gives the baseline value its reason`, () => {
      const m = measure(
        compare(
          {
            baseline: selection(t0, { proofs: 20, ...row.baseline }, steadyPeriods),
            compared: selection(at(5), { proofs: 20, tools: { bash: 4 * hour } }, steadyPeriods),
            changeAt,
          },
          met
        ),
        row.measure
      );
      expect([m.baseline, m.difference, m.verdict]).toEqual([null, null, "not_verifiable"]);
      expect([m.baseline_reason, m.compared_reason, m.spread_reason, m.reason]).toEqual([
        row.kept,
        null,
        null,
        row.reason,
      ]);
    });
});
