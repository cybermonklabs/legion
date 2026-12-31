import type { History } from "../../../../shared/history";
import { dayLabel, timeLabel, unreadPullWords } from "./present";

const width = 320;
const height = 120;
const pad = { left: 30, right: 8, top: 8, bottom: 20 };

type Line = { className: string; points: { at: number; value: number }[] };

/** A small chart of counts that step up over time, on the issue's time axis. */
function StepChart({
  label,
  lines,
  start,
  end,
  dots = [],
  rule,
}: {
  label: string;
  lines: Line[];
  start: number;
  end: number;
  dots?: { at: number; value: number; className: string; title: string }[];
  rule?: { at: number; title: string };
}) {
  const max = Math.max(
    1,
    ...lines.flatMap((line) => line.points.map((point) => point.value)),
    ...dots.map((dot) => dot.value)
  );
  const x = (at: number) =>
    pad.left + ((at - start) / Math.max(1, end - start)) * (width - pad.left - pad.right);
  const y = (value: number) =>
    height - pad.bottom - (value / max) * (height - pad.top - pad.bottom);
  const path = (points: Line["points"]) => {
    let d = `M ${x(start)} ${y(0)}`;
    let last = 0;
    for (const point of points) {
      d += ` H ${x(point.at)} V ${y(point.value)}`;
      last = point.value;
    }
    return `${d} H ${x(end)} V ${y(last)}`;
  };
  return (
    <svg viewBox={`0 0 ${width} ${height}`} className="history-small" role="img" aria-label={label}>
      <line
        x1={pad.left}
        x2={width - pad.right}
        y1={y(0)}
        y2={y(0)}
        className="history-small-axis"
      />
      <text x={pad.left - 4} y={y(max) + 4} textAnchor="end" className="history-small-text">
        {max}
      </text>
      <text x={pad.left - 4} y={y(0) + 4} textAnchor="end" className="history-small-text">
        0
      </text>
      <text x={pad.left} y={height - 4} className="history-small-text">
        {dayLabel(start)}
      </text>
      <text x={width - pad.right} y={height - 4} textAnchor="end" className="history-small-text">
        {dayLabel(end)}
      </text>
      {rule && (
        <line x1={x(rule.at)} x2={x(rule.at)} y1={pad.top} y2={y(0)} className="history-small-rule">
          <title>{rule.title}</title>
        </line>
      )}
      {lines.map((line) => (
        <path key={line.className} d={path(line.points)} className={line.className} fill="none" />
      ))}
      {dots.map((dot) => (
        <circle
          key={`${dot.at}-${dot.value}`}
          cx={x(dot.at)}
          cy={y(dot.value)}
          r={2.5}
          className={dot.className}
        >
          <title>{dot.title}</title>
        </circle>
      ))}
    </svg>
  );
}

export function Scope({ history }: { history: History }) {
  const start = Date.parse(history.issue.createdAt);
  const end = history.issue.closedAt
    ? Date.parse(history.issue.closedAt)
    : Date.parse(history.readAt);
  const { issues, spec, firstApproval, unmerged } = history.scope;
  // A linked pull request GitHub did not return is not known to be merged or not: never a 0.
  const factValue = (id: string) => history.facts.find((fact) => fact.id === id)?.value ?? 0;
  const unread = factValue("pullsUnread");
  const read = factValue("pulls") - unread;
  const lastIssues = issues.at(-1);
  const after = spec.filter((version) => version.afterApproval).length;
  const approvedAt = firstApproval ? Date.parse(firstApproval) : null;
  return (
    <section className="history-scope" aria-label="Scope and rework">
      {issues.length > 0 && (
        <figure>
          <figcaption>
            Issues under it: <strong>{lastIssues?.added ?? 0}</strong> added,{" "}
            <strong>{lastIssues?.done ?? 0}</strong> done
          </figcaption>
          <StepChart
            label={`Issues added and done over time: ${lastIssues?.added ?? 0} added, ${lastIssues?.done ?? 0} done`}
            start={start}
            end={end}
            lines={[
              {
                className: "history-line-added",
                points: issues.map((point) => ({ at: Date.parse(point.at), value: point.added })),
              },
              {
                className: "history-line-done",
                points: issues.map((point) => ({ at: Date.parse(point.at), value: point.done })),
              },
            ]}
            rule={
              approvedAt
                ? { at: approvedAt, title: `First spec approval, ${timeLabel(approvedAt)}` }
                : undefined
            }
          />
          <p className="history-quiet">
            <span className="history-key-added" /> added <span className="history-key-done" /> done
            {approvedAt && (
              <>
                {" "}
                <span className="history-key-rule" /> first spec approval
              </>
            )}
          </p>
        </figure>
      )}
      {spec.length > 0 && (
        <figure>
          <figcaption>
            Spec versions: <strong>{spec.length}</strong>
            {approvedAt ? (
              <>
                , <strong>{after}</strong> after the first approval
              </>
            ) : (
              ", never approved"
            )}
          </figcaption>
          <StepChart
            label={`Spec versions over time: ${spec.length}, ${after} after the first approval`}
            start={start}
            end={end}
            lines={[]}
            dots={spec.map((version, index) => ({
              at: Date.parse(version.at),
              value: index + 1,
              className: version.afterApproval ? "history-dot-after" : "history-dot-before",
              title: `Version ${version.number}, ${timeLabel(version.at)}`,
            }))}
            rule={
              approvedAt
                ? { at: approvedAt, title: `First spec approval, ${timeLabel(approvedAt)}` }
                : undefined
            }
          />
          <p className="history-quiet">
            <span className="history-key-before" /> before the first approval{" "}
            <span className="history-key-after" /> after
          </p>
        </figure>
      )}
      <figure>
        <figcaption>
          Pull requests closed without merge: <strong>{unmerged.length}</strong>
          {unread > 0 && ` of the ${read} read; ${unread} not read (${unreadPullWords(history)})`}
        </figcaption>
        <StepChart
          label={`Pull requests closed without merge over time: ${unmerged.length}${unread > 0 ? ` of the ${read} read; ${unread} not read` : ""}`}
          start={start}
          end={end}
          lines={[]}
          dots={unmerged
            .map((item) => ({ ...item, ms: Date.parse(item.at) }))
            .sort((a, b) => a.ms - b.ms)
            .map((item, index) => ({
              at: item.ms,
              value: index + 1,
              className: "history-dot-unmerged",
              title: `${item.label}: ${item.title}, closed ${timeLabel(item.at)}`,
            }))}
        />
        {unmerged.length > 0 && (
          <details>
            <summary>Which ones</summary>
            <ul>
              {unmerged.map((item) => (
                <li key={item.href}>
                  <a href={item.href} target="_blank" rel="noreferrer">
                    {item.label}
                  </a>{" "}
                  {item.title}, closed {timeLabel(item.at)}
                </li>
              ))}
            </ul>
          </details>
        )}
      </figure>
    </section>
  );
}
