export function stubFailedCopy(): () => void {
  const clipboard = navigator.clipboard;
  const execCommand = document.execCommand;
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: () => Promise.reject(new Error("denied")) },
  });
  Object.defineProperty(document, "execCommand", { configurable: true, value: () => false });
  return () => {
    Object.defineProperty(document, "execCommand", { configurable: true, value: execCommand });
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: clipboard });
  };
}
