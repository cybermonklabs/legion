/** Builders for projects and priorities answers. */
import { defineBuilder } from "../answer";

export const projects = defineBuilder(
  {
    name: "projects",
    route: "/api/v1/projects",
    method: "GET",
    status: 200,
  },
  []
);

export const priorities = defineBuilder(
  {
    name: "priorities",
    route: "/api/v1/priorities",
    method: "GET",
    status: 200,
  },
  {
    priorities: [],
    work_under_no_priority: { count: 0, by_project: {}, issues: [] },
    priority_work_parked: { count: 0, by_priority: {}, issues: [] },
    empty:
      "No priority is live now, so the list is empty. Write one, then say which work advances it.",
  }
);

/** `GET /api/v1/projects/{key}/architecture-sources`: none by default. */
export const architectureSources = defineBuilder(
  {
    name: "architectureSources",
    route: "/api/v1/projects/{key}/architecture-sources",
    method: "GET",
    status: 200,
  },
  []
);
