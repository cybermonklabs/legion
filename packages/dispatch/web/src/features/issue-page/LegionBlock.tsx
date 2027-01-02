import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Fragment, type ReactNode, useEffect, useRef } from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueStepsQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { useRetryHandOff } from "../../hooks/useFocusHandOff";
import { pageFailedText } from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { useReadFailure } from "../refs/reference-target";
import { DetailsErrorLine, retryRead } from "./details-error";
import { TimeValue } from "./history-entries";
import { type LegionPlacePart, legionBlockOf, waitReadsDocuments } from "./legion-block";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { ROW_LINK } from "./row-references";

const LEGION = CONTROL_LABELS.legion;

const BETWEEN = " · ";

function PlacePart({ part }: { part: LegionPlacePart }): ReactNode {
  switch (part.kind) {
    case "at_work":
      return <span {...pageChrome}>{LEGION.at_work}</span>;
    case "line":
      return (
        <span>
          <span {...authorText}>{part.place}</span>
          <span {...pageChrome}>{`${part.ending} ${LEGION.place_of} `}</span>
          <span {...authorText}>{part.length}</span>
          <span {...pageChrome}> {LEGION.in_line}</span>
        </span>
      );
    case "waits_on_person":
      return (
        <span>
          {part.href === null ? (
            <span {...pageChrome}>{LEGION.waits_on_person}</span>
          ) : (
            <Link
              className={`dispatch-inline-link ${ROW_LINK} ${pageInkText}`}
              to={part.href}
              {...pageChrome}
            >
              {LEGION.waits_on_person}
            </Link>
          )}
          {part.members.length === 0 ? null : (
            <span className={pageQuietText} data-legion-wait="">
              {part.members.map((member, index) => (
                // biome-ignore lint/suspicious/noArrayIndexKey: two members can hold one text, so a member's place is its identity
                <Fragment key={index}>
                  {index === 0 ? " " : BETWEEN}
                  <span {...authorText}>{member}</span>
                </Fragment>
              ))}
            </span>
          )}
        </span>
      );
    case "past_review":
      return <span {...pageChrome}>{LEGION.past_review}</span>;
    case "not_started":
      return <span {...pageChrome}>{LEGION.not_started}</span>;
    case "waits_for":
      return (
        <span>
          <span {...pageChrome}>{LEGION.waits_for} </span>
          {part.keys.map((key, index) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: the daemon can name a key twice, so a key's place is its identity
            <Fragment key={index}>
              {index === 0 ? null : ", "}
              <span {...authorText}>{key}</span>
            </Fragment>
          ))}
        </span>
      );
  }
}

export function LegionBlock({ issueKey }: { issueKey: string }): ReactNode {
  const read = legionIssueQuery(issueKey);
  const query = useQuery(read);
  const failure = useReadFailure(read.queryKey, query);
  const documents = useQuery({
    enabled: waitReadsDocuments(query.data),
    queryFn: () => api.listArtifacts(issueKey),
    queryKey: ["artifacts", issueKey],
  });
  const heading = useRef<HTMLHeadingElement>(null);
  const retry = useRetryHandOff(() => heading.current);
  const block =
    query.data === undefined ? null : legionBlockOf(query.data, issueKey, documents.data);
  if (block === null && failure === undefined) return null;
  return (
    <section
      aria-label={LEGION.heading}
      className="flex min-w-0 flex-col gap-1"
      data-testid="legion-block"
    >
      <h2
        className={`text-sm font-semibold outline-none ${pageInkText}`}
        ref={heading}
        tabIndex={-1}
        {...pageChrome}
      >
        {LEGION.heading}
      </h2>
      {block === null ? null : (
        <>
          <p className={`text-sm ${pageInkText}`} data-legion-line="phase">
            <span className="font-semibold" {...pageChrome}>
              {block.phase}
            </span>{" "}
            <span className={pageMutedText} {...pageChrome}>
              {block.since.before ? LEGION.since_before : LEGION.since}
            </span>{" "}
            <TimeValue at={block.since.at} />
          </p>
          {block.roles.length === 0 ? null : (
            <ul className={`flex min-w-0 flex-col text-sm ${pageInkText}`}>
              {block.roles.map((role) => (
                <li className="min-w-0 [overflow-wrap:anywhere]" key={role.name}>
                  <span {...(role.own ? authorText : pageChrome)}>{role.name}</span>{" "}
                  <span className={pageMutedText} {...pageChrome}>
                    {role.state}
                  </span>
                </li>
              ))}
            </ul>
          )}
          {block.place.length === 0 ? null : (
            <p
              className={`min-w-0 text-sm [overflow-wrap:anywhere] ${pageInkText}`}
              data-legion-line="place"
            >
              {block.place.map((part, index) => (
                <Fragment key={part.kind}>
                  {index === 0 ? null : BETWEEN}
                  <PlacePart part={part} />
                </Fragment>
              ))}
            </p>
          )}
          {block.read === null ? null : (
            <p
              className={`text-xs ${block.read.failed ? pageFailedText : pageQuietText}`}
              data-legion-line="read"
            >
              <span {...pageChrome}>
                {block.read.failed ? LEGION.read_failed.before : LEGION.read_at}
              </span>{" "}
              <TimeValue at={block.read.at} />
              {block.read.failed ? <span {...pageChrome}> {LEGION.read_failed.after}</span> : null}
            </p>
          )}
        </>
      )}
      {failure === undefined ? null : (
        <DetailsErrorLine
          error={failure.error}
          failure={query.errorUpdateCount}
          message={ANSWER_LINES.legion_unreadable}
          onRetry={retryRead(query)}
          {...retry}
          retrying={query.fetchStatus !== "idle"}
        />
      )}
    </section>
  );
}

export function LegionRunsFollower({ issueKey }: { issueKey: string }): null {
  const queryClient = useQueryClient();
  const revision = useQuery({
    ...legionIssueQuery(issueKey),
    select: (answer) => answer.runs_revision,
  }).data;
  const seen = useRef<{ readonly issue: string; readonly revision: number } | undefined>(undefined);
  useEffect(() => {
    if (revision === undefined) return;
    const last = seen.current;
    seen.current = { issue: issueKey, revision };
    if (last === undefined || last.issue !== issueKey || last.revision === revision) return;
    refreshQueries(queryClient, [{ exact: true, queryKey: issueStepsQuery(issueKey).queryKey }]);
  }, [issueKey, queryClient, revision]);
  return null;
}
