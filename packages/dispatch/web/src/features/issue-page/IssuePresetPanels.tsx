import { type ReactNode, useCallback, useState } from "react";
import { useNavigate } from "react-router-dom";

import type { Artifact, IssueDetails } from "../../api/types";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { buildIssuePath } from "../refs/page-routes";
import { StagedDocument } from "./StagedDocument";
import { useToolbarSink } from "./useDocumentToolbars";
import type { OnEditing, RowEditorHandlers } from "./useNodeEditing";

export function useOutlineEditing(issue: IssueDetails): {
  readonly onEditing: OnEditing;
  readonly panels: ReactNode;
} {
  const navigate = useNavigate();
  const toolbarSink = useToolbarSink();
  const [editing, setEditing] = useState<
    { readonly artifactId: string; readonly handlers?: RowEditorHandlers } | undefined
  >(undefined);
  const onEditing = useCallback<OnEditing>(
    (artifactId, handlers) =>
      setEditing(artifactId === undefined ? undefined : { artifactId, handlers }),
    []
  );
  const edited =
    editing === undefined
      ? undefined
      : issue.artifacts?.find((artifact) => artifact.id === editing.artifactId);
  return {
    onEditing,
    panels: (
      <IssuePresetPanels
        editedDocument={edited}
        handlers={editing?.handlers}
        isClosed={issue.closed_at !== null}
        issueKey={issue.key}
        onToolbarSink={toolbarSink}
        onVersionChange={(artifact, version) =>
          navigate(
            buildIssuePath({
              key: issue.key,
              kind: "artifact",
              slug: artifact.slug,
              ...(version === null ? {} : { version }),
            })
          )
        }
      />
    ),
  };
}

export function IssuePresetPanels({
  editedDocument,
  handlers,
  isClosed,
  issueKey,
  onToolbarSink,
  onVersionChange,
}: {
  editedDocument: Artifact | undefined;
  handlers?: RowEditorHandlers;
  isClosed: boolean;
  issueKey: string;
  onToolbarSink: (artifactId: string) => (next: DocumentToolbar | undefined) => void;
  onVersionChange: (artifact: Artifact, version: number | null) => void;
}): ReactNode {
  return editedDocument === undefined ? null : (
    <StagedDocument
      artifact={editedDocument}
      isClosed={isClosed}
      issueKey={issueKey}
      onEditorConstructed={handlers?.constructed}
      onEditorHandle={handlers?.handle}
      onToolbarChange={onToolbarSink(editedDocument.id)}
      onVersionChange={(version) => onVersionChange(editedDocument, version)}
      showDiff={false}
    />
  );
}
