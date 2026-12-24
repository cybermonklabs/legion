import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { handoffsQuery } from "../../../api/queries";
import { HandoffFields } from "../../conversation/HandoffFields";
import { placeInView } from "../../doc/readers-place";
import { AgentName } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { Timestamp } from "../../refs/Timestamp";
import { THREADS_WORDS } from "../page-words";

export function HandoffLinks({ issueKey }: { readonly issueKey: string }): ReactNode {
  const [opened, setOpened] = useState(false);
  return (
    <details
      onToggle={(event) => {
        if (event.currentTarget.open) setOpened(true);
      }}
    >
      <summary>{THREADS_WORDS.handoffs}</summary>
      {opened ? <HandoffVersions issueKey={issueKey} /> : null}
    </details>
  );
}

function HandoffVersions({ issueKey }: { readonly issueKey: string }): ReactNode {
  const handoffs = useQuery(handoffsQuery(issueKey));
  if (handoffs.isPending) return <p role="status">{THREADS_WORDS.handoffs_loading}</p>;
  if (handoffs.isError) {
    return (
      <button onClick={() => void handoffs.refetch()} type="button">
        {THREADS_WORDS.handoffs_retry}
      </button>
    );
  }
  if (handoffs.data.length === 0) return <p>{THREADS_WORDS.handoffs_empty}</p>;
  return (
    <ul className="space-y-2">
      {handoffs.data.map((handoff) => (
        <li key={handoff.id}>
          <Link
            className="underline"
            to={buildIssuePath({ handoffId: handoff.id, key: issueKey, kind: "handoff" })}
          >
            {handoffTitle(handoff.phase, handoff.version)}
          </Link>
        </li>
      ))}
    </ul>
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
  const handoffs = useQuery(handoffsQuery(issueKey));
  const handoff = handoffs.data?.find((entry) => entry.id === handoffId);
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    const target = heading.current;
    if (handoff !== undefined && target !== null && addressActs?.current?.signal.aborted !== true) {
      placeInView(target, { block: "nearest" });
      target.focus({ preventScroll: true });
    }
  }, [addressActs, handoff]);
  if (handoffs.isPending) return <p role="status">{THREADS_WORDS.handoffs_loading}</p>;
  if (handoffs.isError) {
    return (
      <button onClick={() => void handoffs.refetch()} type="button">
        {THREADS_WORDS.handoffs_retry}
      </button>
    );
  }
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
