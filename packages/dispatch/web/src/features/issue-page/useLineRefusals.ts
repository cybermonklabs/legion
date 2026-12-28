import { useRef } from "react";

export interface LineRead {
  readonly errorUpdateCount: number;
  readonly failing: boolean;
  readonly hash: string;
}

export interface LineRefusals {
  readonly refusals: number;
  readonly speaks: boolean;
  readonly stands: boolean;
}

interface Kept {
  lines: readonly LineRefusals[];
  readonly seen: Map<string, number>[];
}

export function useLineRefusals(lines: readonly (readonly LineRead[])[]): readonly LineRefusals[] {
  const ref = useRef<Kept | undefined>(undefined);
  ref.current ??= { lines: [], seen: [] };
  const kept = ref.current;
  const counted = lines.map((reads, at): LineRefusals => {
    const was = kept.lines[at];
    const seen = kept.seen[at] ?? new Map<string, number>();
    kept.seen[at] = seen;
    let refusals = was?.refusals ?? 0;
    let failing = false;
    let refused = false;
    for (const read of reads) {
      const last = seen.get(read.hash);
      if (read.errorUpdateCount > 0) seen.set(read.hash, read.errorUpdateCount);
      else seen.delete(read.hash);
      if (!read.failing) continue;
      failing = true;
      refused ||= read.errorUpdateCount > 0;
      refusals +=
        last === undefined || read.errorUpdateCount < last
          ? read.errorUpdateCount
          : read.errorUpdateCount - last;
    }
    const stands = failing && (refused || (was?.stands ?? false));
    const speaks = stands && (refusals > (was?.refusals ?? 0) || (was?.speaks ?? false));
    return { refusals, speaks, stands };
  });
  kept.lines = counted;
  return counted;
}
