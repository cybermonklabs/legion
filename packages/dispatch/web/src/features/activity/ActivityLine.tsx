import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { Artifact, DispatchEvent } from "../../api/types";
import { linkText } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { type SentencePart, SentenceParts } from "./SentenceParts";

type ArtifactVersionEvent = Extract<DispatchEvent, { type: "artifact.version" }>;

/** The activity text with the artifact's name turned into a link, so the reader opens the
 *  upload from the Conversation instead of hunting for it on the Artifacts tab. The text itself
 *  comes from `activityDescription`, in a text part; an agent part and a text of the record are
 *  never searched for it. The link goes on the last reading of the name, because a correction's
 *  line names the document twice - `renamed <old> to <new>` - and it is the new title that has
 *  the page. */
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

/** `artifact.version` carries the artifact's id and name but not its slug; the issue query
 *  (already loaded by the page) supplies the artifact the version belongs to. */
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
  const issue = useQuery(issueQuery(issueKey));
  const artifact: Artifact | undefined = issue.data?.artifacts?.find(
    ({ id }) => id === event.payload.artifact_id
  );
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
  /** The host gives the sentence one line, as the Activity tab does (`SentenceParts`). */
  oneLine?: boolean;
}): ReactNode {
  switch (event.type) {
    // The slug does not move with a correction, so the new title links to the page the old one
    // did, which is the page a creation links to. An `artifact.restored`, which only an earlier
    // Dispatch wrote, links the same way. A deleted document's page holds none of its text, only
    // who deleted it and that this Dispatch does not restore documents, and a removed one has no
    // page, so `artifact.removed` takes the plain line the default below renders.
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
