// The prototype's web/src/components/SpreadBars.tsx, ported; its fills are the `chartBar` tokens,
// since no component writes a colour utility of its own. Where a lead-time eval may judge the chart
// (`judged`), each of a day's two bars takes its own verdict, the median bar by the day's median
// and the p90 bar by its p90, in the target's direction and inclusiveness, and none where the
// target does not judge that statistic (`lib/target.ts`'s `ownVerdict`), and the dashed line is
// drawn exactly where the bars take one (`targetLine`), rather than the prototype's strict "under
// the target" of each bar's figure, since a person may make a target inclusive, turn its direction,
// and judge one of the two statistics and not the other; and a day's title writes each toned bar's
// value on its value's side of the target, by the verdict that bar takes (`judgeFigure`,
// dispatch://INFRA-2916, R3-C1). The Evals tab's charts draw through it too, naming the values it
// draws in the DOM (`marks`) and drawing the compare range's median and p90 as muted bars behind
// each day's (`compare`, dispatch://INFRA-2918/artifact/plan-md, D4 and D6). As in `Sparkbars`,
// the bars of one fill are one `<path>` and the day under the pointer is the chart's title
// (dispatch://INFRA-2918).
import { chartBar } from "../../theme/classes";
import { NO_DATA } from "../evals/chart-model";
import { barScale } from "./lib/barScale";
import {
  type Judge,
  judgeFigure,
  ownVerdict,
  type Target,
  type Tone,
  targetLine,
  toneOf,
  type WriteFigure,
} from "./lib/target";
import {
  barPath,
  compareBarsPath,
  usePlaceUnderPointer,
  type ValueMarks,
  valueList,
} from "./Sparkbars";

export interface SpreadBarDay {
  day: string; // YYYY-MM-DD, the tooltip's prefix
  n: number;
  median_minutes: number | null;
  p90_minutes: number | null;
  partial: boolean;
}

/** The compare range's median and p90 at one day's place. */
export interface SpreadCompare {
  readonly median: number | null;
  readonly p90: number | null;
}

const MEDIAN: Judge = "minutes.median";
const P90: Judge = "minutes.p90";

/** The statistics a judged chart's bars draw, a day's value of each: a lead time's median and its
 *  p90, over which `targetLine` draws the dashed line. */
const SPREAD_STATISTICS: readonly Judge[] = [MEDIAN, P90];

interface Props {
  days: readonly SpreadBarDay[];
  // Where a lead-time eval may judge the bars: its slug and its target, which the bars of each
  // verdict name (`data-eval`, and `data-statistic` `minutes.median` or `minutes.p90`, with
  // `data-span="day"`) and are judged by. Omitted on a chart no eval judges, whose bars read
  // neutral under no line.
  judged?: { evalSlug: string; target: Target };
  noun: string; // what `n` counts, "runs"
  // How a day's title writes a bar's minutes: their usual digits, and the more a toned bar takes
  // where those would put its value on the other side of the target from its verdict
  // (`judgeFigure`).
  write: (minutes: number) => WriteFigure;
  // An eval chart's names for the values it draws (`ValueMarks`), the median bars' statistic named
  // `median` and the p90 bars' `p90`. Omitted, the bars name none.
  marks?: ValueMarks;
  // The compare range's median and p90 at each day's place, drawn muted behind the day's bars.
  // Omitted, no compare range is drawn; given with no value, its series is drawn empty.
  compare?: readonly SpreadCompare[];
  // Whether the bars are drawn; false draws the empty chart at its size, while the Evals tab holds
  // the section's charts back (`ChartRendererProps.drawn`). Omitted, drawn.
  drawn?: boolean;
}

const BAR = 12;
const HEIGHT = 36;

/** The fills of a median bar by its verdict, and of a p90 bar, drawn faint behind it. */
const TONES = {
  median: { met: chartBar.met, missed: chartBar.missed, neutral: chartBar.neutral },
  p90: { met: chartBar.metFaint, missed: chartBar.missedFaint, neutral: chartBar.neutralFaint },
} as const;

/** One set of bars one path draws: their statistic, verdict and fade. */
interface BarSet {
  readonly statistic: "median" | "p90";
  readonly tone: Tone;
  readonly partial: boolean;
  d: string;
}

/** One bar per day: the p90 drawn faint behind the median. Where an eval judges the chart, a dashed
 * line marks its target where the bars take a tone, and each bar is green where its own value
 * meets the target, red where it misses it and neutral where it has no verdict, so a day's two
 * bars may differ. Today's partial day is faded. A compare range draws its median and p90 muted
 * behind each day, the day's bars narrowed in front. Plain SVG, like `Sparkbars`. */
export function SpreadBars({ days, judged, noun, write, marks, compare, drawn = true }: Props) {
  const line = judged === undefined ? undefined : targetLine(judged.target, SPREAD_STATISTICS);
  const y = barScale(
    1,
    line,
    [...days.map((d) => d.p90_minutes), ...(compare ?? []).map((c) => c.p90 ?? c.median)],
    HEIGHT
  );
  const hover = usePlaceUnderPointer(days.length);
  // Narrowed in front of the compare range's bars, so the muted bars behind show on both sides.
  const inset = compare === undefined ? 1 : 3;
  // A day's value of statistic as its title writes it, null where it has none: judgeFigure writes
  // it in the usual digits under no verdict where no eval judges the chart (a null target).
  const figureText = (statistic: Judge, minutes: number | null) =>
    minutes === null
      ? null
      : judgeFigure(judged?.target ?? null, statistic, "day", minutes, write(minutes)).text;
  const titleOf = (i: number) => {
    const d = days[i];
    if (d === undefined) return "";
    const median = figureText(MEDIAN, d.median_minutes);
    const p90 = figureText(P90, d.p90_minutes);
    const compared = compare?.[i];
    const versus =
      compared === undefined
        ? ""
        : `; compare ${
            compared.median === null || compared.p90 === null
              ? NO_DATA
              : `median ${write(compared.median)(0)}, p90 ${write(compared.p90)(0)}`
          }`;
    return `${d.day}${d.partial ? " (today so far)" : ""}: ${
      median === null || p90 === null
        ? `no ${noun}`
        : `median ${median}, p90 ${p90}, ${d.n} ${noun}`
    }${versus}`;
  };
  // The window's bars by statistic, verdict and fade, each set one path; the p90 sets come first,
  // so the median bars are drawn in front of them. A bar's tone is its own verdict (`ownVerdict`,
  // which `judgeFigure` reads too); only a day's title, read on hover, writes its values.
  const sets = new Map<string, BarSet>();
  // The stubs of days with nothing to measure, by whether the day is partial.
  const empty = { false: "", true: "" };
  const add = (set: Omit<BarSet, "d">, d: string) => {
    const key = `${set.statistic}:${set.tone}:${set.partial}`;
    const held = sets.get(key);
    if (held === undefined) sets.set(key, { ...set, d });
    else held.d += d;
  };
  const verdict = (statistic: Judge, minutes: number | null) =>
    minutes === null
      ? null
      : { met: ownVerdict(judged?.target ?? null, statistic, "day", minutes), minutes };
  /** Day `i`'s bar of `minutes`, or the stub of a day with nothing to measure. */
  const dayBar = (i: number, minutes: number | null) =>
    minutes === null
      ? barPath(i * BAR + 1, HEIGHT - 1, BAR - 2, 1)
      : barPath(i * BAR + inset, y(minutes), BAR - 2 * inset, Math.max(HEIGHT - y(minutes), 1));
  if (drawn)
    days.forEach((d, i) => {
      const median = verdict(MEDIAN, d.median_minutes);
      const p90 = verdict(P90, d.p90_minutes);
      if (median === null || p90 === null) {
        empty[`${d.partial}`] += dayBar(i, null);
        return;
      }
      for (const [statistic, one] of [
        ["p90", p90],
        ["median", median],
      ] as const)
        add(
          {
            partial: d.partial,
            statistic,
            tone: toneOf(one.met),
          },
          dayBar(i, one.minutes)
        );
    });
  // The compare range's values at the days' places: one past the last day is drawn nowhere.
  const comparedDays = (compare ?? []).slice(0, days.length);
  /** The compare range's muted bars of `statistic`, named as the values it draws. */
  const compareGroup = (statistic: "median" | "p90", opacity?: number) => {
    const values = comparedDays.map((c) => c[statistic]);
    return (
      <g data-series-range="compare" {...valueList(marks, values, "compare", statistic)}>
        <path
          className={chartBar.compare}
          d={compareBarsPath(values, y, BAR, HEIGHT)}
          opacity={opacity}
        />
      </g>
    );
  };
  const windowGroup = (statistic: "median" | "p90") => (
    <g
      data-series-range="window"
      {...valueList(
        marks,
        days.map((d) =>
          d.median_minutes === null || d.p90_minutes === null ? null : d[`${statistic}_minutes`]
        ),
        "window",
        statistic
      )}
    >
      {[...sets.values()]
        .filter((set) => set.statistic === statistic)
        .map((set) => (
          <path
            className={TONES[statistic][set.tone]}
            d={set.d}
            data-eval={judged?.evalSlug}
            data-span={judged === undefined ? undefined : "day"}
            data-statistic={
              judged === undefined ? undefined : statistic === "median" ? MEDIAN : P90
            }
            data-tone={set.tone}
            key={`${set.tone}:${set.partial}`}
            opacity={set.partial ? 0.55 : undefined}
          />
        ))}
    </g>
  );
  return (
    <svg
      viewBox={`0 0 ${days.length * BAR} ${HEIGHT}`}
      preserveAspectRatio="none"
      className="block h-9 w-full"
      role="img"
      aria-label="per-day median and p90"
      onPointerLeave={hover.onPointerLeave}
      onPointerMove={hover.onPointerMove}
    >
      {!drawn ? null : (
        <>
          {hover.place === null ? null : <title>{titleOf(hover.place)}</title>}
          {compare === undefined ? null : (
            <>
              {compareGroup("p90", 0.6)}
              {compareGroup("median")}
            </>
          )}
          {windowGroup("p90")}
          {windowGroup("median")}
          {(["false", "true"] as const).map((partial) =>
            empty[partial] === "" ? null : (
              <path
                className={chartBar.empty}
                d={empty[partial]}
                data-tone="empty"
                key={partial}
                opacity={partial === "true" ? 0.55 : undefined}
              />
            )
          )}
          {line !== undefined && (
            <line
              x1={0}
              x2={days.length * BAR}
              y1={y(line)}
              y2={y(line)}
              className={chartBar.targetLine}
              strokeDasharray="3 2"
              vectorEffect="non-scaling-stroke"
            />
          )}
        </>
      )}
    </svg>
  );
}
