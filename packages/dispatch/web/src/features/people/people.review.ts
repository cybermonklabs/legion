import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "person",
    path: (seed) => `/people/${encodeURIComponent(seed.person)}`,
    pattern: "/people/:login",
    ready: (page) => [
      page.getByRole("region", { exact: true, name: "Person" }),
      page
        .getByRole("list", { name: "Person nodes" })
        .getByText("Thanks - the order the sender ticked is the whole point."),
    ],
  },
];
