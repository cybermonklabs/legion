import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef } from "react";
import { useLocation } from "react-router-dom";

import { whoAmIDetailsQuery } from "../../api/queries";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { GrantsSection } from "../credentials/GrantsSection";
import { credentialPendingQuery } from "../credentials/pending";
import { SignInsSection } from "../credentials/SignInsSection";
import { DeliverySettingsForm } from "../delivery/DeliverySettingsForm";
import { placeInView, whereTheReaderIs } from "../doc/readers-place";
import { IssuePagePreference } from "../issue-page/IssuePagePreference";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { AgentTokensSection } from "./AgentTokensSection";
import { ArchitectureSourcesSection } from "./ArchitectureSourcesSection";
import { settingsSectionGap } from "./classes";
import { GROUPS_HEADING_ID, GroupsSection } from "./GroupsSection";
import { LegionDaemonsSection } from "./LegionDaemonsSection";
import { MEMBERS_HEADING_ID, MembersSection } from "./MembersSection";
import { ProjectsSection } from "./ProjectsSection";

/** The id an address's `#` part names, or `undefined` for none and for a part that is no valid
 *  percent-encoding (`#%E0%A4%A`), which opens Settings at its top rather than throwing. */
function fragmentId(hash: string): string | undefined {
  if (hash.length <= 1) return undefined;
  try {
    return decodeURIComponent(hash.slice(1));
  } catch {
    return undefined;
  }
}

/**
 * Settings. Its groups, in this order, one under another in a single column at every width
 * (the layout rule of `packages/dispatch/web/src/AGENTS.md`, dispatch://INFRA-5200):
 *
 * 1. Heading: the page's title and the one line that says what it holds.
 * 2. Projects (`ProjectsSection`).
 * 3. Agent tokens (`AgentTokensSection`).
 * 4. Groups (`GroupsSection`), for full members.
 * 5. Live grants and Sign-ins (`GrantsSection`, `SignInsSection`), drawn only on a Dispatch with
 *    a secrets broker; a Dispatch without one has nothing for them to list.
 * 6. Architecture sources (`ArchitectureSourcesSection`).
 * 7. Delivery timeline: its heading, its line, and its form (`DeliverySettingsForm`).
 * 8. The issue page (`IssuePagePreference`).
 * 9. Legion daemons (`LegionDaemonsSection`).
 * 10. Members (`MembersSection`), for administrators.
 *
 * Each section lays out its own rows; none sits beside another. An address that names a section
 * by its `#` part (`/settings#architecture-sources-heading`, which an issue's Components line
 * links to while its project has no source) opens the page at that section.
 */
export function SettingsPage(): ReactNode {
  useDocumentTitle("Settings · Dispatch");
  // `null` is a Dispatch with no secrets broker, where Live grants has nothing to list.
  const credentialsAvailable = useQuery(credentialPendingQuery());
  const identity = useQuery(whoAmIDetailsQuery());
  // The app routes in the page, so the browser's own scroll to a `#` part never runs: the page
  // scrolls once the target exists. Groups and Members wait for the identity read before drawing.
  // Membership and broker sections can move a target farther down once their reads settle.
  // Correct the scroll then, unless the reader has already moved, by wheel, touch or keys or by the
  // scroll position moving from where the first scroll left it: where the reader has gone is
  // theirs. Each scroll is the page placing what it draws, so it goes through the one call that
  // records it (`placeInView`, `features/doc/readers-place.ts`), and where it left the reader is
  // read there too: Settings scrolls as one document, so the box is the page
  // (`whereTheReaderIs(null)`).
  const { hash } = useLocation();
  const id = fragmentId(hash);
  const waitingForTarget =
    identity.isPending && (id === GROUPS_HEADING_ID || id === MEMBERS_HEADING_ID);
  const sectionsSettled = !credentialsAvailable.isPending && !identity.isPending;
  const correction = useRef<{ id: string; leftAt: number; readerMoved: boolean } | null>(null);
  useEffect(() => {
    correction.current = null;
    if (waitingForTarget) return;
    const target = id === undefined ? null : document.getElementById(id);
    if (id === undefined || target === null) return;
    placeInView(target);
    const pending = { id, leftAt: whereTheReaderIs(null), readerMoved: false };
    correction.current = pending;
    const moved = () => {
      pending.readerMoved = true;
    };
    const scrolled = () => {
      if (Math.abs(whereTheReaderIs(null) - pending.leftAt) > 1) pending.readerMoved = true;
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
  }, [id, waitingForTarget]);
  useEffect(() => {
    const pending = correction.current;
    if (!sectionsSettled || pending === null) return;
    correction.current = null;
    if (pending.readerMoved) return;
    const target = document.getElementById(pending.id);
    if (target !== null) placeInView(target);
  }, [sectionsSettled]);

  return (
    <section className="max-w-4xl">
      <header className="mb-6">
        <h1 className={`text-2xl font-semibold ${textPrimaryOnCanvas}`}>Settings</h1>
        <p className={`mt-1 ${textSecondaryOnCanvas}`}>
          Manage the projects, the agent tokens and the settings of this Dispatch.
        </p>
      </header>
      <div className={settingsSectionGap}>
        <ProjectsSection />
        <AgentTokensSection />
        <GroupsSection />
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
            Which repository deploys, and whose merged pull requests the Delivery page counts.
            Saving verifies the Dispatch GitHub App can read the deploy repository.
          </p>
          <DeliverySettingsForm />
        </section>
        <IssuePagePreference />
        <LegionDaemonsSection />
        <MembersSection />
      </div>
    </section>
  );
}
