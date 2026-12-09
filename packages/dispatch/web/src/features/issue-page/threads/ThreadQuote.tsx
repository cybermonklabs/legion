import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import type { IssueDetails } from "../../../api/types";
import { pageMutedText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../../issue/text-marks";
import { documentItemPath, issueArtifactItemPath } from "../../refs/routes";
import { THREADS_WORDS } from "../page-words";
import { RowText } from "../RowText";
import { ROW_LINK } from "../row-references";
import { THREADS_CONTROL_START } from "./thread-controls";
import type { ThreadRecord } from "./thread-records";

/** The live and original document addresses use the same route builders as the margin. */
export function recordDocument(record: ThreadRecord, issue: IssueDetails) {
  const anchor = record.kind === "message" ? undefined : record.root.anchor;
  const artifact =
    anchor == null ? undefined : issue.artifacts?.find((one) => one.id === anchor.artifact_id);
  const item = {
    id: record.root.id,
    kind: record.kind === "ask" ? ("ask" as const) : ("comment" as const),
  };
  return {
    name: artifact?.name,
    current:
      artifact === undefined || anchor?.block_deleted === true
        ? undefined
        : documentItemPath(artifact, item),
    original:
      artifact === undefined || anchor == null
        ? undefined
        : issueArtifactItemPath(issue.key, artifact.slug, anchor.version, item),
    changed: anchor?.orphaned === true && anchor.block_deleted === false,
  };
}

/** A quote keeps six rendered lines, then offers its whole text. The document and expansion
 * are separate groups below it. A deleted block names its document but offers no live link. The
 * quote is drawn from the reading the read sent of it (`ThreadRecord.quoteTree`), and read on the
 * page only where an older server sent none. */
export function ThreadQuote({
  conversation,
  issue,
  record,
}: {
  readonly conversation: string | undefined;
  readonly issue: IssueDetails;
  readonly record: ThreadRecord;
}): ReactNode {
  const [whole, setWhole] = useState(false);
  const [long, setLong] = useState(false);
  const quote = useRef<HTMLQuoteElement>(null);
  const measure = useCallback(() => {
    const element = quote.current;
    if (element !== null && !whole) setLong(element.scrollHeight > element.clientHeight + 1);
  }, [whole]);
  useLayoutEffect(() => {
    measure();
    const element = quote.current;
    if (element === null) return;
    const resize = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    resize?.observe(element);
    window.addEventListener("resize", measure);
    return () => {
      resize?.disconnect();
      window.removeEventListener("resize", measure);
    };
  }, [measure]);
  if (!record.onText || record.quote === undefined) return null;
  const document = recordDocument(record, issue);
  return (
    <div className="min-w-0 space-y-1">
      <blockquote
        className={`relative pl-7 text-sm leading-5 before:absolute before:inset-y-0 before:left-0 before:w-0.5 before:rounded before:bg-page-hair ${whole ? "" : "line-clamp-6"} ${pageMutedText}`}
        data-thread-quote=""
        ref={quote}
        {...authorText}
      >
        <RowText
          markdown={record.quote}
          onRedrawn={measure}
          pictureRuns="side-by-side"
          referenceStyle="full"
          tabStops
          tree={record.quoteTree}
        />
      </blockquote>
      <div
        className={`ml-7 flex min-w-0 flex-wrap items-center gap-x-2 text-xs ${pageMutedText}`}
        data-thread-quote-links=""
      >
        {document.name === undefined ? null : document.current === undefined ? (
          <span {...pageChrome}>
            {THREADS_WORDS.row_in} <span {...authorText}>{document.name}</span>
          </span>
        ) : (
          <span>
            <span {...pageChrome}>{THREADS_WORDS.row_in} </span>
            <Link className={ROW_LINK} to={document.current} {...authorText}>
              {document.name}
            </Link>
          </span>
        )}
        {document.changed ? (
          <>
            <span {...pageChrome}>{THREADS_WORDS.row_states.changed}</span>
            {document.original === undefined ? null : (
              <Link className={ROW_LINK} to={document.original} {...pageChrome}>
                {THREADS_WORDS.original_text}
              </Link>
            )}
          </>
        ) : null}
        {conversation === undefined ? null : (
          <Link
            className={`${ROW_LINK} ${pageMutedText}`}
            data-thread-node-link=""
            to={conversation}
            {...pageChrome}
          >
            {THREADS_WORDS.open_in_conversation}
          </Link>
        )}
        {!long && !whole ? null : (
          <div className="basis-full">
            <button
              aria-expanded={whole}
              className={THREADS_CONTROL_START}
              onClick={() => setWhole((value) => !value)}
              type="button"
              {...pageChrome}
            >
              {whole ? THREADS_WORDS.fewer_quote : THREADS_WORDS.whole_quote}
            </button>
          </div>
        )}
      </div>
    </div>
  );
}
