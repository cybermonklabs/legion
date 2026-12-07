import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { readerOf } from "../../api/read-purpose";
import { useReadRetry } from "../../api/read-retry";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { LabelPill } from "../../components/Pill";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { capabilityLabel } from "../conversation/delivery";
import { AgentName } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { ReferenceHostIs } from "../refs/reference-host";
import { standsFailed } from "../refs/reference-target";
import { Timestamp } from "../refs/Timestamp";
import { useDocumentTitle } from "../shell/useDocumentTitle";

/** Every broadcast this Dispatch has sent, newest first, so one sent minutes ago is reachable
 *  again after the sender navigated away from it. */
export function BroadcastsPage(): ReactNode {
  useDocumentTitle("Broadcasts · Dispatch");
  const queryKey = ["broadcast", "list"];
  const broadcasts = useQuery({
    queryFn: (context) => readerOf(context).listBroadcasts(),
    queryKey,
  });
  // A read that failed holding no answer keeps its failure, named by the last error it saw,
  // while it is read again (`standsFailed`, `useReadRetry`).
  const { error } = useReadRetry(broadcasts, queryKey);

  if (broadcasts.isError || standsFailed(broadcasts)) {
    return (
      <p className={dangerText}>
        Could not load broadcasts: {error instanceof Error ? error.message : "network error"}
      </p>
    );
  }
  if (broadcasts.isPending) return <LoadingSkeleton label="Loading broadcasts" />;

  return (
    <section aria-label="Broadcasts">
      <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
        <Link className={`text-sm ${linkText} ${linkHoverText}`} to="/agents">
          ← Agents
        </Link>
        <h1 className={`mt-1 text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Broadcasts
        </h1>
        <p className={`mt-1 text-sm ${textMutedOnCanvas}`}>
          One message sent to many agents, and how each of them answered.
        </p>
      </header>
      {broadcasts.data.length === 0 ? (
        <EmptyState
          label="Broadcasts empty state"
          message="No broadcast has been sent from Dispatch yet."
        />
      ) : (
        <ul className="space-y-3">
          {broadcasts.data.map((sent) => (
            <li className={`rounded-xl border ${card} ${borderDefault}`} key={sent.id}>
              {/* The sender is drawn by `AgentName`, whose name links to its live conversation,
                  so it sits above the row's link rather than inside it: one link never holds
                  another. A long name wraps rather than widening the row. */}
              <p className={`min-w-0 break-words px-3 pt-3 text-xs ${textMutedOnCanvas}`}>
                <AgentName actor={sent.author} />
              </p>
              {/* Below 1280 px, where a pointer of the device is coarse, the unlayered touch
                  rule in `styles.css` makes the link `inline-flex` with centred items, overriding
                  `block` and `items-*`. The row stacks its two lines explicitly and each
                  stretches to the row's width. */}
              <ReferenceHostIs host="control">
                <Link
                  className="flex w-full flex-col px-3 pt-1 pb-3"
                  to={`/agents/broadcasts/${sent.id}`}
                >
                  <p
                    className={`flex flex-wrap items-center gap-2 self-stretch text-xs ${textMutedOnCanvas}`}
                  >
                    <LabelPill>{capabilityLabel(sent.delivery)}</LabelPill>
                    <Timestamp at={sent.created_at} />
                    <span>
                      {sent.replies} of {sent.recipients} answered
                    </span>
                  </p>
                  {/* No `source`: why a broadcast is no record is the reading list's
                      `broadcasts-list-body` (`DISPATCH_READING_SURFACES`). */}
                  <MarkdownPreview
                    className={`mt-1 self-stretch text-sm ${textPrimaryOnCanvas}`}
                    fullTitle
                    lines={1}
                    markdown={sent.body}
                    surface="broadcasts-list-body"
                    tree={sent.body_tree}
                  />
                </Link>
              </ReferenceHostIs>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
