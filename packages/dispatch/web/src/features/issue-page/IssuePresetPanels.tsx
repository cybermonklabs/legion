import { type UseQueryResult, useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

import type { Artifact } from "../../api/types";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { artifactQueryOptions } from "../inbox/PaneDocument";
import { buildIssuePath } from "../refs/page-routes";
import { standsFailed } from "../refs/reference-target";
import { retryRead } from "./details-error";
import { DocumentStage } from "./document-stage";
import { KEY_REPORTS } from "./page-structure";
import { EditorBox, StagedDocument } from "./StagedDocument";
import type { PageIssue } from "./slot-props";
import { FailedReadLine } from "./slots/failed-read-line";
import { useToolbarSink } from "./useDocumentToolbars";
import type { OnEditing, RowEditorHandlers } from "./useNodeEditing";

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
export function useOutlineEditing(issue: PageIssue): {
  readonly onEditing: OnEditing;
  readonly panels: ReactNode;
} {
  const navigate = useNavigate();
  const toolbarSink = useToolbarSink();
  const [editing, setEditing] = useState<
    { readonly artifactId: string; readonly handlers?: RowEditorHandlers } | undefined
  >(undefined);
  // Stable: the rows call it from an effect that depends on it.
  const onEditing = useCallback<OnEditing>(
    (artifactId, handlers) =>
      setEditing(artifactId === undefined ? undefined : { artifactId, handlers }),
    []
  );
  // The document the editor is drawn for, whole: the page's issue read lists each artifact with
  // its newest version alone, and the editor draws every version of
  // the document it edits. It is read under the key the editor itself reads it by
  // (`ProofDocument`'s `["artifact", <id>]`), so the panel costs no request of its own, and the
  // panel waits for that answer, or offers its failed-read line on the row's stage.
  const edited = useQuery({
    ...artifactQueryOptions(editing?.artifactId ?? ""),
    enabled: editing !== undefined,
  });
  return {
    onEditing,
    panels:
      editing !== undefined && standsFailed(edited) ? (
        <DocumentStage artifactId={editing.artifactId}>
          <EditorBox takesTyping={false}>
            <EditingReadFailure read={edited} />
          </EditorBox>
        </DocumentStage>
      ) : (
        <IssuePresetPanels
          editedDocument={edited.data}
          handlers={editing?.handlers}
          isClosed={issue.closed_at !== null}
          issueKey={issue.key}
          onToolbarSink={toolbarSink}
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

/** The failed document read stays on the edited row until a retry answers. A failure takes
 *  the row's focus, never a focus the reader has moved elsewhere. The surrounding stage's
 *  existing failed-line hand-off returns it to the row as the editor starts drawing. */
function EditingReadFailure({ read }: { read: UseQueryResult<Artifact, Error> }): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = line.current;
    const row = element?.closest("[data-node-row]");
    if (row?.contains(document.activeElement)) element?.querySelector("button")?.focus();
  }, []);
  return (
    <div ref={line}>
      <FailedReadLine
        failure={read.errorUpdateCount}
        message={KEY_REPORTS.editor_closed}
        onRetry={retryRead(read)}
        retrying={read.isFetching}
      />
    </div>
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
  handlers,
  isClosed,
  issueKey,
  onToolbarSink,
  onVersionChange,
}: {
  /** The document a row of the outline is being edited in. */
  editedDocument: Artifact | undefined;
  /** Takes that document's editor for the row: as it is constructed, before its build draws a
   *  block, and again as it is made and torn down. */
  handlers?: RowEditorHandlers;
  isClosed: boolean;
  issueKey: string;
  onToolbarSink: (artifactId: string) => (next: DocumentToolbar | undefined) => void;
  onVersionChange: (artifact: Artifact, version: number | null) => void;
}): ReactNode {
  // One editor per document, so the row takes this one onto its own stage. It rests nowhere
  // while no row holds it.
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
