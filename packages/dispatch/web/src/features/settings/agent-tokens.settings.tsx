// The Agent tokens section of Settings: the reader's tokens, and the dialogs that mint and change them.

import type { SettingsSectionContribution } from "../../contributions/settings";
import { AgentTokensSection } from "./AgentTokensSection";

export const contribution = {
  id: "agent-tokens",
  order: 40,
  Section: AgentTokensSection,
} satisfies SettingsSectionContribution;
