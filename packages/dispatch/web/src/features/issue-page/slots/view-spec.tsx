import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec, roleDocument } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { EVENT_FRESH } from "../../refs/reference-target";
import { useAddressTarget } from "../address-target";
import { AuthoredConversationProjection } from "../ConversationAuthoring";
import { useOutlineEditing } from "../IssuePresetPanels";
import { briefCounts } from "../IssueThreeThings";
import { issueAddress } from "../issue-address";
import { NoTooltips } from "../NoTooltips";
import { useOutlineReads } from "../outline-reads";
import { useOutlineRequest } from "../outline-request";
import { EMPTY_STATE_LINES } from "../page-words";
import { presetView } from "../presets";
import { SpecFilterBody } from "../spec-filter/SpecFilterBody";
import { nodesInOrder } from "../tree-keys";
import { blocksKey, type ReadKey } from "../tree-read-state";
import { useTellsAddressDrawn } from "./refused-reads";
import type { ViewSlotProps } from "./stage";

export function ViewSpecSlot({ acts, issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  const { hash, search } = useLocation();
  const specSlug = primarySpec(issue)?.slug;
  const address = issueAddress(route, search, hash, specSlug);
  const { failed, names, namesHeld, published, readsHeld, readsSettled, root } =
    useOutlineReads(issue);
  const counts = useMemo(
    () => briefCounts({ namesHeld, readsHeld, root }, address.filter),
    [address.filter, namesHeld, readsHeld, root]
  );
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const { named, reveal } = useAddressTarget(root, address);
  const revealed = reveal?.at(-1)?.id;
  const view = useMemo(
    () => presetView(root, "spec", address.filter, named),
    [address.filter, named, root]
  );
  const documents = [primarySpec(issue), roleDocument(issue, "verification")];
  const own: readonly ReadKey[] = [
    "coverage",
    "results",
    "issue-decisions",
    "asks",
    ...documents.flatMap((one) => (one === undefined ? [] : [blocksKey(one.id)])),
  ];
  const tells = useTellsAddressDrawn(failed, readsSettled, own, onAddressDrawn);
  useLayoutEffect(() => {
    if (!tells) return;
    const rows = nodesInOrder(view.root).slice(1);
    onAddressDrawn(rows.some(({ id }) => id === revealed));
  }, [onAddressDrawn, revealed, tells, view.root]);
  const request = useOutlineRequest();
  const { onEditing, panels } = useOutlineEditing(issue);
  return (
    <NoTooltips>
      {}
      <div className="mx-auto flex w-full max-w-[1080px] min-w-0 flex-col max-[761px]:-mr-1 max-[761px]:-ml-2.5 max-[761px]:w-auto">
        <AuthoredConversationProjection
          issue={issue.key}
          kind="requirement"
          visible={address.filter === ""}
        >
          {(hasAuthoredContent) => (
            <SpecFilterBody
              {...(acts === undefined ? {} : { addressActs: acts })}
              context={view.context}
              counts={counts}
              emptyLine={
                address.filter === "" ? EMPTY_STATE_LINES.spec : EMPTY_STATE_LINES.no_match
              }
              hasAuthoredContent={hasAuthoredContent}
              holdsEscape={address.filter !== ""}
              issue={issue}
              namesLine={names}
              onEditing={onEditing}
              published={published}
              reader={viewer}
              readsSettled={readsSettled}
              {...(request === undefined ? {} : { request })}
              {...(revealed === undefined ? {} : { reveal: revealed })}
              root={root}
              view={view.root}
            />
          )}
        </AuthoredConversationProjection>
      </div>
      {panels}
    </NoTooltips>
  );
}
