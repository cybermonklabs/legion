import type { DispatchEvent } from "@legion/contracts";
import { isEventType } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { issueArtifactsQuery, issueQuery } from "../../api/queries";
import { linkText } from "../../theme/shell-classes";
import { DeliveryRecipient } from "../conversation/DeliveryRecipient";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { type SentencePart, SentenceParts } from "./SentenceParts";

type ArtifactVersionEvent = Extract<DispatchEvent, { type: "artifact.version" }>;

const ACTIVITY_LINK = `dispatch-inline-link underline ${linkText}`;

function LinkedName({
  description,
  linkClassName,
  name,
  oneLine,
  to,
}: {
  description: readonly SentencePart[];
  linkClassName: string;
  name: string;
  oneLine: boolean;
  to: string;
}): ReactNode {
  const linked = description.findIndex((part) => typeof part === "string" && part.includes(name));
  return (
    <span>
      <SentenceParts oneLine={oneLine} parts={description}>
        {(part, index) => {
          if (index !== linked) {
            return part;
          }
          const at = part.lastIndexOf(name);
          return (
            <>
              {part.slice(0, at)}
              <Link className={linkClassName} to={to}>
                {name}
              </Link>
              {part.slice(at + name.length)}
            </>
          );
        }}
      </SentenceParts>
    </span>
  );
}

function SavedVersionLine({
  description,
  event,
  issueKey,
  linkClassName,
  oneLine,
}: {
  description: readonly SentencePart[];
  event: ArtifactVersionEvent;
  issueKey: string;
  linkClassName: string;
  oneLine: boolean;
}): ReactNode {
  const issue = useQuery(issueQuery(issueKey));
  const id = event.payload.artifact_id;
  const document = issue.data?.artifacts?.find((artifact) => artifact.id === id);
  const attachments = useQuery({
    ...issueArtifactsQuery(issueKey),
    enabled: document === undefined && issue.data?.artifact_count !== undefined,
  });
  const artifact = document ?? attachments.data?.find((attachment) => attachment.id === id);
  if (artifact === undefined) {
    return (
      <span>
        <SentenceParts oneLine={oneLine} parts={description} />
      </span>
    );
  }
  return (
    <LinkedName
      description={description}
      linkClassName={linkClassName}
      name={event.payload.name}
      oneLine={oneLine}
      to={buildReferencePath(documentRoute(artifact, event.payload.version.number))}
    />
  );
}

function MentionDeliveryLine({
  description,
  reached,
}: {
  description: readonly SentencePart[];
  reached: string | null;
}): ReactNode {
  return (
    <span>
      {description.map((part, index) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: the parts are one fixed sentence, in order.
        <Fragment key={index}>
          {typeof part === "object" && "sessionId" in part ? (
            <DeliveryRecipient reached={reached} recipient={part} />
          ) : (
            <SentenceParts parts={[part]} />
          )}
        </Fragment>
      ))}
    </span>
  );
}

export function ActivityLine({
  description,
  event,
  issueKey,
  linkClassName = ACTIVITY_LINK,
  oneLine = false,
}: {
  description: readonly SentencePart[];
  event: DispatchEvent;
  issueKey: string;
  linkClassName?: string;
  oneLine?: boolean;
}): ReactNode {
  const type: string = event.type;
  if (!isEventType(type)) {
    return (
      <span>
        <SentenceParts oneLine={oneLine} parts={description} />
      </span>
    );
  }
  switch (event.type) {
    case "artifact.created":
    case "artifact.renamed":
    case "artifact.restored":
      return (
        <LinkedName
          description={description}
          linkClassName={linkClassName}
          name={event.payload.artifact.name}
          oneLine={oneLine}
          to={buildReferencePath(documentRoute(event.payload.artifact))}
        />
      );
    case "artifact.version":
      return (
        <SavedVersionLine
          description={description}
          event={event}
          issueKey={issueKey}
          linkClassName={linkClassName}
          oneLine={oneLine}
        />
      );
    case "comment.created":
      return (
        <>
          <span>
            <SentenceParts oneLine={oneLine} parts={description} />
          </span>{" "}
          <Link
            className={linkClassName}
            to={buildIssuePath({ id: event.payload.id, key: issueKey, kind: "comment" })}
          >
            view
          </Link>
        </>
      );
    case "comment.delivery":
      return <MentionDeliveryLine description={description} reached={event.payload.session_id} />;
    case "access_group.changed":
    case "architecture.sync_failed":
    case "architecture.synced":
    case "artifact.approved":
    case "artifact.changes_requested":
    case "artifact.human_edited":
    case "artifact.removed":
    case "ask.anchor_refreshed":
    case "ask.answered":
    case "ask.asked_of":
    case "ask.edited":
    case "ask.follower_added":
    case "ask.follower_removed":
    case "ask.handed_back":
    case "ask.opened":
    case "ask.resolved":
    case "ask.rewrite_failed":
    case "ask.rewriting":
    case "block.invalid":
    case "block.repaired":
    case "check.state_changed":
    case "check_in.changed":
    case "check_in.reminded":
    case "child.added":
    case "child.removed":
    case "child.status":
    case "comment.anchor_refreshed":
    case "comment.answered":
    case "comment.deleted":
    case "comment.edited":
    case "comment.reopened":
    case "comment.resolved":
    case "controller.feed":
    case "decision.kept":
    case "deploy.recorded":
    case "deploy.written":
    case "document.retired":
    case "github_repository.invalidated":
    case "handoff.recorded":
    case "issue.claimed":
    case "issue.closed":
    case "issue.created":
    case "issue.deployed":
    case "issue.eligibility_changed":
    case "issue.pull_request_attribution_changed":
    case "issue.pull_request_closed":
    case "issue.released":
    case "issue.role_failed":
    case "issue.role_holders_changed":
    case "issue.stopped":
    case "issue.updated":
    case "merge_bot.group_recorded":
    case "merge_window.stack_lending_changed":
    case "message.accepted":
    case "message.answered":
    case "message.created":
    case "message.deleted":
    case "message.delivery":
    case "message.edited":
    case "message.withdrawn":
    case "milestone.recorded":
    case "node.changed":
    case "plan.recorded":
    case "priority.updated":
    case "project.access_changed":
    case "project.controller_changed":
    case "project.created":
    case "project.updated":
    case "pull_request.finalized":
    case "references.published":
    case "result.recorded":
    case "result.retracted":
    case "result.superseded":
    case "role.undelivered":
    case "settings.architecture_source.updated":
    case "settings.project_default_assignee.updated":
    case "settings.repo_project.updated":
    case "settings.spec_source.updated":
    case "step.recorded":
    case "subscription.remove_requested":
    case "subscription.removed":
    case "suggestion.accepted":
    case "suggestion.rejected":
    case "thread.follower_added":
    case "thread.follower_removed":
    case "user_agent_state.updated":
    case "user_state.updated":
    case "user_thread_state.updated":
    case "workflow.report.accepted":
    case "workflow.task.changed":
    case "workflow.task.github_readiness.changed":
    case "workflow.wait.acknowledged":
    case "workflow.wait.declared":
      return (
        <span>
          <SentenceParts oneLine={oneLine} parts={description} />
        </span>
      );
  }
  return event satisfies never;
}
