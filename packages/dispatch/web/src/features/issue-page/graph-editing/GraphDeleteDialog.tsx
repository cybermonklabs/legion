import { type ReactNode, type RefObject, useRef } from "react";

import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { textPrimaryOnSurface } from "../../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import { useDialog } from "../../shell/useDialog";
import { pageChrome } from "../page-structure";
import {
  confirmingDelete,
  deleteBody,
  deleteTitle,
  GRAPH_EDIT_WORDS,
  type OpenConfirm,
} from "./graph-editing-model";
import type { GraphEditing } from "./useGraphEditing";

export interface GraphDeleteDialogProps {
  readonly editing: GraphEditing;
  /** The row that opened the menu; never restored after a taken delete or a gone answer. */
  readonly returnTo: (nodeId: string) => HTMLElement | null;
}

/** The shared confirmation pattern and focus trap (`ConfirmDialog`/`useDialog`), with Graph's
 *  server count. A changed count keeps the dialog open for a new, explicit confirmation. */
export function GraphDeleteDialog({ editing, returnTo }: GraphDeleteDialogProps): ReactNode {
  const gone = useRef(editing.state.gone);
  gone.current = editing.state.gone;
  const confirm = confirmingDelete(editing.state);
  return confirm === undefined ? null : (
    <DeleteConfirmation
      confirm={confirm}
      editing={editing}
      gone={gone}
      key={confirm.nodeId}
      returnTo={returnTo}
    />
  );
}

function DeleteConfirmation({
  confirm,
  editing,
  gone,
  returnTo,
}: GraphDeleteDialogProps & {
  readonly confirm: OpenConfirm;
  readonly gone: RefObject<string | undefined>;
}): ReactNode {
  const button = useRef<HTMLButtonElement>(null);
  const cancel = (): void => editing.cancelDelete(confirm.nodeId);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: button,
    onClose: cancel,
    open: true,
    restoreFocusTo: () => (gone.current === confirm.nodeId ? null : returnTo(confirm.nodeId)),
  });
  const title = deleteTitle(confirm.count);
  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={cancel} />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        <div
          aria-label={title}
          aria-modal="true"
          className={`pointer-events-auto max-h-[100dvh] w-full space-y-3 overflow-y-auto border p-4 shadow-2xl xl:max-h-[calc(100dvh-6rem)] xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
          data-graph-delete-dialog=""
          onKeyDown={(event) => {
            if (event.key !== "Escape" || inputMethodKey(event)) return;
            event.preventDefault();
            event.stopPropagation();
            cancel();
          }}
          ref={dialog.containerRef}
          role="dialog"
          tabIndex={-1}
          {...pageChrome}
        >
          <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>{title}</h2>
          <p className={`text-sm ${textSecondaryOnSurface}`}>
            {deleteBody(confirm.count)} {GRAPH_EDIT_WORDS.stays}
          </p>
          {confirm.moved ? <p role="status">{GRAPH_EDIT_WORDS.refusals.countMoved}</p> : null}
          <div className="flex items-center justify-end gap-2">
            <button
              className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
              onClick={cancel}
              type="button"
            >
              {GRAPH_EDIT_WORDS.cancel}
            </button>
            <button
              aria-busy={confirm.pending || undefined}
              aria-disabled={confirm.pending || undefined}
              className={`min-h-11 rounded-lg px-3 py-2 text-sm font-semibold ${primaryButtonBg} ${primaryButtonEnabledHoverBg}`}
              onClick={() => {
                if (!confirm.pending) editing.confirmDelete(confirm.nodeId);
              }}
              ref={button}
              type="button"
            >
              {confirm.pending ? GRAPH_EDIT_WORDS.deleting : GRAPH_EDIT_WORDS.confirm}
            </button>
          </div>
        </div>
      </div>
    </>
  );
}
