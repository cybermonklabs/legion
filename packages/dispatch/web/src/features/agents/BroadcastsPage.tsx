import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { PageHeader } from "../../components/PageHeader";
import { LabelPill } from "../../components/Pill";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, card, dangerText, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { capabilityLabel } from "../conversation/delivery";
import { AgentName } from "../refs/AgentName";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { ReferenceHostIs } from "../refs/reference-host";
import { WHOLE_TEXT } from "../refs/task-comments";
import { useDocumentTitle } from "../shell/useDocumentTitle";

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

  const { rows, total } = broadcasts.data;
  return (
    <section aria-label="Broadcasts">
      <PageHeader back={{ to: "/agents", words: "Agents" }} title="Broadcasts">
        <p className={`mt-1 text-sm ${textMutedOnCanvas}`}>
          One message sent to many agents, and how each of them answered.
        </p>
      </PageHeader>
      {rows.length === 0 ? (
        <EmptyState
          label="Broadcasts empty state"
          message="No broadcast has been sent from Dispatch yet."
        />
      ) : (
        <ul className="space-y-3">
          {rows.map((sent) => (
            <li className={`rounded-lg border ${card} ${borderDefault}`} key={sent.id}>
              {}
              <p className={`min-w-0 break-words px-3 pt-3 text-xs ${textMutedOnCanvas}`}>
                <AgentName actor={sent.author} />
              </p>
              {}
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
                  {}
                  <MarkdownPreview
                    taskComments={WHOLE_TEXT}
                    className={`mt-1 self-stretch text-sm ${textPrimaryOnCanvas}`}
                    fullTitle
                    lines={1}
                    markdown={sent.body}
                    surface="broadcasts-list-body"
                    tree={sent.body_tree}
                    wholeText
                  />
                </Link>
              </ReferenceHostIs>
            </li>
          ))}
        </ul>
      )}
      {total > rows.length ? (
        <p className={`mt-3 text-sm ${textMutedOnCanvas}`}>
          {`These are the newest ${rows.length} of ${total} broadcasts.`}
        </p>
      ) : null}
    </section>
  );
}
