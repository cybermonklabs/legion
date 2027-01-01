import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { artifactBlocksQuery } from "../../../api/queries";
import type { Artifact } from "../../../api/types";
import { keptConversationSwitch } from "../../conversation-tree/conversation-switch";
import type { EditorHandle } from "../../doc/editor";
import { RoleDocumentPanel } from "../../issue-documents/RoleDocumentPanel";
import { useRouteDocument } from "../../issue-documents/route-document";
import { PlanGantt } from "../../plan/PlanGantt";
import { PlanTab } from "../../plan/PlanTab";
import { ServingSteps } from "../../plan/ServingSteps";
import { blockFragment } from "../../refs/block-reference";
import { buildIssuePath } from "../../refs/page-routes";
import { standsFailed } from "../../refs/reference-target";
import { buildReferencePath, documentRoute } from "../../refs/routes";
import { useSetFocusedNode } from "../focused-node";
import { issueAddress } from "../issue-address";
import type { ViewSlotProps } from "./stage";
import { TreeViewPart, useIssueConversationPage } from "./tree-view";

export function ViewPlanSlot({ issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  const { hash, search } = useLocation();
  const navigate = useNavigate();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const page = useIssueConversationPage(issue);
  const inTree = page.views !== "today";
  const treeDrawn = page.views === "tree" || page.views === "both";
  const { drawn } = useRouteDocument(route, issue);
  const plan = drawn.plan;
  const planEditor = useRef<EditorHandle | undefined>(undefined);
  const [knownPlan, setKnownPlan] = useState<string>();
  const setFocusedNode = useSetFocusedNode();
  const blocks = useQuery({ ...artifactBlocksQuery(plan?.id ?? ""), enabled: false });
  const target = address.target;
  const addressedBlock = target?.kind === "block" ? target.id : undefined;
  const told =
    target === undefined ||
    target.kind !== "block" ||
    plan === undefined ||
    blocks.data !== undefined ||
    standsFailed(blocks);
  const holdsTarget =
    addressedBlock !== undefined && (blocks.data ?? []).some(({ id }) => id === addressedBlock);
  useLayoutEffect(() => {
    if (told) onAddressDrawn(holdsTarget);
  }, [holdsTarget, onAddressDrawn, told]);
  const planStepHref = (stepId: string) =>
    `${buildIssuePath({ key: issue.key, kind: "plan" })}${keptConversationSwitch(search)}${blockFragment(stepId)}`;
  const openPlanStep = (stepId: string) => {
    navigate(planStepHref(stepId), { replace: hash === blockFragment(stepId) });
    planEditor.current?.focusBlock(stepId);
  };
  const chooseVersion = (artifact: Artifact, version: number | null) =>
    navigate(buildReferencePath(documentRoute(artifact, version ?? undefined)));
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PlanGantt
        filter={address.filter}
        issue={issue}
        onOpen={openPlanStep}
        onRowFocus={(row) => setFocusedNode(row)}
        reveal={address.task ?? addressedBlock}
      />
      <RoleDocumentPanel
        Tab={PlanTab}
        activated
        active
        artifact={plan}
        isClosed={issue.closed_at !== null}
        issueKey={issue.key}
        onEditorHandle={(editor) => {
          planEditor.current = editor;
        }}
        onVersionChange={chooseVersion}
        tab="plan"
        waits={inTree && plan !== undefined && knownPlan !== plan.id}
      >
        {plan === undefined ? null : (
          <ServingSteps
            artifact={plan}
            inTree={inTree}
            issueKey={issue.key}
            key={plan.id}
            onKnown={setKnownPlan}
          >
            {(steps, onDrawn) =>
              treeDrawn ? (
                <TreeViewPart
                  issue={issue}
                  onDrawn={onDrawn}
                  plan={{ hrefOf: planStepHref, onOpen: openPlanStep, steps }}
                  view="plan"
                />
              ) : null
            }
          </ServingSteps>
        )}
      </RoleDocumentPanel>
    </div>
  );
}
