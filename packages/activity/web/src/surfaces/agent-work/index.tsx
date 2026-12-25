import { EmptyState } from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useEffect, useState } from "react";
import {
  type Section,
  summarySchema,
  type WorkEvent,
  type WorkMeasure,
  type WorkSummary,
} from "../../../../server/surfaces/agent-work/contract";
import { issueKeySchema } from "../../../../shared/contract";
import { readActivity } from "../../api";
import { CoverageNotice, LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { Evidence, evidenceId } from "./evidence";
import { compactionHref, focusParameters, readFocus, timelineHref } from "./focus";
import { countLabel, duration, measureLabel, measureValue, number, period } from "./format";
import "./styles.css";

const MessageChart = lazy(() => import("./message-chart"));
const summaryPath = "/api/agent-work";
const evidenceSections: Record<Section, { label: string; measure: WorkMeasure }> = {
  command: { label: "Command evidence", measure: "commands" },
  model: { label: "Model evidence", measure: "modelRecords" },
  subagent: { label: "Subagent launches", measure: "subagents" },
  message: { label: "Delivered messages", measure: "messages" },
  compaction: { label: "Compaction evidence", measure: "compactions" },
  between: { label: "Messages between issues", measure: "betweenIssues" },
};

type Bucket = WorkSummary["messageBuckets"][number];
type EvidenceChoice =
  | { section: "command" | "model"; name?: string }
  | { section: "message"; burst?: "peak" | Pick<Bucket, "from" | "to">; sender?: string }
  | { section: "subagent" | "compaction" | "between" };

type EvidenceControls = {
  active: EvidenceChoice | null;
  toggle: (choice: EvidenceChoice) => void;
};

function chosen(active: EvidenceChoice | null, choice: EvidenceChoice) {
  return JSON.stringify(active) === JSON.stringify(choice);
}

function EvidenceButton({
  controls,
  choice,
  label,
}: {
  controls: EvidenceControls;
  choice: EvidenceChoice;
  label: string;
}) {
  const expanded = chosen(controls.active, choice);
  return (
    <Button
      variant="secondary-compact"
      aria-expanded={expanded}
      aria-controls={expanded ? evidenceId(choice.section) : undefined}
      onClick={() => controls.toggle(choice)}
    >
      {label}
    </Button>
  );
}

function GroupName({
  controls,
  section,
  name,
}: {
  controls: EvidenceControls;
  section: "command" | "model";
  name: string;
}) {
  const choice = { section, name };
  const expanded = chosen(controls.active, choice);
  return (
    <button
      type="button"
      className="text-link agent-work-inline-action"
      aria-label={`View ${section} evidence for ${name}`}
      aria-expanded={expanded}
      aria-controls={expanded ? evidenceId(section) : undefined}
      onClick={() => controls.toggle(choice)}
    >
      {name}
    </button>
  );
}

type CommandTotal = NonNullable<WorkSummary["commandGroups"]>["commands"];
const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });

function CommandGroup({
  title,
  rows,
  total,
  controls,
  uncertain,
  describeCommands = false,
  describeTime = describeCommands,
}: {
  title: string;
  rows: WorkSummary["commands"];
  total?: CommandTotal;
  controls: EvidenceControls;
  uncertain: boolean;
  describeCommands?: boolean;
  describeTime?: boolean;
}) {
  const longest = rows[0]?.durationMs ?? 0;
  const listed = rows.reduce((sum, { count }) => sum + count, 0);
  return (
    <div>
      <h3>{title}</h3>
      {total && (
        <p>
          {measureLabel(total.count, uncertain, "start")}
          {total.durationMs !== null && (
            <>
              {" · "}
              {uncertain && "at least "}
              {duration(total.durationMs)} recorded
            </>
          )}
        </p>
      )}
      {rows.length > 0 && (
        <table className="agent-work-table" aria-label={`${title} ranked by recorded time`}>
          {describeCommands && (
            <caption>A line with several commands counts under its first one.</caption>
          )}
          <thead>
            <tr>
              <th scope="col">Command kind</th>
              <th scope="col">Starts</th>
              <th scope="col" aria-describedby={describeTime ? "command-time-note" : undefined}>
                Recorded time
              </th>
            </tr>
            {describeTime && (
              <tr>
                <td colSpan={3} id="command-time-note" className="agent-work-time-note">
                  Commands can run at the same time, so these hours can be more than the clock time.
                </td>
              </tr>
            )}
          </thead>
          <tbody>
            {rows.map(({ name, count, timed, durationMs }) => (
              <tr key={name}>
                <th scope="row">
                  <GroupName controls={controls} section="command" name={name} />
                  {durationMs !== null && longest > 0 && (
                    <span className="agent-work-duration-bar" aria-hidden="true">
                      <i style={{ width: `${(100 * durationMs) / longest}%` }} />
                    </span>
                  )}
                </th>
                <td>{measureValue(count, uncertain)}</td>
                <td>
                  {durationMs === null
                    ? "Unknown"
                    : `${uncertain ? "At least " : ""}${duration(durationMs)}`}
                  {timed > 0 && timed < count && (
                    <small>{measureValue(timed, uncertain)} timed</small>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {total && total.timed < total.count && (
        <p className="agent-work-muted">Some starts have no recorded duration.</p>
      )}
      {total && listed < total.count && (
        <p className="agent-work-muted">Showing {number(rows.length)} command kinds.</p>
      )}
    </div>
  );
}

function CommandsAndModels({
  summary,
  controls,
  renderEvidence,
}: {
  summary: WorkSummary;
  controls: EvidenceControls;
  renderEvidence: (section: Section) => ReactNode;
}) {
  const { totals, modelClock, commandGroups } = summary;
  const commandsUncertain = summary.availability.uncertain.includes("commands");
  const modelsUncertain = summary.availability.uncertain.includes("modelRecords");
  const models = [...summary.models].sort(
    (a, b) => b.count - a.count || a.name.localeCompare(b.name)
  );
  const commandTime = commandGroups?.commands.durationMs ?? 0;
  const listedModels = models.reduce((total, { count }) => total + count, 0);
  return (
    <section className="agent-work-panel" aria-labelledby="agent-work-commands-and-models">
      <h2 id="agent-work-commands-and-models">Commands and model work</h2>
      <div className="agent-work-work-split">
        <div className="agent-work-command-groups">
          <CommandGroup
            title="Commands"
            rows={summary.commands}
            total={commandGroups?.commands}
            controls={controls}
            uncertain={commandsUncertain}
            describeCommands
          />
          {commandTime > 0 && (
            <p className="agent-work-muted">
              Other shell text accounts for{" "}
              {percent.format((commandGroups?.otherShellDurationMs ?? 0) / commandTime)} of recorded
              command time.
            </p>
          )}
          <CommandGroup
            title="Waiting for subagents, results or a timer"
            rows={summary.waitingCommands ?? []}
            total={commandGroups?.waiting}
            controls={controls}
            uncertain={commandsUncertain}
            describeTime={summary.commands.length === 0}
          />
          {totals.commands > 0 && (
            <EvidenceButton
              controls={controls}
              choice={{ section: "command" }}
              label={commandsUncertain ? "Recorded command evidence" : "All command evidence"}
            />
          )}
          {renderEvidence("command")}
        </div>
        <div>
          <h3>{measureLabel(totals.modelRecords, modelsUncertain, "model record")}</h3>
          <p className="agent-work-clock">
            Classified model time{" "}
            <strong>
              {modelClock?.durationMs == null
                ? "Unknown"
                : `${duration(modelClock.durationMs)}${modelClock.partialSessions > 0 ? " recorded" : ""}`}
            </strong>
            {modelClock && modelClock.partialSessions > 0 && (
              <span className="agent-work-muted">
                {" "}
                · {countLabel(modelClock.partialSessions, "session")} with incomplete work coverage
              </span>
            )}
          </p>
          {models.length > 0 ? (
            <table className="agent-work-table" aria-label="Recorded model usage">
              <thead>
                <tr>
                  <th scope="col">Model</th>
                  <th scope="col">Records</th>
                  <th scope="col">Recorded output tokens</th>
                </tr>
              </thead>
              <tbody>
                {models.map(({ name, count, outputTokens }) => (
                  <tr key={name}>
                    <th scope="row">
                      <GroupName controls={controls} section="model" name={name} />
                    </th>
                    <td>{measureValue(count, modelsUncertain)}</td>
                    <td>{outputTokens === null ? "Unknown" : number(outputTokens)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : modelsUncertain ? null : (
            <p className="agent-work-muted">No model usage records in the available data.</p>
          )}
          {modelsUncertain && models.length > 0 && (
            <p className="agent-work-muted">
              Output tokens sum the recorded values in the counted model records.
            </p>
          )}
          {listedModels < totals.modelRecords && (
            <p className="agent-work-muted">Showing {number(models.length)} models.</p>
          )}
          {totals.modelRecords > 0 && (
            <EvidenceButton
              controls={controls}
              choice={{ section: "model" }}
              label={modelsUncertain ? "Recorded model evidence" : "All model evidence"}
            />
          )}
          {renderEvidence("model")}
        </div>
      </div>
    </section>
  );
}

function Messages({
  summary,
  controls,
  bucket,
}: {
  summary: WorkSummary;
  controls: EvidenceControls;
  bucket?: Bucket;
}) {
  const { messageBuckets, peak, totals } = summary;
  const uncertain = summary.availability.uncertain.includes("messages");
  const minimum = uncertain ? "at least " : "";
  const peakChoice = { section: "message", burst: "peak" } as const;
  const selectBucket = ({ from, to }: Bucket) =>
    controls.toggle({ section: "message", burst: { from, to } });
  return (
    <>
      <p>{measureLabel(totals.messages, uncertain, "delivered message")}</p>
      {peak ? (
        <div className="agent-work-peak">
          <div className="agent-work-peak-copy">
            <p>
              <strong>{peak.senderTitle ?? peak.sender}</strong> delivered {minimum}
              {countLabel(peak.count, "message")} to {minimum}
              {countLabel(peak.recipients, "session")} in the busiest UTC quarter hour for one
              sender
              {uncertain ? " among recorded deliveries." : "."}
            </p>
            <p className="agent-work-muted">{period(peak.from, peak.to)}</p>
          </div>
          <EvidenceButton controls={controls} choice={peakChoice} label="View busiest interval" />
        </div>
      ) : (
        totals.messages > 0 && (
          <p className="agent-work-muted">
            No busiest quarter hour identified from the available messages.
          </p>
        )
      )}
      {totals.messages > 0 && messageBuckets.length > 0 && (
        <figure className="agent-work-message-figure">
          <div className="agent-work-chart-title" aria-hidden="true">
            {uncertain ? "Recorded deliveries" : "Delivered messages"} per interval · UTC
          </div>
          <Suspense fallback={<div className="agent-work-chart" aria-hidden="true" />}>
            <MessageChart
              buckets={messageBuckets}
              uncertain={uncertain}
              highlight={bucket ?? peak ?? undefined}
              onSelect={selectBucket}
            />
          </Suspense>
          <figcaption className="agent-work-muted">
            {uncertain
              ? "Bars show counted deliveries. The total number of deliveries may be higher."
              : "Bars count delivered messages from all senders during the displayed window."}
            {bucket
              ? " Blue marks the selected interval."
              : peak
                ? " Blue marks the chart interval containing the busiest quarter hour for one sender."
                : ""}
          </figcaption>
          <details className="agent-work-intervals">
            <summary className="text-link">View message counts by interval</summary>
            <ol
              className="agent-work-interval-list"
              aria-label={
                uncertain ? "Recorded deliveries by interval" : "Delivered messages by interval"
              }
            >
              {messageBuckets.map((item) => {
                const expanded = item.from === bucket?.from;
                return (
                  <li key={item.from}>
                    <button
                      className="agent-work-interval"
                      type="button"
                      aria-expanded={expanded}
                      aria-controls={expanded ? evidenceId("message") : undefined}
                      onClick={() => selectBucket(item)}
                    >
                      <span>{period(item.from, item.to)}</span>
                      <strong>{measureLabel(item.count, uncertain, "message")}</strong>
                    </button>
                  </li>
                );
              })}
            </ol>
          </details>
        </figure>
      )}
      {totals.messages > 0 && (
        <div className="agent-work-message-actions">
          <EvidenceButton
            controls={controls}
            choice={{ section: "message" }}
            label={uncertain ? "Recorded deliveries" : "All delivered messages"}
          />
          {summary.senders.length > 0 && (
            <details className="agent-work-intervals">
              <summary className="text-link">View top senders</summary>
              <ol className="agent-work-interval-list" aria-label="Delivered messages by sender">
                {summary.senders.map(({ name, count, title }) => {
                  const choice = { section: "message", sender: name } as const;
                  const expanded = chosen(controls.active, choice);
                  return (
                    <li key={name}>
                      <button
                        className="agent-work-interval"
                        type="button"
                        aria-expanded={expanded}
                        aria-controls={expanded ? evidenceId("message") : undefined}
                        onClick={() => controls.toggle(choice)}
                      >
                        <span>{title ?? name}</span>
                        <strong>{measureLabel(count, uncertain, "message")}</strong>
                      </button>
                    </li>
                  );
                })}
              </ol>
            </details>
          )}
        </div>
      )}
    </>
  );
}

function CountedEvidence({
  controls,
  section,
  count,
  uncertain,
  noun,
  plural,
  label,
}: {
  controls: EvidenceControls;
  section: "subagent" | "compaction" | "between";
  count: number;
  uncertain: boolean;
  noun: string;
  plural?: string;
  label: string;
}) {
  return (
    <div className="agent-work-counted">
      <p>
        {uncertain
          ? measureLabel(count, uncertain, noun, plural)
          : `${countLabel(count, noun, plural)} recorded`}
      </p>
      {count > 0 && <EvidenceButton controls={controls} choice={{ section }} label={label} />}
    </div>
  );
}

function SessionDistribution({
  usage,
  did,
  uncertain,
}: {
  usage: Pick<NonNullable<WorkSummary["subagentUsage"]>, "sessions" | "median" | "max">;
  did: string;
  uncertain: boolean;
}) {
  if (usage.median === null) return null;
  return (
    <p>
      {measureLabel(usage.sessions, uncertain, "session")} {did} · Median{" "}
      <strong>{number(usage.median)}</strong> per session · Maximum{" "}
      <strong>{measureValue(usage.max, uncertain)}</strong>
    </p>
  );
}

function Summary({
  summary,
  selection,
  queryParameters,
  setQueryParameters,
  reloadSummary,
  reloading,
}: Pick<SurfaceProps, "selection" | "queryParameters" | "setQueryParameters"> & {
  summary: WorkSummary;
  reloadSummary: () => void;
  reloading: boolean;
}) {
  const { availability, receipt, totals, focus, messageBuckets, peak } = summary;
  const available = availability.window === "complete";
  const { uncertain } = availability;
  const requested = selection.window;
  const windowLabel = available
    ? period(receipt.window.from, receipt.window.to)
    : "hours" in requested
      ? requested.hours === 24
        ? "Last 24 hours"
        : "Last 7 days"
      : period(
          requested.from,
          requested.to,
          Date.parse(requested.from) % 60_000 !== 0 || Date.parse(requested.to) % 60_000 !== 0
        );
  const openCompactions = queryParameters.get("evidence") === "compaction";
  const [active, setActive] = useState<EvidenceChoice | null>(
    openCompactions ? { section: "compaction" } : null
  );
  useEffect(() => {
    if (openCompactions) document.getElementById("agent-work-compactions")?.scrollIntoView();
  }, [openCompactions]);
  const burst = active?.section === "message" ? active.burst : undefined;
  const bucket =
    typeof burst === "object"
      ? messageBuckets.find(({ from, to }) => from === burst.from && to === burst.to)
      : undefined;
  const effectiveChoice =
    (burst === "peak" && !peak) || (typeof burst === "object" && !bucket)
      ? { section: "message" as const }
      : active;
  const controls = {
    active: effectiveChoice,
    toggle: (choice: EvidenceChoice) => setActive(chosen(effectiveChoice, choice) ? null : choice),
  };
  const scopeIncomplete = receipt.coverage.some(
    ({ source, state }) =>
      (source === "issue claims" || source === "issue pairs") && state !== "complete"
  );
  const measurementIncomplete = receipt.coverage.some(
    ({ source, state }) =>
      state !== "complete" && (source === "transcripts" || source === "agent work window")
  );
  const empty = uncertain.length === 0 && Object.values(totals).every((count) => count === 0);
  const sessionLabel = focus.host === null ? null : `${focus.host} / ${focus.session}`;
  const focusLabel = [focus.issue ?? focus.experimentId, focus.label, sessionLabel]
    .filter((value, index, values) => value !== null && values.indexOf(value) === index)
    .join(" · ");

  function focusSession(event: WorkEvent) {
    const next = new URLSearchParams(queryParameters);
    next.set("host", event.host);
    next.set("session", event.session);
    setQueryParameters(next);
    window.scrollTo(0, 0);
  }

  function renderEvidence(section: Section) {
    if (!effectiveChoice || effectiveChoice.section !== section) return null;
    const filters = readFocus(queryParameters);
    const name = "name" in effectiveChoice ? effectiveChoice.name : undefined;
    const interval = burst === "peak" ? peak : bucket;
    const entry = evidenceSections[section];
    let { label } = entry;
    if (name !== undefined) {
      filters.name = name;
      label = `${label} · ${name}`;
    }
    if (effectiveChoice.section === "message" && effectiveChoice.sender !== undefined) {
      const senderId = effectiveChoice.sender;
      filters.sender = senderId;
      const sender = summary.senders.find(({ name }) => name === senderId);
      label = `${label} from ${sender?.title ?? senderId}`;
    }
    if (interval) {
      filters.bucketFrom = interval.from;
      filters.bucketTo = interval.to;
      if (burst === "peak" && peak) filters.sender = peak.sender;
      label = `${label} · ${period(interval.from, interval.to, true)}`;
    }
    const query = { ...filters, generation: receipt.generation };
    return (
      <Evidence
        key={JSON.stringify(query)}
        selection={selection}
        section={section}
        uncertain={uncertain.includes(entry.measure)}
        query={query}
        label={label}
        reloadSummary={reloadSummary}
        reloading={reloading}
        onFocus={focus.session === null && section !== "between" ? focusSession : undefined}
      />
    );
  }

  const context = (
    <div className="agent-work-context">
      <div>
        {focusLabel && (
          <p className="agent-work-focus">
            <strong>{focusLabel}</strong>
          </p>
        )}
        <p className="agent-work-muted">
          {receipt.label} · {!available && "Requested period · "}
          {windowLabel}
        </p>
        {available && (
          <p className="agent-work-muted">
            Counts use published UTC quarter hours. The service rounds the window outward and clips
            it to published data.
          </p>
        )}
      </div>
      <CoverageNotice
        receipt={
          measurementIncomplete
            ? {
                ...receipt,
                workRule: [receipt.workRule, "Counts use the records available for this selection."]
                  .filter(Boolean)
                  .join(" "),
              }
            : receipt
        }
        selectionIncomplete={!available || measurementIncomplete || scopeIncomplete}
      />
    </div>
  );

  if (!available) {
    return (
      <>
        {context}
        <EmptyState
          label="No completed quarter hour"
          message="No completed quarter hour in this selection."
        />
      </>
    );
  }

  return (
    <>
      {context}
      {empty && (
        <EmptyState
          label="Empty agent work"
          message="No agent work records matched this selection in the available data."
        />
      )}
      <div className="agent-work-panels" data-testid="agent-work-summary">
        <CommandsAndModels summary={summary} controls={controls} renderEvidence={renderEvidence} />
        <section className="agent-work-panel" aria-labelledby="agent-work-subagents">
          <h2 id="agent-work-subagents">Subagents</h2>
          <CountedEvidence
            controls={controls}
            section="subagent"
            count={totals.subagents}
            uncertain={uncertain.includes("subagents")}
            noun="launch"
            plural="launches"
            label="View prompts and results"
          />
          {summary.subagentUsage && (
            <SessionDistribution
              usage={summary.subagentUsage}
              did="launched subagents"
              uncertain={uncertain.includes("subagents")}
            />
          )}
          {summary.subagentUsage && summary.subagentUsage.top.length > 0 && (
            <div>
              <h3>Most launched agents</h3>
              <ol className="agent-work-top-list">
                {summary.subagentUsage.top.map(({ name, count }) => (
                  <li key={name}>
                    <span>{name}</span>
                    <span>
                      {measureLabel(count, uncertain.includes("subagents"), "launch", "launches")}
                    </span>
                  </li>
                ))}
              </ol>
            </div>
          )}
          {renderEvidence("subagent")}
        </section>
        <section className="agent-work-panel" aria-labelledby="agent-work-messages">
          <h2 id="agent-work-messages">Messages received</h2>
          <Messages summary={summary} controls={controls} bucket={bucket} />
          {renderEvidence("message")}
        </section>
        <section className="agent-work-panel" aria-labelledby="agent-work-compactions">
          <h2 id="agent-work-compactions">Compactions</h2>
          <CountedEvidence
            controls={controls}
            section="compaction"
            count={totals.compactions}
            uncertain={uncertain.includes("compactions")}
            noun="compaction"
            label="View actions before and after"
          />
          {summary.compactionUsage && (
            <SessionDistribution
              usage={summary.compactionUsage}
              did="compacted"
              uncertain={uncertain.includes("compactions")}
            />
          )}
          {summary.compactionUsage && summary.compactionUsage.top.length > 0 && (
            <div>
              <h3>Sessions with the most compactions</h3>
              <ol className="agent-work-top-list">
                {summary.compactionUsage.top.map(({ host, session, title, count }) => (
                  <li key={JSON.stringify([host, session])}>
                    <a
                      className="text-link"
                      href={compactionHref(selection, queryParameters, { host, session })}
                    >
                      {title ?? `${host} / ${session}`}
                    </a>
                    <span>
                      {measureLabel(count, uncertain.includes("compactions"), "compaction")}
                    </span>
                  </li>
                ))}
              </ol>
            </div>
          )}
          {renderEvidence("compaction")}
        </section>
        <section className="agent-work-panel" aria-labelledby="agent-work-between">
          <h2 id="agent-work-between">Between issues</h2>
          <CountedEvidence
            controls={controls}
            section="between"
            count={totals.betweenIssues}
            uncertain={uncertain.includes("betweenIssues")}
            noun="message"
            label="View messages between issues"
          />
          {renderEvidence("between")}
        </section>
      </div>
    </>
  );
}

function AgentWorkView({
  selection,
  onWindowRead,
  queryParameters,
  setQueryParameters,
}: SurfaceProps) {
  const focusQuery = queryParameters.toString();
  const query = useQuery({
    queryKey: [summaryPath, selection, focusQuery],
    queryFn: ({ signal }) =>
      readActivity(summaryPath, summarySchema, selection, signal, readFocus(queryParameters)),
  });
  const availableWindow =
    query.data?.availability.window === "complete" ? query.data.receipt.window : undefined;
  useEffect(() => {
    if (availableWindow) onWindowRead({ selection, window: availableWindow });
  }, [availableWindow, onWindowRead, selection]);
  const reload = () => void query.refetch();
  const requestedIssue = issueKeySchema.safeParse(queryParameters.get("issue"));
  const issue =
    selection.scope.kind !== "experiments" && requestedIssue.success ? requestedIssue.data : null;
  return (
    <main className="timeline agent-work">
      <header className="agent-work-head">
        <h1 tabIndex={-1}>Agent work</h1>
        <div className="agent-work-links">
          {focusQuery && (
            <Button
              variant="secondary-compact"
              onClick={() => setQueryParameters(new URLSearchParams())}
            >
              Clear focus
            </Button>
          )}
          <a className="text-link" href={timelineHref(selection, issue)}>
            Work and waiting in Timeline
          </a>
        </div>
      </header>
      {query.isPending && (
        <p role="status" className="loading">
          Loading agent work…
        </p>
      )}
      {query.error && <LoadError error={query.error} reload={reload} />}
      {query.data && (
        <Summary
          key={JSON.stringify([selection, focusQuery])}
          summary={query.data}
          selection={selection}
          queryParameters={queryParameters}
          setQueryParameters={setQueryParameters}
          reloadSummary={reload}
          reloading={query.isFetching}
        />
      )}
    </main>
  );
}

export default {
  path: "/agent-work",
  label: "Agent work",
  order: 15,
  queryParameters: [...focusParameters, { name: "evidence", resetOnScopeChange: true }],
  Component: AgentWorkView,
} satisfies SurfaceDescriptor;
