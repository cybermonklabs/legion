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
  // The shape the page's read was last asked for, so the owner can tell a read that went out in
  // the shape the page has since left from one that never went out at all.
  readonly asked: { current: boolean | undefined };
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
  const asked = useRef<boolean | undefined>(undefined);
  const askedAgain = useRef(false);
  // The owner asks again, not the reader: a reader's own effect runs before React has committed its
  // reservation, so the read it asked for could go out in the shape the page has just left. Here the
  // shape is settled, and an answer in flight is replaced by one of the page's shape.
  useEffect(() => {
    if (!trees || askedAgain.current || asked.current !== false) return;
    if (client.getQueryState(["issue", issueKey, "coverage"]) === undefined) return;
    askedAgain.current = true;
    void client.invalidateQueries({ queryKey: ["issue", issueKey, "coverage"] });
  }, [client, issueKey, trees]);
  const owner = useMemo(
    () => ({ asked, release, reserve, settled, trees }),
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
  const trees = owner?.trees ?? false;
  const enabled = owner === undefined || owner.settled;
  if (enabled && owner !== undefined && owner.asked.current === undefined) {
    owner.asked.current = trees;
  }
  return { ...issueCoverageQuery(key, trees), enabled };
}
