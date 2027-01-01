// The Architecture sources section of Settings: the repositories each project imports its
// architecture documents from.

import type { SettingsSectionContribution } from "../../contributions/settings";
import { ArchitectureSourcesSection } from "./ArchitectureSourcesSection";

export const contribution = {
  id: "architecture-sources",
  order: 60,
  Section: ArchitectureSourcesSection,
} satisfies SettingsSectionContribution;
