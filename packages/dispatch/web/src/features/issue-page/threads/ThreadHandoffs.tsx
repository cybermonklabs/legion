import { Button } from "@legion/design/ui";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useEffect, useRef } from "react";
import { Link } from "react-router-dom";

import { ApiError } from "../../../api/client";
import { handoffHistoryQuery } from "../../../api/queries";
import { Timestamp } from "../../../components/list/age";
import { HandoffFields, handoffQuery } from "../../conversation/HandoffFields";
import { AgentName } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { THREADS_WORDS } from "../page-words";
import { ShowNext } from "./ShowNext";
import { THREADS_PAGE } from "./thread-reads";

export const HANDOFF_PARAM = "handoff";

const HANDOFF_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function HandoffLinks({
  issueKey,
  onToggle,
  open,
}: {
  readonly issueKey: string;
  readonly onToggle: (open: boolean) => void;
  readonly open: boolean;
}): ReactNode {
  return (
    <details onToggle={(event) => onToggle(event.currentTarget.open)} open={open}>
      <summary>{THREADS_WORDS.handoffs}</summary>
      {open ? <HandoffVersions issueKey={issueKey} /> : null}
    </details>
  );
}

function HandoffVersions({ issueKey }: { readonly issueKey: string }): ReactNode {
  const history = useInfiniteQuery(handoffHistoryQuery(issueKey, THREADS_PAGE));
  if (history.data === undefined) return <HandoffsUnread read={history} />;
  const versions = history.data.pages.flatMap((page) => page.handoffs ?? []);
  const remaining = history.data.pages.at(-1)?.remaining ?? 0;
  if (versions.length === 0) return <p>{THREADS_WORDS.handoffs_empty}</p>;
  return (
    <>
      <ul className="space-y-2">
        {versions.map((handoff) => (
          <li key={handoff.id}>
            <Link
              className="underline"
              to={{
                pathname: buildIssuePath({ key: issueKey, kind: "threads" }),
                search: new URLSearchParams({ [HANDOFF_PARAM]: handoff.id }).toString(),
              }}
            >
              {handoffTitle(handoff.phase, handoff.version)}
            </Link>
          </li>
        ))}
      </ul>
      {history.isFetchNextPageError ? (
        <p role="status">{THREADS_WORDS.handoffs_page_failed}</p>
      ) : null}
      <ShowNext
        busy={history.isFetchingNextPage}
        held={history.isFetching && !history.isFetchingNextPage}
        left={remaining}
        onShow={() => void history.fetchNextPage({ cancelRefetch: false })}
      />
    </>
  );
}

function HandoffsUnread({
  read,
}: {
  readonly read: { readonly isError: boolean; readonly refetch: () => unknown };
}): ReactNode {
  return read.isError ? (
    <Button onClick={() => void read.refetch()} variant="secondary-compact">
      {THREADS_WORDS.handoffs_retry}
    </Button>
  ) : (
    <p role="status">{THREADS_WORDS.handoffs_loading}</p>
  );
}

function handoffTitle(phase: string, version: number): string {
  return `${phase} ${THREADS_WORDS.handoff_version} ${version}`;
}

export function ThreadHandoff({
  addressActs,
  handoffId,
  issueKey,
}: {
  readonly addressActs?: RefObject<AbortController | undefined> | undefined;
  readonly handoffId: string;
  readonly issueKey: string;
}): ReactNode {
  const named = HANDOFF_ID.test(handoffId);
  const read = useQuery({ ...handoffQuery(handoffId), enabled: named });
  const handoff = read.data?.issue_key === issueKey ? read.data : undefined;
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (handoff !== undefined && addressActs?.current?.signal.aborted !== true) {
      heading.current?.focus();
    }
  }, [addressActs, handoff]);
  const absent = read.error instanceof ApiError && read.error.status === 404;
  if (named && read.data === undefined && !absent) return <HandoffsUnread read={read} />;
  if (handoff === undefined) return <p>{THREADS_WORDS.handoff_missing}</p>;
  return (
    <article aria-current="true" className="min-w-0 space-y-2" data-thread-handoff={handoff.id}>
      <h2 ref={heading} tabIndex={-1} {...{ elementtiming: "issue-panel-content" }}>
        {handoffTitle(handoff.phase, handoff.version)}
      </h2>
      <p className="flex flex-wrap gap-2 text-xs">
        <AgentName actor={handoff.author} inline />
        <Timestamp at={handoff.created_at} />
      </p>
      <HandoffFields handoffId={handoff.id} id={`handoff-fields-${handoff.id}`} />
    </article>
  );
}
