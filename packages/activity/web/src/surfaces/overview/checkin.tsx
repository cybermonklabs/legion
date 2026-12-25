import { Tab, TabList, TabPanel, Tabs } from "@legion/design/ui";
import { useState } from "react";
import type { z } from "zod";
import {
  type Checkin,
  type CheckinChange,
  type CheckinDoneIssue,
  type CheckinMerged,
  type CheckinOpenPull,
  type CheckinSection,
  checkinPageSchema,
  type NotMergedReason,
} from "../../../../server/surfaces/overview/checkin/contract";
import type { Coverage, Page, Receipt, Selection } from "../../../../shared/contract";
import { LoadError } from "../../receipt";
import { changeEffectHref } from "../change-effect/link";
import {
  Card,
  CheckpointControl,
  Claimed,
  formatCount,
  NoRows,
  Period,
  ReadThrough,
  Timestamp,
} from "./layout";
import { PagedRows, readOverviewPage } from "./pages";
import { changeLabel, changeLink, type HostRead, holdView, laggingHosts } from "./present";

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

function DoneIssueRow({ issue, selection }: { issue: CheckinDoneIssue; selection: Selection }) {
  return (
    <li className="overview-item" data-done-issue={issue.key}>
      <details>
        <summary>
          <span className="overview-item-title">
            {issue.key}
            {issue.title && ` · ${issue.title}`}
          </span>{" "}
          <span className="overview-meta">
            {[
              issue.done ? "done" : null,
              issue.merges === null
                ? null
                : `${formatCount(issue.merges)} merged pull request${issue.merges === 1 ? "" : "s"}`,
            ]
              .filter(Boolean)
              .join(" · ")}
            {issue.newestMerge && (
              <>
                {" "}
                · newest <Timestamp at={issue.newestMerge} />
              </>
            )}
          </span>
        </summary>
        <ul className="overview-list">
          {issue.pulls.map((pull) => (
            <MergedRow key={`${pull.repository}#${pull.number}`} row={pull} selection={selection} />
          ))}
        </ul>
      </details>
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
      {row.hold && view && (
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
      )}
    </li>
  );
}

function HostLine({ host, through, detail }: HostRead) {
  return (
    <li data-lagging-host={host}>
      {host}:{" "}
      {through ? (
        <>
          agent records read through <Timestamp at={through} />.
        </>
      ) : (
        "no agent records read."
      )}
      {detail && ` ${detail}`}
    </li>
  );
}

function LaggingHosts({
  coverage,
  checkpoint,
}: {
  coverage: readonly Coverage[];
  checkpoint: string;
}) {
  const { recent, older } = laggingHosts(coverage, checkpoint);
  if (recent.length + older.length === 0) return null;
  const hosts = (count: number) => `${formatCount(count)} host${count === 1 ? "" : "s"}`;
  return (
    <div className="overview-muted overview-lagging" data-lagging-hosts={recent.length}>
      {recent.length > 0 && (
        <details>
          <summary>
            Agent records of {hosts(recent.length)} end before the cutoff. Show each host's time.
          </summary>
          <ul>
            {recent.map((read) => (
              <HostLine key={read.host} {...read} />
            ))}
          </ul>
        </details>
      )}
      {older.length > 0 && (
        <details data-older-hosts={older.length}>
          <summary>Agent records of {hosts(older.length)} more end before the checkpoint.</summary>
          <ul>
            {older.map((read) => (
              <HostLine key={read.host} {...read} />
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}

/**
 * The Since check-in panel. Each figure shows what its claim allows. It names each host whose agent
 * records stop before the cutoff, because work done there after that time is not shown. An
 * experiment selection has no issue records, so for one the panel says so and shows only those
 * hosts.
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
  const { checkpoint, counts, pullCounts, claims } = checkin;
  const hosts = (
    <Claimed block figure="hosts" claim={claims.hosts} value={checkin.coverage}>
      {(coverage) => <LaggingHosts coverage={coverage} checkpoint={checkpoint.at} />}
    </Claimed>
  );
  if (receipt.scope.kind === "experiments")
    return (
      <Card id="check-in" title="Since check-in">
        <p className="overview-section-note overview-muted" data-checkin="experiments">
          <Claimed figure="records" claim={claims.records} value={counts}>
            {() => null}
          </Claimed>
        </p>
        {hosts}
      </Card>
    );
  const query = { ...(since ? { since } : {}), ...(observedAt ? { observedAt } : {}) };
  const scopeKey = ["overview-checkin", receipt.generation, receipt.scope, receipt.window, query];
  const reader =
    <S extends CheckinSection>(section: S, reason?: NotMergedReason) =>
    async (
      cursor: string,
      signal: AbortSignal
    ): Promise<{ page: SectionPage<S>; claim: Coverage }> => {
      const result = await readOverviewPage(
        "/api/overview/checkin/page",
        checkinPageSchema,
        receipt,
        { ...query, section, cursor, ...(reason ? { reason } : {}) },
        signal
      );
      if (result.section !== section)
        throw new Error("The server returned another check-in section.");
      const [claim] = Object.values(result.claims);
      if (!claim) throw new Error("The server returned a check-in page without its claim.");
      return { page: result.page as SectionPage<S>, claim };
    };
  const rows = <S extends CheckinSection>(
    section: S,
    first: Page<unknown>,
    claim: Coverage,
    reason?: NotMergedReason
  ) => ({
    first: first as SectionPage<S>,
    claim,
    queryKey: [...scopeKey, section, reason ?? null],
    reload,
    read: reader(section, reason),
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
        <Claimed figure="checkpoint" claim={claims.checkpoint} value={checkpoint}>
          {(point) => (
            <>
              <Timestamp at={point.at} />
              {point.kind === "comment" && point.comment ? (
                <>
                  {" "}
                  ·{" "}
                  <a className="text-link" href={point.comment.href}>
                    Your last comment in this scope
                  </a>
                  . A comment does not show what you read.
                </>
              ) : point.kind === "window_start" ? (
                " · Start of the window. No checkpoint comment in the available history."
              ) : (
                " · Selected checkpoint."
              )}
            </>
          )}
        </Claimed>
      </div>
      <section className="overview-subsection" aria-labelledby="done-heading">
        <h3 id="done-heading" className="overview-item-title">
          Done from <Period from={checkpoint.at} to={checkin.asOf} />:{" "}
          <Claimed terse figure="merged" claim={claims.merged} value={pullCounts}>
            {({ merged }) => `${formatCount(merged)} pull requests merged`}
          </Claimed>
          ,{" "}
          <Claimed terse figure="finished" claim={claims.finished} value={counts}>
            {({ finished }) => `${formatCount(finished)} issues done`}
          </Claimed>
        </h3>
        <ReadThrough figure="doneThrough" claim={claims.doneThrough} />
        {hosts}
        <Claimed
          block
          quiet
          figure="doneThrough"
          claim={claims.doneThrough}
          value={checkin.doneByIssue}
        >
          {(done) => (
            <PagedRows
              {...rows("doneByIssue", { rows: done.rows, next: done.next }, claims.doneThrough)}
              empty="No merge or issue done recorded after this checkpoint"
              more={`Show all ${formatCount(done.total)} issues`}
              render={(issue) => (
                <DoneIssueRow key={issue.key} issue={issue} selection={selection} />
              )}
            />
          )}
        </Claimed>
      </section>
      <section className="overview-subsection" aria-labelledby="open-pulls-heading">
        <h3 id="open-pulls-heading" className="overview-item-title">
          Not merged:{" "}
          <Claimed figure="openPulls" claim={claims.openPulls} value={pullCounts}>
            {({ open }) => (
              <>
                {formatCount(open)} open pull requests at <Timestamp at={checkin.pullsObservedAt} />
              </>
            )}
          </Claimed>
        </h3>
        <ReadThrough figure="notMergedThrough" claim={claims.notMergedThrough} />
        {pullCounts !== null && pullCounts.unknown > 0 && claims.openPulls.state !== "unknown" && (
          <p className="overview-muted" data-unknown-pulls={pullCounts.unknown}>
            The state at <Timestamp at={checkin.pullsObservedAt} /> is not known for{" "}
            {formatCount(pullCounts.unknown)} more credited pull request
            {pullCounts.unknown === 1 ? "" : "s"}, so neither list shows{" "}
            {pullCounts.unknown === 1 ? "it" : "them"}.
          </p>
        )}
        <Claimed block quiet figure="openPulls" claim={claims.openPulls} value={checkin.notMerged}>
          {({ groups }) =>
            groups.length === 0 ? (
              <NoRows label="No open pull request recorded in this selection" />
            ) : (
              groups.map((group) => (
                <section
                  key={group.reason}
                  id={`not-merged-${group.reason}`}
                  data-not-merged={group.reason}
                >
                  <h4 className="overview-item-title">
                    {group.label} · {formatCount(group.count)}
                  </h4>
                  <PagedRows
                    {...rows(
                      "notMerged",
                      { rows: group.rows, next: group.next },
                      claims.openPulls,
                      group.reason
                    )}
                    empty=""
                    more={`Show all ${formatCount(group.count)}`}
                    render={(row) => (
                      <OpenPullRow
                        key={`${row.repository}#${row.number}`}
                        row={row}
                        cutoff={checkin.pullsObservedAt}
                      />
                    )}
                  />
                </section>
              ))
            )
          }
        </Claimed>
      </section>
      <ReadThrough figure="recordsThrough" claim={claims.recordsThrough} />
      <Claimed block figure="records" claim={claims.records} value={counts}>
        {(known) => (
          <Tabs key={JSON.stringify(scopeKey)} defaultValue="changes">
            <TabList aria-label="Check-in records">
              <Tab value="changes">Changes {formatCount(known.changes)}</Tab>
              <Tab value="decisions">Decisions in comments {formatCount(known.decisions)}</Tab>
              <Tab value="summaries">Earlier summaries</Tab>
            </TabList>
            <TabPanel value="changes">
              <PagedRows
                {...rows("changes", checkin.changes, claims.records)}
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
                {...rows("decisions", checkin.decisions, claims.records)}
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
                {...rows("summaries", checkin.summaries, claims.records)}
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
        )}
      </Claimed>
    </Card>
  );
}
