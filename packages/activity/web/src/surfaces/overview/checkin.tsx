import { Tab, TabList, TabPanel, Tabs } from "@legion/design/ui";
import { useState } from "react";
import type { z } from "zod";
import {
  type Checkin,
  type CheckinChange,
  type CheckinMerged,
  type CheckinOpenPull,
  type CheckinSection,
  checkinPageSchema,
} from "../../../../server/surfaces/overview/checkin/contract";
import type { Coverage, Page, Receipt, Selection } from "../../../../shared/contract";
import { LoadError } from "../../receipt";
import { changeEffectHref } from "../change-effect/link";
import { Card, CheckpointControl, formatCount, NoRows, Timestamp } from "./layout";
import { PagedRows, readOverviewPage } from "./pages";
import { changeLabel, changeLink, holdView, laggingHosts, listsThrough } from "./present";

type CheckinPage = z.infer<typeof checkinPageSchema>;
type SectionPage<S extends CheckinSection> = Extract<CheckinPage, { section: S }>["page"];

const sessionId = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const previewLength = 320;

function ChangeRow({ change, selection }: { change: CheckinChange; selection: Selection }) {
  const [expanded, setExpanded] = useState(false);
  const marker = changeLink(change);
  const long = change.text.length > previewLength || change.text.split("\n").length > 4;
  const statusChanged = change.status !== null && change.previousStatus !== change.status;
  return (
    <li className="overview-item" data-event-id={change.commentId ?? change.id}>
      <p className="overview-item-title">
        {change.issueKey} · {changeLabel(change.kind)}
      </p>
      <p className="overview-meta">
        <Timestamp at={change.at} />
        {change.actor &&
          ` · ${sessionId.test(change.actor) ? `session …${change.actor.slice(-6)}` : change.actor}`}
      </p>
      {statusChanged && (
        <p className="overview-muted">
          Status: {change.previousStatus && `${change.previousStatus.replaceAll("_", " ")} → `}
          {change.status?.replaceAll("_", " ")}
        </p>
      )}
      {change.text && (
        <p className={`overview-source-text${long && !expanded ? " overview-clamp" : ""}`}>
          {change.text}
        </p>
      )}
      <div className="overview-actions">
        {long && (
          <button type="button" className="text-link" onClick={() => setExpanded(!expanded)}>
            {expanded ? "Show less" : "Show all"}
          </button>
        )}
        <a href={change.href}>Source record</a>
        {marker && <a href={changeEffectHref(selection, marker)}>Measure change effect</a>}
      </div>
    </li>
  );
}

function PullTitle({ row }: { row: CheckinMerged | CheckinOpenPull }) {
  return (
    <p className="overview-item-title">
      <a className="text-link" href={row.href}>
        {row.title ?? `${row.repository} #${row.number}`}
      </a>
    </p>
  );
}

function MergedRow({ row, selection }: { row: CheckinMerged; selection: Selection }) {
  const moved = row.creditAtMerge !== null && !row.issueKeys.includes(row.creditAtMerge);
  return (
    <li className="overview-item" data-merged-pull={`${row.repository}#${row.number}`}>
      <PullTitle row={row} />
      <p className="overview-meta">
        {row.repository} #{row.number} · merged <Timestamp at={row.mergedAt} />
        {row.issueKeys.length > 0 && ` · ${row.issueKeys.join(", ")}`}
      </p>
      {moved && <p className="overview-muted">Credited at merge to {row.creditAtMerge}</p>}
      <div className="overview-actions">
        <a
          href={changeEffectHref(selection, {
            repository: row.repository,
            changeKind: "merge",
            changeAt: row.mergedAt,
            number: row.number,
          })}
        >
          Measure change effect
        </a>
      </div>
    </li>
  );
}

function OpenPullRow({ row, cutoff }: { row: CheckinOpenPull; cutoff: string }) {
  const view = row.hold && holdView(row.hold, cutoff);
  return (
    <li className="overview-item" data-open-pull={`${row.repository}#${row.number}`}>
      <PullTitle row={row} />
      <p className="overview-meta">
        {row.repository} #{row.number}
        {row.draft && " · draft"}
        {row.issueKeys.length > 0 && ` · ${row.issueKeys.join(", ")}`}
      </p>
      {row.hold && view ? (
        <p className="overview-hold" data-hold={row.hold.kind}>
          <strong>{view.heading}:</strong> <span data-hold-reason>{view.reason}</span>
          <br />
          <span className="overview-muted">
            <span data-hold-source>{view.source}</span>
            {" · "}
            {view.timeKind === "received" && "received "}
            <Timestamp at={view.at} /> · <span data-hold-age>{view.age}</span> ·{" "}
            <a className="text-link" href={view.href} data-hold-link>
              record
            </a>
          </span>
        </p>
      ) : (
        <p className="overview-muted" data-hold="none">
          No recorded reason
        </p>
      )}
    </li>
  );
}

function ListsThrough({
  through,
  pullsReady,
  subject,
}: {
  through: ReturnType<typeof listsThrough>;
  pullsReady: boolean;
  subject: "issues" | "pulls";
}) {
  if (!pullsReady && subject === "pulls")
    return (
      <p className="overview-muted" data-lists-through="">
        The pull request source has no data for this generation, so this list is empty.
      </p>
    );
  return (
    <p className="overview-muted" data-lists-through={through.at}>
      {pullsReady ? "True through " : "Issue changes are true through "}
      <Timestamp at={through.at} />.{!pullsReady && " Pull request data is not ready."}
      {through.refreshFailed &&
        " The latest data refresh failed, so changes after that time are not shown."}
    </p>
  );
}

function HostLine({ host, through }: { host: string; through: string | null }) {
  return (
    <li>
      Agent records from {host}{" "}
      {through ? (
        <>
          read through <Timestamp at={through} />. Work after that time is not shown yet.
        </>
      ) : (
        "not read. Work on that host is not shown."
      )}
    </li>
  );
}

function LaggingHosts({
  coverage,
  from,
  cutoff,
}: {
  coverage: readonly Coverage[];
  from: string;
  cutoff: string;
}) {
  const { recent, older } = laggingHosts(coverage, from, cutoff);
  if (recent.length + older.length === 0) return null;
  return (
    <div className="overview-muted overview-lagging" data-lagging-hosts={recent.length}>
      <ul>
        {recent.map(({ host, through }) => (
          <HostLine key={host} host={host} through={through} />
        ))}
      </ul>
      {older.length > 0 && (
        <details data-older-hosts={older.length}>
          <summary>
            {formatCount(older.length)} more hosts have no agent records since before the window
          </summary>
          <ul>
            {older.map(({ host, through }) => (
              <HostLine key={host} host={host} through={through} />
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}

/**
 * The Since check-in panel. It names each host whose agent records stop before the cutoff, because
 * work done there after that time is not shown. An experiment selection has no issue records, so
 * for one the panel says so and shows only those hosts.
 */
export function CheckinCard({
  checkin,
  error,
  receipt,
  selection,
  since,
  observedAt,
  apply,
  reload,
}: {
  checkin: Checkin | undefined;
  error: Error | null;
  receipt: Receipt;
  selection: Selection;
  since: string | null;
  observedAt: string | null;
  apply: (next: string | null) => void;
  reload: () => void;
}) {
  if (!checkin)
    return (
      <Card id="check-in" title="Since check-in">
        {error ? (
          <LoadError error={error} reload={reload} action="Reload check-in" />
        ) : (
          <p role="status" className="overview-section-note overview-muted">
            Loading changes…
          </p>
        )}
      </Card>
    );
  if (receipt.scope.kind === "experiments")
    return (
      <Card id="check-in" title="Since check-in">
        <p className="overview-section-note overview-muted" data-checkin="experiments">
          This selection is a set of experiments. Experiments have no issue records, so this panel
          shows no issue changes, merges or open pull requests.
        </p>
        <LaggingHosts
          coverage={checkin.coverage}
          from={receipt.window.from}
          cutoff={checkin.asOf}
        />
      </Card>
    );
  const { checkpoint, counts, pullCounts } = checkin;
  const through = listsThrough(checkin, receipt);
  const query = { ...(since ? { since } : {}), ...(observedAt ? { observedAt } : {}) };
  const scopeKey = ["overview-checkin", receipt.generation, receipt.scope, receipt.window, query];
  const reader =
    <S extends CheckinSection>(section: S) =>
    async (cursor: string, signal: AbortSignal): Promise<SectionPage<S>> => {
      const result = await readOverviewPage(
        "/api/overview/checkin/page",
        checkinPageSchema,
        receipt,
        { ...query, section, cursor },
        signal
      );
      if (result.section !== section)
        throw new Error("The server returned another check-in section.");
      return result.page as SectionPage<S>;
    };
  const rows = <S extends CheckinSection>(section: S, first: Page<unknown>) => ({
    first: first as SectionPage<S>,
    queryKey: [...scopeKey, section],
    reload,
    read: reader(section),
  });
  return (
    <Card
      id="check-in"
      title="Since check-in"
      aside={
        <CheckpointControl
          at={checkpoint.at}
          end={receipt.window.to}
          selected={since !== null}
          apply={apply}
        />
      }
    >
      <div className="overview-section-note overview-muted">
        <Timestamp at={checkpoint.at} />
        {checkpoint.kind === "comment" && checkpoint.comment ? (
          <>
            {" "}
            ·{" "}
            <a className="text-link" href={checkpoint.comment.href}>
              Your last comment in this scope
            </a>
            . A comment does not show what you read.
          </>
        ) : checkpoint.kind === "window_start" ? (
          " · Start of the window. No checkpoint comment in the available history."
        ) : (
          " · Selected checkpoint."
        )}
      </div>
      <section className="overview-subsection" aria-labelledby="done-heading">
        <h3 id="done-heading" className="overview-item-title">
          Done:{" "}
          {pullCounts
            ? `${formatCount(pullCounts.merged)} pull requests merged`
            : "pull request data not ready"}
          {counts && `, ${formatCount(counts.finished)} issues done`}
        </h3>
        <ListsThrough through={through} pullsReady={pullCounts !== null} subject="issues" />
        <LaggingHosts
          coverage={checkin.coverage}
          from={receipt.window.from}
          cutoff={checkin.asOf}
        />
        <PagedRows
          {...rows("merged", checkin.merged)}
          empty="No merge recorded after this checkpoint"
          render={(row) => (
            <MergedRow key={`${row.repository}#${row.number}`} row={row} selection={selection} />
          )}
        />
        {counts && (
          <PagedRows
            {...rows("finished", checkin.finished)}
            empty="No issue recorded as done after this checkpoint"
            render={(change) => <ChangeRow key={change.id} change={change} selection={selection} />}
          />
        )}
      </section>
      <section className="overview-subsection" aria-labelledby="open-pulls-heading">
        <h3 id="open-pulls-heading" className="overview-item-title">
          Not merged:{" "}
          {pullCounts
            ? `${formatCount(pullCounts.open)} open pull requests`
            : "pull request data not ready"}
        </h3>
        <ListsThrough through={through} pullsReady={pullCounts !== null} subject="pulls" />
        <p className="overview-muted">
          Each row quotes one record that holds the pull request, or says that none is recorded.
        </p>
        <PagedRows
          {...rows("openPulls", checkin.openPulls)}
          empty="No open pull request recorded in this selection"
          render={(row) => (
            <OpenPullRow
              key={`${row.repository}#${row.number}`}
              row={row}
              cutoff={checkin.observedAt}
            />
          )}
        />
      </section>
      {counts ? (
        <Tabs key={JSON.stringify(scopeKey)} defaultValue="changes">
          <TabList aria-label="Check-in records">
            <Tab value="changes">Changes {formatCount(counts.changes)}</Tab>
            <Tab value="decisions">Decisions in comments {formatCount(counts.decisions)}</Tab>
            <Tab value="summaries">Earlier summaries</Tab>
          </TabList>
          <TabPanel value="changes">
            <PagedRows
              {...rows("changes", checkin.changes)}
              empty="No changes recorded after this checkpoint"
              render={(change) => (
                <ChangeRow key={change.id} change={change} selection={selection} />
              )}
            />
          </TabPanel>
          <TabPanel value="decisions">
            <p className="overview-section-note overview-muted">
              These requests appear in comments. This list does not say whether anyone answered
              them.
            </p>
            <PagedRows
              {...rows("decisions", checkin.decisions)}
              empty="No decision requests found in these comments"
              render={(row) => (
                <li className="overview-item" key={row.id} data-comment-decision={row.id}>
                  <p className="overview-item-title">
                    {row.issueKey} · <Timestamp at={row.at} />
                  </p>
                  <ul className="overview-source-text">
                    {row.requests.map((request) => (
                      <li key={request}>{request}</li>
                    ))}
                  </ul>
                  <div className="overview-actions">
                    <a href={row.href}>Read source comment</a>
                  </div>
                </li>
              )}
            />
          </TabPanel>
          <TabPanel value="summaries">
            <PagedRows
              {...rows("summaries", checkin.summaries)}
              empty="No earlier summary recorded"
              render={(row) => (
                <li className="overview-item" key={row.id}>
                  <details>
                    <summary>
                      {row.issueKey} · <Timestamp at={row.at} />
                    </summary>
                    <p className="overview-source-text">{row.text}</p>
                    <div className="overview-actions">
                      <a href={row.href}>Source comment</a>
                    </div>
                  </details>
                </li>
              )}
            />
          </TabPanel>
        </Tabs>
      ) : (
        <NoRows
          label="Check-in data unavailable"
          message="The service has not saved the source data for this generation."
        />
      )}
    </Card>
  );
}
