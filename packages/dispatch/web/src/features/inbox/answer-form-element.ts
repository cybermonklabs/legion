export function answerFormOf(node: Node | null): HTMLFormElement | null {
  if (node instanceof HTMLInputElement || node instanceof HTMLButtonElement) return node.form;
  return node instanceof Element ? node.closest("form") : null;
}
