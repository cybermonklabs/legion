// The Legion daemons section of Settings: the Legion daemon whose state changes Dispatch records
// for each project.

import type { SettingsSectionContribution } from "../../contributions/settings";
import { LegionDaemonsSection } from "./LegionDaemonsSection";

export const contribution = {
  id: "legion-daemons",
  order: 90,
  Section: LegionDaemonsSection,
} satisfies SettingsSectionContribution;
