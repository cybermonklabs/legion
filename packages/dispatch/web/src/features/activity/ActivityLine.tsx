import type { DispatchEvent } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { issueArtifactsQuery } from "../../api/queries";
import { usePageIssueQuery } from "../../hooks/usePageIssueQuery";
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
  const issue = useQuery(usePageIssueQuery(issueKey));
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
    default:
      return (
        <span>
          <SentenceParts oneLine={oneLine} parts={description} />
        </span>
      );
  }
}
