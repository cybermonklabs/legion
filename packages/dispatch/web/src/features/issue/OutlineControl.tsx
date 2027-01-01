import type { IssueDetails } from "@legion/contracts";
import { Button, PaletteScope } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { useLocation, useNavigate } from "react-router-dom";
import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { assembleTree, isAskedBack, treeMap } from "../conversation-tree/assemble";
import { TreeMap } from "../conversation-tree/TreeMap";
import { TREE_WORDS } from "../conversation-tree/tree-words";
import { useConversationTree } from "../conversation-tree/useConversationTree";
import { CONTROL_LABELS } from "../issue-page/page-words";
import { buildIssuePath, treeRowOf, treeRowPath } from "../refs/page-routes";
import { AppDialog } from "../shell/AppDialog";
import { keptConversationSwitch } from "./conversation-switch";

/** The list of the conversation, which has no room beside it on a narrow window, as a sheet. */
export function OutlineControl({ issue }: { readonly issue: IssueDetails }): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <PaletteScope name="page">
      <Button aria-expanded={open} aria-haspopup="dialog" onClick={() => setOpen(true)}>
        {CONTROL_LABELS.outline}
      </Button>
      {open ? <OutlineSheet issue={issue} onClose={() => setOpen(false)} /> : null}
    </PaletteScope>
  );
}

function OutlineSheet({
  issue,
  onClose,
}: {
  readonly issue: IssueDetails;
  readonly onClose: () => void;
}): ReactNode {
  const { search } = useLocation();
  const navigate = useNavigate();
  const close = useRef<HTMLButtonElement>(null);
  const read = useConversationTree(issue.key, true);
  const reader = useQuery(whoAmIQuery()).data?.login;
  const asks = useQuery(issueAsksQuery(issue.key)).data;
  const maySettle = issue.closed_at === null && read.first?.may_settle === true;
  const tree = useMemo(() => assembleTree(read.nodes), [read.nodes]);
  const entries = useMemo(() => {
    const askedBack = new Set(asks?.filter(isAskedBack).map((ask) => ask.id));
    return treeMap(tree, maySettle, reader, askedBack);
  }, [asks, maySettle, reader, tree]);
  const addressed = treeRowOf(search);
  const open = (row: string) => {
    // The tree shows the row an address names once, so a second pick of it first leaves the row.
    const again = row === addressed;
    flushSync(() => {
      onClose();
      if (again) {
        navigate(
          {
            pathname: buildIssuePath({ key: issue.key, kind: "conversation" }),
            search: keptConversationSwitch(search),
          },
          { replace: true }
        );
      }
    });
    navigate(treeRowPath(issue.key, row), { replace: again });
  };
  return (
    <AppDialog
      className="flex max-h-[85dvh] flex-col gap-2"
      data-testid="issue-outline-sheet"
      initialFocusRef={close}
      label={TREE_WORDS.contents}
      onClose={onClose}
      placement="bottom"
    >
      <div className="flex items-center justify-between">
        <h2 className="text-sm font-semibold">{TREE_WORDS.contents}</h2>
        <Button onClick={onClose} ref={close}>
          {CONTROL_LABELS.close}
        </Button>
      </div>
      {read.first === undefined && read.error !== null ? (
        <QueryError
          error={read.error}
          message={TREE_WORDS.failed}
          onRetry={read.retry}
          retrying={read.retrying}
        />
      ) : read.first !== undefined && entries.length === 0 ? (
        <p className="text-page-muted">{TREE_WORDS.empty}</p>
      ) : (
        <div className="min-h-0 overflow-y-auto any-pointer-coarse:[&_a]:h-11" tabIndex={-1}>
          <TreeMap current={addressed ?? undefined} entries={entries} onPick={open} />
        </div>
      )}
    </AppDialog>
  );
}
