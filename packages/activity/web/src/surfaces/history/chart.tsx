import { type ReactNode, useMemo, useState } from "react";
import {
  type History,
  type HistoryMark,
  type HistoryRow,
  type HistorySpan,
  waitStates,
} from "../../../../shared/history";
import { daysOf, type Milestone, type Period, type PromisedDate, promiseWords } from "./causes";
import {
  axisTicks,
  dayLabel,
  doneByWords,
  lengthWords,
  markWord,
  presenceWords,
  sessionShort,
  shortened,
  stateMeaning,
  stateWord,
  timeLabel,
  visibleRows,
} from "./present";

type Presence = HistoryRow["presence"][number];

/** What the reader clicked: a span of a row's lane, a mark, a period, or a milestone. */
export type Picked =
  | { row: HistoryRow; span: HistorySpan }
  | { row: HistoryRow; mark: HistoryMark }
  | { row: HistoryRow; presence: Presence }
  | { period: Period }
  | { milestone: Milestone | null; promises: PromisedDate[] };

/** Whether any row has an agent session's writes or claims: else the page draws no lane for them. */
export const hasSessions = (history: History) =>
  [history.all, ...history.rows].some((row) => row.presence.length > 0 || row.claims.length > 0);

/** The words for a part of the agent sessions lane, with the sessions on it that claimed no issue. */
function presenceLabel(row: HistoryRow, part: Presence, readAt: string): string {
  const words = presenceWords(part.sessions.length, part.from, part.to, readAt);
  const unattributed = part.sessions.filter((id) => row.unattributed.includes(id)).length;
  return unattributed > 0 ? `${words}; ${unattributed} not attributed to an issue` : words;
}

const glyph: Record<HistoryMark["kind"], string> = {
  spec: "history-mark-version",
  plan: "history-mark-version",
  approved: "history-mark-approved",
  changes: "history-mark-changes",
  status: "history-mark-status",
  merged: "history-mark-merged",
  unmerged: "history-mark-unmerged",
  comment: "history-mark-comment",
};

function Bar({
  row,
  start,
  length,
  until,
  readAt,
  sessions,
  onPick,
}: {
  row: HistoryRow;
  start: number;
  length: number;
  /** Where the bars end: the issue's close, or now. */
  until: number;
  readAt: string;
  /** Whether to draw the agent sessions lane. */
  sessions: boolean;
  onPick: (picked: Picked) => void;
}) {
  // The agent sessions lane keeps to the axis like the other lanes: a part or a claim starts at
  // the axis start at the earliest and ends at the issue's close or now at the latest.
  const place = (fromIso: string, to: number) => {
    const from = Math.max(Date.parse(fromIso), start);
    const end = Math.min(to, until);
    if (end <= from) return null;
    return {
      left: `${((from - start) / length) * 100}%`,
      width: `${Math.max(0.15, ((end - from) / length) * 100)}%`,
    };
  };
  // A claim not released runs to now, and one past the row's last close stops at that close.
  const now = Date.parse(readAt);
  const lastLife = row.lives.at(-1);
  const rowEnd = lastLife?.to ? Date.parse(lastLife.to) : now;
  const left = (iso: string) => ((Date.parse(iso) - start) / length) * 100;
  const lane = (spans: HistorySpan[], which: "wait" | "work") =>
    spans.map((span) => {
      const from = left(span.from);
      const width = Math.max(0.15, left(span.to) - from);
      return (
        <button
          type="button"
          key={`${which}-${span.state}-${span.from}`}
          className={`history-span history-span-${which} history-state-${span.state}`}
          style={{ left: `${from}%`, width: `${width}%` }}
          title={`${stateWord(span.state)}: ${timeLabel(span.from)} to ${span.open ? "now" : timeLabel(span.to)}`}
          aria-label={`${row.key}: ${stateWord(span.state)}, ${lengthWords(Date.parse(span.to) - Date.parse(span.from))} from ${timeLabel(span.from)}`}
          onClick={() => onPick({ row, span })}
        />
      );
    });
  return (
    <div className={sessions ? "history-track history-track-sessions" : "history-track"}>
      {lane(row.spans, "wait")}
      {lane(row.work, "work")}
      {sessions &&
        row.claims.map((claim, index) => {
          const style = place(
            claim.from,
            Math.min(claim.to === null ? now : Date.parse(claim.to), rowEnd)
          );
          if (!style) return null;
          const words = `Claimed by agent session ${sessionShort(claim.session)}, ${timeLabel(claim.from)} to ${claim.to ? timeLabel(claim.to) : "now, not released"}`;
          return (
            <a
              key={`claim-${claim.session}-${claim.from}-${index}`}
              className="history-claim"
              href={claim.ref.href}
              target="_blank"
              rel="noreferrer"
              style={style}
              title={`${words}: ${claim.ref.label}`}
            >
              <span className="sr-only">{`${row.key}: ${words}`}</span>
            </a>
          );
        })}
      {sessions &&
        row.presence.map((part, index) => {
          const style = place(part.from, Date.parse(part.to));
          if (!style) return null;
          const words = presenceLabel(row, part, readAt);
          const unattributed = part.sessions.some((id) => row.unattributed.includes(id));
          return (
            <button
              type="button"
              key={`presence-${part.from}-${index}`}
              className={`history-span history-span-presence history-presence${unattributed ? " history-presence-unattributed" : ""}`}
              style={style}
              title={words}
              aria-label={`${row.key}: ${words}`}
              onClick={() => onPick({ row, presence: part })}
            />
          );
        })}
      {row.marks.map((mark, index) => (
        <button
          type="button"
          key={`${mark.kind}-${mark.at}-${index}`}
          className={`history-mark ${glyph[mark.kind]}`}
          style={{ left: `${left(mark.at)}%` }}
          title={`${markWord[mark.kind]}: ${mark.label}, ${timeLabel(mark.at)}`}
          aria-label={`${markWord[mark.kind]}: ${mark.label}, ${timeLabel(mark.at)}`}
          onClick={() => onPick({ row, mark })}
        />
      ))}
    </div>
  );
}

/** The milestone history on the same time axis: the periods past the first date, and each
 * milestone from its start to done, red after the first date promised for it, with its dates. */
function MilestoneRows({
  history,
  start,
  length,
  until,
  onPick,
}: {
  history: History;
  start: number;
  length: number;
  /** Where the bars end: the issue's close, or now. The axis may run on past it. */
  until: number;
  onPick: (picked: Picked) => void;
}) {
  const { causes, milestones } = history;
  if (!causes && !milestones) return null;
  const end = start + length;
  const left = (ms: number) => ((Math.min(Math.max(ms, start), end) - start) / length) * 100;
  const firstGiven = (promises: PromisedDate[]) =>
    [...promises].sort((a, b) => Date.parse(a.saidAt) - Date.parse(b.saidAt))[0] ?? null;
  const dates = (promises: PromisedDate[], milestone: Milestone | null) =>
    promises
      .filter((promise) => Date.parse(promise.promisedFor) <= end)
      .map((promise) => (
        <button
          type="button"
          key={`${promise.promisedFor}-${promise.saidAt}`}
          className={`history-promise history-promise-${promise.outcome}`}
          style={{ left: `${left(Date.parse(promise.promisedFor))}%` }}
          title={`Promised ${promiseWords(promise, history.readAt)}`}
          aria-label={`${milestone?.name ?? "The whole issue"}: promised ${promiseWords(promise, history.readAt)}`}
          onClick={() => onPick({ milestone, promises: [promise] })}
        />
      ));
  const bar = (from: number, to: number, due: number | null, label: string, pick: Picked) => {
    const a = left(from);
    const b = left(to);
    const late = due === null || due >= to ? null : left(Math.max(due, from));
    return (
      <>
        <button
          type="button"
          className="history-milestone"
          style={{ left: `${a}%`, width: `${Math.max(0.15, (late ?? b) - a)}%` }}
          title={label}
          aria-label={label}
          onClick={() => onPick(pick)}
        />
        {late !== null && (
          <button
            type="button"
            className="history-milestone history-milestone-late"
            style={{ left: `${late}%`, width: `${Math.max(0.15, b - late)}%` }}
            title={`${label}, after the first date promised for it`}
            aria-label={`${label}, after the first date promised for it`}
            onClick={() => onPick(pick)}
          />
        )}
      </>
    );
  };
  const asOf = milestones?.asOf ?? causes?.asOf;
  const wholeFirst = milestones ? firstGiven(milestones.whole) : null;
  const wholeDue = causes
    ? Date.parse(causes.firstDue)
    : wholeFirst
      ? Date.parse(wholeFirst.promisedFor)
      : null;
  return (
    <>
      <div className="history-row history-group">
        <div className="history-label">
          <strong>Milestones</strong>
        </div>
        <div className="history-track history-group-note">
          From the milestone history, read {asOf ? timeLabel(asOf) : "at an unknown time"}
        </div>
      </div>
      {causes && (
        <div className="history-row">
          <div className="history-label">Time past the first date</div>
          <div className="history-track">
            {causes.periods.map((period) => {
              const from = left(Date.parse(period.from));
              return (
                <button
                  type="button"
                  key={`${period.cause}-${period.from}`}
                  className="history-period"
                  style={{
                    left: `${from}%`,
                    width: `${Math.max(0.15, left(Date.parse(period.to)) - from)}%`,
                  }}
                  title={`${period.title}: ${daysOf(period.hours)} days`}
                  aria-label={`${period.title}: ${daysOf(period.hours)} days from ${timeLabel(period.from)}`}
                  onClick={() => onPick({ period })}
                >
                  <span>{period.title}</span>
                </button>
              );
            })}
          </div>
        </div>
      )}
      {milestones && milestones.whole.length > 0 && (
        <div className="history-row">
          <div className="history-label">The whole issue</div>
          <div className="history-track">
            {bar(start, until, wholeDue, "The whole issue", {
              milestone: null,
              promises: milestones.whole,
            })}
            {dates(milestones.whole, null)}
          </div>
        </div>
      )}
      {milestones?.items.map((item) => {
        const first = firstGiven(item.promises);
        const label = `${item.name}: ${item.doneAt ? `done ${timeLabel(item.doneAt)}` : "not done"}`;
        return (
          <div className="history-row" key={item.id}>
            <div className="history-label">
              <span className="history-title" title={item.name}>
                {item.name}
              </span>
            </div>
            <div className="history-track">
              {item.startedAt === null ? (
                <span className="history-quiet">start not recorded</span>
              ) : (
                bar(
                  Date.parse(item.startedAt),
                  item.doneAt ? Date.parse(item.doneAt) : until,
                  first ? Date.parse(first.promisedFor) : null,
                  label,
                  { milestone: item, promises: item.promises }
                )
              )}
              {dates(item.promises, item)}
            </div>
          </div>
        );
      })}
    </>
  );
}

export function HistoryChart({
  history,
  onPick,
}: {
  history: History;
  onPick: (picked: Picked) => void;
}) {
  const start = Date.parse(history.issue.createdAt);
  // The bars run to the issue's close, or to now; for an open issue the axis runs on to the
  // latest date promised for it, so a date still to come shows where it falls.
  const until = history.issue.closedAt
    ? Date.parse(history.issue.closedAt)
    : Date.parse(history.readAt);
  const promised =
    history.issue.closedAt || !history.milestones
      ? []
      : [
          ...history.milestones.whole,
          ...history.milestones.items.flatMap((item) => item.promises),
        ].map((promise) => Date.parse(promise.promisedFor));
  const end = Math.max(until, ...promised);
  const length = Math.max(1, end - start);
  const [open, setOpen] = useState<Set<string>>(() => new Set([history.issue.key]));
  const rows = useMemo(() => visibleRows(history.rows, open), [history.rows, open]);
  const parents = useMemo(
    () => new Set(history.rows.map((row) => row.parent).filter(Boolean) as string[]),
    [history.rows]
  );
  const childCount = useMemo(() => {
    const counts = new Map<string, number>();
    for (const row of history.rows)
      if (row.parent) counts.set(row.parent, (counts.get(row.parent) ?? 0) + 1);
    return counts;
  }, [history.rows]);
  const ticks = axisTicks(start, end, 10);
  const nowLeft = ((Date.parse(history.readAt) - start) / length) * 100;
  const lanes = {
    start,
    length,
    until,
    readAt: history.readAt,
    sessions: hasSessions(history),
    onPick,
  };
  const label = (row: HistoryRow, extra?: ReactNode) => (
    <div className="history-label" style={{ paddingLeft: `${row.depth * 14}px` }}>
      {extra}
      <a href={row.href} target="_blank" rel="noreferrer" className="history-key">
        {row.key}
      </a>{" "}
      <span className="history-title" title={row.title}>
        {row.title}
      </span>
    </div>
  );
  return (
    <figure className="history-chart" aria-label="What each issue waited on over time">
      <div className="history-grid">
        <div className="history-row history-axis">
          <div className="history-label" />
          <div className="history-track">
            {ticks.map((tick) => (
              <span
                key={tick}
                className="history-tick"
                style={{ left: `${((tick - start) / length) * 100}%` }}
              >
                {dayLabel(tick)}
              </span>
            ))}
          </div>
        </div>
        <MilestoneRows
          history={history}
          start={start}
          length={length}
          until={until}
          onPick={onPick}
        />
        <div className="history-row history-all">
          <div className="history-label">
            <strong>All of {history.issue.key}</strong>
          </div>
          <Bar row={history.all} {...lanes} />
        </div>
        {rows.map((row) => (
          <div className="history-row" key={row.key}>
            {label(
              row,
              parents.has(row.key) ? (
                <button
                  type="button"
                  className="history-toggle"
                  aria-expanded={open.has(row.key)}
                  aria-label={`${open.has(row.key) ? "Hide" : "Show"} the ${childCount.get(row.key)} issues under ${row.key}`}
                  onClick={() =>
                    setOpen((now) => {
                      const next = new Set(now);
                      if (next.has(row.key)) next.delete(row.key);
                      else next.add(row.key);
                      return next;
                    })
                  }
                >
                  <svg
                    viewBox="0 0 10 10"
                    width="10"
                    height="10"
                    aria-hidden="true"
                    className={open.has(row.key) ? "history-toggle-open" : undefined}
                  >
                    <path d="M3 1.5 L7.5 5 L3 8.5 Z" fill="currentColor" />
                  </svg>
                </button>
              ) : (
                <span className="history-toggle-space" />
              )
            )}
            <Bar row={row} {...lanes} />
          </div>
        ))}
        {history.issue.closedAt === null && (
          // The track ends `--history-track-end` short of the row; the now line follows it.
          <div
            className="history-now"
            style={{
              left: `calc(var(--history-label) + (100% - var(--history-label) - var(--history-track-end)) * ${nowLeft / 100})`,
            }}
          />
        )}
      </div>
    </figure>
  );
}

/**
 * The colours. The upper lane shows one wait at a time, so a total per wait would hide the waits
 * under it: the legend gives no total for them. The work lane adds up, so it gives its totals.
 */
export function Legend({ history }: { history: History }) {
  // Every row's waits: the whole tree's row shows one at a time, so some show only on a row.
  const shown = new Set(
    [history.all, ...history.rows].flatMap((row) => row.spans.map((span) => span.state))
  );
  const sessions = hasSessions(history);
  const totals = new Map<string, number>();
  for (const span of history.all.work)
    totals.set(
      span.state,
      (totals.get(span.state) ?? 0) + Date.parse(span.to) - Date.parse(span.from)
    );
  return (
    <ul
      className="history-legend"
      aria-label="What the colours mean, with the time of work recorded and nothing recorded for the whole issue"
    >
      <li className="history-quiet">Upper lane, the first of these that held at each moment:</li>
      {waitStates
        .filter((state) => shown.has(state))
        .map((state) => (
          <li key={state} title={stateMeaning(state, history.workHours)}>
            <span className={`history-swatch history-state-${state}`} />
            {stateWord(state)}
          </li>
        ))}
      <li className="history-quiet">{sessions ? "Middle lane:" : "Lower lane:"}</li>
      {(["work", "idle"] as const)
        .filter((state) => (totals.get(state) ?? 0) > 0)
        .map((state) => (
          <li key={state} title={stateMeaning(state, history.workHours)}>
            <span className={`history-swatch history-state-${state}`} />
            {stateWord(state)}{" "}
            <span className="history-quiet">{lengthWords(totals.get(state) ?? 0)}</span>
          </li>
        ))}
      {sessions && (
        <>
          <li className="history-quiet">
            Lower lane, agent sessions: <span className="history-swatch history-presence" />{" "}
            sessions wrote{" "}
            {history.rows.some((row) => row.unattributed.length > 0) && (
              <>
                <span className="history-swatch history-presence history-presence-unattributed" />{" "}
                with sessions not attributed to an issue{" "}
              </>
            )}
            <span className="history-swatch history-claim-key" /> a session held the issue
          </li>
          <li className="history-quiet history-presence-rule">
            An agent session's writes show on the row of the first issue it claimed, all of them;
            its claims show on the row of each issue it held. Sessions that claimed none of these
            issues show on {history.issue.key} as not attributed.
          </li>
        </>
      )}
      <li className="history-quiet">
        Marks: <span className="history-mark-key history-mark-version" /> spec or plan version{" "}
        <span className="history-mark-key history-mark-approved" /> approved{" "}
        <span className="history-mark-key history-mark-changes" /> changes asked{" "}
        <span className="history-mark-key history-mark-status" /> status changed{" "}
        <span className="history-mark-key history-mark-merged" /> merged{" "}
        <span className="history-mark-key history-mark-unmerged" /> closed without merge{" "}
        <span className="history-mark-key history-mark-comment" /> comment by a person
      </li>
      {(history.causes || history.milestones) && (
        <li className="history-quiet">
          Milestones: <span className="history-swatch history-milestone-key" /> under way{" "}
          <span className="history-swatch history-milestone-key history-milestone-late" /> after the
          first date promised for it. Promised dates:{" "}
          <span className="history-promise-key history-promise-met" /> kept{" "}
          <span className="history-promise-key history-promise-late" /> passed, not kept{" "}
          <span className="history-promise-key history-promise-dropped" /> dropped{" "}
          <span className="history-promise-key history-promise-plain" /> not due yet or not known
        </li>
      )}
    </ul>
  );
}

function Links({ refs }: { refs: { label: string; href: string }[] }) {
  return refs.map((ref, index) => (
    <span key={`${ref.href}-${index}`}>
      {index > 0 ? " · " : ""}
      <a href={ref.href} target="_blank" rel="noreferrer">
        {ref.label}
      </a>
    </span>
  ));
}

export function Detail({ picked, history }: { picked: Picked | null; history: History }) {
  if (!picked)
    return <p className="history-quiet">Click a part of a bar or a mark to see its records.</p>;
  if ("period" in picked) {
    const { period } = picked;
    return (
      <div className="history-detail" aria-live="polite">
        <p>
          <strong>{period.title}</strong>: {daysOf(period.hours)} days, {timeLabel(period.from)} to{" "}
          {timeLabel(period.to)}.
        </p>
        <p>{period.text}</p>
        <p className="history-quiet">
          The main work of this time; other work and waits ran beside it.{" "}
          <Links refs={period.refs} />
        </p>
      </div>
    );
  }
  if ("promises" in picked) {
    const { milestone, promises } = picked;
    return (
      <div className="history-detail" aria-live="polite">
        <p>
          <strong>{milestone ? milestone.name : `The whole of ${history.issue.key}`}</strong>
          {milestone &&
            `: ${milestone.startedAt ? `started ${timeLabel(milestone.startedAt)}` : "start not recorded"}, ${milestone.doneAt ? `done ${timeLabel(milestone.doneAt)}${milestone.ref ? ` (marked done by ${doneByWords(milestone.ref.href)})` : ""}` : "not done"}.`}{" "}
          {milestone?.ref && <Links refs={[milestone.ref]} />}
        </p>
        {promises.length === 0 ? (
          <p className="history-quiet">No date was promised for it.</p>
        ) : (
          <ul>
            {promises.map((promise) => (
              <li key={`${promise.saidAt}-${promise.promisedFor}`}>
                Said {timeLabel(promise.saidAt)}, {promiseWords(promise, history.readAt)}: “
                <span title={promise.quote}>{shortened(promise.quote)}</span>”{" "}
                <Links refs={[promise.ref]} />
              </li>
            ))}
          </ul>
        )}
      </div>
    );
  }
  if ("presence" in picked) return <PresenceDetail {...picked} history={history} />;
  if ("mark" in picked) {
    const { mark, row } = picked;
    return (
      <div className="history-detail" aria-live="polite">
        <p>
          <strong>{markWord[mark.kind]}</strong> on {row.key}, {timeLabel(mark.at)}
        </p>
        <p>
          {mark.label}:{" "}
          <a href={mark.ref.href} target="_blank" rel="noreferrer">
            {mark.ref.label}
          </a>
        </p>
      </div>
    );
  }
  const { span, row } = picked;
  const from = Date.parse(span.from);
  const to = Date.parse(span.to);
  const now = Date.parse(history.readAt);
  const isWait = waitStates.some((state) => state === span.state);
  // The lane shows one wait at a time; the detail lists every wait of the time it covers, of
  // this issue or, on the whole tree's row, of every issue, in the lane's order.
  const waits = isWait
    ? (row.key === history.all.key ? history.rows : [row])
        .flatMap((item) => item.waits.map((wait) => ({ ...wait, key: item.key })))
        .filter(
          (wait) =>
            Date.parse(wait.from) < to && (wait.to === null ? now : Date.parse(wait.to)) > from
        )
        .sort(
          (a, b) =>
            waitStates.indexOf(a.state) - waitStates.indexOf(b.state) ||
            Date.parse(a.from) - Date.parse(b.from)
        )
    : [];
  return (
    <div className="history-detail" aria-live="polite">
      <p>
        <span className={`history-swatch history-state-${span.state}`} />{" "}
        <strong>{stateWord(span.state)}</strong>,{" "}
        {row.key === history.all.key ? `all of ${history.issue.key}` : row.key}:{" "}
        {timeLabel(span.from)} to {span.open ? "now" : timeLabel(span.to)} ({lengthWords(to - from)}
        )
      </p>
      <p className="history-quiet">{stateMeaning(span.state, history.workHours)}</p>
      {isWait && (
        <>
          <p className="history-quiet">
            {waits.length} {waits.length === 1 ? "wait" : "waits"} in this time, in the order of the
            lane; the lane shows only the first that held at each moment:
          </p>
          <ul className="history-detail-waits" aria-label="Every wait in this time">
            {waits.map((wait) => (
              <li key={`${wait.state}-${wait.ref.href}-${wait.from}`}>
                <span className={`history-swatch history-state-${wait.state}`} />{" "}
                {stateWord(wait.state)}: {wait.what}
                {wait.who ? `, to ${wait.who}` : ""}:{" "}
                <span title={wait.subject}>{shortened(wait.subject)}</span>
                {row.key === history.all.key && !wait.subject.includes(wait.key)
                  ? ` (${wait.key})`
                  : ""}
                , {timeLabel(wait.from)} to {wait.to ? timeLabel(wait.to) : "now"}.{" "}
                {wait.ended && <span>Ended: {wait.ended}. </span>}
                {wait.reason && <span>{wait.reason} </span>}
                <a href={wait.ref.href} target="_blank" rel="noreferrer">
                  {wait.ref.label}
                </a>
              </li>
            ))}
          </ul>
        </>
      )}
      {!isWait && span.causes.length > 0 && (
        <ul>
          {span.causes.slice(0, 20).map((cause, index) => (
            <li key={`${index}-${cause.what}-${cause.ref.href}-${cause.from}`}>
              {cause.what}: <span title={cause.subject}>{shortened(cause.subject)}</span>,{" "}
              {timeLabel(cause.from)} to {cause.to ? timeLabel(cause.to) : "now"}.{" "}
              <a href={cause.ref.href} target="_blank" rel="noreferrer">
                {cause.ref.label}
              </a>
            </li>
          ))}
          {span.causes.length > 20 && <li>and {span.causes.length - 20} more</li>}
        </ul>
      )}
    </div>
  );
}

/**
 * A part of the agent sessions lane: the sessions that wrote in it, and the claims that held in
 * its time, of this issue or by one of these sessions on any issue, with links.
 */
function PresenceDetail({
  row,
  presence,
  history,
}: {
  row: HistoryRow;
  presence: Presence;
  history: History;
}) {
  const from = Date.parse(presence.from);
  const to = Date.parse(presence.to);
  const now = Date.parse(history.readAt);
  const sessions = new Set(presence.sessions);
  const claims = history.rows
    .flatMap((item) =>
      item.claims
        .filter((claim) => item.key === row.key || sessions.has(claim.session))
        .map((claim) => ({ ...claim, key: item.key }))
    )
    .filter(
      (claim) =>
        Date.parse(claim.from) < to && (claim.to === null ? now : Date.parse(claim.to)) > from
    )
    .sort((a, b) => Date.parse(a.from) - Date.parse(b.from));
  return (
    <div className="history-detail" aria-live="polite">
      <p>
        <span className="history-swatch history-presence" />{" "}
        <strong>{row.key === history.all.key ? `All of ${history.issue.key}` : row.key}</strong>:{" "}
        {presenceLabel(row, presence, history.readAt)} ({lengthWords(to - from)})
      </p>
      <p className="history-quiet">
        Each event by a session counts for the {history.workHours} hours after it. An agent session
        shows on the row of the first issue it claimed, with all its writes.
      </p>
      <p className="history-quiet">The sessions that wrote:</p>
      <ul aria-label="Agent sessions in this time">
        {presence.sessions.map((id) => (
          <li key={id}>
            <code title={id}>{sessionShort(id)}</code>
            {row.unattributed.includes(id) ? ": not attributed to an issue" : ""}
          </li>
        ))}
      </ul>
      {claims.length === 0 ? (
        <p className="history-quiet">No claim held in this time.</p>
      ) : (
        <>
          <p className="history-quiet">The claims that held in this time:</p>
          <ul aria-label="Claims that held in this time">
            {claims.map((claim, index) => (
              <li key={`${claim.key}-${claim.session}-${claim.from}-${index}`}>
                <code title={claim.session}>{sessionShort(claim.session)}</code> held {claim.key},{" "}
                {timeLabel(claim.from)} to {claim.to ? timeLabel(claim.to) : "now"}.{" "}
                <a href={claim.ref.href} target="_blank" rel="noreferrer">
                  {claim.ref.label}
                </a>
              </li>
            ))}
          </ul>
        </>
      )}
    </div>
  );
}
