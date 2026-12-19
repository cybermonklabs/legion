/** Builders for projects and priorities answers, and a project's architecture. */
import { defineBuilder, defineTextBuilder } from "../answer";

export const projects = defineBuilder(
  {
    name: "projects",
    route: "/api/v1/projects",
    method: "GET",
    status: 200,
  },
  []
);

export const priorities = defineTextBuilder(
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

/** `GET /api/v1/priorities/{id}/history`: a priority's own fields and the issues that took it up,
 *  newest first; none by default. */
export const priorityHistory = defineBuilder(
  {
    name: "priorityHistory",
    route: "/api/v1/priorities/{id}/history",
    method: "GET",
    status: 200,
  },
  []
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

/** `GET /api/v1/settings/architecture-sources`: every project's architecture sources, none by
 *  default. */
export const settingsArchitectureSources = defineBuilder(
  {
    name: "settingsArchitectureSources",
    route: "/api/v1/settings/architecture-sources",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/settings/project-default-assignees`: each project's default assignee, none by
 *  default. */
export const projectDefaultAssignees = defineBuilder(
  {
    name: "projectDefaultAssignees",
    route: "/api/v1/settings/project-default-assignees",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/settings/delivery`: the deployment's delivery settings; null by default, a
 *  deployment that wrote none. */
export const deliverySettings = defineBuilder(
  {
    name: "deliverySettings",
    route: "/api/v1/settings/delivery",
    method: "GET",
    status: 200,
  },
  null
);

/** `GET /api/v1/projects/{key}/legion/daemon`: the Legion daemon a project's state is read from;
 *  null by default, a project that names none. */
export const legionDaemon = defineBuilder(
  {
    name: "legionDaemon",
    route: "/api/v1/projects/{key}/legion/daemon",
    method: "GET",
    status: 200,
  },
  null
);

/** `GET /api/v1/projects/{key}/architecture`: the project's component tree as its sources last
 *  synced it, by default no source and no component. */
export const projectArchitecture = defineTextBuilder(
  {
    name: "projectArchitecture",
    route: "/api/v1/projects/{key}/architecture",
    method: "GET",
    status: 200,
  },
  {
    sources: [],
    totals: {
      issues_done: 0,
      issues_total: 0,
      unassigned: 0,
      not_architectural: 0,
      components_without_work: 0,
      retired_links: 0,
    },
    unassigned: [],
    not_architectural: [],
    retired_links: [],
    components: [],
  }
);
