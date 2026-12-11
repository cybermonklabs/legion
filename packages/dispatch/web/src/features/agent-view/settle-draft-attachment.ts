import { appendToDraft } from "../artifacts/ArtifactUpload";
import { appendAsTypedInFocusedTextarea, markHostEdit } from "../conversation/textarea-edit";
import type { AttachmentTarget, LiveViews } from "./live-views";

/** Finishes one upload pressed in `sessionId`'s live view: where Dispatch returned a reference
 *  and the view still accepts the upload (`LiveViews.acceptsAttachment`), as one native edit of
 *  the focused box, else through the view's draft (`LiveViews.finishAttachment`). */
export function settleDraftAttachment(
  views: LiveViews,
  sessionId: string,
  field: HTMLTextAreaElement | null,
  front: boolean,
  reference: string | undefined,
  target: AttachmentTarget
): void {
  if (reference !== undefined && front && views.acceptsAttachment(sessionId, target)) {
    const current = views.draft(sessionId);
    const next = appendToDraft(current, reference);
    // assistant-ui's input takes the edit into its store as it takes a key, and that store's
    // subscriber hands it to the view's draft (`AgentRuntimeThread`). The view's draft written
    // here first would reach React before assistant-ui's store, which writes the box in a later
    // task, and React would write the old text back. So the draft takes the same text whether
    // or not that subscriber has run yet, and this upload's count goes once.
    if (appendAsTypedInFocusedTextarea(field, current, next)) {
      views.finishAttachment(sessionId, target, () => next);
      return;
    }
  }
  views.finishAttachment(
    sessionId,
    target,
    reference === undefined
      ? undefined
      : (text) => {
          // The box shows the draft, which takes the reference in this write, so the write is
          // noted as an edit of the box's own, which one undo takes back. The note is made in
          // the write the draft accepts, so a refused upload leaves no note on the box.
          markHostEdit(field, (current) => appendToDraft(current, reference));
          return appendToDraft(text, reference);
        }
  );
}
