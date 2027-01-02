import { documentDrawn, type ReviewRoute, wideLayout } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "issue-dashboard",
    path: (seed) => `/issues/${seed.issue}/dashboard`,
    pattern: "/issues/:key/*",
    ready: (page) => {
      const panel = page.locator("#issue-dashboard-panel");
      return [
        panel.getByTestId("dashboard-waiting-count"),
        panel.getByRole("region", { exact: true, name: "Progress" }),
        panel.locator('[role="meter"][aria-label="Checks passed"]:not([aria-valuemax="0"])'),
      ];
    },
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot", "shoot-phone"],
    name: "issue-spec",
    phoneCapture: "scroll",
    path: (seed) => `/issues/${seed.issue}/spec`,
    pattern: "/issues/:key/*",
    ready: (page) => {
      const wideEnoughForMargin = wideLayout(page);
      return wideEnoughForMargin
        ? [
            ...documentDrawn(page),
            page
              .locator("[data-margin-item] [data-decision-statements]")
              .getByText("One command, a seeded corpus, a signed-in browser."),
          ]
        : documentDrawn(page);
    },
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "issue-conversation",
    path: (seed) => `/issues/${seed.issue}/conversation`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.getByRole("list", { name: "Conversation turns" })],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "issue-children",
    path: (seed) => `/issues/${seed.issue}/children`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.locator("#issue-children-panel > ul > li").first()],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "issue-artifacts",
    path: (seed) => `/issues/${seed.issue}/artifacts`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.getByTestId("artifact-spec")],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "issue-file-video",
    path: (seed) => {
      if (seed.issueVideo === undefined) throw new Error("the review corpus has no video issue");
      return `/issues/${seed.issueVideo.issue}/artifacts/${seed.issueVideo.slug}`;
    },
    pattern: "/issues/:key/*",
    ready: (page) => [page.locator("video[data-file-view-drawn]")],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "issue-activity",
    path: (seed) => `/issues/${seed.issue}/activity`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.getByRole("list", { name: "Issue activity" })],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "issue-plan",
    path: (seed) => `/issues/${seed.issue}/plan`,
    pattern: "/issues/:key/*",
    ready: (page) => [
      page.getByTestId("plan-task-needs").getByRole("link", { name: "Write the route table." }),
      page.getByTestId("plan-tab").locator("a.dispatch-reference svg[data-status-glyph]"),
    ],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "issue-verification",
    path: (seed) => `/issues/${seed.issue}/verification`,
    pattern: "/issues/:key/*",
    ready: (page) => [
      page.getByTestId("verification-tab").locator("a.dispatch-reference svg[data-status-glyph]"),
    ],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "issue-decisions",
    path: (seed) => `/issues/${seed.issue}/decisions`,
    pattern: "/issues/:key/*",
    ready: (page) => [
      page.getByRole("region", { name: "Waiting for your review" }),
      page
        .locator("[data-decision-statements]")
        .getByRole("link", { name: "One command, a seeded corpus, a signed-in browser." }),
    ],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "issue-artifact",
    path: (seed) => `/issues/${seed.issue}/artifacts/${seed.issueArtifactSlug}`,
    pattern: "/issues/:key/*",
    ready: documentDrawn,
  },
];
