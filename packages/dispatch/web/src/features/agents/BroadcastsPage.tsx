import { EmptyState } from "@legion/design/components/EmptyState";
import { LabelPill } from "@legion/design/components/Pill";
import { Row, RowGrid, RowMetadata, RowState, RowWords } from "@legion/design/components/Row";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "@legion/design/theme/shell-classes";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { capabilityLabel } from "../conversation/delivery";
import { AgentName } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { ReferenceHostIs } from "../refs/reference-host";
import { Timestamp } from "../refs/Timestamp";
import { useDocumentTitle } from "../shell/useDocumentTitle";

/** Every broadcast this Dispatch has sent, newest first, so one sent minutes ago is reachable
 *  again after the sender navigated away from it. */
export function BroadcastsPage(): ReactNode {
  useDocumentTitle("Broadcasts · Dispatch");
  const broadcasts = useQuery({
    queryFn: () => api.listBroadcasts(),
    queryKey: ["broadcast", "list"],
  });

  if (broadcasts.isPending) return <LoadingSkeleton label="Loading broadcasts" />;
  if (broadcasts.isError) {
    return (
      <p className={dangerText}>
        Could not load broadcasts:{" "}
        {broadcasts.error instanceof Error ? broadcasts.error.message : "network error"}
      </p>
    );
  }

  return (
    <section aria-label="Broadcasts">
      <header className={`mb-6 border-b pb-4 ${borderDefault}`}>
        <Link className={`type-body ${linkText} ${linkHoverText}`} to="/agents">
          ← Agents
        </Link>
        <h1 className={`mt-1 type-title font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Broadcasts
        </h1>
        <p className={`mt-1 type-body ${textMutedOnCanvas}`}>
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
            <li className={`rounded-card border ${card} ${borderDefault}`} key={sent.id}>
              <Row>
                <RowGrid className="p-3">
                  <RowMetadata
                    className={`relative order-last pointer-events-none type-meta ${textMutedOnCanvas}`}
                  >
                    <span className="pointer-events-auto">
                      <AgentName actor={sent.author} />
                    </span>
                    <span id={`broadcast-${sent.id}-mode`}>
                      <LabelPill>{capabilityLabel(sent.delivery)}</LabelPill>
                    </span>
                    <span id={`broadcast-${sent.id}-time`}>
                      <Timestamp at={sent.created_at} className="pointer-events-auto" ownStop />
                    </span>
                  </RowMetadata>
                  <RowState className={`pointer-events-none type-meta ${textMutedOnCanvas}`}>
                    <span id={`broadcast-${sent.id}-answered`}>
                      {sent.replies} of {sent.recipients} answered
                    </span>
                  </RowState>
                  {/* Isolation and grid paint order keep the independent sender above the hit area. */}
                  <RowWords className="isolate">
                    <ReferenceHostIs host="control">
                      <Link
                        aria-labelledby={`broadcast-${sent.id}-mode broadcast-${sent.id}-time broadcast-${sent.id}-answered broadcast-${sent.id}-body`}
                        className="block min-w-0 after:absolute after:inset-0 after:content-['']"
                        to={`/agents/broadcasts/${sent.id}`}
                      >
                        {/* A broadcast has no record of its own for reference resolution. */}
                        <span id={`broadcast-${sent.id}-body`}>
                          <MarkdownPreview
                            className={`type-body ${textPrimaryOnCanvas}`}
                            fullTitle
                            lines={1}
                            markdown={sent.body}
                            surface="broadcasts-list-body"
                            tree={sent.body_tree}
                          />
                        </span>
                      </Link>
                    </ReferenceHostIs>
                  </RowWords>
                </RowGrid>
              </Row>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
