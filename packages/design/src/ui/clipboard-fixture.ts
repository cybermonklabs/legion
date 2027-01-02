function install(target: object, key: string, value: unknown): () => void {
  const original = Object.getOwnPropertyDescriptor(target, key);
  Object.defineProperty(target, key, { configurable: true, value });
  return () => {
    if (original === undefined) Reflect.deleteProperty(target, key);
    else Object.defineProperty(target, key, original);
  };
}

export function installClipboard(writeText: Clipboard["writeText"]): () => void {
  return install(navigator, "clipboard", { writeText });
}

export function installExecCommand(execCommand: Document["execCommand"]): () => void {
  return install(document, "execCommand", execCommand);
}

export function heardLine(): Element {
  const lines = document.querySelectorAll('body > [aria-live="polite"]');
  if (lines[0] === undefined || lines.length > 1) throw new Error(`${lines.length} heard lines`);
  return lines[0];
}
