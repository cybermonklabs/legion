import type { History } from "../../../../shared/history";
import { dayLabel, timeLabel } from "./present";

export type Period = NonNullable<History["causes"]>["periods"][number];
export type Milestone = NonNullable<History["milestones"]>["items"][number];
export type PromisedDate = NonNullable<History["milestones"]>["whole"][number];

/** Hours as days to one decimal: 501.5 reads "20.9". */
export function daysOf(hours: number): string {
  const value = Math.round((hours / 24) * 10) / 10;
  return value % 1 === 0 ? String(value) : value.toFixed(1);
}

/** Why the issue is late, from the milestone history: its lead, the causes, the first date. */
export function Causes({ history }: { history: History }) {
  const causes = history.causes;
  if (!causes) {
    const unread = history.unknowns.find((item) => item.what.startsWith("Why it is late"));
    return (
      <p className="history-quiet">
        Why it is late: the milestone history was not read. {unread?.reason}
      </p>
    );
  }
  return (
    <section className="history-causes" aria-label="Why it is late">
      <p className="history-lead">{causes.lead}</p>
      <p className="history-cause-sentence">{causes.sentence}</p>
      <ol className="history-periods">
        {causes.periods.map((period) => (
          <li key={`${period.cause}-${period.from}`}>
            <strong>
              {daysOf(period.hours)} days, {dayLabel(Date.parse(period.from))} to{" "}
              {dayLabel(Date.parse(period.to))}:
            </strong>{" "}
            {period.title}.{" "}
            <details>
              <summary>What happened</summary>
              <p>{period.text}</p>
            </details>
            {period.refs.map((ref, index) => (
              <span key={ref.href}>
                {index > 0 ? " · " : ""}
                <a href={ref.href} target="_blank" rel="noreferrer">
                  {ref.label}
                </a>
              </span>
            ))}
          </li>
        ))}
      </ol>
      <p className="history-quiet">
        First date for the whole issue: {timeLabel(causes.firstDue)} (
        <a href={causes.firstDueRef.href} target="_blank" rel="noreferrer">
          the record
        </a>
        ). {causes.firstDueBasis} From the milestone history, read {timeLabel(causes.asOf)} (
        <a href={causes.source.href} target="_blank" rel="noreferrer">
          {causes.source.label}
        </a>
        ). Each period names the main work of its time; other work and waits ran beside it.
      </p>
    </section>
  );
}

/**
 * Where a promise ended: kept, late, dropped, or not known yet. A date the milestone history
 * calls open that has passed by `readAt` (the page's read) is not "not due yet".
 */
export function promiseWords(promise: PromisedDate, readAt: string): string {
  const due = timeLabel(promise.promisedFor);
  switch (promise.outcome) {
    case "met":
      return `for ${due}, kept${promise.metAt ? ` (${timeLabel(promise.metAt)})` : ""}`;
    case "late":
      return `for ${due}, late${promise.lateHours !== null ? ` by ${daysOf(promise.lateHours)} days` : ""}${promise.metAt ? ` (done ${timeLabel(promise.metAt)})` : ""}`;
    case "dropped":
      return `for ${due}, dropped`;
    case "open":
      return Date.parse(promise.promisedFor) <= Date.parse(readAt)
        ? `for ${due}, passed; not known whether it was kept`
        : `for ${due}, not due yet`;
    default:
      return `for ${due}, not known`;
  }
}
