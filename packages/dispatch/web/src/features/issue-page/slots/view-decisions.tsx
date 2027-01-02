import { hashKey, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { issueAsksQuery, whoAmIQuery } from "../../../api/queries";
import { useRowReads } from "../../../hooks/row-reads";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { useAddressTarget } from "../address-target";
import { DecisionsFilterBody } from "../decisions-filter/DecisionsFilterBody";
import { issueAddress } from "../issue-address";
import { artifactsBySlug } from "../issue-artifacts";
import { NoTooltips } from "../NoTooltips";
import { useOutlineReads } from "../outline-reads";
import { useOutlineRequest } from "../outline-request";
import { EMPTY_STATE_LINES } from "../page-words";
import { presetView } from "../presets";
import type { ReadKey } from "../tree-read-state";
import { treeReadKeys } from "../useIssueTree";
import { useTellsAddressDrawn } from "./refused-reads";
import type { ViewSlotProps } from "./stage";

const OWN_READS: readonly ReadKey[] = ["issue-decisions", "asks"];

export function ViewDecisionsSlot({
  acts,
  issue,
  onAddressDrawn,
  route,
}: ViewSlotProps): ReactNode {
  const { hash, search } = useLocation();
  const specSlug = primarySpec(issue)?.slug;
  const address = issueAddress(route, search, hash, specSlug);
  const { failed, names, published, readsSettled, root } = useOutlineReads(issue, OWN_READS);
  const ownLine = [issueDecisionsQuery(issue.key, true), issueAsksQuery(issue.key)];
  useRowReads(
    treeReadKeys(issue).filter(
      (key) => !ownLine.some(({ queryKey }) => hashKey(queryKey) === hashKey(key))
    )
  );
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const { named, reveal } = useAddressTarget(root, address);
  const tells = useTellsAddressDrawn(failed, readsSettled, OWN_READS, onAddressDrawn);
  const view = useMemo(
    () => presetView(root, "decisions", address.filter, named),
    [address.filter, named, root]
  );
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  const request = useOutlineRequest();
  return (
    <NoTooltips>
      <DecisionsFilterBody
        {...(acts === undefined ? {} : { addressActs: acts })}
        artifacts={artifacts}
        emptyLine={
          address.filter.trim() === "" ? EMPTY_STATE_LINES.decisions : EMPTY_STATE_LINES.no_match
        }
        holdsEscape
        isClosed={issue.closed_at !== null}
        issue={issue}
        namesLine={names}
        {...(tells ? { onRevealDrawn: onAddressDrawn } : {})}
        published={published}
        reader={viewer}
        request={request}
        reveal={reveal?.at(-1)?.id}
        root={root}
        view={view.root}
      />
    </NoTooltips>
  );
}
