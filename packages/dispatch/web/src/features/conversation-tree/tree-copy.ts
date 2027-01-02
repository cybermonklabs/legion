import type { IssueAskRow } from "@legion/contracts";
import { useCallback, useRef, useState } from "react";
import { copyText } from "../../lib/clipboard";
import type { TreeRow } from "./assemble";
import { rowReference } from "./tree-reference";
import { TREE_WORDS } from "./tree-words";

export interface RowCopy {
  readonly copy: (row: TreeRow) => void;
  readonly failed: string | null;
  readonly said: string;
}

export function useRowCopy(issueKey: string, asks: readonly IssueAskRow[] | undefined): RowCopy {
  const [said, setSaid] = useState("");
  const [failed, setFailed] = useState<string | null>(null);
  const latest = useRef(0);
  const copy = useCallback(
    (row: TreeRow) => {
      const reference = rowReference(row, issueKey, asks);
      if (reference === undefined) return;
      latest.current += 1;
      const mine = latest.current;
      setSaid("");
      setFailed(null);
      void copyText(reference).then((copied) => {
        if (mine !== latest.current) return;
        setSaid(copied ? TREE_WORDS.notes.copied : TREE_WORDS.notes.copyFailed);
        setFailed(copied ? null : row.id);
      });
    },
    [asks, issueKey]
  );
  return { copy, failed, said };
}
