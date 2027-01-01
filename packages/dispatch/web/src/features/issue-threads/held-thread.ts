import { useEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { buildIssuePath } from "../refs/page-routes";
import type { IssueThreadOpening } from "./useIssueThreads";

export function useHeldThread(
  issueKey: string,
  record: string | undefined,
  opened: IssueThreadOpening | undefined
): boolean {
  const navigate = useNavigate();
  const { search, state } = useLocation();
  const entry = (state as { readonly threadEntry?: unknown } | null)?.threadEntry;
  const passed = useRef<readonly string[]>([]);
  const [looped, setLooped] = useState<string | undefined>(undefined);
  const kind = opened?.kind;
  const heldIn = opened?.kind === "held" ? opened.thread : undefined;
  useEffect(() => {
    if (record === undefined || kind === undefined) {
      passed.current = [];
      return;
    }
    if (heldIn === undefined) {
      if (kind !== "opening") passed.current = [];
      return;
    }
    if (heldIn === record || passed.current.includes(heldIn)) {
      setLooped(record);
      return;
    }
    if (passed.current.at(-1) !== record) passed.current = [...passed.current, record];
    navigate(`${buildIssuePath({ key: issueKey, kind: "threads", record: heldIn })}${search}`, {
      replace: true,
      state: { threadEntry: typeof entry === "string" ? entry : record },
    });
  }, [entry, heldIn, issueKey, kind, navigate, record, search]);
  return looped !== undefined && looped === record;
}
