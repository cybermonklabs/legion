// The Preview section of Settings: the reader's choice of each feature that is still a preview.
// It holds the choices of two features, the issue page's and the search bar's answer card, so it
// sits with the Settings page rather than in either feature.

import type { ReactNode } from "react";

import type { SettingsSectionContribution } from "../../contributions/settings";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { IssuePagePreference } from "../issue-page/IssuePagePreference";
import { AnswerCardPreference } from "./AnswerCardPreference";

function Preview(): ReactNode {
  return (
    <section aria-labelledby="preview-heading">
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="preview-heading">
        Preview
      </h2>
      <IssuePagePreference />
      <AnswerCardPreference />
    </section>
  );
}

export const contribution = {
  id: "preview",
  order: 80,
  Section: Preview,
} satisfies SettingsSectionContribution;
