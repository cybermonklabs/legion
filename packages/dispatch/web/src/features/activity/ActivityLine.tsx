import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { issueArtifactsQuery } from "../../api/queries";
import type { DispatchEvent } from "../../api/types";
import { linkText } from "../../theme/shell-classes";
import { useIssueRead } from "../issue/issue-page-read";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { type SentencePart, SentenceParts } from "./SentenceParts";

type ArtifactVersionEvent = Extract<DispatchEvent, { type: "artifact.version" }>;

function LinkedName({
  description,
  name,
  oneLine,
  to,
}: {
  description: readonly SentencePart[];
  name: string;
  oneLine: boolean;
  to: string;
}): ReactNode {
  const linked = description.findIndex((part) => typeof part === "string" && part.includes(name));
  return (
    <span>
      <SentenceParts
        oneLine={oneLine}
        parts={description}
        text={(part, index) => {
          if (index !== linked) {
            return part;
          }
          const at = part.lastIndexOf(name);
          return (
            <>
              {part.slice(0, at)}
              <Link className={`dispatch-inline-link underline ${linkText}`} to={to}>
                {name}
              </Link>
              {part.slice(at + name.length)}
            </>
          );
        }}
      />
    </span>
  );
}

function SavedVersionLine({
  description,
  event,
  issueKey,
  oneLine,
}: {
  description: readonly SentencePart[];
  event: ArtifactVersionEvent;
  issueKey: string;
  oneLine: boolean;
}): ReactNode {
  const issue = useIssueRead(issueKey);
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
      name={event.payload.name}
      oneLine={oneLine}
      to={buildReferencePath(documentRoute(artifact, event.payload.version.number))}
    />
  );
}

export function ActivityLine({
  description,
  event,
  issueKey,
  oneLine = false,
}: {
  description: readonly SentencePart[];
  event: DispatchEvent;
  issueKey: string;
  oneLine?: boolean;
}): ReactNode {
  switch (event.type) {
    case "artifact.created":
    case "artifact.renamed":
    case "artifact.restored":
      return (
        <LinkedName
          description={description}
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
            className={`dispatch-inline-link underline ${linkText}`}
            to={buildIssuePath({ id: event.payload.id, key: issueKey, kind: "comment" })}
          >
            view
          </Link>
        </>
      );
    default:
      return (
        <span>
          <SentenceParts oneLine={oneLine} parts={description} />
        </span>
      );
  }
}
