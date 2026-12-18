import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";

import { isText } from "../../api/artifact-version";
import { api } from "../../api/client";
import type { Ask } from "../../api/types";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { usePageReadsPending } from "../refs/reference-reads-together";
import type { DocumentOwner } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import type { ChangeBaseline } from "./change-marks";
import { CHANGED_TEXT_SENTENCE } from "./changed-text";
import { DocumentView } from "./DocumentView";
import { useDisplayDocumentDefine } from "./document-define";
import type { Highlight } from "./highlight";
import type { ServedAsk, TypedBlockNames } from "./typed-block-drawing";

export interface VersionViewProps {
  artifactId: string;
  /** The document's block-indexed asks, so a historical decision block still names its asker. */
  asks: readonly Ask[];
  /** The version this one is marked against - the last approved one - with which the view draws
   *  what changed since it: the words each changed block gained, and each block removed since
   *  then where it stood. It carries the reading Go made of that version, in its version mode,
   *  which keeps the attributes the server wrote into that text, since a decision answered in a
   *  version is part of what that version said; and its markdown, which the marks are computed
   *  from where the answer carried no reading (`changeMarksAgainst`). Without a baseline nothing
   *  is marked. */
  changeBaseline?: ChangeBaseline;
  createdAt: string | undefined;
  /** Where the version's words stand, for Define (`documentPlace`), whose definitions name the
   *  version drawn (`version`); undefined offers no Define. */
  definePlace: DefinitionPlace | undefined;
  highlight: Highlight | undefined;
  /** The issue the document is on, which the version's text is a text of; null for a project
   *  document. */
  issueKey: string | null;
  /** The project document shown, for block asks with no issue to be referenced under. */
  owner: DocumentOwner | undefined;
  /** The server's read of the ask the block `blockId` shows (`ServedAsk`), which a block of a
   *  version whose own attributes do not record its answer (`recordsAnswerState`: no state, or an
   *  answered state without the options or the words, as this build writes it) is read from, as
   *  the live card reads it: the document page's, the owner's asks and then the live text, so a
   *  copy finds its source on another document. Without it such a block reads its own attributes. */
  servedAsk?: (blockId: string) => ServedAsk | undefined;
  /** Labels for non-ask typed blocks (`DocumentViewProps.typedBlockNames`).
   *  Without this prop, the schema's tokens are drawn. */
  typedBlockNames?: TypedBlockNames;
  version: number;
}

export function VersionView({
  artifactId,
  asks,
  changeBaseline,
  createdAt,
  definePlace,
  highlight,
  issueKey,
  owner,
  servedAsk,
  typedBlockNames,
  version,
}: VersionViewProps): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const definition = useDisplayDocumentDefine(
    root,
    definePlace === undefined ? undefined : { ...definePlace, version },
    asks,
    "d"
  );
  // A past version draws its threads' anchor marks, so its read asks for them (`marks`), under a
  // key of its own: the compare, an earlier approval's diff and the Inbox's approval baseline read
  // the same version without them under `["artifact", id, "version", n]`.
  const versionQuery = useQuery({
    queryKey: ["artifact", artifactId, "version", version, "marks"],
    queryFn: () => api.getArtifactVersion(artifactId, version, { marks: true }),
  });
  const [highlightMissing, setHighlightMissing] = useState(false);
  const [refusal, setRefusal] = useState<{ text: typeof versionQuery.data; message: string }>();
  // The page's reads wait for this read before they go out together (`PageReadTogether`).
  usePageReadsPending(versionQuery.isPending);

  if (versionQuery.isPending) return <p>Loading version…</p>;
  const text = versionQuery.data;
  if (versionQuery.isError || !isText(text)) {
    return <p>Could not load this document version.</p>;
  }
  const renderError = refusal?.text === text ? refusal.message : undefined;

  return (
    <section aria-label={`Document version ${version}`} className="space-y-3">
      <h2>
        Version {version}
        {createdAt === undefined ? null : (
          <span>
            {" · "}
            <Timestamp at={createdAt} />
          </span>
        )}
      </h2>
      {renderError === undefined ? null : (
        <p role="alert">This version could not be rendered: {renderError}</p>
      )}
      {definition}
      {renderError === undefined && highlight !== undefined && highlightMissing ? (
        <p role="status">{CHANGED_TEXT_SENTENCE}</p>
      ) : null}
      <div ref={root}>
        <DocumentView
          artifactId={artifactId}
          blockAsks={asks}
          changeBaseline={changeBaseline}
          highlight={highlight}
          issueKey={issueKey}
          keepServerAttributes
          mode="display"
          onDrawn={() => setRefusal(undefined)}
          onHighlightMissing={setHighlightMissing}
          onRefused={(message) => setRefusal({ message, text })}
          owner={owner}
          readOnly
          rowResolution={false}
          servedAsk={servedAsk}
          surface="document-version-body"
          text={{ markdown: text.markdown, tree: text.markdown_tree }}
          typedBlockNames={typedBlockNames}
        />
      </div>
    </section>
  );
}
