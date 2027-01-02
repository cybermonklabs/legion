import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import type { z } from "zod";
import {
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../../../dispatch/web/src/theme/shell-classes";
import {
  experimentComparisonSchema,
  type mergeRateMeasure,
  type proofRateMeasures,
} from "../../../../shared/experiment-api";
import { utcNanos } from "../../../../shared/experiment-window";
import { hours } from "../../../../shared/timeline";
import { readActivityResponse, untilWarm } from "../../api";
import { LoadError } from "../../receipt";
import { TableScroll } from "../../table-scroll";
import { windowTime } from "./answer-time";
import { v2 } from "./item-query";
import { countNames } from "./proof-counts";

export const comparisonPath = `${v2}/activity/experiment-comparison`;

type Comparison = z.output<typeof experimentComparisonSchema>;
type Scored = Comparison["measures"][number];
type Side = Comparison["selections"][number];
type Mode = "periods" | "change";

const minuteMs = 60_000;
const count = new Intl.NumberFormat();
const signed = new Intl.NumberFormat(undefined, { signDisplay: "exceptZero" });
const rate = new Intl.NumberFormat("en-US", { maximumSignificantDigits: 4 });
const percent = new Intl.NumberFormat("en-US", {
  style: "percent",
  maximumFractionDigits: 1,
});
const dollars = new Intl.NumberFormat("en-US", {
  style: "currency",
  currency: "USD",
  maximumFractionDigits: 0,
});
const sentence = (text: string) => (text.endsWith(".") ? text : `${text}.`);
const numberCell = "px-2 py-1 text-end tabular-nums whitespace-nowrap";

function wholeMs(time: string, round: "up" | "down"): number {
  const ns = utcNanos(time);
  if (typeof ns === "string") throw new Error(`The answer's time ${JSON.stringify(time)}: ${ns}`);
  const ms = ns / 1_000_000n;
  return Number(round === "up" && ms * 1_000_000n < ns ? ms + 1n : ms);
}

const iso = (ms: number) => new Date(ms).toISOString();

function inputMs(value: string): number | null {
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value)) return null;
  const ms = Date.parse(`${value}:00Z`);
  return Number.isNaN(ms) ? null : ms;
}

const rateLabels: Record<(typeof proofRateMeasures)[number] | typeof mergeRateMeasure, string> = {
  points_per_agent_hour: "Point theorems added per agent hour",
  points_per_dollar: "Point theorems added per dollar",
  functions_per_agent_hour: "Proved functions added per agent hour",
  functions_per_dollar: "Proved functions added per dollar",
  merged_pulls_per_agent_hour: "Merged pull requests per agent hour",
};
const isRate = (measure: string): measure is keyof typeof rateLabels =>
  Object.hasOwn(rateLabels, measure);

export function measureLabel(measure: string): string {
  if (isRate(measure)) return rateLabels[measure];
  const [kind, name = ""] = measure.split(/:(.*)/s);
  if (kind === "part_share") return `Share of open session time: ${name.replaceAll("_", " ")}`;
  if (kind === "tool_share") return `Share of open session time in ${name} tool work`;
  if (kind === "role_share") return `Share of agent work by ${name}`;
  return measure;
}

/** How often the rule calls a difference real when there is none, and finds one when there is. */
function rates(scored: Scored): string {
  const part = (name: string, value: number | null, reason: string | null) =>
    value === null
      ? `${name} not measured${reason === null ? "" : `: ${reason.replace(/\.$/, "")}`}`
      : `${name} ${percent.format(value)}`;
  return `${part("False alarms", scored.false_alarm_rate, scored.false_alarm_rate_reason)}; ${part(
    "detection",
    scored.detection_rate,
    scored.detection_rate_reason
  )}.`;
}

/** What two or more measures say in the same words, so the table says it once, not on each row. */
function sharedText(measures: readonly Scored[]) {
  const counted = (texts: readonly (string | null)[]) => {
    const counts = new Map<string, number>();
    for (const text of texts) if (text !== null) counts.set(text, (counts.get(text) ?? 0) + 1);
    return [...counts].filter(([, count]) => count > 1);
  };
  const reasons = new Map(counted(measures.map((scored) => scored.reason)));
  const [sharedRates] = counted(measures.map(rates)).sort(([, a], [, b]) => b - a);
  return {
    reasons,
    rates: sharedRates?.[0] ?? null,
    lines: [
      ...[...reasons].map(
        ([reason, count]) =>
          `${count} of ${measures.length} measures: ${reason.endsWith(".") ? reason : `${reason}.`}`
      ),
      ...(sharedRates === undefined ? [] : [sharedRates[0]]),
    ],
  };
}

const verdictLabels: Record<Scored["verdict"], string> = {
  real: "Real difference",
  too_small_to_tell: "Too small to tell",
  not_verifiable: "Not verifiable",
};

function valueCell(measure: string, value: number | null, reason: string | null) {
  return value === null ? (
    <>
      Unknown
      {reason !== null && (
        <span className={`block text-xs ${textSecondaryOnSurface}`}>{sentence(reason)}</span>
      )}
    </>
  ) : isRate(measure) ? (
    rate.format(value)
  ) : (
    percent.format(value)
  );
}

function SideRow({ side, label }: { side: Side; label: string }) {
  const figure = (value: string | null, reason: string | null) => (
    <td className={numberCell}>
      {value ?? "Unknown"}
      {value === null && reason !== null && (
        <span className={`block text-xs ${textSecondaryOnSurface}`}>{sentence(reason)}</span>
      )}
    </td>
  );
  return (
    <tr className="border-t border-line">
      <th scope="row" className="px-2 py-1 text-start font-medium">
        {label}
        <span className={`block text-xs font-normal ${textSecondaryOnSurface}`}>
          {side.experiment}, {windowTime(side.from)} to {windowTime(side.to)} UTC
        </span>
      </th>
      {figure(side.points === null ? null : signed.format(side.points), side.points_reason)}
      {figure(
        side.functions === null ? null : signed.format(side.functions),
        side.functions_reason
      )}
      {figure(side.merges === null ? null : count.format(side.merges), side.merges_reason)}
      {figure(side.work_ms === null ? null : hours(side.work_ms), side.work_ms_reason)}
      {figure(side.usd === null ? null : dollars.format(side.usd), side.usd_reason)}
    </tr>
  );
}

function Result({ answer }: { answer: Comparison }) {
  const [baseline, compared] = answer.selections;
  const shared = sharedText(answer.measures);
  return (
    <div className="mt-4 grid gap-3" data-comparison="result">
      <p className={`text-sm ${textSecondaryOnSurface}`}>
        {answer.form === "before_after" && answer.change_at !== null
          ? `Before and after the change at ${windowTime(answer.change_at)} UTC.`
          : "Two selections of equal length."}
      </p>
      <p className={`text-xs ${textMutedOnSurface}`}>{sentence(answer.method.rule)}</p>
      <TableScroll label="Compared selections">
        <table className="w-full min-w-[44rem] text-sm">
          <caption className="sr-only">Compared selections</caption>
          <thead>
            <tr className={`text-xs ${textMutedOnSurface}`}>
              <th className="px-2 py-1 text-start font-medium">Selection</th>
              <th className={`${numberCell} font-medium`}>{countNames.points.label}</th>
              <th className={`${numberCell} font-medium`}>{countNames.functions.label}</th>
              <th className={`${numberCell} font-medium`}>Merged pull requests</th>
              <th className={`${numberCell} font-medium`}>Agent work</th>
              <th className={`${numberCell} font-medium`}>Model cost</th>
            </tr>
          </thead>
          <tbody>
            {baseline && <SideRow side={baseline} label="Baseline" />}
            {compared && <SideRow side={compared} label="Compared" />}
          </tbody>
        </table>
      </TableScroll>
      {shared.lines.map((line) => (
        <p key={line} className={`text-xs ${textMutedOnSurface}`}>
          {line}
        </p>
      ))}
      <TableScroll label="Measures and verdicts">
        <table className="w-full min-w-[48rem] text-sm">
          <caption className="sr-only">Measures and verdicts</caption>
          <thead>
            <tr className={`text-xs ${textMutedOnSurface}`}>
              <th className="px-2 py-1 text-start font-medium">Measure</th>
              <th className={`${numberCell} font-medium`}>Baseline</th>
              <th className={`${numberCell} font-medium`}>Compared</th>
              <th className="px-2 py-1 text-start font-medium">Verdict</th>
            </tr>
          </thead>
          <tbody>
            {answer.measures.map((scored) => (
              <tr key={scored.measure} className="border-t border-line align-top">
                <th scope="row" className="px-2 py-1 text-start font-medium">
                  {measureLabel(scored.measure)}
                </th>
                <td className={numberCell}>
                  {valueCell(scored.measure, scored.baseline, scored.baseline_reason)}
                </td>
                <td className={numberCell}>
                  {valueCell(scored.measure, scored.compared, scored.compared_reason)}
                </td>
                <td className="px-2 py-1" data-verdict={scored.verdict}>
                  <span className="font-medium">{verdictLabels[scored.verdict]}</span>
                  {scored.reason !== null && !shared.reasons.has(scored.reason) && (
                    <span className={`block text-xs ${textSecondaryOnSurface}`}>
                      {sentence(scored.reason)}
                    </span>
                  )}
                  {rates(scored) !== shared.rates && (
                    <span className={`block text-xs ${textMutedOnSurface}`}>{rates(scored)}</span>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </TableScroll>
    </div>
  );
}

export function ComparePanel({
  experiment,
  window,
  className,
}: {
  experiment: string;
  window: { from: string; to: string };
  className: string;
}) {
  const from = wholeMs(window.from, "up");
  const to = wholeMs(window.to, "down");
  const length = to - from;
  const [mode, setMode] = useState<Mode>("periods");
  const [other, setOther] = useState("");
  const [start, setStart] = useState(() =>
    iso(Math.floor((from - length) / minuteMs) * minuteMs).slice(0, 16)
  );
  const [changeAt, setChangeAt] = useState("");
  const [error, setError] = useState("");
  const [asked, setAsked] = useState<string | null>(null);
  // The panel shows the comparison with the period before this window without being asked; the
  // form replaces it.
  const request =
    asked ??
    new URLSearchParams({
      experiment,
      from: iso(from),
      to: iso(to),
      compare_from: iso(from - length),
      compare_to: iso(from),
    }).toString();
  const query = useQuery({
    queryKey: ["experiment-comparison", request],
    queryFn: async ({ signal }) =>
      readActivityResponse(
        await untilWarm(`${comparisonPath}?${request}`, { signal }),
        experimentComparisonSchema,
        "The server returned an invalid comparison.",
        signal
      ),
    retry: false,
  });

  function submit(event: FormEvent) {
    event.preventDefault();
    const params = new URLSearchParams({ experiment });
    if (mode === "periods") {
      const compareFrom = inputMs(start);
      if (compareFrom === null) return setError("Give the compared start as a UTC date and time.");
      params.set("from", iso(from));
      params.set("to", iso(to));
      if (other.trim() !== "") params.set("compare_experiment", other.trim());
      params.set("compare_from", iso(compareFrom));
      params.set("compare_to", iso(compareFrom + length));
    } else {
      const change = inputMs(changeAt);
      if (change === null) return setError("Give the change time as a UTC date and time.");
      params.set("from", iso(change - length));
      params.set("to", iso(change));
      params.set("compare_from", iso(change));
      params.set("compare_to", iso(change + length));
      params.set("change_at", iso(change));
    }
    setError("");
    setAsked(params.toString());
  }

  return (
    <section className={className} aria-labelledby="experiment-compare">
      <h3 id="experiment-compare" className="mb-3 text-sm font-semibold">
        Compare, {hours(length)} against {hours(length)}
      </h3>
      <form onSubmit={submit} className="grid max-w-xl gap-3 text-sm">
        <fieldset className="flex flex-wrap gap-x-4 gap-y-1">
          <legend className="sr-only">What to compare with</legend>
          <label className="inline-flex items-center gap-2">
            <input
              type="radio"
              name="compare-mode"
              checked={mode === "periods"}
              onChange={() => setMode("periods")}
            />
            Another period or experiment
          </label>
          <label className="inline-flex items-center gap-2">
            <input
              type="radio"
              name="compare-mode"
              checked={mode === "change"}
              onChange={() => setMode("change")}
            />
            Before and after a change
          </label>
        </fieldset>
        {mode === "periods" ? (
          <>
            <label className="grid gap-1">
              Compared experiment (empty for {experiment})
              <input
                value={other}
                onChange={(event) => setOther(event.target.value)}
                autoComplete="off"
                placeholder="an experiment ID, or KEY/experiment:id"
              />
            </label>
            <label className="grid gap-1">
              Compared start (UTC)
              <input
                type="datetime-local"
                value={start}
                onChange={(event) => setStart(event.target.value)}
              />
            </label>
          </>
        ) : (
          <label className="grid gap-1">
            Change time (UTC)
            <input
              type="datetime-local"
              value={changeAt}
              onChange={(event) => setChangeAt(event.target.value)}
            />
          </label>
        )}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        <div>
          <Button type="submit" variant="secondary-compact">
            Compare
          </Button>
        </div>
      </form>
      {query.data ? (
        <Result answer={query.data} />
      ) : query.error ? (
        <div className="mt-4">
          <LoadError error={query.error} reload={() => query.refetch()} />
        </div>
      ) : (
        <p role="status" className="loading mt-4">
          Comparing…
        </p>
      )}
    </section>
  );
}
