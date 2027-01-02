import type { Artifact, ArtifactBlock, IssueDetails } from "@legion/contracts";
import { parseBlockFragment } from "@legion/contracts/dispatch-block-ref";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { useQueries, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { type To, useLocation } from "react-router-dom";

import { primarySpec, roleDocument } from "../../api/issue-cache";
import { artifactBlocksQuery } from "../../api/queries";
import { treeRowHolding } from "../conversation-tree/tree-here";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { buildIssuePath, type IssueRoute, treeRowOf, treeRowPath } from "../refs/page-routes";
import { uniquePrefixMatch } from "../refs/text-references";
import { queriedItem } from "./useItemLanding";

export type BlockLanding =
  | { readonly kind: "waits" }
  | { readonly kind: "goes"; readonly to: To; readonly drawn: boolean };

type OwnDocument = "spec" | "verification" | "plan" | "none";

const VIEW_DOCUMENTS: Partial<Record<IssueRoute["kind"], OwnDocument>> = {
  conversation: "none",
  dashboard: "none",
  decisions: "none",
  issue: "spec",
  plan: "plan",
  spec: "spec",
  steps: "plan",
  verification: "verification",
};

function namedBlock(address: IssueRoute, search: string, hash: string): string | undefined {
  const named = queriedItem(address, search) !== undefined || treeRowOf(search) !== null;
  if (named || !hash.startsWith("#b-")) return undefined;
  const fragment = parseBlockFragment(hash.slice(3));
  return fragment?.pin === undefined ? fragment?.block : undefined;
}

function heldAs(
  blocks: readonly ArtifactBlock[] | undefined,
  id: string
): ArtifactBlock | undefined {
  const exact = blocks?.find((block) => block.id === id);
  if (exact !== undefined || blocks === undefined || !isIdPrefix(id)) return exact;
  const whole = uniquePrefixMatch(
    blocks.map((block) => block.id),
    id
  );
  return blocks.find((block) => block.id === whole);
}

export function useBlockLanding(
  address: IssueRoute,
  issue: IssueDetails | undefined,
  drawsTree: boolean | undefined,
  follows: boolean
): BlockLanding | undefined {
  const { hash, search } = useLocation();
  const view = follows ? VIEW_DOCUMENTS[address.kind] : undefined;
  const block = view === undefined ? undefined : namedBlock(address, search, hash);
  const spec = primarySpec(issue);
  const verification = roleDocument(issue, "verification");
  const plan = roleDocument(issue, "plan");
  const roles: readonly (Artifact | undefined)[] = [spec, verification, plan];
  const documents = [
    ...roles.filter((document) => document !== undefined),
    ...(issue?.artifacts ?? []).filter(
      (artifact) => artifact.kind === "doc" && !roles.includes(artifact)
    ),
  ];

  const own = view === "spec" ? spec : view === "verification" ? verification : plan;
  const ownRead = useQuery({
    ...artifactBlocksQuery(own?.id ?? ""),
    enabled: block !== undefined && view !== "none" && own !== undefined,
  });
  const ownAwaited = view !== "none" && own !== undefined && ownRead.isPending;
  const ownHeld = block === undefined || view === "none" ? undefined : heldAs(ownRead.data, block);
  const stays = ownHeld !== undefined && (view !== "plan" || ownHeld.type === "plan_task");
  const elsewhere = block !== undefined && !ownAwaited && !stays;

  const row = useQuery({
    ...conversationTreeQuery(address.key),
    enabled: elsewhere && drawsTree === true,
    select: (read) =>
      treeRowHolding(read, "requirement", block) ?? treeRowHolding(read, "check", block),
  });
  const reads = useQueries({
    queries: documents.map((document) => ({
      ...artifactBlocksQuery(document.id),
      enabled: elsewhere,
    })),
  });

  const destination = (): To | "waits" | undefined => {
    if (block === undefined || stays) return undefined;
    if (issue === undefined || ownAwaited || drawsTree === undefined) return "waits";
    if (drawsTree) {
      if (row.isPending) return "waits";
      if (row.data !== undefined) return treeRowPath(issue.key, row.data);
    }
    for (const [index, document] of documents.entries()) {
      const read = reads[index];
      if (read === undefined || read.isPending) return "waits";
      const held = heldAs(read.data, block);
      if (held === undefined) continue;
      const taskless = document === plan && held.type !== "plan_task";
      const kind = document === spec ? "spec" : document === verification ? "verification" : "plan";
      const pathname =
        roles.includes(document) && !taskless
          ? buildIssuePath({ key: issue.key, kind })
          : buildIssuePath({ key: issue.key, kind: "artifact", slug: document.slug });
      return { hash, pathname, search };
    }
    return undefined;
  };

  const to = destination();
  const [drawn, setDrawn] = useState(false);
  if (!drawn && issue !== undefined && to === undefined) setDrawn(true);
  if (to === undefined) return undefined;
  if (to === "waits") return drawn ? undefined : { kind: "waits" };
  return { drawn, kind: "goes", to };
}
