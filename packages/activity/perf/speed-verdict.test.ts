import { expect, test } from "bun:test";
import {
  interactionBoundMs,
  loadBoundMs,
  type Run,
  type Sample,
  speedVerdict,
} from "./speed-verdict";

const run: Run = { experiment: "exp-a", sessions: 12, restart: true, controls: true };
const where = { page: "overview", hours: 24, size: "1280x800" } as const;

/** A load that drew its content in 900 ms and read the 7-day window ahead 30 ms after. */
const load = (sample: Partial<Sample> = {}): Sample => ({
  kind: "load",
  ...where,
  phase: "cold",
  ms: 900,
  bound: loadBoundMs,
  state: "content",
  unusedPreloads: [],
  firstContentMs: 900.4,
  readAheadStartMs: 930.1,
  ...sample,
});
/** A change of window answered from the cache: its data in the first frame, with no pending status. */
const change = (sample: Partial<Sample> = {}): Sample => ({
  kind: "window",
  ...where,
  phase: "warm",
  ms: 16,
  pendingMs: 16,
  pendingShown: false,
  bound: interactionBoundMs,
  state: "content",
  ...sample,
});
/** The window control's change: its pending status at once, its data 500 ms on. */
const held = (sample: Partial<Sample> = {}): Sample =>
  change({
    control: "window",
    phase: "cold",
    ms: 540,
    pendingMs: 15,
    pendingShown: true,
    ...sample,
  });

/** A run whose samples keep their bounds and whose two controls fail as they must. */
function samples(edit: (list: Sample[]) => Sample[] = (list) => list): Sample[] {
  return edit([
    load(),
    load({ phase: "warm", ms: 400, firstContentMs: 400.2, readAheadStartMs: 420.7 }),
    { kind: "press", ...where, phase: "cold", ms: 40, stateMs: 20, bound: interactionBoundMs },
    change(),
    load({ control: "delay", ms: 3_400, firstContentMs: 3_400, readAheadStartMs: 3_420 }),
    load({ control: "window" }),
    held(),
  ]);
}

test("a run that keeps every bound, with both controls failing as they must, passes", () => {
  const { summary, verdict } = speedVerdict(samples(), run);
  expect(verdict).toBe("PASS");
  expect(summary).toMatchObject({
    windowChanges: 1,
    windowChangesOver: 0,
    windowPendingMedianMs: 16,
    windowPendingMaxMs: 16,
    windowMedianMs: 16,
    windowMaxMs: 16,
    loadsWithReadAheadBeforeContent: 0,
    loadsWithoutReadAhead: 0,
  });
  expect(summary.windowControl).toBe(
    "fails as it must: 1 of 1 changes showed a pending status first and their data after 300 ms"
  );
});

// Each row breaks one thing in the passing run, and must change the verdict as it names.
test.each([
  {
    name: "a change of window whose data come after 300 ms",
    edit: (list: Sample[]) => [...list, change({ ms: 420, pendingMs: 14, pendingShown: true })],
    verdict: "FAIL: 1 samples over their bound",
  },
  {
    name: "a change of window that ends on an error",
    edit: (list: Sample[]) => [...list, change({ state: "error" })],
    verdict: "FAIL: 1 samples over their bound",
  },
  {
    name: "a load that read ahead before its first content",
    edit: (list: Sample[]) => [...list, load({ readAheadStartMs: 880.2 })],
    verdict: "FAIL: read ahead started before first content on 1 loads",
  },
  {
    name: "a load that read ahead and never drew its content",
    edit: (list: Sample[]) => [
      ...list,
      load({ ms: Number.POSITIVE_INFINITY, state: "timeout", firstContentMs: null }),
    ],
    verdict: "FAIL: 1 samples over their bound; read ahead started before first content on 1 loads",
  },
  {
    name: "a load on an offered window that read nothing ahead",
    edit: (list: Sample[]) => [...list, load({ hours: 168, readAheadStartMs: null })],
    verdict: "UNKNOWN: no read ahead seen on 1 loads",
  },
  {
    name: "a window change on a page that never drew its content",
    edit: (list: Sample[]) => [
      ...list,
      change({ ms: Number.NaN, pendingMs: undefined, state: "no content to change from" }),
    ],
    verdict: "UNKNOWN: 1 window changes not measured: the page never drew content to change from",
  },
  {
    name: "a press that found no row",
    edit: (list: Sample[]) => [
      ...list,
      {
        kind: "press",
        ...where,
        phase: "warm",
        ms: Number.NaN,
        bound: interactionBoundMs,
        state: "no target",
      } satisfies Sample,
    ],
    verdict: "UNKNOWN: 1 presses found no row to press, or no click reached the page",
  },
  {
    name: "a window control change that showed no pending status",
    edit: (list: Sample[]) => [...list, held({ pendingMs: 540, pendingShown: false })],
    verdict:
      "UNKNOWN: the window control: UNKNOWN: 1 of 2 held changes showed no pending status before their data",
  },
  {
    name: "a window control change whose pending status came with its data",
    edit: (list: Sample[]) => [...list, held({ pendingMs: 540, pendingShown: true })],
    verdict:
      "UNKNOWN: the window control: UNKNOWN: 1 of 2 held changes showed no pending status before their data",
  },
  {
    name: "a window control change whose data came within the bound",
    edit: (list: Sample[]) => [...list, held({ ms: 120 })],
    verdict:
      "UNKNOWN: the window control: BROKEN: 1 of 2 held changes showed their data within the bound",
  },
  {
    name: "a window control change that showed no data",
    edit: (list: Sample[]) => [...list, held({ ms: Number.POSITIVE_INFINITY, state: "timeout" })],
    verdict: "UNKNOWN: the window control: UNKNOWN: 1 of 2 held changes showed no data",
  },
  {
    name: "no window control sample",
    edit: (list: Sample[]) => list.filter((sample) => !(sample.control === "window")),
    verdict: "UNKNOWN: the window control: UNKNOWN: no control sample",
  },
  {
    name: "a fault and an unknown together",
    edit: (list: Sample[]) => [...list, change({ ms: 420 }), load({ readAheadStartMs: null })],
    verdict: "FAIL: 1 samples over their bound",
  },
])("$name: $verdict", ({ edit, verdict }) => {
  expect(speedVerdict(samples(edit), run).verdict).toBe(verdict);
});

test("a run with --no-control says so, and is not a pass", () => {
  const { summary, verdict } = speedVerdict(
    samples((list) => list.filter((sample) => !sample.control)),
    { ...run, controls: false }
  );
  expect(summary.windowControl).toBe("not run");
  expect(verdict).toBe("UNKNOWN: the delay control: not run; the window control: not run");
});
