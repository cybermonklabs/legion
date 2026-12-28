import { handOffPlace } from "./useAnswerFormFocus";

export function formPlaceAtPress(): (node: Node) => boolean {
  const form = document.activeElement?.closest("form") ?? null;
  return (node) => form !== null && (form.contains(node) || node === handOffPlace(form));
}
