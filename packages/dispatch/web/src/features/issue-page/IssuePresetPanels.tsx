import { type ReactNode, useCallback, useState } from "react";
import { useNavigate } from "react-router-dom";

import { useOpenInRoom } from "../../api/own-writes";
import type { Artifact, IssueDetails } from "../../api/types";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { buildIssuePath } from "../refs/routes";
import { useEditedTree } from "./model-rows/room-target";
import { StagedDocument } from "./StagedDocument";
import { useToolbarSink } from "./useDocumentToolbars";
import type { OnEditing, OnEditor } from "./useNodeEditing";
import { roomCannotOpen } from "./useNodeEditing";

/**
 * How a body that draws the outline's rows lets one be edited in its document's one editor:
 * `onEditing`, handed to the rows, names the document a row is being edited in, and how to hand
 * that row the editor, and `panels` is that document's editor (`IssuePresetPanels`), drawn by the
 * body for the row to take onto its own stage, where a version picked opens that document at it.
 * The toolbar sink is read alone, which never changes: the toolbars it fills are no part of the
 * body, so each one an editor publishes while a row is edited draws the body no more.
 *
 * The outline's body imports it (`slots/body.tsx`), and it is exported for the Plan view's chart
 * too, which is to edit a step as a row of the outline is edited.
 */
export function useOutlineEditing(issue: IssueDetails): {
  readonly onEditing: OnEditing;
  readonly panels: ReactNode;
} {
  const navigate = useNavigate();
  const toolbarSink = useToolbarSink();
  const [editing, setEditing] = useState<
    { readonly artifactId: string; readonly onEditor?: OnEditor } | undefined
  >(undefined);
  // Stable: the rows call it from an effect that depends on it.
  const onEditing = useCallback<OnEditing>(
    (artifactId, onEditor) =>
      setEditing(artifactId === undefined ? undefined : { artifactId, onEditor }),
    []
  );
  // The document a row edits is open in the page's room while it does, so a version the reader
  // writes of it through that room reads no page of the outline (`api/own-writes.ts`).
  useOpenInRoom(issue.key, editing?.artifactId);
  // A node written into the issue is edited in the tree artifact, which no document of the issue
  // is, so its editor is drawn from the artifact read.
  const tree = useEditedTree(issue.key, editing?.artifactId);
  const edited =
    editing === undefined
      ? undefined
      : (issue.artifacts?.find((artifact) => artifact.id === editing.artifactId) ?? tree);
  return {
    onEditing,
    panels: (
      <IssuePresetPanels
        editedDocument={edited}
        isClosed={issue.closed_at !== null}
        issueKey={issue.key}
        onEditor={editing?.onEditor}
        onToolbarSink={toolbarSink}
        // A document that cannot be opened - its read refused, its socket failed, its admission
        // blocked - is a room that did not open: the row waiting for its editor is told, and its
        // editing ends as one whose hold cannot go on (`useNodeEditing.ts`' `roomCannotOpen`).
        onUnavailable={() => {
          if (edited !== undefined) roomCannotOpen(edited.id);
        }}
        // A version picked in the edited document's own editor opens that document at it.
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

/**
 * What the body draws under the outline (`slots/body.tsx`): the one editor a row of the outline
 * is being edited in, which the row takes onto its own stage. No view or address draws a
 * document here: a document is opened from the node menu, at its own address, in place of the
 * outline. The history is no list under the outline either: it is Details'.
 */
export function IssuePresetPanels({
  editedDocument,
  isClosed,
  issueKey,
  onEditor,
  onToolbarSink,
  onUnavailable,
  onVersionChange,
}: {
  /** The document a row of the outline is being edited in. */
  editedDocument: Artifact | undefined;
  isClosed: boolean;
  issueKey: string;
  /** Takes that document's live editor for the row, as the editor is made and torn down. */
  onEditor?: OnEditor;
  onToolbarSink: (artifactId: string) => (next: DocumentToolbar | undefined) => void;
  /** Called with the server's reason where the document cannot be opened at all. */
  onUnavailable?: (reason: string) => void;
  onVersionChange: (artifact: Artifact, version: number | null) => void;
}): ReactNode {
  // One editor per document, so the row takes this one onto its own stage. It rests nowhere
  // while no row holds it.
  return editedDocument === undefined ? null : (
    <StagedDocument
      artifact={editedDocument}
      isClosed={isClosed}
      issueKey={issueKey}
      onEditorHandle={onEditor}
      onToolbarChange={onToolbarSink(editedDocument.id)}
      onUnavailable={onUnavailable}
      onVersionChange={(version) => onVersionChange(editedDocument, version)}
      showDiff={false}
    />
  );
}
