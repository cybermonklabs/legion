import {
  appendAsTypedInFocusedTextarea,
  appendToDraft,
  markHostEdit,
} from "../conversation/textarea-edit";
import type { AttachmentTarget, LiveViews } from "./live-views";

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
          markHostEdit(field, (current) => appendToDraft(current, reference));
          return appendToDraft(text, reference);
        }
  );
}
