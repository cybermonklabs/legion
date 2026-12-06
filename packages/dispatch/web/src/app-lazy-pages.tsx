import { lazy } from "react";

// Every lazy dashboard page. The two-builds test holds these to the routes its browser walk visits.
export const IssuePage = lazy(() =>
  import("./features/issue-page/IssuePage").then((module) => ({ default: module.IssuePage }))
);

export const ProjectPage = lazy(() =>
  import("./features/project/ProjectPage").then((module) => ({ default: module.ProjectPage }))
);

export const DocumentPage = lazy(() =>
  import("./features/document/DocumentPage").then((module) => ({ default: module.DocumentPage }))
);

export const PrioritiesPage = lazy(() =>
  import("./features/priorities/PrioritiesPage").then((module) => ({
    default: module.PrioritiesPage,
  }))
);

export const PriorityPage = lazy(() =>
  import("./features/priorities/PriorityPage").then((module) => ({ default: module.PriorityPage }))
);

export const AgentsPage = lazy(() =>
  import("./features/agents/AgentsPage").then((module) => ({ default: module.AgentsPage }))
);

export const MachinesPage = lazy(() =>
  import("./features/machines/MachinesPage").then((module) => ({ default: module.MachinesPage }))
);

export const MachinePage = lazy(() =>
  import("./features/machines/MachinePage").then((module) => ({ default: module.MachinePage }))
);

export const AgentArtifactPage = lazy(() =>
  import("./features/artifacts/AgentArtifactPage").then((module) => ({
    default: module.AgentArtifactPage,
  }))
);

export const BroadcastsPage = lazy(() =>
  import("./features/agents/BroadcastsPage").then((module) => ({ default: module.BroadcastsPage }))
);

export const BroadcastPage = lazy(() =>
  import("./features/agents/BroadcastPage").then((module) => ({ default: module.BroadcastPage }))
);

export const DeliveryPage = lazy(() =>
  import("./features/delivery/DeliveryPage").then((module) => ({ default: module.DeliveryPage }))
);

export const PipelinePage = lazy(() =>
  import("./features/delivery/PipelinePage").then((module) => ({ default: module.PipelinePage }))
);

export const AnswersPage = lazy(() =>
  import("./features/answers/AnswersPage").then((module) => ({ default: module.AnswersPage }))
);
export const PersonPage = lazy(() =>
  import("./features/people/PersonPage").then((module) => ({ default: module.PersonPage }))
);

export const SettingsPage = lazy(() =>
  import("./features/settings/SettingsPage").then((module) => ({ default: module.SettingsPage }))
);
