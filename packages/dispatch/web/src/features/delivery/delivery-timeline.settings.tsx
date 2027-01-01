// The Delivery timeline section of Settings: which repository deploys, and whose merged pull
// requests the timeline counts.

import type { ReactNode } from "react";

import type { SettingsSectionContribution } from "../../contributions/settings";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { DeliverySettingsForm } from "./DeliverySettingsForm";

function DeliveryTimeline(): ReactNode {
  return (
    <section aria-labelledby="delivery-timeline-heading">
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="delivery-timeline-heading">
        Delivery timeline
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        Which repository deploys, and whose merged pull requests count. Saving verifies the Dispatch
        GitHub App can read the deploy repository.
      </p>
      <DeliverySettingsForm />
    </section>
  );
}

export const contribution = {
  id: "delivery-timeline",
  order: 70,
  Section: DeliveryTimeline,
} satisfies SettingsSectionContribution;
