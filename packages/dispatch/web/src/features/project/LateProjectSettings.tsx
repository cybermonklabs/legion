import type { ComponentProps, ReactNode } from "react";

import { LoadingLine } from "../../components/LoadingLine";
import { useLateLoad } from "../../components/late-parts";
import { QueryError } from "../../components/QueryError";
import type { ProjectSettings } from "./ProjectSettings";
import { loadProjectSettings, useProjectSettings } from "./project-settings-store";

export function LateProjectSettings(props: ComponentProps<typeof ProjectSettings>): ReactNode {
  const parts = useProjectSettings();
  const failure = useLateLoad(parts !== undefined, loadProjectSettings);
  if (parts !== undefined) {
    const { ProjectSettings } = parts;
    return <ProjectSettings {...props} />;
  }
  if (failure === null) return <LoadingLine>Loading the project's settings…</LoadingLine>;
  return <QueryError message="Could not load the project's settings." {...failure} />;
}
