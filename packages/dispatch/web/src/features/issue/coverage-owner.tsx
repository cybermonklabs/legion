import { useQueryClient } from "@tanstack/react-query";
import { createContext, type ReactNode, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";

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

export function IssueCoverageOwner({
  children,
  issueKey,
}: {
  children: ReactNode;
  issueKey: string;
}): ReactNode {
  const [needers, setNeeders] = useState(0);
  // A reader declares its need as it mounts, so the page's shape is known one tick after the first
  // render. The read waits for that tick: a request sent before it would carry the wrong shape and
  // the reader that needed the trees would have to read the same address again.
  const [settled, setSettled] = useState(false);
  useEffect(() => setSettled(true), []);
  const reserve = useCallback(() => setNeeders((count) => count + 1), []);
  const release = useCallback(() => setNeeders((count) => Math.max(0, count - 1)), []);
  const trees = needers > 0;
  const client = useQueryClient();
  const asked = useRef(false);
  // The owner asks again, not the reader: a reader's own effect runs before React has committed its
  // reservation, so the read it asked for could go out in the shape the page has just left. Here the
  // shape is settled, and an answer in flight is replaced by one of the page's shape.
  useEffect(() => {
    if (!trees || asked.current) return;
    asked.current = true;
    if (client.getQueryState(["issue", issueKey, "coverage"]) === undefined) return;
    void client.invalidateQueries({ queryKey: ["issue", issueKey, "coverage"] });
  }, [client, issueKey, trees]);
  const owner = useMemo(
    () => ({ release, reserve, settled, trees }),
    [release, reserve, settled, trees]
  );
  return <OwnerContext.Provider value={owner}>{children}</OwnerContext.Provider>;
}

/**
 * A reader that draws the check trees. The page's one read carries them while it is drawn, whichever
 * reader of the page mounted first.
 */
export function useCoverageTrees(_key?: string): void {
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
