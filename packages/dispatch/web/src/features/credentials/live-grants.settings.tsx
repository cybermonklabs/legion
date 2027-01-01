// The Live grants section of Settings, with the Sign-ins beside it. Only a Dispatch with a secrets
// broker has them: there the broker's read of pending requests answers a list, and elsewhere it
// answers null and the section draws nothing. Until that read answers, the section says it is
// pending, so Settings places the section that its address names again once these have moved the
// sections below them.

import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { credentialPendingQuery } from "../../api/credential-pending";
import {
  type SettingsSectionContribution,
  useSettingsSectionPending,
} from "../../contributions/settings";
import { GrantsSection } from "./GrantsSection";
import { SignInsSection } from "./SignInsSection";

function LiveGrants(): ReactNode {
  const broker = useQuery(credentialPendingQuery());
  useSettingsSectionPending(broker.isPending);
  if (broker.isPending || broker.data === null) return null;
  return (
    <>
      <GrantsSection />
      <SignInsSection />
    </>
  );
}

export const contribution = {
  id: "live-grants",
  order: 50,
  Section: LiveGrants,
} satisfies SettingsSectionContribution;
