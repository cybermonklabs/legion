import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { TooltipCallerEntry } from "@legion/design/checks/design-app";

const source = fileURLToPath(new URL("../src/", import.meta.url));

export const DELIVERY_TOOLTIP_CALLERS: readonly TooltipCallerEntry[] = [
  {
    component: "ComponentRow",
    file: join(source, "features/architecture/ArchitecturePage.tsx"),
    cases: [{ id: "architecture-component-status", route: "project", context: "page" }],
  },
  {
    component: "CredentialRecordFacts",
    file: join(source, "features/credentials/CredentialRecordFacts.tsx"),
    cases: [{ id: "machine-login-box-thumbprint", route: "machine-login", context: "page" }],
  },
  {
    component: "renderCellData",
    file: join(source, "features/credentials/RevocableList.tsx"),
    cases: [{ id: "settings-signin-thumbprint", route: "settings", context: "page" }],
  },
  {
    component: "DeliverySettingsFields",
    file: join(source, "features/delivery/DeliverySettingsForm.tsx"),
    cases: [
      { id: "settings-delivery-repository", route: "settings", context: "page" },
      { id: "settings-delivery-workflow", route: "settings", context: "page" },
      { id: "settings-delivery-apply-step", route: "settings", context: "page" },
      { id: "settings-delivery-staging-e2e", route: "settings", context: "page" },
      { id: "settings-delivery-staging-deploy", route: "settings", context: "page" },
      { id: "settings-delivery-checks-rollup", route: "settings", context: "page" },
      { id: "settings-delivery-checks-workflow", route: "settings", context: "page" },
      { id: "delivery-setup-repository", route: "delivery", context: "page" },
      { id: "delivery-setup-workflow", route: "delivery", context: "page" },
      { id: "delivery-setup-apply-step", route: "delivery", context: "page" },
      { id: "delivery-setup-staging-e2e", route: "delivery", context: "page" },
      { id: "delivery-setup-staging-deploy", route: "delivery", context: "page" },
      { id: "delivery-setup-checks-rollup", route: "delivery", context: "page" },
      { id: "delivery-setup-checks-workflow", route: "delivery", context: "page" },
    ],
  },
  {
    component: "MeasuresPanel",
    file: join(source, "features/delivery/MeasuresPanel.tsx"),
    cases: [
      { id: "delivery-measures-issue", route: "delivery", context: "page" },
      { id: "delivery-measures-overflow", route: "delivery", context: "page" },
    ],
  },
  {
    component: "usePRColumns",
    file: join(source, "features/delivery/PRList.tsx"),
    cases: [
      { id: "delivery-pr-merged", route: "delivery", context: "page" },
      { id: "delivery-pr-id", route: "delivery", context: "page" },
      { id: "delivery-pr-title", route: "delivery", context: "page" },
      { id: "delivery-pr-parent-agent", route: "delivery", context: "page" },
      { id: "delivery-pr-lead-time", route: "delivery", context: "page" },
    ],
  },
  {
    component: "CardTitle",
    file: join(source, "features/delivery/PipelinePage.tsx"),
    cases: [
      { id: "pipeline-card-pr-ci", route: "pipeline", context: "page" },
      { id: "pipeline-card-staging-e2e", route: "pipeline", context: "page" },
      { id: "pipeline-card-staging-apply", route: "pipeline", context: "page" },
      { id: "pipeline-card-production-apply", route: "pipeline", context: "page" },
      { id: "pipeline-card-merge-to-production", route: "pipeline", context: "page" },
      { id: "pipeline-card-opened-to-merge", route: "pipeline", context: "page" },
    ],
  },
  {
    component: "SessionGroupsEditor",
    file: join(source, "features/delivery/SessionGroupsEditor.tsx"),
    cases: [{ id: "delivery-session-group-label", route: "delivery", context: "page" }],
  },
  {
    component: "SourceFreshness",
    file: join(source, "features/delivery/SourceFreshness.tsx"),
    cases: [
      { id: "delivery-freshness-prs", route: "delivery", context: "page" },
      { id: "delivery-freshness-runs", route: "delivery", context: "page" },
      { id: "delivery-freshness-ci", route: "delivery", context: "page" },
      { id: "delivery-freshness-dispatch", route: "delivery", context: "page" },
      { id: "delivery-freshness-agents", route: "delivery", context: "page" },
      { id: "delivery-freshness-events", route: "delivery", context: "page" },
      { id: "delivery-freshness-unfetchable", route: "delivery", context: "page" },
      { id: "pipeline-freshness-prs", route: "pipeline", context: "page" },
      { id: "pipeline-freshness-runs", route: "pipeline", context: "page" },
      { id: "pipeline-freshness-ci", route: "pipeline", context: "page" },
      { id: "pipeline-freshness-dispatch", route: "pipeline", context: "page" },
      { id: "pipeline-freshness-agents", route: "pipeline", context: "page" },
      { id: "pipeline-freshness-events", route: "pipeline", context: "page" },
      { id: "pipeline-freshness-unfetchable", route: "pipeline", context: "page" },
    ],
  },
  {
    component: "Timeline",
    file: join(source, "features/delivery/Timeline.tsx"),
    cases: [
      { id: "delivery-timeline-deploys", route: "delivery", context: "page" },
      { id: "delivery-timeline-merges", route: "delivery", context: "page" },
      { id: "delivery-timeline-priority", route: "delivery", context: "page" },
      { id: "delivery-timeline-no-issue", route: "delivery", context: "page" },
    ],
  },
  {
    component: "PaneBody",
    file: join(source, "features/machines/WindowDrawing.tsx"),
    cases: [
      { id: "machine-pane-others-drawn", route: "machine", context: "page" },
      { id: "machine-pane-others-fallback", route: "machine", context: "page" },
      { id: "machine-pane-others-unnamed", route: "machine", context: "page" },
    ],
  },
];
