import {
  Button,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
} from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { ActivityHeader, ActivityShell } from "../activity-shell/ActivityShell";
import {
  type ActivityScope,
  type ActivityWindow,
  type SetActivityScope,
  useActivityScope,
  windowReadAt,
} from "../activity-shell/activity-address";
import { clockWords } from "../activity-shell/activity-words";
import { AnswerSection } from "./ExperimentParts";
import { ExperimentSides } from "./ExperimentSides";
import { ExperimentCard, ExperimentSingle, SummaryLine } from "./ExperimentSingle";
import type { Line } from "./experiment-lines";
import {
  type ExperimentAnswer,
  type ExperimentSide,
  experimentListQuery,
  experimentQuery,
} from "./experiment-read";

export const EXPERIMENT_LOADING = "Reading the experiment…";
export const EXPERIMENT_READ_FAILED = "Could not read the experiment.";
export const NO_CHANGE_WORDS = "no change compared · pick an hour on the chart or here";
export const NO_COMPARE_WORDS = "no setup compared · pick an experiment to compare with";

const HOUR_MS = 3_600_000;

function titleOf(scope: ActivityScope): string {
  const { change, id, vs } = scope.experiment;
  if (change !== "") return `${id}, before and after ${clockWords(change)}`;
  if (vs !== "") return `${id} and ${vs}`;
  return id;
}

function Head({
  answer,
  scope,
}: {
  readonly answer: ExperimentAnswer | undefined;
  readonly scope: ActivityScope;
}) {
  const title = titleOf(scope);
  return (
    <>
      <h1
        className={`min-w-0 flex-1 basis-3/5 truncate text-xl font-semibold @min-[40rem]/activity:basis-0 ${textPrimaryOnCanvas}`}
        title={title}
      >
        {title}
      </h1>
      {answer === undefined ? null : (
        <span
          className={`whitespace-nowrap text-xs @min-[40rem]/activity:ml-auto ${textMutedOnCanvas}`}
        >
          Data to <time dateTime={answer.cut}>{clockWords(answer.cut)}</time>
        </span>
      )}
    </>
  );
}

export function shiftWindow(
  window: ActivityWindow,
  steps: number,
  now: number
): ActivityWindow | null {
  const length = Date.parse(window.to) - Date.parse(window.from);
  const to = Date.parse(window.to) + steps * length;
  if (to >= now) return null;
  return { from: new Date(to - length).toISOString(), to: new Date(to).toISOString() };
}

function WindowControl({
  onChange,
  scope,
}: {
  readonly onChange: SetActivityScope;
  readonly scope: ActivityScope;
}): ReactNode {
  const now = Date.now();
  const window = windowReadAt(scope.window, now);
  const move = (steps: number) => {
    const next = shiftWindow(window, steps, now);
    onChange(
      next === null
        ? { change: "", from: "", to: "" }
        : { change: "", from: next.from, to: next.to }
    );
  };
  const recent = scope.window === null;
  return (
    <div className={`mt-2 mb-3 flex flex-wrap items-center gap-2 text-sm ${textSecondaryOnCanvas}`}>
      <span>
        <time dateTime={window.from}>{clockWords(window.from)}</time>
        {" to "}
        {recent ? "now" : <time dateTime={window.to}>{clockWords(window.to)}</time>}
      </span>
      <Button onClick={() => move(-1)} variant="secondary-compact">
        Earlier
      </Button>
      {recent ? null : (
        <>
          <Button onClick={() => move(1)} variant="secondary-compact">
            Later
          </Button>
          <Button
            onClick={() => onChange({ change: "", from: "", to: "" })}
            variant="secondary-compact"
          >
            Now
          </Button>
        </>
      )}
    </div>
  );
}

interface PickOption {
  readonly label: string;
  readonly value: string;
}

function PickOne({
  label,
  onPick,
  options,
  placeholder,
}: {
  readonly label: string;
  readonly onPick: (value: string) => void;
  readonly options: readonly PickOption[];
  readonly placeholder: string;
}): ReactNode {
  const labels = new Map(options.map((option) => [option.value, option.label]));
  return (
    <Select<string>
      onValueChange={(picked) => {
        if (picked !== null && picked !== "") onPick(picked);
      }}
      value={null}
    >
      <span className="flex max-w-64 shrink-0">
        <SelectTrigger aria-label={label} sizing="content">
          <SelectValue placeholder={placeholder}>
            {(value: string | null) =>
              value === null ? placeholder : (labels.get(value) ?? value)
            }
          </SelectValue>
        </SelectTrigger>
      </span>
      <SelectPopup align="start" aria-label={label}>
        {options.map((option) => (
          <SelectItem key={option.value} value={option.value}>
            {option.label}
          </SelectItem>
        ))}
      </SelectPopup>
    </Select>
  );
}

export function changeHours(answer: ExperimentAnswer, side: ExperimentSide): readonly PickOption[] {
  const from = Date.parse(answer.window.from) + HOUR_MS;
  const to = Math.min(Date.parse(answer.window.to), Date.parse(answer.cut)) - HOUR_MS;
  return side.numbers.hours
    .map((hour) => Date.parse(hour.hour))
    .filter((at) => at >= from && at <= to)
    .sort((a, b) => b - a)
    .map((at) => {
      const value = new Date(at).toISOString();
      return { label: clockWords(value), value };
    });
}

function CompareLines({
  answer,
  onChange,
  scope,
  side,
}: {
  readonly answer: ExperimentAnswer;
  readonly onChange: SetActivityScope;
  readonly scope: ActivityScope;
  readonly side: ExperimentSide;
}): ReactNode {
  const list = useQuery(experimentListQuery(scope));
  const others = (list.data ?? [])
    .filter((row) => row.id !== side.id)
    .map((row) => ({ label: row.id, value: row.id }));
  const hours = changeHours(answer, side);
  const compare: Line = [{ text: NO_COMPARE_WORDS, tone: "muted" }];
  const change: Line = [{ text: NO_CHANGE_WORDS, tone: "muted" }];
  return (
    <>
      <AnswerSection label="Better setup" line={compare}>
        {others.length === 0 ? (
          <p className={`m-0 text-sm ${textMutedOnCanvas}`}>
            {list.isPending
              ? "Reading the other experiments…"
              : "no other experiment in this window"}
          </p>
        ) : (
          <PickOne
            label="Compare with"
            onPick={(vs) => onChange({ change: "", vs })}
            options={others}
            placeholder="Compare with…"
          />
        )}
      </AnswerSection>
      <AnswerSection label="Rate change" line={change}>
        {hours.length === 0 ? (
          <p className={`m-0 text-sm ${textMutedOnCanvas}`}>
            no hour with agents at least an hour inside the window
          </p>
        ) : (
          <PickOne
            label="Change time"
            onPick={(at) => onChange({ change: at, vs: "" })}
            options={hours}
            placeholder="Pick a change hour…"
          />
        )}
      </AnswerSection>
    </>
  );
}

function Body({
  onChange,
  scope,
}: {
  readonly onChange: SetActivityScope;
  readonly scope: ActivityScope;
}): ReactNode {
  const read = useQuery(experimentQuery(scope));
  if (read.isPending) return <LoadingLine>{EXPERIMENT_LOADING}</LoadingLine>;
  if (read.isError) {
    return (
      <div className="flex flex-col gap-2">
        <QueryError
          error={read.error}
          message={`${EXPERIMENT_READ_FAILED} ${read.error.message}`}
          onRetry={() => read.refetch()}
          retrying={read.isFetching}
        />
        {scope.experiment.change === "" && scope.experiment.vs === "" ? null : (
          <span>
            <Button onClick={() => onChange({ change: "", vs: "" })} variant="link">
              {`See ${scope.experiment.id} alone`}
            </Button>
          </span>
        )}
      </div>
    );
  }
  const answer = read.data;
  const first = answer.sides[0];
  if (first === undefined) {
    return (
      <p className={`text-sm ${textSecondaryOnCanvas}`}>
        {`No issue you can read in ${scope.project} carries experiment:${scope.experiment.id} in this window.`}
      </p>
    );
  }
  const { change, id, vs } = scope.experiment;
  if (answer.comparison !== null && (change !== "" || vs !== "")) {
    const links =
      answer.comparison.form === "before_after"
        ? [{ label: `See ${id} alone`, onClick: () => onChange({ change: "" }) }]
        : [
            { label: `See ${id} alone`, onClick: () => onChange({ vs: "" }) },
            { label: `See ${vs} alone`, onClick: () => onChange({ exp: vs, vs: "" }) },
          ];
    return (
      <>
        <div className="mb-3 flex flex-col gap-1">
          {answer.sides.map((side) => (
            <div className="flex flex-wrap gap-x-2" key={side.id}>
              {answer.sides.length > 1 ? (
                <span className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>{side.id}</span>
              ) : null}
              <SummaryLine numbers={side.numbers} />
            </div>
          ))}
        </div>
        <ExperimentCard>
          <ExperimentSides answer={answer} comparison={answer.comparison} links={links} />
        </ExperimentCard>
      </>
    );
  }
  return (
    <>
      <div className="mb-3">
        <SummaryLine numbers={first.numbers} />
      </div>
      <ExperimentSingle
        answer={answer}
        compareLine={
          <CompareLines answer={answer} onChange={onChange} scope={scope} side={first} />
        }
        onPick={(at) => onChange({ change: at, vs: "" })}
        side={first}
      />
    </>
  );
}

export function ActivityExperimentPage(): ReactNode {
  const [scope, setScope] = useActivityScope();
  const answer = useQuery(experimentQuery(scope)).data;
  return (
    <ActivityShell>
      <ActivityHeader>
        <Head answer={answer} scope={scope} />
      </ActivityHeader>
      <WindowControl onChange={setScope} scope={scope} />
      <Body onChange={setScope} scope={scope} />
    </ActivityShell>
  );
}
