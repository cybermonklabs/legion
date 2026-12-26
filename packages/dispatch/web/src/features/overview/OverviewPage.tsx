import type { ReactNode } from "react";

import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { ShowMore } from "../../components/ShowMore";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, linkHoverText, linkText, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { Claimed, Gaps, pageGaps, unsaidGaps } from "./claims";
import { useOverviewRead } from "./overview-reads";
import type { Coverage, IssueRow, OverviewRead } from "./overview-shape";

const COUNT = new Intl.NumberFormat("en-GB");
const HOURS = new Intl.NumberFormat("en-GB", { maximumFractionDigits: 1 });
const MINUTE = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  month: "short",
  timeZone: "UTC",
});

/** Dispatch has no shared UTC time element, so the route reads one to the minute and titles it
 * with the whole value. Every number of the page states the time or the period it covers. */
function UtcTime({ at }: { at: string }): ReactNode {
  const parsed = Date.parse(at);
  if (Number.isNaN(parsed)) return <span>{at}</span>;
  return (
    <time dateTime={at} title={`${new Date(parsed).toISOString().replace("T", " ").slice(0, 19)} UTC`}>
      {MINUTE.format(parsed)} UTC
    </time>
  );
}

function Period({ from, to }: { from: string; to: string }): ReactNode {
  return (
    <span>
      <UtcTime at={from} /> to <UtcTime at={to} />
    </span>
  );
}

/** One state card: its label, its figure, and under it what that figure's own card adds. */
function Card({
  detail,
  href,
  label,
  value,
}: {
  detail?: ReactNode;
  href?: string;
  label: string;
  value: ReactNode;
}): ReactNode {
  return (
    <div className={`rounded-lg border p-4 ${borderDefault}`} data-overview-card={label}>
      <dt className={`text-sm ${textMutedOnCanvas}`}>
        {href === undefined ? (
          label
        ) : (
          <a className={`${linkText} ${linkHoverText}`} href={href}>
            {label}
          </a>
        )}
      </dt>
      <dd className={`mt-1 text-[15px] font-semibold ${textPrimaryOnCanvas}`}>
        {value}
        {detail !== undefined && (
          <div className={`mt-1 text-sm font-normal ${textMutedOnCanvas}`}>{detail}</div>
        )}
      </dd>
    </div>
  );
}

/**
 * Section one: the five state cards, in this order — Done since the checkpoint, In production,
 * Not merged, Open work, Should move and does not. Each card holds its figure's totals, and no
 * other card or list repeats one of its numbers.
 */
function StateCards({ read, said }: { read: OverviewRead; said: readonly string[] }): ReactNode {
  const { asOf, checkpoint, claims } = read;
  const productionGap = unsaidGaps(claims.production, said);
  return (
    <dl className="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-3" data-overview-cards="">
      <Card
        detail={<Period from={checkpoint} to={asOf} />}
        href="#overview-done"
        label="Done since the checkpoint"
        value={
          <Claimed claim={claims.merged} figure="merged" value={read.done}>
            {({ finished, merged }) =>
              `${COUNT.format(merged)} pull requests merged, ${COUNT.format(finished)} issues done`
            }
          </Claimed>
        }
      />
      <Card
        detail={
          <>
            <Claimed claim={claims.production} figure="production" quiet value={read.production}>
              {({ newestDeployAt, notKnown, reasons }) => (
                <>
                  of the merges <Period from={checkpoint} to={asOf} />
                  {newestDeployAt !== null && (
                    <>
                      {" · newest deploy "}
                      <UtcTime at={newestDeployAt} />
                    </>
                  )}
                  {notKnown > 0 && (
                    <p data-production-not-known={notKnown}>
                      Not known for {COUNT.format(notKnown)}:{" "}
                      {(reasons ?? [])
                        .map(({ merges, reason }) => `${reason} (${COUNT.format(merges)})`)
                        .join("; ")}
                      .
                    </p>
                  )}
                </>
              )}
            </Claimed>
            {productionGap.length > 0 && <p data-production-gap="">{productionGap.join(" ")}</p>}
          </>
        }
        label="In production"
        value={
          <Claimed claim={claims.production} figure="production" value={read.production}>
            {({ inProduction, partly, waiting }) =>
              `${COUNT.format(inProduction)} merges live, ${COUNT.format(partly)} partly, ${COUNT.format(waiting)} waiting for a deploy`
            }
          </Claimed>
        }
      />
      <Card
        detail={
          <Claimed claim={claims.openPulls} figure="openPulls" quiet value={read.notMerged}>
            {({ groups }) => (
              <ul aria-label="Why the open pull requests are not merged">
                {(groups ?? []).map(({ count, label, reason }) => (
                  <li key={reason}>
                    {label}{" "}
                    <a
                      className={`${linkText} ${linkHoverText}`}
                      data-reason-count={reason}
                      href={`#overview-not-merged-${reason}`}
                    >
                      {COUNT.format(count)}
                    </a>
                  </li>
                ))}
              </ul>
            )}
          </Claimed>
        }
        href="#overview-not-merged"
        label="Not merged"
        value={
          <Claimed claim={claims.openPulls} figure="openPulls" value={read.notMerged}>
            {({ total }) => `${COUNT.format(total)} open pull requests`}
          </Claimed>
        }
      />
      <Card
        detail={<UtcTime at={asOf} />}
        label="Open work"
        value={
          <Claimed claim={claims.counts} figure="counts" value={read.openWork}>
            {({ blocked, open }) =>
              `${COUNT.format(open)} open issues with recorded activity, ${COUNT.format(blocked)} blocked`
            }
          </Claimed>
        }
      />
      <Card
        detail={
          <Claimed claim={claims.shouldMove} figure="shouldMove" quiet value={read.shouldMove}>
            {({ unclaimed }) => (
              <>
                of {COUNT.format(unclaimed)} that nobody claims, unchanged since{" "}
                <UtcTime at={checkpoint} />
              </>
            )}
          </Claimed>
        }
        label="Should move, does not"
        value={
          <Claimed claim={claims.shouldMove} figure="shouldMove" value={read.shouldMove}>
            {({ count }) => `${COUNT.format(count)} critical or high issues nobody moves`}
          </Claimed>
        }
      />
    </dl>
  );
}

const FOLDED_TITLES = 3;

/**
 * One issue row: its key and title, its own merges and their newest time, its own open pull
 * requests by reason, its tree's agent time, and the titles of its merges, newest first,
 * folded after the third. Every number is the row's own; the cards keep the totals, and each
 * number is rendered through its figure's claim rather than from a missing value.
 */
function Row({
  claims,
  row,
}: {
  claims: OverviewRead["claims"];
  row: IssueRow;
}): ReactNode {
  // The server sends a list it did not read as null, so the row reads through it rather
  // than dereferencing it: a merge row leaves openByReason unset, which arrives as null.
  const pulls = row.pulls ?? [];
  const rest = pulls.slice(FOLDED_TITLES);
  return (
    <li className={`border-t py-3 ${borderDefault}`} data-issue-row={row.key}>
      <p className={`font-medium ${textPrimaryOnCanvas}`}>
        <a className={`${linkText} ${linkHoverText}`} href={row.href}>
          {row.key}
        </a>
        {row.title !== null && ` · ${row.title}`}
      </p>
      <p className={`text-sm ${textMutedOnCanvas}`}>
        <Claimed claim={claims.finished} figure="finished" quiet value={row.done === true ? true : null}>
          {() => <>done · </>}
        </Claimed>
        <Claimed claim={claims.merged} figure="merged" quiet value={row.merges}>
          {(merges) => (
            <>
              {COUNT.format(merges)} merged pull request{merges === 1 ? "" : "s"}
              {row.newestMerge !== null && (
                <>
                  {" · newest "}
                  <UtcTime at={row.newestMerge} />
                </>
              )}
            </>
          )}
        </Claimed>
        {claims.agentHours.state !== "unknown" && row.agentMs === null ? (
          <span data-row-hours="none">
            {" · agent hours not known: no agent records for this tree in the window"}
          </span>
        ) : (
          <Claimed
            claim={claims.agentHours}
            figure="agentHours"
            quiet={claims.agentHours.state === "unknown"}
            value={row.agentMs}
          >
            {(ms) => (
              <span data-row-hours={ms}>
                {" · "}
                {HOURS.format(ms / 3_600_000)} agent hours
              </span>
            )}
          </Claimed>
        )}
      </p>
      <Claimed
        block
        claim={claims.openPulls}
        figure="openPulls"
        quiet
        value={row.openByReason !== null && row.openByReason.length > 0 ? row.openByReason : null}
      >
        {(reasons) => (
          <p className={`text-sm ${textMutedOnCanvas}`} data-row-open={row.key}>
            Open: {reasons.map(({ count, label }) => `${label} ${COUNT.format(count)}`).join(" · ")}
          </p>
        )}
      </Claimed>
      {pulls.length > 0 && (
        <ul className={`mt-1 text-sm ${textMutedOnCanvas}`}>
          {pulls.slice(0, FOLDED_TITLES).map((pull) => (
            <li data-merged-pull={`${pull.repository}#${pull.number}`} key={pull.href}>
              <a className={`${linkText} ${linkHoverText}`} href={pull.href}>
                {pull.title ?? `${pull.repository} #${pull.number}`}
              </a>
            </li>
          ))}
        </ul>
      )}
      {rest.length > 0 && (
        <details data-row-more={row.key}>
          {/* The line above gives the whole count, so this names only the titles it hides. */}
          <summary className={`text-sm ${linkText}`}>{`Show ${COUNT.format(rest.length)} more`}</summary>
          <ul className={`text-sm ${textMutedOnCanvas}`}>
            {rest.map((pull) => (
              <li data-merged-pull={`${pull.repository}#${pull.number}`} key={pull.href}>
                <a className={`${linkText} ${linkHoverText}`} href={pull.href}>
                  {pull.title ?? `${pull.repository} #${pull.number}`}
                </a>
              </li>
            ))}
          </ul>
        </details>
      )}
    </li>
  );
}

/** Section two: one row for each issue tree that moved since the checkpoint. */
function IssueRows({ read, onMore }: { onMore: () => void; read: OverviewRead }): ReactNode {
  return (
    <section aria-label="What the agents worked on since the checkpoint" id="overview-rows">
      <h2 className={`mt-6 text-[17px] font-semibold ${textPrimaryOnCanvas}`}>
        What the agents worked on since the checkpoint
      </h2>
      <p className={`text-sm ${textMutedOnCanvas}`}>
        <Claimed claim={read.claims.agentHours} figure="agentHours" value={read.checkpoint}>
          {(at) => (
            <>
              Agent hours of each tree, <Period from={at} to={read.asOf} />.
            </>
          )}
        </Claimed>
      </p>
      {/* Null is "nothing read this list", which the claim explains; an empty list is a source
          that answered and named no row. The two must not read the same. */}
      {read.rows === null ? (
        <p className={`text-sm ${textMutedOnCanvas}`} data-rows="unread">
          The issue rows were not read.
        </p>
      ) : read.rows.length === 0 ? (
        <EmptyState
          label="Issue rows empty state"
          message="No merge or issue done recorded after this checkpoint."
        />
      ) : (
        <ul>
          {read.rows.map((row) => (
            <Row claims={read.claims} key={row.key} row={row} />
          ))}
        </ul>
      )}
      <ShowMore fetching={false} hasMore={read.rowsHaveMore} onFetch={onMore} />
    </section>
  );
}

/** Done and Not merged: where the cards' counts lead, so no count is a dead end. */
function Lists({ read, onMore }: { onMore: () => void; read: OverviewRead }): ReactNode {
  return (
    <div className="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
      <section aria-label="Done" id="overview-done">
        <h2 className={`text-[17px] font-semibold ${textPrimaryOnCanvas}`}>Done</h2>
        {read.doneByIssue === null ? (
          <p className={`text-sm ${textMutedOnCanvas}`} data-done-list="unread">
            The Done list was not read.
          </p>
        ) : (
          <Claimed
            block
            claim={read.claims.finished}
            figure="finished"
            quiet
            value={read.doneByIssue}
          >
            {(rows) =>
              rows.length === 0 ? (
                <EmptyState
                  label="Done empty state"
                  message="Nothing reached done after this checkpoint."
                />
              ) : (
                <ul>
                  {rows.map((issue) => (
                    <li
                      className={`border-t py-2 ${borderDefault}`}
                      data-done-issue={issue.key}
                      key={issue.key}
                    >
                      <a className={`${linkText} ${linkHoverText}`} href={issue.href}>
                        {issue.key}
                      </a>
                      {issue.title !== null && ` · ${issue.title}`}
                    </li>
                  ))}
                </ul>
              )
            }
          </Claimed>
        )}
        <ShowMore fetching={false} hasMore={read.doneHaveMore} onFetch={onMore} />
      </section>
      <section aria-label="Not merged" id="overview-not-merged">
        <h2 className={`text-[17px] font-semibold ${textPrimaryOnCanvas}`}>Not merged</h2>
        <Claimed block claim={read.claims.openPulls} figure="openPulls" quiet value={read.notMerged}>
          {({ groups }) =>
            (groups ?? []).length === 0 ? (
              <EmptyState
                label="Not merged empty state"
                message="No open pull request is recorded in this selection."
              />
            ) : (
              <>
                {(groups ?? []).map((group) => (
                  <section
                    aria-label={group.label}
                    id={`overview-not-merged-${group.reason}`}
                    key={group.reason}
                  >
                    {/* The Not merged card states each reason's count and links here, so the
                        group names its reason only: one figure, one place. */}
                    <h3 className={`mt-3 text-sm font-semibold ${textPrimaryOnCanvas}`}>
                      {group.label}
                    </h3>
                    <ul>
                      {(group.rows ?? []).map((pull) => (
                        <li
                          className={`border-t py-2 text-sm ${borderDefault}`}
                          data-open-pull={`${pull.repository}#${pull.number}`}
                          key={pull.href}
                        >
                          <a className={`${linkText} ${linkHoverText}`} href={pull.href}>
                            {pull.title ?? `${pull.repository} #${pull.number}`}
                          </a>
                          {pull.hold !== null && (
                            <span className={textMutedOnCanvas}> · {pull.hold}</span>
                          )}
                        </li>
                      ))}
                    </ul>
                    <ShowMore fetching={false} hasMore={group.hasMore} onFetch={onMore} />
                  </section>
                ))}
              </>
            )
          }
        </Claimed>
      </section>
    </div>
  );
}

/** The claims the page shows, in page order, so it can state each gap once. */
export function shownClaims(read: OverviewRead): Coverage[] {
  const { claims } = read;
  // Production is left out on purpose: its card states its own gap, so the line would repeat it.
  return [claims.merged, claims.finished, claims.openPulls, claims.counts, claims.shouldMove, claims.agentHours];
}

/** The page, from one read: the state cards, the issue rows, then Done beside Not merged. */
export function OverviewView({ onMore, read }: { onMore: () => void; read: OverviewRead }): ReactNode {
  const shown = shownClaims(read);
  return (
    <section aria-label="Overview" data-overview-ready="">
      <StateCards read={read} said={pageGaps(shown)} />
      <Gaps claims={shown} />
      <IssueRows onMore={onMore} read={read} />
      <Lists onMore={onMore} read={read} />
    </section>
  );
}

export function OverviewPage(): ReactNode {
  useDocumentTitle("Overview · Dispatch");
  const { data, error, isError, isPending, project, refetch } = useOverviewRead();
  if (project === "") {
    return (
      <EmptyState
        label="Overview needs a project"
        message="Name a project in the address to see its Overview, as ?project=KEY."
      />
    );
  }
  if (isPending) return <LoadingSkeleton label="Loading the Overview" />;
  if (isError || data === undefined) {
    return (
      <QueryError
        error={error}
        message="Could not load the Overview"
        onRetry={() => void refetch()}
      />
    );
  }
  return <OverviewView onMore={() => void refetch()} read={data} />;
}
