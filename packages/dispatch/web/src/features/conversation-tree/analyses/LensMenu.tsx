import { MenuItem, MenuPopup, MenuSub, MenuSubTrigger } from "@legion/design/ui";
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { ApiError, api, invokeLensRequest } from "../../../api/client";
import { LoadingLine } from "../../../components/LoadingLine";
import { pageMenu, pageMenuItem } from "../../../theme/classes";
import { endedWithoutVerdict } from "../../writes/keyed-write";
import { useKeyedWrite } from "../../writes/useKeyedWrite";
import type { TreeRow } from "../assemble";
import { conversationTreeKey, nodeAddress } from "../conversation-wire";
import { ROW_ATTRIBUTE } from "../row-name";
import { rowReference } from "../tree-reference";
import { TREE_WORDS } from "../tree-words";
import { analysisRowId } from "./analysis-nodes";
import { descendantOf } from "./descendant-checks";

const WORDS = TREE_WORDS.analyses;

const LANDING_FRAMES = 30;

export interface LensTarget {
  readonly issueKey: string;
  readonly on: string;
  readonly row: string;
  readonly show: (row: string) => void;
  readonly tree: string;
}

export function lensTargetOf(
  row: TreeRow,
  issueKey: string,
  show: (row: string) => void
): LensTarget | undefined {
  if (descendantOf(row.node)?.document === true) return undefined;
  const on =
    row.analysis !== undefined && row.address !== undefined
      ? row.address
      : (rowReference(row.node, issueKey) ?? nodeAddress(row.node));
  return {
    issueKey: descendantOf(row.node)?.issue ?? issueKey,
    on,
    row: row.id,
    show,
    tree: issueKey,
  };
}

export function lensKindsQuery() {
  return queryOptions({
    gcTime: Number.POSITIVE_INFINITY,
    queryFn: () => api.getLensKinds(),
    queryKey: ["lens-kinds"] as const,
    refetchOnWindowFocus: false,
    staleTime: Number.POSITIVE_INFINITY,
  });
}

export function lensRefusal(error: unknown): string {
  if (endedWithoutVerdict(error)) return TREE_WORDS.notes.unknown;
  if (!(error instanceof ApiError)) return TREE_WORDS.notes.refused;
  switch (error.code) {
    case "NODE_GONE":
      return WORDS.refusals.gone;
    case "ARTIFACT_DELETED":
      return WORDS.refusals.deleted;
    case "INVALID_POINTER":
      return WORDS.refusals.kind;
    case "ISSUE_CLOSED":
      return TREE_WORDS.notes.issueClosed;
  }
  if (error.status === 404) return WORDS.refusals.gone;
  if (error.status === 403) return WORDS.refusals.notYours;
  return TREE_WORDS.notes.refused;
}

function nextFrame(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  requestAnimationFrame(() => resolve());
  return promise;
}

function readerStayed(row: string, menus: readonly Element[]): boolean {
  const now = document.activeElement;
  return (
    now === null ||
    now === document.body ||
    now.getAttribute(ROW_ATTRIBUTE) === row ||
    menus.some((menu) => menu.contains(now))
  );
}

async function landOn(
  read: Promise<unknown>,
  target: LensTarget,
  menus: readonly Element[],
  lens: string
): Promise<void> {
  await read.catch(() => undefined);
  for (let frame = 0; frame < LANDING_FRAMES; frame += 1) {
    await nextFrame();
    if (document.activeElement?.getAttribute(ROW_ATTRIBUTE) === lens) return;
    if (!readerStayed(target.row, menus)) return;
    target.show(lens);
  }
}

export function LensMenu({
  onClose,
  target,
}: {
  readonly onClose: () => void;
  readonly target: LensTarget;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [picked, setPicked] = useState<string | undefined>(undefined);
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const kinds = useQuery({ ...lensKindsQuery(), enabled: open });
  const client = useQueryClient();
  const drawn = useRef(false);
  const menus = useRef<readonly Element[]>([]);
  useEffect(() => {
    drawn.current = true;
    return () => {
      drawn.current = false;
    };
  }, []);
  const { issueKey, on, tree } = target;
  const readAgain = () => client.invalidateQueries({ queryKey: conversationTreeKey(tree) });
  const invoke = useKeyedWrite({
    inline: true,
    issue: issueKey,
    label: () => WORDS.writeLabel,
    method: "POST",
    write: (kind: string, bounds) => api.send(invokeLensRequest(issueKey, { kind, on }), bounds),
    onSuccess: (invoked) => {
      if (drawn.current) onClose();
      const read = readAgain();
      if (invoked === null) return;
      void landOn(read, target, menus.current, analysisRowId("lens", invoked.address));
    },
    onError: (error) => {
      setPicked(undefined);
      setRefusal(lensRefusal(error));
      if (endedWithoutVerdict(error)) void readAgain();
    },
  });
  const items = kinds.data?.items ?? [];
  return (
    <MenuSub onOpenChange={setOpen} open={open}>
      <MenuSubTrigger className={pageMenuItem} data-tree-lens="" label={WORDS.lens}>
        <span className="min-w-0 grow truncate">{WORDS.lens}</span>
      </MenuSubTrigger>
      <MenuPopup align="start" aria-label={WORDS.lens} className={pageMenu} data-tree-lens-menu="">
        {kinds.isPending ? (
          <LoadingLine className="px-2 py-1 text-xs" tone="quiet">
            {WORDS.kindsLoading}
          </LoadingLine>
        ) : kinds.isError ? (
          <>
            <p className="px-2 py-1 text-xs text-page-failed" role="alert">
              {WORDS.kindsFailed}
            </p>
            <MenuItem
              className={pageMenuItem}
              closeOnClick={false}
              label={WORDS.readAgain}
              onClick={(event) => {
                event.preventBaseUIHandler();
                void kinds.refetch();
              }}
            >
              <span className="min-w-0 grow truncate">{WORDS.readAgain}</span>
            </MenuItem>
          </>
        ) : (
          items.map((kind) => (
            <MenuItem
              aria-busy={picked === kind.id || undefined}
              className={pageMenuItem}
              closeOnClick={false}
              data-lens-kind={kind.id}
              key={kind.id}
              label={kind.words}
              onClick={(event) => {
                event.preventBaseUIHandler();
                if (picked !== undefined) return;
                menus.current = [
                  event.currentTarget.closest("[data-tree-lens-menu]"),
                  document.querySelector("[data-tree-menu]"),
                ].filter((menu) => menu !== null);
                setRefusal(undefined);
                setPicked(kind.id);
                invoke.mutate(kind.id);
              }}
            >
              <span className="min-w-0 grow">{kind.words}</span>
            </MenuItem>
          ))
        )}
        {refusal === undefined ? null : (
          <p
            className="px-2 py-1 text-xs font-semibold text-page-failed"
            data-tree-lens-refusal=""
            role="alert"
          >
            {refusal}
          </p>
        )}
      </MenuPopup>
    </MenuSub>
  );
}
