import { answerFormOf } from "./answer-form-element";
import { handOffPlace } from "./useAnswerFormFocus";

export function formPlaceAtPress(): (node: Node) => boolean {
  const form = answerFormOf(document.activeElement);
  return (node) => form !== null && (answerFormOf(node) === form || node === handOffPlace(form));
}
