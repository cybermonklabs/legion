import { ageText } from "@legion/contracts/elapsed-text";
import { useQuery } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useId, useState } from "react";

import { legionReadViewQuery } from "../../api/queries";
import type { LegionReadResponse } from "../../api/types";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderStrong,
  secondaryButtonCompact,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import type { DeliveryFreshness } from "../delivery/lib/freshness";
import { type CompareChoice, lastUtcDate, utcDate } from "../delivery/lib/window";
import { FreshnessLine, SourceFreshness, useNowEachSecond } from "../delivery/SourceFreshness";
import {
  CustomRangeFields,
  fieldClass,
  useCustomRange,
  WindowControl,
} from "../delivery/WindowControl";
import type { EvalRange } from "./chart-model";
import type { EvalsUrlState } from "./evals-url";

/** A range of whole UTC days in words: its first and last day, and how many it holds. */
function rangeWords(range: EvalRange): string {
  const days = range.days === 1 ? "1 day" : `${range.days} days`;
  return `${utcDate(range.from)} to ${lastUtcDate(range.to)} (UTC), ${days}`;
}

/** The compare range: by default the days before the window, as many as it holds; nothing; or a
 *  custom range of whole UTC days, applied once both dates are set and it spans at most 84 days,
 *  the longest range Dispatch reads, as the window's own custom range is. */
function CompareControl({
  value,
  onChange,
}: {
  value: CompareChoice;
  onChange: (next: CompareChoice) => void;
}): ReactNode {
  const id = useId();
  const [custom, setCustom] = useState(value.kind === "custom");
  const range = useCustomRange(value.kind === "custom" ? value : null, (dates) =>
    onChange({ kind: "custom", ...dates })
  );

  return (
    <div className={`flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
      <label htmlFor={`${id}-compare`}>Compare with</label>
      <select
        className={fieldClass}
        id={`${id}-compare`}
        onChange={(event) => {
          const next = event.target.value;
          if (next === "custom") {
            setCustom(true);
            return;
          }
          setCustom(false);
          range.clearRefused();
          onChange(next === "off" ? { kind: "off" } : { kind: "previous" });
        }}
        value={custom ? "custom" : value.kind}
      >
        <option value="previous">The days before the window</option>
        <option value="off">Nothing</option>
        <option value="custom">Custom range…</option>
      </select>
      {custom ? (
        <CustomRangeFields entry={range} id={id} labels={["Compare from", "Compare to"]} />
      ) : null}
    </div>
  );
}

/** The repositories every number folds in place of the project's own, each named `owner/name`
 *  and each removable; none, the project's own rows (INFRA-2916 D2). */
function RepositoryFilter({
  repos,
  onChange,
}: {
  repos: readonly string[];
  onChange: (next: readonly string[]) => void;
}): ReactNode {
  const id = useId();
  const [draft, setDraft] = useState("");
  const add = (event: FormEvent) => {
    event.preventDefault();
    const name = draft.trim();
    if (name === "") return;
    setDraft("");
    if (!repos.includes(name)) onChange([...repos, name]);
  };
  // The row and its form wrap, and each box down to the field may shrink (`min-w-0`): at 360 px
  // "Repository", its field and Add stand wider than the column, and a flex item's automatic
  // minimum is its content's width, so a form that keeps them on one line widened the page.
  // A name with no space to break at breaks anywhere rather than widening its chip.
  return (
    <div className={`flex min-w-0 flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
      <form className="flex min-w-0 flex-wrap items-center gap-2" onSubmit={add}>
        <label htmlFor={`${id}-repo`}>Repository</label>
        <input
          className={`${fieldClass} min-w-0`}
          id={`${id}-repo`}
          onChange={(event) => setDraft(event.target.value)}
          placeholder="owner/name"
          type="text"
          value={draft}
        />
        <button className={secondaryButtonCompact} type="submit">
          Add
        </button>
      </form>
      {repos.length === 0 ? null : (
        <ul aria-label="Repositories" className="flex flex-wrap items-center gap-1">
          {repos.map((name) => (
            <li
              className={`flex min-w-0 items-center gap-1 rounded border px-2 ${borderStrong}`}
              key={name}
            >
              <span className={`min-w-0 [overflow-wrap:anywhere] ${textPrimaryOnCanvas}`}>
                {name}
              </span>
              <button
                aria-label={`Remove ${name}`}
                className="px-1"
                onClick={() => onChange(repos.filter((kept) => kept !== name))}
                type="button"
              >
                ×
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

/** The line on the project's Legion daemon, in the words of the sources' freshness
 *  (`sourceFreshness`): "Daemon read <age>" after a good read; red, "Daemon read failed <age>:
 *  <error>" after a failed one, which a batch of state events applied while the daemon owes a
 *  whole read does not clear (Dispatch answers that read's ok and error until a whole read
 *  succeeds); and red, "Daemon never read" where Dispatch has recorded no read of it. `detail` is
 *  the hover, which names the read's time in full. */
function daemonReadRow(
  read: LegionReadResponse,
  nowMs: number
): { red: boolean; text: string; detail: string } {
  if (read.read_at === null) {
    return {
      detail: "Legion daemon: no read recorded yet",
      red: true,
      text: "Daemon never read",
    };
  }
  const age = ageText(nowMs - Date.parse(read.read_at), "seconds");
  const at = `Legion daemon: last read at ${read.read_at}`;
  if (!read.ok) {
    const failure = read.error ?? "no reason recorded";
    return {
      detail: `${at}; failed: ${failure}`,
      red: true,
      text: `Daemon read failed ${age}: ${failure}`,
    };
  }
  return { detail: at, red: false, text: `Daemon read ${age}` };
}

/** The newest read of `project`'s Legion daemon (dispatch://INFRA-2918/artifact/plan-md, D23), from
 *  its live view, beside the sources' freshness and in its colours: the read's time in full is in
 *  the line's `title` and in `data-read-at` (ISO 8601, as Dispatch sent it), so a check reads the
 *  time and not the age. Nothing until the view's snapshot lands, and nothing where Dispatch
 *  refuses it (a project that names no daemon). Ticks every second on its own, as
 *  `SourceFreshness` does, so the age moves without re-rendering the header. */
function DaemonRead({ project }: { project: string }): ReactNode {
  const { data: read } = useQuery(legionReadViewQuery(project));
  const now = useNowEachSecond();
  if (read === undefined) return null;
  const row = daemonReadRow(read, now);
  return (
    <FreshnessLine
      detail={row.detail}
      names={{
        "data-daemon-read": "",
        "data-read-at": read.read_at ?? undefined,
        "data-red": row.red,
      }}
      red={row.red}
      small
      text={row.text}
    />
  );
}

/**
 * The tab's one header (dispatch://INFRA-2918/spec R2, R3; plan D2): the window, the compare
 * range, the repositories and the freshness line, each of the first three in the URL. Once an
 * answer has landed it names the days Dispatch counts, from the answer's own `window` and
 * `compare`, which are whole UTC days, so the days a reader sees are the days every number counts.
 * The freshness line gives the sources' freshness only where Dispatch sent one (the delivery evals
 * answer's `delivery_freshness`), and, beside it, the newest read of the project's Legion daemon
 * where the project names one (`daemon`, plan D23); a tab with neither draws no line.
 */
export function EvalsHeader({
  state,
  onChange,
  window,
  compare,
  freshness,
  daemon,
}: {
  state: EvalsUrlState;
  onChange: (next: EvalsUrlState) => void;
  /** The window of the first answer the tab's views gave; absent until one lands. */
  window?: EvalRange;
  /** That answer's compare range: null where it has none. */
  compare?: EvalRange | null;
  /** The project's delivery freshness and when it was read, absent where Dispatch sent none. */
  freshness?: { freshness: DeliveryFreshness; readAtMs: number };
  /** The project whose Legion daemon's newest read the line gives, absent for a project that
   *  names no daemon. */
  daemon?: string;
}): ReactNode {
  return (
    <fieldset className="m-0 flex min-w-0 flex-col gap-2 border-0 p-0">
      <legend className="sr-only">Window and filters</legend>
      <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
        {/* No key: the control starts its draft again from a new window itself, and a key would
            remount its Window list under the reader who picked a window (`WindowControl`). */}
        <WindowControl
          // A brush is a span of the window it was drawn on, so a new window clears it.
          onChange={(next) => onChange({ ...state, window: next, brush: null })}
          size="compact"
          value={state.window}
        />
        <CompareControl
          key={
            state.compare.kind === "custom"
              ? `${state.compare.from}|${state.compare.to}`
              : state.compare.kind
          }
          onChange={(next) => onChange({ ...state, compare: next })}
          value={state.compare}
        />
        <RepositoryFilter onChange={(repos) => onChange({ ...state, repos })} repos={state.repos} />
      </div>
      {window === undefined ? null : (
        <p className={`text-xs ${textMutedOnCanvas}`} data-testid="evals-days">
          {`Window ${rangeWords(window)}`}
          {compare === undefined
            ? null
            : compare === null
              ? "; compared with nothing"
              : `; compared with ${rangeWords(compare)}`}
        </p>
      )}
      {freshness === undefined && daemon === undefined ? null : (
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
          {freshness === undefined ? null : (
            <SourceFreshness freshness={freshness.freshness} readAtMs={freshness.readAtMs} />
          )}
          {daemon === undefined ? null : <DaemonRead project={daemon} />}
        </div>
      )}
    </fieldset>
  );
}
