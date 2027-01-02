import type { BrowserContext, Locator, Page } from "@playwright/test";

import type { ReviewSeed } from "./review-kit";
import type { WalkRoutePath } from "./two-builds-routes";

export interface LayoutSeed extends ReviewSeed {
  readonly agentSession: string;
  readonly agentArtifactSlug: string;
  readonly doneAnswered: string;
  readonly inboxApproval: string;
  readonly seededAt: string;
}

export const AGENT_PICTURE = "layout-stress-screenshot-of-the-issue-header-at-1280.png";
export const AGENT_REPLY_OPENING = "The audit is read.";
export const ARCHITECTURE_REPO = "acme/layout-architecture";
export const STRESS_LABELS = [
  "dispatch",
  "layout",
  "issue-header",
  "inbox",
  "accessibility",
  "regression",
  "phone-width",
  "needs-design-review",
  "customer-visible",
  "performance-budget",
  "browser-test",
  "priority-escalation",
  "mw".repeat(20),
];

export interface LayoutState {
  readonly name: string;
  readonly act: (page: Page, seed: LayoutSeed) => Promise<void>;
  readonly after?: string;
  readonly requiredGroups?: readonly string[];
}

export interface LayoutRoute {
  readonly name: string;
  readonly pattern: WalkRoutePath;
  readonly path: (seed: LayoutSeed) => string;
  readonly ready: (page: Page) => readonly Locator[];
  readonly prepare?: (context: BrowserContext) => Promise<void>;
  readonly states?: readonly LayoutState[];
  readonly requiredGroups?: readonly string[];
  readonly minElements?: { readonly count: number; readonly reason: string };
  readonly reuseWide?: true;
  readonly fillsWidth?: true;
}
