import type { ReviewRoute } from "../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "excluded",
    name: "machines-redirect",
    pattern: "/machines",
    reason:
      "It opens Agents grouped by machine (ROUTES in web/src/route-data.ts), which the " +
      "`agents-by-machine` entry reviews.",
  },
  {
    kind: "excluded",
    name: "answers-redirect",
    pattern: "/answers",
    reason:
      "It sends its reader on to Done (`/?show=done`, ROUTES in web/src/route-data.ts), which the `done` entry reviews.",
  },
  {
    kind: "excluded",
    name: "replies-redirect",
    pattern: "/replies",
    reason:
      "It opens the Inbox with Threads selected (ROUTES in web/src/route-data.ts), which the `inbox` entry reviews.",
  },
  {
    kind: "excluded",
    name: "delivery-redirect",
    pattern: "/delivery",
    reason:
      "It opens the Inbox (ROUTES in web/src/route-data.ts), which the `inbox` entry reviews (e2e/pipeline.e2e.ts).",
  },
];
