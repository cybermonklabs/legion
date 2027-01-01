// The Projects section of Settings: the projects of this Dispatch, and the form that adds one.

import type { SettingsSectionContribution } from "../../contributions/settings";
import { ProjectsSection } from "./ProjectsSection";

export const contribution = {
  id: "projects",
  order: 10,
  Section: ProjectsSection,
} satisfies SettingsSectionContribution;
