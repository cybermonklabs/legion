import { useQuery } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { type History, historySchema } from "../../../../shared/history";
import { readActivityResponse, untilWarm } from "../../api";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { Causes } from "./causes";
import { Detail, HistoryChart, Legend, type Picked } from "./chart";
import { lengthWords, shortened, timeLabel, waitingWords } from "./present";
import { Scope } from "./scope";
import "./history.css";

async function readHistory(issue: string, signal: AbortSignal): Promise<History> {
  const response = await untilWarm(`/api/history?${new URLSearchParams({ issue })}`, { signal });
  return readActivityResponse(
    response,
    historySchema,
    "The server returned an invalid issue history.",
    signal
  );
}

function Waits({ history }: { history: History }) {
  if (history.waits.length === 0) {
    const unread = history.facts.find((fact) => fact.id === "pullsUnread")?.value ?? 0;
    return (
      <p className="history-quiet">
        No waits are recorded
        {unread > 0
          ? ` in what was read: ${unread} linked pull ${unread === 1 ? "request was" : "requests were"} not read, so their waits are not known.`
          : "."}
      </p>
    );
  }
  return (
    <ol className="history-waits">
      {history.waits.map((item) => (
        <li key={`${item.state}-${item.ref.href}`}>
          <span className={`history-swatch history-state-${item.state}`} />{" "}
          <strong>{lengthWords(item.ms)}</strong> {waitingWords(item.state, item.who)}
          {/* A CI wait the server could only time by its suites' span is not run time: say so. */}
          {item.state === "ci" && item.what.includes("(suite span)") ? " (suite span)" : ""}:{" "}
          <span title={item.subject}>{shortened(item.subject)}</span>
          {item.subject.includes(item.key) ? "" : ` (${item.key})`}, {timeLabel(item.from)} to{" "}
          {item.open ? "now" : timeLabel(item.to)}.{" "}
          {item.ended && <span>Ended: {item.ended}. </span>}
          <a href={item.ref.href} target="_blank" rel="noreferrer">
            {item.ref.label}
          </a>
        </li>
      ))}
    </ol>
  );
}

/** The agents' working hours from their measurement, or why they were not read. */
function AgentHours({ history }: { history: History }) {
  if (!history.hours) {
    const unread = history.unknowns.find((item) => item.what === "Agent working hours");
    return (
      <p className="history-quiet history-hours">
        Agent working hours: {unread?.reason ?? "Not read."}
      </p>
    );
  }
  const { line, unit, asOf, source } = history.hours;
  return (
    <section className="history-hours" aria-label="Agent working hours">
      <p>{line}</p>
      <p className="history-quiet">
        {unit} From{" "}
        <a href={source.href} target="_blank" rel="noreferrer">
          {source.label}
        </a>
        , measured {timeLabel(asOf)}.
      </p>
    </section>
  );
}

export function HistoryView({ history }: { history: History }) {
  const [picked, setPicked] = useState<Picked | null>(null);
  return (
    <article className="history-page">
      <header>
        <h2>
          <a href={history.issue.href} target="_blank" rel="noreferrer">
            {history.issue.key}
          </a>{" "}
          {history.issue.title}
        </h2>
        <p className="history-quiet">
          Status {history.issue.status}. Opened {timeLabel(history.issue.createdAt)}. Records read{" "}
          {timeLabel(history.readAt)}.
          {history.refresh?.startedAt &&
            ` A newer read started ${timeLabel(history.refresh.startedAt)}; reload the page in a few minutes.`}
          {history.refresh?.failedAt &&
            ` The last read, ${timeLabel(history.refresh.failedAt)}, failed: ${history.refresh.error ?? "no reason given"}.`}
        </p>
      </header>
      <Causes history={history} />
      <AgentHours history={history} />
      <section className="history-summary" aria-label="What the records show">
        {history.summary.map((line) => (
          <p key={line}>{line}</p>
        ))}
        <p className="history-quiet">
          {history.rows.length > 1 &&
            `${history.issue.key} has ${history.rows.length - 1} ${history.rows.length === 2 ? "issue" : "issues"} under it. `}
          Each bar below has two lanes at the same moments: the upper one shows what it waited on,
          the first that held in this order: an open question, not known, the merge queue, approved
          and not merged, review, CI running, a failed check, a draft; the lower one shows when work
          was recorded. Click a part of the upper lane to see every wait of that time.
        </p>
        <p className="history-limits">
          These records cannot tell whether an open question or pull request alone held the work up.
          A pull request's waits count from when the issue first named it. A CI wait runs from the
          suite's start to its end or the next push; where that ran over 2 hours, it counts only the
          time the suite's check runs ran. A CI wait whose check runs could not be read is marked as
          a suite span, which can include time when no check ran.
        </p>
      </section>
      <section className="history-waits-section" aria-label="The longest waits">
        <h3>The longest waits</h3>
        <Waits history={history} />
      </section>
      <section className="history-chart-section" aria-label="What happened, over time">
        <h3>What happened</h3>
        <Legend history={history} />
        <HistoryChart history={history} onPick={setPicked} />
        <Detail picked={picked} history={history} />
      </section>
      <section aria-label="Scope and rework">
        <h3>Scope and rework</h3>
        <Scope history={history} />
      </section>
      {history.unknowns.length > 0 && (
        <section className="history-unknowns" aria-label="Not shown">
          <h3>Not shown</h3>
          <ul>
            {history.unknowns.map((item) => (
              <li key={item.what}>
                {item.what}: {item.reason}
              </li>
            ))}
          </ul>
        </section>
      )}
    </article>
  );
}

function IssueHistory({ queryParameters, setQueryParameters }: SurfaceProps) {
  const issue = queryParameters.get("issue")?.trim().toUpperCase() ?? "";
  const [draft, setDraft] = useState(issue);
  const query = useQuery({
    queryKey: ["history", issue],
    queryFn: ({ signal }) => readHistory(issue, signal),
    enabled: issue !== "",
    retry: false,
    staleTime: 60_000,
  });
  function submit(event: FormEvent) {
    event.preventDefault();
    const next = new URLSearchParams(queryParameters);
    next.set("issue", draft.trim().toUpperCase());
    setQueryParameters(next);
  }
  return (
    <div className="history">
      <form onSubmit={submit} className="history-form">
        <label htmlFor="history-issue">Why has this issue taken so long?</label>
        <input
          id="history-issue"
          value={draft}
          onChange={(event) => setDraft(event.target.value)}
          placeholder="Issue key, such as INFRA-12"
          autoComplete="off"
        />
        <button type="submit">Show</button>
      </form>
      {issue === "" ? (
        <p className="history-quiet">
          Enter an issue key to see what it and the issues under it waited on.
        </p>
      ) : query.isPending ? (
        <p role="status">Reading the records of {issue} from Dispatch and GitHub…</p>
      ) : query.isError ? (
        <p role="alert">{query.error.message}</p>
      ) : (
        <HistoryView history={query.data} />
      )}
    </div>
  );
}

const surface: SurfaceDescriptor = {
  path: "/history",
  label: "Issue history",
  order: 1,
  Component: IssueHistory,
  selection: false,
  queryParameters: [{ name: "issue" }],
};
export default surface;
