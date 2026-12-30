import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useCallback, useEffect, useRef } from "react";
import { useLocation } from "react-router-dom";

import { meQuery } from "../../api/queries";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { GrantsSection } from "../credentials/GrantsSection";
import { credentialPendingQuery } from "../credentials/pending";
import { SignInsSection } from "../credentials/SignInsSection";
import { DeliverySettingsForm } from "../delivery/DeliverySettingsForm";
import { placeInView, whereTheReaderIs } from "../doc/readers-place";
import { IssuePagePreference } from "../issue-page/IssuePagePreference";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { SHORTCUTS_SECTION_ID } from "../shell/ShortcutHelp";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { AgentTokensSection } from "./AgentTokensSection";
import { AnswerCardPreference } from "./AnswerCardPreference";
import { ArchitectureSourcesSection } from "./ArchitectureSourcesSection";
import { settingsSectionGap } from "./classes";
import { GitHubAccountSection } from "./GitHubAccountSection";
import { LegionDaemonsSection } from "./LegionDaemonsSection";
import { ProjectsSection } from "./ProjectsSection";

const MembersSection = lazy(() =>
  importWhenOnline(() => import("./MembersSection")).then((module) => ({
    default: module.MembersSection,
  }))
);

const PhoneNotifications = lazy(() =>
  import("../push/PhoneNotifications").then(
    ({ PhoneNotifications }) => ({ default: PhoneNotifications }),
    () => ({ default: () => null })
  )
);

// Only Settings draws the keyboard shortcuts, so their section loads with Settings' first open,
// not with the app. Until it is drawn, an empty section holds its id, so an address naming the
// section places the page there, and again once the broker's read draws the sections above.
const KeyboardShortcutsSection = lazy(() =>
  import("./KeyboardShortcutsSection").then(({ KeyboardShortcutsSection }) => ({
    default: KeyboardShortcutsSection,
  }))
);

function fragmentId(hash: string): string | undefined {
  if (hash.length <= 1) return undefined;
  try {
    return decodeURIComponent(hash.slice(1));
  } catch {
    return undefined;
  }
}

export function SettingsPage(): ReactNode {
  useDocumentTitle("Settings · Dispatch");
  const credentialsAvailable = useQuery(credentialPendingQuery());
  const me = useQuery(meQuery());
  const location = useLocation();
  const brokerSettled = !credentialsAvailable.isPending;
  const correction = useRef<{ id: string; leftAt: number; readerMoved: boolean } | null>(null);
  // Whether the reader has moved since this address placed the page: a section drawn later, as the
  // keyboard shortcuts are, then leaves the reader where they went. Each move to an address, the
  // same one again too, places the page anew.
  const readerMoved = useRef(false);
  const hasReaderMoved = useCallback(() => readerMoved.current, []);
  useEffect(() => {
    correction.current = null;
    readerMoved.current = false;
    const id = fragmentId(location.hash);
    const target = id === undefined ? null : document.getElementById(id);
    if (id === undefined || target === null) return;
    placeInView(target);
    const pending = { id, leftAt: whereTheReaderIs(null), readerMoved: false };
    correction.current = pending;
    const moved = () => {
      pending.readerMoved = true;
      readerMoved.current = true;
    };
    const scrolled = () => {
      if (Math.abs(whereTheReaderIs(null) - pending.leftAt) > 1) moved();
    };
    window.addEventListener("wheel", moved, { passive: true });
    window.addEventListener("touchmove", moved, { passive: true });
    window.addEventListener("keydown", moved);
    window.addEventListener("scroll", scrolled, { passive: true });
    return () => {
      window.removeEventListener("wheel", moved);
      window.removeEventListener("touchmove", moved);
      window.removeEventListener("keydown", moved);
      window.removeEventListener("scroll", scrolled);
    };
  }, [location]);
  useEffect(() => {
    const pending = correction.current;
    if (!brokerSettled || pending === null) return;
    correction.current = null;
    if (pending.readerMoved) return;
    const target = document.getElementById(pending.id);
    if (target !== null) placeInView(target);
  }, [brokerSettled]);

  return (
    <section>
      <header className="mb-6">
        <h1 className={`text-2xl font-semibold ${textPrimaryOnCanvas}`}>Settings</h1>
        <p className={`mt-1 ${textSecondaryOnCanvas}`}>
          Manage the projects, the agent tokens and the settings of this Dispatch.
        </p>
      </header>
      <div className={settingsSectionGap}>
        <ProjectsSection />
        {me.data?.admin === true ? (
          <ErrorBoundary region="the Members section">
            <Suspense fallback={null}>
              <MembersSection />
            </Suspense>
          </ErrorBoundary>
        ) : null}
        <GitHubAccountSection />
        <AgentTokensSection />
        {credentialsAvailable.isPending || credentialsAvailable.data === null ? null : (
          <>
            <GrantsSection />
            <SignInsSection />
          </>
        )}
        <ArchitectureSourcesSection />
        <section aria-labelledby="delivery-timeline-heading">
          <h2
            className={`text-xl font-semibold ${textPrimaryOnCanvas}`}
            id="delivery-timeline-heading"
          >
            Delivery timeline
          </h2>
          <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
            Which repository deploys, and whose merged pull requests count. Saving verifies the
            Dispatch GitHub App can read the deploy repository.
          </p>
          <DeliverySettingsForm />
        </section>
        <section aria-labelledby="preview-heading">
          <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="preview-heading">
            Preview
          </h2>
          <IssuePagePreference />
          <AnswerCardPreference />
        </section>
        <ErrorBoundary id={SHORTCUTS_SECTION_ID} region="the keyboard shortcuts">
          <Suspense fallback={<section id={SHORTCUTS_SECTION_ID} />}>
            <KeyboardShortcutsSection readerMoved={hasReaderMoved} />
          </Suspense>
        </ErrorBoundary>
        <LegionDaemonsSection />
        <Suspense fallback={null}>
          <PhoneNotifications />
        </Suspense>
      </div>
    </section>
  );
}
