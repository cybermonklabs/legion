import { type ReactNode, useEffect, useState, useSyncExternalStore } from "react";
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
 * What a row asks for is held beside the body rather than in it (`holdEditing`), and the panels
 * alone read it: a row starting or ending an editing, and the read of the document it named,
 * draw the panels and nothing above the outline. The body's own render draws every row of the
 * outline, and a pick of New row below from the node menu drew the body twice over for its
 * editing - once for the editing, once for the document read it starts - each time every row of
 * the outline, with nothing of the page to change.
 *
 * The outline's body imports it (`slots/body.tsx`), and it is exported for the Plan view's chart
 * too, which is to edit a step as a row of the outline is edited.
 */
export function useOutlineEditing(issue: IssueDetails): {
  readonly onEditing: OnEditing;
  readonly panels: ReactNode;
} {
  // One hold for the life of the body, so `onEditing` is one function: the rows call it from an
  // effect that depends on it.
  const [held] = useState(holdEditing);
  return { onEditing: held.onEditing, panels: <OutlineEditing held={held} issue={issue} /> };
}

/** What a row of the outline is being edited in: the document, and how to hand that row the
 *  document's editor as it is made and torn down (`OnEditing`). */
interface RowEditing {
  readonly artifactId: string;
  readonly onEditor?: OnEditor;
}

/** Where the editing a row of the outline asks for is held: beside the body that hands the rows
 *  `onEditing`, and read by the panels the body draws under the outline (`OutlineEditing`). */
interface EditingHeld {
  /** What a row calls to start or end an editing, one function for the life of the body. An ask
   *  for what is held already - the same document, handed over the same way - changes nothing
   *  and draws nothing. */
  readonly onEditing: OnEditing;
  /** What is held now, one value until a row asks for another. */
  readonly read: () => RowEditing | undefined;
  /** Has `listener` hear each editing asked for, until the hold is let go of. */
  readonly subscribe: (listener: () => void) => () => void;
}

function holdEditing(): EditingHeld {
  let held: RowEditing | undefined;
  const listeners = new Set<() => void>();
  return {
    onEditing: (artifactId, onEditor) => {
      const same =
        artifactId === undefined
          ? held === undefined
          : held?.artifactId === artifactId && held.onEditor === onEditor;
      if (same) return;
      held = artifactId === undefined ? undefined : { artifactId, onEditor };
      for (const listener of listeners) listener();
    },
    read: () => held,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

/** What the body draws under the outline for the document a row is being edited in
 *  (`useOutlineEditing`): the one part of the page that reads the editing the rows ask for, and
 *  the one drawn again for it. */
function OutlineEditing({
  held,
  issue,
}: {
  readonly held: EditingHeld;
  readonly issue: IssueDetails;
}): ReactNode {
  const navigate = useNavigate();
  const toolbarSink = useToolbarSink();
  const editing = useSyncExternalStore(held.subscribe, held.read);
  // The document a row edits is open in the page's room while it does, so a version the reader
  // writes of it through that room reads no page of the outline (`api/own-writes.ts`).
  useOpenInRoom(issue.key, editing?.artifactId);
  // A node written into the issue is edited in the tree artifact, which no document of the issue
  // is, so its editor is drawn from the artifact read.
  const tree = useEditedTree(issue.key, editing?.artifactId);
  // A first read of it that failed for good draws no editor, which would say the document cannot
  // be opened: the room did not open, so the row waiting for its editor is told here
  // (`useNodeEditing.ts`' `roomCannotOpen`), at each read that fails.
  const unread = tree.failed ? editing?.artifactId : undefined;
  useEffect(() => {
    if (unread !== undefined) roomCannotOpen(unread);
  }, [unread]);
  const edited =
    editing === undefined
      ? undefined
      : (issue.artifacts?.find((artifact) => artifact.id === editing.artifactId) ?? tree.artifact);
  return (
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
  );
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
