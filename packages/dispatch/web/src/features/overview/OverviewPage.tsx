import { Button, Field, Input } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";

import { projectsQuery } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { ShowMore } from "../../components/ShowMore";
import { useAddressParams, useAddressUpdate } from "../../lib/page-address";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { Claimed, pageGaps, unsaidGaps } from "./claims";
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
    <time
      dateTime={at}
      title={`${new Date(parsed).toISOString().replace("T", " ").slice(0, 19)} UTC`}
    >
      {MINUTE.format(parsed)} UTC
    </time>
  );
}

function Period({ from, to }: { from: string; to: string }): ReactNode {
  const start = Date.parse(from);
  const end = Date.parse(to);
  if (
    Number.isFinite(start) &&
    Number.isFinite(end) &&
    Math.floor(start / 60_000) === Math.floor(end / 60_000)
  )
    return <UtcTime at={to} />;
  return (
    <span>
      <UtcTime at={from} /> to <UtcTime at={to} />
    </span>
  );
}

function CheckpointControl({
  at,
  end,
  selected,
  apply,
}: {
  at: string;
  end: string;
  selected: boolean;
  apply: (since: string | null) => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [error, setError] = useState("");
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const value = new FormData(event.currentTarget).get("since");
    const since = typeof value === "string" && value !== "" ? Date.parse(`${value}Z`) : NaN;
    if (!Number.isFinite(since) || since >= Date.parse(end)) {
      setError("Enter a UTC time before the end of the selected period.");
      return;
    }
    apply(new Date(since).toISOString());
    setOpen(false);
  }
  return (
    <div className="max-w-full">
      <Button
        aria-expanded={open}
        onClick={() => {
          setOpen(!open);
          setError("");
        }}
        type="button"
      >
        Edit checkpoint
      </Button>
      {open && (
        <form
          className={`mt-2 space-y-2 rounded-md border p-3 text-sm ${borderDefault}`}
          onSubmit={submit}
        >
          <Field label="Checkpoint (UTC)">
            <Input
              defaultValue={new Date(at).toISOString().slice(0, 23)}
              name="since"
              required
              step="0.001"
              type="datetime-local"
            />
          </Field>
          {error && <p role="alert">{error}</p>}
          <div className="flex flex-wrap gap-2">
            <Button variant="primary" type="submit">
              Apply checkpoint
            </Button>
            {selected && (
              <Button
                type="button"
                variant="ghost"
                onClick={() => {
                  apply(null);
                  setOpen(false);
                }}
              >
                Use default
              </Button>
            )}
          </div>
        </form>
      )}
    </div>
  );
}

function Card({
  children,
  href,
  label,
}: {
  children: ReactNode;
  href?: string;
  label: string;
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
      <dd className={`mt-1 text-sm font-semibold ${textPrimaryOnCanvas}`}>{children}</dd>
    </div>
  );
}

function CardDetail({ children }: { children: ReactNode }): ReactNode {
  return <div className={`mt-1 text-sm font-normal ${textMutedOnCanvas}`}>{children}</div>;
}

function StateCards({ read, said }: { read: OverviewRead; said: readonly string[] }): ReactNode {
  const { asOf, checkpoint, claims } = read;
  const productionGap =
    claims.production.state === "unknown"
      ? [claims.production.detail].filter((detail) => detail !== null)
      : unsaidGaps(claims.production, said);
  return (
    <dl className="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-3" data-overview-cards="">
      <Card href="#overview-done" label="Done since the checkpoint">
        <Claimed claim={claims.merged} figure="merged" value={read.done}>
          {({ finished, merged }) =>
            `${COUNT.format(merged)} pull request${merged === 1 ? "" : "s"} merged, ${COUNT.format(finished)} issue${finished === 1 ? "" : "s"} done`
          }
        </Claimed>
      </Card>
      <Card label="In production">
        <Claimed
          claim={claims.production}
          figure="production"
          reasonInline={false}
          value={read.production}
        >
          {({ inProduction, partly, waiting }) =>
            `${COUNT.format(inProduction)} merges live, ${COUNT.format(partly)} partly, ${COUNT.format(waiting)} waiting for a deploy`
          }
        </Claimed>
        <CardDetail>
          <Claimed claim={claims.production} figure="production" quiet value={read.production}>
            {({ newestDeployAt, notKnown, reasons }) => (
              <>
                of the merges <Period from={checkpoint} to={asOf} />
                {newestDeployAt !== null && (
                  <>
                    {" "}
                    · newest deploy <UtcTime at={newestDeployAt} />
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
        </CardDetail>
      </Card>
      <Card href="#overview-not-merged" label="Not merged">
        <Claimed claim={claims.openPulls} figure="openPulls" value={read.notMerged}>
          {({ total }) => `${COUNT.format(total)} open pull requests`}
        </Claimed>
        <CardDetail>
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
        </CardDetail>
      </Card>
      <Card label="Open work">
        <Claimed claim={claims.counts} figure="counts" value={read.openWork}>
          {({ blocked, open }) =>
            `${COUNT.format(open)} open issues with recorded activity, ${COUNT.format(blocked)} blocked`
          }
        </Claimed>
      </Card>
      <Card label="Should move, does not">
        <Claimed claim={claims.shouldMove} figure="shouldMove" value={read.shouldMove}>
          {({ count }) =>
            `${COUNT.format(count)} critical or high issue${count === 1 ? "" : "s"} nobody moves`
          }
        </Claimed>
        <CardDetail>
          <Claimed claim={claims.shouldMove} figure="shouldMove" quiet value={read.shouldMove}>
            {({ unclaimed }) => (
              <>
                of {COUNT.format(unclaimed)} that nobody claims, unchanged since{" "}
                <UtcTime at={checkpoint} />
              </>
            )}
          </Claimed>
        </CardDetail>
      </Card>
    </dl>
  );
}

const FOLDED_TITLES = 3;

function PullLink({
  href,
  number,
  repository,
  title,
}: {
  href: string;
  number: number;
  repository: string;
  title: string | null;
}): ReactNode {
  const identity = `${repository} #${number}`;
  return (
    <>
      <a className={`[overflow-wrap:anywhere] ${linkText} ${linkHoverText}`} href={href}>
        {title || identity}
      </a>
      {title && (
        <>
          {" "}
          <span
            className={`text-xs [overflow-wrap:anywhere] ${textMutedOnCanvas}`}
            data-pull-number=""
          >
            {identity}
          </span>
        </>
      )}
    </>
  );
}

/**
 * One issue row: its key and title, its own merges and their newest time, its own open pull
 * requests by reason, its tree's agent time, and the titles of its merges, newest first,
 * folded after the third. Every number is the row's own; the cards keep the totals, and each
 * number is rendered through its figure's claim rather than from a missing value.
 */
function Row({ claims, row }: { claims: OverviewRead["claims"]; row: IssueRow }): ReactNode {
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
      <p className={`flex flex-wrap gap-x-2 text-sm ${textMutedOnCanvas}`}>
        <Claimed
          claim={claims.finished}
          figure="finished"
          quiet
          value={row.done === true ? true : null}
        >
          {() => (row.merges !== null && claims.merged.state !== "unknown" ? "done ·" : "done")}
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
          <span data-row-hours="none">Agent hours not known for this issue</span>
        ) : (
          <Claimed
            claim={claims.agentHours}
            figure="agentHours"
            quiet={claims.agentHours.state === "unknown"}
            value={row.agentMs}
          >
            {(ms) => <span data-row-hours={ms}>{HOURS.format(ms / 3_600_000)} agent hours</span>}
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
              <PullLink {...pull} />
            </li>
          ))}
        </ul>
      )}
      {rest.length > 0 && (
        <details data-row-more={row.key}>
          {/* The line above gives the whole count, so this names only the titles it hides. */}
          <summary
            className={`text-sm ${linkText}`}
          >{`Show ${COUNT.format(rest.length)} more`}</summary>
          <ul className={`text-sm ${textMutedOnCanvas}`}>
            {rest.map((pull) => (
              <li data-merged-pull={`${pull.repository}#${pull.number}`} key={pull.href}>
                <PullLink {...pull} />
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
      <h2 className={`mt-6 text-xl font-semibold ${textPrimaryOnCanvas}`}>
        What the agents worked on since the checkpoint
      </h2>
      <p className={`text-sm ${textMutedOnCanvas}`}>
        {read.claims.agentHours.state === "unknown" && read.claims.agentHours.detail !== null ? (
          <span data-claim="unknown" data-figure="agentHours">
            {read.claims.agentHours.detail}
          </span>
        ) : (
          <Claimed claim={read.claims.agentHours} figure="agentHours" value={read.checkpoint}>
            {(at) => (
              <>
                Agent hours of each tree, <Period from={at} to={read.asOf} />.
              </>
            )}
          </Claimed>
        )}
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
        <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>Done</h2>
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
        <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>Not merged</h2>
        <Claimed
          block
          claim={read.claims.openPulls}
          figure="openPulls"
          quiet
          value={read.notMerged}
        >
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
                          <PullLink {...pull} />
                          {pull.hold && <span className={textMutedOnCanvas}> · {pull.hold}</span>}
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

const countingNotes = [
  "A merge counts under the issue it belongs to now, even if it belonged to another issue when it merged.",
  "An issue that inherits its priority is not counted under Should move.",
];

export function OverviewView({
  onMore,
  read,
  projectName,
  inProject = false,
  selected = false,
  onCheckpoint,
}: {
  onMore: () => void;
  read: OverviewRead;
  projectName?: string;
  inProject?: boolean;
  selected?: boolean;
  onCheckpoint?: (since: string | null) => void;
}): ReactNode {
  const { claims } = read;
  const shown: Coverage[] = [
    claims.merged,
    claims.finished,
    claims.openPulls,
    claims.counts,
    claims.shouldMove,
    claims.agentHours,
  ];
  const gaps = pageGaps(shown);
  const notes = gaps.filter((gap) => countingNotes.includes(gap));
  const notices = gaps.filter(
    (gap) => !countingNotes.includes(gap) && !gap.startsWith("Issues as of ")
  );
  const Heading = inProject ? "h2" : "h1";
  const stale = notices.find((notice) => notice.startsWith("The issue data is out of date"));
  const otherNotices = notices.filter((notice) => notice !== stale);
  return (
    <section aria-label="Overview" data-overview-ready="">
      <header className="mb-4 flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <Heading className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>Overview</Heading>
          <p className={`text-sm ${textMutedOnCanvas}`} data-overview-period="">
            {projectName && <>{projectName} · </>}
            <Period from={read.checkpoint} to={read.asOf} />
          </p>
        </div>
        {onCheckpoint && (
          <CheckpointControl
            at={read.checkpoint}
            end={read.asOf}
            selected={selected}
            apply={onCheckpoint}
          />
        )}
      </header>
      <StateCards read={read} said={gaps} />
      {claims.counts.through !== null && (
        <p className={`mt-3 text-sm ${textMutedOnCanvas}`}>
          Issues as of <UtcTime at={claims.counts.through} />.
          {claims.openPulls.state !== "unknown" && " Pull requests are read when the page loads."}
        </p>
      )}
      {stale && (
        <p
          className={`mt-3 rounded-md border px-3 py-2 text-sm ${calloutWarningBg} ${calloutWarningBorder} ${calloutWarningText}`}
          role="alert"
        >
          {stale}
        </p>
      )}
      {otherNotices.length > 0 && (
        <p className={`mt-2 text-sm ${textMutedOnCanvas}`} data-gaps={otherNotices.length}>
          {otherNotices.join(" ")}
        </p>
      )}
      {notes.length > 0 && (
        <details className={`mt-2 text-sm ${textMutedOnCanvas}`}>
          <summary className="cursor-pointer">How these are counted</summary>
          <ul className="ml-4 mt-1 list-disc">
            {notes.map((note) => (
              <li key={note}>{note}</li>
            ))}
          </ul>
        </details>
      )}
      <IssueRows onMore={onMore} read={read} />
      <Lists onMore={onMore} read={read} />
    </section>
  );
}

export function OverviewPage({ project: projectTab }: { project?: string } = {}): ReactNode {
  useDocumentTitle("Overview · Dispatch", projectTab === undefined);
  const { data, error, isError, isPending, project, refetch } = useOverviewRead(projectTab);
  const params = useAddressParams();
  const update = useAddressUpdate();
  const projects = useQuery({
    ...projectsQuery(),
    enabled: projectTab === undefined && project !== "",
  });
  const projectName =
    projectTab === undefined
      ? (projects.data?.find((candidate) => candidate.key === project)?.name ?? project)
      : undefined;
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
  return (
    <OverviewView
      inProject={projectTab !== undefined}
      onCheckpoint={(since) =>
        update((current) => {
          if (since === null) current.delete("since");
          else current.set("since", since);
          return current;
        })
      }
      onMore={() => void refetch()}
      {...(projectName === undefined ? {} : { projectName })}
      read={data}
      selected={params.has("since")}
    />
  );
}
