import { type ReactNode, useState } from "react";

import { PageTitle } from "../../components/PageHeader";
import { PendingSectionsProvider, pendingSections } from "../../contributions/settings";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { settingsSectionGap } from "./classes";
import { useSettingsPageEffects } from "./page-effects";
import { SETTINGS_SECTIONS } from "./sections.generated";

/**
 * Settings: the sections that features contribute (`*.settings.tsx`), in their order. Each draws
 * its own heading, and nothing where it has nothing to list.
 */
export function SettingsPage(): ReactNode {
  const [sections] = useState(pendingSections);
  useSettingsPageEffects(sections);
  return (
    <section>
      <header className="mb-6">
        <PageTitle>Settings</PageTitle>
        <p className={`mt-1 ${textSecondaryOnCanvas}`}>
          Manage the projects, the agent tokens and the settings of this Dispatch.
        </p>
      </header>
      <PendingSectionsProvider sections={sections}>
        <div className={settingsSectionGap}>
          {SETTINGS_SECTIONS.map(({ id, Section }) => (
            <Section key={id} />
          ))}
        </div>
      </PendingSectionsProvider>
    </section>
  );
}
