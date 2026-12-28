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

// The shipped design has an hours minimum only for the share of waiting with two selections, so a
// test that expects a time-split verdict passes `met`: a minimum of 40 h for each time-split measure
// of these tests, in both forms, which each selection here meets (its whole window holds 50 h of
// agent time open unless the test says otherwise).
const timeSplit = [
  "part_share:work",
  "part_share:waiting",
  "part_share:model_work",
  "part_share:build_wait",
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
    // The baseline's whole holds 0 ms of agent time open and $0: each share divides by the agent
    // time and the proof rate per dollar by the cost, so each of those values is null (case 4).
    const result = compare(
      {
        baseline: selection(t0, { openMs: 0, usd: 0 }, steadyPeriods),
        compared: selection(t0 + 5 * hour, {}, steadyPeriods),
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
    expect(measure(result, "part_share:work")).toMatchObject({
      baseline: null,
      baseline_reason: "The agent time in the window is 0, and the measure divides by it.",
      verdict: "not_verifiable",
    });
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

  test("a comparison period that starts before the change blocks every measure, whatever the samples", () => {
    // With `met`, each selection meets the proof minimum and each hours minimum. The control: the
    // same pair after the change gives every measure a verdict.
    const pair = (comparedFrom: number) =>
      compare(
        {
          baseline: selection(t0, { proofs: 20 }, varyingSplit),
          compared: selection(comparedFrom, { proofs: 32 }, varyingSplit),
          changeAt: t0 + 4.5 * hour,
        },
        met
      );
    const control = pair(t0 + 5 * hour).measures;
    for (const m of control) expect(m.verdict).not.toBe("not_verifiable");
    const crossing = pair(t0 + 4 * hour);
    // The control's measures, in any order: the 2 proof rates, and the shares of the 2 parts and of
    // the 2 roles that these selections give.
    const names = (measures: MeasureResult[]) => measures.map((m) => m.measure).sort();
    expect(names(crossing.measures)).toEqual(names(control));
    expect(crossing.measures).toHaveLength(6);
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
        baseline: selection(t0, { proofs: 20 }, varyingSplit),
        compared: selection(t0 + 5 * hour, { proofs: 32 }, varyingSplit),
        changeAt: t0 + 3.5 * hour,
      },
      met
    );
    expect(result.measures).toHaveLength(6);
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
    const others = result.measures.filter((m) => !m.measure.startsWith("proofs_"));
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
    expect(measure(result, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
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
    expect(measure(at, "proofs_per_agent_hour").verdict).toBe("too_small_to_tell");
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
      expect(words(m.baseline_reason)).toContain("unknown");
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
    for (const name of ["part_share:work", "part_share:waiting", "tool_share:bash"]) {
      expect(measure(result, name).verdict).toBe("not_verifiable");
      expect(measure(result, name).reason).toContain(reason);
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
   * Two selections of `hours` hours each, 200 hours apart with no change time, each cut into 4
   * equal periods that cover it.
   */
  const twoOf = (hours: number) => () => {
    const of = (from: number): Selection => ({
      ref: "EXP/experiment:exp-alpha-02",
      whole: window(from, hours),
      periods: [0, 1, 2, 3].map((i) => window(from + (i * hours * hour) / 4, hours / 4)),
    });
    return compare({ baseline: of(t0), compared: of(t0 + 200 * hour), changeAt: null });
  };

  test("two valid selections of unequal length are refused: 4 hours against 8", () => {
    // The control: each selection is valid, so each pair of equal length gets an answer.
    const pair = (baseline: Selection, compared: Selection) => () =>
      compare({ baseline, compared, changeAt: null });
    expect(pair(fourHours(t0), fourHours(t0 + 8 * hour))().measures.length).toBeGreaterThan(0);
    expect(pair(eightHours(t0), eightHours(t0 + 8 * hour))().measures.length).toBeGreaterThan(0);
    // The refusal names its rule (API design, "The comparison").
    expect(pair(fourHours(t0), eightHours(t0 + 8 * hour))).toThrow(/equal length/);
    expect(pair(eightHours(t0), fourHours(t0 + 8 * hour))).toThrow(/equal length/);
  });

  test("a selection or a change time outside the times a Date holds is refused", () => {
    // A Date holds 8.64e15 ms either side of 1970, a whole number of hours. Each selection here
    // starts on a whole hour past that, and is otherwise valid.
    const limit = 8.64e15;
    for (const from of [limit + hour, -limit - 12 * hour]) {
      expect(() =>
        compare({ baseline: fourHours(from), compared: fourHours(from + 8 * hour), changeAt: null })
      ).toThrow(RangeError);
    }
    // A change time past the limit is refused as a change time, not as a time a Date cannot write.
    for (const changeAt of [limit + 1, -limit - 1, Number.NaN]) {
      expect(() =>
        compare({ baseline: fourHours(t0), compared: fourHours(t0 + 5 * hour), changeAt })
      ).toThrow(/change time/);
    }
    // The control: the last whole hour a Date holds ends a valid selection.
    expect(
      compare({
        baseline: fourHours(limit - 12 * hour),
        compared: fourHours(limit - 4 * hour),
        changeAt: null,
      }).form
    ).toBe("two_selections");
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

  test("a selection longer than 168 hours (7 days) is refused, and one of 168 hours is answered", () => {
    // The framework, "The comparison": a window is up to 7 days (168 hours); a longer one, such as
    // 172 hours, is refused.
    expect(twoOf(168)().form).toBe("two_selections");
    expect(twoOf(172)).toThrow(RangeError);
    expect(thrown(twoOf(172))).toBe("A selection must be at most 168 hours (7 days) long.");
  });

  test("a selection of zero or negative length is refused, and one of positive length is answered", () => {
    // A window's start is before its end (API design, the item route's windows), and the
    // refusal names that rule.
    expect(twoOf(4)().form).toBe("two_selections");
    expect(twoOf(0)).toThrow(/end after it starts/);
    expect(twoOf(-4)).toThrow(/end after it starts/);
  });

  test("a length that is not a multiple of 4 hours is refused with that rule, and 8 hours is answered", () => {
    // API design, "The comparison": the text names the rule, "a length that is not a multiple of 4
    // hours". Two 6-hour selections start and end on whole hours; their periods are 1.5 hours.
    expect(twoOf(8)().form).toBe("two_selections");
    expect(twoOf(6)).toThrow(RangeError);
    expect(twoOf(6)).toThrow(/multiple of 4 hours/);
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
    // that cover it and a fifth after them.
    for (const periods of [
      covering.slice(0, 3),
      [1, 2, 3, 4].map((i) => window(t0 + i * hour, 1)),
      [...covering.slice(0, 3), window(t0 + 3 * hour, 2)],
      [...covering, window(t0 + 4 * hour, 1)],
    ])
      expect(thrown(withPeriods(periods))).toBe(
        "The baseline selection must come with 4 equal periods, in order, that cover it."
      );
    // The middle periods, in either selection, with the right count, first and last period: a
    // second period an hour late, or two hours long; a third the same as the second; or the two
    // middle periods swapped. The refusal names the selection whose periods are wrong.
    const middles = (from: number) => {
      const at = (start: number, hours = 1) => window(from + start * hour, hours);
      return [
        [at(0), at(2), at(2), at(3)],
        [at(0), at(1, 2), at(2), at(3)],
        [at(0), at(1), at(1), at(3)],
        [at(0), at(2), at(1), at(3)],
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

  test("periods that are not whole hours are refused", () => {
    // A 2-hour selection cut into four 30-minute periods.
    const half = (from: number): Selection => ({
      ref: "EXP/experiment:exp-alpha-02",
      whole: window(from, 2),
      periods: [0, 1, 2, 3].map((i) => window(from + i * 0.5 * hour, 0.5)),
    });
    expect(() =>
      compare({ baseline: half(t0), compared: half(t0 + 5 * hour), changeAt: null })
    ).toThrow(RangeError);
  });

  test("a selection whose bounds are off the whole hour is refused", () => {
    // Four equal 1-hour periods that cover the selection, but from 00:09Z.
    const offset = selection(t0 + 9 * 60_000, {}, steadyPeriods);
    expect(() =>
      compare({
        baseline: offset,
        compared: selection(t0 + 5 * hour, {}, steadyPeriods),
        changeAt: null,
      })
    ).toThrow("whole UTC hour");
    expect(() =>
      compare({ baseline: selection(t0, {}, steadyPeriods), compared: offset, changeAt: null })
    ).toThrow(RangeError);
  });

  test("each request rule refuses each bound of each selection, with the rule's words", () => {
    // The API design, "The comparison": a request that breaks a rule is refused with the text that
    // names it. Each row breaks one rule at one place; L is the farthest time from 1970 that a Date
    // holds. The periods do not matter here: the request rules come first.
    const L = 8.64e15;
    const nine = 9 * 60_000;
    const w = (from: number, to: number, ref = "EXP/experiment:exp-alpha-02"): Selection => ({
      ref,
      whole: { ...window(from, 1), from, to },
      periods: [0, 1, 2, 3].map((i) => window(from + i * hour, 1)),
    });
    const wholeHours =
      "A selection must start and end on whole UTC hours from -271821-04-20T00:00:00Z to +275760-09-13T00:00:00Z, end after it starts, and have a length that is a multiple of 4 hours.";
    const rows: [string, ComparisonInput, string][] = [
      [
        "baseline start off the hour",
        {
          baseline: w(t0 + nine, t0 + 4 * hour + nine),
          compared: w(t0 + 8 * hour, t0 + 12 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline end off the hour",
        {
          baseline: w(t0, t0 + 4 * hour + nine),
          compared: w(t0 + 8 * hour, t0 + 12 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "compared start off the hour",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 8 * hour + nine, t0 + 12 * hour + nine),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "compared end off the hour",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 8 * hour, t0 + 12 * hour + nine),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline start before the earliest Date",
        {
          baseline: w(-L - 4 * hour, -L + 4 * hour),
          compared: w(t0, t0 + 8 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline end after the latest Date",
        { baseline: w(L - 4 * hour, L + 4 * hour), compared: w(t0, t0 + 8 * hour), changeAt: null },
        wholeHours,
      ],
      [
        "compared start before the earliest Date",
        {
          baseline: w(t0, t0 + 8 * hour),
          compared: w(-L - 4 * hour, -L + 4 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "compared end after the latest Date",
        { baseline: w(t0, t0 + 8 * hour), compared: w(L - 4 * hour, L + 4 * hour), changeAt: null },
        wholeHours,
      ],
      [
        "baseline of zero length",
        { baseline: w(t0, t0), compared: w(t0 + 8 * hour, t0 + 12 * hour), changeAt: null },
        wholeHours,
      ],
      [
        "compared of negative length",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 12 * hour, t0 + 8 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline of 6 hours",
        {
          baseline: w(t0, t0 + 6 * hour),
          compared: w(t0 + 8 * hour, t0 + 14 * hour),
          changeAt: null,
        },
        wholeHours,
      ],
      [
        "baseline of 172 hours",
        {
          baseline: w(t0, t0 + 172 * hour),
          compared: w(t0 + 200 * hour, t0 + 372 * hour),
          changeAt: null,
        },
        "A selection must be at most 168 hours (7 days) long.",
      ],
      [
        "4 hours against 8",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 8 * hour, t0 + 16 * hour),
          changeAt: null,
        },
        "The two selections must be of equal length.",
      ],
      [
        "another experiment with a change time",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 4 * hour, t0 + 8 * hour, "EXP/experiment:exp-beta-01"),
          changeAt: t0 + 4 * hour,
        },
        "Before and after compares one experiment: with a change time, the compared selection's experiment must be the baseline's.",
      ],
      [
        "a change time after the latest Date",
        {
          baseline: w(t0, t0 + 4 * hour),
          compared: w(t0 + 4 * hour, t0 + 8 * hour),
          changeAt: L + hour,
        },
        "The change time must be a time from -271821-04-20T00:00:00Z to +275760-09-13T00:00:00Z.",
      ],
    ];
    for (const [name, input, text] of rows)
      expect([name, thrown(() => compare(input))]).toEqual([name, text]);
    // The control: the same shapes on whole hours, of equal length, are answered.
    expect(
      compare({
        baseline: w(t0, t0 + 4 * hour),
        compared: w(t0 + 8 * hour, t0 + 12 * hour),
        changeAt: null,
      }).form
    ).toBe("two_selections");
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
    const unknown = work(side(t0, null, { openReason: "OPEN-UNKNOWN" }));
    expect(unknown.verdict).toBe("not_verifiable");
    expect(unknown.reason).toBe("The baseline selection's agent time is unknown: OPEN-UNKNOWN");
    expect(unknown.baseline_reason).toBe("OPEN-UNKNOWN");
  });

  test("an agent time that is not a finite number is unknown at the minimum, and no number of hours stands in for it", () => {
    // The comparison takes a number that is not finite as unknown; at case 3 the agent time open, as
    // read, is then unknown.
    for (const open of [Number.POSITIVE_INFINITY, Number.NaN]) {
      const work = measure(
        compare(
          { baseline: side(t0, 100 * hour), compared: side(t0 + 5 * hour, open), changeAt },
          hours
        ),
        "part_share:work"
      );
      expect(work.verdict).toBe("not_verifiable");
      expect(work.reason).toStartWith("The compared selection's agent time is unknown: ");
      expect(work.reason).not.toContain("hours");
      expect(work.compared).toBeNull();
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
    // The API design gives the measures as a set: compared as a set, in any order.
    expect(new Set(shares.map((m) => m.measure))).toEqual(
      new Set([
        "part_share:waiting",
        "part_share:work",
        "role_share:implementer",
        "role_share:reviewer",
      ])
    );
    expect(shares).toHaveLength(4);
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
        t0 + 5 * hour,
        t0 + 3.5 * hour,
        "The before selection ends after the change: it ends at 2026-12-27T04:00:00Z, and the change is at 2026-12-27T03:30:00Z.",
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
    "its source was read only to a time before the end of the window",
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
    // The framework, "The spread", "The design" and "The verdict", with the shipped margin of 1 and
    // the proof minimums 20 and 40. Cases 1 and 2 apply only to the before and after form; case 4
    // looks at the baseline's periods before the compared selection's; case 5 holds in each
    // selection that gives the spread.
    const rule = (changeAt: number | null) =>
      compare({
        baseline: selection(t0, {}, steadyPeriods),
        compared: selection(t0 + 5 * hour, {}, steadyPeriods),
        changeAt,
      }).method.rule;
    const opening =
      "Each selection starts and ends on whole UTC hours and is cut into 4 equal periods of whole hours.";
    const real =
      "A difference is real only when its absolute value is larger than the spread; otherwise it is too small to tell. Not verifiable, with the reason of the first case that applies:";
    const three = (smallest: number) =>
      `(3) for a proof rate, the baseline selection's delivered proofs, as read, are unknown or fewer than ${smallest}, then the same for the compared selection; for a time-split measure, the measure has no smallest agent time open in smallest_open_hours, else the baseline selection's agent time open, as read, is unknown or under that number, then the same for the compared selection;`;
    const four = (periods: string) =>
      `(4) a number that the measure needs is unknown, or its source was read only to a time before the end of the window, or the number that it divides by is 0, looked at in the baseline, then the compared selection, then ${periods}, each in time order;`;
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
      expect([m.baseline, m.compared, m.difference, m.spread]).toEqual([null, null, null, null]);
      expect([m.baseline_reason, m.compared_reason, m.spread_reason, m.verdict, m.reason]).toEqual([
        `${own}-B`,
        `${own}-C`,
        spreadUnknown(`${own}-P`),
        "not_verifiable",
        row.reason,
      ]);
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
  ];
  for (const row of inputs)
    test(`${row.name} gives the baseline value its reason`, () => {
      const m = measure(
        compare(
          {
            baseline: selection(t0, { proofs: 20, ...row.baseline }, steadyPeriods),
            compared: selection(at(5), { proofs: 20 }, steadyPeriods),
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
