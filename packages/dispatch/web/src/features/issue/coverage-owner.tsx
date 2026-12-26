import { useQueryClient } from "@tanstack/react-query";
import { createContext, type ReactNode, useCallback, useContext, useEffect, useMemo, useState } from "react";

import { issueCoverageQuery } from "../../api/queries";

/**
 * One page owns its issue's coverage read. A visit that draws nothing needing the check trees asks
 * for the plain answer; a visit that draws one asks once, with the trees, and every other reader on
 * the page takes its answer from that same read. Both shapes send the same address and differ by the
 * `Dispatch-Trees` header alone, so two reads of two shapes are two reads of one URL, which is what
 * a page must not send.
 */
interface CoverageOwner {
  readonly release: () => void;
  readonly reserve: () => void;
  readonly settled: boolean;
  readonly trees: boolean;
}

const OwnerContext = createContext<CoverageOwner | undefined>(undefined);

export function IssueCoverageOwner({ children }: { children: ReactNode }): ReactNode {
  const [needers, setNeeders] = useState(0);
  // A reader declares its need as it mounts, so the page's shape is known one tick after the first
  // render. The read waits for that tick: a request sent before it would carry the wrong shape and
  // the reader that needed the trees would have to read the same address again.
  const [settled, setSettled] = useState(false);
  useEffect(() => setSettled(true), []);
  const reserve = useCallback(() => setNeeders((count) => count + 1), []);
  const release = useCallback(() => setNeeders((count) => Math.max(0, count - 1)), []);
  const owner = useMemo(
    () => ({ release, reserve, settled, trees: needers > 0 }),
    [needers, release, reserve, settled]
  );
  return <OwnerContext.Provider value={owner}>{children}</OwnerContext.Provider>;
}

/**
 * A reader that draws the check trees. The page's one read carries them while it is drawn, whichever
 * reader of the page mounted first.
 */
export function useCoverageTrees(key: string): void {
  const owner = useContext(OwnerContext);
  const client = useQueryClient();
  const reserve = owner?.reserve;
  const release = owner?.release;
  const plainAlready = owner?.trees === false;
  useEffect(() => {
    if (reserve === undefined || release === undefined) return;
    reserve();
    // A reader can be drawn after the page's read has gone out, on a slot the page opens later.
    // Its answer would then be the plain one, and kept fresh, so the trees would never arrive:
    // the read is asked again, once, in the shape the page now needs.
    if (plainAlready && client.getQueryData(["issue", key, "coverage"]) !== undefined) {
      void client.invalidateQueries({ queryKey: ["issue", key, "coverage"] });
    }
    return release;
    // The page's shape at this reader's mount is what decides; later changes are other readers'.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, release, reserve]);
}

/** The page's one coverage read, in the shape its owner asks for. */
export function useIssueCoverageRead(
  key: string
): ReturnType<typeof issueCoverageQuery> & { enabled: boolean } {
  const owner = useContext(OwnerContext);
  return {
    ...issueCoverageQuery(key, owner?.trees ?? false),
    enabled: owner === undefined || owner.settled,
  };
}
