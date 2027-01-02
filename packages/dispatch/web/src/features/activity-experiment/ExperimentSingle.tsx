import type { ExperimentNumbers } from "@legion/contracts/dispatch-api-v2";
import { type ReactNode, useMemo } from "react";

import { useMediaQuery } from "../../hooks/useDialog";
import { experimentChart, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  surfaceBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { ExperimentChart, type StripRow } from "./ExperimentChart";
import {
  AnswerSection,
  GroupLegend,
  LineText,
  RoleRows,
  TimeLostBlock,
  usedGroups,
} from "./ExperimentParts";
import { type ChartLayout, chartLayout, columnTitle, stepLine } from "./experiment-chart";
import {
  GROUP_WORDS,
  GROUPS,
  groupsOf,
  moneyOf,
  peakSessions,
  totalOf,
} from "./experiment-figures";
import {
  costLine,
  deliveredLine,
  type Line,
  moneyPart,
  summaryLine,
  timeLostLine,
} from "./experiment-lines";
import type { ExperimentAnswer, ExperimentSide } from "./experiment-read";
import { countWords, dollarWords, hourWords, reasonTitle, reasonWords } from "./experiment-words";

export const NARROW_QUERY = "(max-width: 599px)";

function sessionsWords(count: number): string {
  return `${countWords(count)} session${count === 1 ? "" : "s"}`;
}

function Muted({ children, title }: { readonly children: ReactNode; readonly title?: string }) {
  return (
    <span className={textMutedOnCanvas} title={title}>
      {children}
    </span>
  );
}

function proofRows(numbers: ExperimentNumbers, layout: ChartLayout): StripRow[] {
  const delivered = numbers.delivered;
  const grades = numbers.grades;
  if (grades.length === 0) {
    const unknown = numbers.grades_unknown ?? delivered.points_unknown ?? null;
    return [
      {
        kind: "steps",
        label: "Proofs",
        line: null,
        total:
          unknown === null ? (
            <Muted>no graded push in this window</Muted>
          ) : (
            <Muted title={reasonTitle(unknown)}>{reasonWords(unknown)}</Muted>
          ),
      },
    ];
  }
  const pointsTotal = delivered.points_total ?? 0;
  const functionsTotal = delivered.functions_total ?? 0;
  const count = (value: number | null | undefined, total: number | null | undefined) =>
    typeof value === "number"
      ? `${countWords(value)}${typeof total === "number" ? ` of ${countWords(total)}` : ""}`
      : null;
  const points = count(delivered.points_end, delivered.points_total);
  const functions = count(delivered.functions_end, delivered.functions_total);
  return [
    {
      kind: "steps",
      label: "Point theorems",
      line: stepLine(layout, grades, (grade) => grade.points, pointsTotal),
      total:
        points ??
        (delivered.points_unknown ? (
          <Muted title={reasonTitle(delivered.points_unknown)}>
            {reasonWords(delivered.points_unknown)}
          </Muted>
        ) : (
          <Muted>no reading</Muted>
        )),
    },
    {
      kind: "steps",
      label: "Proved functions",
      line: stepLine(layout, grades, (grade) => grade.functions, functionsTotal),
      total:
        functions ??
        (delivered.functions_unknown ? (
          <Muted title={reasonTitle(delivered.functions_unknown)}>
            {reasonWords(delivered.functions_unknown)}
          </Muted>
        ) : (
          <Muted>no reading</Muted>
        )),
    },
  ];
}

export function hourRows(numbers: ExperimentNumbers, layout: ChartLayout): StripRow[] {
  const merges = layout.columns.map((column) => column.hour?.merges ?? null);
  const mergesUnknown =
    numbers.hours.find((hour) => hour.merges_unknown)?.merges_unknown ??
    numbers.delivered.merged_pulls_unknown ??
    null;
  const knownMerges = numbers.hours.some((hour) => typeof hour.merges === "number");
  const peakMerges = Math.max(0, ...merges.map((value) => value ?? 0));
  const groups = layout.columns.map((column) => groupsOf(column.bands));
  const scale = Math.max(0, ...groups.map((split) => totalOf(split)));
  const money = moneyOf(numbers.cost, numbers.hours);
  const usd = layout.columns.map((column) =>
    column.hour === null ? 0 : typeof column.hour.usd === "number" ? column.hour.usd : null
  );
  const moneyLine: Line = moneyPart(numbers, money).filter((segment) => segment.tone !== "muted");
  return [
    {
      fill: experimentChart.merges.fill,
      kind: "bars",
      label: "Merged PRs",
      title: (column, value) =>
        columnTitle(column, [value === null ? "merges not known" : `${countWords(value)} merged`]),
      total:
        typeof numbers.delivered.merged_pulls === "number" ? (
          <>
            {peakMerges > 0 ? (
              <span
                className={`block ${textMutedOnCanvas}`}
              >{`peak ${countWords(peakMerges)}/h`}</span>
            ) : null}
            <span className={`font-semibold ${textPrimaryOnCanvas}`}>
              {countWords(numbers.delivered.merged_pulls)}
            </span>
          </>
        ) : (
          <Muted title={mergesUnknown === null ? undefined : reasonTitle(mergesUnknown)}>
            {mergesUnknown === null ? "not known" : reasonWords(mergesUnknown)}
          </Muted>
        ),
      unknown: knownMerges
        ? null
        : mergesUnknown === null
          ? "not known"
          : reasonWords(mergesUnknown),
      values: merges,
    },
    {
      columns: groups,
      kind: "stack",
      label: "Agents",
      scale,
      title: (column) => {
        const split = groupsOf(column.bands);
        const total = totalOf(split);
        if (total === 0) return columnTitle(column, ["no agent time"]);
        return columnTitle(column, [
          sessionsWords(column.hour?.sessions ?? 0),
          `${hourWords(total)} agent h`,
          ...GROUPS.filter((group) => split[group] > 0).map(
            (group) => `${GROUP_WORDS[group]} ${hourWords(split[group])} h`
          ),
        ]);
      },
      total: (
        <>
          <span
            className={`block ${textMutedOnCanvas}`}
          >{`peak ${countWords(peakSessions(numbers.hours))} sessions/h`}</span>
          <span className={`font-semibold ${textPrimaryOnCanvas}`}>
            {typeof numbers.open_ms === "number" ? `${hourWords(numbers.open_ms)} h` : "—"}
          </span>
        </>
      ),
    },
    {
      fill: experimentChart.usd.fill,
      kind: "bars",
      label: "Model $",
      title: (column, value) =>
        columnTitle(column, [
          value === null
            ? `a model call has no price${typeof column.hour?.unpriced === "number" ? ` (${countWords(column.hour.unpriced)})` : ""}`
            : dollarWords(value),
        ]),
      total:
        money.usd === null ? (
          <Muted title={money.unknown === null ? undefined : reasonTitle(money.unknown)}>
            {money.unknown === null ? "not known" : reasonWords(money.unknown)}
          </Muted>
        ) : (
          <LineText line={moneyLine} />
        ),
      unknown: null,
      values: usd,
    },
  ];
}

export function chartSpanOf(answer: ExperimentAnswer, numbers: ExperimentNumbers) {
  const now = Math.min(Date.parse(answer.cut), Date.parse(answer.window.to));
  return {
    first: numbers.first_seen ?? null,
    last: numbers.last_seen ?? null,
    now: new Date(now).toISOString(),
    start: answer.window.from,
  };
}

export function SummaryLine({ numbers }: { readonly numbers: ExperimentNumbers }): ReactNode {
  return (
    <p className={`m-0 text-sm ${textSecondaryOnCanvas}`}>
      <LineText line={summaryLine(numbers)} />
    </p>
  );
}

export function ExperimentCard({ children }: { readonly children: ReactNode }): ReactNode {
  return <div className={`rounded-md border ${borderDefault} ${surfaceBg}`}>{children}</div>;
}

export function ExperimentSingle({
  answer,
  compareLine,
  onPick,
  side,
}: {
  readonly answer: ExperimentAnswer;
  readonly compareLine: ReactNode;
  readonly onPick: (at: string) => void;
  readonly side: ExperimentSide;
}): ReactNode {
  const narrow = useMediaQuery(NARROW_QUERY);
  const numbers = side.numbers;
  const layout = useMemo(
    () => chartLayout(chartSpanOf(answer, numbers), numbers.hours, narrow),
    [answer, numbers, narrow]
  );
  const rows = useMemo(
    () => [...proofRows(numbers, layout), ...hourRows(numbers, layout)],
    [numbers, layout]
  );
  const agentGroups = layout.columns.map((column) => groupsOf(column.bands));
  return (
    <ExperimentCard>
      <AnswerSection label="Delivered" line={deliveredLine(numbers, answer.cut)}>
        <div className="flex flex-col gap-2">
          <ExperimentChart
            axisLabel="Total"
            change={null}
            layout={layout}
            onPick={onPick}
            rows={rows}
            title={`${side.id} by hour, the newest hour at the left`}
          />
          <GroupLegend groups={usedGroups(agentGroups)} />
        </div>
      </AnswerSection>
      <div className="grid grid-cols-1 min-[1100px]:grid-cols-2">
        <div className={`min-[1100px]:border-r ${borderDefault}`}>
          <AnswerSection label="Cost" line={costLine(numbers)}>
            {numbers.roles.length === 0 ? null : <RoleRows roles={numbers.roles} />}
          </AnswerSection>
        </div>
        <div className={`border-t ${borderDefault} min-[1100px]:border-t-0`}>
          <AnswerSection label="Time lost" line={timeLostLine(numbers)}>
            <TimeLostBlock numbers={numbers} />
          </AnswerSection>
        </div>
      </div>
      {compareLine}
    </ExperimentCard>
  );
}
