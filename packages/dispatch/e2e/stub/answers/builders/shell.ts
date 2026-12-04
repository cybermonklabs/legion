/** Builders for dashboard shell answers (build poll). */
import { defineBuilder } from "../answer";

export const dashboardBuilds = defineBuilder(
  {
    name: "dashboardBuilds",
    route: "/api/v1/dashboard/builds",
    method: "GET",
    status: 200,
  },
  {
    live: ["/assets/index-stub.js"],
    serving: "/assets/index-stub.js",
  }
);
