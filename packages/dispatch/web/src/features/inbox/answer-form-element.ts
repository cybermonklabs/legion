export function answerFormOf(node: Node | null): HTMLFormElement | null {
  if (node instanceof HTMLInputElement) return node.form;
  return node instanceof Element ? node.closest("form") : null;
}
