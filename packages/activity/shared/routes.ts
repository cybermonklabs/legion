/**
 * The path of each route of the Activity API. The server registers each route at its path here
 * (`defineRoute({ path: apiRoutes.<name> })`), and the pages, the browser tests and the speed tools
 * read it from here, through `page-markers.ts`, so no copy of a path can drift from the route. The
 * module holds plain values: the pages' code imports it, and it imports nothing of the server.
 */
export const apiRoutes = {
  overview: "/api/overview",
  overviewCheckin: "/api/overview/checkin",
  overviewCheckinPage: "/api/overview/checkin/page",
  overviewWork: "/api/overview/work",
  overviewWorkPage: "/api/overview/work/page",
  overviewShouldMovePage: "/api/overview/work/should-move/page",
  timeline: "/api/timeline",
  timelineSummary: "/api/timeline/summary",
  timelineRoles: "/api/timeline/roles",
  timelineSessions: "/api/timeline/sessions",
  timelineMarkers: "/api/timeline/markers",
  timelineTranscript: "/api/timeline/transcript",
  timelineSkills: "/api/timeline/skills",
  timelineSkillSubagents: "/api/timeline/skill-subagents",
  timelineWorkflowSkillSessions: "/api/timeline/workflow-skill-sessions",
  experiment: "/api/experiment",
  experimentList: "/api/experiment/list",
  pulls: "/api/pulls",
  pullsDetail: "/api/pulls/detail",
  ask: "/api/ask",
  askStatus: "/api/ask/status",
  askCancel: "/api/ask/cancel",
  askTranscript: "/api/ask/transcript",
  changeEffect: "/api/change-effect",
  changeEffectCases: "/api/change-effect/cases",
  changeEffectMerge: "/api/change-effect/merge",
} as const;

/** The name of a route of the Activity API. */
export type ApiRoute = keyof typeof apiRoutes;
