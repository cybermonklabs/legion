// The Members section of Settings, for an administrator alone: a person who is not one is told
// nothing about members, and the page asks for none. Its code loads apart from the page's, and a
// load that fails says so in the section's own place.

import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense } from "react";

import { meQuery } from "../../api/queries";
import type { SettingsSectionContribution } from "../../contributions/settings";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { ErrorBoundary } from "../shell/ErrorBoundary";

const MembersSection = lazy(() =>
  importWhenOnline(() => import("./MembersSection")).then((module) => ({
    default: module.MembersSection,
  }))
);

function Members(): ReactNode {
  const me = useQuery(meQuery());
  if (me.data?.admin !== true) return null;
  return (
    <ErrorBoundary region="the Members section">
      <Suspense fallback={null}>
        <MembersSection />
      </Suspense>
    </ErrorBoundary>
  );
}

export const contribution = {
  id: "members",
  order: 20,
  Section: Members,
} satisfies SettingsSectionContribution;
