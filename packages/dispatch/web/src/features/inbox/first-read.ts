import { hasAnswer, type PageRead } from "../../api/page-error";

export interface FirstRead {
  readonly failed: boolean;
  readonly reads: readonly PageRead[];
}

export function firstRead(...reads: readonly PageRead[]): FirstRead | undefined {
  if (reads.every(hasAnswer)) return undefined;
  const replaced = reads.filter((read) => read.replaced);
  return { failed: replaced.length > 0, reads: replaced };
}

export function firstReadOfItem(read: PageRead, held: boolean): FirstRead | undefined {
  if (read.replaced) return { failed: true, reads: [read] };
  if (held) return undefined;
  if (read.kind === "old") return { failed: true, reads: [read] };
  if (read.kind === "current" && read.fetchStatus === "idle") return undefined;
  return { failed: false, reads: [] };
}
