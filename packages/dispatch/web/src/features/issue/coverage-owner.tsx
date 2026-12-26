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
export function useCoverageTrees(): void {
  const owner = useContext(OwnerContext);
  const reserve = owner?.reserve;
  const release = owner?.release;
  useEffect(() => {
    if (reserve === undefined || release === undefined) return;
    reserve();
    return release;
  }, [release, reserve]);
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
