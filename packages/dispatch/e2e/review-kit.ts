// The types and locator helpers of a route's review. Each `*.review.ts` file (web/src) imports only
// these and types from @playwright/test (web/scripts/contributions/kinds/review.ts holds it to that),
// and e2e/review-routes.ts builds its lists from the generated index of those files.

import type { Locator, Page } from "@playwright/test";

import type { WalkRoutePath } from "./two-builds-routes";

export interface ReviewSeed {
  readonly issue: string;
  readonly project: string;
  readonly machine: string;
  readonly person: string;
  readonly broadcast: string;
  readonly projectDocumentSlug: string;
  readonly issueArtifactSlug: string;
  readonly issueVideo?: { readonly issue: string; readonly slug: string };
  readonly priority: string;
  readonly readMarks: SeededReadMarks;
}

export interface SeededReadMarks {
  readonly agents: Readonly<Record<string, readonly string[]>>;
  readonly documents: Readonly<Record<string, number>>;
}

export interface VisualSeed extends ReviewSeed {
  readonly seededAt: string;
}

export type ReviewLayer = "scan" | "shoot" | "shoot-phone";

export type ReviewRoute =
  | {
      readonly kind: "reviewed";
      readonly name: string;
      readonly pattern: WalkRoutePath;
      readonly path: (seed: ReviewSeed) => string;
      readonly ready: (page: Page) => readonly Locator[];
      readonly layers: readonly ReviewLayer[];
      readonly phoneCapture?: "scroll";
    }
  | {
      readonly kind: "excluded";
      readonly name: string;
      readonly pattern: WalkRoutePath;
      readonly reason: string;
    };

export type ReviewedRoute = Extract<ReviewRoute, { kind: "reviewed" }>;

export const WIDE_LAYOUT_MIN_PX = 1280;

export function wideLayout(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) >= WIDE_LAYOUT_MIN_PX;
}

export function inboxAnswerFootDrawn(page: Page): Locator {
  return page
    .getByTestId("inbox-pane")
    .locator("[data-held-foot]")
    .filter({ has: page.locator("[data-ask-answer], [data-ask-box-controls]") });
}

export function inboxApprovalCardDrawn(page: Page): Locator {
  return page
    .getByTestId("inbox-pane")
    .locator("article[data-ask-card]")
    .filter({ has: page.locator("[data-ask-question]") })
    .locator("[data-inbox-approval-content]")
    .getByRole("article", { exact: true, name: "Document" })
    .filter({ hasText: /\S/ });
}

export function documentDrawn(page: Page): readonly Locator[] {
  return [
    page.getByRole("status", { name: "connected" }),
    page.getByRole("textbox", { name: "Document editor" }),
    page
      .getByRole("article", { exact: true, name: "Document" })
      .and(page.locator('[data-document-drawn="true"]')),
  ];
}
