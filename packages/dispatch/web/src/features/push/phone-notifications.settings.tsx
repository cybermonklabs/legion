// The Phone notifications section of Settings. Its code loads apart from the Settings page's, and
// draws nothing until it has loaded; a load that fails draws nothing at all, as a Dispatch that
// sends no push notifications does.

import { lazy, type ReactNode, Suspense } from "react";

import type { SettingsSectionContribution } from "../../contributions/settings";

const PhoneNotifications = lazy(() =>
  import("./PhoneNotifications").then(
    ({ PhoneNotifications }) => ({ default: PhoneNotifications }),
    () => ({ default: () => null })
  )
);

function PhoneNotificationsSection(): ReactNode {
  return (
    <Suspense fallback={null}>
      <PhoneNotifications />
    </Suspense>
  );
}

export const contribution = {
  id: "phone-notifications",
  order: 100,
  Section: PhoneNotificationsSection,
} satisfies SettingsSectionContribution;
