// The GitHub account section of Settings.

import type { SettingsSectionContribution } from "../../contributions/settings";
import { GitHubAccountSection } from "./GitHubAccountSection";

export const contribution = {
  id: "github-account",
  order: 30,
  Section: GitHubAccountSection,
} satisfies SettingsSectionContribution;
