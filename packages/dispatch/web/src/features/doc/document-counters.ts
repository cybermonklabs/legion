export interface DocumentCounts {
  sockets: number;
  ydocs: number;
  editors: number;
}

declare global {
  interface Window {
    __dispatchDocumentCounts?: Readonly<DocumentCounts>;
  }
}

// Browser tests read the same object even after a reset. App behaviour never depends on it.
const counts: DocumentCounts = { sockets: 0, ydocs: 0, editors: 0 };
if (typeof window !== "undefined") {
  window.__dispatchDocumentCounts = counts;
}

export function countDocumentWork(kind: "socket" | "ydoc" | "editor"): void {
  counts[`${kind}s`] += 1;
}

export function readDocumentCounts(): Readonly<DocumentCounts> {
  return counts;
}

export function resetDocumentCounts(): void {
  counts.sockets = 0;
  counts.ydocs = 0;
  counts.editors = 0;
}
