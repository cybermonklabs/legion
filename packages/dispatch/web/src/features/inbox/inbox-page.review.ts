import {
  inboxAnswerFootDrawn,
  inboxApprovalCardDrawn,
  type ReviewRoute,
  wideLayout,
} from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan", "shoot", "shoot-phone"],
    name: "inbox",
    path: () => "/",
    pattern: "/",
    ready: (page) => {
      const heading = page.getByRole("heading", { level: 1, name: /^Inbox( \d+)?$/ });
      const wideEnoughForPane = wideLayout(page);
      return wideEnoughForPane
        ? [heading, inboxAnswerFootDrawn(page).first().or(inboxApprovalCardDrawn(page).first())]
        : [
            heading
              .or(page.getByRole("button", { exact: true, name: "Back to the Inbox list" }))
              .first(),
          ];
    },
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "done",
    path: () => "/?show=done",
    pattern: "/",
    ready: (page) => [
      page
        .locator('[data-done-control][aria-pressed="true"]')
        .or(page.locator("[data-inbox-phone-bar] h1").filter({ hasText: /^Done$/ }))
        .or(page.getByRole("button", { exact: true, name: "Back to the Inbox list" }))
        .filter({ visible: true })
        .first(),
      page
        .locator("[data-inbox-row] [data-done-act-line]")
        .or(page.locator('[data-inbox-pane-body="answered"]'))
        .filter({ visible: true })
        .first(),
    ],
  },
  {
    kind: "excluded",
    name: "credentials",
    pattern: "/credentials/*",
    reason:
      "It draws InboxPage, the same component as / (the inbox entry of ROUTES, web/src/route-data.ts).",
  },
];
