import { formOwnsControl } from "./own-send-landing";
import { handOffPlace } from "./useAnswerFormFocus";

/** The form whose reader activated a send, including controls associated from outside it.
 *  Capture the actual form, not activeElement: Safari may leave the focus on main. */
export function formPlaceAtPress(form: HTMLElement | null): (node: Node) => boolean {
  return (node) =>
    form !== null &&
    ((node instanceof Element && formOwnsControl(form, node)) || node === handOffPlace(form));
}
