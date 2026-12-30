const timelineDetail = {
  timelineSummary: "/api/timeline/summary",
  timelineRoles: "/api/timeline/roles",
  timelineSessions: "/api/timeline/sessions",
  timelineMarkers: "/api/timeline/markers",
  timelineTranscript: "/api/timeline/transcript",
  timelineSkills: "/api/timeline/skills",
  timelineSkillSubagents: "/api/timeline/skill-subagents",
  timelineWorkflowSkillSessions: "/api/timeline/workflow-skill-sessions",
} as const;

export const apiRoutes = {
  guide: "/api",
  openapi: "/api/openapi.json",
  preview: "/api/preview",
  health: "/healthz",
  overview: "/api/overview",
  overviewCheckin: "/api/overview/checkin",
  overviewCheckinPage: "/api/overview/checkin/page",
  overviewWork: "/api/overview/work",
  overviewWorkPage: "/api/overview/work/page",
  overviewShouldMovePage: "/api/overview/work/should-move/page",
  timeline: "/api/timeline",
  ...timelineDetail,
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

export type ApiRoute = (typeof apiRoutes)[keyof typeof apiRoutes];

export const timelineDetailRoutes = Object.values(timelineDetail);
