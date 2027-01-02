import { useState } from "react";
import type { z } from "zod";
import {
  buildObservationHeader,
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
  Kpi,
  NoRows,
  Period,
  ReadThrough,
  recorded,
  Timestamp,
} from "./layout";
import { PagedRows, readOverviewPage } from "./pages";
import {
  changeLabel,
  changeLink,
  formatUtc,
  type HostRead,
  holdView,
  laggingHosts,
  unsaidGaps,
} from "./present";

type CheckinPage = z.infer<typeof checkinPageSchema>;
type SectionPage<S extends CheckinSection> = Extract<CheckinPage, { section: S }>["page"];

const sessionId = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const previewLength = 320;

function ChangeRow({ change, selection }: { change: CheckinChange; selection: Selection }) {
  const [expanded, setExpanded] = useState(false);
  const { fieldCounts, issueCount } = change;
  const marker = changeLink(change);
  const long = change.text.length > previewLength || change.text.split("\n").length > 4;
  const statusChanged = change.status !== null && change.previousStatus !== change.status;
  return (
    <li className="overview-item" data-event-id={change.commentId ?? change.id}>
      <p className="overview-item-title">
        {issueCount === undefined
          ? `${change.issueKey} · ${changeLabel(change.kind)}`
          : `${formatCount(issueCount)} issues changed`}
      </p>
      <p className="overview-meta">
        <a className="text-link" href={change.href} data-source-link>
          {issueCount === undefined ? (
            <Timestamp at={change.at} />
          ) : (
            <time dateTime={change.at} title={change.at}>
              {formatUtc(change.at)}
            </time>
          )}
        </a>
        {change.actor &&
          ` · ${sessionId.test(change.actor) ? `session …${change.actor.slice(-6)}` : change.actor}`}
      </p>
      {fieldCounts && fieldCounts.length > 0 && (
        <p className="overview-muted">
          {fieldCounts
            .map(({ field, issueCount: count }) => {
              const label = field.replaceAll("_", " ");
              return `${label.charAt(0).toUpperCase()}${label.slice(1)} ${formatCount(count)}`;
            })
            .join(" · ")}
        </p>
      )}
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
      {(long || marker) && (
        <div className="overview-actions">
          {long && (
            <button type="button" className="text-link" onClick={() => setExpanded(!expanded)}>
              {expanded ? "Show less" : "Show all"}
            </button>
          )}
          {marker && <a href={changeEffectHref(selection, marker)}>Measure change effect</a>}
        </div>
      )}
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

function MergedRow({ row }: { row: CheckinMerged }) {
  const moved = row.creditAtMerge !== null && !row.issueKeys.includes(row.creditAtMerge);
  const production = row.production;
  return (
    <li className="overview-item" data-merged-pull={`${row.repository}#${row.number}`}>
      <PullTitle row={row} />
      <p className="overview-meta">
        {row.repository} #{row.number} · merged <Timestamp at={row.mergedAt} />
        {row.issueKeys.length > 0 && ` · ${row.issueKeys.join(", ")}`}
      </p>
      {moved && <p className="overview-muted">Linked to {row.creditAtMerge} when it merged</p>}
      {production?.reason && (
        <p className="overview-muted">Production unknown because {production.reason}.</p>
      )}
      {production?.observedAt && production.deployed !== null && production.affected !== null && (
        <p className="overview-muted">
          Builds read at <Timestamp at={production.observedAt} /> contain this merge for{" "}
          {production.deployed} of {production.affected} affected programs in that read.
        </p>
      )}
    </li>
  );
}

/** The titles of a merge, the newest first; the ones after the third wait behind a summary. */
const foldedTitles = 3;
const hours = new Intl.NumberFormat("en-GB", { maximumFractionDigits: 1 });

/**
 * One issue row: its key and title, its own merges and their newest time, its own open pull
 * requests by reason, the agent time of its tree, and the titles of its merges, newest first,
 * folded after the third. Every number is the row's own; the cards keep the totals.
 * Each number is rendered through its figure's claim, so what the row says about a missing
 * number comes from that claim and never from the row reading a null. Each is quiet: the block
 * above the rows states an unknown figure once, so a list of rows does not repeat its reason.
 */
function DoneIssueRow({ issue, claims }: { issue: CheckinDoneIssue; claims: Checkin["claims"] }) {
  const rest = issue.pulls.slice(foldedTitles);
  return (
    <li className="overview-item overview-issue-row" data-done-issue={issue.key}>
      <p className="overview-item-title">
        <a className="text-link" href={issue.href}>
          {issue.key}
        </a>
        {issue.title && ` · ${issue.title}`}
      </p>
      <p className="overview-meta">
        <Claimed
          quiet
          figure="finished"
          claim={claims.finished}
          value={issue.done === true ? issue.done : null}
        >
          {() => <>done · </>}
        </Claimed>
        <Claimed quiet figure="merged" claim={claims.merged} value={issue.merges}>
          {(merges) => (
            <>
              {formatCount(merges)}
              {recorded(claims.merged)
                ? ` pull request${merges === 1 ? "" : "s"} recorded as merged`
                : ` merged pull request${merges === 1 ? "" : "s"}`}
              {issue.newestMerge && (
                <>
                  {" "}
                  · newest <Timestamp at={issue.newestMerge} />
                </>
              )}
            </>
          )}
        </Claimed>
        {/* The hours of this tree. While the figure's own claim is unknown the cell stays
            empty, because the block above the rows states that once. With a claim the server
            can make, a tree the prepared rows measure nothing for says so in its own words,
            with the claim's gap after them when there is one: a bare "Unknown" beside the
            merge line leaves the reader to guess which figure it belongs to. */}
        {claims.agentHours.state !== "unknown" && issue.agentMs === null ? (
          <span className="overview-gap" data-row-hours="none">
            {" · agent hours not known: no agent records for this tree in the window"}
            {claims.agentHours.detail && `. ${claims.agentHours.detail}`}
          </span>
        ) : (
          <Claimed
            quiet={claims.agentHours.state === "unknown"}
            figure="agentHours"
            claim={claims.agentHours}
            value={issue.agentMs}
          >
            {(ms) => (
              <span data-row-hours={ms}>
                {" · "}
                {hours.format(ms / 3_600_000)} agent hours
                {recorded(claims.agentHours) && " recorded"}
              </span>
            )}
          </Claimed>
        )}
      </p>
      <Claimed
        block
        quiet
        figure="openPulls"
        claim={claims.openPulls}
        value={issue.openByReason.length > 0 ? issue.openByReason : null}
      >
        {(reasons) => (
          <p className="overview-meta" data-row-open={issue.key}>
            Open:{" "}
            {reasons
              .map(
                ({ label, count }) =>
                  `${label} ${formatCount(count)}${recorded(claims.openPulls) ? " recorded" : ""}`
              )
              .join(" · ")}
          </p>
        )}
      </Claimed>
      {issue.pulls.length > 0 && (
        <ul className="overview-list">
          {issue.pulls.slice(0, foldedTitles).map((pull) => (
            <MergedRow key={`${pull.repository}#${pull.number}`} row={pull} />
          ))}
        </ul>
      )}
      {rest.length > 0 && (
        <details data-row-more={issue.key}>
          {/* The row's meta line already gives the whole count, so this names the rest only. */}
          <summary data-count-claim={claims.merged.state}>
            {`Show ${formatCount(rest.length)} more${recorded(claims.merged) ? " recorded" : ""}`}
          </summary>
          <ul className="overview-list">
            {rest.map((pull) => (
              <MergedRow key={`${pull.repository}#${pull.number}`} row={pull} />
            ))}
          </ul>
        </details>
      )}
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
          <span data-hold-reason>{view.reason}</span>
          <br />
          <span className="overview-muted">
            <span data-hold-source>{view.source}</span>
            {" · "}
            {view.timeKind === "received" && "received "}
            <a className="text-link" href={view.href} data-hold-link>
              <Timestamp at={view.at} />
            </a>{" "}
            · <span data-hold-age>{view.age}</span>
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
          <summary data-host-count={recent.length}>
            Agent records of {hosts(recent.length)} are not complete through the cutoff. Show each
            host's time.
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

/** The page route reader of one check-in list, and the props `PagedRows` takes for it. */
function listReader(
  receipt: Receipt,
  since: string | null,
  observedAt: string | null,
  reload: () => void
) {
  const query = { ...(since ? { since } : {}), ...(observedAt ? { observedAt } : {}) };
  const scopeKey = ["overview-checkin", receipt.generation, receipt.scope, receipt.window, query];
  const read =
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
        signal,
        section === "doneByIssue" ? { [buildObservationHeader]: "1" } : undefined
      );
      if (result.section !== section)
        throw new Error("The server returned another check-in section.");
      const [claim] = Object.values(result.claims);
      if (!claim) throw new Error("The server returned a check-in page without its claim.");
      return { page: result.page as SectionPage<S>, claim };
    };
  return {
    scopeKey,
    rows: <S extends CheckinSection>(
      section: S,
      first: Page<unknown>,
      claim: Coverage,
      reason?: NotMergedReason
    ) => ({
      first: first as SectionPage<S>,
      claim,
      queryKey: [...scopeKey, section, reason ?? null],
      reload,
      read: read(section, reason),
    }),
  };
}

/** The first figure: what got done since the checkpoint, merged pull requests and issues done. */
export function DoneFigure({
  checkin,
  pending,
}: {
  checkin: Checkin | undefined;
  pending: boolean;
}) {
  const claims = checkin?.claims;
  const known =
    claims !== undefined &&
    (claims.merged.state !== "unknown" || claims.finished.state !== "unknown");
  // An unknown merge count ends with its reason, so the issues done start a line of their own.
  const mergedShown = claims?.merged.state !== "unknown" && checkin?.pullCounts != null;
  return (
    <Kpi
      label="Done since the checkpoint"
      href="#done"
      value={
        checkin && claims ? (
          <>
            <Claimed figure="merged" claim={claims.merged} value={checkin.pullCounts}>
              {({ merged }) =>
                `${formatCount(merged)} ${merged === 1 ? "pull request" : "pull requests"}${recorded(claims.merged) ? " recorded as" : ""} merged`
              }
            </Claimed>
            {mergedShown ? ", " : <br />}
            <Claimed
              figure="finished"
              claim={claims.finished}
              value={checkin.counts?.finished}
              unknownLabel="Unknown count of issues done"
            >
              {(finished) =>
                `${formatCount(finished)} ${finished === 1 ? "issue" : "issues"}${recorded(claims.finished) ? " recorded as" : ""} done`
              }
            </Claimed>
          </>
        ) : pending ? (
          "Loading…"
        ) : (
          "Unknown"
        )
      }
      detail={checkin && known && <Period from={checkin.checkpoint.at} to={checkin.asOf} />}
    />
  );
}

/** The second figure: the open pull requests, and under it each reason with its count, the largest first. */
export function NotMergedFigure({
  checkin,
  pending,
}: {
  checkin: Checkin | undefined;
  pending: boolean;
}) {
  return (
    <Kpi
      label="Not merged"
      href="#not-merged"
      value={
        checkin ? (
          <Claimed figure="openPulls" claim={checkin.claims.openPulls} value={checkin.notMerged}>
            {({ total }) =>
              `${formatCount(total)} open ${total === 1 ? "pull request" : "pull requests"}${recorded(checkin.claims.openPulls) ? " recorded" : ""}`
            }
          </Claimed>
        ) : pending ? (
          "Loading…"
        ) : (
          "Unknown"
        )
      }
      detail={
        checkin && (
          <Claimed
            quiet
            figure="openPulls"
            claim={checkin.claims.openPulls}
            value={checkin.notMerged}
          >
            {({ groups }) => (
              <>
                at <Timestamp at={checkin.pullsObservedAt} />
                <ul
                  className="overview-reasons"
                  aria-label="Why the open pull requests are not merged"
                >
                  {groups.map(({ reason, label, count }) => (
                    <li key={reason}>
                      {label}{" "}
                      <a
                        className="text-link"
                        href={`#not-merged-${reason}`}
                        data-reason-count={reason}
                      >
                        {formatCount(count)}
                      </a>
                      {recorded(checkin.claims.openPulls) && " recorded"}
                    </li>
                  ))}
                </ul>
              </>
            )}
          </Claimed>
        )
      }
    />
  );
}

/**
 * The production card: of the merges since the checkpoint, how many the running builds of every
 * program they affect hold, how many only some of those builds hold, and how many wait for a
 * deploy. A merge whose programs cannot be named is not known, never waiting, and each reason
 * for that stands under the count. The card counts merges, never programs: how far one merge
 * has reached is a row's word, not a total.
 */
export function ProductionFigure({
  checkin,
  pending,
  said = [],
}: {
  checkin: Checkin | undefined;
  pending: boolean;
  /** The gap sentences the page's line under the figures already carries. */
  said?: readonly string[];
}) {
  const own = checkin ? unsaidGaps(checkin.claims.production, said) : [];
  return (
    <Kpi
      label="In production"
      href="#done"
      value={
        checkin ? (
          <Claimed figure="production" claim={checkin.claims.production} value={checkin.production}>
            {({ inProduction, partly, waiting }) => {
              // Each count is a lower bound under a partial claim, so each reads "recorded", and a
              // 0 there proves nothing, so the server leaves it null: that count reads unknown,
              // and the card states the claim's reason.
              const as = recorded(checkin.claims.production) ? " recorded as" : "";
              return [
                inProduction === null
                  ? "Merges live unknown"
                  : `${formatCount(inProduction)} ${inProduction === 1 ? "merge" : "merges"}${as} live`,
                partly === null
                  ? "partly live unknown"
                  : `${formatCount(partly)}${as} partly${as ? " live" : ""}`,
                waiting === null
                  ? "waiting for a deploy unknown"
                  : `${formatCount(waiting)}${as} waiting for a deploy`,
              ].join(", ");
            }}
          </Claimed>
        ) : pending ? (
          "Loading…"
        ) : (
          "Unknown"
        )
      }
      detail={
        checkin && (
          <>
            <Claimed
              quiet
              figure="production"
              claim={checkin.claims.production}
              value={checkin.production}
            >
              {({ notKnown, reasons, newestDeployAt }) => (
                <>
                  {/* The card counts the merges of the check-in, so it states their period, and
                      beside it the newest deploy of the repositories they are in. */}
                  of the merges <Period from={checkin.checkpoint.at} to={checkin.asOf} />
                  {newestDeployAt && (
                    <>
                      {" · newest deploy "}
                      <Timestamp at={newestDeployAt} />
                    </>
                  )}
                  {notKnown > 0 && (
                    <p
                      data-production-not-known={notKnown}
                      data-count-claim={checkin.claims.production.state}
                    >
                      Not known for {formatCount(notKnown)}
                      {recorded(checkin.claims.production) &&
                        ` recorded ${notKnown === 1 ? "merge" : "merges"}`}
                      :{" "}
                      {reasons
                        .map(
                          ({ reason, merges }) =>
                            `${reason} (${formatCount(merges)}${recorded(checkin.claims.production) ? " recorded" : ""})`
                        )
                        .join("; ")}
                      .
                    </p>
                  )}
                </>
              )}
            </Claimed>
            {/* This card's own gap, the data's time and why, stands here and nowhere else: the
                page's line of gaps leaves production out, because this card is its place, and a
                sentence that line already gives stays there. It sits outside the Claimed
                element, which shows a figure alone, and an unknown claim needs none of it:
                Claimed states that with its reason where the value would be. */}
            {own.length > 0 && (
              <p className="overview-gap" data-production-gap>
                {own.join(" ")}
              </p>
            )}
          </>
        )
      }
    />
  );
}

type ColumnProps = {
  checkin: Checkin | undefined;
  error: Error | null;
  receipt: Receipt;
  selection: Selection;
  since: string | null;
  observedAt: string | null;
  apply: (next: string | null) => void;
  reload: () => void;
};

function CheckpointLine({ checkin }: { checkin: Checkin }) {
  return (
    <p className="overview-section-note overview-muted">
      <Claimed figure="checkpoint" claim={checkin.claims.checkpoint} value={checkin.checkpoint}>
        {(point) =>
          point.kind === "comment" && point.comment ? (
            <>
              Since{" "}
              <a className="text-link" href={point.comment.href}>
                <Timestamp at={point.at} />
              </a>
              , your last comment in this scope.
            </>
          ) : (
            <>
              Since <Timestamp at={point.at} />
              {point.kind === "window_start"
                ? ", the start of the window. No checkpoint comment in the available history."
                : ", the selected checkpoint."}
            </>
          )
        }
      </Claimed>
    </p>
  );
}

/**
 * Done and Not merged, side by side, Done first on a narrow screen. Done lists each issue that
 * reached done or had a merge since the checkpoint, and names each host whose agent records stop
 * before the cutoff, because work done there after that time is not shown. Not merged lists the
 * open pull requests in their groups. An experiment selection has no issue records, so its Done
 * card says so and shows only those hosts.
 */
export function CheckinColumns({
  checkin,
  error,
  receipt,
  since,
  observedAt,
  apply,
  reload,
}: Omit<ColumnProps, "selection">) {
  if (!checkin)
    return (
      <Card id="done" title="Done">
        {error ? (
          <LoadError error={error} reload={reload} action="Reload check-in" />
        ) : (
          <p role="status" className="overview-section-note overview-muted">
            Loading changes…
          </p>
        )}
      </Card>
    );
  const { claims } = checkin;
  const hosts = (
    <Claimed block figure="hosts" claim={claims.hosts} value={checkin.coverage}>
      {(coverage) => <LaggingHosts coverage={coverage} checkpoint={checkin.checkpoint.at} />}
    </Claimed>
  );
  if (receipt.scope.kind === "experiments")
    return (
      <Card id="done" title="Done">
        <p className="overview-section-note overview-muted" data-checkin="experiments">
          <Claimed figure="records" claim={claims.records} value={checkin.counts}>
            {() => null}
          </Claimed>
        </p>
        {hosts}
      </Card>
    );
  const { rows } = listReader(receipt, since, observedAt, reload);
  return (
    <div className="overview-columns">
      <Card
        id="done"
        title="Done"
        aside={
          <CheckpointControl
            at={checkin.checkpoint.at}
            end={receipt.window.to}
            selected={since !== null}
            apply={apply}
          />
        }
      >
        <CheckpointLine checkin={checkin} />
        <ReadThrough figure="doneThrough" claim={claims.doneThrough} />
        {hosts}
      </Card>
      <Card id="not-merged" title="Not merged">
        <ReadThrough figure="notMergedThrough" claim={claims.notMergedThrough} />
        <Claimed block quiet figure="openPulls" claim={claims.openPulls} value={checkin.notMerged}>
          {({ groups }) =>
            groups.length === 0 ? (
              <NoRows label="No open pull request recorded in this selection" />
            ) : (
              groups.map((group) => (
                <section
                  key={group.reason}
                  id={`not-merged-${group.reason}`}
                  className="overview-group"
                  data-not-merged={group.reason}
                  aria-label={group.label}
                >
                  {/* The Not merged card states each reason's count and links here, so the
                      group names its reason only: one figure, one place. */}
                  <h3 className="overview-item-title">{group.label}</h3>
                  <PagedRows
                    {...rows(
                      "notMerged",
                      { rows: group.rows, next: group.next },
                      claims.openPulls,
                      group.reason
                    )}
                    empty=""
                    more="Show all"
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
      </Card>
    </div>
  );
}

/**
 * The second section of the page: one row for each issue tree that moved since the checkpoint,
 * the most merges first, then the most agent time. It answers where the time went, so the row
 * names the work: the titles of its merges, newest first. Each row holds its own numbers only;
 * the cards above keep the totals. The section states once the period the hours cover, and a
 * row whose hours the prepared data does not reach says that they are not known.
 */
export function IssueRows({
  checkin,
  receipt,
  since,
  observedAt,
  reload,
  said,
}: Omit<ColumnProps, "selection" | "error" | "apply"> & {
  /** The gap sentences the page's line of gaps already states. */
  said: readonly string[];
}) {
  if (!checkin || receipt.scope.kind === "experiments") return null;
  const { claims } = checkin;
  const hoursGap = unsaidGaps(claims.agentHours, said);
  const { rows } = listReader(receipt, since, observedAt, reload);
  // The rows are the issues done or merged since the checkpoint, so they are every such issue only
  // when both counts are complete: under a count that is not, the rows are what the records hold.
  const bound = [claims.finished, claims.merged].find(({ state }) => state !== "complete");
  const rowsClaim: Coverage =
    claims.doneThrough.state === "complete" && bound
      ? { ...claims.doneThrough, state: "partial", detail: bound.detail }
      : claims.doneThrough;
  return (
    <Card id="issue-rows" title="What the agents worked on since the checkpoint">
      <p className="overview-muted">
        <Claimed figure="agentHours" claim={claims.agentHours} value={checkin.checkpoint.at}>
          {(at) => (
            <>
              Agent hours of each tree, <Period from={at} to={checkin.asOf} />.
              {hoursGap.length > 0 && (
                <span className="overview-gap" data-hours-gap>
                  {hoursGap.join(" ")}
                </span>
              )}
            </>
          )}
        </Claimed>
      </p>
      <Claimed block quiet figure="issueRows" claim={rowsClaim} value={checkin.doneByIssue}>
        {(done) => (
          <PagedRows
            {...rows("doneByIssue", { rows: done.rows, next: done.next }, rowsClaim)}
            empty="No merge or issue done recorded after this checkpoint"
            more={`Show all ${formatCount(done.total)}${recorded(rowsClaim) ? " recorded" : ""} ${done.total === 1 ? "issue" : "issues"}`}
            render={(issue) => <DoneIssueRow key={issue.key} issue={issue} claims={claims} />}
          />
        )}
      </Claimed>
    </Card>
  );
}

/** The changes since the checkpoint, the decisions requested in comments and the earlier summaries. */
export function RecordsCard({
  checkin,
  receipt,
  selection,
  since,
  observedAt,
  reload,
}: Omit<ColumnProps, "error" | "apply">) {
  if (!checkin || receipt.scope.kind === "experiments") return null;
  const { claims } = checkin;
  const { rows, scopeKey } = listReader(receipt, since, observedAt, reload);
  return (
    <Card
      id="records"
      title="Changes since the checkpoint"
      aside={<ReadThrough figure="recordsThrough" claim={claims.recordsThrough} />}
    >
      <Claimed block figure="records" claim={claims.records} value={checkin.counts}>
        {(known) => (
          // The approved page shows each section whole, so these three follow one another with
          // no tab and no switch between them. A section whose count is null has found nothing
          // that a receipt proves is nothing, so it shows "Unknown" and the reason instead.
          <div key={JSON.stringify(scopeKey)} className="overview-stack">
            <section className="overview-group" aria-label="Changes">
              <h3 className="overview-item-title">
                Changes{known.changes !== null && ` ${formatCount(known.changes)}`}
                {known.changes !== null && recorded(claims.records) && " recorded"}
              </h3>
              <Claimed block figure="changes" claim={claims.records} value={known.changes}>
                {() => (
                  <PagedRows
                    {...rows("changes", checkin.changes, claims.records)}
                    empty="No changes recorded after this checkpoint"
                    render={(change) => (
                      <ChangeRow key={change.id} change={change} selection={selection} />
                    )}
                  />
                )}
              </Claimed>
            </section>
            <section className="overview-group" aria-label="Decisions in comments">
              <h3 className="overview-item-title">
                Decisions in comments
                {known.decisions !== null && ` ${formatCount(known.decisions)}`}
                {known.decisions !== null && recorded(claims.records) && " recorded"}
              </h3>
              <p className="overview-section-note overview-muted">
                These requests appear in comments. This list does not say whether anyone answered
                them.
              </p>
              <Claimed block figure="decisions" claim={claims.records} value={known.decisions}>
                {() => (
                  <PagedRows
                    {...rows("decisions", checkin.decisions, claims.records)}
                    empty="No decision requests found in these comments"
                    render={(row) => (
                      <li className="overview-item" key={row.id} data-comment-decision={row.id}>
                        <p className="overview-item-title">
                          {row.issueKey} ·{" "}
                          <a className="text-link" href={row.href} data-source-link>
                            <Timestamp at={row.at} />
                          </a>
                        </p>
                        <ul className="overview-source-text">
                          {row.requests.map((request) => (
                            <li key={request}>{request}</li>
                          ))}
                        </ul>
                      </li>
                    )}
                  />
                )}
              </Claimed>
            </section>
            <section className="overview-group" aria-label="Earlier summaries">
              <h3 className="overview-item-title">Earlier summaries</h3>
              <Claimed block figure="summaries" claim={claims.records} value={known.summaries}>
                {() => (
                  <PagedRows
                    {...rows("summaries", checkin.summaries, claims.records)}
                    empty="No earlier summary recorded"
                    render={(row) => (
                      <li className="overview-item" key={row.id}>
                        <details>
                          <summary>
                            {row.issueKey} ·{" "}
                            <a className="text-link" href={row.href} data-source-link>
                              <Timestamp at={row.at} />
                            </a>
                          </summary>
                          <p className="overview-source-text">{row.text}</p>
                        </details>
                      </li>
                    )}
                  />
                )}
              </Claimed>
            </section>
          </div>
        )}
      </Claimed>
    </Card>
  );
}
