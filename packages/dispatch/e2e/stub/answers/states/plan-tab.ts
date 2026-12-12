/** State of `e2e/plan-tab.stub.e2e.ts`: one issue of a project `PLN` whose spec marks two
 *  requirements, and a plan document whose two tasks serve them, the second needing the first,
 *  approved at its first version by a plan review. */
import { defineState } from "../types";

export interface PlanTabScene {
  readonly issue: string;
}

export const PLAN_TAB_TITLE = "Plan tab";

/** The spec the plan's tasks serve. A `serves` pointer is refused unless it names a block that
 *  exists, so the requirements are written with the issue, before the plan points at one. */
const spec = `:::requirement{#r1}
Every issue page shows a Plan tab.
:::

:::requirement{#r2}
The Plan tab shows the plan review's approval.
:::
`;

export const planTabState = defineState({
  id: "plan-tab",
  fixed: {
    issueKey: "PLN-1",
    specId: "1c276344-05ed-4b25-af4b-06f4e1b06290",
    planId: "4ca181c6-dc9b-4363-a0e4-da41e702a1ba",
    introBlockId: "449f40c6-3deb-4631-8ec0-a9ee32223c71",
    routesBlockId: "74704477-5a94-4083-9c73-be8a4316c525",
    panelBlockId: "4964c501-cfd0-484e-8ce7-453c10b17cf0",
  },
  scene: (ids): PlanTabScene => ({ issue: ids.issueKey }),
  make: async ({ api }) => {
    await api.createProject({ key: "PLN", name: "Planning" });
    const issue = await api.createIssue({ project: "PLN", spec, title: PLAN_TAB_TITLE });
    const plan = await api.createIssueArtifact(issue.key, {
      // A `needs` pointer names a task of the plan's own document, so both tasks are written in
      // the one upload that makes the plan.
      content: `How ${issue.key} is built.

:::plan_task{#t0 serves="dispatch://${issue.key}/spec#b-r1"}
Add the routes.
:::

:::plan_task{#t1 serves="dispatch://${issue.key}/spec#b-r2" needs="dispatch://${issue.key}/artifact/plan-md#b-t0"}
Draw the panel.
:::
`,
      name: "plan.md",
    });
    if (plan.artifact.slug !== "plan-md") {
      throw new Error(`the plan of ${issue.key} took the slug ${plan.artifact.slug}, not plan-md`);
    }
    await api.createPlanReview(plan.artifact.id, 1);
    // The plan's minted block ids, in document order: its opening paragraph and each task's own
    // paragraph (the tasks keep the ids their markdown names).
    const minted = (await api.getArtifactBlocks(plan.artifact.id)).filter(
      (block) => block.type === "paragraph"
    );
    const [intro, routes, panel] = minted;
    if (intro === undefined || routes === undefined || panel === undefined) {
      throw new Error(`the plan of ${issue.key} answered ${minted.length} paragraphs, not 3`);
    }
    return {
      issueKey: issue.key,
      specId: (await api.getIssue(issue.key)).primary_artifact_id,
      planId: plan.artifact.id,
      introBlockId: intro.id,
      routesBlockId: routes.id,
      panelBlockId: panel.id,
    };
  },
});
