/** The main-thread CPU time of each `issue-header-labels` span of the header's label row, read from a
 *  Chrome trace (`browser.startTracing` with the `blink.user_timing` category), and the guard that
 *  keeps a trace that cannot give it from scoring the row.
 *
 *  Why CPU time and not the measure's own duration: a span of 0.5 ms of arithmetic lasted 10 to
 *  45 ms of wall time now and then on a busy machine, with no layout, style or garbage collection
 *  inside it (builds Jobs e2e-rows-njfd9, -gsdfs, -zjl6x, INFRA-7716): the system had taken the
 *  renderer's main thread off the CPU. The thread's own clock does not run then. It does run while
 *  `Emulation.setCPUThrottlingRate` slows the thread, since Chromium's throttler slows it by having
 *  it busy-wait in a signal handler (`thread_cpu_throttler.cc`), so under the throttle a span's CPU
 *  time is what its code costs on the slowed CPU.
 *
 *  A span is the pair of marks `measured()` (`IssuePropertiesRow.tsx`) sets round its measure,
 *  `issue-header-labels:start` and `issue-header-labels:end`. Chromium traces a mark as an instant
 *  event with the thread's clock (`tts`) at that moment, and the measure's own events as an async
 *  pair that carries none, so a span's CPU time is `end.tts - start.tts`: every main-thread
 *  instruction between the marks, the script's own and every style, layout or collection it forced,
 *  each counted once.
 *
 *  The clock must be finer than a span. A machine whose per-thread CPU clock ticks every 10 ms (a
 *  gVisor sandbox, builds Jobs on the `build` class) gives a span of a fraction of a millisecond
 *  a CPU time of 0 or 10 ms, so `traceReading` measures the clock's step from the trace itself and
 *  refuses a step coarser than `MOST_CLOCK_STEP_MS`, naming it. */

/** The coarsest thread clock step the row accepts, in ms: a span is a fraction of a millisecond. */
export const MOST_CLOCK_STEP_MS = 1;

export interface TraceEvent {
  readonly name?: string;
  readonly cat?: string;
  readonly ph?: string;
  readonly ts?: number;
  readonly dur?: number;
  readonly tts?: number;
  readonly pid?: number;
  readonly tid?: number;
}

export interface Span {
  /** The span's wall-clock length from the marks' own timestamps, in ms. */
  readonly wallMs: number;
  /** The main thread's CPU time over the span, in ms; null where a mark carries no thread clock. */
  readonly cpuMs: number | null;
}

/** What the row reads of a trace: its spans, the clock's step, and why the row must fail, if it
 *  must. `refusal` is undefined only when the spans can be summed. */
export interface TraceReading {
  readonly spans: readonly Span[];
  /** The step the thread clock ticks in, in ms (`clockStepMs`); undefined where the trace holds
   *  fewer than two different readings. */
  readonly clockStepMs: number | undefined;
  readonly refusal: string | undefined;
}

/** Every event of a trace `browser.stopTracing` returned: a JSON array, or an object holding one
 *  as `traceEvents`. */
export function traceEvents(trace: Buffer | string): readonly TraceEvent[] {
  const parsed: unknown = JSON.parse(typeof trace === "string" ? trace : trace.toString("utf8"));
  const events = Array.isArray(parsed)
    ? parsed
    : typeof parsed === "object" && parsed !== null && "traceEvents" in parsed
      ? parsed.traceEvents
      : undefined;
  if (!Array.isArray(events)) throw new Error("the trace holds no list of events");
  return events as TraceEvent[];
}

/** The step the thread clock ticks in, in ms: the greatest common divisor of every thread clock
 *  reading of the trace, in whole microseconds. A clock that ticks every 10 ms gives readings that
 *  are all multiples of 10,000 µs (every one of them on gVisor, builds Job e2e-rows-fvkst), and one
 *  that ticks in microseconds gives a divisor of 1 µs (e2e-rows-ljs6f, on runc). The smallest gap
 *  between two readings would not do: a span of real work 13 ms long on a fine clock has no gap
 *  under a millisecond. Undefined where the trace holds fewer than two different readings. */
export function clockStepMs(events: readonly TraceEvent[]): number | undefined {
  const readings = new Set(
    events.flatMap((event) =>
      typeof event.tts === "number" && Number.isFinite(event.tts) ? [Math.round(event.tts)] : []
    )
  );
  if (readings.size < 2) return undefined;
  let step = 0;
  for (const reading of readings) step = divisor(step, Math.abs(reading));
  return step / 1000;
}

function divisor(a: number, b: number): number {
  return b === 0 ? a : divisor(b, a % b);
}

/** The spans of the measures named `name`, in the order they began: each `<name>:start` mark with
 *  the next `<name>:end` mark of the same thread. A start with no end before the next start, and
 *  an end with no start, make no span. */
export function pairedSpans(events: readonly TraceEvent[], name: string): Span[] {
  const marks = events
    .filter(
      (event) =>
        typeof event.ts === "number" &&
        (event.name === `${name}:start` || event.name === `${name}:end`)
    )
    .sort((a, b) => (a.ts ?? 0) - (b.ts ?? 0));
  const spans: Span[] = [];
  let open: TraceEvent | undefined;
  for (const mark of marks) {
    if (mark.name === `${name}:start`) {
      open = mark;
      continue;
    }
    if (open === undefined || open.pid !== mark.pid || open.tid !== mark.tid) continue;
    spans.push({
      cpuMs:
        typeof open.tts === "number" && typeof mark.tts === "number"
          ? (mark.tts - open.tts) / 1000
          : null,
      wallMs: ((mark.ts ?? 0) - (open.ts ?? 0)) / 1000,
    });
    open = undefined;
  }
  return spans;
}

/** The mark the row sets in the task that reads the page's list of measures. A reading runs whole
 *  in one task of the page, so no reading falls between the list and this mark: the spans that
 *  began before it are the list's, and a reading taken after it, while the trace runs on, is not. */
export function readMarkOf(name: string): string {
  return `${name}:read`;
}

/** What the row reads of `events` for the measures named `name`, `measures` of which the page's
 *  list held, and the reason the row must fail instead of summing, when there is one: no event, a
 *  clock that steps in more than `MOST_CLOCK_STEP_MS` (or that the trace does not show), no read
 *  mark (`readMarkOf`), no paired span, a count of paired spans before the read mark that differs
 *  from the page's count of measures, or a span with no thread clock. Never a pass by default: a
 *  trace that gives nothing refuses. */
export function traceReading(
  events: readonly TraceEvent[],
  name: string,
  measures: number
): TraceReading {
  const step = clockStepMs(events);
  const read = events.find(
    (event) => event.name === readMarkOf(name) && typeof event.ts === "number"
  )?.ts;
  const spans =
    read === undefined
      ? []
      : pairedSpans(
          events.filter((event) => typeof event.ts === "number" && event.ts < read),
          name
        );
  const refuse = (refusal: string): TraceReading => ({ clockStepMs: step, refusal, spans });
  if (events.length === 0) return refuse("the trace holds no event, so no span was read");
  if (step === undefined) {
    return refuse(
      `the trace holds fewer than two different thread clock readings (tts), so the clock's step cannot be measured and no span's CPU time can be trusted`
    );
  }
  if (step > MOST_CLOCK_STEP_MS) {
    return refuse(
      `the thread clock of this machine steps in ${step} ms, coarser than ${MOST_CLOCK_STEP_MS} ms: a span of a fraction of a millisecond reads 0 or ${step} ms of CPU time (a gVisor sandbox's per-thread clock ticks every 10 ms). This is a coarse clock, not a slow reading: run the row where the thread clock is finer`
    );
  }
  if (read === undefined) {
    return refuse(
      `the trace holds no ${readMarkOf(name)} mark, so nothing says which of its spans the page's list of measures holds`
    );
  }
  if (spans.length === 0) {
    return refuse(`the trace holds no ${name}:start mark paired with a ${name}:end mark`);
  }
  if (spans.length !== measures) {
    return refuse(
      `the trace holds ${spans.length} paired ${name} spans before the row read the page's ${measures} measures (${readMarkOf(name)})`
    );
  }
  if (spans.some(({ cpuMs }) => cpuMs === null)) {
    return refuse(`a ${name} mark of the trace carries no thread clock`);
  }
  return { clockStepMs: step, refusal: undefined, spans };
}
