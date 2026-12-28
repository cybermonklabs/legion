import type { HandoffHistoryPage } from "@legion/contracts/dispatch-api";
import { type InfiniteData, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { apiErrorMessage } from "../../../api/client";
import { type PageRead, usePageRead } from "../../../api/page-error";
import { handoffHistoryQuery } from "../../../api/queries";
import type { HandoffSummary } from "../../../api/types";
import { Timestamp } from "../../../components/list/age";
import { useErrorControl } from "../../../components/PageError";
import { QueryError } from "../../../components/QueryError";
import { RefreshFailed } from "../../../components/RefreshFailed";
import { nextPageRead, readOut } from "../../../components/read-button";
import { compareTimestamps } from "../../../lib/timestamps";
import { HandoffFields, handoffQuery } from "../../conversation/HandoffFields";
import { AgentName } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { ANSWER_LINES, THREADS_WORDS } from "../page-words";
import { ShowNext } from "./ShowNext";
import { THREADS_PAGE } from "./thread-reads";

export const HANDOFF_PARAM = "handoff";

const HANDOFF_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function HandoffLinks({
  issueKey,
  onOpen,
  onToggle,
  open,
}: {
  readonly issueKey: string;
  readonly onOpen: (link: HTMLAnchorElement) => void;
  readonly onToggle: (open: boolean) => void;
  readonly open: boolean;
}): ReactNode {
  return (
    <details onToggle={(event) => onToggle(event.currentTarget.open)} open={open}>
      <summary>{THREADS_WORDS.handoffs}</summary>
      <HandoffVersions issueKey={issueKey} key={issueKey} onOpen={onOpen} open={open} />
    </details>
  );
}

function compareVersions(first: HandoffSummary, second: HandoffSummary): number {
  return (
    compareTimestamps(second.created_at, first.created_at) ||
    (first.id === second.id ? 0 : first.id > second.id ? -1 : 1)
  );
}

interface HandoffReveal {
  readonly data: InfiniteData<HandoffHistoryPage> | undefined;
  readonly versions: readonly HandoffSummary[];
  readonly remaining: number;
  readonly requested: number;
}

function revealHandoffs(
  data: InfiniteData<HandoffHistoryPage>,
  previouslyRevealed: readonly HandoffSummary[],
  requested: number
): HandoffReveal {
  const fresh = data.pages.flatMap((page) => page.handoffs ?? []);
  const read = new Set(fresh.map((version) => version.id));
  const kept = previouslyRevealed.filter((version) => !read.has(version.id));
  const known = kept.length === 0 ? fresh : [...fresh, ...kept].sort(compareVersions);
  const oldestRevealed = previouslyRevealed.at(-1);
  const alreadyRevealed =
    oldestRevealed === undefined
      ? (data.pages[0]?.handoffs?.length ?? 0)
      : known.filter((version) => compareVersions(version, oldestRevealed) <= 0).length;
  const buffered = known.length - alreadyRevealed;
  const page = data.pages.at(-1);
  const complete = buffered >= requested || page?.before == null;
  const shown = alreadyRevealed + (complete ? Math.min(buffered, requested) : 0);
  const boundary = fresh.at(-1);
  const heldPastBoundary =
    boundary === undefined
      ? 0
      : kept.filter((version) => compareVersions(version, boundary) > 0).length;
  return {
    data,
    versions: known.slice(0, shown),
    remaining: known.length - shown + Math.max(0, (page?.remaining ?? 0) - heldPastBoundary),
    requested: complete ? 0 : requested,
  };
}

function HandoffVersions({
  issueKey,
  onOpen,
  open,
}: {
  readonly issueKey: string;
  readonly onOpen: (link: HTMLAnchorElement) => void;
  readonly open: boolean;
}): ReactNode {
  const options = handoffHistoryQuery(issueKey, THREADS_PAGE);
  const history = useInfiniteQuery({ ...options, enabled: open });
  const read = usePageRead(options.queryKey, history);
  const { data, fetchNextPage, hasNextPage, isFetchingNextPage, isFetchNextPageError } = history;
  const out = readOut(read);
  const [lastPagingFailure, setLastPagingFailure] = useState(false);
  // A fetch changes the query's direction before it answers. Keep the last error on its control.
  const pagingFailed = read.kind === "old" && (out ? lastPagingFailure : isFetchNextPageError);
  if (pagingFailed !== lastPagingFailure) setLastPagingFailure(pagingFailed);
  const refreshFailed = read.kind === "old" && !pagingFailed;
  const failed = read.replaced || read.kind === "old";
  const [revealed, setRevealed] = useState<HandoffReveal>({
    data: undefined,
    versions: [],
    remaining: 0,
    requested: 0,
  });
  const { remaining, requested, versions } = revealed;
  if (data !== undefined && data !== revealed.data) {
    setRevealed(revealHandoffs(data, versions, requested));
  }
  useEffect(() => {
    if (open && requested > 0 && hasNextPage && !out && !failed) {
      void fetchNextPage({ cancelRefetch: false });
    }
  }, [failed, fetchNextPage, hasNextPage, open, out, requested]);
  if (!open) return null;
  if (data === undefined || read.replaced) {
    return <HandoffsUnread message={ANSWER_LINES.handoffs_unreadable} read={read} />;
  }
  if (versions.length === 0 && !refreshFailed) return <p>{THREADS_WORDS.handoffs_empty}</p>;
  return (
    <>
      {refreshFailed ? <RefreshFailed reads={[read]} what="handoffs" /> : null}
      {versions.length > 0 ? (
        <ul className="space-y-2">
          {versions.map((handoff) => (
            <li key={handoff.id}>
              <Link
                className="underline"
                onClick={(event) => {
                  if (
                    event.button === 0 &&
                    !event.metaKey &&
                    !event.ctrlKey &&
                    !event.altKey &&
                    !event.shiftKey &&
                    !event.defaultPrevented
                  ) {
                    onOpen(event.currentTarget);
                  }
                }}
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
      ) : null}
      {pagingFailed ? <p role="status">{THREADS_WORDS.handoffs_page_failed}</p> : null}
      <ShowNext
        busy={readOut(nextPageRead(history)) || (requested > 0 && !failed)}
        error={pagingFailed ? read.error : undefined}
        held={refreshFailed || (out && !isFetchingNextPage)}
        left={remaining}
        onShow={() => {
          const next =
            requested === 0
              ? revealHandoffs(data, versions, Math.min(THREADS_PAGE, remaining))
              : revealed;
          if (next !== revealed) setRevealed(next);
          if (pagingFailed && next.requested > 0) {
            void fetchNextPage({ cancelRefetch: false });
          }
        }}
      />
    </>
  );
}

function HandoffsUnread({
  message,
  read,
}: {
  readonly message: string;
  readonly read: PageRead;
}): ReactNode {
  const control = useErrorControl([read]);
  return read.replaced ? (
    <div data-failed-read="">
      <QueryError
        error={read.error}
        message={read.kind === "refused" ? apiErrorMessage(read.error, message) : message}
        onRetry={() => void read.refetch()}
        reads={[read]}
        retryLabel={THREADS_WORDS.handoffs_retry}
        retryRef={control}
      />
    </div>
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
  const options = handoffQuery(handoffId);
  const query = useQuery({ ...options, enabled: named });
  const read = usePageRead(options.queryKey, query);
  const handoff = !read.replaced && query.data?.issue_key === issueKey ? query.data : undefined;
  const shownId = handoff?.id;
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (shownId !== undefined && addressActs?.current?.signal.aborted !== true) {
      heading.current?.focus();
    }
  }, [addressActs, shownId]);
  if (named && (query.data === undefined || read.replaced)) {
    return <HandoffsUnread message={ANSWER_LINES.handoff_unreadable} read={read} />;
  }
  if (handoff === undefined) return <p>{THREADS_WORDS.handoff_missing}</p>;
  return (
    <article aria-current="true" className="min-w-0 space-y-2" data-thread-handoff={handoff.id}>
      <h2 ref={heading} tabIndex={-1} {...{ elementtiming: "issue-panel-content" }}>
        {handoffTitle(handoff.phase, handoff.version)}
      </h2>
      <RefreshFailed reads={[read]} what="this handoff" />
      <p className="flex flex-wrap gap-2 text-xs">
        <AgentName actor={handoff.author} inline />
        <Timestamp at={handoff.created_at} />
      </p>
      <HandoffFields handoffId={handoff.id} id={`handoff-fields-${handoff.id}`} />
    </article>
  );
}
