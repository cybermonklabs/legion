import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo, useRef, useState } from "react";

import { canonicalOutlineKey } from "../outline/outline-client";
import type { OutlineHost, OutlineNode, OutlineSource } from "../outline/outline-source";
import { ConstrainedBy } from "./Constraints";
import {
  canonicalConstraints,
  canonicalNodeAddress,
  canonicalNodeLenses,
} from "./canonical-lenses";
import type { LensControlProps } from "./LensControl";
import { type LensActionsRenderer, LensList } from "./LensList";
import { lensQueryKeys, type NodeLenses, nodeLensesQuery } from "./lens-api";

export interface CanonicalLensControls {
  readonly focusLensId: string | undefined;
  readonly issueKey: string;
  readonly onLanded: NonNullable<LensControlProps["onLanded"]>;
  readonly reread: NonNullable<LensControlProps["reread"]>;
  readonly view: OutlineHost;
}

/** The outline and the domain read refresh together. Lens writes have no issue event. */
export function useCanonicalLensControls(
  issueKey: string,
  view: OutlineHost
): CanonicalLensControls {
  const client = useQueryClient();
  const [focusLensId, setFocusLensId] = useState<string>();
  const reread = useCallback(
    async (address: string) => {
      await Promise.all([
        client.invalidateQueries({ queryKey: canonicalOutlineKey(issueKey) }),
        client.invalidateQueries({ queryKey: lensQueryKeys.on(address) }),
      ]);
      await client.fetchQuery({ ...nodeLensesQuery(address), staleTime: 0 });
    },
    [client, issueKey]
  );
  const onLanded = useCallback<NonNullable<LensControlProps["onLanded"]>>((landing) => {
    if (landing.kind === "focus") setFocusLensId(landing.id);
  }, []);
  return { focusLensId, issueKey, onLanded, reread, view };
}

/** Domain components enrich only a node the canonical view already draws. Its stored Lens
 * children provide first paint; an invocation's authoritative API answer replaces that read. */
export function CanonicalLenses({
  controls,
  level = 1,
  node,
  renderActions,
  source,
}: {
  readonly controls: CanonicalLensControls;
  readonly level?: number;
  readonly node: OutlineNode;
  readonly renderActions?: LensActionsRenderer;
  readonly source: OutlineSource;
}): ReactNode {
  const address = canonicalNodeAddress(node);
  const read = useQuery({ ...nodeLensesQuery(address), enabled: false });
  // A domain answer enriches this canonical revision, never a later outline refresh.
  const domain = useRef<{
    readonly read: NodeLenses | undefined;
    readonly source: OutlineSource | undefined;
  }>({ read: read.data, source: undefined });
  if (domain.current.read !== read.data) domain.current = { read: read.data, source };
  const canonical = useMemo(() => canonicalNodeLenses(source, node), [node, source]);
  const constraints = useMemo(
    () => canonicalConstraints(source, node, controls.issueKey),
    [controls.issueKey, node, source]
  );
  return (
    <>
      <ConstrainedBy constraints={constraints} view={controls.view} />
      <LensList
        {...controls}
        issueKey={node.issue ?? controls.issueKey}
        nodeDrawn
        parentLevel={level}
        read={domain.current.source === source ? (read.data ?? canonical) : canonical}
        renderActions={renderActions}
      />
    </>
  );
}
