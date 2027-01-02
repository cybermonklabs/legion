import type { Comparison, ExperimentNumbers, Selection } from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { type ReactNode, useMemo } from "react";

import { useMediaQuery } from "../../hooks/useDialog";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { clockWords } from "../activity-shell/activity-words";
import { ExperimentChart, type StripRow } from "./ExperimentChart";
import { AnswerSection, GroupBar, GroupLegend, LineText, usedGroups } from "./ExperimentParts";
import { NARROW_QUERY } from "./ExperimentSingle";
import { type ChartSpan, chartLayout, columnTitle } from "./experiment-chart";
import {
  type GradeChange,
  gradeChange,
  measureNote,
  measureTitle,
  measureValueWords,
  measureWords,
  partsGroups,
  type SideNames,
  selectionMoney,
  sideNames,
  verdictLine,
} from "./experiment-compare";
import { GROUP_WORDS, GROUPS, groupsOf, totalOf } from "./experiment-figures";
import {
  costLine,
  deliveredLine,
  joinParts,
  type Line,
  mergesPart,
  type Segment,
} from "./experiment-lines";
import type { ExperimentAnswer, ExperimentSide } from "./experiment-read";
import {
  countWords,
  dollarWords,
  hourWords,
  reasonTitle,
  reasonWords,
  shareWords,
  signedWords,
} from "./experiment-words";

const plain = (text: string): Segment => ({ text, tone: "plain" });
const bold = (text: string): Segment => ({ text, tone: "bold" });
const muted = (text: string, title?: string): Segment =>
  title === undefined ? { text, tone: "muted" } : { text, title, tone: "muted" };

interface SideView {
  readonly name: string;
  readonly numbers: ExperimentNumbers;
  readonly selection: Selection | null;
}

function sideViews(answer: ExperimentAnswer, comparison: Comparison, names: SideNames): SideView[] {
  if (comparison.form === "before_after") {
    const side = answer.sides[0];
    if (side === undefined) return [];
    return comparison.selections.map((selection, index) => ({
      name: index === 0 ? names.baseline : names.compared,
      numbers: side.numbers,
      selection,
    }));
  }
  return answer.sides.map((side, index) => ({
    name: side.id,
    numbers: side.numbers,
    selection: comparison.selections[index] ?? null,
  }));
}

function halfCount(what: string, change: GradeChange): Line {
  if (change.end === null) return [muted(`${what}: no grader reading in this half`)];
  return [
    bold(countWords(change.end)),
    plain(` ${what}`),
    ...(change.change === null
      ? []
      : [plain(", "), bold(signedWords(change.change)), plain(" in this half")]),
  ];
}

function halfDelivered(numbers: ExperimentNumbers, selection: Selection): Line {
  const grades = numbers.grades;
  const proofs: Line[] =
    grades.length === 0
      ? [
          numbers.grades_unknown === null || numbers.grades_unknown === undefined
            ? [muted("proofs: no grader data")]
            : [
                muted(
                  `proofs: ${reasonWords(numbers.grades_unknown)}`,
                  reasonTitle(numbers.grades_unknown)
                ),
              ],
        ]
      : [
          halfCount(
            "point theorems",
            gradeChange(grades, selection.from, selection.to, (g) => g.points)
          ),
          halfCount(
            "functions proved",
            gradeChange(grades, selection.from, selection.to, (g) => g.functions)
          ),
        ];
  return joinParts([...proofs, mergesPart(numbers.delivered)]);
}

function halfCost(numbers: ExperimentNumbers, selection: Selection): Line {
  const money = selectionMoney(selection, numbers.hours);
  return joinParts([
    selection.open_ms === null
      ? [muted(`agent h: ${selection.open_ms_reason ?? "not known"}`)]
      : [bold(hourWords(selection.open_ms)), plain(" agent h")],
    selection.work_ms === null ? [] : [plain(`${hourWords(selection.work_ms)} h working`)],
    money.usd === null
      ? [muted("model cost not known", selection.usd_reason ?? undefined)]
      : [
          ...(money.atLeast ? [plain("at least ")] : []),
          bold(dollarWords(money.usd)),
          ...(money.atLeast
            ? [muted(" (a model call has no price)", selection.usd_reason ?? undefined)]
            : []),
        ],
  ]);
}

function lostWords(selection: Selection): Line {
  const groups = partsGroups(selection.parts);
  const total = totalOf(groups);
  if (total <= 0) return [muted("no agent time")];
  const lost = GROUPS.filter(
    (group) => group !== "working" && group !== "unknown" && group !== "unsplit"
  )
    .map((group) => ({ group, ms: groups[group] }))
    .filter((part) => part.ms > 0)
    .sort((a, b) => b.ms - a.ms);
  const first = lost[0];
  return joinParts([
    first === undefined
      ? [plain("no time lost")]
      : [bold(GROUP_WORDS[first.group]), plain(` ${shareWords(first.ms, total)}`)],
    groups.unsplit > 0 ? [muted(`${shareWords(groups.unsplit, total)} not split`)] : [],
    groups.unknown > 0
      ? [muted(`${shareWords(groups.unknown, total)} work or wait not known`)]
      : [],
  ]);
}

function SideColumns({
  lines,
  views,
}: {
  readonly lines: readonly Line[];
  readonly views: readonly SideView[];
}): ReactNode {
  return (
    <div className="grid grid-cols-1 gap-3 min-[700px]:grid-cols-2">
      {views.map((view, index) => (
        <div className="min-w-0" key={view.name}>
          <h3 className={`m-0 mb-1 text-sm font-semibold ${textPrimaryOnCanvas}`}>{view.name}</h3>
          <p className={`m-0 text-sm leading-snug ${textSecondaryOnCanvas}`}>
            <LineText line={lines[index] ?? []} />
          </p>
        </div>
      ))}
    </div>
  );
}

function spanOf(answer: ExperimentAnswer, views: readonly SideView[]): ChartSpan {
  const firsts = views.flatMap((view) =>
    view.numbers.first_seen ? [Date.parse(view.numbers.first_seen)] : []
  );
  const lasts = views.flatMap((view) =>
    view.numbers.last_seen ? [Date.parse(view.numbers.last_seen)] : []
  );
  const now = Math.min(Date.parse(answer.cut), Date.parse(answer.window.to));
  return {
    first: firsts.length === 0 ? null : new Date(Math.min(...firsts)).toISOString(),
    last: lasts.length === 0 ? null : new Date(Math.max(...lasts)).toISOString(),
    now: new Date(now).toISOString(),
    start: answer.window.from,
  };
}

function agentsRow(
  label: string,
  numbers: ExperimentNumbers,
  span: ChartSpan,
  narrow: boolean
): StripRow {
  const columns = chartLayout(span, numbers.hours, narrow).columns.map((column) =>
    groupsOf(column.bands)
  );
  return {
    columns,
    kind: "stack",
    label,
    scale: Math.max(0, ...columns.map((split) => totalOf(split))),
    title: (column) => {
      const split = columns[column.index];
      const total = split === undefined ? 0 : totalOf(split);
      return columnTitle(column, [
        label,
        total === 0 ? "no agent time" : `${hourWords(total)} agent h`,
      ]);
    },
    total: (
      <span className={`font-semibold ${textPrimaryOnCanvas}`}>
        {typeof numbers.open_ms === "number" ? `${hourWords(numbers.open_ms)} h` : "—"}
      </span>
    ),
  };
}

function MeasuresTable({
  comparison,
  names,
}: {
  readonly comparison: Comparison;
  readonly names: SideNames;
}): ReactNode {
  const cell = `border-t px-2 py-1 align-top ${borderDefault}`;
  return (
    <div className="overflow-x-auto">
      <table className={`w-full border-collapse text-left text-sm ${textSecondaryOnCanvas}`}>
        <caption className={`mb-1 text-left text-xs ${textMutedOnCanvas}`}>
          {`Each measure is read per hour in ${countWords(comparison.method.periods)} periods; — is no value.`}
        </caption>
        <thead>
          <tr className={`text-xs ${textMutedOnCanvas}`}>
            <th className="px-2 py-1 font-normal" scope="col">
              measure
            </th>
            <th className="px-2 py-1 text-right font-normal" scope="col">
              {names.baseline}
            </th>
            <th className="px-2 py-1 text-right font-normal" scope="col">
              {names.compared}
            </th>
            <th className="px-2 py-1 font-normal" scope="col">
              note
            </th>
          </tr>
        </thead>
        <tbody>
          {comparison.measures.map((measure) => (
            <tr key={measure.measure}>
              <th className={`${cell} font-normal ${textPrimaryOnCanvas}`} scope="row">
                {measureWords(measure.measure)}
              </th>
              <td
                className={`${cell} text-right tabular-nums`}
                title={measure.baseline_reason ?? undefined}
              >
                {measureValueWords(measure.measure, measure.baseline)}
              </td>
              <td
                className={`${cell} text-right tabular-nums`}
                title={measure.compared_reason ?? undefined}
              >
                {measureValueWords(measure.measure, measure.compared)}
              </td>
              <td className={cell} title={measureTitle(measure)}>
                {measureNote(measure, names)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function ExperimentSides({
  answer,
  comparison,
  links,
}: {
  readonly answer: ExperimentAnswer;
  readonly comparison: Comparison;
  readonly links: readonly { readonly label: string; readonly onClick: () => void }[];
}): ReactNode {
  const narrow = useMediaQuery(NARROW_QUERY);
  const names = sideNames(comparison);
  const views = useMemo(() => sideViews(answer, comparison, names), [answer, comparison, names]);
  const span = useMemo(() => spanOf(answer, views), [answer, views]);
  const layout = useMemo(
    () => chartLayout(span, views[0]?.numbers.hours ?? [], narrow),
    [span, views, narrow]
  );
  const beforeAfter = comparison.form === "before_after";
  const first: ExperimentSide | undefined = answer.sides[0];
  const rows: StripRow[] = beforeAfter
    ? first === undefined
      ? []
      : [agentsRow(first.id, first.numbers, span, narrow)]
    : answer.sides.map((side) => agentsRow(side.id, side.numbers, span, narrow));
  const change =
    beforeAfter && comparison.change_at !== null
      ? {
          left: names.compared,
          right: names.baseline,
          x: layout.xOf(Date.parse(comparison.change_at)),
        }
      : null;
  const groups = views.map((view) =>
    view.selection === null ? null : partsGroups(view.selection.parts)
  );
  const delivered = views.map((view) =>
    beforeAfter && view.selection !== null
      ? halfDelivered(view.numbers, view.selection)
      : deliveredLine(view.numbers, answer.cut)
  );
  const cost = views.map((view) =>
    beforeAfter && view.selection !== null
      ? halfCost(view.numbers, view.selection)
      : costLine(view.numbers)
  );
  return (
    <>
      <AnswerSection
        label={beforeAfter ? "Rate change" : "Better setup"}
        line={verdictLine(comparison)}
      />
      <AnswerSection
        label="Delivered"
        line={
          beforeAfter && comparison.change_at !== null
            ? [plain(`before and after ${clockWords(comparison.change_at)}`)]
            : [
                plain(
                  `${names.baseline} and ${names.compared}, ${clockWords(answer.window.from)} to ${clockWords(answer.window.to)}`
                ),
              ]
        }
      >
        <div className="flex flex-col gap-3">
          <SideColumns lines={delivered} views={views} />
          <ExperimentChart
            axisLabel="Agent h"
            change={change}
            layout={layout}
            onPick={null}
            rows={rows}
            title={beforeAfter ? "Agents by hour, before and after" : "Agents by hour, each setup"}
          />
          <GroupLegend
            groups={usedGroups(rows.flatMap((row) => (row.kind === "stack" ? row.columns : [])))}
          />
        </div>
      </AnswerSection>
      <AnswerSection label="Cost" line={[plain("agent hours and model dollars on each side")]}>
        <SideColumns lines={cost} views={views} />
      </AnswerSection>
      <AnswerSection label="Time lost" line={[plain("each bar is all agent time on that side")]}>
        <div className="flex flex-col gap-2">
          {views.map((view, index) => {
            const split = groups[index];
            if (split === null || split === undefined || view.selection === null) return null;
            return (
              <div
                className="grid grid-cols-[7rem_minmax(0,1fr)] items-center gap-x-3 gap-y-1 max-[600px]:grid-cols-1"
                key={view.name}
              >
                <span className={`truncate text-sm ${textPrimaryOnCanvas}`}>{view.name}</span>
                <div className="flex flex-col gap-1">
                  <GroupBar
                    groups={split}
                    label={`${view.name}: all agent time`}
                    scale={totalOf(split)}
                  />
                  <span className={`text-xs ${textSecondaryOnCanvas}`}>
                    <LineText line={lostWords(view.selection)} />
                  </span>
                </div>
              </div>
            );
          })}
          <GroupLegend groups={usedGroups(groups.filter((split) => split !== null))} />
        </div>
      </AnswerSection>
      <AnswerSection
        label="Measures"
        line={[plain("each side's value; hover a note for the full reason")]}
      >
        <MeasuresTable comparison={comparison} names={names} />
      </AnswerSection>
      {links.length === 0 ? null : (
        <p className={`m-0 flex flex-wrap gap-x-4 border-t px-3 py-2 text-sm ${borderDefault}`}>
          {links.map((link) => (
            <Button key={link.label} onClick={link.onClick} variant="link">
              {link.label}
            </Button>
          ))}
        </p>
      )}
    </>
  );
}
